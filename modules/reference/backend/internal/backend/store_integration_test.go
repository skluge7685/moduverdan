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
	store, err := OpenStore(ctx, databaseURL, "../../migrations")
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
	if _, err := OpenStore(ctx, "postgres://reference:wrong@localhost:1/none?sslmode=disable&connect_timeout=1", "../../migrations"); err == nil {
		t.Fatal("an unreachable database must be reported")
	}
	if _, err := OpenStore(ctx, "not a database url", "../../migrations"); err == nil {
		t.Fatal("an invalid database URL must be reported")
	}
	if _, err := OpenStore(ctx, databaseURL, "missing-directory"); err == nil {
		t.Fatal("a missing migration directory must be reported")
	}
	if _, err := OpenStore(ctx, databaseURL, t.TempDir()); err == nil {
		t.Fatal("a directory without migrations must be reported")
	}
	brokenDir := t.TempDir()
	if err := os.WriteFile(brokenDir+"/900_broken.sql", []byte("CREATE TABLE reference.broken ("), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(ctx, databaseURL, brokenDir); err == nil {
		t.Fatal("an invalid migration must be reported")
	}

	store, err := OpenStore(ctx, databaseURL, "../../migrations")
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
	if _, err := OpenStore(ctx, foreignURL, "../../migrations"); err == nil {
		t.Fatal("a foreign role must not be able to migrate the module schema")
	}
}

func TestPostgreSQLMigrationsAreRetrySafeAndTamperEvident(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	for attempt := 0; attempt < 2; attempt++ {
		store, err := OpenStore(ctx, databaseURL, "../../migrations")
		if err != nil {
			t.Fatalf("attempt %d: migrations must be safe to retry: %v", attempt, err)
		}
		var applied int
		if err := store.pool.QueryRow(ctx, "SELECT count(*) FROM reference.schema_migrations").Scan(&applied); err != nil || applied < 2 {
			t.Fatalf("applied migrations=%d error=%v", applied, err)
		}
		store.Close()
	}

	tampered := t.TempDir()
	original, err := os.ReadFile("../../migrations/001_messages.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tampered+"/001_messages.sql", append(original, []byte("\n-- changed\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(ctx, databaseURL, tampered); err == nil {
		t.Fatal("a migration modified after it was applied must be rejected")
	}
}

func TestPostgreSQLApplyInstalledEventIsIdempotent(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	store, err := OpenStore(ctx, databaseURL, "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if _, err := store.pool.Exec(ctx, "TRUNCATE reference.processed_events; TRUNCATE reference.messages RESTART IDENTITY"); err != nil {
		t.Fatal(err)
	}

	for attempt, wantCreated := range []bool{true, false, false} {
		created, err := store.ApplyInstalledEvent(ctx, "event-1", InstalledSubject, "installed")
		if err != nil || created != wantCreated {
			t.Fatalf("delivery %d: created=%t error=%v, want created=%t", attempt+1, created, err, wantCreated)
		}
	}
	messages, err := store.Messages(ctx)
	if err != nil || len(messages) != 1 || messages[0].CreatedBy != "platform" {
		t.Fatalf("a redelivered event must create exactly one note: %#v error=%v", messages, err)
	}

	store.Close()
	if _, err := store.ApplyInstalledEvent(ctx, "event-2", InstalledSubject, "installed"); err == nil {
		t.Fatal("a closed store must report event failures")
	}
}
