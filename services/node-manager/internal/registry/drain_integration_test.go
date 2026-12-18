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

func TestPostgresDrainReportAndEnrollmentListing(t *testing.T) {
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
	input.Name = fmt.Sprintf("drain-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.LatestDrain(ctx, node.ID); !errors.Is(err, ErrNoDrain) {
		t.Fatalf("LatestDrain before any drain: error = %v; want ErrNoDrain", err)
	}
	if _, err := store.LatestReport(ctx, node.ID); !errors.Is(err, ErrNoReport) {
		t.Fatalf("LatestReport without a report: error = %v; want ErrNoReport", err)
	}

	jobID, err := store.StartDrain(ctx, "admin", node.ID)
	if err != nil {
		t.Fatalf("StartDrain: %v", err)
	}
	running, err := store.LatestDrain(ctx, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if running.ID != jobID || running.State != "running" || running.FinishedAt != nil {
		t.Fatalf("latest drain = %+v; want running job %s without finish time", running, jobID)
	}
	if err := store.FinishDrain(ctx, jobID, "completed"); err != nil {
		t.Fatal(err)
	}
	finished, err := store.LatestDrain(ctx, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finished.State != "completed" || finished.FinishedAt == nil {
		t.Fatalf("finished drain = %+v; want completed with finish time", finished)
	}

	if _, err := store.StartDrain(ctx, "admin", "not a valid id"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("StartDrain with invalid id: error = %v; want ErrNotFound", err)
	}

	report := passingReport(time.Now(), "drain-host", "")
	if err := store.SaveReport(ctx, "admin", node.ID, report, "drain-host", ""); err != nil {
		t.Fatal(err)
	}
	stored, err := store.LatestReport(ctx, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Checks) != len(report.Checks) {
		t.Fatalf("stored report has %d checks; want %d", len(stored.Checks), len(report.Checks))
	}
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "internal", "SHA256:"+strings.Repeat("A", 43)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state='approved' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	_, _, job, err := store.BeginEnrollment(ctx, "admin", testNonce(t), node.ID)
	if err != nil {
		t.Fatal(err)
	}
	enrollments, err := store.ListEnrollments(ctx, node.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(enrollments) != 1 || enrollments[0].ID != job.ID || enrollments[0].State != JobPending {
		t.Fatalf("enrollments = %+v; want the pending enrollment %s", enrollments, job.ID)
	}
}
