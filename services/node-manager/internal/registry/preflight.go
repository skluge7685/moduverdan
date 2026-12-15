package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
)

// BeginPreflight consumes the one-time delegation and records the operation
// before any host connection. A confirmed key is mandatory.
func (s *Store) BeginPreflight(ctx context.Context, actor, nonce, id, address string) (Node, string, error) {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nonce) || !validID(id) ||
		(address != "internal" && address != "external") {
		return Node{}, "", errors.New("invalid preflight request")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Node{}, "", fmt.Errorf("begin preflight: %w", err)
	}
	defer rollback(ctx, tx)
	var node Node
	var labels []byte
	var fingerprint *string
	err = tx.QueryRow(ctx, `SELECT n.id,n.name,n.internal_address,n.external_address,n.ssh_port,n.role,n.zone,
		n.labels,n.state,n.created_by,n.created_at,h.fingerprint
		FROM node_manager.nodes n LEFT JOIN node_manager.host_keys h ON h.node_id=n.id AND h.address_type=$2
		WHERE n.id=$1 FOR UPDATE OF n`, id, address).Scan(
		&node.ID, &node.Name, &node.InternalAddress, &node.ExternalAddress, &node.SSHPort, &node.Role, &node.Zone,
		&labels, &node.State, &node.CreatedBy, &node.CreatedAt, &fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, "", ErrNotFound
	}
	if err != nil {
		return Node{}, "", fmt.Errorf("read preflight target: %w", err)
	}
	if err := json.Unmarshal(labels, &node.Labels); err != nil {
		return Node{}, "", fmt.Errorf("decode preflight target labels: %w", err)
	}
	if address == "external" && node.ExternalAddress == "" {
		return Node{}, "", ErrAddressNotConfigured
	}
	if fingerprint == nil || !sshhost.ValidFingerprint(*fingerprint) {
		return Node{}, "", ErrHostKeyNotConfirmed
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce) VALUES ($1)`, nonce); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Node{}, "", ErrReplay
		}
		return Node{}, "", fmt.Errorf("consume preflight delegation: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome,details)
		VALUES ($1,'node.preflight',$2,'started',jsonb_build_object('addressType',$3::text,'fingerprint',$4::text))`,
		actor, id, address, *fingerprint); err != nil {
		return Node{}, "", fmt.Errorf("audit preflight: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Node{}, "", fmt.Errorf("commit preflight: %w", err)
	}
	return node, *fingerprint, nil
}

func (s *Store) CompletePreflight(ctx context.Context, actor, id, outcome string) error {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(id) || (outcome != "success" && outcome != "failed") {
		return errors.New("invalid preflight outcome")
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome)
		VALUES ($1,'node.preflight',$2,$3)`, actor, id, outcome); err != nil {
		return fmt.Errorf("audit preflight outcome: %w", err)
	}
	return nil
}
