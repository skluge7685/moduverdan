package api

import (
	"errors"
	"net/http"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

// enrollmentHistoryLimit bounds the enrollment runs returned with a node.
const enrollmentHistoryLimit = 5

type nodeHistory struct {
	Enrollments []registry.Enrollment `json:"enrollments"`
	// Preflight is nil until the node has been checked once.
	Preflight *preflight.Report `json:"preflight"`
}

// nodeHistory returns the latest enrollment runs and the latest preflight
// report of a node, so the UI can show how the node was brought in.
func (s *Server) nodeHistory(w http.ResponseWriter, r *http.Request) {
	const action = "node.history.read"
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
	enrollments, err := s.store.ListEnrollments(r.Context(), id, enrollmentHistoryLimit)
	if err != nil {
		s.logger.Error("read enrollment history", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	history := nodeHistory{Enrollments: enrollments}
	report, err := s.store.LatestReport(r.Context(), id)
	switch {
	case errors.Is(err, registry.ErrNoReport):
	case err != nil:
		s.logger.Error("read preflight report", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	default:
		history.Preflight = &report
	}
	if err := s.audit(r.Context(), actor.Subject, action, "success"); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
		http.Error(w, "node audit unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, history, s.logger)
}
