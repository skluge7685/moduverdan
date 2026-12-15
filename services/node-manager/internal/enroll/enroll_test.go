package enroll

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

type fakeStore struct {
	transitions []registry.JobState
	finished    registry.JobState
	finishStep  string
	finishErr   error
}

func (f *fakeStore) AdvanceEnrollment(_ context.Context, _ string, _, to registry.JobState, _ string) error {
	f.transitions = append(f.transitions, to)
	return nil
}

func (f *fakeStore) FinishEnrollment(_ context.Context, _, _, _ string, outcome registry.JobState, step, _ string) error {
	f.finished, f.finishStep = outcome, step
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
