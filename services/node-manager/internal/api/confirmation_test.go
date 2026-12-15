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

func TestConfirmHostKeyRequiresExplicitValidFingerprintAndPermission(t *testing.T) {
	id := strings.Repeat("a", 32)
	path := "/v1/nodes/" + id + "/confirm-host-key"
	fingerprint := "SHA256:" + strings.Repeat("A", 43)
	body := `{"address":"internal","fingerprint":"` + fingerprint + `"}`
	for _, tc := range []struct {
		name, path, body string
		perms            []string
		storeErr         error
		wantStatus       int
		wantCalls        int
	}{
		{"success", path, body, []string{nodeauth.Manage}, nil, 200, 1},
		{"read only", path, body, []string{nodeauth.Read}, nil, 403, 0},
		{"invalid ID", "/v1/nodes/bad/confirm-host-key", body, []string{nodeauth.Manage}, nil, 400, 0},
		{"invalid fingerprint", path, `{"address":"internal","fingerprint":"SHA256:no"}`, []string{nodeauth.Manage}, nil, 400, 0},
		{"invalid address", path, strings.Replace(body, "internal", "other", 1), []string{nodeauth.Manage}, nil, 400, 0},
		{"extra content", path, body + "{}", []string{nodeauth.Manage}, nil, 400, 0},
		{"unknown field", path, `{"address":"internal","credential":"secret"}`, []string{nodeauth.Manage}, nil, 400, 0},
		{"not found", path, body, []string{nodeauth.Manage}, registry.ErrNotFound, 404, 1},
		{"missing address", path, body, []string{nodeauth.Manage}, registry.ErrAddressNotConfigured, 422, 1},
		{"replay", path, body, []string{nodeauth.Manage}, registry.ErrReplay, 409, 1},
		{"database failure", path, body, []string{nodeauth.Manage}, errors.New("db down"), 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, key := setup(t)
			store.confirmErr = tc.storeErr
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, http.MethodPost, tc.path, tc.body, tc.perms...))
			if w.Code != tc.wantStatus || store.confirmed != tc.wantCalls {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, store.confirmed, w.Body.String())
			}
			if tc.wantStatus == 200 && !strings.Contains(w.Body.String(), fingerprint) {
				t.Fatalf("confirmed fingerprint missing: %s", w.Body.String())
			}
		})
	}
}
