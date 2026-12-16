package enroll

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

var drainPollInterval = 5 * time.Second

// dataTierLabel names the component of a data-tier workload. Components listed
// in dataTierComponents run as single instances; a node hosting one cannot be
// decommissioned.
const dataTierLabel = "app.kubernetes.io/component"

var dataTierComponents = map[string]bool{"database": true, "events": true}

// nodePod is the subset of a Pod object that drain and the data-tier guard read.
type nodePod struct {
	namespace string
	name      string
	phase     string
	labels    map[string]string
	mirror    bool
	owned     bool
	daemonSet bool
}

func (p nodePod) finished() bool { return p.phase == "Succeeded" || p.phase == "Failed" }

// nodePods lists the pods scheduled on a node.
func (c *Cluster) nodePods(ctx context.Context, node string) ([]nodePod, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name            string            `json:"name"`
				Namespace       string            `json:"namespace"`
				Labels          map[string]string `json:"labels"`
				Annotations     map[string]string `json:"annotations"`
				OwnerReferences []struct {
					Kind string `json:"kind"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	path := "/api/v1/pods?fieldSelector=" + url.QueryEscape("spec.nodeName="+node)
	if err := c.do(ctx, http.MethodGet, path, "", nil, &list); err != nil {
		return nil, fmt.Errorf("list pods on %s: %w", node, err)
	}
	pods := make([]nodePod, 0, len(list.Items))
	for _, item := range list.Items {
		pod := nodePod{
			namespace: item.Metadata.Namespace,
			name:      item.Metadata.Name,
			phase:     item.Status.Phase,
			labels:    item.Metadata.Labels,
			mirror:    item.Metadata.Annotations["kubernetes.io/config.mirror"] != "",
			owned:     len(item.Metadata.OwnerReferences) > 0,
		}
		for _, owner := range item.Metadata.OwnerReferences {
			if owner.Kind == "DaemonSet" {
				pod.daemonSet = true
			}
		}
		pods = append(pods, pod)
	}
	return pods, nil
}

// CheckDataTier refuses when a running data-tier pod is scheduled on the node.
// The data tier runs one instance per component, so draining its host would
// interrupt it.
func (c *Cluster) CheckDataTier(ctx context.Context, node string) error {
	pods, err := c.nodePods(ctx, node)
	if err != nil {
		return err
	}
	for _, pod := range pods {
		if pod.finished() {
			continue
		}
		if dataTierComponents[pod.labels[dataTierLabel]] {
			return fmt.Errorf("data-tier pod %s/%s runs on %s; decommission is refused", pod.namespace, pod.name, node)
		}
	}
	return nil
}

// CheckServerQuorum refuses to remove a server when the cluster would keep fewer
// than three servers or an even number of them. Embedded etcd needs an odd
// quorum of at least three members. A node that is not a server passes.
func (c *Cluster) CheckServerQuorum(ctx context.Context, node string) error {
	nodes, err := c.ListNodes(ctx)
	if err != nil {
		return err
	}
	servers, removing := 0, false
	for _, observed := range nodes {
		if !observed.ControlPlane {
			continue
		}
		if observed.Name == node {
			removing = true
			continue
		}
		servers++
	}
	if !removing {
		return nil
	}
	if servers < 3 || servers%2 == 0 {
		return fmt.Errorf("server %s cannot be removed: %d servers would remain, but etcd needs an odd number of at least three", node, servers)
	}
	return nil
}

// Drain evicts the workload pods from a node until none remain or ctx ends.
// DaemonSet and mirror pods stay in place. An unmanaged pod blocks the drain,
// as kubectl drain does without --force. Eviction refusals from a
// PodDisruptionBudget are retried on the next poll.
func (c *Cluster) Drain(ctx context.Context, node string) error {
	ticker := time.NewTicker(drainPollInterval)
	defer ticker.Stop()
	for {
		pods, err := c.nodePods(ctx, node)
		if err != nil {
			return err
		}
		remaining := 0
		for _, pod := range pods {
			if pod.finished() || pod.mirror || pod.daemonSet {
				continue
			}
			if !pod.owned {
				return fmt.Errorf("unmanaged pod %s/%s blocks drain of %s", pod.namespace, pod.name, node)
			}
			remaining++
			if err := c.evict(ctx, pod); err != nil && !isStatus(err, http.StatusNotFound) && !isStatus(err, http.StatusTooManyRequests) {
				return err
			}
		}
		if remaining == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("drain %s: %w", node, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (c *Cluster) evict(ctx context.Context, pod nodePod) error {
	body := map[string]any{
		"apiVersion": "policy/v1",
		"kind":       "Eviction",
		"metadata":   map[string]string{"name": pod.name, "namespace": pod.namespace},
	}
	path := "/api/v1/namespaces/" + url.PathEscape(pod.namespace) + "/pods/" + url.PathEscape(pod.name) + "/eviction"
	return c.do(ctx, http.MethodPost, path, "application/json", body, nil)
}

func isStatus(err error, code int) bool {
	var status apiStatusError
	return errors.As(err, &status) && status.code == code
}
