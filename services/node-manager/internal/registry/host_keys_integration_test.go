package registry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func testNonce(t *testing.T) string {
	t.Helper()
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(value[:])
}

func TestPostgresHostKeyConfirmationIsAtomicAndReplaySafe(t *testing.T) {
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
	input.Name = fmt.Sprintf("host-key-%d", time.Now().UnixNano())
	node, err := store.Register(ctx, "admin", testNonce(t), input)
	if err != nil {
		t.Fatal(err)
	}
	fp := "SHA256:" + strings.Repeat("A", 43)
	nonce := testNonce(t)
	confirmed, err := store.ConfirmHostKey(ctx, "admin", nonce, node.ID, "internal", fp)
	if err != nil || confirmed.Fingerprint != fp || confirmed.ConfirmedAt.IsZero() {
		t.Fatalf("confirmation=%#v error=%v", confirmed, err)
	}
	if _, err := store.ConfirmHostKey(ctx, "admin", nonce, node.ID, "internal", fp); !errors.Is(err, ErrReplay) {
		t.Fatalf("replayed confirmation error=%v", err)
	}
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), node.ID, "external", fp); !errors.Is(err, ErrAddressNotConfigured) {
		t.Fatalf("unconfigured external address error=%v", err)
	}
	if _, err := store.ConfirmHostKey(ctx, "admin", testNonce(t), strings.Repeat("0", 32), "internal", fp); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown node error=%v", err)
	}
	var auditCount int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log
		WHERE target=$1 AND action='node.confirm-host-key' AND details->>'fingerprint'=$2`, node.ID, fp).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("fingerprint audit count=%d error=%v", auditCount, err)
	}
	if _, err := store.pool.Exec(ctx, `REVOKE INSERT ON node_manager.audit_log FROM node_manager`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := store.pool.Exec(context.Background(), `GRANT INSERT ON node_manager.audit_log TO node_manager`); err != nil {
			t.Errorf("restore audit permission: %v", err)
		}
	}()
	newFingerprint := "SHA256:" + strings.Repeat("B", 42) + "A"
	failedNonce := testNonce(t)
	if _, err := store.ConfirmHostKey(ctx, "admin", failedNonce, node.ID, "internal", newFingerprint); err == nil {
		t.Fatal("confirmation succeeded without audit permission")
	}
	var stored string
	if err := store.pool.QueryRow(ctx, `SELECT fingerprint FROM node_manager.host_keys WHERE node_id=$1 AND address_type='internal'`, node.ID).Scan(&stored); err != nil || stored != fp {
		t.Fatalf("failed confirmation changed fingerprint=%q error=%v", stored, err)
	}
	var used int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.consumed_delegations WHERE nonce=$1`, failedNonce).Scan(&used); err != nil || used != 0 {
		t.Fatalf("failed confirmation consumed nonce=%d error=%v", used, err)
	}
	if _, err := store.pool.Exec(ctx, `GRANT INSERT ON node_manager.audit_log TO node_manager`); err != nil {
		t.Fatal(err)
	}
	changed, err := store.ConfirmHostKey(ctx, "another-admin", failedNonce, node.ID, "internal", newFingerprint)
	if err != nil || changed.Fingerprint != newFingerprint || changed.ConfirmedBy != "another-admin" {
		t.Fatalf("replacement confirmation=%#v error=%v", changed, err)
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := store.ConfirmHostKey(cancelled, "admin", testNonce(t), node.ID, "internal", fp); err == nil {
		t.Fatal("confirmation ignored cancelled context")
	}
}

func TestHostKeyConfirmationRejectsInvalidInput(t *testing.T) {
	store := &Store{}
	validID := strings.Repeat("a", 32)
	validFP := "SHA256:" + strings.Repeat("A", 43)
	for _, tc := range [][5]string{
		{"", validID, validID, "internal", validFP},
		{"admin", "bad", validID, "internal", validFP},
		{"admin", validID, "bad", "internal", validFP},
		{"admin", validID, validID, "other", validFP},
		{"admin", validID, validID, "internal", "SHA256:invalid"},
	} {
		if _, err := store.ConfirmHostKey(context.Background(), tc[0], tc[1], tc[2], tc[3], tc[4]); err == nil {
			t.Fatal("invalid confirmation accepted")
		}
	}
}
