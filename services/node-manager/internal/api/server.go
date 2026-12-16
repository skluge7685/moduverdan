// Package api serves authenticated node registry operations.
package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

type Store interface {
	Register(context.Context, string, string, registry.Input) (registry.Node, error)
	List(context.Context, string, int) ([]registry.Node, error)
	RecordAudit(context.Context, string, string, string) error
	BeginHostKeyObservation(context.Context, string, string, string) (registry.Node, error)
	CompleteHostKeyObservation(context.Context, string, string, string) error
	ConfirmHostKey(context.Context, string, string, string, string, string) (registry.HostKey, error)
	BeginPreflight(context.Context, string, string, string, string) (registry.Node, string, error)
	CompletePreflight(context.Context, string, string, string) error
	SaveReport(context.Context, string, string, preflight.Report, string, string) error
	IdentityConflicts(context.Context, string, string, string) (bool, bool, error)
	ApproveNode(context.Context, string, string, string, time.Time) (registry.Approval, error)
	BeginEnrollment(context.Context, string, string, string) (registry.Node, string, registry.Enrollment, error)
	AdvanceEnrollment(context.Context, string, registry.JobState, registry.JobState, string) error
	FinishEnrollment(context.Context, string, string, string, registry.JobState, string, string) error
	LatestEnrollment(context.Context, string) (registry.Enrollment, error)
	BeginDecommission(context.Context, string, string, string, string) (registry.Node, string, error)
	FinishDecommission(context.Context, string, string, string, string) error
	BeginNodeOperation(context.Context, string, string, string, string) (registry.Node, error)
	StartDrain(context.Context, string, string) (string, error)
	FinishDrain(context.Context, string, string) error
	LatestDrain(context.Context, string) (registry.DrainJob, error)
	ListEnrollments(context.Context, string, int) ([]registry.Enrollment, error)
	LatestReport(context.Context, string) (preflight.Report, error)
}

type HostKeyObserver interface {
	Observe(context.Context, target.Destination) (string, error)
}

type Server struct {
	store        Store
	key          ed25519.PublicKey
	policy       target.Policy
	resolver     target.Resolver
	logger       *slog.Logger
	observer     HostKeyObserver
	apiName      string
	registryHost string
	runPreflight func(context.Context, target.Destination, string, string, ssh.AuthMethod, string, string, string, bool) (preflight.Report, error)
	enrollment   *enrollmentRuntime
	clusterNodes ClusterNodes
}

func New(store Store, key ed25519.PublicKey, policy target.Policy, resolver target.Resolver, logger *slog.Logger, apiName, registryHost string, enrollment EnrollmentConfig) (http.Handler, error) {
	connector := sshhost.NewConnector()
	var runtime *enrollmentRuntime
	if enrollment.Cluster != nil {
		runtime = &enrollmentRuntime{cluster: enrollment.Cluster, serverTokenNamespace: enrollment.ServerTokenNamespace, installer: enroll.Installer{
			Connector: connector, BundleDir: enrollment.BundleDir, APIName: apiName, RegistryHost: registryHost}}
	}
	return newHandler(store, key, policy, resolver, logger, connector, apiName, registryHost, runtime,
		func(ctx context.Context, dest target.Destination, user, fingerprint string, auth ssh.AuthMethod, role, apiName, registryHost string, external bool) (preflight.Report, error) {
			return preflight.Run(ctx, connector, dest, user, fingerprint, auth, role, apiName, registryHost, external)
		})
}

func newHandler(store Store, key ed25519.PublicKey, policy target.Policy, resolver target.Resolver, logger *slog.Logger, observer HostKeyObserver,
	apiName, registryHost string, enrollment *enrollmentRuntime, runner func(context.Context, target.Destination, string, string, ssh.AuthMethod, string, string, string, bool) (preflight.Report, error)) (http.Handler, error) {
	if store == nil || len(key) != ed25519.PublicKeySize || !policy.Configured() || resolver == nil || logger == nil || observer == nil || runner == nil {
		return nil, errors.New("node API dependencies are required")
	}
	s := &Server{store: store, key: append(ed25519.PublicKey(nil), key...), policy: policy, resolver: resolver, logger: logger, observer: observer,
		apiName: apiName, registryHost: registryHost, runPreflight: runner, enrollment: enrollment}
	if enrollment != nil && enrollment.cluster != nil {
		s.clusterNodes = enrollment.cluster
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /v1/nodes", s.list)
	mux.HandleFunc("POST /v1/nodes", s.register)
	mux.HandleFunc("POST /v1/nodes/{id}/observe-host-key", s.observeHostKey)
	mux.HandleFunc("POST /v1/nodes/{id}/confirm-host-key", s.confirmHostKey)
	mux.HandleFunc("POST /v1/nodes/{id}/preflight", s.preflight)
	mux.HandleFunc("POST /v1/nodes/{id}/approve", s.approve)
	mux.HandleFunc("POST /v1/nodes/{id}/enroll", s.enroll)
	mux.HandleFunc("GET /v1/nodes/{id}/enrollment", s.enrollmentStatus)
	mux.HandleFunc("POST /v1/nodes/{id}/decommission", s.decommission)
	mux.HandleFunc("POST /v1/nodes/{id}/cordon", s.cordon)
	mux.HandleFunc("POST /v1/nodes/{id}/uncordon", s.uncordon)
	mux.HandleFunc("POST /v1/nodes/{id}/drain", s.drain)
	mux.HandleFunc("GET /v1/nodes/{id}/drain", s.drainStatus)
	mux.HandleFunc("GET /v1/nodes/{id}/history", s.nodeHistory)
	mux.HandleFunc("GET /v1/monitoring/nodes", s.monitorNodes)
	return mux, nil
}

func (s *Server) confirmHostKey(w http.ResponseWriter, r *http.Request) {
	const action = "node.confirm-host-key"
	actor, body, ok := s.authorize(w, r, action, nodeauth.Manage)
	if !ok {
		return
	}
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
	var input struct {
		Address     string `json:"address"`
		Fingerprint string `json:"fingerprint"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || (input.Address != "internal" && input.Address != "external") ||
		!sshhost.ValidFingerprint(input.Fingerprint) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid host-key confirmation")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid host-key confirmation")
		return
	}
	confirmed, err := s.store.ConfirmHostKey(r.Context(), actor.Subject, actor.Nonce, id, input.Address, input.Fingerprint)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node not found")
		return
	case errors.Is(err, registry.ErrAddressNotConfigured):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusUnprocessableEntity, "node address is not configured")
		return
	case errors.Is(err, registry.ErrReplay):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "delegation already used")
		return
	case err != nil:
		s.logger.Error("confirm host key", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	writeJSON(w, http.StatusOK, confirmed, s.logger)
}

func (s *Server) observeHostKey(w http.ResponseWriter, r *http.Request) {
	const action = "node.observe-host-key"
	actor, body, ok := s.authorize(w, r, action, nodeauth.Manage)
	if !ok {
		return
	}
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
	var input struct {
		Address string `json:"address"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || input.Address != "internal" && input.Address != "external" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid address selection")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid address selection")
		return
	}
	node, err := s.store.BeginHostKeyObservation(r.Context(), actor.Subject, actor.Nonce, id)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusNotFound, "node not found")
		return
	case errors.Is(err, registry.ErrReplay):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "delegation already used")
		return
	case err != nil:
		s.logger.Error("begin host-key observation", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	host := node.InternalAddress
	if input.Address == "external" {
		host = node.ExternalAddress
	}
	probeCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var fingerprint string
	if host == "" {
		err = errors.New("selected address is not configured")
	} else {
		var destination target.Destination
		destination, err = s.policy.Resolve(probeCtx, s.resolver, host, node.SSHPort)
		if err == nil {
			fingerprint, err = s.observer.Observe(probeCtx, destination)
		}
	}
	outcome := "success"
	if err != nil {
		outcome = "failed"
	}
	auditCtx, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer stop()
	if auditErr := s.store.CompleteHostKeyObservation(auditCtx, actor.Subject, id, outcome); auditErr != nil {
		s.logger.Error("audit host-key observation", "error", auditErr)
		http.Error(w, "node audit unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		s.logger.Warn("host-key observation failed", "node", id, "error", err)
		http.Error(w, "host-key observation failed", http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"nodeId": id, "address": input.Address, "fingerprint": fingerprint}, s.logger)
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request, action, permission string) (nodeauth.Actor, []byte, bool) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		s.reject(w, r, "anonymous", action, "denied", http.StatusUnauthorized, "authenticated TLS required")
		return nodeauth.Actor{}, nil, false
	}
	if r.Body == nil {
		r.Body = http.NoBody
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.reject(w, r, "anonymous", action, "rejected", http.StatusRequestEntityTooLarge, "request body is too large")
		return nodeauth.Actor{}, nil, false
	}
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 || !strings.HasPrefix(headers[0], "Bearer ") {
		s.reject(w, r, "anonymous", action, "denied", http.StatusUnauthorized, "trusted identity required")
		return nodeauth.Actor{}, nil, false
	}
	actor, err := nodeauth.Verify(s.key, strings.TrimPrefix(headers[0], "Bearer "), r.Method, r.URL.RequestURI(), body, time.Now())
	if err != nil {
		s.reject(w, r, "anonymous", action, "denied", http.StatusUnauthorized, "trusted identity required")
		return nodeauth.Actor{}, nil, false
	}
	if !actor.Can(permission) {
		s.reject(w, r, actor.Subject, action, "denied", http.StatusForbidden, "permission denied")
		return nodeauth.Actor{}, nil, false
	}
	return actor, body, true
}

func (s *Server) audit(ctx context.Context, actor, action, outcome string) error {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.store.RecordAudit(auditCtx, actor, action, outcome)
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request, actor, action, outcome string, status int, message string) {
	if err := s.audit(r.Context(), actor, action, outcome); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
		http.Error(w, "node audit unavailable", http.StatusServiceUnavailable)
		return
	}
	http.Error(w, message, status)
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	const action = "node.register"
	actor, body, ok := s.authorize(w, r, action, nodeauth.Manage)
	if !ok {
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusUnsupportedMediaType, "application/json required")
		return
	}
	var input registry.Input
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid node registration")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid node registration")
		return
	}
	if err := input.Validate(); err != nil {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid node registration")
		return
	}
	for _, host := range []string{input.InternalAddress, input.ExternalAddress} {
		if host == "" {
			continue
		}
		if _, err := s.policy.Resolve(r.Context(), s.resolver, host, input.SSHPort); err != nil {
			s.reject(w, r, actor.Subject, action, "rejected", http.StatusUnprocessableEntity, "node address is not allowed")
			return
		}
	}
	node, err := s.store.Register(r.Context(), actor.Subject, actor.Nonce, input)
	switch {
	case errors.Is(err, registry.ErrReplay), errors.Is(err, registry.ErrConflict):
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusConflict, "node or delegation already exists")
		return
	case err != nil:
		s.logger.Error("register node", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	writeJSON(w, http.StatusCreated, node, s.logger)
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	const action = "node.list"
	actor, body, ok := s.authorize(w, r, action, nodeauth.Read)
	if !ok {
		return
	}
	if len(body) != 0 {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "request body must be empty")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid list parameters")
		return
	}
	for key, values := range query {
		if (key != "after" && key != "limit") || len(values) != 1 {
			s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid list parameters")
			return
		}
	}
	limit := 100
	if cursor := query.Get("after"); cursor != "" && !cursorPattern.MatchString(cursor) {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid list cursor")
		return
	}
	if query.Has("limit") {
		parsed, err := strconv.Atoi(query.Get("limit"))
		if err != nil || parsed < 1 || parsed > 200 {
			s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "invalid list limit")
			return
		}
		limit = parsed
	}
	nodes, err := s.store.List(r.Context(), query.Get("after"), limit)
	if err != nil {
		s.logger.Error("list nodes", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	if err := s.audit(r.Context(), actor.Subject, action, "success"); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
		http.Error(w, "node audit unavailable", http.StatusServiceUnavailable)
		return
	}
	next := ""
	if len(nodes) == limit {
		next = nodes[len(nodes)-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "nextCursor": next}, s.logger)
}

func writeJSON(w http.ResponseWriter, status int, value any, logger *slog.Logger) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		logger.Error("write node response", "error", err)
	}
}

var cursorPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
