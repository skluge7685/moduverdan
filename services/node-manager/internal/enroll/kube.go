package enroll

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	joinTokenTTL      = 15 * time.Minute
	bootstrapGroup    = "system:bootstrappers:k3s:default-node-token"
	tokenAlphabet     = "abcdefghijklmnopqrstuvwxyz0123456789"
	readyPollInterval = 5 * time.Second
	// serverTokenSecret is the Secret, in the platform namespace, that holds the server node-token.
	serverTokenSecret = "node-manager-server-token"
	// etcdRoleLabel is set by K3s on every server; bootstrap.sh checks the same label.
	etcdRoleLabel = "node-role.kubernetes.io/etcd"
	// cnpgInstanceRoleLabel is set by CloudNativePG to primary or replica on every PostgreSQL pod.
	cnpgInstanceRoleLabel = "cnpg.io/instanceRole"
)

// Cluster talks to the Kubernetes API with a service-account token. The CA
// must be the cluster CA; the TLS connection is never skipped.
type Cluster struct {
	base      string
	token     string
	tokenFile string
	client    *http.Client
	caHash    string
}

// NewCluster validates the API URL and CA, and pins TLS to that CA.
func NewCluster(apiURL string, caPEM []byte, token string) (*Cluster, error) {
	parsed, err := url.Parse(apiURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Path != "" {
		return nil, errors.New("kubernetes API URL must be an absolute https URL without a path")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("kubernetes CA is not valid PEM")
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("kubernetes token is required")
	}
	digest := sha256.Sum256(caPEM)
	return &Cluster{
		base:   strings.TrimSuffix(apiURL, "/"),
		token:  token,
		caHash: hex.EncodeToString(digest[:]),
		client: &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		},
	}, nil
}

// NewClusterFromTokenFile is like NewCluster, but reads the token from file on
// every request so rotated projected tokens keep working.
func NewClusterFromTokenFile(apiURL string, caPEM []byte, tokenFile string) (*Cluster, error) {
	cluster, err := NewCluster(apiURL, caPEM, "placeholder")
	if err != nil {
		return nil, err
	}
	cluster.token = ""
	cluster.tokenFile = tokenFile
	return cluster, nil
}

// IssueJoinToken creates a short-lived K3s bootstrap token. The returned
// secure token embeds the CA hash, so an agent refuses a different API server.
func (c *Cluster) IssueJoinToken(ctx context.Context) (string, func(context.Context) error, error) {
	id, err := randomString(6)
	if err != nil {
		return "", nil, err
	}
	secret, err := randomString(16)
	if err != nil {
		return "", nil, err
	}
	expiry := time.Now().Add(joinTokenTTL).UTC().Format(time.RFC3339)
	body := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": "bootstrap-token-" + id, "namespace": "kube-system"},
		"type":       "bootstrap.kubernetes.io/token",
		"stringData": map[string]string{
			"token-id":                       id,
			"token-secret":                   secret,
			"expiration":                     expiry,
			"usage-bootstrap-authentication": "true",
			"usage-bootstrap-signing":        "true",
			"auth-extra-groups":              bootstrapGroup,
			"description":                    "moduverdan node enrollment",
		},
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/namespaces/kube-system/secrets", "application/json", body, nil); err != nil {
		return "", nil, fmt.Errorf("create bootstrap token: %w", err)
	}
	revoke := func(ctx context.Context) error {
		return c.do(ctx, http.MethodDelete, "/api/v1/namespaces/kube-system/secrets/bootstrap-token-"+id, "", nil, nil)
	}
	return "K10" + c.caHash + "::" + id + "." + secret, revoke, nil
}

// ServerToken reads the K3s server node-token that a joining server needs. The
// operator provisions the Secret from the first server; enrollment only reads it.
// It returns the same no-op revoke shape as IssueJoinToken, because the server
// token is long-lived and cannot be revoked per run.
func (c *Cluster) ServerToken(ctx context.Context, namespace string) (string, func(context.Context) error, error) {
	if namespace == "" {
		return "", nil, errors.New("server token namespace is not configured")
	}
	var secret struct {
		Data map[string][]byte `json:"data"`
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/secrets/" + serverTokenSecret
	if err := c.do(ctx, http.MethodGet, path, "", nil, &secret); err != nil {
		return "", nil, fmt.Errorf("read server token secret: %w", err)
	}
	token := strings.TrimSpace(string(secret.Data["token"]))
	if !strings.HasPrefix(token, "K10") || !strings.Contains(token, "::server:") {
		return "", nil, errors.New("server token secret does not hold a K3s server node-token")
	}
	return token, func(context.Context) error { return nil }, nil
}

// AwaitReady waits until the node reports Ready=True.
func (c *Cluster) AwaitReady(ctx context.Context, name string) error {
	ticker := time.NewTicker(readyPollInterval)
	defer ticker.Stop()
	for {
		var node struct {
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		}
		err := c.do(ctx, http.MethodGet, "/api/v1/nodes/"+url.PathEscape(name), "", nil, &node)
		if err == nil {
			for _, condition := range node.Status.Conditions {
				if condition.Type == "Ready" && condition.Status == "True" {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("node %s did not become Ready: %w", name, ctx.Err())
		case <-ticker.C:
		}
	}
}

// Cordon marks the node unschedulable so no workload lands on it before its canary passes.
func (c *Cluster) Cordon(ctx context.Context, name string) error {
	return c.setUnschedulable(ctx, name, true)
}

// Uncordon makes the node schedulable again.
func (c *Cluster) Uncordon(ctx context.Context, name string) error {
	return c.setUnschedulable(ctx, name, false)
}

func (c *Cluster) setUnschedulable(ctx context.Context, name string, unschedulable bool) error {
	patch := map[string]any{"spec": map[string]bool{"unschedulable": unschedulable}}
	return c.do(ctx, http.MethodPatch, "/api/v1/nodes/"+url.PathEscape(name), "application/merge-patch+json", patch, nil)
}

// DeleteNode removes a Node object left behind by an earlier failed run. A
// missing Node is not an error. Deleting it also lets K3s drop the stored node
// password, so the host can join again under the same name.
func (c *Cluster) DeleteNode(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/api/v1/nodes/"+url.PathEscape(name), "", nil, nil)
	var status apiStatusError
	if errors.As(err, &status) && status.code == http.StatusNotFound {
		return nil
	}
	return err
}

// NodeObservation is the Kubernetes state of one node, read for monitoring.
type NodeObservation struct {
	Name           string
	KubeletVersion string
	ReadyStatus    string
	ReadyHeartbeat time.Time
	// LeaseRenewed is the node's kube-node-lease renewTime. The kubelet renews
	// it about every 10 seconds, unlike the Ready condition heartbeat.
	LeaseRenewed time.Time
	// ControlPlane is true for a K3s server, which runs embedded etcd.
	ControlPlane bool
	Conditions   map[string]string
	// ConditionDetails holds every node condition with its reason and message.
	ConditionDetails []NodeCondition
	Unschedulable    bool
	Capacity         map[string]string
	Allocatable      map[string]string
	PodCount         int
	// Pods lists the node's non-finished pods, the same set PodCount counts.
	Pods []PodSummary
}

// NodeCondition is one Kubernetes node condition as reported by the kubelet.
type NodeCondition struct {
	Type               string
	Status             string
	Reason             string
	Message            string
	LastTransitionTime time.Time
}

// PodSummary is one pod on a node, as shown in the monitoring pod list.
type PodSummary struct {
	Namespace  string
	Name       string
	Role       string
	Phase      string
	Reason     string
	Ready      int
	Containers int
	Restarts   int
	CreatedAt  time.Time
}

// ListNodes reads every Node and counts its non-finished pods. Any failure
// fails the whole read, so callers never show partial numbers as current.
func (c *Cluster) ListNodes(ctx context.Context) ([]NodeObservation, error) {
	var nodes struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Unschedulable bool `json:"unschedulable"`
			} `json:"spec"`
			Status struct {
				Conditions []struct {
					Type               string    `json:"type"`
					Status             string    `json:"status"`
					Reason             string    `json:"reason"`
					Message            string    `json:"message"`
					LastTransitionTime time.Time `json:"lastTransitionTime"`
					LastHeartbeatTime  time.Time `json:"lastHeartbeatTime"`
				} `json:"conditions"`
				Capacity    map[string]string `json:"capacity"`
				Allocatable map[string]string `json:"allocatable"`
				NodeInfo    struct {
					KubeletVersion string `json:"kubeletVersion"`
				} `json:"nodeInfo"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/nodes", "", nil, &nodes); err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	var leases struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				RenewTime time.Time `json:"renewTime"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/apis/coordination.k8s.io/v1/namespaces/kube-node-lease/leases", "", nil, &leases); err != nil {
		return nil, fmt.Errorf("list node leases: %w", err)
	}
	renewed := map[string]time.Time{}
	for _, lease := range leases.Items {
		renewed[lease.Metadata.Name] = lease.Spec.RenewTime
	}
	selector := url.Values{"fieldSelector": {"status.phase!=Succeeded,status.phase!=Failed"}}
	var pods struct {
		Items []struct {
			Metadata struct {
				Name              string            `json:"name"`
				Namespace         string            `json:"namespace"`
				Labels            map[string]string `json:"labels"`
				CreationTimestamp time.Time         `json:"creationTimestamp"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Phase             string `json:"phase"`
				ContainerStatuses []struct {
					Ready        bool `json:"ready"`
					RestartCount int  `json:"restartCount"`
					State        struct {
						Waiting struct {
							Reason string `json:"reason"`
						} `json:"waiting"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/pods?"+selector.Encode(), "", nil, &pods); err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	podsByNode := map[string][]PodSummary{}
	for _, pod := range pods.Items {
		summary := PodSummary{
			Namespace:  pod.Metadata.Namespace,
			Name:       pod.Metadata.Name,
			Role:       pod.Metadata.Labels[cnpgInstanceRoleLabel],
			Phase:      pod.Status.Phase,
			Containers: len(pod.Status.ContainerStatuses),
			CreatedAt:  pod.Metadata.CreationTimestamp,
		}
		for _, container := range pod.Status.ContainerStatuses {
			if container.Ready {
				summary.Ready++
			}
			summary.Restarts += container.RestartCount
			if summary.Reason == "" && container.State.Waiting.Reason != "" {
				summary.Reason = container.State.Waiting.Reason
			}
		}
		podsByNode[pod.Spec.NodeName] = append(podsByNode[pod.Spec.NodeName], summary)
	}
	observations := make([]NodeObservation, 0, len(nodes.Items))
	for _, item := range nodes.Items {
		observation := NodeObservation{
			Name:           item.Metadata.Name,
			KubeletVersion: item.Status.NodeInfo.KubeletVersion,
			Conditions:     map[string]string{},
			Unschedulable:  item.Spec.Unschedulable,
			Capacity:       item.Status.Capacity,
			Allocatable:    item.Status.Allocatable,
			Pods:           podsByNode[item.Metadata.Name],
			PodCount:       len(podsByNode[item.Metadata.Name]),
			LeaseRenewed:   renewed[item.Metadata.Name],
			ControlPlane:   item.Metadata.Labels[etcdRoleLabel] == "true",
		}
		for _, condition := range item.Status.Conditions {
			observation.ConditionDetails = append(observation.ConditionDetails, NodeCondition{
				Type: condition.Type, Status: condition.Status, Reason: condition.Reason,
				Message: condition.Message, LastTransitionTime: condition.LastTransitionTime,
			})
			if condition.Type == "Ready" {
				observation.ReadyStatus = condition.Status
				observation.ReadyHeartbeat = condition.LastHeartbeatTime
				continue
			}
			observation.Conditions[condition.Type] = condition.Status
		}
		observations = append(observations, observation)
	}
	return observations, nil
}

// NodeUsage is the current CPU and memory use of a node, as metrics-server reports it.
type NodeUsage struct {
	CPU    string
	Memory string
}

// NodeEvent is one recent Kubernetes event about a node.
type NodeEvent struct {
	Type     string
	Reason   string
	Message  string
	Count    int
	LastSeen time.Time
}

// maxNodeEvents bounds the events kept for each node.
const maxNodeEvents = 5

// ListNodeUsage reads node CPU and memory use from metrics-server, keyed by node name.
func (c *Cluster) ListNodeUsage(ctx context.Context) (map[string]NodeUsage, error) {
	var metrics struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Usage struct {
				CPU    string `json:"cpu"`
				Memory string `json:"memory"`
			} `json:"usage"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes", "", nil, &metrics); err != nil {
		return nil, fmt.Errorf("list node metrics: %w", err)
	}
	usage := make(map[string]NodeUsage, len(metrics.Items))
	for _, item := range metrics.Items {
		usage[item.Metadata.Name] = NodeUsage{CPU: item.Usage.CPU, Memory: item.Usage.Memory}
	}
	return usage, nil
}

// ListNodeEvents reads the recent events about every node, newest first and
// capped per node.
func (c *Cluster) ListNodeEvents(ctx context.Context) (map[string][]NodeEvent, error) {
	var events struct {
		Items []struct {
			InvolvedObject struct {
				Name string `json:"name"`
			} `json:"involvedObject"`
			Type          string    `json:"type"`
			Reason        string    `json:"reason"`
			Message       string    `json:"message"`
			Count         int       `json:"count"`
			LastTimestamp time.Time `json:"lastTimestamp"`
			EventTime     time.Time `json:"eventTime"`
		} `json:"items"`
	}
	selector := url.Values{"fieldSelector": {"involvedObject.kind=Node"}}
	if err := c.do(ctx, http.MethodGet, "/api/v1/events?"+selector.Encode(), "", nil, &events); err != nil {
		return nil, fmt.Errorf("list node events: %w", err)
	}
	byNode := map[string][]NodeEvent{}
	for _, item := range events.Items {
		seen := item.LastTimestamp
		if seen.IsZero() {
			seen = item.EventTime
		}
		name := item.InvolvedObject.Name
		byNode[name] = append(byNode[name], NodeEvent{
			Type: item.Type, Reason: item.Reason, Message: item.Message, Count: item.Count, LastSeen: seen,
		})
	}
	for name, list := range byNode {
		sort.Slice(list, func(i, j int) bool { return list[i].LastSeen.After(list[j].LastSeen) })
		if len(list) > maxNodeEvents {
			list = list[:maxNodeEvents]
		}
		byNode[name] = list
	}
	return byNode, nil
}

// apiStatusError reports a non-2xx Kubernetes API response.
type apiStatusError struct{ code int }

func (e apiStatusError) Error() string { return fmt.Sprintf("Kubernetes API returned %d", e.code) }

func (c *Cluster) do(ctx context.Context, method, path, contentType string, body, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	token := c.token
	if c.tokenFile != "" {
		// Projected service-account tokens are rotated by the kubelet.
		raw, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return fmt.Errorf("read kube token: %w", err)
		}
		token = strings.TrimSpace(string(raw))
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return apiStatusError{code: response.StatusCode}
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(out)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return nil
}

func randomString(length int) (string, error) {
	out := make([]byte, length)
	max := big.NewInt(int64(len(tokenAlphabet)))
	for i := range out {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		out[i] = tokenAlphabet[n.Int64()]
	}
	return string(out), nil
}
