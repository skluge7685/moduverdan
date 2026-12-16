package enroll

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestListNodesReportsReadyStateAndPodCounts(t *testing.T) {
	heartbeat := time.Now().UTC().Format(time.RFC3339)
	renewed := time.Now().UTC().Format(time.RFC3339Nano)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/nodes":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"agent-1"},"spec":{"unschedulable":true},
				"status":{"conditions":[{"type":"Ready","status":"True","lastHeartbeatTime":"` + heartbeat + `"},
				{"type":"MemoryPressure","status":"False"}],"capacity":{"cpu":"4","memory":"8Gi"},
				"allocatable":{"cpu":"3900m","memory":"7Gi"},"nodeInfo":{"kubeletVersion":"v1.37.3+k3s1"}}}]}`))
		case "/apis/coordination.k8s.io/v1/namespaces/kube-node-lease/leases":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"agent-1"},"spec":{"renewTime":"` + renewed + `"}}]}`))
		case "/api/v1/pods":
			if r.URL.Query().Get("fieldSelector") != "status.phase!=Succeeded,status.phase!=Failed" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"items":[{"spec":{"nodeName":"agent-1"}},{"spec":{"nodeName":"agent-1"}},{"spec":{"nodeName":"other"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	cluster, err := NewCluster(server.URL, caPEM, "token")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := cluster.ListNodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 {
		t.Fatalf("nodes=%d, want 1", len(nodes))
	}
	node := nodes[0]
	if node.Name != "agent-1" || node.ReadyStatus != "True" || !node.Unschedulable || node.PodCount != 2 ||
		node.KubeletVersion != "v1.37.3+k3s1" || node.Allocatable["memory"] != "7Gi" || node.Conditions["MemoryPressure"] != "False" ||
		node.ReadyHeartbeat.IsZero() || node.LeaseRenewed.IsZero() {
		t.Fatalf("unexpected observation %+v", node)
	}
}

func TestListNodesMarksEtcdServersAsControlPlane(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"server-1","labels":{"node-role.kubernetes.io/etcd":"true"}},
				"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`))
		case "/apis/coordination.k8s.io/v1/namespaces/kube-node-lease/leases", "/api/v1/pods":
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	cluster, err := NewCluster(server.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), "token")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := cluster.ListNodes(context.Background())
	if err != nil || len(nodes) != 1 || !nodes[0].ControlPlane {
		t.Fatalf("nodes = %+v, err = %v; want one control-plane node", nodes, err)
	}
}
