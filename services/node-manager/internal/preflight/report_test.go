package preflight

import (
	"strings"
	"testing"
	"time"
)

func completeReport(now time.Time) Report {
	report := Report{Role: "agent", ObservedAt: now}
	for _, id := range required {
		report.Checks = append(report.Checks, Check{ID: id, Status: Pass, Detail: "verified"})
	}
	return report
}

func TestAssessRequiresEveryCheck(t *testing.T) {
	now := time.Now()
	report := completeReport(now)
	for i := range report.Checks {
		if report.Checks[i].ID == "cpu" {
			report.Checks[i].Status = Warn
		}
	}
	if err := Assess(report, now); err != nil {
		t.Fatal(err)
	}
	for i := range report.Checks {
		partial := completeReport(now)
		partial.Checks = append(partial.Checks[:i], partial.Checks[i+1:]...)
		if err := Assess(partial, now); err == nil {
			t.Fatalf("approved report without %s", report.Checks[i].ID)
		}
	}
}

func TestAssessAcceptsSwapWarning(t *testing.T) {
	now := time.Now()
	report := completeReport(now)
	for i := range report.Checks {
		if report.Checks[i].ID == "swap" {
			report.Checks[i].Status = Warn
		}
	}
	if err := Assess(report, now); err != nil {
		t.Fatal("swap warning should not block enrollment:", err)
	}
}

func TestAssessRejectsInvalidEvidence(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		change func(*Report)
		want   string
	}{
		{"failed", func(r *Report) { r.Checks[2].Status = Fail }, "failed"},
		{"unconfirmed host key", func(r *Report) { r.Checks[1].Status = Warn }, "requires a pass"},
		{"unknown status", func(r *Report) { r.Checks[2].Status = "unknown" }, "invalid status"},
		{"no detail", func(r *Report) { r.Checks[2].Detail = "" }, "no detail"},
		{"duplicate", func(r *Report) { r.Checks = append(r.Checks, r.Checks[0]) }, "duplicate"},
		{"unknown check", func(r *Report) { r.Checks = append(r.Checks, Check{ID: "other"}) }, "unknown preflight"},
		{"unknown role", func(r *Report) { r.Role = "other" }, "role"},
		{"external server", func(r *Report) { r.External, r.Role = true, "server" }, "external"},
		{"missing time", func(r *Report) { r.ObservedAt = time.Time{} }, "stale"},
		{"future time", func(r *Report) { r.ObservedAt = now.Add(time.Second) }, "future"},
		{"stale", func(r *Report) { r.ObservedAt = now.Add(-15*time.Minute - time.Second) }, "stale"},
		{"missing tunnel", func(r *Report) { r.External = true }, "wireguard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := completeReport(now)
			tc.change(&report)
			if err := Assess(report, now); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestAssessExternalAgentRequiresTunnelCheck(t *testing.T) {
	now := time.Now()
	report := completeReport(now)
	report.External = true
	report.Checks = append(report.Checks, Check{ID: "wireguard-reachability", Status: Pass, Detail: "verified"})
	if err := Assess(report, now); err != nil {
		t.Fatal(err)
	}
	report.Checks[len(report.Checks)-1].Status = Fail
	if err := Assess(report, now); err == nil {
		t.Fatal("approved failed tunnel check")
	}
}
