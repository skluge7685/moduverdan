package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

type memoryEventStore struct {
	event       OutboxEvent
	published   bool
	markFailure bool
}

func (s *memoryEventStore) PendingEvents(context.Context, int) ([]OutboxEvent, error) {
	if s.published {
		return nil, nil
	}
	return []OutboxEvent{s.event}, nil
}

func (s *memoryEventStore) MarkEventPublished(_ context.Context, eventID string) error {
	if s.markFailure {
		s.markFailure = false
		return errors.New("temporary database failure")
	}
	if eventID != s.event.ID {
		return fmt.Errorf("unexpected event ID %q", eventID)
	}
	s.published = true
	return nil
}

func TestJetStreamOutboxDispatchDeduplicatesRetries(t *testing.T) {
	natsURL := os.Getenv("TEST_NATS_URL")
	if natsURL == "" {
		t.Skip("TEST_NATS_URL is not configured")
	}
	connection, err := nats.Connect(natsURL, nats.Name("moduverdan-outbox-test"))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	js, err := EnsureJetStream(connection, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureJetStream(connection, 1); err != nil {
		t.Fatalf("existing JetStream stream was not reused: %v", err)
	}

	subject := fmt.Sprintf("platform.test.%d.v1", time.Now().UnixNano())
	event := OutboxEvent{
		ID:      fmt.Sprintf("outbox-test-%d", time.Now().UnixNano()),
		Subject: subject,
		Payload: []byte(`{"schemaVersion":1,"idempotent":true}`),
	}
	store := &memoryEventStore{event: event, markFailure: true}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx := context.Background()

	if err := dispatchOutboxBatch(ctx, store, js, logger); err == nil || store.published {
		t.Fatalf("failed outbox acknowledgement should leave the event pending: error=%v published=%t", err, store.published)
	}
	first, err := js.GetLastMsg("PLATFORM", subject)
	if err != nil {
		t.Fatal(err)
	}
	if string(first.Data) != string(event.Payload) || first.Header.Get(nats.MsgIdHdr) != event.ID {
		t.Fatalf("unexpected JetStream event: subject=%q data=%s headers=%v", first.Subject, first.Data, first.Header)
	}

	if err := dispatchOutboxBatch(ctx, store, js, logger); err != nil || !store.published {
		t.Fatalf("outbox retry failed: error=%v published=%t", err, store.published)
	}
	second, err := js.GetLastMsg("PLATFORM", subject)
	if err != nil {
		t.Fatal(err)
	}
	if second.Sequence != first.Sequence {
		t.Fatalf("retry was not deduplicated: first sequence=%d second sequence=%d", first.Sequence, second.Sequence)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	RunOutbox(cancelled, &memoryEventStore{published: true}, js, logger)
}

type failingEventStore struct{ memoryEventStore }

func (failingEventStore) PendingEvents(context.Context, int) ([]OutboxEvent, error) {
	return nil, errors.New("database unavailable")
}

func TestOutboxReportsStoreAndBrokerFailures(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := dispatchOutboxBatch(context.Background(), &failingEventStore{}, nil, logger); err == nil {
		t.Fatal("an unavailable event store must be reported")
	}

	natsURL := os.Getenv("TEST_NATS_URL")
	if natsURL == "" {
		t.Skip("TEST_NATS_URL is not configured")
	}
	connection, err := nats.Connect(natsURL, nats.Name("moduverdan-outbox-failure-test"))
	if err != nil {
		t.Fatal(err)
	}
	js, err := EnsureJetStream(connection, 1)
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryEventStore{event: OutboxEvent{ID: "failure-event", Subject: "platform.test.failure.v1", Payload: []byte(`{}`)}}
	connection.Close()
	if err := dispatchOutboxBatch(context.Background(), store, js, logger); err == nil || store.published {
		t.Fatalf("a closed broker connection must leave the event pending: error=%v published=%t", err, store.published)
	}
	if _, err := EnsureJetStream(connection, 1); err == nil {
		t.Fatal("a closed broker connection must be reported")
	}
}
