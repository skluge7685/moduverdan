package registry

import "fmt"

// JobState is the position of one enrollment run. A run only moves forward;
// any unfinished state may end in failed, and ready and failed are final.
type JobState string

const (
	JobPending       JobState = "pending"
	JobPreflight     JobState = "preflight"
	JobBootstrapping JobState = "bootstrapping"
	JobVerifying     JobState = "verifying"
	JobCanary        JobState = "canary"
	JobReady         JobState = "ready"
	JobFailed        JobState = "failed"
)

var jobOrder = []JobState{JobPending, JobPreflight, JobBootstrapping, JobVerifying, JobCanary, JobReady}

// Final reports whether the run has ended and no further transition is allowed.
func (s JobState) Final() bool { return s == JobReady || s == JobFailed }

// Advance checks that a run may move from one state to the next. Skipping a
// state is refused, so the canary cannot be bypassed on the way to ready.
func Advance(from, to JobState) error {
	if from.Final() {
		return fmt.Errorf("enrollment already finished as %s", from)
	}
	if to == JobFailed {
		return nil
	}
	for i, s := range jobOrder {
		if s == from {
			if i+1 < len(jobOrder) && jobOrder[i+1] == to {
				return nil
			}
			return fmt.Errorf("enrollment cannot move from %s to %s", from, to)
		}
	}
	return fmt.Errorf("unknown enrollment state %q", from)
}
