package api

import (
	"testing"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
)

func TestDataServicesDerivesTierRoles(t *testing.T) {
	observation := enroll.NodeObservation{ControlPlane: true, Pods: []enroll.PodSummary{
		{Namespace: dataPodNamespace, Name: "postgres-0"},
		{Namespace: dataPodNamespace, Name: "nats-0"},
		{Namespace: "apps", Name: "postgres-1"},
		{Namespace: dataPodNamespace, Name: "postgres-x"},
	}}
	single := dataServices(observation, 1)
	if len(single) != 3 || single[0].Name != "etcd" || single[0].Role != "member" ||
		single[1].Name != "PostgreSQL" || single[1].Pod != "postgres-0" || single[1].Role != "primary" ||
		single[2].Name != "NATS" || single[2].Role != "JetStream peer" {
		t.Fatalf("single instance services %+v", single)
	}
	replicated := dataServices(observation, 2)
	if replicated[1].Role != "instance" {
		t.Fatalf("postgres role %q with two instances, want instance", replicated[1].Role)
	}
	worker := dataServices(enroll.NodeObservation{Pods: []enroll.PodSummary{{Namespace: dataPodNamespace, Name: "nats-1"}}}, 1)
	if len(worker) != 1 || worker[0].Name != "NATS" {
		t.Fatalf("worker services %+v", worker)
	}
}

func TestCountDataPodsCountsOnlyPlatformStatefulSetPods(t *testing.T) {
	observed := map[string]enroll.NodeObservation{
		"a": {Pods: []enroll.PodSummary{{Namespace: dataPodNamespace, Name: "postgres-0"}, {Namespace: "apps", Name: "postgres-0"}}},
		"b": {Pods: []enroll.PodSummary{{Namespace: dataPodNamespace, Name: "postgres-x"}}},
	}
	if got := countDataPods(observed, "postgres"); got != 1 {
		t.Fatalf("postgres pods %d, want 1", got)
	}
}
