package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var ErrModuleAlreadyInstalled = errors.New("module version is already installed")
var ErrSessionNotFound = errors.New("session does not exist")

type Store struct {
	pool *pgxpool.Pool
}

func OpenStore(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("create PostgreSQL pool: %w", err)
	}
	store := &Store{pool: pool}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	if err := store.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) Close() {
	s.pool.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

var migrationName = regexp.MustCompile(`^(\d+)_[A-Za-z0-9_.-]+\.sql$`)

// migrate applies the embedded numbered migrations in order. Applied versions
// are recorded with their checksum, so a restart or a concurrent instance never
// re-runs a migration and a modified released migration is rejected.
func (s *Store) migrate(ctx context.Context) error {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("read platform migrations: %w", err)
	}
	type migration struct {
		version int
		name    string
	}
	var migrations []migration
	for _, entry := range entries {
		match := migrationName.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			return fmt.Errorf("invalid migration version in %s: %w", entry.Name(), err)
		}
		migrations = append(migrations, migration{version: version, name: entry.Name()})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })

	if _, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS platform.schema_migrations (
			version INTEGER PRIMARY KEY,
			checksum TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("prepare migration history: %w", err)
	}
	for _, m := range migrations {
		content, err := migrationFiles.ReadFile("migrations/" + m.name)
		if err != nil {
			return fmt.Errorf("read platform migration %s: %w", m.name, err)
		}
		sum := sha256.Sum256(content)
		if err := s.applyMigration(ctx, m.version, m.name, "sha256:"+hex.EncodeToString(sum[:]), string(content)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, version int, name, checksum, sql string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin platform migration %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialises concurrent gateway instances starting at the same time.
	if _, err := tx.Exec(ctx, `LOCK TABLE platform.schema_migrations IN EXCLUSIVE MODE`); err != nil {
		return fmt.Errorf("lock migration history: %w", err)
	}
	var applied string
	err = tx.QueryRow(ctx, `SELECT checksum FROM platform.schema_migrations WHERE version = $1`, version).Scan(&applied)
	switch {
	case err == nil:
		if applied != checksum {
			return fmt.Errorf("platform migration %s was modified after it was applied", name)
		}
		return nil
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("read migration history: %w", err)
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return fmt.Errorf("apply platform migration %s: %w", name, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform.schema_migrations (version, checksum) VALUES ($1, $2)`, version, checksum); err != nil {
		return fmt.Errorf("record platform migration %s: %w", name, err)
	}
	return tx.Commit(ctx)
}

func (s *Store) CreateSession(ctx context.Context, tokenHash []byte, user User, expiresAt time.Time) error {
	// pgx encodes nil slices as NULL, which the NOT NULL columns reject.
	roles, permissions := user.Roles, user.Permissions
	if roles == nil {
		roles = []string{}
	}
	if permissions == nil {
		permissions = []string{}
	}
	// Expired sessions are useless; purge them whenever a new one is created.
	if _, err := s.pool.Exec(ctx, `DELETE FROM platform.sessions WHERE expires_at < now()`); err != nil {
		return fmt.Errorf("purge expired sessions: %w", err)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO platform.sessions
			(token_hash, subject, email, display_name, roles, permissions, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, tokenHash, user.Subject, user.Email, user.Name, roles, permissions, expiresAt)
	if err != nil {
		return fmt.Errorf("persist OIDC session: %w", err)
	}
	return nil
}

func (s *Store) Session(ctx context.Context, tokenHash []byte) (User, time.Time, error) {
	var user User
	var expiresAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT subject, email, display_name, roles, permissions, expires_at
		FROM platform.sessions
		WHERE token_hash = $1 AND expires_at > now()
	`, tokenHash).Scan(&user.Subject, &user.Email, &user.Name, &user.Roles, &user.Permissions, &expiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, time.Time{}, ErrSessionNotFound
		}
		return User{}, time.Time{}, err
	}
	return user, expiresAt, nil
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM platform.sessions WHERE token_hash = $1`, tokenHash); err != nil {
		return fmt.Errorf("delete OIDC session: %w", err)
	}
	return nil
}

type InstalledModule struct {
	ID                 string          `json:"id"`
	Version            string          `json:"version"`
	Status             string          `json:"status"`
	Manifest           json.RawMessage `json:"manifest"`
	GrantedPermissions []string        `json:"grantedPermissions"`
	FrontendURL        string          `json:"frontendUrl"`
	Source             string          `json:"source"`
	BundleDigest       string          `json:"bundleDigest"`
	InstalledAt        time.Time       `json:"installedAt"`
}

func (s *Store) Modules(ctx context.Context) ([]InstalledModule, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT module_id, version, status, manifest, granted_permissions, frontend_url, source, bundle_digest, installed_at
		FROM platform.modules
		ORDER BY module_id
	`)
	if err != nil {
		return nil, fmt.Errorf("list modules: %w", err)
	}
	defer rows.Close()

	modules := make([]InstalledModule, 0)
	for rows.Next() {
		var module InstalledModule
		if err := rows.Scan(
			&module.ID,
			&module.Version,
			&module.Status,
			&module.Manifest,
			&module.GrantedPermissions,
			&module.FrontendURL,
			&module.Source,
			&module.BundleDigest,
			&module.InstalledAt,
		); err != nil {
			return nil, fmt.Errorf("scan installed module: %w", err)
		}
		modules = append(modules, module)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate installed modules: %w", err)
	}
	return modules, nil
}

// InstallParams describes a verified and approved module.
type InstallParams struct {
	Manifest     []byte
	ModuleID     string
	Version      string
	FrontendURL  string
	Status       string // "installed" when the platform runs it, "approved" while it awaits deployment
	Source       string
	BundleDigest string
	Granted      []string
}

func (s *Store) InstallModule(ctx context.Context, params InstallParams) error {
	moduleID, version := params.ModuleID, params.Version
	eventID, err := randomID()
	if err != nil {
		return err
	}
	event := map[string]any{
		"eventId":       eventID,
		"schemaVersion": 1,
		"moduleId":      moduleID,
		"version":       version,
		"occurredAt":    time.Now().UTC(),
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode module-installed event: %w", err)
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin module installation transaction: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			slog.Error("rollback module installation", "error", rollbackErr)
		}
	}()

	tag, err := tx.Exec(ctx, `
		INSERT INTO platform.modules
			(module_id, version, status, manifest, granted_permissions, frontend_url, source, bundle_digest)
		VALUES ($1, $2, $6, $3, $4, $5, $7, $8)
		ON CONFLICT (module_id) DO UPDATE
			SET version = EXCLUDED.version,
				status = EXCLUDED.status,
				manifest = EXCLUDED.manifest,
				granted_permissions = EXCLUDED.granted_permissions,
				frontend_url = EXCLUDED.frontend_url,
				source = EXCLUDED.source,
				bundle_digest = EXCLUDED.bundle_digest,
				installed_at = now()
			WHERE platform.modules.version <> EXCLUDED.version
	`, moduleID, version, params.Manifest, params.Granted, params.FrontendURL, params.Status, params.Source, params.BundleDigest)
	if err != nil {
		return fmt.Errorf("persist installed module: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrModuleAlreadyInstalled
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO platform.outbox (event_id, subject, payload)
		VALUES ($1, $2, $3)
	`, eventID, "platform.modules.installed.v1", payload); err != nil {
		return fmt.Errorf("persist module-installed event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit module installation: %w", err)
	}
	return nil
}

type OutboxEvent struct {
	ID      string
	Subject string
	Payload []byte
}

func (s *Store) PendingEvents(ctx context.Context, limit int) ([]OutboxEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT event_id, subject, payload
		FROM platform.outbox
		WHERE published_at IS NULL
		ORDER BY created_at
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("read pending outbox events: %w", err)
	}
	defer rows.Close()

	events := make([]OutboxEvent, 0)
	for rows.Next() {
		var event OutboxEvent
		if err := rows.Scan(&event.ID, &event.Subject, &event.Payload); err != nil {
			return nil, fmt.Errorf("scan outbox event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outbox events: %w", err)
	}
	return events, nil
}

func (s *Store) MarkEventPublished(ctx context.Context, eventID string) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE platform.outbox
		SET published_at = now()
		WHERE event_id = $1 AND published_at IS NULL
	`, eventID); err != nil {
		return fmt.Errorf("mark outbox event published: %w", err)
	}
	return nil
}

func randomID() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate event ID: %w", err)
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(bytes)
	return fmt.Sprintf("%s-%s-%s-%s-%s", encoded[:8], encoded[8:12], encoded[12:16], encoded[16:20], encoded[20:]), nil
}

var ErrCandidateNotFound = errors.New("module candidate does not exist or has expired")

// ModuleCandidate is a verified bundle waiting for the administrator's approval.
// Bundle holds exactly the bytes that were verified.
type ModuleCandidate struct {
	ID           string
	CreatedBy    string
	Source       string
	ModuleID     string
	Version      string
	BundleDigest string
	Bundle       []byte
	Report       json.RawMessage
	ExpiresAt    time.Time
}

func (s *Store) SaveCandidate(ctx context.Context, candidate ModuleCandidate) error {
	// Expired candidates are useless; purge them whenever a new one is saved.
	if _, err := s.pool.Exec(ctx, `DELETE FROM platform.module_candidates WHERE expires_at < now()`); err != nil {
		return fmt.Errorf("purge expired module candidates: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO platform.module_candidates
			(id, created_by, source, module_id, version, bundle_digest, bundle, report, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, candidate.ID, candidate.CreatedBy, candidate.Source, candidate.ModuleID, candidate.Version,
		candidate.BundleDigest, candidate.Bundle, []byte(candidate.Report), candidate.ExpiresAt); err != nil {
		return fmt.Errorf("persist module candidate: %w", err)
	}
	return nil
}

func (s *Store) Candidate(ctx context.Context, id string) (ModuleCandidate, error) {
	var candidate ModuleCandidate
	var report []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, created_by, source, module_id, version, bundle_digest, bundle, report, expires_at
		FROM platform.module_candidates
		WHERE id = $1 AND expires_at > now()
	`, id).Scan(&candidate.ID, &candidate.CreatedBy, &candidate.Source, &candidate.ModuleID, &candidate.Version,
		&candidate.BundleDigest, &candidate.Bundle, &report, &candidate.ExpiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ModuleCandidate{}, ErrCandidateNotFound
		}
		return ModuleCandidate{}, fmt.Errorf("read module candidate: %w", err)
	}
	candidate.Report = report
	return candidate, nil
}

func (s *Store) DeleteCandidate(ctx context.Context, id string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM platform.module_candidates WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete module candidate: %w", err)
	}
	return nil
}
