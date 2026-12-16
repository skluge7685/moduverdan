package enroll

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	dsPod     = `{"metadata":{"name":"ds","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet"}]},"status":{"phase":"Running"}}`
	mirrorPod = `{"metadata":{"name":"static","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"x"}},"status":{"phase":"Running"}}`
	donePod   = `{"metadata":{"name":"job","namespace":"default","ownerReferences":[{"kind":"Job"}]},"status":{"phase":"Succeeded"}}`
	webPod    = `{"metadata":{"name":"web","namespace":"default","ownerReferences":[{"kind":"ReplicaSet"}]},"status":{"phase":"Running"}}`
	dbPod     = `{"metadata":{"name":"postgres","namespace":"data","labels":{"app.kubernetes.io/component":"database"},"ownerReferences":[{"kind":"StatefulSet"}]},"status":{"phase":"Running"}}`
	barePod   = `{"metadata":{"name":"loose","namespace":"default"},"status":{"phase":"Running"}}`
)

func podListJSON(pods ...string) string {
	return `{"items":[` + strings.Join(pods, ",") + `]}`
}

func fastDrainPolling(t *testing.T) {
	t.Helper()
	previous := drainPollInterval
	drainPollInterval = time.Millisecond
	t.Cleanup(func() { drainPollInterval = previous })
}

func TestDrainEvictsWorkloadsAndRetriesPodDisruptionBudget(t *testing.T) {
	fastDrainPolling(t)
	var mu sync.Mutex
	evicted := false
	refusals := 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
			if !strings.Contains(r.URL.RawQuery, "spec.nodeName%3Dmodurivon-2") {
				t.Errorf("pod list not scoped to node: %s", r.URL.RawQuery)
			}
			if evicted {
				_, _ = w.Write([]byte(podListJSON(dsPod, mirrorPod, donePod)))
				return
			}
			_, _ = w.Write([]byte(podListJSON(dsPod, mirrorPod, donePod, webPod)))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/default/pods/web/eviction":
			if refusals > 0 {
				refusals--
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			evicted = true
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	cluster := &Cluster{base: server.URL, token: "token", client: server.Client()}
	if err := cluster.Drain(context.Background(), "modurivon-2"); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if !evicted || refusals != 0 {
		t.Fatalf("evicted=%v refusals left=%d; want the PDB refusal retried and web evicted", evicted, refusals)
	}
}

func TestDrainRefusesUnmanagedPod(t *testing.T) {
	fastDrainPolling(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unmanaged pod must not be evicted: %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(podListJSON(barePod)))
	}))
	defer server.Close()
	cluster := &Cluster{base: server.URL, token: "token", client: server.Client()}
	if err := cluster.Drain(context.Background(), "modurivon-2"); err == nil || !strings.Contains(err.Error(), "unmanaged pod") {
		t.Fatalf("Drain error = %v; want unmanaged pod refusal", err)
	}
}

func TestCheckDataTierRefusesRunningDataPod(t *testing.T) {
	tests := []struct {
		name    string
		pods    string
		refused bool
	}{
		{"running data-tier pod", podListJSON(webPod, dbPod), true},
		{"finished data-tier pod", podListJSON(donePod), false},
		{"no data-tier pod", podListJSON(webPod, dsPod), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.pods))
			}))
			defer server.Close()
			cluster := &Cluster{base: server.URL, token: "token", client: server.Client()}
			err := cluster.CheckDataTier(context.Background(), "modurivon-2")
			if (err != nil) != tc.refused {
				t.Fatalf("CheckDataTier error = %v; refused want %v", err, tc.refused)
			}
		})
	}
}

func TestCheckServerQuorumKeepsOddMajority(t *testing.T) {
	server := func(name string) string {
		return `{"metadata":{"name":"` + name + `","labels":{"node-role.kubernetes.io/etcd":"true"}}}`
	}
	agent := `{"metadata":{"name":"worker","labels":{}}}`
	tests := []struct {
		name    string
		nodes   []string
		target  string
		refused bool
	}{
		{"agent always passes", []string{server("s1"), server("s2"), server("s3"), agent}, "worker", false},
		{"three servers cannot lose one", []string{server("s1"), server("s2"), server("s3")}, "s1", true},
		{"four servers can lose one", []string{server("s1"), server("s2"), server("s3"), server("s4")}, "s1", false},
		{"five servers cannot lose one", []string{server("s1"), server("s2"), server("s3"), server("s4"), server("s5")}, "s1", true},
		{"two servers cannot lose one", []string{server("s1"), server("s2")}, "s1", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"items":[` + strings.Join(tc.nodes, ",") + `]}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			cluster := &Cluster{base: srv.URL, token: "token", client: srv.Client()}
			err := cluster.CheckServerQuorum(context.Background(), tc.target)
			if (err != nil) != tc.refused {
				t.Fatalf("CheckServerQuorum error = %v; refused want %v", err, tc.refused)
			}
		})
	}
}
