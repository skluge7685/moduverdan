package enroll

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

type fakeStore struct {
	transitions []registry.JobState
	finished    registry.JobState
	finishStep  string
	finishErr   error
	reason      string
}

func (f *fakeStore) AdvanceEnrollment(_ context.Context, _ string, _, to registry.JobState, _ string) error {
	f.transitions = append(f.transitions, to)
	return nil
}

func (f *fakeStore) FinishEnrollment(_ context.Context, _, _, _ string, outcome registry.JobState, step, reason string) error {
	f.finished, f.finishStep, f.reason = outcome, step, reason
	return nil
}

func okSteps() Steps {
	return Steps{
		Preflight: func(context.Context) error { return nil },
		IssueToken: func(context.Context) (string, func(context.Context) error, error) {
			return "tok", func(context.Context) error { return nil }, nil
		},
		Bootstrap:  func(context.Context, string) error { return nil },
		AwaitReady: func(context.Context) error { return nil },
		Cordon:     func(context.Context) error { return nil },
		Canary:     func(context.Context) error { return nil },
	}
}

func TestRunReadyOnlyAfterCanary(t *testing.T) {
	store := &fakeStore{}
	got := Job{Store: store, Steps: okSteps()}.Run(context.Background())
	if got != registry.JobReady || store.finished != registry.JobReady {
		t.Fatalf("outcome = %s, recorded %s; want ready", got, store.finished)
	}
	want := []registry.JobState{registry.JobPreflight, registry.JobBootstrapping, registry.JobVerifying, registry.JobCanary}
	if !reflect.DeepEqual(store.transitions, want) {
		t.Fatalf("transitions = %v, want %v", store.transitions, want)
	}
}

func TestRunWithoutCanaryFailsClosed(t *testing.T) {
	store := &fakeStore{}
	steps := okSteps()
	steps.Canary = nil
	got := Job{Store: store, Steps: steps}.Run(context.Background())
	if got != registry.JobFailed || store.finishStep != "canary" {
		t.Fatalf("outcome = %s at %q; want failed at canary", got, store.finishStep)
	}
}

func TestRunBootstrapFailureRevokesToken(t *testing.T) {
	store := &fakeStore{}
	revoked := false
	steps := okSteps()
	steps.IssueToken = func(context.Context) (string, func(context.Context) error, error) {
		return "tok", func(context.Context) error { revoked = true; return nil }, nil
	}
	steps.Bootstrap = func(context.Context, string) error { return errors.New("ssh dropped") }
	got := Job{Store: store, Steps: steps}.Run(context.Background())
	if got != registry.JobFailed || store.finishStep != "bootstrap" {
		t.Fatalf("outcome = %s at %q; want failed at bootstrap", got, store.finishStep)
	}
	if !revoked {
		t.Fatal("join token was not revoked after a failed bootstrap")
	}
}

func TestRunStopsAtFirstFailingStep(t *testing.T) {
	store := &fakeStore{}
	steps := okSteps()
	steps.Preflight = func(context.Context) error { return errors.New("disk too small") }
	steps.Bootstrap = func(context.Context, string) error { t.Fatal("bootstrap must not run"); return nil }
	got := Job{Store: store, Steps: steps}.Run(context.Background())
	if got != registry.JobFailed || store.finishStep != "preflight" {
		t.Fatalf("outcome = %s at %q; want failed at preflight", got, store.finishStep)
	}
}

func TestRunBoundsLongFailureReason(t *testing.T) {
	store := &fakeStore{}
	steps := okSteps()
	// Multi-byte runes so that a byte cut would split one; the reason must stay valid UTF-8.
	long := strings.Repeat("ä", 400)
	steps.Bootstrap = func(context.Context, string) error { return errors.New(long) }
	Job{Store: store, Steps: steps}.Run(context.Background())
	if store.finished != registry.JobFailed {
		t.Fatalf("outcome = %s; want failed", store.finished)
	}
	idx := strings.Index(store.reason, "ä")
	if len(store.reason) > 512 || !utf8.ValidString(store.reason) || idx < 0 || !strings.HasPrefix(long, store.reason[idx:]) {
		t.Fatalf("reason len=%d valid=%v; want a valid, truncated copy of the error", len(store.reason), utf8.ValidString(store.reason))
	}
}
