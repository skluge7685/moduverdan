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
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
	"golang.org/x/crypto/ssh"
)

func (s *Server) preflight(w http.ResponseWriter, r *http.Request) {
	const action = "node.preflight"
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
	if s.apiName == "" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusServiceUnavailable, "cluster API name is not configured")
		return
	}
	if s.registryHost == "" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusServiceUnavailable, "registry host is not configured")
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusUnsupportedMediaType, "application/json required")
		return
	}
	var input struct {
		Address    string `json:"address"`
		User       string `json:"user"`
		AuthType   string `json:"authType"`
		Credential string `json:"credential"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || (input.Address != "internal" && input.Address != "external") ||
		input.User == "" || len(input.User) > 256 || strings.TrimSpace(input.User) != input.User ||
		strings.ContainsAny(input.User, "\x00\r\n") || (input.AuthType != "password" && input.AuthType != "privateKey") {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid preflight request")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid preflight request")
		return
	}
	plaintext := []byte(input.Credential)
	input.Credential = ""
	if len(plaintext) == 0 || len(plaintext) > 12000 {
		clear(plaintext)
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid preflight credential")
		return
	}
	secret, err := sealCredential(plaintext)
	clear(plaintext)
	if err != nil {
		s.logger.Error("protect preflight credential", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "preflight unavailable")
		return
	}
	defer secret.clear()
	node, fingerprint, err := s.store.BeginPreflight(r.Context(), actor.Subject, actor.Nonce, id, input.Address)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node not found")
		return
	case errors.Is(err, registry.ErrAddressNotConfigured), errors.Is(err, registry.ErrHostKeyNotConfirmed):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "selected address and confirmed host key are required")
		return
	case errors.Is(err, registry.ErrReplay):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "delegation already used")
		return
	case err != nil:
		s.logger.Error("begin preflight", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	probeCtx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	host := node.InternalAddress
	if input.Address == "external" {
		host = node.ExternalAddress
	}
	destination, err := s.policy.Resolve(probeCtx, s.resolver, host, node.SSHPort)
	var report preflight.Report
	if err == nil {
		plaintext, err = secret.open()
		if err == nil {
			defer clear(plaintext)
			var auth ssh.AuthMethod
			switch input.AuthType {
			case "password":
				auth = ssh.PasswordCallback(func() (string, error) { return string(plaintext), nil })
			case "privateKey":
				var signer ssh.Signer
				signer, err = ssh.ParsePrivateKey(plaintext)
				if err == nil {
					auth = ssh.PublicKeys(signer)
				}
			}
			if err == nil {
				report, err = s.runPreflight(probeCtx, destination, input.User, fingerprint, auth, node.Role, s.apiName, s.registryHost, input.Address == "external")
			}
		}
	}
	if err == nil {
		err = s.recordReport(r.Context(), actor.Subject, id, &report)
	}
	outcome := "success"
	if err != nil {
		outcome = "failed"
	}
	auditCtx, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer stop()
	if auditErr := s.store.CompletePreflight(auditCtx, actor.Subject, id, outcome); auditErr != nil {
		s.logger.Error("audit preflight", "error", auditErr)
		http.Error(w, "node audit unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		// The error can originate in SSH authentication or parsing credentials.
		s.logger.Warn("preflight failed", "node", id, "error", err)
		http.Error(w, "preflight failed", http.StatusBadGateway)
		return
	}
	assessment := preflight.Assess(report, time.Now())
	blocked := ""
	if assessment != nil {
		blocked = assessment.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{"report": report, "approvalReady": assessment == nil, "blockedReason": blocked}, s.logger)
}

// recordReport decides identity uniqueness against other nodes' latest reports
// and stores the report. A conflicting value is not stored, so it cannot make
// the node that already owns it fail on a later preflight.
func (s *Server) recordReport(ctx context.Context, actor, id string, report *preflight.Report) error {
	hostname, digest := preflight.Identity(*report)
	hostTaken, machineTaken, err := s.store.IdentityConflicts(ctx, id, hostname, digest)
	if err != nil {
		return err
	}
	storedHostname, storedDigest := hostname, digest
	if hostname != "" {
		if hostTaken {
			report.SetCheck("hostname-unique", preflight.Fail, "hostname is used by another node")
			storedHostname = ""
		} else {
			report.SetCheck("hostname-unique", preflight.Pass, "unique")
		}
	}
	if digest != "" {
		if machineTaken {
			report.SetCheck("machine-id-unique", preflight.Fail, "machine ID is used by another node")
			storedDigest = ""
		} else {
			report.SetCheck("machine-id-unique", preflight.Pass, "unique")
		}
	}
	return s.store.SaveReport(ctx, actor, id, *report, storedHostname, storedDigest)
}
