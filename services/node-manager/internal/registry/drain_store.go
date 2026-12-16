package registry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DrainJob is one drain of a ready node. It is running until the drain
// finishes as completed or failed.
type DrainJob struct {
	ID         string     `json:"id"`
	NodeID     string     `json:"nodeId"`
	State      string     `json:"state"`
	StartedBy  string     `json:"startedBy"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

var ErrNoDrain = errors.New("node has no drain")

func (s *Store) StartDrain(ctx context.Context, actor, nodeID string) (string, error) {
	if !validID(nodeID) {
		return "", ErrNotFound
	}
	id, err := randomJobID()
	if err != nil {
		return "", err
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO node_manager.drain_jobs(id,node_id,state,started_by)
		VALUES ($1,$2,'running',$3)`, id, nodeID, actor); err != nil {
		return "", fmt.Errorf("start drain: %w", err)
	}
	return id, nil
}

func (s *Store) FinishDrain(ctx context.Context, jobID, outcome string) error {
	if _, err := s.pool.Exec(ctx, `UPDATE node_manager.drain_jobs
		SET state=$2, finished_at=now() WHERE id=$1 AND state='running'`, jobID, outcome); err != nil {
		return fmt.Errorf("finish drain: %w", err)
	}
	return nil
}

func (s *Store) LatestDrain(ctx context.Context, nodeID string) (DrainJob, error) {
	if !validID(nodeID) {
		return DrainJob{}, ErrNotFound
	}
	var job DrainJob
	err := s.pool.QueryRow(ctx, `SELECT id,node_id,state,started_by,started_at,finished_at
		FROM node_manager.drain_jobs WHERE node_id=$1 ORDER BY started_at DESC, id DESC LIMIT 1`, nodeID).Scan(
		&job.ID, &job.NodeID, &job.State, &job.StartedBy, &job.StartedAt, &job.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DrainJob{}, ErrNoDrain
	}
	if err != nil {
		return DrainJob{}, fmt.Errorf("read drain: %w", err)
	}
	return job, nil
}
