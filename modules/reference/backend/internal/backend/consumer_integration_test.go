package backend

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func TestJetStreamConsumerAppliesRedeliveredEventsOnce(t *testing.T) {
	databaseURL, natsURL := os.Getenv("TEST_DATABASE_URL"), os.Getenv("TEST_NATS_URL")
	if databaseURL == "" || natsURL == "" {
		t.Skip("TEST_DATABASE_URL and TEST_NATS_URL are not configured")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := OpenStore(ctx, databaseURL, "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if _, err := store.pool.Exec(ctx, "TRUNCATE reference.processed_events; TRUNCATE reference.messages RESTART IDENTITY"); err != nil {
		t.Fatal(err)
	}

	connection, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	js, err := connection.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.StreamInfo(streamName); err != nil {
		if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"moduverdan.>"}, Storage: nats.FileStorage}); err != nil {
			t.Fatal(err)
		}
	}
	// A previous run may have left the durable consumer behind; start from a clean one.
	_ = js.DeleteConsumer(streamName, durableName)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = RunConsumer(ctx, natsURL, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	eventID := fmt.Sprintf("consumer-test-%d", time.Now().UnixNano())
	// The stream outlives test runs, so the version makes this run's notes identifiable.
	version := fmt.Sprintf("9.%d.0", time.Now().UnixNano())
	valid := fmt.Sprintf(`{"eventId":%q,"schemaVersion":1,"moduleId":"reference","version":%q}`, eventID, version)
	// Distinct broker message IDs model a producer retry that bypasses broker deduplication.
	for i := 0; i < 2; i++ {
		msg := nats.NewMsg(InstalledSubject)
		msg.Data = []byte(valid)
		msg.Header.Set(nats.MsgIdHdr, fmt.Sprintf("%s-%d", eventID, i))
		if _, err := js.PublishMsg(msg); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := js.Publish(InstalledSubject, []byte(`not json`)); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		messages, err := store.Messages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var matching int
		for _, m := range messages {
			if strings.Contains(m.Body, version) {
				matching++
			}
		}
		info, infoErr := js.ConsumerInfo(streamName, durableName)
		if matching == 1 && infoErr == nil && info.NumPending == 0 && info.NumAckPending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("event not applied exactly once: notes=%d consumer=%+v", matching, info)
		}
		time.Sleep(200 * time.Millisecond)
	}

	time.Sleep(time.Second)
	messages, err := store.Messages(ctx)
	var matching int
	for _, m := range messages {
		if strings.Contains(m.Body, version) {
			matching++
		}
	}
	if err != nil || matching != 1 {
		t.Fatalf("exactly one note expected after redelivery: %#v error=%v", messages, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("consumer did not stop on cancellation")
	}
}

func TestConsumerReportsUnreachableBroker(t *testing.T) {
	err := RunConsumer(context.Background(), "nats://127.0.0.1:1", &fakeEventStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("an unreachable broker must be reported")
	}
}

func TestConsumerWaitsForTheStreamAndRecoversWhenItAppears(t *testing.T) {
	natsURL := os.Getenv("TEST_NATS_URL")
	if natsURL == "" {
		t.Skip("TEST_NATS_URL is not configured")
	}

	previous := retryDelay
	retryDelay = 100 * time.Millisecond
	t.Cleanup(func() { retryDelay = previous })

	unique := fmt.Sprintf("%d", time.Now().UnixNano())
	cfg := consumerConfig{
		url:     natsURL,
		stream:  "CONSUMER_TEST_" + unique,
		subject: "consumertest" + unique + ".installed.v1",
		durable: "consumer-test",
	}
	store := &fakeEventStore{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runConsumer(ctx, cfg, store, slog.New(slog.NewTextHandler(io.Discard, nil))) }()

	// The consumer is already waiting when the stream is created.
	time.Sleep(500 * time.Millisecond)
	connection, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	js, err := connection.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: cfg.stream, Subjects: []string{cfg.subject}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = js.DeleteStream(cfg.stream) })
	if _, err := js.Publish(cfg.subject, []byte(`{"eventId":"wait-1","schemaVersion":1,"moduleId":"reference","version":"1.0.0"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(cfg.subject, []byte(`{"eventId":"retry-1","schemaVersion":1,"moduleId":"reference","version":"1.0.1"}`)); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for len(store.snapshot()) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("events were not consumed after the stream appeared: %v", store.snapshot())
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancellation must stop the consumer cleanly: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("consumer did not stop")
	}
}
