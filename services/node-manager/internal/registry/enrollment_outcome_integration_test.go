package registry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPostgresEnrollmentOutcomeLifecycle(t *testing.T) {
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

	if _, err := store.LatestEnrollment(ctx, strings.Repeat("0", 32)); !errors.Is(err, ErrNoEnrollment) {
		t.Fatalf("node without runs error=%v", err)
	}
	input := sampleInput()
	input.Name = fmt.Sprintf("lifecycle-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	fp := "SHA256:" + strings.Repeat("A", 43)
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "internal", fp); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state='approved' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	_, _, job, err := store.BeginEnrollment(ctx, "admin", testNonce(t), node.ID)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := store.LatestEnrollment(ctx, node.ID)
	if err != nil || latest.ID != job.ID || latest.State != JobPending {
		t.Fatalf("latest=%#v error=%v", latest, err)
	}

	if err := store.AdvanceEnrollment(ctx, job.ID, JobPending, JobReady, "skip"); err == nil {
		t.Fatal("advance skipped the state machine")
	}
	if err := store.AdvanceEnrollment(ctx, job.ID, JobPreflight, JobBootstrapping, "bootstrap"); !errors.Is(err, ErrEnrollmentChanged) {
		t.Fatalf("advance from stale state error=%v", err)
	}
	if err := store.AdvanceEnrollment(ctx, job.ID, JobPending, JobPreflight, "preflight"); err != nil {
		t.Fatal(err)
	}
	latest, err = store.LatestEnrollment(ctx, node.ID)
	if err != nil || latest.State != JobPreflight || latest.Step != "preflight" {
		t.Fatalf("advanced run=%#v error=%v", latest, err)
	}

	if err := store.FinishEnrollment(ctx, "admin", node.ID, job.ID, JobPending, "done", ""); err == nil {
		t.Fatal("finished enrollment with a non-terminal outcome")
	}
	if err := store.FinishEnrollment(ctx, "admin", node.ID, job.ID, JobReady, "canary", ""); err != nil {
		t.Fatal(err)
	}
	var nodeState string
	if err := store.pool.QueryRow(ctx, `SELECT state FROM node_manager.nodes WHERE id=$1`, node.ID).Scan(&nodeState); err != nil || nodeState != "ready" {
		t.Fatalf("node state=%q error=%v", nodeState, err)
	}
	if err := store.FinishEnrollment(ctx, "admin", node.ID, job.ID, JobFailed, "canary", "late"); !errors.Is(err, ErrEnrollmentChanged) {
		t.Fatalf("second finish error=%v", err)
	}
	if err := store.AdvanceEnrollment(ctx, job.ID, JobPreflight, JobFailed, "late"); !errors.Is(err, ErrEnrollmentChanged) {
		t.Fatalf("advance after finish error=%v", err)
	}
	var success int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log
		WHERE target=$1 AND action='node.enroll' AND outcome='success'`, node.ID).Scan(&success); err != nil || success != 1 {
		t.Fatalf("success audit count=%d error=%v", success, err)
	}
}

func TestPostgresFinishDecommissionRecordsFailure(t *testing.T) {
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
	input.Name = fmt.Sprintf("decommission-failure-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state='decommissioning' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishDecommission(ctx, "admin", node.ID, "drain", "pods still running"); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := store.pool.QueryRow(ctx, `SELECT state FROM node_manager.nodes WHERE id=$1`, node.ID).Scan(&state); err != nil || state != "decommissioning" {
		t.Fatalf("failed decommission state=%q error=%v", state, err)
	}
	var failed int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log
		WHERE target=$1 AND action='node.decommission' AND outcome='failed'`, node.ID).Scan(&failed); err != nil || failed != 1 {
		t.Fatalf("failed audit count=%d error=%v", failed, err)
	}
	if err := store.FinishDecommission(ctx, "", node.ID, "", ""); err == nil {
		t.Fatal("decommission outcome accepted an empty actor")
	}
}

func TestPostgresBeginLifecycleRejectsInvalidStatesAndReplay(t *testing.T) {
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

	if _, _, _, err := store.BeginEnrollment(ctx, "admin", testNonce(t), strings.Repeat("0", 32)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("enroll unknown node error=%v", err)
	}
	if _, _, err := store.BeginDecommission(ctx, "admin", testNonce(t), strings.Repeat("0", 32), ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("decommission unknown node error=%v", err)
	}

	newNode := func(name, state string, confirmKey bool) Node {
		t.Helper()
		input := sampleInput()
		input.Name = fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
		node, err := store.Register(ctx, "admin", testNonce(t), input)
		if err != nil {
			t.Fatal(err)
		}
		if confirmKey {
			fp := "SHA256:" + strings.Repeat("A", 43)
			if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "internal", fp); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state=$2 WHERE id=$1`, node.ID, state); err != nil {
			t.Fatal(err)
		}
		return node
	}

	pending := newNode("pending", "registered", true)
	if _, _, _, err := store.BeginEnrollment(ctx, "admin", testNonce(t), pending.ID); !errors.Is(err, ErrNotEnrollable) {
		t.Fatalf("enroll pending node error=%v", err)
	}
	unpinned := newNode("unpinned", "approved", false)
	if _, _, _, err := store.BeginEnrollment(ctx, "admin", testNonce(t), unpinned.ID); !errors.Is(err, ErrHostKeyNotConfirmed) {
		t.Fatalf("enroll without host key error=%v", err)
	}

	first := newNode("first", "approved", true)
	second := newNode("second", "approved", true)
	nonce := testNonce(t)
	if _, _, _, err := store.BeginEnrollment(ctx, "admin", nonce, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.BeginEnrollment(ctx, "admin", testNonce(t), first.ID); !errors.Is(err, ErrEnrollmentActive) {
		t.Fatalf("second active run error=%v", err)
	}
	if _, _, _, err := store.BeginEnrollment(ctx, "admin", nonce, second.ID); !errors.Is(err, ErrReplay) {
		t.Fatalf("replayed enrollment delegation error=%v", err)
	}

	ready := newNode("ready", "ready", true)
	decomNonce := testNonce(t)
	if _, _, err := store.BeginDecommission(ctx, "admin", decomNonce, ready.ID, ""); err != nil {
		t.Fatal(err)
	}
	otherReady := newNode("other-ready", "ready", true)
	if _, _, err := store.BeginDecommission(ctx, "admin", decomNonce, otherReady.ID, ""); !errors.Is(err, ErrReplay) {
		t.Fatalf("replayed decommission delegation error=%v", err)
	}
	approved := newNode("approved-only", "approved", true)
	if _, _, err := store.BeginDecommission(ctx, "admin", testNonce(t), approved.ID, ""); !errors.Is(err, ErrNotDecommissionable) {
		t.Fatalf("decommission approved node error=%v", err)
	}
}

func TestPostgresBeginEnrollmentAbandonsStaleRun(t *testing.T) {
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
	input.Name = fmt.Sprintf("stale-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "internal", "SHA256:"+strings.Repeat("A", 43)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state='approved' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	_, _, stale, err := store.BeginEnrollment(ctx, "admin", testNonce(t), node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.enrollment_jobs SET updated_at=now()-interval '3 hours' WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}

	recovered, _, fresh, err := store.BeginEnrollment(ctx, "admin", testNonce(t), node.ID)
	if err != nil || fresh.ID == stale.ID || recovered.State != "failed" {
		t.Fatalf("recovered state=%q job=%#v error=%v", recovered.State, fresh, err)
	}
	var abandoned int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log WHERE target=$1 AND outcome='abandoned'`, node.ID).Scan(&abandoned); err != nil || abandoned != 1 {
		t.Fatalf("abandoned audit rows=%d error=%v", abandoned, err)
	}
}

func TestPostgresBeginDecommissionAllowsRetryOfFailedRemoval(t *testing.T) {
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
	input.Name = fmt.Sprintf("retry-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "internal", "SHA256:"+strings.Repeat("A", 43)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state='ready' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	if _, fingerprint, err := store.BeginDecommission(ctx, "admin", testNonce(t), node.ID, ""); err != nil || fingerprint == "" {
		t.Fatalf("first decommission fingerprint=%q error=%v", fingerprint, err)
	}
	if err := store.FinishDecommission(ctx, "admin", node.ID, "remove", "drain failed"); err != nil {
		t.Fatal(err)
	}
	retried, fingerprint, err := store.BeginDecommission(ctx, "admin", testNonce(t), node.ID, "")
	if err != nil || retried.State != "decommissioning" || fingerprint == "" {
		t.Fatalf("retry state=%q fingerprint=%q error=%v", retried.State, fingerprint, err)
	}
}
