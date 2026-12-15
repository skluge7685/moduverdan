package registry

import "testing"

func TestAdvanceFollowsOrderAndCannotSkipCanary(t *testing.T) {
	path := []JobState{JobPending, JobPreflight, JobBootstrapping, JobVerifying, JobCanary, JobReady}
	for i := 0; i+1 < len(path); i++ {
		if err := Advance(path[i], path[i+1]); err != nil {
			t.Fatalf("Advance(%s, %s): %v", path[i], path[i+1], err)
		}
	}
	if err := Advance(JobVerifying, JobReady); err == nil {
		t.Fatal("verifying must not skip the canary")
	}
	if err := Advance(JobPreflight, JobBootstrapping); err != nil {
		t.Fatal(err)
	}
	if err := Advance(JobBootstrapping, JobPreflight); err == nil {
		t.Fatal("a run must not move backwards")
	}
}

func TestAdvanceAllowsFailureFromAnyActiveState(t *testing.T) {
	for _, from := range []JobState{JobPending, JobPreflight, JobBootstrapping, JobVerifying, JobCanary} {
		if err := Advance(from, JobFailed); err != nil {
			t.Fatalf("Advance(%s, failed): %v", from, err)
		}
	}
}

func TestAdvanceRefusesFinishedRuns(t *testing.T) {
	for _, to := range []JobState{JobPending, JobCanary, JobReady, JobFailed} {
		if err := Advance(JobReady, to); err == nil {
			t.Fatalf("ready must not move to %s", to)
		}
		if err := Advance(JobFailed, to); err == nil {
			t.Fatalf("failed must not move to %s", to)
		}
	}
}

func TestAdvanceRejectsUnknownState(t *testing.T) {
	if err := Advance(JobState("unknown"), JobPreflight); err == nil {
		t.Fatal("unknown state must be refused")
	}
}
