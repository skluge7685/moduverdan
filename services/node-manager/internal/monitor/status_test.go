package monitor

import (
	"testing"
	"time"
)

func TestEvaluate(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-10 * time.Second)
	stale := now.Add(-61 * time.Second)

	cases := []struct {
		name   string
		in     Input
		status Status
	}{
		{"ready and fresh", Input{Now: now, ReadyStatus: "True", Heartbeat: fresh}, OK},
		{"stale heartbeat is unknown even when Ready", Input{Now: now, ReadyStatus: "True", Heartbeat: stale}, Unknown},
		{"missing heartbeat is unknown", Input{Now: now, ReadyStatus: "True"}, Unknown},
		{"missing Ready condition is unknown", Input{Now: now, Heartbeat: fresh}, Unknown},
		{"NotReady is down", Input{Now: now, ReadyStatus: "False", Heartbeat: fresh}, Down},
		{"Ready Unknown is down", Input{Now: now, ReadyStatus: "Unknown", Heartbeat: fresh}, Down},
		{"memory pressure degrades", Input{Now: now, ReadyStatus: "True", Heartbeat: fresh,
			Conditions: map[string]string{"MemoryPressure": "True"}}, Degraded},
		{"cordoned degrades", Input{Now: now, ReadyStatus: "True", Heartbeat: fresh, Unschedulable: true}, Degraded},
		{"pressure False is ok", Input{Now: now, ReadyStatus: "True", Heartbeat: fresh,
			Conditions: map[string]string{"DiskPressure": "False"}}, OK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Evaluate(tc.in).Status; got != tc.status {
				t.Fatalf("status = %s, want %s", got, tc.status)
			}
		})
	}
}
