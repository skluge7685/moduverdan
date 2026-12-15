package enroll

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeleteNodeTreatsMissingNodeAsRemoved(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/nodes/modurivon-2" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	cluster := &Cluster{base: server.URL, token: "token", client: server.Client()}
	if err := cluster.DeleteNode(context.Background(), "modurivon-2"); err != nil {
		t.Fatalf("DeleteNode on a missing Node: %v", err)
	}
}

func TestDeleteNodeReportsOtherFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	cluster := &Cluster{base: server.URL, token: "token", client: server.Client()}
	if err := cluster.DeleteNode(context.Background(), "modurivon-2"); err == nil {
		t.Fatal("DeleteNode returned nil for a 403 response")
	}
}
