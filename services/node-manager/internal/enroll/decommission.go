package enroll

import (
	"context"
	"fmt"
	"time"
)

// DecommissionStore is the registry surface a decommission run needs.
type DecommissionStore interface {
	FinishDecommission(ctx context.Context, actor, nodeID, failedStep, reason string) error
}

// DecommissionSteps are the side effects of a run, executed in order. Guard and
// Uninstall are nil when the caller skipped them: an overridden data-tier guard
// and a run without host cleanup. The Node object is deleted after the
// uninstall, so a failed run can still be retried while the node is visible in
// the cluster.
type DecommissionSteps struct {
	Guard      func(ctx context.Context) error
	Cordon     func(ctx context.Context) error
	Drain      func(ctx context.Context) error
	Uninstall  func(ctx context.Context) error
	DeleteNode func(ctx context.Context) error
}

// Decommission is one removal run for one node.
type Decommission struct {
	Store   DecommissionStore
	Actor   string
	NodeID  string
	Steps   DecommissionSteps
	Timeout time.Duration
}

// Run executes the steps and records the outcome, even when ctx has expired.
// It returns the step error, if any.
func (d Decommission) Run(ctx context.Context) error {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = 45 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	step, err := d.execute(runCtx)
	reason := ""
	if err != nil {
		reason = boundReason(err.Error())
	}
	finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	if finishErr := d.Store.FinishDecommission(finishCtx, d.Actor, d.NodeID, step, reason); finishErr != nil {
		return fmt.Errorf("decommission outcome not recorded: %w", finishErr)
	}
	return err
}

// execute returns the failing step's name, and the error if one failed.
func (d Decommission) execute(ctx context.Context) (string, error) {
	type step struct {
		name string
		run  func(context.Context) error
	}
	plan := []step{{"cordon", d.Steps.Cordon}, {"drain", d.Steps.Drain}}
	if d.Steps.Guard != nil {
		plan = append([]step{{"guard", d.Steps.Guard}}, plan...)
	}
	if d.Steps.Uninstall != nil {
		plan = append(plan, step{"uninstall", d.Steps.Uninstall})
	}
	plan = append(plan, step{"delete-node", d.Steps.DeleteNode})
	for _, s := range plan {
		if err := s.run(ctx); err != nil {
			return s.name, fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return "", nil
}
