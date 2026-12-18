package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

const (
	clusterOperationTimeout = 30 * time.Second
	// drainTimeout bounds a drain that waits on PodDisruptionBudgets.
	drainTimeout = 30 * time.Minute
)

// cordon and uncordon change scheduling on a ready node synchronously. Each
// consumes the delegation nonce and records its outcome in the audit log.
func (s *Server) cordon(w http.ResponseWriter, r *http.Request) {
	s.nodeOperation(w, r, "node.cordon", true)
}

func (s *Server) uncordon(w http.ResponseWriter, r *http.Request) {
	s.nodeOperation(w, r, "node.uncordon", false)
}

// drain starts evicting workloads from a ready node and returns 202 with the
// node. The drain outlives the request; its state is kept in drain_jobs and its
// outcome is recorded in the audit log.
func (s *Server) drain(w http.ResponseWriter, r *http.Request) {
	const action = "node.drain"
	actor, node, ok := s.beginNodeOperation(w, r, action)
	if !ok {
		return
	}
	jobID, err := s.store.StartDrain(r.Context(), actor, node.ID)
	if err != nil {
		s.logger.Error("start drain", "node", node.ID, "error", err)
		s.reject(w, r, actor, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	go s.runDrain(context.WithoutCancel(r.Context()), actor, node, jobID)
	writeJSON(w, http.StatusAccepted, node, s.logger)
}

func (s *Server) runDrain(parent context.Context, actor string, node registry.Node, jobID string) {
	const action = "node.drain"
	ctx, cancel := context.WithTimeout(parent, drainTimeout)
	defer cancel()
	outcome := "completed"
	if err := s.enrollment.cluster.Drain(ctx, node.Name); err != nil {
		s.logger.Error("drain node", "node", node.ID, "error", err)
		outcome = "failed"
	}
	// The drain may have used its whole timeout, so the final writes must not inherit its deadline.
	finishCtx := context.WithoutCancel(ctx)
	if err := s.store.FinishDrain(finishCtx, jobID, outcome); err != nil {
		s.logger.Error("finish drain", "node", node.ID, "error", err)
	}
	if err := s.audit(finishCtx, actor, action, outcome); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
	}
}

// drainStatus returns the latest drain of a node, so the UI can show whether it
// is still running.
func (s *Server) drainStatus(w http.ResponseWriter, r *http.Request) {
	const action = "node.drain.read"
	actor, body, ok := s.authorize(w, r, action, nodeauth.Read)
	if !ok {
		return
	}
	if len(body) != 0 {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "request body must be empty")
		return
	}
	id := r.PathValue("id")
	if !cursorPattern.MatchString(id) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid node ID")
		return
	}
	job, err := s.store.LatestDrain(r.Context(), id)
	switch {
	case errors.Is(err, registry.ErrNoDrain):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node has no drain")
		return
	case err != nil:
		s.logger.Error("read drain", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	if err := s.audit(r.Context(), actor.Subject, action, "success"); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
		http.Error(w, "node audit unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, job, s.logger)
}

func (s *Server) nodeOperation(w http.ResponseWriter, r *http.Request, action string, cordon bool) {
	actor, node, ok := s.beginNodeOperation(w, r, action)
	if !ok {
		return
	}
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), clusterOperationTimeout)
	defer cancel()
	var err error
	if cordon {
		err = s.enrollment.cluster.Cordon(opCtx, node.Name)
	} else {
		err = s.enrollment.cluster.Uncordon(opCtx, node.Name)
	}
	if err != nil {
		s.logger.Error("cluster node operation", "action", action, "node", node.ID, "error", err)
		s.reject(w, r, actor, action, "failed", http.StatusBadGateway, "cluster API unavailable")
		return
	}
	if err := s.audit(r.Context(), actor, action, "completed"); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
	}
	writeJSON(w, http.StatusOK, node, s.logger)
}

// beginNodeOperation authorizes a manage request, requires a ready node, consumes
// the delegation nonce and records the started operation. It writes any
// rejection itself and returns false when the operation must not proceed.
func (s *Server) beginNodeOperation(w http.ResponseWriter, r *http.Request, action string) (string, registry.Node, bool) {
	actor, body, ok := s.authorize(w, r, action, nodeauth.Manage)
	if !ok {
		return "", registry.Node{}, false
	}
	defer clear(body)
	id := r.PathValue("id")
	if !cursorPattern.MatchString(id) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid node ID")
		return "", registry.Node{}, false
	}
	if s.enrollment == nil || s.enrollment.cluster == nil {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusServiceUnavailable, "cluster API is not configured")
		return "", registry.Node{}, false
	}
	node, err := s.store.BeginNodeOperation(r.Context(), actor.Subject, actor.Nonce, id, action)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node not found")
		return "", registry.Node{}, false
	case errors.Is(err, registry.ErrNotReady):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "node must be ready")
		return "", registry.Node{}, false
	case errors.Is(err, registry.ErrReplay):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "delegation already used")
		return "", registry.Node{}, false
	case err != nil:
		s.logger.Error("begin node operation", "action", action, "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return "", registry.Node{}, false
	}
	return actor.Subject, node, true
}
