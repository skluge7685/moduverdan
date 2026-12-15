package enroll

import (
	"context"
	"io"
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

func TestCordonAndUncordonPatchUnschedulable(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(*Cluster) error
		want string
	}{
		{"cordon", func(c *Cluster) error { return c.Cordon(context.Background(), "modurivon-2") }, `{"spec":{"unschedulable":true}}`},
		{"uncordon", func(c *Cluster) error { return c.Uncordon(context.Background(), "modurivon-2") }, `{"spec":{"unschedulable":false}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.Method != http.MethodPatch || r.URL.Path != "/api/v1/nodes/modurivon-2" ||
					r.Header.Get("Content-Type") != "application/merge-patch+json" || string(body) != tc.want {
					t.Errorf("unexpected request %s %s %s %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"), body)
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			cluster := &Cluster{base: server.URL, token: "token", client: server.Client()}
			if err := tc.call(cluster); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
		})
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
