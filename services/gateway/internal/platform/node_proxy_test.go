package platform

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
)

func TestNodeProxyEnforcesPermissionsAndSignsExactRequest(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		actor, err := nodeauth.Verify(public, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
			r.Method, r.URL.RequestURI(), body, time.Now())
		if err != nil || actor.Subject != "admin" || !actor.Can(nodeauth.Manage) {
			t.Errorf("invalid delegation: %#v %v", actor, err)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Platform-Subject") != "" ||
			r.Header.Get("Authorization") == "Bearer attacker" || r.URL.RequestURI() != "/v1/nodes?limit=1" {
			t.Errorf("unexpected request: %#v %s", r.Header, r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"state":"registered"}`)
	}))
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := nodeProxy(target, backend.Client(), private, "https://shell.example", logger)
	makeRequest := func(user *User, method, origin, body string) *http.Request {
		r := httptest.NewRequest(method, "/api/admin/nodes?limit=1", strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Cookie", "session=secret")
		r.Header.Set("Authorization", "Bearer attacker")
		r.Header.Set("X-Platform-Subject", "attacker")
		if user != nil {
			r = r.WithContext(context.WithValue(r.Context(), userContextKey{}, *user))
		}
		return r
	}
	admin := &User{Subject: "admin", Roles: []string{"platform-admin"}}
	reader := &User{Subject: "reader", Permissions: []string{nodeauth.Read}}
	for _, tc := range []struct {
		name, method, origin, body string
		user                       *User
		status                     int
	}{
		{"missing user", "POST", "https://shell.example", "{}", nil, 401},
		{"invalid origin", "POST", "https://other.example", "{}", admin, 403},
		{"insufficient permission", "POST", "https://shell.example", "{}", reader, 403},
		{"unsupported method", "DELETE", "https://shell.example", "", admin, 405},
		{"oversized body", "POST", "https://shell.example", strings.Repeat("x", nodeBodyLimit+1), admin, 413},
		{"valid", "POST", "https://shell.example", `{"name":"node"}`, admin, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, makeRequest(tc.user, tc.method, tc.origin, tc.body))
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
	if calls != 1 {
		t.Fatalf("backend calls=%d, want 1", calls)
	}
}

func TestNodeProxyMonitoringIsReadOnlyAndSignsReadPermission(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		actor, err := nodeauth.Verify(public, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
			r.Method, r.URL.RequestURI(), nil, time.Now())
		if err != nil || actor.Subject != "reader" || !actor.Can(nodeauth.Read) || actor.Can(nodeauth.Manage) {
			t.Errorf("invalid delegation: %#v %v", actor, err)
		}
		if r.URL.Path != "/v1/monitoring/nodes" {
			t.Errorf("unexpected backend path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"nodes":[]}`)
	}))
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := nodeProxy(target, backend.Client(), private, "https://shell.example", logger)
	reader := &User{Subject: "reader", Permissions: []string{nodeauth.Read}}
	writer := &User{Subject: "writer", Permissions: []string{nodeauth.Read, nodeauth.Manage}}
	for _, tc := range []struct {
		name, method string
		user         *User
		status       int
	}{
		{"post rejected", http.MethodPost, writer, http.StatusBadRequest},
		{"delete rejected", http.MethodDelete, reader, http.StatusMethodNotAllowed},
		{"get allowed", http.MethodGet, reader, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "/api/admin/monitoring/nodes", nil)
			r.Header.Set("Origin", "https://shell.example")
			r = r.WithContext(context.WithValue(r.Context(), userContextKey{}, *tc.user))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
	if calls != 1 {
		t.Fatalf("backend calls=%d, want 1", calls)
	}
}

func TestNodeProxyDisabledAndInvalidTrust(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler, err := NewNodeProxy(Config{}, logger)
	if err != nil || handler != nil {
		t.Fatalf("disabled proxy = %v, %v", handler, err)
	}
	config := Config{Environment: EnvironmentProduction, NodeManagerURL: "https://node.example",
		NodeManagerCA: "/missing", NodeManagerClientCert: "/missing", NodeManagerClientKey: "/missing", NodeDelegationKey: "/missing"}
	if _, err := NewNodeProxy(config, logger); err == nil {
		t.Fatal("missing TLS credentials accepted")
	}
}

func TestNodeProxyUsesVerifiedMutualTLS(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("invalid CA")
	}
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("missing verified client certificate")
		}
		actor, err := nodeauth.Verify(public, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
			r.Method, r.URL.RequestURI(), nil, time.Now())
		if err != nil || actor.Subject != "reader" || !actor.Can(nodeauth.Read) {
			t.Errorf("invalid identity delegation: %#v %v", actor, err)
		}
		_, _ = io.WriteString(w, `{"nodes":[]}`)
	}))
	backend.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
	}
	backend.StartTLS()
	defer backend.Close()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	config := Config{
		Environment: EnvironmentDevelopment, NodeManagerURL: backend.URL, PublicOrigin: "https://shell.example",
		NodeManagerCA: write("ca", certPEM), NodeManagerClientCert: write("cert", certPEM),
		NodeManagerClientKey: write("key", keyPEM), NodeDelegationKey: write("delegation", keyPEM),
	}
	handler, err := NewNodeProxy(config, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/admin/nodes", nil)
	r = r.WithContext(context.WithValue(r.Context(), userContextKey{}, User{Subject: "reader", Permissions: []string{nodeauth.Read}}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != `{"nodes":[]}` {
		t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
	}
}

func TestNodeProxyCordonOperationsRequireManageAndPostOnly(t *testing.T) {
	const nodeID = "0123456789abcdef0123456789abcdef"
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, err := nodeauth.Verify(public, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
			r.Method, r.URL.RequestURI(), nil, time.Now())
		if err != nil || (r.Method != http.MethodGet && !actor.Can(nodeauth.Manage)) {
			t.Errorf("invalid delegation: %#v %v", actor, err)
		}
		if r.URL.Path != "/v1/nodes/"+nodeID+"/cordon" && r.URL.Path != "/v1/nodes/"+nodeID+"/uncordon" &&
			r.URL.Path != "/v1/nodes/"+nodeID+"/drain" && r.URL.Path != "/v1/nodes/"+nodeID+"/decommission" &&
			r.URL.Path != "/v1/nodes/"+nodeID+"/history" {
			t.Errorf("unexpected backend path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := nodeProxy(target, backend.Client(), private, "https://shell.example", logger)
	writer := &User{Subject: "writer", Permissions: []string{nodeauth.Read, nodeauth.Manage}}
	reader := &User{Subject: "reader", Permissions: []string{nodeauth.Read}}
	for _, tc := range []struct {
		name, method, path string
		user               *User
		status             int
	}{
		{"cordon", http.MethodPost, "/api/admin/nodes/" + nodeID + "/cordon", writer, http.StatusOK},
		{"uncordon", http.MethodPost, "/api/admin/nodes/" + nodeID + "/uncordon", writer, http.StatusOK},
		{"drain", http.MethodPost, "/api/admin/nodes/" + nodeID + "/drain", writer, http.StatusOK},
		{"decommission", http.MethodPost, "/api/admin/nodes/" + nodeID + "/decommission", writer, http.StatusOK},
		{"reader denied", http.MethodPost, "/api/admin/nodes/" + nodeID + "/cordon", reader, http.StatusForbidden},
		{"get rejected", http.MethodGet, "/api/admin/nodes/" + nodeID + "/uncordon", writer, http.StatusBadRequest},
		{"drain status", http.MethodGet, "/api/admin/nodes/" + nodeID + "/drain", writer, http.StatusOK},
		{"history", http.MethodGet, "/api/admin/nodes/" + nodeID + "/history", writer, http.StatusOK},
		{"post history rejected", http.MethodPost, "/api/admin/nodes/" + nodeID + "/history", writer, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Header.Set("Origin", "https://shell.example")
			r = r.WithContext(context.WithValue(r.Context(), userContextKey{}, *tc.user))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}
}
