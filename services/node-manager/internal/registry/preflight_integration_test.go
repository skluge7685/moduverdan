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

func TestPostgresPreflightRequiresConfirmedKeyAndAudits(t *testing.T) {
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
	input.Name = fmt.Sprintf("preflight-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.BeginPreflight(ctx, "admin", testNonce(t), node.ID, "internal"); !errors.Is(err, ErrHostKeyNotConfirmed) {
		t.Fatalf("unconfirmed key error=%v", err)
	}
	if _, _, err := store.BeginPreflight(ctx, "admin", testNonce(t), node.ID, "external"); !errors.Is(err, ErrAddressNotConfigured) {
		t.Fatalf("missing address error=%v", err)
	}
	if _, _, err := store.BeginPreflight(ctx, "admin", testNonce(t), strings.Repeat("0", 32), "internal"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing node error=%v", err)
	}
	fp := "SHA256:" + strings.Repeat("A", 43)
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "internal", fp); err != nil {
		t.Fatal(err)
	}
	nonce := testNonce(t)
	got, fingerprint, err := store.BeginPreflight(ctx, "admin", nonce, node.ID, "internal")
	if err != nil || got.ID != node.ID || fingerprint != fp {
		t.Fatalf("preflight node=%#v fingerprint=%q error=%v", got, fingerprint, err)
	}
	if _, _, err := store.BeginPreflight(ctx, "admin", nonce, node.ID, "internal"); !errors.Is(err, ErrReplay) {
		t.Fatalf("preflight replay error=%v", err)
	}
	if err := store.CompletePreflight(ctx, "admin", node.ID, "success"); err != nil {
		t.Fatal(err)
	}
	var auditCount int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log WHERE action='node.preflight' AND target=$1`, node.ID).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("preflight audit count=%d error=%v", auditCount, err)
	}
	if _, err := store.pool.Exec(ctx, `REVOKE INSERT ON node_manager.audit_log FROM node_manager`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := store.pool.Exec(context.Background(), `GRANT INSERT ON node_manager.audit_log TO node_manager`); err != nil {
			t.Errorf("restore audit permission: %v", err)
		}
	}()
	failedNonce := testNonce(t)
	if _, _, err := store.BeginPreflight(ctx, "admin", failedNonce, node.ID, "internal"); err == nil {
		t.Fatal("preflight started without audit")
	}
	if err := store.CompletePreflight(ctx, "admin", node.ID, "failed"); err == nil {
		t.Fatal("preflight outcome succeeded without audit")
	}
	var used int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.consumed_delegations WHERE nonce=$1`, failedNonce).Scan(&used); err != nil || used != 0 {
		t.Fatalf("unaudited preflight consumed nonce=%d error=%v", used, err)
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, _, err := store.BeginPreflight(cancelled, "admin", testNonce(t), node.ID, "internal"); err == nil {
		t.Fatal("preflight ignored cancellation")
	}
}

func TestPreflightStoreRejectsInvalidInput(t *testing.T) {
	store := &Store{}
	id := strings.Repeat("a", 32)
	for _, tc := range [][4]string{
		{"", id, id, "internal"}, {"admin", "bad", id, "internal"},
		{"admin", id, "bad", "internal"}, {"admin", id, id, "other"},
	} {
		if _, _, err := store.BeginPreflight(context.Background(), tc[0], tc[1], tc[2], tc[3]); err == nil {
			t.Fatal("invalid preflight accepted")
		}
	}
	for _, tc := range [][3]string{{"", id, "success"}, {"admin", "bad", "success"}, {"admin", id, "other"}} {
		if err := store.CompletePreflight(context.Background(), tc[0], tc[1], tc[2]); err == nil {
			t.Fatal("invalid preflight audit accepted")
		}
	}
}
