package registry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
)

func passingReport(now time.Time, hostname, digest string) preflight.Report {
	report := preflight.Report{Role: "agent", ObservedAt: now}
	for _, id := range []string{
		"ssh-reachability", "ssh-host-key", "host-prerequisites", "os", "architecture", "sudo",
		"cpu", "memory", "disk", "cgroup-v2", "swap", "time-sync", "clock-skew",
		"ports", "k3s-state", "runtime-state", "api-reachability", "registry-reachability", "github-reachability",
	} {
		report.Checks = append(report.Checks, preflight.Check{ID: id, Status: preflight.Pass, Detail: "verified"})
	}
	report.Checks = append(report.Checks,
		preflight.Check{ID: "hostname-unique", Status: preflight.Pass, Detail: hostname},
		preflight.Check{ID: "machine-id-unique", Status: preflight.Pass, Detail: "sha256:" + digest},
	)
	return report
}

func TestPostgresApprovalUsesStoredReportAndIsSingleUse(t *testing.T) {
	databaseURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("NODE_MANAGER_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	input := sampleInput()
	input.Name = fmt.Sprintf("approve-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	hostname := fmt.Sprintf("host-%d", time.Now().UnixNano())
	digest := fmt.Sprintf("%064x", time.Now().UnixNano())

	if _, err := store.ApproveNode(ctx, "admin", testNonce(t), node.ID, now); err == nil {
		t.Fatal("approval without a stored report succeeded")
	} else {
		var notApprovable NotApprovableError
		if !errors.As(err, &notApprovable) {
			t.Fatalf("missing report error=%v", err)
		}
	}

	report := passingReport(now, hostname, digest)
	report.Checks[0].Status = preflight.Fail
	if err := store.SaveReport(ctx, "admin", node.ID, report, hostname, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApproveNode(ctx, "admin", testNonce(t), node.ID, now); err == nil {
		t.Fatal("approval with a failed check succeeded")
	}

	report = passingReport(now, hostname, digest)
	if err := store.SaveReport(ctx, "admin", node.ID, report, hostname, digest); err != nil {
		t.Fatal(err)
	}
	nonce := testNonce(t)
	approval, err := store.ApproveNode(ctx, "admin", nonce, node.ID, now)
	if err != nil || approval.NodeID != node.ID || approval.ApprovedBy != "admin" {
		t.Fatalf("approval=%#v error=%v", approval, err)
	}
	if _, err := store.ApproveNode(ctx, "admin", nonce, node.ID, now); !errors.Is(err, ErrReplay) {
		t.Fatalf("replayed approval error=%v", err)
	}
	if _, err := store.ApproveNode(ctx, "admin", testNonce(t), node.ID, now); err == nil {
		t.Fatal("already approved node was approved again")
	}
	if _, err := store.ApproveNode(ctx, "admin", testNonce(t), strings.Repeat("0", 32), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing node error=%v", err)
	}
}

func TestPostgresApprovalRejectsIdentityConflict(t *testing.T) {
	databaseURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("NODE_MANAGER_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	suffix := time.Now().UnixNano()
	hostname := fmt.Sprintf("dup-%d", suffix)
	digest := fmt.Sprintf("%064x", suffix)
	for i := range 2 {
		input := sampleInput()
		input.Name = fmt.Sprintf("dup-%d-%d", suffix, i)
		node, err := store.Register(ctx, "admin", testNonce(t), input)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveReport(ctx, "admin", node.ID, passingReport(now, hostname, digest), hostname, digest); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := store.ApproveNode(ctx, "admin", testNonce(t), node.ID, now); err != nil {
				t.Fatal(err)
			}
			continue
		}
		hostTaken, machineTaken, err := store.IdentityConflicts(ctx, node.ID, hostname, digest)
		if err != nil || !hostTaken || !machineTaken {
			t.Fatalf("conflicts host=%v machine=%v error=%v", hostTaken, machineTaken, err)
		}
		if _, err := store.ApproveNode(ctx, "admin", testNonce(t), node.ID, now); err == nil {
			t.Fatal("duplicate identity was approved")
		}
	}
}

func TestPostgresBeginNodeOperationRequiresReadyNode(t *testing.T) {
	databaseURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("NODE_MANAGER_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	input := sampleInput()
	input.Name = fmt.Sprintf("operation-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginNodeOperation(ctx, "admin", testNonce(t), node.ID, "node.cordon"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("pending node error=%v", err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state='ready' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	nonce := testNonce(t)
	got, err := store.BeginNodeOperation(ctx, "admin", nonce, node.ID, "node.cordon")
	if err != nil || got.ID != node.ID || got.State != "ready" {
		t.Fatalf("operation node=%#v error=%v", got, err)
	}
	if _, err := store.BeginNodeOperation(ctx, "admin", nonce, node.ID, "node.cordon"); !errors.Is(err, ErrReplay) {
		t.Fatalf("replayed operation error=%v", err)
	}
	if _, err := store.BeginNodeOperation(ctx, "admin", testNonce(t), strings.Repeat("0", 32), "node.cordon"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing node error=%v", err)
	}
	var started int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log WHERE action='node.cordon' AND target=$1 AND outcome='started'`, node.ID).Scan(&started); err != nil || started != 1 {
		t.Fatalf("started audit count=%d error=%v", started, err)
	}
}

func TestPostgresSaveReportReplacesAndDetectsIdentityConflicts(t *testing.T) {
	databaseURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("NODE_MANAGER_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.SaveReport(ctx, " ", strings.Repeat("0", 32), preflight.Report{}, "", ""); err == nil {
		t.Fatal("report with blank actor was saved")
	}
	now := time.Now().UTC()
	hostname := fmt.Sprintf("conflict-%d", now.UnixNano())
	digest := strings.Repeat("c", 64)
	owner, err := store.Register(ctx, "admin", testNonce(t), sampleInput())
	if err != nil {
		t.Fatal(err)
	}
	oldDigest := strings.Repeat("e", 64)
	if err := store.SaveReport(ctx, "admin", owner.ID, passingReport(now, "old-host", oldDigest), "old-host", oldDigest); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveReport(ctx, "admin", owner.ID, passingReport(now, hostname, digest), hostname, digest); err != nil {
		t.Fatal(err)
	}
	hostTaken, machineTaken, err := store.IdentityConflicts(ctx, strings.Repeat("0", 32), hostname, digest)
	if err != nil || !hostTaken || !machineTaken {
		t.Fatalf("conflicts host=%v machine=%v error=%v", hostTaken, machineTaken, err)
	}
	hostTaken, machineTaken, err = store.IdentityConflicts(ctx, owner.ID, hostname, digest)
	if err != nil || hostTaken || machineTaken {
		t.Fatalf("own report conflicts host=%v machine=%v error=%v", hostTaken, machineTaken, err)
	}
	hostTaken, machineTaken, err = store.IdentityConflicts(ctx, strings.Repeat("0", 32), "", "")
	if err != nil || hostTaken || machineTaken {
		t.Fatalf("empty identity conflicts host=%v machine=%v error=%v", hostTaken, machineTaken, err)
	}
}
