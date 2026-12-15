package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/config"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

func testTrustFiles(t *testing.T) (config.Config, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		DNSNames: []string{"node.test"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, kind string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cert := write("cert", "CERTIFICATE", certDER)
	return config.Config{
		TLSCert: cert, TLSKey: write("key", "PRIVATE KEY", privateDER),
		ClientCA: cert, GatewayKey: write("public", "PUBLIC KEY", publicDER),
	}, priv
}

func TestLoadTrustRequiresMutualTLSAndEd25519(t *testing.T) {
	cfg, private := testTrustFiles(t)
	tlsConfig, got, err := loadTrust(cfg)
	if err != nil || !got.Equal(private.Public()) || tlsConfig.MinVersion != tls.VersionTLS13 || tlsConfig.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("invalid trust configuration: %v", err)
	}
	for _, field := range []string{"cert", "key", "ca", "gateway"} {
		t.Run(field, func(t *testing.T) {
			bad := cfg
			switch field {
			case "cert":
				bad.TLSCert = "/missing"
			case "key":
				bad.TLSKey = "/missing"
			case "ca":
				bad.ClientCA = "/missing"
			case "gateway":
				bad.GatewayKey = "/missing"
			}
			if _, _, err := loadTrust(bad); err == nil {
				t.Fatal("missing trust material accepted")
			}
		})
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(ec.Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.GatewayKey, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadTrust(cfg); err == nil {
		t.Fatal("non-Ed25519 gateway key accepted")
	}
}

func TestRunRejectsMissingConfiguration(t *testing.T) {
	t.Setenv("NODE_MANAGER_DATABASE_URL", "")
	if err := run(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Fatal("missing configuration accepted")
	}
}

func TestRunWithPostgresAndMutualTLS(t *testing.T) {
	databaseURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("NODE_MANAGER_TEST_DATABASE_URL is not configured")
	}
	database, err := url.Parse(databaseURL)
	if err != nil || !strings.HasSuffix(database.Path, "_test") {
		t.Fatal("a dedicated database ending in _test is required")
	}
	cfg, private := testTrustFiles(t)
	listen := &net.ListenConfig{}
	apiSocket, err := listen.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	healthSocket, err := listen.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		_ = apiSocket.Close()
		t.Fatal(err)
	}
	apiAddress, healthAddress := apiSocket.Addr().String(), healthSocket.Addr().String()
	_ = apiSocket.Close()
	_ = healthSocket.Close()
	for name, value := range map[string]string{
		"PLATFORM_ENV": "development", "NODE_MANAGER_DATABASE_URL": databaseURL,
		"NODE_MANAGER_LISTEN": apiAddress, "NODE_MANAGER_HEALTH_LISTEN": healthAddress,
		"NODE_MANAGER_TLS_CERT": cfg.TLSCert, "NODE_MANAGER_TLS_KEY": cfg.TLSKey,
		"NODE_MANAGER_CLIENT_CA": cfg.ClientCA, "NODE_MANAGER_GATEWAY_PUBLIC_KEY": cfg.GatewayKey,
		"NODE_MANAGER_ALLOWED_SSH_CIDRS": "192.0.2.0/24", "NODE_MANAGER_POD_CIDRS": "10.42.0.0/16",
		"NODE_MANAGER_SERVICE_CIDRS": "10.43.0.0/16",
	} {
		t.Setenv(name, value)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("service stopped: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("service failed to stop")
		}
	})
	health := &http.Client{Timeout: time.Second}
	ready := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		response, err := health.Get("http://" + healthAddress + "/readyz")
		if err == nil {
			ready = response.StatusCode == http.StatusOK
			_ = response.Body.Close()
			if ready {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		t.Fatal("service never became ready")
	}
	ca, err := os.ReadFile(cfg.ClientCA)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("test CA could not be loaded")
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: "node.test",
		Certificates: []tls.Certificate{cert},
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	token, err := nodeauth.Sign(private, "integration-admin", []string{nodeauth.Read}, "GET", "/v1/nodes", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(context.Background(), "GET", "https://"+apiAddress+"/v1/nodes", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("node API returned %d", response.StatusCode)
	}
}

func TestOpenRegistryRetriesUntilPostgresIsReady(t *testing.T) {
	attempts := 0
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := openRegistry(context.Background(), logger, time.Minute, func(context.Context) (*registry.Store, error) {
		attempts++
		if attempts < 3 {
			return nil, errors.New("connection refused")
		}
		return &registry.Store{}, nil
	})
	if err != nil || store == nil || attempts != 3 {
		t.Fatalf("store=%v attempts=%d error=%v", store, attempts, err)
	}
}

func TestOpenRegistryGivesUpAfterWindow(t *testing.T) {
	attempts := 0
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, err := openRegistry(context.Background(), logger, 2*time.Second, func(context.Context) (*registry.Store, error) {
		attempts++
		return nil, errors.New("authentication failed")
	})
	if err == nil || !strings.Contains(err.Error(), "authentication failed") || attempts < 2 {
		t.Fatalf("attempts=%d error=%v", attempts, err)
	}
}

func TestEnrollmentConfigIsDisabledOrReadsKubeFiles(t *testing.T) {
	cfg, _ := testTrustFiles(t)
	disabled, err := enrollmentConfig(cfg)
	if err != nil || disabled.Cluster != nil {
		t.Fatalf("disabled config=%#v error=%v", disabled, err)
	}

	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("service-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.KubeAPIURL = "https://kube.example:6443"
	cfg.KubeCAFile = filepath.Join(dir, "missing-ca.pem")
	cfg.KubeTokenFile = token
	if _, err := enrollmentConfig(cfg); err == nil {
		t.Fatal("missing kube CA was accepted")
	}
	cfg.KubeCAFile = cfg.ClientCA
	cfg.KubeTokenFile = filepath.Join(dir, "missing-token")
	if _, err := enrollmentConfig(cfg); err == nil {
		t.Fatal("missing kube token was accepted")
	}
	cfg.KubeTokenFile = token
	cfg.BundleDir = dir
	enrollment, err := enrollmentConfig(cfg)
	if err != nil || enrollment.Cluster == nil || enrollment.BundleDir != dir {
		t.Fatalf("enrollment=%#v error=%v", enrollment, err)
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestPruneConsumedDelegationsLogsFailuresUntilCancelled(t *testing.T) {
	databaseURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("NODE_MANAGER_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := registry.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	var logs lockedBuffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		pruneConsumedDelegations(ctx, store, slog.New(slog.NewTextHandler(&logs, nil)))
	}()
	for !strings.Contains(logs.String(), "prune consumed delegations") {
		select {
		case <-ctx.Done():
			t.Fatal("failure was not logged")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	<-done
}
