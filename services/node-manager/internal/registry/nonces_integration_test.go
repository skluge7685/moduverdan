package registry

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestPostgresPruneConsumedDelegations(t *testing.T) {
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
	if _, err := store.PruneConsumedDelegations(ctx, 0); err == nil {
		t.Fatal("zero prune limit must be rejected")
	}
	expired, fresh := testNonce(t), testNonce(t)
	if _, err := store.pool.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce, consumed_at) VALUES ($1, now() - interval '2 hours'), ($2, now())`, expired, fresh); err != nil {
		t.Fatal(err)
	}
	removed, err := store.PruneConsumedDelegations(ctx, 1)
	if err != nil || removed > 1 {
		t.Fatalf("bounded prune removed %d, err=%v", removed, err)
	}
	for {
		removed, err = store.PruneConsumedDelegations(ctx, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if removed < 1000 {
			break
		}
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM node_manager.consumed_delegations WHERE nonce IN ($1, $2)`, expired, fresh).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected only the fresh nonce to remain, found %d rows", count)
	}
}
