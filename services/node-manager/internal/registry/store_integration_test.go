package registry

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresRegistry(t *testing.T) {
	databaseURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("NODE_MANAGER_TEST_DATABASE_URL is not configured")
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil || !strings.HasSuffix(config.ConnConfig.Database, "_test") {
		t.Fatal("a dedicated database ending in _test is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const parallel = 3
	stores := make(chan *Store, parallel)
	errs := make(chan error, parallel)
	var wg sync.WaitGroup
	for i := 0; i < parallel; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store, err := Open(ctx, databaseURL)
			if err != nil {
				errs <- err
				return
			}
			stores <- store
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	close(stores)
	var store *Store
	var other *Store
	for opened := range stores {
		t.Cleanup(opened.Close)
		other = store
		store = opened
	}
	if t.Failed() || store == nil {
		t.Fatal("opening concurrent registry instances failed")
	}
	if err := store.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordAudit(ctx, "integration-admin", "node.list", "success"); err != nil {
		t.Fatal(err)
	}
	var readAudits int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log WHERE actor='integration-admin' AND action='node.list' AND outcome='success'`).Scan(&readAudits); err != nil || readAudits != 1 {
		t.Fatalf("read audit count=%d error=%v", readAudits, err)
	}
	input := sampleInput()
	input.Name = fmt.Sprintf("node-%d", time.Now().UnixNano())
	nonce := fmt.Sprintf("%032x", time.Now().UnixNano())
	node, err := store.Register(ctx, "integration-admin", nonce, input)
	if err != nil {
		t.Fatal(err)
	}
	if node.State != "registered" || node.CreatedBy != "integration-admin" || node.CreatedAt.IsZero() {
		t.Fatalf("unexpected registered node: %#v", node)
	}
	observationNonce := strings.Repeat("e", 32)
	observed, err := store.BeginHostKeyObservation(ctx, "integration-admin", observationNonce, node.ID)
	if err != nil || observed.ID != node.ID || observed.InternalAddress != input.InternalAddress {
		t.Fatalf("observation node=%#v error=%v", observed, err)
	}
	if _, err := store.BeginHostKeyObservation(ctx, "integration-admin", observationNonce, node.ID); !errors.Is(err, ErrReplay) {
		t.Fatalf("observation replay error=%v", err)
	}
	if _, err := store.BeginHostKeyObservation(ctx, "integration-admin", strings.Repeat("f", 32), strings.Repeat("0", 32)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing node error=%v", err)
	}
	if err := store.CompleteHostKeyObservation(ctx, "integration-admin", node.ID, "success"); err != nil {
		t.Fatal(err)
	}
	var observations int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log WHERE target=$1 AND action='node.observe-host-key'`, node.ID).Scan(&observations); err != nil || observations != 2 {
		t.Fatalf("observation audits=%d error=%v", observations, err)
	}
	input.Labels["example.org/storage"] = "changed"
	if node.Labels["example.org/storage"] != "ssd" {
		t.Fatal("returned node aliases the caller's labels")
	}
	input.Labels["example.org/storage"] = "ssd"
	replay := input
	replay.Name += "-replay"
	if _, err := store.Register(ctx, "integration-admin", nonce, replay); !errors.Is(err, ErrReplay) {
		t.Fatalf("replayed delegation error: %v", err)
	}
	if _, err := store.Register(ctx, "integration-admin", strings.Repeat("a", 32), input); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate registration error: %v", err)
	}
	nodes, err := store.List(ctx, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range nodes {
		if item.ID == node.ID {
			found = item.Name == input.Name && item.Labels["example.org/storage"] == "ssd"
		}
	}
	if !found {
		t.Fatal("registered node not returned with its labels")
	}
	later, err := store.List(ctx, node.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range later {
		if item.ID <= node.ID {
			t.Fatal("pagination returned an earlier node")
		}
	}
	var auditCount int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.audit_log WHERE target=$1 AND actor=$2 AND action='node.register'`, node.ID, "integration-admin").Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("expected one audit record, count=%d error=%v", auditCount, err)
	}
	if _, err := store.pool.Exec(ctx, `DELETE FROM node_manager.audit_log WHERE target=$1`, node.ID); err == nil {
		t.Fatal("audit record was deletable")
	}

	var checksum string
	if err := store.pool.QueryRow(ctx, `SELECT checksum FROM node_manager.schema_migrations WHERE version=1`).Scan(&checksum); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.schema_migrations SET checksum='tampered' WHERE version=1`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := store.pool.Exec(context.Background(), `UPDATE node_manager.schema_migrations SET checksum=$1 WHERE version=1`, checksum); err != nil {
			t.Errorf("restore migration checksum: %v", err)
		}
	}()
	if _, err := Open(ctx, databaseURL); err == nil || !strings.Contains(err.Error(), "modified") {
		t.Fatalf("modified migration not rejected: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE node_manager.schema_migrations SET checksum=$1 WHERE version=1`, checksum); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `REVOKE USAGE ON SCHEMA node_manager FROM node_manager`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := store.pool.Exec(context.Background(), `GRANT USAGE ON SCHEMA node_manager TO node_manager`); err != nil {
			t.Errorf("restore schema permission: %v", err)
		}
	}()
	if unavailable, err := Open(ctx, databaseURL); err == nil {
		unavailable.Close()
		t.Fatal("migration succeeded without schema access")
	}
	if _, err := store.pool.Exec(ctx, `GRANT USAGE ON SCHEMA node_manager TO node_manager`); err != nil {
		t.Fatal(err)
	}

	if _, err := store.pool.Exec(ctx, `REVOKE INSERT ON node_manager.audit_log FROM node_manager`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := store.pool.Exec(context.Background(), `GRANT INSERT ON node_manager.audit_log TO node_manager`); err != nil {
			t.Errorf("restore audit permission: %v", err)
		}
	}()
	input.Name += "-audit"
	if _, err := store.Register(ctx, "integration-admin", strings.Repeat("b", 32), input); err == nil {
		t.Fatal("registration succeeded without an audit record")
	}
	if err := store.RecordAudit(ctx, "integration-admin", "node.list", "success"); err == nil {
		t.Fatal("audit unexpectedly succeeded without permission")
	}
	if _, err := store.BeginHostKeyObservation(ctx, "integration-admin", strings.Repeat("9", 32), node.ID); err == nil {
		t.Fatal("host-key operation started without audit")
	}
	if err := store.CompleteHostKeyObservation(ctx, "integration-admin", node.ID, "failed"); err == nil {
		t.Fatal("host-key outcome succeeded without audit permission")
	}
	var nodeCount int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.nodes WHERE name=$1`, input.Name).Scan(&nodeCount); err != nil || nodeCount != 0 {
		t.Fatalf("unaudited registration persisted: count=%d error=%v", nodeCount, err)
	}
	var nonceCount int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.consumed_delegations WHERE nonce=$1`, strings.Repeat("b", 32)).Scan(&nonceCount); err != nil || nonceCount != 0 {
		t.Fatalf("failed registration consumed delegation: count=%d error=%v", nonceCount, err)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.consumed_delegations WHERE nonce=$1`, strings.Repeat("9", 32)).Scan(&nonceCount); err != nil || nonceCount != 0 {
		t.Fatalf("unaudited observation consumed delegation: count=%d error=%v", nonceCount, err)
	}

	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := store.Register(cancelled, "integration-admin", strings.Repeat("c", 32), input); err == nil {
		t.Fatal("registration ignored cancelled context")
	}
	if _, err := store.List(cancelled, "", 10); err == nil {
		t.Fatal("listing ignored cancelled context")
	}
	if _, err := store.BeginHostKeyObservation(cancelled, "integration-admin", strings.Repeat("3", 32), node.ID); err == nil {
		t.Fatal("host-key observation ignored cancelled context")
	}

	badURL, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	badURL.User = url.UserPassword(config.ConnConfig.User, "incorrect-test-password")
	if _, err := Open(ctx, badURL.String()); err == nil {
		t.Fatal("invalid database credentials accepted")
	}
	if other == nil {
		t.Fatal("missing second registry instance")
	}
	other.Close()
	if err := other.migrate(ctx); err == nil {
		t.Fatal("migration succeeded on a closed pool")
	}
	if _, err := other.Register(ctx, "integration-admin", strings.Repeat("d", 32), input); err == nil {
		t.Fatal("registration succeeded on a closed pool")
	}
	if _, err := other.List(ctx, "", 10); err == nil {
		t.Fatal("listing succeeded on a closed pool")
	}
	if _, err := other.BeginHostKeyObservation(ctx, "integration-admin", strings.Repeat("4", 32), node.ID); err == nil {
		t.Fatal("host-key observation succeeded on a closed pool")
	}
	if _, _, err := other.BeginPreflight(ctx, "integration-admin", strings.Repeat("4", 32), node.ID, "internal"); err == nil {
		t.Fatal("preflight succeeded on a closed pool")
	}

	badID := strings.Repeat("0", 32)
	if _, err := store.pool.Exec(ctx, `INSERT INTO node_manager.nodes
		(id,name,internal_address,external_address,ssh_port,role,zone,labels,state,created_by)
		VALUES ($1,'malformed-test-node','node.example','',22,'agent','test','[]','registered','test')`, badID); err == nil {
		t.Fatal("database accepted malformed node labels")
	}
	if _, err := store.pool.Exec(ctx, `INSERT INTO node_manager.nodes
		(id,name,internal_address,external_address,ssh_port,role,zone,labels,state,created_by)
		VALUES ($1,'malformed-test-node','node.example','',22,'agent','test','{"key":42}','registered','test')`, badID); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := store.pool.Exec(context.Background(), `DELETE FROM node_manager.nodes WHERE id=$1`, badID); err != nil {
			t.Errorf("remove malformed test node: %v", err)
		}
	}()
	if _, err := store.List(ctx, "", 1); err == nil {
		t.Fatal("malformed stored label values were accepted")
	}
	if _, err := store.BeginHostKeyObservation(ctx, "integration-admin", strings.Repeat("5", 32), badID); err == nil {
		t.Fatal("host-key observation accepted malformed labels")
	}
	if _, _, err := store.BeginPreflight(ctx, "integration-admin", strings.Repeat("5", 32), badID, "internal"); err == nil {
		t.Fatal("preflight accepted malformed labels")
	}
}

func TestOpenRejectsInvalidDatabaseURL(t *testing.T) {
	if _, err := Open(context.Background(), ""); err == nil {
		t.Fatal("missing database URL accepted")
	}
	if _, err := Open(context.Background(), "://invalid"); err == nil {
		t.Fatal("invalid database URL accepted")
	}
}

func TestRegistryRejectsInvalidAuditAndDelegations(t *testing.T) {
	store := &Store{}
	ctx := context.Background()
	for _, audit := range [][3]string{
		{"", "node.list", "success"},
		{strings.Repeat("a", 257), "node.list", "success"},
		{"admin", "unknown", "success"},
		{"admin", "node.list", "unknown"},
	} {
		if err := store.RecordAudit(ctx, audit[0], audit[1], audit[2]); err == nil {
			t.Fatal("invalid audit accepted")
		}
	}
	for _, input := range []struct{ actor, nonce string }{
		{"", strings.Repeat("a", 32)},
		{strings.Repeat("a", 257), strings.Repeat("a", 32)},
		{"admin", "short"},
		{"admin", strings.Repeat("A", 32)},
		{"admin", strings.Repeat("z", 32)},
	} {
		if _, err := store.Register(ctx, input.actor, input.nonce, sampleInput()); err == nil {
			t.Fatal("invalid registration identity accepted")
		}
	}
	if _, err := store.Register(ctx, "admin", strings.Repeat("a", 32), Input{}); err == nil {
		t.Fatal("invalid node accepted")
	}
	for _, invalid := range [][3]string{
		{"", strings.Repeat("a", 32), strings.Repeat("b", 32)},
		{"admin", "bad", strings.Repeat("b", 32)},
		{"admin", strings.Repeat("a", 32), "bad"},
	} {
		if _, err := store.BeginHostKeyObservation(ctx, invalid[0], invalid[1], invalid[2]); err == nil {
			t.Fatal("invalid host-key observation accepted")
		}
	}
	for _, invalid := range [][3]string{
		{"", strings.Repeat("a", 32), "success"},
		{"admin", "bad", "success"},
		{"admin", strings.Repeat("a", 32), "unknown"},
	} {
		if err := store.CompleteHostKeyObservation(ctx, invalid[0], invalid[1], invalid[2]); err == nil {
			t.Fatal("invalid host-key outcome accepted")
		}
	}
}

func TestPostgresRegistryRoleIsolation(t *testing.T) {
	nodeURL := os.Getenv("NODE_MANAGER_TEST_DATABASE_URL")
	foreignURL := os.Getenv("NODE_MANAGER_TEST_FOREIGN_DATABASE_URL")
	if nodeURL == "" || foreignURL == "" {
		t.Skip("node-manager and foreign test database URLs are required")
	}
	nodeConfig, err := pgxpool.ParseConfig(nodeURL)
	if err != nil {
		t.Fatal(err)
	}
	foreignConfig, err := pgxpool.ParseConfig(foreignURL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(nodeConfig.ConnConfig.Database, "_test") ||
		nodeConfig.ConnConfig.Database != foreignConfig.ConnConfig.Database ||
		nodeConfig.ConnConfig.Host != foreignConfig.ConnConfig.Host ||
		nodeConfig.ConnConfig.Port != foreignConfig.ConnConfig.Port ||
		nodeConfig.ConnConfig.User == foreignConfig.ConnConfig.User {
		t.Fatal("distinct roles in the same dedicated _test database are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, nodeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	foreign, err := pgxpool.New(ctx, foreignURL)
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if err := foreign.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = foreign.Exec(ctx, `SELECT * FROM node_manager.nodes LIMIT 1`)
	expectPermissionDenied(t, err)
	_, err = foreign.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome) VALUES ('x','x','x','x')`)
	expectPermissionDenied(t, err)
	if _, err := foreign.Exec(ctx, `CREATE TABLE IF NOT EXISTS node_other.isolation_check (value TEXT)`); err != nil {
		t.Fatal(err)
	}
	_, err = store.pool.Exec(ctx, `SELECT * FROM node_other.isolation_check`)
	expectPermissionDenied(t, err)
}

func expectPermissionDenied(t *testing.T, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("expected PostgreSQL permission denied, got %v", err)
	}
}
