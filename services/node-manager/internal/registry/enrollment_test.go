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

func TestPostgresAbandonedEnrollmentIsRecovered(t *testing.T) {
	databaseURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("NODE_MANAGER_TEST_DATABASE_URL is not configured")
	}
	if !strings.Contains(databaseURL, "/nodes_test?") {
		t.Fatal("a dedicated nodes_test database is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	input := sampleInput()
	input.Name = fmt.Sprintf("abandoned-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	fp := "SHA256:" + strings.Repeat("A", 43)
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "internal", fp); err != nil {
		t.Fatal(err)
	}
	// Approval runs the preflight pipeline; this test only needs an approved node.
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state='approved' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	_, _, first, err := store.BeginEnrollment(ctx, "admin", testNonce(t), node.ID)
	if err != nil {
		t.Fatalf("first enrollment: %v", err)
	}
	if _, _, _, err := store.BeginEnrollment(ctx, "admin", testNonce(t), node.ID); !errors.Is(err, ErrEnrollmentActive) {
		t.Fatalf("live run must block a second enrollment, got %v", err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.enrollment_jobs SET updated_at=now()-interval '3 hours' WHERE id=$1`, first.ID); err != nil {
		t.Fatal(err)
	}
	_, _, second, err := store.BeginEnrollment(ctx, "admin", testNonce(t), node.ID)
	if err != nil {
		t.Fatalf("enrollment after abandoned run: %v", err)
	}
	var firstState string
	if err := store.pool.QueryRow(ctx, `SELECT state FROM node_manager.enrollment_jobs WHERE id=$1`, first.ID).Scan(&firstState); err != nil || firstState != "failed" {
		t.Fatalf("abandoned run state=%q error=%v; want failed", firstState, err)
	}
	if second.ID == first.ID {
		t.Fatal("recovery must create a new run")
	}
	var abandoned int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log
		WHERE target=$1 AND action='node.enroll' AND outcome='abandoned'`, node.ID).Scan(&abandoned); err != nil || abandoned != 1 {
		t.Fatalf("abandoned audit count=%d error=%v", abandoned, err)
	}
}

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
