package registry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
)

// Enrollment is one run that joins an approved node to the cluster.
type Enrollment struct {
	ID        string    `json:"id"`
	NodeID    string    `json:"nodeId"`
	State     JobState  `json:"state"`
	Step      string    `json:"step"`
	Reason    string    `json:"reason"`
	StartedBy string    `json:"startedBy"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

var (
	ErrNotEnrollable     = errors.New("node must be approved before enrollment")
	ErrEnrollmentActive  = errors.New("an enrollment is already running for this node")
	ErrEnrollmentChanged = errors.New("enrollment state changed concurrently")
	ErrNoEnrollment      = errors.New("node has no enrollment")
)

// BeginEnrollment consumes the one-time delegation, requires an approved (or
// previously failed) node with a confirmed internal host key, and creates the
// run. Only one run per node can be active.
func (s *Store) BeginEnrollment(ctx context.Context, actor, nonce, id string) (Node, string, Enrollment, error) {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nonce) || !validID(id) {
		return Node{}, "", Enrollment{}, errors.New("invalid enrollment request")
	}
	jobID, err := randomJobID()
	if err != nil {
		return Node{}, "", Enrollment{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Node{}, "", Enrollment{}, fmt.Errorf("begin enrollment: %w", err)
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
		return Node{}, "", Enrollment{}, ErrNotFound
	}
	if err != nil {
		return Node{}, "", Enrollment{}, fmt.Errorf("read enrollment target: %w", err)
	}
	if node.State == "enrolling" {
		recovered, err := abandonStaleEnrollment(ctx, tx, actor, id)
		if err != nil {
			return Node{}, "", Enrollment{}, err
		}
		if !recovered {
			return Node{}, "", Enrollment{}, ErrEnrollmentActive
		}
		node.State = "failed"
	}
	if node.State != "approved" && node.State != "failed" {
		return Node{}, "", Enrollment{}, ErrNotEnrollable
	}
	if fingerprint == nil || !sshhost.ValidFingerprint(*fingerprint) {
		return Node{}, "", Enrollment{}, ErrHostKeyNotConfirmed
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce) VALUES ($1)`, nonce); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Node{}, "", Enrollment{}, ErrReplay
		}
		return Node{}, "", Enrollment{}, fmt.Errorf("consume enrollment delegation: %w", err)
	}
	var job Enrollment
	err = tx.QueryRow(ctx, `INSERT INTO node_manager.enrollment_jobs(id,node_id,state,started_by)
		VALUES ($1,$2,'pending',$3)
		RETURNING id,node_id,state,step,reason,started_by,started_at,updated_at`, jobID, id, actor).Scan(
		&job.ID, &job.NodeID, &job.State, &job.Step, &job.Reason, &job.StartedBy, &job.StartedAt, &job.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Node{}, "", Enrollment{}, ErrEnrollmentActive
		}
		return Node{}, "", Enrollment{}, fmt.Errorf("create enrollment: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE node_manager.nodes SET state='enrolling' WHERE id=$1`, id); err != nil {
		return Node{}, "", Enrollment{}, fmt.Errorf("mark node enrolling: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome,details)
		VALUES ($1,'node.enroll',$2,'started',jsonb_build_object('enrollment',$3::text,'fingerprint',$4::text))`,
		actor, id, jobID, *fingerprint); err != nil {
		return Node{}, "", Enrollment{}, fmt.Errorf("audit enrollment: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Node{}, "", Enrollment{}, fmt.Errorf("commit enrollment: %w", err)
	}
	return node, *fingerprint, job, nil
}

// staleEnrollmentAfter is well above the 45 minute run timeout, so a live run
// is never abandoned. Progress is recorded only on state transitions.
const staleEnrollmentAfter = 2 * time.Hour

// abandonStaleEnrollment fails an active run that has made no progress for
// staleEnrollmentAfter, for example after the process crashed mid-run, so the
// node can be enrolled again. It reports false when the run is still live.
func abandonStaleEnrollment(ctx context.Context, tx pgx.Tx, actor, nodeID string) (bool, error) {
	var jobID string
	err := tx.QueryRow(ctx, `UPDATE node_manager.enrollment_jobs SET state='failed', reason=$2, updated_at=now()
		WHERE node_id=$1 AND state NOT IN ('ready','failed') AND updated_at < now() - make_interval(secs => $3)
		RETURNING id`, nodeID, "abandoned: no progress before a new enrollment", staleEnrollmentAfter.Seconds()).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("abandon stale enrollment: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE node_manager.nodes SET state='failed' WHERE id=$1`, nodeID); err != nil {
		return false, fmt.Errorf("mark abandoned node failed: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome,details)
		VALUES ($1,'node.enroll',$2,'abandoned',jsonb_build_object('enrollment',$3::text))`,
		actor, nodeID, jobID); err != nil {
		return false, fmt.Errorf("audit abandoned enrollment: %w", err)
	}
	return true, nil
}

// AdvanceEnrollment moves a run one step forward. The row must still be in
// the expected state, so a stale worker cannot overwrite a finished run.
func (s *Store) AdvanceEnrollment(ctx context.Context, jobID string, from, to JobState, step string) error {
	if err := Advance(from, to); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE node_manager.enrollment_jobs SET state=$3, step=$4, updated_at=now()
		WHERE id=$1 AND state=$2`, jobID, string(from), string(to), step)
	if err != nil {
		return fmt.Errorf("advance enrollment: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrEnrollmentChanged
	}
	return nil
}

// FinishEnrollment ends a run as ready or failed and sets the node state to
// match. Only a finished run ends here; the node never becomes ready without it.
func (s *Store) FinishEnrollment(ctx context.Context, actor, nodeID, jobID string, outcome JobState, step, reason string) error {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nodeID) || !validID(jobID) ||
		(outcome != JobReady && outcome != JobFailed) || len(step) > 64 || len(reason) > 512 {
		return errors.New("invalid enrollment outcome")
	}
	nodeState := "failed"
	if outcome == JobReady {
		nodeState = "ready"
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin enrollment outcome: %w", err)
	}
	defer rollback(ctx, tx)
	tag, err := tx.Exec(ctx, `UPDATE node_manager.enrollment_jobs SET state=$2, step=$3, reason=$4, updated_at=now()
		WHERE id=$1 AND state NOT IN ('ready','failed')`, jobID, string(outcome), step, reason)
	if err != nil {
		return fmt.Errorf("finish enrollment: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrEnrollmentChanged
	}
	if _, err := tx.Exec(ctx, `UPDATE node_manager.nodes SET state=$2 WHERE id=$1`, nodeID, nodeState); err != nil {
		return fmt.Errorf("set node state: %w", err)
	}
	outcomeText := "failed"
	if outcome == JobReady {
		outcomeText = "success"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome,details)
		VALUES ($1,'node.enroll',$2,$3,jsonb_build_object('enrollment',$4::text,'step',$5::text))`,
		actor, nodeID, outcomeText, jobID, step); err != nil {
		return fmt.Errorf("audit enrollment outcome: %w", err)
	}
	return tx.Commit(ctx)
}

// LatestEnrollment returns the most recent run of a node.
func (s *Store) LatestEnrollment(ctx context.Context, nodeID string) (Enrollment, error) {
	if !validID(nodeID) {
		return Enrollment{}, ErrNotFound
	}
	var job Enrollment
	err := s.pool.QueryRow(ctx, `SELECT id,node_id,state,step,reason,started_by,started_at,updated_at
		FROM node_manager.enrollment_jobs WHERE node_id=$1 ORDER BY started_at DESC, id DESC LIMIT 1`, nodeID).Scan(
		&job.ID, &job.NodeID, &job.State, &job.Step, &job.Reason, &job.StartedBy, &job.StartedAt, &job.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Enrollment{}, ErrNoEnrollment
	}
	if err != nil {
		return Enrollment{}, fmt.Errorf("read enrollment: %w", err)
	}
	return job, nil
}

// ListEnrollments returns up to limit enrollment runs of a node, newest first.
func (s *Store) ListEnrollments(ctx context.Context, nodeID string, limit int) ([]Enrollment, error) {
	jobs := []Enrollment{}
	if !validID(nodeID) {
		return jobs, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id,node_id,state,step,reason,started_by,started_at,updated_at
		FROM node_manager.enrollment_jobs WHERE node_id=$1 ORDER BY started_at DESC, id DESC LIMIT $2`, nodeID, limit)
	if err != nil {
		return nil, fmt.Errorf("list enrollments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var job Enrollment
		if err := rows.Scan(&job.ID, &job.NodeID, &job.State, &job.Step, &job.Reason, &job.StartedBy, &job.StartedAt, &job.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan enrollment: %w", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read enrollments: %w", err)
	}
	return jobs, nil
}

func randomJobID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("create enrollment ID: %w", err)
	}
	return hex.EncodeToString(random[:]), nil
}
