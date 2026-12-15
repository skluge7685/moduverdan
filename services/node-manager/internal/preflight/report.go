// Package preflight evaluates node checks before enrollment can be approved.
package preflight

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
)

type Status string

const (
	Pass Status = "pass"
	Warn Status = "warn"
	Fail Status = "fail"
)

type Check struct {
	ID     string `json:"id"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

type Report struct {
	Role       string    `json:"role"`
	External   bool      `json:"external"`
	ObservedAt time.Time `json:"observedAt"`
	Checks     []Check   `json:"checks"`
}

// Required checks describe the evidence the server, not the browser, must
// collect. A missing result is never interpreted as a successful check.
var required = [...]string{
	"ssh-reachability", "ssh-host-key", "host-prerequisites", "os", "architecture", "sudo",
	"cpu", "memory", "disk", "cgroup-v2", "swap", "time-sync", "clock-skew",
	"hostname-unique", "machine-id-unique", "ports", "k3s-state", "runtime-state",
	"api-reachability", "registry-reachability", "github-reachability",
}

// Assess rejects incomplete, malformed, failed, or stale reports. Only
// resource checks may warn (for recommendations above the minimum). It does
// not collect evidence; callers must trust only their own authenticated probes.
func Assess(report Report, now time.Time) error {
	if report.Role != "agent" && report.Role != "server" {
		return fmt.Errorf("invalid node role")
	}
	if report.External && report.Role != "agent" {
		return fmt.Errorf("external nodes must be agents")
	}
	if report.ObservedAt.IsZero() || report.ObservedAt.After(now) || now.Sub(report.ObservedAt) > 15*time.Minute {
		return fmt.Errorf("preflight report is missing, from the future, or stale")
	}
	wanted := make(map[string]bool, len(required)+1)
	for _, id := range required {
		wanted[id] = false
	}
	if report.External {
		wanted["wireguard-reachability"] = false
	}
	for _, check := range report.Checks {
		seen, exists := wanted[check.ID]
		if !exists {
			return fmt.Errorf("unknown preflight check %q", check.ID)
		}
		if seen {
			return fmt.Errorf("duplicate preflight check %q", check.ID)
		}
		if check.Detail == "" {
			return fmt.Errorf("preflight check %q has no detail", check.ID)
		}
		switch check.Status {
		case Pass:
		case Warn:
			if check.ID != "cpu" && check.ID != "memory" && check.ID != "disk" && check.ID != "swap" {
				return fmt.Errorf("preflight check %q requires a pass", check.ID)
			}
		case Fail:
			return fmt.Errorf("preflight check %q failed", check.ID)
		default:
			return fmt.Errorf("preflight check %q has invalid status", check.ID)
		}
		wanted[check.ID] = true
	}
	for _, id := range required {
		if !wanted[id] {
			return fmt.Errorf("preflight check %q is missing", id)
		}
	}
	if report.External && !wanted["wireguard-reachability"] {
		return fmt.Errorf("preflight check %q is missing", "wireguard-reachability")
	}
	return nil
}

// Identity returns the hostname and machine-ID digest the host reported, if
// their format checks passed. The caller must still check uniqueness.
func Identity(report Report) (hostname, machineDigest string) {
	for _, check := range report.Checks {
		if check.Status != Warn {
			continue
		}
		switch check.ID {
		case "hostname-unique":
			if target.ValidHostname(check.Detail) {
				hostname = check.Detail
			}
		case "machine-id-unique":
			digest := strings.TrimPrefix(check.Detail, "sha256:")
			if machineIDDigest.MatchString(digest) {
				machineDigest = digest
			}
		}
	}
	return hostname, machineDigest
}

var machineIDDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// SetCheck overrides a check result that the server determined itself.
func (r *Report) SetCheck(id string, status Status, detail string) {
	for i := range r.Checks {
		if r.Checks[i].ID == id {
			r.Checks[i] = Check{ID: id, Status: status, Detail: detail}
			return
		}
	}
	r.Checks = append(r.Checks, Check{ID: id, Status: status, Detail: detail})
}
