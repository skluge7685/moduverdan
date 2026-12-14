package platform

import (
	"bytes"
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
	freshHash := sha256.Sum256([]byte("fresh-session"))
	if err := store.CreateSession(ctx, freshHash[:], user, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var expired int
	if err := store.pool.QueryRow(ctx, "SELECT count(*) FROM platform.sessions WHERE expires_at < now()").Scan(&expired); err != nil || expired != 0 {
		t.Fatalf("expired sessions must be purged when a new session is created: count=%d error=%v", expired, err)
	}

	manifest := json.RawMessage(`{"metadata":{"id":"reference"}}`)
	if err := store.InstallModule(ctx, InstallParams{Manifest: manifest, ModuleID: "reference", Version: "0.1.0", FrontendURL: "https://module.example/", Status: "installed", Source: "upload:x.tgz", BundleDigest: "sha256:abc", Granted: []string{"reference.read"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.InstallModule(ctx, InstallParams{Manifest: manifest, ModuleID: "reference", Version: "0.1.0", FrontendURL: "https://module.example/", Status: "installed", Source: "upload:x.tgz", BundleDigest: "sha256:abc", Granted: []string{"reference.read"}}); !errors.Is(err, ErrModuleAlreadyInstalled) {
		t.Fatalf("same-version install error = %v, want ErrModuleAlreadyInstalled", err)
	}
	if err := store.InstallModule(ctx, InstallParams{Manifest: manifest, ModuleID: "reference", Version: "0.2.0", FrontendURL: "https://module.example/", Status: "installed", Source: "upload:x.tgz", BundleDigest: "sha256:def", Granted: []string{"reference.read"}}); err != nil {
		t.Fatal(err)
	}
	modules, err := store.Modules(ctx)
	if err != nil || len(modules) != 1 || modules[0].Version != "0.2.0" || modules[0].Source != "upload:x.tgz" || modules[0].BundleDigest != "sha256:def" {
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
		if pending.Subject != "platform.modules.installed.v1" {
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
		"ping":             store.Ping(ctx),
		"migrate":          store.migrate(ctx),
		"create session":   store.CreateSession(ctx, hash[:], User{Subject: "s"}, time.Now().Add(time.Hour)),
		"delete session":   store.DeleteSession(ctx, hash[:]),
		"install module":   store.InstallModule(ctx, InstallParams{Manifest: []byte(`{}`), ModuleID: "reference", Version: "0.1.0"}),
		"mark published":   store.MarkEventPublished(ctx, "event"),
		"save candidate":   store.SaveCandidate(ctx, ModuleCandidate{ID: "x", Report: json.RawMessage(`{}`), ExpiresAt: time.Now().Add(time.Hour)}),
		"delete candidate": store.DeleteCandidate(ctx, "x"),
	}
	_, checks["read candidate"] = store.Candidate(ctx, "x")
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

func TestPostgreSQLAuditLogIsAppendOnly(t *testing.T) {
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

	marker := "audit-integration-" + time.Now().Format("150405.000000000")
	if err := store.RecordAudit(ctx, AuditEntry{
		Actor: marker, Action: "module.install", Outcome: AuditSuccess, RemoteAddr: "203.0.113.9",
		Details: map[string]any{"module": "reference"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordAudit(ctx, AuditEntry{Actor: marker, Action: "x", Outcome: AuditDenied}); err != nil {
		t.Fatalf("an entry without details must be accepted: %v", err)
	}
	if err := store.RecordAudit(ctx, AuditEntry{Actor: marker, Action: "x", Outcome: "bogus"}); err == nil {
		t.Fatal("an unknown outcome must be rejected by the database")
	}

	records, err := store.RecentAudit(ctx, 2)
	if err != nil || len(records) != 2 {
		t.Fatalf("records=%#v error=%v", records, err)
	}
	if records[0].Outcome != AuditDenied || records[1].Details["module"] != "reference" || records[1].RemoteAddr != "203.0.113.9" || records[0].ID <= records[1].ID {
		t.Fatalf("newest record must come first with its details: %#v", records)
	}

	for name, statement := range map[string]string{
		"update":   "UPDATE platform.audit_log SET actor = 'tampered'",
		"delete":   "DELETE FROM platform.audit_log",
		"truncate": "TRUNCATE platform.audit_log",
	} {
		if _, err := store.pool.Exec(ctx, statement); err == nil {
			t.Errorf("%s of the audit trail must be rejected", name)
		}
	}

	store.Close()
	if err := store.RecordAudit(ctx, AuditEntry{Actor: "a", Action: "x", Outcome: AuditSuccess}); err == nil {
		t.Error("recording on a closed store must fail")
	}
	if _, err := store.RecentAudit(ctx, 1); err == nil {
		t.Error("reading from a closed store must fail")
	}
}

func TestPostgreSQLPlatformMigrationsAreRetrySafeAndTamperEvident(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}

	ctx := context.Background()
	for attempt := 0; attempt < 2; attempt++ {
		store, err := OpenStore(ctx, databaseURL)
		if err != nil {
			t.Fatalf("attempt %d: migrations must be safe to retry: %v", attempt, err)
		}
		var applied int
		if err := store.pool.QueryRow(ctx, "SELECT count(*) FROM platform.schema_migrations").Scan(&applied); err != nil || applied < 2 {
			t.Fatalf("applied migrations=%d error=%v", applied, err)
		}
		store.Close()
	}

	store, err := OpenStore(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.applyMigration(ctx, 1, "001_platform.sql", "sha256:tampered", "SELECT 1"); err == nil {
		t.Fatal("a migration whose checksum changed after it was applied must be rejected")
	}
	if err := store.applyMigration(ctx, 9999, "9999_broken.sql", "sha256:x", "THIS IS NOT SQL"); err == nil {
		t.Fatal("an invalid migration must be reported")
	}
}

func TestPostgreSQLStoreKeepsVerifiedCandidatesUntilTheyExpire(t *testing.T) {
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

	bundle := []byte("\x1f\x8b exactly the verified bytes \x00 with binary content")
	candidate := ModuleCandidate{
		ID: "candidate-live", CreatedBy: "admin", Source: "upload:x.tgz", ModuleID: "notes", Version: "1.0.0",
		BundleDigest: "sha256:abc", Bundle: bundle, Report: json.RawMessage(`{"ok":true}`), ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := store.SaveCandidate(ctx, candidate); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Candidate(ctx, "candidate-live")
	if err != nil || !bytes.Equal(stored.Bundle, bundle) || stored.ModuleID != "notes" || stored.CreatedBy != "admin" || string(stored.Report) != `{"ok": true}` {
		t.Fatalf("the stored bundle must be returned unchanged: %#v error=%v", stored, err)
	}

	expired := candidate
	expired.ID, expired.ExpiresAt = "candidate-expired", time.Now().Add(-time.Minute)
	if err := store.SaveCandidate(ctx, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Candidate(ctx, "candidate-expired"); !errors.Is(err, ErrCandidateNotFound) {
		t.Fatalf("an expired candidate must not be usable: %v", err)
	}
	third := candidate
	third.ID = "candidate-third"
	if err := store.SaveCandidate(ctx, third); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.pool.QueryRow(ctx, "SELECT count(*) FROM platform.module_candidates WHERE id = 'candidate-expired'").Scan(&left); err != nil || left != 0 {
		t.Fatalf("expired candidates must be purged when a new one is saved: left=%d error=%v", left, err)
	}
	if err := store.SaveCandidate(ctx, candidate); err == nil {
		t.Fatal("a duplicate candidate ID must be rejected")
	}

	if err := store.DeleteCandidate(ctx, "candidate-live"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Candidate(ctx, "candidate-live"); !errors.Is(err, ErrCandidateNotFound) {
		t.Fatalf("a deleted candidate must be gone: %v", err)
	}
	_ = store.DeleteCandidate(ctx, "candidate-third")
}
