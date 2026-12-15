package preflight

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

//go:embed host-preflight.sh
var hostScript string

type sessionOpener interface {
	NewSession() (*ssh.Session, error)
}

const outputLimit = 64 * 1024

type boundedOutput struct {
	buffer   bytes.Buffer
	overflow bool
	session  *ssh.Session
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > outputLimit-b.buffer.Len() {
		b.overflow = true
		_ = b.session.Close()
		return 0, errors.New("preflight output exceeds limit")
	}
	return b.buffer.Write(p)
}

// Collect executes the same host checks as the manual bootstrap. It returns
// only evidence those checks can establish; Assess still rejects the missing
// cluster-level and network checks. No supplied text is executed as a command.
func Collect(ctx context.Context, client *sshhost.Client, role, apiName, registry string, external bool) ([]Check, error) {
	if client == nil {
		return nil, errors.New("authenticated SSH client is required")
	}
	return collect(ctx, client, role, apiName, registry, external)
}

func collect(ctx context.Context, client sessionOpener, role, apiName, registry string, external bool) ([]Check, error) {
	if err := validateHostArguments(role, apiName, registry); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("preflight requires a deadline")
	}
	session, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("open preflight SSH session: %w", err)
	}
	defer func() { _ = session.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()
	stdout := &boundedOutput{session: session}
	stderr := &boundedOutput{session: session}
	session.Stdout, session.Stderr = stdout, stderr
	session.Stdin = strings.NewReader(hostScript)
	started := time.Now().Round(0)
	args := " --role " + role + " --api-name " + apiName + " --registry " + registry + " --enrollment"
	if external {
		args += " --external"
	}
	err = session.Run("env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C bash --noprofile --norc -s --" + args)
	finished := time.Now().Round(0)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if stdout.overflow || stderr.overflow {
		return nil, errors.New("preflight output exceeds limit")
	}
	exitCode := 0
	if err != nil {
		var exit *ssh.ExitError
		if !errors.As(err, &exit) || exit.ExitStatus() != 1 {
			return nil, fmt.Errorf("run preflight over SSH: %w", err)
		}
		exitCode = 1
	}
	return parseHostReport(stdout.buffer.String(), exitCode, role, external, started, finished)
}

func validateHostArguments(role, apiName, registry string) error {
	if role != "agent" && role != "server" {
		return errors.New("invalid node role")
	}
	if !target.ValidHostname(apiName) {
		return errors.New("invalid cluster API DNS name")
	}
	if _, err := netip.ParseAddr(apiName); err == nil {
		return errors.New("cluster API must use a DNS name")
	}
	if !target.ValidHostname(registry) {
		return errors.New("invalid registry DNS name")
	}
	return nil
}

// uniquenessPending lists script checks whose pass only proves the local value
// is well formed; the registry must confirm uniqueness before approval.
var uniquenessPending = map[string]bool{"hostname": true, "machine-id": true}

// informationalWarnings are host facts that do not block enrollment: resources
// Assess may warn about, swap, and the container virtualization notice (the
// supported test hosts are LXC containers that already run K3s).
var informationalWarnings = map[string]bool{"cpu": true, "memory": true, "disk": true, "swap": true, "virtualization": true}

// hostChecks maps the script's check IDs to the IDs Assess requires.
var hostChecks = map[string]string{
	"os": "os", "architecture": "architecture", "privileges": "sudo",
	"cpu": "cpu", "memory": "memory", "disk": "disk", "cgroups": "cgroup-v2",
	"swap": "swap", "time-sync": "time-sync", "reach-github.com": "github-reachability",
	"existing-k3s": "k3s-state", "runtime-state": "runtime-state",
	"hostname": "hostname-unique", "machine-id": "machine-id-unique",
	"api-reachability": "api-reachability", "registry-reachability": "registry-reachability",
	"wireguard-reachability": "wireguard-reachability",
}

func parseHostReport(output string, exitCode int, role string, external bool, started, finished time.Time) ([]Check, error) {
	var checks []Check
	seen := map[string]bool{}
	failures, warnings, summaryCount := 0, 0, 0
	blocked := false
	portStatus := Pass
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) == 4 && fields[1] == "failure(s)," && fields[3] == "warning(s)" {
			f, e1 := strconv.Atoi(fields[0])
			w, e2 := strconv.Atoi(fields[2])
			if e1 != nil || e2 != nil || f != failures || w != warnings || summaryCount != 0 {
				return nil, errors.New("invalid preflight summary")
			}
			summaryCount++
			continue
		}
		if len(fields) < 3 || summaryCount != 0 {
			return nil, errors.New("invalid preflight output")
		}
		status := Status(fields[0])
		switch status {
		case Pass:
		case Warn:
			warnings++
			if !informationalWarnings[fields[1]] {
				blocked = true
			}
		case Fail:
			failures++
			blocked = true
		default:
			return nil, errors.New("invalid preflight status")
		}
		id := fields[1]
		if (strings.HasPrefix(id, "port-") || id == "ports") && status != Pass {
			portStatus = Fail
		}
		if seen[id] {
			return nil, fmt.Errorf("duplicate preflight check %q", id)
		}
		seen[id] = true
		detail := strings.Join(fields[2:], " ")
		if len(detail) > 512 || !utf8.ValidString(detail) || strings.IndexFunc(detail, unicode.IsControl) != -1 {
			return nil, errors.New("invalid preflight check detail")
		}
		if id == "host-clock" {
			clock := Check{ID: "clock-skew", Status: Fail, Detail: "host clock could not be verified within 30 seconds"}
			seconds, err := strconv.ParseInt(detail, 10, 64)
			if status == Pass && err == nil && !finished.Before(started) {
				hostTime := time.Unix(seconds, 0)
				// Seconds are truncated; require the entire possible clock interval
				// to be within the limit despite SSH and command latency.
				if !hostTime.Before(finished.Add(-30*time.Second)) && !hostTime.Add(time.Second).After(started.Add(30*time.Second)) {
					clock.Status = Pass
					clock.Detail = "host clock is within 30 seconds"
				}
			}
			checks = append(checks, clock)
		}
		if mapped, ok := hostChecks[id]; ok {
			// Uniqueness is decided by the registry; a local value alone is only a warning.
			if uniquenessPending[id] && status == Pass {
				status = Warn
			}
			checks = append(checks, Check{ID: mapped, Status: status, Detail: detail})
		}
	}
	if summaryCount != 1 || (failures > 0) != (exitCode == 1) {
		return nil, errors.New("incomplete preflight output")
	}
	requiredIDs := []string{
		"os", "architecture", "privileges", "cpu", "memory", "disk",
		"virtualization", "cgroups", "swap", "kernel-overlay", "kernel-br_netfilter",
		"dev-kmsg", "kernel-wireguard", "time-sync", "hostname", "machine-id",
		"port-6443", "port-10250", "port-80", "port-443", "existing-k3s",
		"api-name", "api-reachability", "reach-github.com", "reach-update.k3s.io", "registry-reachability",
		"host-clock", "runtime-state",
	}
	if external {
		requiredIDs = append(requiredIDs, "wireguard-reachability")
	}
	if role == "server" {
		requiredIDs = append(requiredIDs, "port-2379", "port-2380")
	}
	for _, id := range requiredIDs {
		if !seen[id] {
			return nil, fmt.Errorf("host preflight check %q is missing", id)
		}
	}
	summary := Check{ID: "host-prerequisites", Status: Pass, Detail: "host checks passed"}
	if blocked {
		summary.Status = Fail
		summary.Detail = "one or more host checks failed or need attention"
	}
	checks = append(checks, summary)
	checks = append(checks, Check{ID: "ports", Status: portStatus, Detail: "required TCP ports checked"})
	return checks, nil
}
