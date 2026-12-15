package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/config"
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
