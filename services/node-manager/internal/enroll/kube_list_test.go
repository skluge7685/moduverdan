package enroll

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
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
				{"type":"MemoryPressure","status":"False","reason":"KubeletHasSufficientMemory","message":"kubelet has sufficient memory available","lastTransitionTime":"2024-05-01T10:00:00Z"}],"capacity":{"cpu":"4","memory":"8Gi"},
				"allocatable":{"cpu":"3900m","memory":"7Gi"},"nodeInfo":{"kubeletVersion":"v1.37.3+k3s1"}}}]}`))
		case "/apis/coordination.k8s.io/v1/namespaces/kube-node-lease/leases":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"agent-1"},"spec":{"renewTime":"` + renewed + `"}}]}`))
		case "/api/v1/pods":
			if r.URL.Query().Get("fieldSelector") != "status.phase!=Succeeded,status.phase!=Failed" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"items":[` +
				`{"metadata":{"name":"web","namespace":"apps","creationTimestamp":"2024-05-01T10:00:00Z"},"spec":{"nodeName":"agent-1"},` +
				`"status":{"phase":"Running","containerStatuses":[{"ready":true,"restartCount":3,"state":{}},{"ready":false,"restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}},` +
				`{"metadata":{"name":"job","namespace":"apps"},"spec":{"nodeName":"agent-1"},"status":{"phase":"Pending"}},` +
				`{"metadata":{"name":"other","namespace":"apps"},"spec":{"nodeName":"other"},"status":{"phase":"Running"}}]}`))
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
	if node.ConditionDetails[1].Reason != "KubeletHasSufficientMemory" || node.ConditionDetails[1].Message == "" || node.ConditionDetails[1].LastTransitionTime.IsZero() {
		t.Fatalf("condition details not kept: %+v", node.ConditionDetails)
	}
	web := node.Pods[0]
	if web.Namespace != "apps" || web.Name != "web" || web.Phase != "Running" || web.Reason != "CrashLoopBackOff" ||
		web.Ready != 1 || web.Containers != 2 || web.Restarts != 4 || web.CreatedAt.IsZero() {
		t.Fatalf("unexpected pod %+v", web)
	}
	if job := node.Pods[1]; job.Name != "job" || job.Phase != "Pending" || job.Containers != 0 {
		t.Fatalf("unexpected pod %+v", job)
	}
}

func TestListNodeUsageAndEventsGroupByNode(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/apis/metrics.k8s.io/v1beta1/nodes":
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"agent-1"},"usage":{"cpu":"250m","memory":"1523Mi"}}]}`))
		case "/api/v1/events":
			if r.URL.Query().Get("fieldSelector") != "involvedObject.kind=Node" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			items := []string{}
			for i := 0; i < 7; i++ {
				items = append(items, `{"involvedObject":{"name":"agent-1"},"type":"Normal","reason":"R`+
					string(rune('a'+i))+`","message":"m","count":1,"lastTimestamp":"2024-05-01T10:0`+string(rune('0'+i))+`:00Z"}`)
			}
			items = append(items, `{"involvedObject":{"name":"agent-2"},"type":"Warning","reason":"Late","message":"x","count":3,"eventTime":"2024-05-01T11:00:00Z"}`)
			_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `]}`))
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
	usage, err := cluster.ListNodeUsage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := usage["agent-1"]; got.CPU != "250m" || got.Memory != "1523Mi" {
		t.Fatalf("usage %+v", got)
	}
	events, err := cluster.ListNodeEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(events["agent-1"]) != maxNodeEvents {
		t.Fatalf("agent-1 events=%d, want %d", len(events["agent-1"]), maxNodeEvents)
	}
	if newest := events["agent-1"][0]; newest.Reason != "Rg" {
		t.Fatalf("newest event %+v, want Rg", newest)
	}
	if late := events["agent-2"]; len(late) != 1 || late[0].Reason != "Late" || late[0].Count != 3 || late[0].LastSeen.IsZero() {
		t.Fatalf("agent-2 events %+v", late)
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
