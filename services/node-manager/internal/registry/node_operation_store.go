package registry

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrNotReady = errors.New("only ready nodes can be cordoned or uncordoned")
)

// BeginNodeOperation consumes the request's delegation nonce for a cordon or
// uncordon of a ready node and records the started operation in the audit log.
// The caller performs the cluster change and records the outcome.
func (s *Store) BeginNodeOperation(ctx context.Context, actor, nonce, id, action string) (Node, error) {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nonce) || !validID(id) {
		return Node{}, errors.New("invalid node operation request")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Node{}, fmt.Errorf("begin node operation: %w", err)
	}
	defer rollback(ctx, tx)
	var node Node
	err = tx.QueryRow(ctx, `SELECT id,name,internal_address,external_address,ssh_port,role,zone,state,created_by,created_at
		FROM node_manager.nodes WHERE id=$1 FOR UPDATE`, id).Scan(
		&node.ID, &node.Name, &node.InternalAddress, &node.ExternalAddress, &node.SSHPort, &node.Role, &node.Zone,
		&node.State, &node.CreatedBy, &node.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, ErrNotFound
	}
	if err != nil {
		return Node{}, fmt.Errorf("read node operation target: %w", err)
	}
	if node.State != "ready" {
		return Node{}, ErrNotReady
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce) VALUES ($1)`, nonce); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Node{}, ErrReplay
		}
		return Node{}, fmt.Errorf("consume node operation delegation: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome)
		VALUES ($1,$2,$3,'started')`, actor, action, id); err != nil {
		return Node{}, fmt.Errorf("audit node operation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Node{}, fmt.Errorf("commit node operation: %w", err)
	}
	return node, nil
}
