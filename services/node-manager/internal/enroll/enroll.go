// Package enroll runs the steps that join an approved node to the cluster.
// Every step is recorded as a state transition; a failing step ends the run
// as failed, and a node is only ready after its canary has passed.
package enroll

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

var ErrCanaryNotImplemented = errors.New("canary has not been implemented; node stays cordoned and failed")

// Store is the registry surface a run needs.
type Store interface {
	AdvanceEnrollment(ctx context.Context, jobID string, from, to registry.JobState, step string) error
	FinishEnrollment(ctx context.Context, actor, nodeID, jobID string, outcome registry.JobState, step, reason string) error
}

// Steps are the side effects of a run. A nil Canary means no canary exists
// yet, so the run cannot finish as ready.
type Steps struct {
	Preflight  func(ctx context.Context) error
	IssueToken func(ctx context.Context) (token string, revoke func(context.Context) error, err error)
	Bootstrap  func(ctx context.Context, token string) error
	AwaitReady func(ctx context.Context) error
	Cordon     func(ctx context.Context) error
	Canary     func(ctx context.Context) error
}

// Job is one enrollment run for one node.
type Job struct {
	Store   Store
	Actor   string
	NodeID  string
	JobID   string
	Steps   Steps
	Timeout time.Duration
}

// Run executes the run and returns its final state. It always records the
// outcome, even when ctx has expired, so a node never stays enrolling.
func (j Job) Run(ctx context.Context) registry.JobState {
	timeout := j.Timeout
	if timeout <= 0 {
		timeout = 45 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	step, err := j.execute(runCtx)
	outcome, reason := registry.JobReady, ""
	if err != nil {
		outcome, reason = registry.JobFailed, boundReason(err.Error())
	}
	finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	if finishErr := j.Store.FinishEnrollment(finishCtx, j.Actor, j.NodeID, j.JobID, outcome, step, reason); finishErr != nil {
		slog.Error("enrollment outcome not recorded", "node", j.NodeID, "job", j.JobID, "outcome", outcome, "error", finishErr)
		return registry.JobFailed
	}
	return outcome
}

// maxReasonBytes matches the registry limit; a longer reason would make
// FinishEnrollment reject the outcome and leave the node enrolling.
const maxReasonBytes = 512

func boundReason(reason string) string {
	if len(reason) <= maxReasonBytes {
		return reason
	}
	cut := maxReasonBytes
	for cut > 0 && !utf8.RuneStart(reason[cut]) {
		cut--
	}
	return reason[:cut]
}

// execute returns the last step it started, and the error if it failed.
func (j Job) execute(ctx context.Context) (string, error) {
	current := registry.JobPending
	move := func(to registry.JobState, step string) error {
		if err := j.Store.AdvanceEnrollment(ctx, j.JobID, current, to, step); err != nil {
			return fmt.Errorf("%s: %w", step, err)
		}
		current = to
		return nil
	}
	if err := move(registry.JobPreflight, "preflight"); err != nil {
		return "preflight", err
	}
	if err := j.Steps.Preflight(ctx); err != nil {
		return "preflight", fmt.Errorf("preflight: %w", err)
	}
	if err := move(registry.JobBootstrapping, "bootstrap"); err != nil {
		return "bootstrap", err
	}
	token, revoke, err := j.Steps.IssueToken(ctx)
	if err != nil {
		return "bootstrap", fmt.Errorf("issue join token: %w", err)
	}
	bootstrapErr := j.Steps.Bootstrap(ctx, token)
	revokeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if revokeErr := revoke(revokeCtx); revokeErr != nil && bootstrapErr == nil {
		// The token expires after 15 minutes anyway; the run still fails closed.
		return "bootstrap", fmt.Errorf("revoke join token: %w", revokeErr)
	}
	if bootstrapErr != nil {
		return "bootstrap", fmt.Errorf("bootstrap: %w", bootstrapErr)
	}
	if err := move(registry.JobVerifying, "verify"); err != nil {
		return "verify", err
	}
	if err := j.Steps.AwaitReady(ctx); err != nil {
		return "verify", fmt.Errorf("wait for Ready: %w", err)
	}
	if err := j.Steps.Cordon(ctx); err != nil {
		return "verify", fmt.Errorf("cordon node: %w", err)
	}
	if err := move(registry.JobCanary, "canary"); err != nil {
		return "canary", err
	}
	if j.Steps.Canary == nil {
		return "canary", ErrCanaryNotImplemented
	}
	if err := j.Steps.Canary(ctx); err != nil {
		return "canary", fmt.Errorf("canary: %w", err)
	}
	return "canary", nil
}
