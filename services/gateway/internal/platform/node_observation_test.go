package platform

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
)

func TestNodeObservationProxyUsesRegisteredPathAndDelegation(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		actor, err := nodeauth.Verify(public, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
			r.Method, r.URL.RequestURI(), body, time.Now())
		if err != nil || actor.Subject != "admin" || !actor.Can(nodeauth.Manage) ||
			r.URL.Path != "/v1/nodes/"+id+"/observe-host-key" {
			t.Errorf("unexpected delegated request: %s %#v %v", r.URL.Path, actor, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	handler := nodeProxy(target, backend.Client(), private, "https://shell.example", slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/api/admin/nodes/" + id + "/observe-host-key", http.StatusNoContent},
		{"/api/admin/nodes/invalid/observe-host-key", http.StatusBadRequest},
		{"/api/admin/nodes/" + id + "/other", http.StatusBadRequest},
	} {
		r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"address":"internal"}`))
		r.Header.Set("Origin", "https://shell.example")
		r = r.WithContext(context.WithValue(r.Context(), userContextKey{}, User{Subject: "admin", Roles: []string{"platform-admin"}}))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s: status=%d body=%s", tc.path, w.Code, w.Body.String())
		}
	}
}
