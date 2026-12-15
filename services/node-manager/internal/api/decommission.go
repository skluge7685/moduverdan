package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

type decommissionRequest struct {
	Uninstall      bool   `json:"uninstall"`
	User           string `json:"user"`
	AuthType       string `json:"authType"`
	Credential     string `json:"credential"`
	Override       bool   `json:"override"`
	OverrideReason string `json:"overrideReason"`
}

// decommission starts the removal run for a ready or failed agent node and
// returns 202 with the node. Host cleanup needs an SSH credential, so the
// credential is accepted only with uninstall set.
func (s *Server) decommission(w http.ResponseWriter, r *http.Request) {
	const action = "node.decommission"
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
	if s.enrollment == nil || s.apiName == "" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusServiceUnavailable, "decommission is not configured")
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusUnsupportedMediaType, "application/json required")
		return
	}
	var input decommissionRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid decommission request")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid decommission request")
		return
	}
	plaintext := []byte(input.Credential)
	input.Credential = ""
	defer clear(plaintext)
	if input.Override != (strings.TrimSpace(input.OverrideReason) != "") || len(input.OverrideReason) > 256 {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "override requires a reason")
		return
	}
	var secret *sealedCredential
	switch {
	case !input.Uninstall:
		if input.User != "" || input.AuthType != "" || len(plaintext) != 0 {
			s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "credentials are only accepted with uninstall")
			return
		}
	case !validSSHLogin(input.User, input.AuthType) || len(plaintext) == 0 || len(plaintext) > 12000:
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid decommission request")
		return
	default:
		secret, err = sealCredential(plaintext)
		if err != nil {
			s.logger.Error("protect decommission credential", "error", err)
			s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "decommission unavailable")
			return
		}
	}
	node, fingerprint, err := s.store.BeginDecommission(r.Context(), actor.Subject, actor.Nonce, id, strings.TrimSpace(input.OverrideReason))
	if secret != nil && err != nil {
		secret.clear()
	}
	switch {
	case errors.Is(err, registry.ErrNotFound):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node not found")
		return
	case errors.Is(err, registry.ErrNotDecommissionable):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "node cannot be decommissioned")
		return
	case errors.Is(err, registry.ErrReplay):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "delegation already used")
		return
	case err != nil:
		s.logger.Error("begin decommission", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	job := s.decommissionJob(actor.Subject, node, fingerprint, input, secret)
	// The run outlives this request. It owns the sealed credential, if any, and clears it when done.
	runCtx := context.WithoutCancel(r.Context())
	go func() {
		if secret != nil {
			defer secret.clear()
		}
		if err := job.Run(runCtx); err != nil {
			s.logger.Error("decommission failed", "node", node.ID, "error", err)
		}
	}()
	writeJSON(w, http.StatusAccepted, node, s.logger)
}

func (s *Server) decommissionJob(actor string, node registry.Node, fingerprint string, input decommissionRequest,
	secret *sealedCredential) enroll.Decommission {
	rt := s.enrollment
	steps := enroll.DecommissionSteps{
		Cordon: func(ctx context.Context) error {
			return rt.cluster.Cordon(ctx, node.Name)
		},
		Drain: func(ctx context.Context) error {
			return rt.cluster.Drain(ctx, node.Name)
		},
		DeleteNode: func(ctx context.Context) error {
			return rt.cluster.DeleteNode(ctx, node.Name)
		},
	}
	if !input.Override {
		steps.Guard = func(ctx context.Context) error {
			return rt.cluster.CheckDataTier(ctx, node.Name)
		}
	}
	if input.Uninstall {
		host, resolve := s.sshHost(node, fingerprint, input.User, input.AuthType, secret)
		steps.Uninstall = func(ctx context.Context) error {
			destination, err := resolve(ctx)
			if err != nil {
				return err
			}
			host.Destination = destination
			return rt.installer.Cleanup(ctx, host)
		}
	}
	return enroll.Decommission{Store: s.store, Actor: actor, NodeID: node.ID, Steps: steps}
}
