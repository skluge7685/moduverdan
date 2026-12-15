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

func TestPostgresDecommissionLifecycle(t *testing.T) {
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
	input.Name = fmt.Sprintf("decommission-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	fp := "SHA256:" + strings.Repeat("A", 43)
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "internal", fp); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.nodes SET state='ready' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	nonce := testNonce(t)
	started, fingerprint, err := store.BeginDecommission(ctx, "admin", nonce, node.ID, "")
	if err != nil {
		t.Fatalf("BeginDecommission: %v", err)
	}
	if fingerprint != fp || started.State != "decommissioning" {
		t.Fatalf("fingerprint=%q state=%q; want pinned fingerprint and decommissioning", fingerprint, started.State)
	}
	if _, _, err := store.BeginDecommission(ctx, "admin", nonce, node.ID, ""); !errors.Is(err, ErrReplay) {
		t.Fatalf("reused nonce error = %v; want ErrReplay", err)
	}
	if err := store.FinishDecommission(ctx, "admin", node.ID, "uninstall", "uninstall failed"); err != nil {
		t.Fatal(err)
	}
	retried, _, err := store.BeginDecommission(ctx, "admin", testNonce(t), node.ID, "")
	if err != nil || retried.State != "decommissioning" {
		t.Fatalf("retry after failed run: state=%q error=%v; want decommissioning", retried.State, err)
	}
	if err := store.FinishDecommission(ctx, "admin", node.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.BeginDecommission(ctx, "admin", testNonce(t), node.ID, ""); !errors.Is(err, ErrNotDecommissionable) {
		t.Fatalf("decommissioned node error = %v; want ErrNotDecommissionable", err)
	}
}
