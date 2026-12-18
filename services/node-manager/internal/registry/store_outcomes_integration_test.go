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

func TestPostgresOutcomeGuards(t *testing.T) {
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
	input.Name = fmt.Sprintf("outcome-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}

	unknownID := "00000000000000000000000000000000"
	if _, err := store.LatestDrain(ctx, "not a valid id"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LatestDrain with invalid id: error = %v; want ErrNotFound", err)
	}
	if err := store.FinishDrain(ctx, "00000000-0000-0000-0000-000000000000", "completed"); err != nil {
		t.Fatalf("FinishDrain for an unknown job: %v; want no error", err)
	}

	if err := store.FinishDecommission(ctx, "", node.ID, "", ""); err == nil {
		t.Fatal("FinishDecommission accepted an empty actor")
	}
	if err := store.FinishDecommission(ctx, "admin", node.ID, "", ""); err == nil {
		t.Fatal("FinishDecommission succeeded for a node that is not decommissioning")
	}
	if _, _, err := store.BeginDecommission(ctx, "", testNonce(t), node.ID, ""); err == nil {
		t.Fatal("BeginDecommission accepted an empty actor")
	}
	if _, _, err := store.BeginDecommission(ctx, "admin", "bad nonce", node.ID, ""); err == nil {
		t.Fatal("BeginDecommission accepted an invalid nonce")
	}
	if _, _, err := store.BeginDecommission(ctx, "admin", testNonce(t), unknownID, ""); err == nil {
		t.Fatal("BeginDecommission accepted an unknown node")
	}
	if err := store.FinishDecommission(ctx, "admin", "bad id", "", ""); err == nil {
		t.Fatal("FinishDecommission accepted an invalid node ID")
	}
	if _, err := store.StartDrain(ctx, "admin", unknownID); err == nil {
		t.Fatal("StartDrain accepted an unknown node")
	}

	if err := store.SaveReport(ctx, "", node.ID, passingReport(time.Now(), "outcome-host", ""), "outcome-host", ""); err == nil {
		t.Fatal("SaveReport accepted an empty actor")
	}
	if err := store.SaveReport(ctx, "admin", "bad id", passingReport(time.Now(), "outcome-host", ""), "outcome-host", ""); err == nil {
		t.Fatal("SaveReport accepted an invalid node ID")
	}
	if _, err := store.LatestReport(ctx, "bad id"); !errors.Is(err, ErrNoReport) {
		t.Fatalf("LatestReport with invalid id: error = %v; want ErrNoReport", err)
	}
	if _, err := store.ApproveNode(ctx, "", testNonce(t), node.ID, time.Now()); err == nil {
		t.Fatal("ApproveNode accepted an empty actor")
	}
	if _, err := store.ApproveNode(ctx, "admin", "bad nonce", node.ID, time.Now()); err == nil {
		t.Fatal("ApproveNode accepted an invalid nonce")
	}
	if _, err := store.ApproveNode(ctx, "admin", testNonce(t), unknownID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ApproveNode for unknown node: error = %v; want ErrNotFound", err)
	}
	if _, err := store.ApproveNode(ctx, "admin", testNonce(t), node.ID, time.Now()); err == nil {
		t.Fatal("ApproveNode approved a node without a passing report")
	}
}
