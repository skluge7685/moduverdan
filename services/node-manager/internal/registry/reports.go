package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
)

// NotApprovableError explains why a node cannot be approved yet. It is safe to
// return to the operator.
type NotApprovableError struct{ Reason string }

func (e NotApprovableError) Error() string { return e.Reason }

type Approval struct {
	NodeID           string    `json:"nodeId"`
	ApprovedBy       string    `json:"approvedBy"`
	ApprovedAt       time.Time `json:"approvedAt"`
	ReportObservedAt time.Time `json:"reportObservedAt"`
}

type queryRower interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// SaveReport stores the latest preflight report of a node, replacing the
// previous one. hostname and digest are the identity values the report
// carried before uniqueness was decided.
func (s *Store) SaveReport(ctx context.Context, actor, id string, report preflight.Report, hostname, digest string) error {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(id) {
		return errors.New("invalid preflight report")
	}
	body, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode preflight report: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO node_manager.node_reports(node_id,report,hostname,machine_id_digest,observed_by,observed_at)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (node_id) DO UPDATE SET report=EXCLUDED.report, hostname=EXCLUDED.hostname,
		machine_id_digest=EXCLUDED.machine_id_digest, observed_by=EXCLUDED.observed_by, observed_at=EXCLUDED.observed_at`,
		id, body, hostname, digest, actor, report.ObservedAt.UTC()); err != nil {
		return fmt.Errorf("save preflight report: %w", err)
	}
	return nil
}

// ErrNoReport means a node has no stored preflight report.
var ErrNoReport = errors.New("node has no preflight report")

// LatestReport returns the stored preflight report of a node.
func (s *Store) LatestReport(ctx context.Context, nodeID string) (preflight.Report, error) {
	if !validID(nodeID) {
		return preflight.Report{}, ErrNoReport
	}
	var body []byte
	err := s.pool.QueryRow(ctx, `SELECT report FROM node_manager.node_reports WHERE node_id=$1`, nodeID).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return preflight.Report{}, ErrNoReport
	}
	if err != nil {
		return preflight.Report{}, fmt.Errorf("read preflight report: %w", err)
	}
	var report preflight.Report
	if err := json.Unmarshal(body, &report); err != nil {
		return preflight.Report{}, fmt.Errorf("decode preflight report: %w", err)
	}
	return report, nil
}

// IdentityConflicts reports whether another node's latest report already uses
// the hostname or machine-ID digest. Empty values never conflict.
func (s *Store) IdentityConflicts(ctx context.Context, id, hostname, digest string) (bool, bool, error) {
	return identityConflicts(ctx, s.pool, id, hostname, digest)
}

func identityConflicts(ctx context.Context, q queryRower, id, hostname, digest string) (bool, bool, error) {
	var hostTaken, machineTaken bool
	if err := q.QueryRow(ctx, `SELECT COALESCE(bool_or($2<>'' AND hostname=$2), false),
		COALESCE(bool_or($3<>'' AND machine_id_digest=$3), false)
		FROM node_manager.node_reports WHERE node_id<>$1`, id, hostname, digest).Scan(&hostTaken, &machineTaken); err != nil {
		return false, false, fmt.Errorf("check node identity: %w", err)
	}
	return hostTaken, machineTaken, nil
}

// ApproveNode consumes the one-time delegation and approves a node only when
// its stored report passes the assessment now and its identity is still unique.
func (s *Store) ApproveNode(ctx context.Context, actor, nonce, id string, now time.Time) (Approval, error) {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nonce) || !validID(id) {
		return Approval{}, errors.New("invalid approval request")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Approval{}, fmt.Errorf("begin node approval: %w", err)
	}
	defer rollback(ctx, tx)
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce) VALUES ($1)`, nonce); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Approval{}, ErrReplay
		}
		return Approval{}, fmt.Errorf("consume approval delegation: %w", err)
	}
	var state string
	err = tx.QueryRow(ctx, `SELECT state FROM node_manager.nodes WHERE id=$1 FOR UPDATE`, id).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, ErrNotFound
	}
	if err != nil {
		return Approval{}, fmt.Errorf("lock approval target: %w", err)
	}
	if state == "approved" {
		return Approval{}, NotApprovableError{Reason: "node is already approved"}
	}
	var raw []byte
	var hostname, digest string
	var observedAt time.Time
	err = tx.QueryRow(ctx, `SELECT report,hostname,machine_id_digest,observed_at FROM node_manager.node_reports WHERE node_id=$1`, id).
		Scan(&raw, &hostname, &digest, &observedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, NotApprovableError{Reason: "no preflight report is stored for this node"}
	}
	if err != nil {
		return Approval{}, fmt.Errorf("read preflight report: %w", err)
	}
	var report preflight.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		return Approval{}, fmt.Errorf("decode preflight report: %w", err)
	}
	if err := preflight.Assess(report, now); err != nil {
		return Approval{}, NotApprovableError{Reason: err.Error()}
	}
	hostTaken, machineTaken, err := identityConflicts(ctx, tx, id, hostname, digest)
	if err != nil {
		return Approval{}, err
	}
	if hostTaken || machineTaken {
		return Approval{}, NotApprovableError{Reason: "hostname or machine ID is used by another node"}
	}
	approval := Approval{NodeID: id, ApprovedBy: actor, ApprovedAt: now.UTC(), ReportObservedAt: observedAt.UTC()}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.node_approvals(node_id,approved_by,approved_at,report_observed_at)
		VALUES ($1,$2,$3,$4)`, id, actor, approval.ApprovedAt, approval.ReportObservedAt); err != nil {
		return Approval{}, fmt.Errorf("record node approval: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE node_manager.nodes SET state='approved' WHERE id=$1`, id); err != nil {
		return Approval{}, fmt.Errorf("mark node approved: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome)
		VALUES ($1,'node.approve',$2,'success')`, actor, id); err != nil {
		return Approval{}, fmt.Errorf("audit node approval: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Approval{}, fmt.Errorf("commit node approval: %w", err)
	}
	return approval, nil
}
