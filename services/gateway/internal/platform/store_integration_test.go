package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

func TestPostgreSQLStoreSessionsModulesAndOutbox(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	store, err := OpenStore(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if _, err := store.pool.Exec(ctx, "TRUNCATE platform.outbox, platform.modules, platform.sessions"); err != nil {
		t.Fatal(err)
	}
	if err := store.Ping(ctx); err != nil {
		t.Fatal(err)
	}

	user := User{
		Subject:     "integration-user",
		Email:       "integration@example.test",
		Name:        "Integration User",
		Roles:       []string{"platform-admin"},
		Permissions: []string{"reference.read"},
	}
	tokenHash := sha256.Sum256([]byte("session-token"))
	expiresAt := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	if err := store.CreateSession(ctx, tokenHash[:], user, expiresAt); err != nil {
		t.Fatal(err)
	}
	storedUser, storedExpiry, err := store.Session(ctx, tokenHash[:])
	if err != nil || storedUser.Subject != user.Subject || !storedExpiry.Equal(expiresAt) {
		t.Fatalf("session read user=%#v expiry=%v error=%v", storedUser, storedExpiry, err)
	}
	if err := store.DeleteSession(ctx, tokenHash[:]); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Session(ctx, tokenHash[:]); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("deleted session error = %v, want ErrSessionNotFound", err)
	}

	expiredHash := sha256.Sum256([]byte("expired-session"))
	if err := store.CreateSession(ctx, expiredHash[:], user, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Session(ctx, expiredHash[:]); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expired session error = %v, want ErrSessionNotFound", err)
	}

	manifest := json.RawMessage(`{"metadata":{"id":"reference"}}`)
	if err := store.InstallModule(ctx, manifest, "reference", "0.1.0", "https://module.example/", []string{"reference.read"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InstallModule(ctx, manifest, "reference", "0.1.0", "https://module.example/", []string{"reference.read"}); !errors.Is(err, ErrModuleAlreadyInstalled) {
		t.Fatalf("same-version install error = %v, want ErrModuleAlreadyInstalled", err)
	}
	if err := store.InstallModule(ctx, manifest, "reference", "0.2.0", "https://module.example/", []string{"reference.read"}); err != nil {
		t.Fatal(err)
	}
	modules, err := store.Modules(ctx)
	if err != nil || len(modules) != 1 || modules[0].Version != "0.2.0" {
		t.Fatalf("module inventory=%#v error=%v", modules, err)
	}
	events, err := store.PendingEvents(ctx, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("pending events=%#v error=%v", events, err)
	}
	versions := make(map[string]bool, len(events))
	for _, pending := range events {
		var event struct {
			SchemaVersion int    `json:"schemaVersion"`
			ModuleID      string `json:"moduleId"`
			Version       string `json:"version"`
		}
		if err := json.Unmarshal(pending.Payload, &event); err != nil ||
			event.SchemaVersion != 1 || event.ModuleID != "reference" {
			t.Fatalf("invalid versioned module event=%#v error=%v", event, err)
		}
		if pending.Subject != "moduverdan.modules.installed.v1" {
			t.Fatalf("event subject = %q", pending.Subject)
		}
		versions[event.Version] = true
	}
	if !versions["0.1.0"] || !versions["0.2.0"] {
		t.Fatalf("outbox does not contain both versioned installs: %#v", versions)
	}
	if err := store.MarkEventPublished(ctx, events[0].ID); err != nil {
		t.Fatal(err)
	}
	events, err = store.PendingEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Payload == nil {
		t.Fatalf("remaining events=%#v error=%v", events, err)
	}
}

func TestPostgreSQLStorePersistsSessionsWithoutRolesOrPermissions(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	store, err := OpenStore(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)

	tokenHash := sha256.Sum256([]byte("session-without-claims"))
	user := User{Subject: "no-claims-user"}
	if err := store.CreateSession(ctx, tokenHash[:], user, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("a session without roles or permissions must be persisted: %v", err)
	}
	stored, _, err := store.Session(ctx, tokenHash[:])
	if err != nil || stored.Subject != user.Subject || len(stored.Roles) != 0 || len(stored.Permissions) != 0 {
		t.Fatalf("unexpected stored session %#v: %v", stored, err)
	}
}

func TestPostgreSQLStoreReportsDatabaseFailures(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	if _, err := OpenStore(ctx, "postgres://platform:wrong-password@localhost:1/none?sslmode=disable&connect_timeout=1"); err == nil {
		t.Fatal("an unreachable database must be reported")
	}
	if _, err := OpenStore(ctx, "not a database url"); err == nil {
		t.Fatal("an invalid database URL must be reported")
	}

	store, err := OpenStore(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()

	hash := sha256.Sum256([]byte("closed-store"))
	checks := map[string]error{
		"ping":           store.Ping(ctx),
		"migrate":        store.migrate(ctx),
		"create session": store.CreateSession(ctx, hash[:], User{Subject: "s"}, time.Now().Add(time.Hour)),
		"delete session": store.DeleteSession(ctx, hash[:]),
		"install module": store.InstallModule(ctx, []byte(`{}`), "reference", "0.1.0", "http://localhost/", nil),
		"mark published": store.MarkEventPublished(ctx, "event"),
	}
	_, _, checks["read session"] = store.Session(ctx, hash[:])
	_, checks["list modules"] = store.Modules(ctx)
	_, checks["pending events"] = store.PendingEvents(ctx, 1)
	for name, err := range checks {
		if err == nil {
			t.Errorf("%s on a closed store must fail", name)
		}
	}
}

// A module role must not be able to migrate or read the platform schema.
func TestPostgreSQLPlatformSchemaRejectsForeignRole(t *testing.T) {
	foreignURL := os.Getenv("TEST_FOREIGN_DATABASE_URL")
	if foreignURL == "" {
		t.Skip("TEST_FOREIGN_DATABASE_URL is not configured")
	}

	if _, err := OpenStore(context.Background(), foreignURL); err == nil {
		t.Fatal("a module role must not be able to use the platform schema")
	}
}
