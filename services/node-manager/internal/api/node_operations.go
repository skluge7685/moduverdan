package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

const clusterOperationTimeout = 30 * time.Second

// cordon and uncordon change scheduling on a ready node synchronously. Each
// consumes the delegation nonce and records its outcome in the audit log.
func (s *Server) cordon(w http.ResponseWriter, r *http.Request) {
	s.nodeOperation(w, r, "node.cordon", true)
}

func (s *Server) uncordon(w http.ResponseWriter, r *http.Request) {
	s.nodeOperation(w, r, "node.uncordon", false)
}

func (s *Server) nodeOperation(w http.ResponseWriter, r *http.Request, action string, cordon bool) {
	actor, body, ok := s.authorize(w, r, action, nodeauth.Manage)
	if !ok {
		return
	}
	defer clear(body)
	id := r.PathValue("id")
	if !cursorPattern.MatchString(id) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid node ID")
		return
	}
	if s.enrollment == nil || s.enrollment.cluster == nil {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusServiceUnavailable, "cluster API is not configured")
		return
	}
	node, err := s.store.BeginNodeOperation(r.Context(), actor.Subject, actor.Nonce, id, action)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node not found")
		return
	case errors.Is(err, registry.ErrNotReady):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "node must be ready")
		return
	case errors.Is(err, registry.ErrReplay):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "delegation already used")
		return
	case err != nil:
		s.logger.Error("begin node operation", "action", action, "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), clusterOperationTimeout)
	defer cancel()
	if cordon {
		err = s.enrollment.cluster.Cordon(opCtx, node.Name)
	} else {
		err = s.enrollment.cluster.Uncordon(opCtx, node.Name)
	}
	if err != nil {
		s.logger.Error("cluster node operation", "action", action, "node", node.ID, "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusBadGateway, "cluster API unavailable")
		return
	}
	if err := s.audit(r.Context(), actor.Subject, action, "completed"); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
	}
	writeJSON(w, http.StatusOK, node, s.logger)
}
