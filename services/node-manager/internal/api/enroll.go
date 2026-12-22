package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

// EnrollmentConfig enables node enrollment. A zero value disables it, and
// the endpoints then answer 503.
type EnrollmentConfig struct {
	Cluster   *enroll.Cluster
	BundleDir string
	// ServerTokenNamespace is where the operator keeps the server node-token Secret.
	ServerTokenNamespace string
}

type enrollmentRuntime struct {
	cluster              *enroll.Cluster
	serverTokenNamespace string
	installer            enroll.Installer
}

type enrollRequest struct {
	Address    string `json:"address"`
	User       string `json:"user"`
	AuthType   string `json:"authType"`
	Credential string `json:"credential"`
}

// enroll starts the enrollment run for an approved node and returns 202 with
// the run. The run continues in the background; its state is read via GET.
func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	const action = "node.enroll"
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
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusServiceUnavailable, "enrollment is not configured")
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusUnsupportedMediaType, "application/json required")
		return
	}
	var input enrollRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || !validSSHLogin(input.User, input.AuthType) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid enrollment request")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid enrollment request")
		return
	}
	if input.Address != "internal" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusUnprocessableEntity, "only internal enrollment is available")
		return
	}
	plaintext := []byte(input.Credential)
	input.Credential = ""
	if len(plaintext) == 0 || len(plaintext) > 12000 {
		clear(plaintext)
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid enrollment credential")
		return
	}
	secret, err := sealCredential(plaintext)
	clear(plaintext)
	if err != nil {
		s.logger.Error("protect enrollment credential", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "enrollment unavailable")
		return
	}
	// A node whose last run failed may still have K3s state on the host and a Node object in the cluster.
	prior, priorErr := s.store.LatestEnrollment(r.Context(), id)
	cleanPrior := priorErr == nil && prior.State == registry.JobFailed
	node, fingerprint, enrollment, err := s.store.BeginEnrollment(r.Context(), actor.Subject, actor.Nonce, id)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		secret.clear()
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node not found")
		return
	case errors.Is(err, registry.ErrNotEnrollable), errors.Is(err, registry.ErrEnrollmentActive),
		errors.Is(err, registry.ErrAddressNotConfigured), errors.Is(err, registry.ErrHostKeyNotConfirmed):
		secret.clear()
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "node is not ready for enrollment")
		return
	case errors.Is(err, registry.ErrReplay):
		secret.clear()
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "delegation already used")
		return
	case err != nil:
		secret.clear()
		s.logger.Error("begin enrollment", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	job := s.enrollmentJob(actor.Subject, node, fingerprint, input, secret, enrollment.ID, cleanPrior)
	// The run outlives this request. It owns the sealed credential and clears it when done.
	runCtx := context.WithoutCancel(r.Context())
	go func() {
		defer secret.clear()
		job.Run(runCtx)
	}()
	writeJSON(w, http.StatusAccepted, enrollment, s.logger)
}

func (s *Server) enrollmentJob(actor string, node registry.Node, fingerprint string, input enrollRequest,
	secret *sealedCredential, jobID string, cleanPrior bool) enroll.Job {
	rt := s.enrollment
	host, resolve := s.sshHost(node, fingerprint, input.User, input.AuthType, secret)
	return enroll.Job{
		Store:  s.store,
		Actor:  actor,
		NodeID: node.ID,
		JobID:  jobID,
		Steps: enroll.Steps{
			Preflight: func(ctx context.Context) error {
				destination, err := resolve(ctx)
				if err != nil {
					return err
				}
				if cleanPrior {
					// Remove the stale Node first so K3s does not reject the new node password.
					if err := rt.cluster.DeleteNode(ctx, node.Name); err != nil {
						return fmt.Errorf("remove Node from an earlier failed run: %w", err)
					}
					host.Destination = destination
					if err := rt.installer.Cleanup(ctx, host); err != nil {
						return fmt.Errorf("clean up an earlier failed run: %w", err)
					}
				}
				auth, cleanup, err := authFromSecret(secret, input.AuthType)
				if err != nil {
					return err
				}
				defer cleanup()
				report, err := s.runPreflight(ctx, destination, input.User, fingerprint, auth, node.Role, s.apiName, s.registryHost, false)
				if err != nil {
					return err
				}
				if err := s.recordReport(ctx, actor, node.ID, &report); err != nil {
					return err
				}
				if assessment := preflight.Assess(report, time.Now()); assessment != nil {
					return fmt.Errorf("preflight blocked: %w", assessment)
				}
				return nil
			},
			IssueToken: func(ctx context.Context) (string, func(context.Context) error, error) {
				if node.Role == "server" {
					return rt.cluster.ServerToken(ctx, rt.serverTokenNamespace)
				}
				return rt.cluster.IssueJoinToken(ctx)
			},
			Bootstrap: func(ctx context.Context, token string) error {
				destination, err := resolve(ctx)
				if err != nil {
					return err
				}
				host.Destination = destination
				return rt.installer.Install(ctx, host, token)
			},
			AwaitReady: func(ctx context.Context) error {
				return rt.cluster.AwaitReady(ctx, node.Name)
			},
			Cordon: func(ctx context.Context) error {
				return rt.cluster.Cordon(ctx, node.Name)
			},
			Canary: func(ctx context.Context) error {
				if err := rt.cluster.RunCanary(ctx, node.Name); err != nil {
					return err
				}
				// The node was cordoned before the canary so no workload landed on it. It opens once the canary passes.
				return rt.cluster.Uncordon(ctx, node.Name)
			},
		},
	}
}

// validSSHLogin checks the SSH user and authentication type a request supplies.
func validSSHLogin(user, authType string) bool {
	return user != "" && len(user) <= 256 && strings.TrimSpace(user) == user &&
		!strings.ContainsAny(user, "\x00\r\n") && (authType == "password" || authType == "privateKey")
}

// sshHost describes a node's pinned internal SSH target. The returned resolve
// func checks the destination against policy when an SSH step starts.
func (s *Server) sshHost(node registry.Node, fingerprint, user, authType string, secret *sealedCredential) (enroll.Host, func(context.Context) (target.Destination, error)) {
	host := enroll.Host{
		Name:        node.Name,
		Role:        node.Role,
		Destination: target.Destination{},
		User:        user,
		Fingerprint: fingerprint,
		Labels:      node.Labels,
		Auth: func() (ssh.AuthMethod, func(), error) {
			return authFromSecret(secret, authType)
		},
	}
	address, addrErr := netip.ParseAddr(node.InternalAddress)
	host.Address = address
	resolve := func(ctx context.Context) (target.Destination, error) {
		if addrErr != nil {
			return target.Destination{}, errors.New("node join requires an IP internal address")
		}
		return s.policy.Resolve(ctx, s.resolver, node.InternalAddress, node.SSHPort)
	}
	return host, resolve
}

func (s *Server) enrollmentStatus(w http.ResponseWriter, r *http.Request) {
	const action = "node.enrollment.read"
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
	enrollment, err := s.store.LatestEnrollment(r.Context(), id)
	switch {
	case errors.Is(err, registry.ErrNoEnrollment):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node has no enrollment")
		return
	case err != nil:
		s.logger.Error("read enrollment", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	if err := s.audit(r.Context(), actor.Subject, action, "success"); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
		http.Error(w, "node audit unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, enrollment, s.logger)
}

// authFromSecret opens the sealed credential for one SSH connection. The
// returned cleanup clears the plaintext buffer.
func authFromSecret(secret *sealedCredential, authType string) (ssh.AuthMethod, func(), error) {
	plaintext, err := secret.open()
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { clear(plaintext) }
	switch authType {
	case "password":
		return ssh.PasswordCallback(func() (string, error) { return string(plaintext), nil }), cleanup, nil
	case "privateKey":
		signer, err := ssh.ParsePrivateKey(plaintext)
		if err != nil {
			cleanup()
			return nil, nil, errors.New("invalid private key")
		}
		return ssh.PublicKeys(signer), cleanup, nil
	}
	cleanup()
	return nil, nil, errors.New("unknown authentication type")
}
