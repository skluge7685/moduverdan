package platform

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/moduverdan/moduverdan/internal/appname"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
)

type ModuleStore interface {
	Ping(context.Context) error
	Modules(context.Context) ([]InstalledModule, error)
	InstallModule(context.Context, []byte, string, string, string, []string) error
}

type ServerConfig struct {
	App                    appname.App
	PublicOrigin           string
	ModuleFrontendOrigin   string
	ModuleFrontendURL      string
	ModuleManifestPath     string
	ModuleSignaturePath    string
	ModuleTrustedPublicKey ed25519.PublicKey
}

type APIServer struct {
	auth      *OIDC
	store     ModuleStore
	validator *ManifestValidator
	config    ServerConfig
	logger    *slog.Logger
	audit     Auditor
}

func NewAPIServer(auth *OIDC, store ModuleStore, validator *ManifestValidator, config ServerConfig, referenceProxy http.Handler, logger *slog.Logger, natsConnected func() bool, audit Auditor) http.Handler {
	server := &APIServer{
		auth:      auth,
		store:     store,
		validator: validator,
		config:    config,
		logger:    logger,
		audit:     audit,
	}
	auth.SetAuditor(audit)
	auth.SetApp(config.App)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.Handle("GET /readyz", server.ReadyHandler(store, natsConnected))
	// Public on purpose: the login page needs the application's name before anyone signs in.
	mux.HandleFunc("GET /api/app", server.app)
	mux.HandleFunc("GET /auth/login", auth.Login)
	mux.HandleFunc("GET /auth/callback", auth.Callback)
	mux.Handle("POST /auth/logout", auth.RequireUser(http.HandlerFunc(auth.Logout)))
	mux.Handle("GET /api/me", auth.RequireUser(http.HandlerFunc(server.me)))
	mux.Handle("GET /api/modules", auth.RequireUser(http.HandlerFunc(server.modules)))
	mux.Handle("GET /api/admin/modules/reference/preview",
		auth.RequireUser(server.audited("module.preview", RequireAdmin(http.HandlerFunc(server.previewReference)))))
	mux.Handle("POST /api/admin/modules/reference/install",
		auth.RequireUser(server.audited("module.install", RequireAdmin(http.HandlerFunc(server.installReference)))))
	if audit != nil {
		mux.Handle("GET /api/admin/audit",
			auth.RequireUser(server.audited("audit.read", RequireAdmin(http.HandlerFunc(server.listAudit)))))
	}
	mux.Handle("GET /api/reference/messages", server.moduleCORS(auth.RequireUser(RequirePermission("reference.read", referenceProxy))))
	mux.Handle("POST /api/reference/messages", server.moduleCORS(auth.RequireUser(
		server.audited("module.reference.write", RequirePermission("reference.write", referenceProxy)))))
	mux.HandleFunc("OPTIONS /api/reference/{path...}", server.modulePreflight)

	return secureHeaders(mux)
}

func (s *APIServer) app(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"name": s.config.App.Name, "displayName": s.config.App.DisplayName})
}

func (s *APIServer) me(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":    user,
		"isAdmin": user.IsAdmin(),
	})
}

func (s *APIServer) modules(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	modules, err := s.store.Modules(r.Context())
	if err != nil {
		s.logger.Error("list installed modules", "error", err)
		http.Error(w, "module service unavailable", http.StatusServiceUnavailable)
		return
	}
	result := make([]InstalledModule, 0, len(modules))
	for _, module := range modules {
		var manifest ModuleManifestView
		if err := json.Unmarshal(module.Manifest, &manifest); err != nil {
			s.logger.Error("decode stored module manifest", "module", module.ID, "error", err)
			http.Error(w, "module service unavailable", http.StatusServiceUnavailable)
			return
		}
		manifest.Menus = visibleMenus(manifest.Menus, user, module.GrantedPermissions)
		encoded, err := json.Marshal(manifest)
		if err != nil {
			s.logger.Error("encode module navigation", "module", module.ID, "error", err)
			http.Error(w, "module service unavailable", http.StatusServiceUnavailable)
			return
		}
		module.Manifest = encoded
		result = append(result, module)
	}
	writeJSON(w, http.StatusOK, map[string]any{"modules": result})
}

func (s *APIServer) installReference(w http.ResponseWriter, r *http.Request) {
	if !validSameOrigin(r.Header.Get("Origin"), s.config.PublicOrigin) {
		http.Error(w, "request origin is not allowed", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var request struct {
		ApprovedPermissions []string `json:"approvedPermissions"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid permission approval", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid permission approval", http.StatusBadRequest)
		return
	}

	manifest, err := os.ReadFile(s.config.ModuleManifestPath)
	if err != nil {
		s.logger.Error("read reference module manifest", "error", err)
		http.Error(w, "reference module bundle unavailable", http.StatusInternalServerError)
		return
	}
	if err := s.validator.Validate(manifest); err != nil {
		s.logger.Warn("reject invalid reference module manifest", "error", err)
		http.Error(w, "reference module manifest is invalid", http.StatusUnprocessableEntity)
		return
	}
	signature, err := os.ReadFile(s.config.ModuleSignaturePath)
	if err != nil {
		s.logger.Error("read reference module signature", "error", err)
		http.Error(w, "reference module signature unavailable", http.StatusInternalServerError)
		return
	}
	if err := verifyModuleSignature(s.config.ModuleTrustedPublicKey, manifest, signature); err != nil {
		s.logger.Warn("reject unsigned or untrusted reference module", "error", err)
		http.Error(w, "reference module signature verification failed", http.StatusUnprocessableEntity)
		return
	}
	var metadata struct {
		Metadata struct {
			ID      string `json:"id"`
			Version string `json:"version"`
		} `json:"metadata"`
		Permissions []string `json:"permissions"`
	}
	if err := json.Unmarshal(manifest, &metadata); err != nil {
		s.logger.Error("decode validated reference module", "error", err)
		http.Error(w, "reference module is invalid", http.StatusUnprocessableEntity)
		return
	}
	setAuditDetail(r.Context(), "module", metadata.Metadata.ID)
	setAuditDetail(r.Context(), "version", metadata.Metadata.Version)
	granted, err := validateApprovals(metadata.Permissions, request.ApprovedPermissions)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	setAuditDetail(r.Context(), "grantedPermissions", granted)
	if err := s.store.InstallModule(r.Context(), manifest, metadata.Metadata.ID, metadata.Metadata.Version, s.config.ModuleFrontendURL, granted); err != nil {
		if errors.Is(err, ErrModuleAlreadyInstalled) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		s.logger.Error("install reference module", "error", err)
		http.Error(w, "module installation failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (s *APIServer) previewReference(w http.ResponseWriter, _ *http.Request) {
	manifest, err := os.ReadFile(s.config.ModuleManifestPath)
	if err != nil {
		s.logger.Error("read reference module manifest", "error", err)
		http.Error(w, "reference module bundle unavailable", http.StatusInternalServerError)
		return
	}
	if err := s.validator.Validate(manifest); err != nil {
		s.logger.Warn("reject invalid reference module manifest", "error", err)
		http.Error(w, "reference module manifest is invalid", http.StatusUnprocessableEntity)
		return
	}
	signature, err := os.ReadFile(s.config.ModuleSignaturePath)
	if err != nil {
		s.logger.Error("read reference module signature", "error", err)
		http.Error(w, "reference module signature unavailable", http.StatusInternalServerError)
		return
	}
	if err := verifyModuleSignature(s.config.ModuleTrustedPublicKey, manifest, signature); err != nil {
		s.logger.Warn("reject untrusted reference module", "error", err)
		http.Error(w, "reference module signature verification failed", http.StatusUnprocessableEntity)
		return
	}
	var release struct {
		Metadata struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"metadata"`
		Permissions []string `json:"permissions"`
	}
	if err := json.Unmarshal(manifest, &release); err != nil {
		s.logger.Error("decode validated reference module", "error", err)
		http.Error(w, "reference module is invalid", http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":                release.Metadata.ID,
		"name":              release.Metadata.Name,
		"version":           release.Metadata.Version,
		"permissions":       release.Permissions,
		"signatureVerified": true,
	})
}

func validateApprovals(requested, approved []string) ([]string, error) {
	if len(approved) == 0 {
		return nil, errors.New("at least one module permission must be explicitly approved")
	}
	approvedSet := make(map[string]struct{}, len(approved))
	for _, permission := range approved {
		if _, duplicate := approvedSet[permission]; duplicate {
			return nil, fmt.Errorf("permission %q was approved more than once", permission)
		}
		if !slices.Contains(requested, permission) {
			return nil, fmt.Errorf("permission %q was not requested by the module", permission)
		}
		approvedSet[permission] = struct{}{}
	}
	return slices.Clone(approved), nil
}

func (s *APIServer) moduleCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if r.Method == http.MethodPost && !validSameOrigin(origin, s.config.ModuleFrontendOrigin) {
			http.Error(w, "module origin is not allowed", http.StatusForbidden)
			return
		}
		if origin != "" && validSameOrigin(origin, s.config.ModuleFrontendOrigin) {
			w.Header().Set("Access-Control-Allow-Origin", s.config.ModuleFrontendOrigin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Add("Vary", "Origin")
		}
		if origin != "" && !validSameOrigin(origin, s.config.ModuleFrontendOrigin) {
			http.Error(w, "module origin is not allowed", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *APIServer) modulePreflight(w http.ResponseWriter, r *http.Request) {
	if !validSameOrigin(r.Header.Get("Origin"), s.config.ModuleFrontendOrigin) {
		http.Error(w, "module origin is not allowed", http.StatusForbidden)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", s.config.ModuleFrontendOrigin)
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Max-Age", "600")
	w.Header().Add("Vary", "Origin")
	w.WriteHeader(http.StatusNoContent)
}

func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *APIServer) ReadyHandler(database interface{ Ping(context.Context) error }, natsConnected func() bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := database.Ping(r.Context()); err != nil {
			s.logger.Error("readiness check: PostgreSQL unavailable", "error", err)
			http.Error(w, "PostgreSQL unavailable", http.StatusServiceUnavailable)
			return
		}
		if !natsConnected() {
			http.Error(w, "NATS unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ready\n")
	})
}
