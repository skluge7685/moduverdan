package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	InstalledSubject = "moduverdan.modules.installed.v1"
	streamName       = "MODUVERDAN"
	durableName      = "reference-module-installed-v1"
	maxDeliveries    = 5
)

// Variable so tests can shorten it.
var retryDelay = 5 * time.Second

type consumerConfig struct {
	url, stream, subject, durable string
}

var moduleIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)

// EventStore persists the effect of an event once per event ID.
type EventStore interface {
	ApplyInstalledEvent(ctx context.Context, eventID, subject, note string) (bool, error)
}

// Outcome tells the consumer how to settle a message.
type Outcome int

const (
	Ack   Outcome = iota // processed, or a duplicate that was already processed
	Retry                // transient failure: redeliver later
	Drop                 // permanently invalid: never redeliver
)

type installedEvent struct {
	EventID       string `json:"eventId"`
	SchemaVersion int    `json:"schemaVersion"`
	ModuleID      string `json:"moduleId"`
	Version       string `json:"version"`
}

// HandleInstalled validates and applies one module-installed event.
func HandleInstalled(ctx context.Context, store EventStore, payload []byte, logger *slog.Logger) Outcome {
	var event installedEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		logger.Warn("dropping malformed event", "error", err)
		return Drop
	}
	if event.SchemaVersion != 1 || event.EventID == "" || !moduleIDPattern.MatchString(event.ModuleID) || len(event.Version) == 0 || len(event.Version) > 64 {
		logger.Warn("dropping unsupported or invalid event", "schemaVersion", event.SchemaVersion, "eventId", event.EventID)
		return Drop
	}
	note := fmt.Sprintf("Platform event: module %s %s was installed.", event.ModuleID, event.Version)
	created, err := store.ApplyInstalledEvent(ctx, event.EventID, InstalledSubject, note)
	if err != nil {
		logger.Error("apply module-installed event", "eventId", event.EventID, "error", err)
		return Retry
	}
	if !created {
		logger.Info("ignoring duplicate event", "eventId", event.EventID)
	}
	return Ack
}

// RunConsumer consumes installation events until ctx is cancelled. It waits
// for the platform to create the stream, so start order does not matter.
func RunConsumer(ctx context.Context, natsURL string, store EventStore, logger *slog.Logger) error {
	return runConsumer(ctx, consumerConfig{url: natsURL, stream: streamName, subject: InstalledSubject, durable: durableName}, store, logger)
}

func runConsumer(ctx context.Context, cfg consumerConfig, store EventStore, logger *slog.Logger) error {
	connection, err := nats.Connect(cfg.url, nats.Name("reference-module"), nats.MaxReconnects(-1))
	if err != nil {
		return fmt.Errorf("connect to NATS: %w", err)
	}
	defer connection.Close()
	js, err := connection.JetStream()
	if err != nil {
		return fmt.Errorf("open JetStream: %w", err)
	}

	var subscription *nats.Subscription
	for subscription == nil {
		subscription, err = js.PullSubscribe(cfg.subject, cfg.durable,
			nats.BindStream(cfg.stream), nats.MaxDeliver(maxDeliveries), nats.AckWait(30*time.Second))
		if err == nil {
			break
		}
		if !errors.Is(err, nats.ErrStreamNotFound) {
			return fmt.Errorf("subscribe to %s: %w", cfg.subject, err)
		}
		logger.Info("waiting for the platform event stream")
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retryDelay):
		}
	}
	logger.Info("consuming platform events", "subject", cfg.subject)

	for ctx.Err() == nil {
		messages, err := subscription.Fetch(10, nats.MaxWait(2*time.Second))
		if err != nil {
			if errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				continue
			}
			logger.Error("fetch platform events", "error", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(retryDelay):
			}
			continue
		}
		for _, message := range messages {
			settle(message, HandleInstalled(ctx, store, message.Data, logger), logger)
		}
	}
	return nil
}

func settle(message *nats.Msg, outcome Outcome, logger *slog.Logger) {
	var err error
	switch outcome {
	case Ack:
		err = message.Ack()
	case Retry:
		err = message.NakWithDelay(retryDelay)
	case Drop:
		err = message.Term()
	}
	if err != nil {
		logger.Error("settle platform event", "error", err)
	}
}
