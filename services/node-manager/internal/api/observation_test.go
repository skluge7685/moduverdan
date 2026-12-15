package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

func TestObserveHostKeyRequiresPermissionAndAuditsOperation(t *testing.T) {
	id := strings.Repeat("a", 32)
	path := "/v1/nodes/" + id + "/observe-host-key"
	for _, tc := range []struct {
		name, path, body string
		perms            []string
		node             registry.Node
		beginErr         error
		completeErr      error
		wantStatus       int
		wantStarted      int
		wantOutcome      string
	}{
		{"success", path, `{"address":"internal"}`, []string{nodeauth.Manage}, registry.Node{Input: registry.Input{InternalAddress: "node.example", SSHPort: 22}}, nil, nil, 200, 1, "success"},
		{"missing external", path, `{"address":"external"}`, []string{nodeauth.Manage}, registry.Node{}, nil, nil, 502, 1, "failed"},
		{"blocked address", path, `{"address":"internal"}`, []string{nodeauth.Manage}, registry.Node{Input: registry.Input{InternalAddress: "127.0.0.1", SSHPort: 22}}, nil, nil, 502, 1, "failed"},
		{"audit failure", path, `{"address":"internal"}`, []string{nodeauth.Manage}, registry.Node{Input: registry.Input{InternalAddress: "192.0.2.5", SSHPort: 22}}, nil, errors.New("audit unavailable"), 503, 1, "success"},
		{"not found", path, `{"address":"internal"}`, []string{nodeauth.Manage}, registry.Node{}, registry.ErrNotFound, nil, 404, 1, ""},
		{"replay", path, `{"address":"internal"}`, []string{nodeauth.Manage}, registry.Node{}, registry.ErrReplay, nil, 409, 1, ""},
		{"database failure", path, `{"address":"internal"}`, []string{nodeauth.Manage}, registry.Node{}, errors.New("database down"), nil, 503, 1, ""},
		{"read only", path, `{"address":"internal"}`, []string{nodeauth.Read}, registry.Node{}, nil, nil, 403, 0, ""},
		{"bad id", "/v1/nodes/bad/observe-host-key", `{"address":"internal"}`, []string{nodeauth.Manage}, registry.Node{}, nil, nil, 400, 0, ""},
		{"unknown field", path, `{"address":"internal","host":"other"}`, []string{nodeauth.Manage}, registry.Node{}, nil, nil, 400, 0, ""},
		{"invalid selection", path, `{"address":"other"}`, []string{nodeauth.Manage}, registry.Node{}, nil, nil, 400, 0, ""},
		{"trailing data", path, `{"address":"internal"}{}`, []string{nodeauth.Manage}, registry.Node{}, nil, nil, 400, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, key := setup(t)
			store.observeNode, store.observeErr, store.completeErr = tc.node, tc.beginErr, tc.completeErr
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, http.MethodPost, tc.path, tc.body, tc.perms...))
			if w.Code != tc.wantStatus || store.observed != tc.wantStarted || store.completed != tc.wantOutcome {
				t.Fatalf("status=%d started=%d outcome=%q body=%s", w.Code, store.observed, store.completed, w.Body.String())
			}
			if tc.wantStatus == 200 && !strings.Contains(w.Body.String(), `"fingerprint":"SHA256:test-fingerprint"`) {
				t.Fatalf("missing fingerprint: %s", w.Body.String())
			}
		})
	}
}
