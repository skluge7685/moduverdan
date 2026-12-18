package api

import (
	"testing"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
)

func TestDataServicesDerivesTierRoles(t *testing.T) {
	observation := enroll.NodeObservation{ControlPlane: true, Pods: []enroll.PodSummary{
		{Namespace: dataPodNamespace, Name: "postgres-1", Role: "primary"},
		{Namespace: dataPodNamespace, Name: "nats-0"},
		{Namespace: "apps", Name: "postgres-2", Role: "replica"},
		{Namespace: dataPodNamespace, Name: "postgres-x", Role: "replica"},
	}}
	services := dataServices(observation)
	if len(services) != 3 || services[0].Name != "etcd" || services[0].Role != "member" ||
		services[1].Name != "PostgreSQL" || services[1].Pod != "postgres-1" || services[1].Role != "primary" ||
		services[2].Name != "NATS" || services[2].Role != "JetStream peer" {
		t.Fatalf("services %+v", services)
	}
}

func TestDataServicesReportsReplicaAndUnknownPostgresRole(t *testing.T) {
	observation := enroll.NodeObservation{Pods: []enroll.PodSummary{
		{Namespace: dataPodNamespace, Name: "postgres-2", Role: "replica"},
		{Namespace: dataPodNamespace, Name: "postgres-3"},
	}}
	services := dataServices(observation)
	if len(services) != 2 || services[0].Role != "replica" || services[1].Role != "unknown" {
		t.Fatalf("postgres roles %+v", services)
	}
}
