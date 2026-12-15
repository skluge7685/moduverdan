package enroll

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeCanaryAPI answers the pod and namespace calls RunCanary makes. The
// client pod ends in clientPhase.
func fakeCanaryAPI(t *testing.T, clientPhase string) (*Cluster, *fakeCanaryState) {
	t.Helper()
	state := &fakeCanaryState{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pods"):
			var body struct {
				Spec struct {
					NodeName string `json:"nodeName"`
				} `json:"spec"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			state.nodeNames = append(state.nodeNames, body.Spec.NodeName)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/server"):
			_, _ = w.Write([]byte(`{"status":{"phase":"Running","podIP":"10.42.0.7"}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/client"):
			_, _ = w.Write([]byte(`{"status":{"phase":"` + clientPhase + `"}}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/canary-"):
			state.deleted = true
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return &Cluster{base: srv.URL, token: "test", client: srv.Client()}, state
}

type fakeCanaryState struct {
	mu        sync.Mutex
	nodeNames []string
	deleted   bool
}

func TestRunCanaryPinsPodsToNodeAndCleansUp(t *testing.T) {
	cluster, state := fakeCanaryAPI(t, "Succeeded")
	if err := cluster.RunCanary(context.Background(), "modurivon-2"); err != nil {
		t.Fatalf("RunCanary() error = %v", err)
	}
	if len(state.nodeNames) != 2 || state.nodeNames[0] != "modurivon-2" || state.nodeNames[1] != "modurivon-2" {
		t.Fatalf("pods were not pinned to the node: %v", state.nodeNames)
	}
	if !state.deleted {
		t.Fatal("canary namespace was not deleted")
	}
}

func TestRunCanaryFailsWhenClientCheckFails(t *testing.T) {
	cluster, state := fakeCanaryAPI(t, "Failed")
	if err := cluster.RunCanary(context.Background(), "modurivon-2"); err == nil {
		t.Fatal("RunCanary() error = nil, want failure")
	}
	if !state.deleted {
		t.Fatal("canary namespace was not deleted after failure")
	}
}
