package backend

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
)

type fakeEventStore struct {
	mu    sync.Mutex
	seen  map[string]bool
	notes []string
	err   error
}

func (f *fakeEventStore) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.notes...)
}

func (f *fakeEventStore) ApplyInstalledEvent(_ context.Context, eventID, _, note string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	if f.seen[eventID] {
		return false, nil
	}
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	f.seen[eventID] = true
	f.notes = append(f.notes, note)
	return true, nil
}

func TestHandleInstalledSettlesEventsByOutcome(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	valid := `{"eventId":"e1","schemaVersion":1,"moduleId":"reference","version":"0.1.0"}`

	cases := map[string]struct {
		payload string
		store   *fakeEventStore
		want    Outcome
		notes   int
	}{
		"valid event":       {valid, &fakeEventStore{}, Ack, 1},
		"duplicate event":   {valid, &fakeEventStore{seen: map[string]bool{"e1": true}}, Ack, 0},
		"transient failure": {valid, &fakeEventStore{err: errors.New("database down")}, Retry, 0},
		"malformed JSON":    {`{`, &fakeEventStore{}, Drop, 0},
		"unknown schema":    {`{"eventId":"e2","schemaVersion":2,"moduleId":"reference","version":"1"}`, &fakeEventStore{}, Drop, 0},
		"missing event ID":  {`{"schemaVersion":1,"moduleId":"reference","version":"1"}`, &fakeEventStore{}, Drop, 0},
		"invalid module ID": {`{"eventId":"e3","schemaVersion":1,"moduleId":"../x","version":"1"}`, &fakeEventStore{}, Drop, 0},
		"missing version":   {`{"eventId":"e4","schemaVersion":1,"moduleId":"reference"}`, &fakeEventStore{}, Drop, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := HandleInstalled(context.Background(), tc.store, []byte(tc.payload), logger); got != tc.want {
				t.Fatalf("outcome = %d, want %d", got, tc.want)
			}
			if len(tc.store.notes) != tc.notes {
				t.Fatalf("notes = %v, want %d", tc.store.notes, tc.notes)
			}
		})
	}
}
