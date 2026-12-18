package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/moduverdan/moduverdan/internal/platform"
	"github.com/nats-io/nats.go"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("gateway stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	config, err := platform.LoadConfig()
	if err != nil {
		return err
	}
	validator, err := platform.NewManifestValidator(config.ModuleSchemaPath)
	if err != nil {
		return err
	}
	policy, err := platform.NewModulePolicy(config, validator)
	if err != nil {
		return err
	}
	if config.ImageVerification == "none" {
		logger.Warn("module image signatures are NOT verified (MODULE_IMAGE_VERIFICATION=none); use this for local development only")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, err := platform.OpenStore(ctx, config.DatabaseURL)
	if err != nil {
		return err
	}
	defer store.Close()

	nc, err := nats.Connect(
		config.NATSURL,
		nats.Name(config.App.Name+"-gateway"),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			logger.Error("NATS disconnected", "error", err)
		}),
		nats.ReconnectHandler(func(_ *nats.Conn) {
			logger.Info("NATS reconnected")
		}),
	)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := platform.EnsureJetStream(nc, config.PlatformStreamReplicas)
	if err != nil {
		return err
	}

	auth, err := platform.NewOIDC(
		ctx,
		config.OIDCIssuerURL,
		config.OIDCClientID,
		config.OIDCClientSecret,
		config.OIDCRedirectURL,
		config.PublicOrigin,
		store,
		config.SessionCookieSecure,
		logger,
	)
	if err != nil {
		return err
	}
	moduleBackendURL, err := url.Parse(config.ModuleBackendURL)
	if err != nil || moduleBackendURL.Scheme == "" || moduleBackendURL.Host == "" || moduleBackendURL.User != nil {
		return fmt.Errorf("MODULE_BACKEND_URL must be an absolute URL without credentials")
	}
	referenceProxy := platform.NewReferenceProxy(moduleBackendURL, config.ModuleBackendSharedSecret, logger)
	nodeProxy, err := platform.NewNodeProxy(config, logger)
	if err != nil {
		return err
	}
	handler := platform.NewAPIServer(auth, store, platform.ServerConfig{
		App:                  config.App,
		PublicOrigin:         config.PublicOrigin,
		ModuleFrontendOrigin: config.ModuleFrontendOrigin,
		ModuleFrontendURL:    config.ModuleFrontendURL,
		ReferenceBundleDir:   config.ReferenceBundleDir,
		Policy:               policy,
		GitHub:               platform.NewGitHubSource(config),
		NodeManager:          nodeProxy,
	}, referenceProxy, logger, nc.IsConnected, store)

	go platform.RunOutbox(ctx, store, js, logger)
	server := &http.Server{
		Addr:              config.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serverErrors := make(chan error, 1)
	go func() {
		logger.Info("gateway listening", "address", config.HTTPAddr)
		serverErrors <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return nil
	}
}
