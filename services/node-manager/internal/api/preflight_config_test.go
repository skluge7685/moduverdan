package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
)

func TestPreflightRequiresClusterConfigurationAndJSON(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := target.NewPolicy([]netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
		[]netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")}, []netip.Prefix{netip.MustParsePrefix("10.43.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{}
	handler, err := New(store, public, policy, fakeResolver{}, slog.New(slog.NewTextHandler(io.Discard, nil)), "", "registry.example", EnrollmentConfig{})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/nodes/" + strings.Repeat("a", 32) + "/preflight"
	body := `{"address":"internal","user":"root","authType":"password","credential":"example"}`
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, private, http.MethodPost, path, body, nodeauth.Manage))
	if w.Code != http.StatusServiceUnavailable || store.preflightStarted != 0 {
		t.Fatalf("disabled preflight status=%d started=%d", w.Code, store.preflightStarted)
	}
	handler, store, private = setup(t)
	r := request(t, private, http.MethodPost, path, body, nodeauth.Manage)
	r.Header.Set("Content-Type", "text/plain")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType || store.preflightStarted != 0 {
		t.Fatalf("invalid media type status=%d started=%d", w.Code, store.preflightStarted)
	}
}
