package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	const action = "node.approve"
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
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusUnsupportedMediaType, "application/json required")
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var empty struct{}
	if err := decoder.Decode(&empty); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid approve request")
		return
	}
	approval, err := s.store.ApproveNode(r.Context(), actor.Subject, actor.Nonce, id, time.Now())
	var notApprovable registry.NotApprovableError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, approval, s.logger)
	case errors.Is(err, registry.ErrNotFound):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node not found")
	case errors.Is(err, registry.ErrReplay):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "delegation was already used")
	case errors.As(err, &notApprovable):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, notApprovable.Reason)
	default:
		s.logger.Error("approve node", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "approval unavailable")
	}
}
