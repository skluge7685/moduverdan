package api

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

const lifecycleNodeID = "0123456789abcdef0123456789abcdef"

type preflightRunner = func(context.Context, target.Destination, string, string, ssh.AuthMethod, string, string, string, bool) (preflight.Report, error)

// lifecycleStore serves one configurable node and records run outcomes.
type lifecycleStore struct {
	*fakeStore
	node        registry.Node
	beginErr    error
	latest      registry.Enrollment
	latestErr   error
	drain       registry.DrainJob
	drainErr    error
	enrollments []registry.Enrollment
	listErr     error
	report      preflight.Report
	reportErr   error
	mu          sync.Mutex
	outcomes    []string
}

func (s *lifecycleStore) LatestDrain(context.Context, string) (registry.DrainJob, error) {
	return s.drain, s.drainErr
}

func (s *lifecycleStore) ListEnrollments(context.Context, string, int) ([]registry.Enrollment, error) {
	return s.enrollments, s.listErr
}

func (s *lifecycleStore) LatestReport(context.Context, string) (preflight.Report, error) {
	return s.report, s.reportErr
}

func (s *lifecycleStore) BeginEnrollment(context.Context, string, string, string) (registry.Node, string, registry.Enrollment, error) {
	if s.beginErr != nil {
		return registry.Node{}, "", registry.Enrollment{}, s.beginErr
	}
	return s.node, "SHA256:test", registry.Enrollment{ID: "job-1", NodeID: s.node.ID, State: registry.JobPending}, nil
}

func (s *lifecycleStore) LatestEnrollment(context.Context, string) (registry.Enrollment, error) {
	return s.latest, s.latestErr
}

func (s *lifecycleStore) FinishEnrollment(_ context.Context, _, _, _ string, outcome registry.JobState, step, reason string) error {
	s.record(fmt.Sprintf("enroll:%s:%s:%s", outcome, step, reason))
	return nil
}

func (s *lifecycleStore) BeginDecommission(context.Context, string, string, string, string) (registry.Node, string, error) {
	if s.beginErr != nil {
		return registry.Node{}, "", s.beginErr
	}
	return s.node, "SHA256:test", nil
}

func (s *lifecycleStore) FinishDecommission(_ context.Context, _, _, step, reason string) error {
	s.record(fmt.Sprintf("decommission:%s:%s", step, reason))
	return nil
}

func (s *lifecycleStore) record(outcome string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outcomes = append(s.outcomes, outcome)
}

// awaitOutcome waits for the background run to record its outcome.
func (s *lifecycleStore) awaitOutcome(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		if len(s.outcomes) > 0 {
			outcome := s.outcomes[0]
			s.mu.Unlock()
			return outcome
		}
		s.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("run outcome was not recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// kubeStub answers the Kubernetes API calls the cluster client makes.
type kubeStub struct {
	mu       sync.Mutex
	fail     bool
	nodes    string
	pods     string
	requests []string
}

func (k *kubeStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.requests = append(k.requests, r.Method+" "+r.URL.Path)
	switch {
	case k.fail:
		w.WriteHeader(http.StatusInternalServerError)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes":
		_, _ = io.WriteString(w, orEmptyList(k.nodes))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
		_, _ = io.WriteString(w, orEmptyList(k.pods))
	default:
		_, _ = io.WriteString(w, `{}`)
	}
}

func orEmptyList(body string) string {
	if body == "" {
		return `{"items":[]}`
	}
	return body
}

func (k *kubeStub) configure(fail bool, nodes, pods string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.fail, k.nodes, k.pods = fail, nodes, pods
}

func (k *kubeStub) calls() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.requests...)
}

func newKubeStub(t *testing.T) (*kubeStub, *enroll.Cluster) {
	t.Helper()
	kube := &kubeStub{}
	srv := httptest.NewTLSServer(kube)
	t.Cleanup(srv.Close)
	cluster, err := enroll.NewCluster(srv.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), "token")
	if err != nil {
		t.Fatalf("NewCluster: %v", err)
	}
	return kube, cluster
}

// refusingConnector makes every SSH step fail without a host.
type refusingConnector struct{}

func (refusingConnector) Connect(context.Context, target.Destination, string, string, ssh.AuthMethod) (*sshhost.Client, error) {
	return nil, errors.New("ssh unavailable")
}

// passingChecks are the preflight check IDs a passing agent report must carry.
var passingChecks = []string{
	"ssh-reachability", "ssh-host-key", "host-prerequisites", "os", "architecture", "sudo",
	"cpu", "memory", "disk", "cgroup-v2", "swap", "time-sync", "clock-skew",
	"hostname-unique", "machine-id-unique", "ports", "k3s-state", "runtime-state",
	"api-reachability", "registry-reachability", "github-reachability",
}

func passingRunner(_ context.Context, _ target.Destination, _, _ string, _ ssh.AuthMethod, role, _, _ string, external bool) (preflight.Report, error) {
	report := preflight.Report{Role: role, External: external, ObservedAt: time.Now()}
	for _, id := range passingChecks {
		report.Checks = append(report.Checks, preflight.Check{ID: id, Status: preflight.Pass, Detail: "ok"})
	}
	return report, nil
}

func blankRunner(_ context.Context, _ target.Destination, _, _ string, _ ssh.AuthMethod, role, _, _ string, external bool) (preflight.Report, error) {
	return preflight.Report{Role: role, External: external, ObservedAt: time.Now()}, nil
}

func failingRunner(context.Context, target.Destination, string, string, ssh.AuthMethod, string, string, string, bool) (preflight.Report, error) {
	return preflight.Report{}, errors.New("probe failed")
}

func enrollableNode() registry.Node {
	return registry.Node{
		ID:    lifecycleNodeID,
		Input: registry.Input{Name: "worker", InternalAddress: "192.0.2.5", SSHPort: 22, Role: "agent"},
		State: "ready",
	}
}

func setupLifecycle(t *testing.T, node registry.Node, runner preflightRunner) (http.Handler, *lifecycleStore, *kubeStub, ed25519.PrivateKey) {
	t.Helper()
	kube, cluster := newKubeStub(t)
	store := &lifecycleStore{fakeStore: &fakeStore{}, node: node}
	installer := enroll.Installer{Connector: refusingConnector{}, APIName: "k3s.example", RegistryHost: "registry.example"}
	handler, key := setupWithStore(t, store, &enrollmentRuntime{cluster: cluster, installer: installer}, runner)
	return handler, store, kube, key
}

const enrollBody = `{"address":"internal","user":"root","authType":"password","credential":"secret"}`

func TestEnrollRejectsMalformedRequests(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		contentType string
		body        string
		status      int
	}{
		{"invalid node ID", "/v1/nodes/NOT-AN-ID/enroll", "", enrollBody, 400},
		{"wrong content type", "", "text/plain", enrollBody, 415},
		{"invalid JSON", "", "", `{`, 400},
		{"trailing data", "", "", enrollBody + `{}`, 400},
		{"blank user", "", "", `{"address":"internal","user":" ","authType":"password","credential":"s"}`, 400},
		{"user with newline", "", "", `{"address":"internal","user":"ro\not","authType":"password","credential":"s"}`, 400},
		{"empty credential", "", "", `{"address":"internal","user":"root","authType":"password","credential":""}`, 400},
		{"oversized credential", "", "",
			`{"address":"internal","user":"root","authType":"password","credential":"` + strings.Repeat("s", 12001) + `"}`, 400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
			path := tc.path
			if path == "" {
				path = "/v1/nodes/" + lifecycleNodeID + "/enroll"
			}
			req := request(t, key, "POST", path, tc.body, nodeauth.Manage)
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if len(store.outcomes) != 0 {
				t.Fatalf("rejected request started a run: %v", store.outcomes)
			}
		})
	}
}

func TestEnrollMapsRegistryErrorsToStatus(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		audit  string
	}{
		{"not found", registry.ErrNotFound, 404, "rejected"},
		{"not enrollable", registry.ErrNotEnrollable, 409, "rejected"},
		{"already active", registry.ErrEnrollmentActive, 409, "rejected"},
		{"address not configured", registry.ErrAddressNotConfigured, 409, "rejected"},
		{"host key not confirmed", registry.ErrHostKeyNotConfirmed, 409, "rejected"},
		{"replayed delegation", registry.ErrReplay, 409, "rejected"},
		{"registry unavailable", errors.New("database down"), 503, "failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
			store.beginErr = tc.err
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+lifecycleNodeID+"/enroll", enrollBody, nodeauth.Manage))
			entries := store.auditEntries()
			if w.Code != tc.status || len(entries) == 0 || !strings.HasSuffix(entries[len(entries)-1], ":node.enroll:"+tc.audit) {
				t.Fatalf("status %d, want %d; audits %v", w.Code, tc.status, entries)
			}
			if len(store.outcomes) != 0 {
				t.Fatalf("failed start recorded a run: %v", store.outcomes)
			}
		})
	}
}

func TestEnrollRunsRecordFailureOutcomes(t *testing.T) {
	tests := []struct {
		name     string
		node     func(registry.Node) registry.Node
		authType string
		cred     string
		runner   preflightRunner
		latest   registry.Enrollment
		kubeFail bool
		step     string
		reason   string
	}{
		{"preflight blocked", nil, "password", "secret", blankRunner, registry.Enrollment{}, false,
			"preflight", "preflight blocked"},
		{"preflight probe fails", nil, "password", "secret", failingRunner, registry.Enrollment{}, false,
			"preflight", "probe failed"},
		{"address is not an IP", func(n registry.Node) registry.Node {
			n.InternalAddress = "worker.internal"
			return n
		}, "password", "secret", passingRunner, registry.Enrollment{}, false, "preflight", "requires an IP internal address"},
		{"address outside policy", func(n registry.Node) registry.Node {
			n.InternalAddress = "198.51.100.7"
			return n
		}, "password", "secret", passingRunner, registry.Enrollment{}, false, "preflight", ""},
		{"invalid private key", nil, "privateKey", "not a key", passingRunner, registry.Enrollment{}, false,
			"preflight", "invalid private key"},
		{"stale Node removal fails", nil, "password", "secret", passingRunner,
			registry.Enrollment{State: registry.JobFailed}, true, "preflight", "remove Node from an earlier failed run"},
		{"stale host cleanup fails", nil, "password", "secret", passingRunner,
			registry.Enrollment{State: registry.JobFailed}, false, "preflight", "clean up an earlier failed run"},
		{"join token fails", nil, "password", "secret", passingRunner, registry.Enrollment{}, true,
			"bootstrap", "issue join token"},
		{"bootstrap bundle missing", nil, "password", "secret", passingRunner, registry.Enrollment{}, false,
			"bootstrap", "read bootstrap bundle"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			node := enrollableNode()
			if tc.node != nil {
				node = tc.node(node)
			}
			handler, store, kube, key := setupLifecycle(t, node, tc.runner)
			store.latest = tc.latest
			kube.configure(tc.kubeFail, "", "")
			body := fmt.Sprintf(`{"address":"internal","user":"root","authType":%q,"credential":%q}`, tc.authType, tc.cred)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+lifecycleNodeID+"/enroll", body, nodeauth.Manage))
			if w.Code != http.StatusAccepted {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			outcome := store.awaitOutcome(t)
			if !strings.HasPrefix(outcome, "enroll:failed:"+tc.step+":") || !strings.Contains(outcome, tc.reason) {
				t.Fatalf("outcome %q, want failed at %s containing %q", outcome, tc.step, tc.reason)
			}
		})
	}
}

func TestEnrollPreflightRecordFailureFailsRun(t *testing.T) {
	handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
	store.identityErr = errors.New("database down")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+lifecycleNodeID+"/enroll", enrollBody, nodeauth.Manage))
	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	outcome := store.awaitOutcome(t)
	if !strings.HasPrefix(outcome, "enroll:failed:preflight:") || !strings.Contains(outcome, "database down") {
		t.Fatalf("outcome %q, want failed at preflight with the store error", outcome)
	}
}

func TestEnrollmentRoutesEnforcePermissionsAndAudit(t *testing.T) {
	const path = "/v1/nodes/" + lifecycleNodeID + "/enrollment"
	t.Run("enroll requires manage", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+lifecycleNodeID+"/enroll", enrollBody, nodeauth.Read))
		if w.Code != http.StatusForbidden || len(store.outcomes) != 0 {
			t.Fatalf("status %d, outcomes %v", w.Code, store.outcomes)
		}
	})
	t.Run("status requires read", func(t *testing.T) {
		handler, _, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Manage))
		if w.Code != http.StatusForbidden {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("status audit failure", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.latest = registry.Enrollment{ID: "job-1", NodeID: lifecycleNodeID, State: registry.JobPending}
		store.auditErr = errors.New("audit unavailable")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d", w.Code)
		}
	})
}

func TestAuthFromSecret(t *testing.T) {
	der, err := x509.MarshalPKCS8PrivateKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)))
	if err != nil {
		t.Fatal(err)
	}
	validKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	tests := []struct {
		name      string
		plaintext string
		authType  string
		wantErr   string
	}{
		{"password", "secret", "password", ""},
		{"private key", validKey, "privateKey", ""},
		{"invalid private key", "not a key", "privateKey", "invalid private key"},
		{"unknown auth type", "secret", "token", "unknown authentication type"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			secret, err := sealCredential([]byte(tc.plaintext))
			if err != nil {
				t.Fatal(err)
			}
			auth, cleanup, err := authFromSecret(secret, tc.authType)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("error %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || auth == nil {
				t.Fatalf("auth %v, error %v", auth, err)
			}
			cleanup()
		})
	}
	t.Run("cleared credential", func(t *testing.T) {
		secret, err := sealCredential([]byte("secret"))
		if err != nil {
			t.Fatal(err)
		}
		secret.clear()
		if _, _, err := authFromSecret(secret, "password"); err == nil {
			t.Fatal("cleared credential opened")
		}
	})
}

func TestEnrollmentStatusReadsLatestRun(t *testing.T) {
	const path = "/v1/nodes/" + lifecycleNodeID + "/enrollment"
	t.Run("invalid node ID", func(t *testing.T) {
		handler, _, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", "/v1/nodes/bad/enrollment", "", nodeauth.Read))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("body not empty", func(t *testing.T) {
		handler, _, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "{}", nodeauth.Read))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("no enrollment", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.latestErr = registry.ErrNoEnrollment
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusNotFound {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("registry unavailable", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.latestErr = errors.New("database down")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("returns the run", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.latest = registry.Enrollment{ID: "job-1", NodeID: lifecycleNodeID, State: registry.JobFailed, Step: "bootstrap", Reason: "ssh unavailable"}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		var got registry.Enrollment
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode %q: %v", w.Body.String(), err)
		}
		entries := store.auditEntries()
		if w.Code != http.StatusOK || got.State != registry.JobFailed || got.Step != "bootstrap" ||
			len(entries) != 1 || !strings.HasSuffix(entries[0], ":node.enrollment.read:success") {
			t.Fatalf("status %d, run %+v, audits %v", w.Code, got, entries)
		}
	})
}

func TestDecommissionRejectsMalformedRequests(t *testing.T) {
	long := strings.Repeat("r", 257)
	tests := []struct {
		name        string
		path        string
		contentType string
		body        string
		status      int
	}{
		{"invalid node ID", "/v1/nodes/NOT-AN-ID/decommission", "", `{}`, 400},
		{"wrong content type", "", "text/plain", `{}`, 415},
		{"invalid JSON", "", "", `{`, 400},
		{"trailing data", "", "", `{}{}`, 400},
		{"blank user", "", "", `{"user":" ","authType":"password","credential":"s"}`, 400},
		{"missing credential", "", "", `{"user":"root","authType":"password"}`, 400},
		{"oversized credential", "", "",
			`{"user":"root","authType":"password","credential":"` + strings.Repeat("s", 12001) + `"}`, 400},
		{"override reason too long", "", "", `{"override":true,"overrideReason":"` + long + `"}`, 400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
			path := tc.path
			if path == "" {
				path = "/v1/nodes/" + lifecycleNodeID + "/decommission"
			}
			req := request(t, key, "POST", path, tc.body, nodeauth.Manage)
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if len(store.outcomes) != 0 {
				t.Fatalf("rejected request started a run: %v", store.outcomes)
			}
		})
	}
}

func TestDrainStatusReadsLatestDrain(t *testing.T) {
	const path = "/v1/nodes/" + lifecycleNodeID + "/drain"
	t.Run("no drain", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.drainErr = registry.ErrNoDrain
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusNotFound {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("registry unavailable", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.drainErr = errors.New("database down")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("running drain", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.drain = registry.DrainJob{ID: "job-1", NodeID: lifecycleNodeID, State: "running"}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d", w.Code)
		}
		var got registry.DrainJob
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.State != "running" || got.ID != "job-1" {
			t.Fatalf("drain %+v", got)
		}
	})
}

func TestNodeHistoryReportsStoreFailures(t *testing.T) {
	const path = "/v1/nodes/" + lifecycleNodeID + "/history"
	t.Run("enrollment listing fails", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.listErr = errors.New("db down")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("report read fails", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.reportErr = errors.New("db down")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d", w.Code)
		}
	})
}

func TestNodeHistoryReturnsEnrollmentsAndPreflight(t *testing.T) {
	const path = "/v1/nodes/" + lifecycleNodeID + "/history"
	t.Run("enrollments and report", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.enrollments = []registry.Enrollment{{ID: "enr-2"}, {ID: "enr-1"}}
		store.report = preflight.Report{}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d", w.Code)
		}
		var got nodeHistory
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Enrollments) != 2 || got.Preflight == nil {
			t.Fatalf("history %+v", got)
		}
	})
	t.Run("no preflight report yet", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.reportErr = registry.ErrNoReport
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d", w.Code)
		}
		var got nodeHistory
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Preflight != nil {
			t.Fatalf("preflight %+v, want none", got.Preflight)
		}
	})
	t.Run("registry unavailable", func(t *testing.T) {
		handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
		store.reportErr = errors.New("database down")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", path, "", nodeauth.Read))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d", w.Code)
		}
	})
}

func TestDecommissionMapsRegistryErrorsToStatus(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		audit  string
	}{
		{"replayed delegation", registry.ErrReplay, 409, "rejected"},
		{"registry unavailable", errors.New("database down"), 503, "failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, _, key := setupLifecycle(t, enrollableNode(), passingRunner)
			store.beginErr = tc.err
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+lifecycleNodeID+"/decommission", `{"user":"root","authType":"password","credential":"s"}`, nodeauth.Manage))
			entries := store.auditEntries()
			if w.Code != tc.status || len(entries) == 0 || !strings.HasSuffix(entries[len(entries)-1], ":node.decommission:"+tc.audit) {
				t.Fatalf("status %d, want %d; audits %v", w.Code, tc.status, entries)
			}
		})
	}
}

const (
	dataTierPod = `{"items":[{"metadata":{"name":"db-0","namespace":"data","labels":{"app.kubernetes.io/component":"database"}},` +
		`"spec":{"nodeName":"worker"},"status":{"phase":"Running"}}]}`
	mirroredDataTierPod = `{"items":[{"metadata":{"name":"db-0","namespace":"data","labels":{"app.kubernetes.io/component":"database"},` +
		`"annotations":{"kubernetes.io/config.mirror":"x"}},"spec":{"nodeName":"worker"},"status":{"phase":"Running"}}]}`
	unmanagedPod = `{"items":[{"metadata":{"name":"loose","namespace":"default","labels":{}},` +
		`"spec":{"nodeName":"worker"},"status":{"phase":"Running"}}]}`
)

func TestDecommissionRunsReportOutcomes(t *testing.T) {
	const creds = `"user":"root","authType":"password","credential":"secret"`
	etcdServer := func(name string) string {
		return `{"metadata":{"name":"` + name + `","labels":{"node-role.kubernetes.io/etcd":"true"}}}`
	}
	nodeList := func(items ...string) string {
		return `{"items":[` + strings.Join(items, ",") + `]}`
	}
	tests := []struct {
		name     string
		body     string
		nodes    string
		pods     string
		kubeFail bool
		step     string
		reason   string
		wantCall string
	}{
		{"data-tier guard refuses", `{` + creds + `}`, "", dataTierPod, false, "guard", "data-tier pod", ""},
		{"override skips data-tier guard", `{"override":true,"overrideReason":"maintenance",` + creds + `}`, "", mirroredDataTierPod,
			false, "uninstall", "ssh unavailable", "PATCH /api/v1/nodes/worker"},
		{"unmanaged pod blocks drain", `{` + creds + `}`, "", unmanagedPod, false, "drain", "unmanaged pod", ""},
		{"pod listing fails", `{` + creds + `}`, "", "", true, "guard", "list nodes", ""},
		{"server quorum refuses removal", `{` + creds + `}`,
			nodeList(etcdServer("worker"), etcdServer("s2"), etcdServer("s3")), "", false, "guard", "cannot be removed", ""},
		{"override cannot bypass server quorum", `{"override":true,"overrideReason":"maintenance",` + creds + `}`,
			nodeList(etcdServer("worker"), etcdServer("s2"), etcdServer("s3")), mirroredDataTierPod, false, "guard", "cannot be removed", ""},
		{"server quorum allows removal of one of four", `{` + creds + `}`,
			nodeList(etcdServer("worker"), etcdServer("s2"), etcdServer("s3"), etcdServer("s4")), "", false,
			"uninstall", "ssh unavailable", "PATCH /api/v1/nodes/worker"},
		{"uninstall reaches SSH", `{` + creds + `}`, "", "", false, "uninstall", "ssh unavailable", ""},
		{"uninstall rejects key", `{"user":"root","authType":"privateKey","credential":"not a key"}`, "", "", false,
			"uninstall", "prepare SSH credential", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, kube, key := setupLifecycle(t, enrollableNode(), passingRunner)
			kube.configure(tc.kubeFail, tc.nodes, tc.pods)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+lifecycleNodeID+"/decommission", tc.body, nodeauth.Manage))
			if w.Code != http.StatusAccepted {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			outcome := store.awaitOutcome(t)
			if !strings.HasPrefix(outcome, "decommission:"+tc.step+":") || !strings.Contains(outcome, tc.reason) {
				t.Fatalf("outcome %q, want step %q containing %q", outcome, tc.step, tc.reason)
			}
			if tc.wantCall != "" && !containsString(kube.calls(), tc.wantCall) {
				t.Fatalf("kube calls %v, want %q", kube.calls(), tc.wantCall)
			}
		})
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func readyNodeJSON(name string, unschedulable bool) string {
	heartbeat := time.Now().UTC().Format(time.RFC3339)
	return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"unschedulable":%t},"status":{"conditions":[{"type":"Ready","status":"True","lastHeartbeatTime":%q}],`+
		`"capacity":{"cpu":"4","memory":"8Gi"},"allocatable":{"cpu":"3900m","memory":"7Gi"},"nodeInfo":{"kubeletVersion":"v1.31.0"}}}`,
		name, unschedulable, heartbeat)
}

func registeredNode(id, name, state string) registry.Node {
	return registry.Node{ID: id, Input: registry.Input{Name: name, InternalAddress: "192.0.2.5", SSHPort: 22, Role: "agent"}, State: state}
}

func TestMonitoringReportsClusterState(t *testing.T) {
	handler, store, kube, key := setupLifecycle(t, enrollableNode(), passingRunner)
	store.nodes = []registry.Node{
		registeredNode(strings.Repeat("a", 32), "worker", "enrolled"),
		registeredNode(strings.Repeat("b", 32), "cordoned", "enrolled"),
		registeredNode(strings.Repeat("c", 32), "absent", "enrolled"),
	}
	nodes := "{\"items\":[" + readyNodeJSON("worker", false) + "," + readyNodeJSON("cordoned", true) + "," + readyNodeJSON("stray", false) + "]}"
	pods := `{"items":[` +
		`{"metadata":{"name":"a","namespace":"default"},"spec":{"nodeName":"worker"},"status":{"phase":"Running"}},` +
		`{"metadata":{"name":"b","namespace":"default"},"spec":{"nodeName":"worker"},"status":{"phase":"Running"}}]}`
	kube.configure(false, nodes, pods)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "GET", "/v1/monitoring/nodes", "", nodeauth.Read))
	var got struct {
		ClusterAvailable bool            `json:"clusterAvailable"`
		Nodes            []monitoredNode `json:"nodes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	byName := map[string]monitoredNode{}
	for _, n := range got.Nodes {
		byName[n.Name] = n
	}
	worker, cordoned, absent, stray := byName["worker"], byName["cordoned"], byName["absent"], byName["stray"]
	if w.Code != http.StatusOK || !got.ClusterAvailable || len(got.Nodes) != 4 {
		t.Fatalf("status %d, body %s", w.Code, w.Body.String())
	}
	if worker.Status != "ok" || worker.CPUCapacity != "4" || worker.MemoryAllocatable != "7Gi" ||
		worker.KubernetesVersion != "v1.31.0" || worker.PodCount != 2 || worker.LastCheck == nil {
		t.Fatalf("worker %+v", worker)
	}
	if !cordoned.Cordoned || cordoned.Reason != "node is cordoned" {
		t.Fatalf("cordoned %+v", cordoned)
	}
	if absent.Status != "unknown" || absent.Reason != "not present in the cluster" {
		t.Fatalf("absent %+v", absent)
	}
	if stray.EnrollmentState != "unregistered" {
		t.Fatalf("stray %+v", stray)
	}
}

func TestMonitoringReportsClusterFailureAndPagesRegistry(t *testing.T) {
	handler, store, kube, key := setupLifecycle(t, enrollableNode(), passingRunner)
	for i := range 201 {
		store.nodes = append(store.nodes, registeredNode(fmt.Sprintf("%032x", i+1), fmt.Sprintf("node-%03d", i), "enrolled"))
	}
	kube.configure(true, "", "")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "GET", "/v1/monitoring/nodes", "", nodeauth.Read))
	var got struct {
		ClusterAvailable bool            `json:"clusterAvailable"`
		ClusterError     string          `json:"clusterError"`
		Nodes            []monitoredNode `json:"nodes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if w.Code != http.StatusOK || got.ClusterAvailable || got.ClusterError != "cluster API unavailable" || len(got.Nodes) != 201 {
		t.Fatalf("status %d, clusterError %q, %d nodes", w.Code, got.ClusterError, len(got.Nodes))
	}
	for _, n := range got.Nodes {
		if n.Status != "unknown" {
			t.Fatalf("node %s status %s, want unknown", n.Name, n.Status)
		}
	}
}
