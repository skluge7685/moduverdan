package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/moduverdan/moduverdan/internal/appname"
	"github.com/moduverdan/moduverdan/internal/modulebundle"
)

type ModuleStore interface {
	Ping(context.Context) error
	Modules(context.Context) ([]InstalledModule, error)
	InstallModule(context.Context, InstallParams) error
	SaveCandidate(context.Context, ModuleCandidate) error
	Candidate(context.Context, string) (ModuleCandidate, error)
	DeleteCandidate(context.Context, string) error
}

type ServerConfig struct {
	App                  appname.App
	PublicOrigin         string
	ModuleFrontendOrigin string
	ModuleFrontendURL    string
	// ReferenceBundleDir holds the reference module as an unpacked bundle.
	ReferenceBundleDir string
	// Policy decides what a module bundle must satisfy before it can be approved.
	Policy modulebundle.Policy
	// GitHub is nil unless the operator allowed at least one repository.
	GitHub      *GitHubSource
	NodeManager http.Handler
}

type APIServer struct {
	auth   *OIDC
	store  ModuleStore
	config ServerConfig
	logger *slog.Logger
	audit  Auditor
}

func NewAPIServer(auth *OIDC, store ModuleStore, config ServerConfig, referenceProxy http.Handler, logger *slog.Logger, natsConnected func() bool, audit Auditor) http.Handler {
	server := &APIServer{
		auth:   auth,
		store:  store,
		config: config,
		logger: logger,
		audit:  audit,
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
	mux.Handle("POST /api/admin/modules/preview",
		auth.RequireUser(server.audited("module.preview", RequireAdmin(http.HandlerFunc(server.previewModule)))))
	mux.Handle("POST /api/admin/modules/install",
		auth.RequireUser(server.audited("module.install", RequireAdmin(http.HandlerFunc(server.installModule)))))
	if audit != nil {
		mux.Handle("GET /api/admin/audit",
			auth.RequireUser(server.audited("audit.read", RequireAdmin(http.HandlerFunc(server.listAudit)))))
	}
	if config.NodeManager != nil {
		mux.Handle("GET /api/admin/nodes", auth.RequireUser(server.audited("node.list", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes", auth.RequireUser(server.audited("node.register", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/observe-host-key", auth.RequireUser(server.audited("node.observe-host-key", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/confirm-host-key", auth.RequireUser(server.audited("node.confirm-host-key", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/preflight", auth.RequireUser(server.audited("node.preflight", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/approve", auth.RequireUser(server.audited("node.approve", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/enroll", auth.RequireUser(server.audited("node.enroll", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/cordon", auth.RequireUser(server.audited("node.cordon", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/uncordon", auth.RequireUser(server.audited("node.uncordon", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/drain", auth.RequireUser(server.audited("node.drain", config.NodeManager)))
		mux.Handle("POST /api/admin/nodes/{id}/decommission", auth.RequireUser(server.audited("node.decommission", config.NodeManager)))
		mux.Handle("GET /api/admin/nodes/{id}/enrollment", auth.RequireUser(server.audited("node.enrollment.read", config.NodeManager)))
		mux.Handle("GET /api/admin/nodes/{id}/drain", auth.RequireUser(server.audited("node.drain.read", config.NodeManager)))
		mux.Handle("GET /api/admin/nodes/{id}/history", auth.RequireUser(server.audited("node.history.read", config.NodeManager)))
		mux.Handle("GET /api/admin/monitoring/nodes", auth.RequireUser(server.audited("node.monitor", config.NodeManager)))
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
		// The platform serves the reference module itself, so its address follows the current
		// configuration; the one recorded at install time goes stale when the stack is reached under another host.
		if module.ID == referenceModuleID && module.FrontendURL != "" {
			module.FrontendURL = s.config.ModuleFrontendURL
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
