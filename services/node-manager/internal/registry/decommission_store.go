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
	ErrNotDecommissionable = errors.New("only ready or failed agent nodes can be decommissioned")
)

// BeginDecommission marks an agent node as decommissioning and consumes the
// request's delegation nonce. A node left in decommissioning by a failed run
// may be retried with a new delegation. A non-empty overrideReason records that
// the data-tier guard was overridden by the administrator. It returns the pinned
// internal host key fingerprint for the optional uninstall.
func (s *Store) BeginDecommission(ctx context.Context, actor, nonce, id, overrideReason string) (Node, string, error) {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nonce) || !validID(id) ||
		len(overrideReason) > 256 {
		return Node{}, "", errors.New("invalid decommission request")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Node{}, "", fmt.Errorf("begin decommission: %w", err)
	}
	defer rollback(ctx, tx)
	var node Node
	var fingerprint *string
	err = tx.QueryRow(ctx, `SELECT n.id,n.name,n.internal_address,n.external_address,n.ssh_port,n.role,
		n.state,n.created_by,n.created_at,h.fingerprint
		FROM node_manager.nodes n LEFT JOIN node_manager.host_keys h ON h.node_id=n.id AND h.address_type='internal'
		WHERE n.id=$1 FOR UPDATE OF n`, id).Scan(
		&node.ID, &node.Name, &node.InternalAddress, &node.ExternalAddress, &node.SSHPort, &node.Role,
		&node.State, &node.CreatedBy, &node.CreatedAt, &fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, "", ErrNotFound
	}
	if err != nil {
		return Node{}, "", fmt.Errorf("read decommission target: %w", err)
	}
	if node.Role != "agent" || (node.State != "ready" && node.State != "failed" && node.State != "decommissioning") {
		return Node{}, "", ErrNotDecommissionable
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce) VALUES ($1)`, nonce); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Node{}, "", ErrReplay
		}
		return Node{}, "", fmt.Errorf("consume decommission delegation: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE node_manager.nodes SET state='decommissioning' WHERE id=$1`, id); err != nil {
		return Node{}, "", fmt.Errorf("mark node decommissioning: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome,details)
		VALUES ($1,'node.decommission',$2,'started',jsonb_build_object('previousState',$3::text,'overrideReason',NULLIF($4::text,'')))`,
		actor, id, node.State, overrideReason); err != nil {
		return Node{}, "", fmt.Errorf("audit decommission: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Node{}, "", fmt.Errorf("commit decommission: %w", err)
	}
	node.State = "decommissioning"
	if fingerprint == nil {
		return node, "", nil
	}
	return node, *fingerprint, nil
}

// FinishDecommission records the outcome. Success deletes the node registration
// and its dependent rows; the audit row keeps the record. A failure sets the node
// to failed, so the removal can be retried and the UI stops showing it as busy.
func (s *Store) FinishDecommission(ctx context.Context, actor, nodeID string, failedStep, reason string) error {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nodeID) || len(failedStep) > 64 || len(reason) > 512 {
		return errors.New("invalid decommission outcome")
	}
	outcome := "success"
	if failedStep != "" {
		outcome = "failed"
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin decommission outcome: %w", err)
	}
	defer rollback(ctx, tx)
	if outcome == "failed" {
		if _, err := tx.Exec(ctx, `UPDATE node_manager.nodes SET state='failed' WHERE id=$1 AND state='decommissioning'`, nodeID); err != nil {
			return fmt.Errorf("set node state: %w", err)
		}
	} else {
		var state string
		if err := tx.QueryRow(ctx, `SELECT state FROM node_manager.nodes WHERE id=$1 FOR UPDATE`, nodeID).Scan(&state); err != nil {
			return fmt.Errorf("lock node: %w", err)
		}
		if state != "decommissioning" {
			return fmt.Errorf("node is %s, not decommissioning", state)
		}
		for _, table := range []string{"enrollment_jobs", "drain_jobs", "host_keys", "node_approvals", "node_reports"} {
			if _, err := tx.Exec(ctx, `DELETE FROM node_manager.`+table+` WHERE node_id=$1`, nodeID); err != nil {
				return fmt.Errorf("delete %s: %w", table, err)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM node_manager.nodes WHERE id=$1`, nodeID); err != nil {
			return fmt.Errorf("delete node registration: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome,details)
		VALUES ($1,'node.decommission',$2,$3,jsonb_build_object('step',$4::text,'reason',$5::text))`,
		actor, nodeID, outcome, failedStep, reason); err != nil {
		return fmt.Errorf("audit decommission outcome: %w", err)
	}
	return tx.Commit(ctx)
}
