package main

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/api"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/config"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, logger); err != nil {
		logger.Error("node-manager stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	tlsConfig, key, err := loadTrust(cfg)
	if err != nil {
		return err
	}
	store, err := openRegistry(ctx, logger, registryStartupWindow, func(ctx context.Context) (*registry.Store, error) {
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return registry.Open(attempt, cfg.DatabaseURL)
	})
	if err != nil {
		return err
	}
	defer store.Close()
	enrollment, err := enrollmentConfig(cfg)
	if err != nil {
		return err
	}
	handler, err := api.New(store, key, cfg.Policy, net.DefaultResolver, logger, cfg.ClusterAPIName, cfg.RegistryHost, enrollment)
	if err != nil {
		return err
	}
	health := http.NewServeMux()
	health.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	health.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		pingCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := store.Ping(pingCtx); err != nil {
			logger.Error("node registry readiness", "error", err)
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ready\n")
	})
	listen := &net.ListenConfig{}
	apiListener, err := listen.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen for node API: %w", err)
	}
	defer func() { _ = apiListener.Close() }()
	healthListener, err := listen.Listen(ctx, "tcp", cfg.HealthListen)
	if err != nil {
		return fmt.Errorf("listen for health checks: %w", err)
	}
	defer func() { _ = healthListener.Close() }()
	apiServer := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 75 * time.Second}
	healthServer := &http.Server{Handler: health, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	failures := make(chan error, 2)
	go func() { failures <- apiServer.Serve(tls.NewListener(apiListener, tlsConfig)) }()
	go func() { failures <- healthServer.Serve(healthListener) }()
	go pruneConsumedDelegations(ctx, store, logger)
	select {
	case err = <-failures:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	case <-ctx.Done():
	}
	shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	return errors.Join(err, apiServer.Shutdown(shutdown), healthServer.Shutdown(shutdown))
}

// registryStartupWindow bounds how long startup waits for PostgreSQL, which may
// still be starting when the node manager pod does.
const registryStartupWindow = 3 * time.Minute

// openRegistry retries until the registry opens, the window passes, or ctx ends.
// Retrying here avoids a crash loop while PostgreSQL becomes reachable.
func openRegistry(ctx context.Context, logger *slog.Logger, window time.Duration, open func(context.Context) (*registry.Store, error)) (*registry.Store, error) {
	deadline := time.Now().Add(window)
	backoff := time.Second
	for {
		store, err := open(ctx)
		if err == nil {
			return store, nil
		}
		if time.Now().Add(backoff).After(deadline) || ctx.Err() != nil {
			return nil, fmt.Errorf("open node registry: %w", err)
		}
		logger.Warn("node registry not ready, retrying", "error", err, "retry_in", backoff.String())
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("open node registry: %w", err)
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 10*time.Second)
	}
}

// pruneConsumedDelegations removes expired nonce records in bounded batches.
// Failures are logged and retried on the next tick; they never stop the API.
func pruneConsumedDelegations(ctx context.Context, store *registry.Store, logger *slog.Logger) {
	const batch = 1000
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		for {
			removed, err := store.PruneConsumedDelegations(ctx, batch)
			if err != nil {
				if ctx.Err() == nil {
					logger.Error("prune consumed delegations", "error", err)
				}
				break
			}
			if removed < batch {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// enrollmentConfig returns a disabled config unless the Kubernetes API is set.
// The CA is read once at startup; the token file is re-read per request.
func enrollmentConfig(cfg config.Config) (api.EnrollmentConfig, error) {
	if cfg.KubeAPIURL == "" {
		return api.EnrollmentConfig{}, nil
	}
	ca, err := os.ReadFile(cfg.KubeCAFile)
	if err != nil {
		return api.EnrollmentConfig{}, fmt.Errorf("read kube CA: %w", err)
	}
	if _, err := os.ReadFile(cfg.KubeTokenFile); err != nil {
		return api.EnrollmentConfig{}, fmt.Errorf("read kube token: %w", err)
	}
	cluster, err := enroll.NewClusterFromTokenFile(cfg.KubeAPIURL, ca, cfg.KubeTokenFile)
	if err != nil {
		return api.EnrollmentConfig{}, err
	}
	return api.EnrollmentConfig{Cluster: cluster, BundleDir: cfg.BundleDir, ServerTokenNamespace: cfg.ServerTokenNamespace}, nil
}

func loadTrust(cfg config.Config) (*tls.Config, ed25519.PublicKey, error) {
	cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return nil, nil, fmt.Errorf("load node API TLS certificate: %w", err)
	}
	ca, err := os.ReadFile(cfg.ClientCA)
	if err != nil {
		return nil, nil, fmt.Errorf("load gateway client CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, nil, errors.New("gateway client CA contains no certificates")
	}
	encoded, err := os.ReadFile(cfg.GatewayKey)
	if err != nil {
		return nil, nil, fmt.Errorf("load gateway delegation public key: %w", err)
	}
	block, rest := pem.Decode(encoded)
	if block == nil || block.Type != "PUBLIC KEY" || strings.TrimSpace(string(rest)) != "" {
		return nil, nil, errors.New("gateway delegation key must be a PEM public key")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, nil, errors.New("gateway delegation key is invalid")
	}
	key, ok := parsed.(ed25519.PublicKey)
	if !ok || len(key) != ed25519.PublicKeySize {
		return nil, nil, errors.New("gateway delegation key must be Ed25519")
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
	}, key, nil
}
