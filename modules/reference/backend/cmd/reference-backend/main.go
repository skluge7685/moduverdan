package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/moduverdan/reference-backend/internal/backend"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("reference backend stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		databaseURL = os.Getenv("REFERENCE_DATABASE_URL")
	}
	sharedSecret := os.Getenv("MODULE_BACKEND_SHARED_SECRET")
	migrationDir := os.Getenv("MIGRATION_DIR")
	if migrationDir == "" {
		migrationDir = "migrations"
	}
	natsURL := os.Getenv("NATS_URL")
	if databaseURL == "" {
		return fmt.Errorf("DATABASE_URL must be set")
	}
	if os.Getenv("PLATFORM_ENV") != "development" {
		if err := backend.ValidateAddresses(databaseURL, natsURL); err != nil {
			return err
		}
	}
	if len(sharedSecret) < 32 {
		return fmt.Errorf("MODULE_BACKEND_SHARED_SECRET must contain at least 32 characters")
	}
	address := os.Getenv("HTTP_ADDR")
	if address == "" {
		address = ":8081"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, err := backend.OpenStore(ctx, databaseURL, migrationDir)
	if err != nil {
		return err
	}
	defer store.Close()

	server := &http.Server{
		Addr:              address,
		Handler:           backend.NewServer(store, sharedSecret, logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serverErrors := make(chan error, 1)
	if natsURL != "" {
		go func() {
			if err := backend.RunConsumer(ctx, natsURL, store, logger); err != nil {
				serverErrors <- fmt.Errorf("platform event consumer: %w", err)
			}
		}()
	} else {
		logger.Warn("NATS_URL is not set; platform events are not consumed")
	}
	go func() {
		logger.Info("reference backend listening", "address", address)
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
		return server.Shutdown(shutdownCtx)
	}
}
