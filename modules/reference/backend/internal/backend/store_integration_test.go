package backend

import (
	"context"
	"os"
	"testing"
)

func TestPostgreSQLModuleStorePersistsMessages(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	store, err := OpenStore(ctx, databaseURL, "../../migrations/001_messages.sql")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if _, err := store.pool.Exec(ctx, "TRUNCATE reference.messages RESTART IDENTITY"); err != nil {
		t.Fatal(err)
	}
	if err := store.Ping(ctx); err != nil {
		t.Fatal(err)
	}

	messages, err := store.Messages(ctx)
	if err != nil || len(messages) != 0 {
		t.Fatalf("initial messages=%#v error=%v", messages, err)
	}
	created, err := store.AddMessage(ctx, "persisted note", "user-123")
	if err != nil {
		t.Fatal(err)
	}
	messages, err = store.Messages(ctx)
	if err != nil || len(messages) != 1 || messages[0] != created {
		t.Fatalf("messages=%#v created=%#v error=%v", messages, created, err)
	}
}

func TestPostgreSQLModuleStoreReportsFailures(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	if _, err := OpenStore(ctx, "postgres://reference:wrong@localhost:1/none?sslmode=disable&connect_timeout=1", "../../migrations/001_messages.sql"); err == nil {
		t.Fatal("an unreachable database must be reported")
	}
	if _, err := OpenStore(ctx, "not a database url", "../../migrations/001_messages.sql"); err == nil {
		t.Fatal("an invalid database URL must be reported")
	}
	if _, err := OpenStore(ctx, databaseURL, "missing.sql"); err == nil {
		t.Fatal("a missing migration file must be reported")
	}
	brokenMigration := t.TempDir() + "/broken.sql"
	if err := os.WriteFile(brokenMigration, []byte("CREATE TABLE reference.broken ("), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(ctx, databaseURL, brokenMigration); err == nil {
		t.Fatal("an invalid migration must be reported")
	}

	store, err := OpenStore(ctx, databaseURL, "../../migrations/001_messages.sql")
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	if err := store.Ping(ctx); err == nil {
		t.Error("ping on a closed store must fail")
	}
	if _, err := store.Messages(ctx); err == nil {
		t.Error("reading from a closed store must fail")
	}
	if _, err := store.AddMessage(ctx, "note", "user"); err == nil {
		t.Error("writing to a closed store must fail")
	}
}

// The platform role must not be able to touch the module schema.
func TestPostgreSQLModuleSchemaRejectsForeignRole(t *testing.T) {
	foreignURL := os.Getenv("TEST_FOREIGN_DATABASE_URL")
	if foreignURL == "" {
		t.Skip("TEST_FOREIGN_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	if _, err := OpenStore(ctx, foreignURL, "../../migrations/001_messages.sql"); err == nil {
		t.Fatal("a foreign role must not be able to migrate the module schema")
	}
}
