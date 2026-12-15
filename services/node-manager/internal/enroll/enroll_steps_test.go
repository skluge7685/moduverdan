package enroll

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

// scriptedStore fails the named advance step and, when failFinish is set, the outcome record.
type scriptedStore struct {
	failAdvance string
	failFinish  bool
	finished    registry.JobState
	finishStep  string
	reason      string
	finishCalls int
}

func (s *scriptedStore) AdvanceEnrollment(_ context.Context, _ string, _, _ registry.JobState, step string) error {
	if step == s.failAdvance {
		return errors.New("db down")
	}
	return nil
}

func (s *scriptedStore) FinishEnrollment(_ context.Context, _, _, _ string, outcome registry.JobState, step, reason string) error {
	s.finishCalls++
	s.finished, s.finishStep, s.reason = outcome, step, reason
	if s.failFinish {
		return errors.New("registry unavailable")
	}
	return nil
}

// callLogSteps succeeds at every step and logs each call, so tests can check order.
func callLogSteps(calls *[]string) Steps {
	record := func(name string) func(context.Context) error {
		return func(context.Context) error { *calls = append(*calls, name); return nil }
	}
	return Steps{
		Preflight: record("preflight"),
		IssueToken: func(context.Context) (string, func(context.Context) error, error) {
			*calls = append(*calls, "issue")
			return "tok", func(context.Context) error { *calls = append(*calls, "revoke"); return nil }, nil
		},
		Bootstrap: func(_ context.Context, token string) error {
			*calls = append(*calls, "bootstrap:"+token)
			return nil
		},
		AwaitReady: record("ready"),
		Cordon:     record("cordon"),
		Canary:     record("canary"),
	}
}

func TestRunRecordsReadyAndRevokesTokenInOrder(t *testing.T) {
	var calls []string
	store := &scriptedStore{}
	got := Job{Store: store, Steps: callLogSteps(&calls)}.Run(context.Background())
	want := []string{"preflight", "issue", "bootstrap:tok", "revoke", "ready", "cordon", "canary"}
	if got != registry.JobReady || store.finished != registry.JobReady || store.reason != "" {
		t.Fatalf("outcome = %s, recorded %s %q; want ready", got, store.finished, store.reason)
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestRunStopsAndRecordsTheFailingStep(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(*Steps, *scriptedStore)
		wantStep   string
		wantReason string
		mustNotRun string
	}{
		{
			name:       "advance to preflight fails",
			setup:      func(_ *Steps, s *scriptedStore) { s.failAdvance = "preflight" },
			wantStep:   "preflight",
			wantReason: "preflight: db down",
			mustNotRun: "preflight",
		},
		{
			name:       "preflight fails",
			setup:      func(st *Steps, _ *scriptedStore) { st.Preflight = failing("disk full") },
			wantStep:   "preflight",
			wantReason: "preflight: disk full",
			mustNotRun: "issue",
		},
		{
			name:       "advance to bootstrap fails",
			setup:      func(_ *Steps, s *scriptedStore) { s.failAdvance = "bootstrap" },
			wantStep:   "bootstrap",
			wantReason: "bootstrap: db down",
			mustNotRun: "issue",
		},
		{
			name: "join token issue fails",
			setup: func(st *Steps, _ *scriptedStore) {
				st.IssueToken = func(context.Context) (string, func(context.Context) error, error) {
					return "", nil, errors.New("quota")
				}
			},
			wantStep:   "bootstrap",
			wantReason: "issue join token: quota",
			mustNotRun: "bootstrap:tok",
		},
		{
			name: "revoke fails after successful bootstrap",
			setup: func(st *Steps, _ *scriptedStore) {
				st.IssueToken = func(context.Context) (string, func(context.Context) error, error) {
					return "tok", func(context.Context) error { return errors.New("500") }, nil
				}
			},
			wantStep:   "bootstrap",
			wantReason: "revoke join token: 500",
			mustNotRun: "ready",
		},
		{
			name: "bootstrap and revoke both fail",
			setup: func(st *Steps, _ *scriptedStore) {
				st.Bootstrap = func(context.Context, string) error { return errors.New("ssh dropped") }
				st.IssueToken = func(context.Context) (string, func(context.Context) error, error) {
					return "tok", func(context.Context) error { return errors.New("500") }, nil
				}
			},
			wantStep:   "bootstrap",
			wantReason: "bootstrap: ssh dropped",
			mustNotRun: "ready",
		},
		{
			name:       "advance to verify fails",
			setup:      func(_ *Steps, s *scriptedStore) { s.failAdvance = "verify" },
			wantStep:   "verify",
			wantReason: "verify: db down",
			mustNotRun: "ready",
		},
		{
			name:       "node never becomes Ready",
			setup:      func(st *Steps, _ *scriptedStore) { st.AwaitReady = failing("timeout") },
			wantStep:   "verify",
			wantReason: "wait for Ready: timeout",
			mustNotRun: "cordon",
		},
		{
			name:       "cordon fails",
			setup:      func(st *Steps, _ *scriptedStore) { st.Cordon = failing("forbidden") },
			wantStep:   "verify",
			wantReason: "cordon node: forbidden",
			mustNotRun: "canary",
		},
		{
			name:       "advance to canary fails",
			setup:      func(_ *Steps, s *scriptedStore) { s.failAdvance = "canary" },
			wantStep:   "canary",
			wantReason: "canary: db down",
			mustNotRun: "canary",
		},
		{
			name:       "canary fails",
			setup:      func(st *Steps, _ *scriptedStore) { st.Canary = failing("dns") },
			wantStep:   "canary",
			wantReason: "canary: dns",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			steps := callLogSteps(&calls)
			store := &scriptedStore{}
			tc.setup(&steps, store)
			got := Job{Store: store, Steps: steps}.Run(context.Background())
			if got != registry.JobFailed || store.finished != registry.JobFailed {
				t.Fatalf("outcome = %s, recorded %s; want failed", got, store.finished)
			}
			if store.finishStep != tc.wantStep || !strings.Contains(store.reason, tc.wantReason) {
				t.Fatalf("recorded step %q reason %q; want step %q containing %q", store.finishStep, store.reason, tc.wantStep, tc.wantReason)
			}
			if tc.mustNotRun != "" && containsCall(calls, tc.mustNotRun) {
				t.Fatalf("calls = %v; %q must not run after the failure", calls, tc.mustNotRun)
			}
			if store.finishCalls != 1 {
				t.Fatalf("outcome recorded %d times, want once", store.finishCalls)
			}
		})
	}
}

func TestRunRevokesTokenAfterContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &scriptedStore{}
	revokeErr := errors.New("revoke saw a cancelled context")
	steps := Steps{
		Preflight: func(context.Context) error { return nil },
		IssueToken: func(context.Context) (string, func(context.Context) error, error) {
			return "tok", func(revokeCtx context.Context) error {
				if revokeCtx.Err() != nil {
					return revokeErr
				}
				return nil
			}, nil
		},
		Bootstrap: func(context.Context, string) error {
			cancel()
			return context.Canceled
		},
	}
	got := Job{Store: store, Steps: steps}.Run(ctx)
	if got != registry.JobFailed || store.finishStep != "bootstrap" {
		t.Fatalf("outcome = %s at %q; want failed at bootstrap", got, store.finishStep)
	}
	if strings.Contains(store.reason, revokeErr.Error()) {
		t.Fatal("token revoke ran with a cancelled context")
	}
	if store.finishCalls != 1 {
		t.Fatalf("outcome recorded %d times after cancellation, want once", store.finishCalls)
	}
}

func TestRunBoundsStepsByTimeout(t *testing.T) {
	store := &scriptedStore{}
	steps := okSteps()
	steps.AwaitReady = func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	got := Job{Store: store, Steps: steps, Timeout: 20 * time.Millisecond}.Run(context.Background())
	if got != registry.JobFailed || store.finishStep != "verify" || !strings.Contains(store.reason, "deadline exceeded") {
		t.Fatalf("outcome = %s at %q reason %q; want failed at verify by deadline", got, store.finishStep, store.reason)
	}
}

func TestRunReportsFailedWhenOutcomeCannotBeRecorded(t *testing.T) {
	store := &scriptedStore{failFinish: true}
	got := Job{Store: store, Steps: okSteps()}.Run(context.Background())
	if got != registry.JobFailed {
		t.Fatalf("outcome = %s; want failed when the ready outcome is not recorded", got)
	}
	if store.finishCalls != 1 {
		t.Fatalf("outcome recorded %d times, want once", store.finishCalls)
	}
}

func failing(message string) func(context.Context) error {
	return func(context.Context) error { return errors.New(message) }
}

func containsCall(calls []string, name string) bool {
	for _, call := range calls {
		if call == name || strings.HasPrefix(call, name+":") {
			return true
		}
	}
	return false
}
