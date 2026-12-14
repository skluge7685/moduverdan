package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	pool *pgxpool.Pool
}

func OpenStore(ctx context.Context, databaseURL, migrationDir string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("create module database pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect module database: %w", err)
	}
	if err := migrate(ctx, pool, migrationDir); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

var migrationName = regexp.MustCompile(`^(\d+)_[A-Za-z0-9_.-]+\.sql$`)

// migrate applies the numbered *.sql files in order. Applied versions are
// recorded with their checksum, so a restart or a concurrent instance never
// re-runs a migration, and a modified released migration is rejected.
func migrate(ctx context.Context, pool *pgxpool.Pool, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read module migrations: %w", err)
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
	if len(migrations) == 0 {
		return fmt.Errorf("no module migrations found in %s", dir)
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })

	if _, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS reference.schema_migrations (
			version INTEGER PRIMARY KEY,
			checksum TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("prepare migration history: %w", err)
	}
	for _, m := range migrations {
		content, err := os.ReadFile(filepath.Join(dir, m.name)) //nolint:gosec // operator-supplied migration directory
		if err != nil {
			return fmt.Errorf("read module migration %s: %w", m.name, err)
		}
		sum := sha256.Sum256(content)
		checksum := "sha256:" + hex.EncodeToString(sum[:])
		if err := applyMigration(ctx, pool, m.version, m.name, checksum, string(content)); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration(ctx context.Context, pool *pgxpool.Pool, version int, name, checksum, sql string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin module migration %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialises concurrent instances starting at the same time.
	if _, err := tx.Exec(ctx, `LOCK TABLE reference.schema_migrations IN EXCLUSIVE MODE`); err != nil {
		return fmt.Errorf("lock migration history: %w", err)
	}
	var applied string
	err = tx.QueryRow(ctx, `SELECT checksum FROM reference.schema_migrations WHERE version = $1`, version).Scan(&applied)
	switch {
	case err == nil:
		if applied != checksum {
			return fmt.Errorf("module migration %s was modified after it was applied", name)
		}
		return nil
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("read migration history: %w", err)
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return fmt.Errorf("apply module migration %s: %w", name, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO reference.schema_migrations (version, checksum) VALUES ($1, $2)`, version, checksum); err != nil {
		return fmt.Errorf("record module migration %s: %w", name, err)
	}
	return tx.Commit(ctx)
}

func (s *Store) Close() {
	s.pool.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

type Message struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

func (s *Store) Messages(ctx context.Context) ([]Message, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, body, created_by, created_at
		FROM reference.messages
		ORDER BY created_at DESC, id DESC
		LIMIT 100
	`)
	if err != nil {
		return nil, fmt.Errorf("query module messages: %w", err)
	}
	defer rows.Close()

	messages := make([]Message, 0)
	for rows.Next() {
		var message Message
		if err := rows.Scan(&message.ID, &message.Body, &message.CreatedBy, &message.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan module message: %w", err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate module messages: %w", err)
	}
	return messages, nil
}

func (s *Store) AddMessage(ctx context.Context, body, createdBy string) (Message, error) {
	var message Message
	err := s.pool.QueryRow(ctx, `
		INSERT INTO reference.messages (body, created_by)
		VALUES ($1, $2)
		RETURNING id, body, created_by, created_at
	`, body, createdBy).Scan(&message.ID, &message.Body, &message.CreatedBy, &message.CreatedAt)
	if err != nil {
		return Message{}, fmt.Errorf("persist module message: %w", err)
	}
	return message, nil
}

// ApplyInstalledEvent records a platform "module installed" event exactly once.
// The idempotency marker and the resulting note are written in one transaction,
// so a redelivered event never creates a second note.
func (s *Store) ApplyInstalledEvent(ctx context.Context, eventID, subject, note string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin event transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		INSERT INTO reference.processed_events (event_id, subject)
		VALUES ($1, $2)
		ON CONFLICT (event_id) DO NOTHING
	`, eventID, subject)
	if err != nil {
		return false, fmt.Errorf("record processed event: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO reference.messages (body, created_by) VALUES ($1, 'platform')
	`, note); err != nil {
		return false, fmt.Errorf("persist event note: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit event transaction: %w", err)
	}
	return true, nil
}
