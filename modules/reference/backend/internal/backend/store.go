package backend

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	pool *pgxpool.Pool
}

func OpenStore(ctx context.Context, databaseURL, migrationPath string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("create module database pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect module database: %w", err)
	}
	migration, err := os.ReadFile(migrationPath) //nolint:gosec // operator-supplied configuration path
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("read module migration: %w", err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		pool.Close()
		return nil, fmt.Errorf("apply module migration 001: %w", err)
	}
	return &Store{pool: pool}, nil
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
