package platform

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
)

type EventStore interface {
	PendingEvents(context.Context, int) ([]OutboxEvent, error)
	MarkEventPublished(context.Context, string) error
}

// EnsureJetStream creates or updates the PLATFORM stream with the given replica count. Production
// sets it to the number of JetStream peers so that a single peer failure does not lose unconsumed
// events; a single non-clustered NATS server (development) must use 1.
func EnsureJetStream(nc *nats.Conn, replicas int) (nats.JetStreamContext, error) {
	js, err := nc.JetStream()
	if err != nil {
		return nil, err
	}
	info, err := js.StreamInfo("PLATFORM")
	if err == nil {
		if info.Config.Replicas == replicas {
			return js, nil
		}
		cfg := info.Config
		cfg.Replicas = replicas
		if _, err := js.UpdateStream(&cfg); err != nil {
			return nil, err
		}
		return js, nil
	} else if !errors.Is(err, nats.ErrStreamNotFound) {
		return nil, err
	}
	if _, err := js.AddStream(&nats.StreamConfig{
		Name:      "PLATFORM",
		Subjects:  []string{"platform.>"},
		Storage:   nats.FileStorage,
		Retention: nats.LimitsPolicy,
		MaxAge:    7 * 24 * time.Hour,
		Replicas:  replicas,
	}); err != nil {
		return nil, err
	}
	return js, nil
}

func RunOutbox(ctx context.Context, store EventStore, js nats.JetStreamContext, logger *slog.Logger) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := dispatchOutboxBatch(ctx, store, js, logger); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("dispatch event outbox", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func dispatchOutboxBatch(ctx context.Context, store EventStore, js nats.JetStreamContext, logger *slog.Logger) error {
	events, err := store.PendingEvents(ctx, 50)
	if err != nil {
		return err
	}
	for _, event := range events {
		message := &nats.Msg{Subject: event.Subject, Data: event.Payload, Header: nats.Header{}}
		message.Header.Set(nats.MsgIdHdr, event.ID)
		if _, err := js.PublishMsg(message, nats.Context(ctx)); err != nil {
			return err
		}
		if err := store.MarkEventPublished(ctx, event.ID); err != nil {
			logger.Error("JetStream accepted event but outbox update failed; retry will use the event ID for deduplication",
				"event_id", event.ID,
				"error", err,
			)
			return err
		}
	}
	return nil
}
