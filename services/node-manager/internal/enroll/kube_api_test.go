package enroll

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tlsCluster starts an HTTPS API server and returns a Cluster pinned to its CA, plus that CA PEM.
func tlsCluster(t *testing.T, handler http.Handler) (*Cluster, []byte) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	cluster, err := NewCluster(server.URL, caPEM, "token")
	if err != nil {
		t.Fatal(err)
	}
	return cluster, caPEM
}

type reply struct {
	status int
	body   string
}

// routeHandler answers by URL path; any unexpected path fails the test.
func routeHandler(t *testing.T, routes map[string]reply) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rep, ok := routes[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(rep.status)
		_, _ = w.Write([]byte(rep.body))
	})
}

func TestNewClusterRejectsInvalidInputs(t *testing.T) {
	_, caPEM := tlsCluster(t, http.NotFoundHandler())
	url := "https://api.example:6443"
	for _, tc := range []struct {
		name, url, token string
		ca               []byte
	}{
		{"plain HTTP", "http://api.example:6443", "token", caPEM},
		{"path", url + "/k8s", "token", caPEM},
		{"unparseable", "https://[::1", "token", caPEM},
		{"no host", "https://", "token", caPEM},
		{"CA is not PEM", url, "token", []byte("not pem")},
		{"trailing slash is a path", url + "/", "token", caPEM},
		{"blank token", url, "   ", caPEM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewCluster(tc.url, tc.ca, tc.token); err == nil {
				t.Fatal("NewCluster returned nil")
			}
		})
	}
}

func TestNewClusterPinsCA(t *testing.T) {
	server := httptest.NewTLSServer(statusHandler(http.StatusOK))
	defer server.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	cluster, err := NewCluster(server.URL, caPEM, "token")
	if err != nil {
		t.Fatal(err)
	}
	if err := cluster.DeleteNode(context.Background(), "modurivon-2"); err != nil {
		t.Fatalf("DeleteNode through pinned TLS: %v", err)
	}
	wrongCA := selfSignedCAPEM(t)
	untrusted, err := NewCluster(server.URL, wrongCA, "token")
	if err != nil {
		t.Fatal(err)
	}
	if err := untrusted.DeleteNode(context.Background(), "modurivon-2"); err == nil {
		t.Fatal("request succeeded against a server whose CA is not pinned")
	}
}

// selfSignedCAPEM returns a CA certificate that did not issue the test server's certificate.
func selfSignedCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "unrelated test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func statusHandler(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
}

func TestIssueJoinTokenCreatesPinnedBootstrapSecretAndRevokes(t *testing.T) {
	var created struct {
		Type     string `json:"type"`
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		StringData map[string]string `json:"stringData"`
	}
	revoked := ""
	cluster, caPEM := tlsCluster(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/kube-system/secrets":
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Errorf("decode secret: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/kube-system/secrets/bootstrap-token-"):
			revoked = strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/kube-system/secrets/bootstrap-token-")
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	token, revoke, err := cluster.IssueJoinToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	id, secret := created.StringData["token-id"], created.StringData["token-secret"]
	if created.Type != "bootstrap.kubernetes.io/token" || created.Metadata.Namespace != "kube-system" ||
		created.Metadata.Name != "bootstrap-token-"+id || len(id) != 6 || len(secret) != 16 ||
		created.StringData["auth-extra-groups"] != bootstrapGroup {
		t.Fatalf("unexpected bootstrap secret %+v", created)
	}
	digest := sha256.Sum256(caPEM)
	if want := "K10" + hex.EncodeToString(digest[:]) + "::" + id + "." + secret; token != want {
		t.Fatalf("token = %q, want the CA-pinned secure token", token)
	}
	expiry, err := time.Parse(time.RFC3339, created.StringData["expiration"])
	if err != nil || time.Until(expiry) < 14*time.Minute || time.Until(expiry) > joinTokenTTL {
		t.Fatalf("expiration %q is not about %s from now", created.StringData["expiration"], joinTokenTTL)
	}
	if err := revoke(context.Background()); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if revoked != id {
		t.Fatalf("revoked token %q, want %q", revoked, id)
	}
}

func TestIssueJoinTokenAndRevokeReportAPIFailures(t *testing.T) {
	t.Run("create refused", func(t *testing.T) {
		cluster, _ := tlsCluster(t, statusHandler(http.StatusForbidden))
		_, _, err := cluster.IssueJoinToken(context.Background())
		var status apiStatusError
		if !errors.As(err, &status) || status.code != http.StatusForbidden || !strings.Contains(err.Error(), "create bootstrap token") {
			t.Fatalf("IssueJoinToken error = %v, want wrapped 403", err)
		}
	})
	t.Run("revoke fails", func(t *testing.T) {
		cluster, _ := tlsCluster(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		_, revoke, err := cluster.IssueJoinToken(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := revoke(context.Background()); err == nil {
			t.Fatal("revoke returned nil for a 500 response")
		}
	})
}

func TestAwaitReadyReturnsWhenNodeIsReady(t *testing.T) {
	cluster, _ := tlsCluster(t, routeHandler(t, map[string]reply{
		"/api/v1/nodes/modurivon-2": {http.StatusOK, `{"status":{"conditions":[{"type":"MemoryPressure","status":"False"},{"type":"Ready","status":"True"}]}}`},
	}))
	if err := cluster.AwaitReady(context.Background(), "modurivon-2"); err != nil {
		t.Fatalf("AwaitReady: %v", err)
	}
}

func TestAwaitReadyTimesOutWhileNodeIsNotReady(t *testing.T) {
	for _, tc := range []struct {
		name string
		rep  reply
	}{
		{"not ready", reply{http.StatusOK, `{"status":{"conditions":[{"type":"Ready","status":"False"}]}}`}},
		{"node missing", reply{http.StatusNotFound, ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster, _ := tlsCluster(t, routeHandler(t, map[string]reply{"/api/v1/nodes/modurivon-2": tc.rep}))
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			err := cluster.AwaitReady(ctx, "modurivon-2")
			if err == nil || !strings.Contains(err.Error(), "did not become Ready") || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("AwaitReady error = %v, want a Ready timeout", err)
			}
		})
	}
}

func TestCordonReportsAPIFailure(t *testing.T) {
	cluster, _ := tlsCluster(t, statusHandler(http.StatusConflict))
	err := cluster.Cordon(context.Background(), "modurivon-2")
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("Cordon error = %v, want the 409 status", err)
	}
}

func TestListNodesReportsFailuresWithoutPartialResults(t *testing.T) {
	okNodes := reply{http.StatusOK, `{"items":[]}`}
	okPods := reply{http.StatusOK, `{"items":[]}`}
	okLeases := reply{http.StatusOK, `{"items":[]}`}
	for _, tc := range []struct {
		name      string
		nodes     reply
		pods      reply
		leases    reply
		wantInErr string
	}{
		{"node list refused", reply{http.StatusInternalServerError, ""}, okPods, okLeases, "list nodes"},
		{"pod list refused", okNodes, reply{http.StatusForbidden, ""}, okLeases, "list pods"},
		{"lease list refused", okNodes, okPods, reply{http.StatusForbidden, ""}, "list node leases"},
		{"malformed node list", reply{http.StatusOK, "{"}, okPods, okLeases, ""},
		{"malformed pod list", okNodes, reply{http.StatusOK, "["}, okLeases, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster, _ := tlsCluster(t, routeHandler(t, map[string]reply{
				"/api/v1/nodes": tc.nodes,
				"/api/v1/pods":  tc.pods,
				"/apis/coordination.k8s.io/v1/namespaces/kube-node-lease/leases": tc.leases,
			}))
			nodes, err := cluster.ListNodes(context.Background())
			if err == nil || nodes != nil {
				t.Fatalf("ListNodes = %v, %v; want an error and no nodes", nodes, err)
			}
			if tc.wantInErr != "" && !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("ListNodes error = %v, want it to mention %q", err, tc.wantInErr)
			}
		})
	}
}

func TestClusterRequestFailuresAreReported(t *testing.T) {
	t.Run("unreachable API", func(t *testing.T) {
		server := httptest.NewTLSServer(statusHandler(http.StatusOK))
		caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
		cluster, err := NewCluster(server.URL, caPEM, "token")
		if err != nil {
			t.Fatal(err)
		}
		server.Close()
		if err := cluster.DeleteNode(context.Background(), "modurivon-2"); err == nil {
			t.Fatal("DeleteNode returned nil for an unreachable API")
		}
	})
	t.Run("invalid request URL", func(t *testing.T) {
		cluster := &Cluster{base: "http://[::1", token: "token", client: http.DefaultClient}
		if err := cluster.DeleteNode(context.Background(), "modurivon-2"); err == nil {
			t.Fatal("DeleteNode returned nil for an invalid URL")
		}
	})
	t.Run("status error names the code", func(t *testing.T) {
		err := apiStatusError{code: http.StatusTeapot}
		if !strings.Contains(err.Error(), "418") {
			t.Fatalf("Error() = %q, want the status code", err.Error())
		}
	})
}

// A rotated projected token must be used on the next request without a restart.
func TestClusterRereadsRotatedTokenFile(t *testing.T) {
	var seen []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cluster, err := NewClusterFromTokenFile(server.URL, caPEM, tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cluster.ListNodes(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := len(seen)
	if err := os.WriteFile(tokenFile, []byte("second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cluster.ListNodes(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, header := range seen {
		want := "Bearer first"
		if i >= first {
			want = "Bearer second"
		}
		if header != want {
			t.Fatalf("request %d authorization = %q, want %q", i, header, want)
		}
	}
	if first == 0 || len(seen) == first {
		t.Fatalf("expected requests before and after rotation, got %q", seen)
	}
}

func TestServerTokenReadsOperatorProvisionedSecret(t *testing.T) {
	const nodeToken = "K10abcdef::server:0123456789abcdef"
	secretData := map[string]string{"token": base64.StdEncoding.EncodeToString([]byte(nodeToken + "\n"))}
	cluster, _ := tlsCluster(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/moduverdan-platform/secrets/node-manager-server-token" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": secretData})
	}))
	token, revoke, err := cluster.ServerToken(context.Background(), "moduverdan-platform")
	if err != nil {
		t.Fatal(err)
	}
	if token != nodeToken {
		t.Fatalf("token = %q, want the server node-token without the trailing newline", token)
	}
	if err := revoke(context.Background()); err != nil {
		t.Fatalf("revoke: %v", err)
	}
}

func TestServerTokenRejectsAgentTokenAndMissingNamespace(t *testing.T) {
	secretData := map[string]string{"token": base64.StdEncoding.EncodeToString([]byte("K10abc::abcdef.0123456789abcdef"))}
	cluster, _ := tlsCluster(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": secretData})
	}))
	if _, _, err := cluster.ServerToken(context.Background(), "moduverdan-platform"); err == nil {
		t.Fatal("agent bootstrap token was accepted as a server node-token")
	}
	if _, _, err := cluster.ServerToken(context.Background(), ""); err == nil {
		t.Fatal("empty namespace was accepted")
	}
}
