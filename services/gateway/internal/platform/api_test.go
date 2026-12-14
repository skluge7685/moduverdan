package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/moduverdan/moduverdan/internal/appname"
)

type memoryPlatformStore struct {
	modules      []InstalledModule
	modulesErr   error
	pingErr      error
	installErr   error
	installs     int
	candidates   map[string]ModuleCandidate
	saveErr      error
	candidateErr error
	deleteErr    error
	lastInstall  InstallParams
}

func (s *memoryPlatformStore) SaveCandidate(_ context.Context, candidate ModuleCandidate) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	if s.candidates == nil {
		s.candidates = map[string]ModuleCandidate{}
	}
	s.candidates[candidate.ID] = candidate
	return nil
}

func (s *memoryPlatformStore) Candidate(_ context.Context, id string) (ModuleCandidate, error) {
	if s.candidateErr != nil {
		return ModuleCandidate{}, s.candidateErr
	}
	candidate, ok := s.candidates[id]
	if !ok {
		return ModuleCandidate{}, ErrCandidateNotFound
	}
	return candidate, nil
}

func (s *memoryPlatformStore) DeleteCandidate(_ context.Context, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	delete(s.candidates, id)
	return nil
}

func (s *memoryPlatformStore) Ping(context.Context) error {
	return s.pingErr
}

func (s *memoryPlatformStore) Modules(context.Context) ([]InstalledModule, error) {
	return s.modules, s.modulesErr
}

func (s *memoryPlatformStore) InstallModule(_ context.Context, params InstallParams) error {
	s.installs++
	s.lastInstall = params
	if s.installErr != nil {
		return s.installErr
	}
	s.modules = append(s.modules, InstalledModule{
		ID:                 params.ModuleID,
		Version:            params.Version,
		Status:             params.Status,
		Manifest:           append(json.RawMessage(nil), params.Manifest...),
		GrantedPermissions: params.Granted,
		FrontendURL:        params.FrontendURL,
		Source:             params.Source,
		BundleDigest:       params.BundleDigest,
	})
	return nil
}

func newTestAPIServer(t *testing.T, store ModuleStore, user User, natsConnected func() bool) http.Handler {
	t.Helper()
	return newTestAPIServerWithAudit(t, store, user, natsConnected, nil)
}

func newTestAPIServerWithAudit(t *testing.T, store ModuleStore, user User, natsConnected func() bool, auditor Auditor) http.Handler {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewAPIServer(
		testOIDC(&testSessions{user: user}),
		store,
		testServerConfig(t),
		http.NotFoundHandler(),
		logger,
		natsConnected,
		auditor,
	)
}

func testServerConfig(t *testing.T) ServerConfig {
	t.Helper()
	return ServerConfig{
		PublicOrigin:         "https://shell.example",
		ModuleFrontendOrigin: "https://module.example",
		ModuleFrontendURL:    "https://module.example/",
		ReferenceBundleDir:   testReferenceDirectory(t),
		Policy:               testPolicy(t),
	}
}

func newTestAPIHandlers(t *testing.T, store ModuleStore) *APIServer {
	t.Helper()
	return &APIServer{
		store:  store,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: testServerConfig(t),
	}
}

func apiRequest(method, path, body string, authenticated bool) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if authenticated {
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "test-session"})
	}
	return request
}

func TestAPIServerRoutesAuthorizeAndFilterModuleNavigation(t *testing.T) {
	manifest, err := os.ReadFile("../../../../modules/reference/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryPlatformStore{modules: []InstalledModule{{
		ID:                 "reference",
		Version:            "0.1.0",
		Status:             "installed",
		Manifest:           manifest,
		GrantedPermissions: []string{"reference.read"},
		FrontendURL:        "https://module.example/",
	}}}
	user := User{
		Subject:     "reader",
		Email:       "reader@example.test",
		Permissions: []string{"reference.read", "reference.admin"},
	}
	handler := newTestAPIServer(t, store, user, func() bool { return true })

	unauthenticated := httptest.NewRecorder()
	handler.ServeHTTP(unauthenticated, apiRequest(http.MethodGet, "/api/modules", "", false))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated module list status = %d", unauthenticated.Code)
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, apiRequest(http.MethodGet, "/api/modules", "", true))
	if recorder.Code != http.StatusOK {
		t.Fatalf("module list status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Modules []InstalledModule `json:"modules"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	var manifestView ModuleManifestView
	if err := json.Unmarshal(response.Modules[0].Manifest, &manifestView); err != nil {
		t.Fatal(err)
	}
	if len(manifestView.Menus) != 1 || len(manifestView.Menus[0].Children) != 0 {
		t.Fatalf("navigation ignored the installed module permission grants: %#v", manifestView.Menus)
	}
	if recorder.Header().Get("Cache-Control") != "no-store" || recorder.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("API security headers are missing: %v", recorder.Header())
	}

	me := httptest.NewRecorder()
	handler.ServeHTTP(me, apiRequest(http.MethodGet, "/api/me", "", true))
	if me.Code != http.StatusOK || !strings.Contains(me.Body.String(), `"subject":"reader"`) {
		t.Fatalf("identity response status=%d body=%s", me.Code, me.Body.String())
	}
}

func TestReferenceModuleAddressFollowsTheCurrentConfiguration(t *testing.T) {
	manifest, err := os.ReadFile("../../../../modules/reference/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryPlatformStore{modules: []InstalledModule{
		{ID: "reference", Version: "0.1.0", Status: "installed", Manifest: manifest, GrantedPermissions: []string{"reference.read"}, FrontendURL: "http://localhost:5174/"},
		{ID: "notes", Version: "1.0.0", Status: "approved", Manifest: manifest, GrantedPermissions: []string{"reference.read"}},
	}}
	handler := newTestAPIServer(t, store, User{Subject: "reader", Permissions: []string{"reference.read"}}, func() bool { return true })
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, apiRequest(http.MethodGet, "/api/modules", "", true))
	var response struct {
		Modules []InstalledModule `json:"modules"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || len(response.Modules) != 2 {
		t.Fatalf("modules=%v error=%v", response.Modules, err)
	}
	if got := response.Modules[0].FrontendURL; got != "https://module.example/" {
		t.Fatalf("the stored address must not win over the configuration: %q", got)
	}
	if got := response.Modules[1].FrontendURL; got != "" {
		t.Fatalf("a module that is not deployed must not receive an address: %q", got)
	}
}

func TestAPIServerSurfacesModuleAndReadinessFailures(t *testing.T) {
	store := &memoryPlatformStore{modulesErr: errors.New("database unavailable")}
	handler := newTestAPIServer(t, store, User{Subject: "user"}, func() bool { return false })

	modules := httptest.NewRecorder()
	handler.ServeHTTP(modules, apiRequest(http.MethodGet, "/api/modules", "", true))
	if modules.Code != http.StatusServiceUnavailable {
		t.Fatalf("module store failure status = %d", modules.Code)
	}

	ready := httptest.NewRecorder()
	handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusServiceUnavailable {
		t.Fatalf("NATS readiness failure status = %d", ready.Code)
	}

	store.modulesErr = nil
	store.pingErr = errors.New("database unavailable")
	ready = httptest.NewRecorder()
	handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusServiceUnavailable {
		t.Fatalf("database readiness failure status = %d", ready.Code)
	}

	store.pingErr = nil
	ready = httptest.NewRecorder()
	handler = newTestAPIServer(t, store, User{Subject: "user"}, func() bool { return true })
	handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("ready status = %d, want %d", ready.Code, http.StatusOK)
	}
}

func TestAPIServerRejectsInvalidModuleInventoryAndCrossOriginInstall(t *testing.T) {
	store := &memoryPlatformStore{modules: []InstalledModule{{
		ID: "broken", Manifest: json.RawMessage(`{`),
	}}}
	handler := newTestAPIServer(t, store, User{Subject: "admin", Roles: []string{"admin"}}, func() bool { return true })
	modules := httptest.NewRecorder()
	handler.ServeHTTP(modules, apiRequest(http.MethodGet, "/api/modules", "", true))
	if modules.Code != http.StatusServiceUnavailable {
		t.Fatalf("invalid stored manifest status = %d", modules.Code)
	}

	store.modules = nil
	install := apiRequest(http.MethodPost, "/api/admin/modules/install",
		`{"candidateId":"x","approvedPermissions":["reference.read"]}`, true)
	install.Header.Set("Origin", "https://attacker.example")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, install)
	if recorder.Code != http.StatusForbidden || store.installs != 0 {
		t.Fatalf("cross-origin installation status=%d installs=%d", recorder.Code, store.installs)
	}
}

func TestModuleCORSAndPreflightRestrictOrigins(t *testing.T) {
	store := &memoryPlatformStore{}
	handler := newTestAPIServer(t, store, User{
		Subject:     "reader",
		Permissions: []string{"reference.read", "reference.write"},
	}, func() bool { return true })

	preflight := httptest.NewRequest(http.MethodOptions, "/api/reference/messages", nil)
	preflight.Header.Set("Origin", "https://module.example")
	preflightRecorder := httptest.NewRecorder()
	handler.ServeHTTP(preflightRecorder, preflight)
	if preflightRecorder.Code != http.StatusNoContent ||
		preflightRecorder.Header().Get("Access-Control-Allow-Origin") != "https://module.example" {
		t.Fatalf("valid preflight status=%d headers=%v", preflightRecorder.Code, preflightRecorder.Header())
	}

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		request := apiRequest(method, "/api/reference/messages", `{}`, true)
		request.Header.Set("Origin", "https://module.example")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound ||
			recorder.Header().Get("Access-Control-Allow-Origin") != "https://module.example" {
			t.Errorf("%s from the module origin status=%d headers=%v", method, recorder.Code, recorder.Header())
		}
	}

	for _, test := range []struct {
		method string
		origin string
	}{
		{method: http.MethodOptions, origin: "https://attacker.example"},
		{method: http.MethodGet, origin: "https://attacker.example"},
		{method: http.MethodPost, origin: ""},
	} {
		request := apiRequest(test.method, "/api/reference/messages", `{}`, true)
		if test.origin != "" {
			request.Header.Set("Origin", test.origin)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden {
			t.Errorf("%s from origin %q status = %d, want %d", test.method, test.origin, recorder.Code, http.StatusForbidden)
		}
	}
}

func TestIdentityAndModuleHandlersRejectMissingContextUser(t *testing.T) {
	server := newTestAPIHandlers(t, &memoryPlatformStore{})
	for _, handler := range []func(http.ResponseWriter, *http.Request){server.me, server.modules} {
		recorder := httptest.NewRecorder()
		handler(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("handler without identity status = %d, want %d", recorder.Code, http.StatusUnauthorized)
		}
	}
}

func TestAppEndpointIsPublicAndReportsTheApplicationName(t *testing.T) {
	app, err := appname.New("acme-shop", "Acme Shop")
	if err != nil {
		t.Fatal(err)
	}
	server := newTestAPIHandlers(t, &memoryPlatformStore{})
	server.config.App = app
	recorder := httptest.NewRecorder()
	server.app(recorder, httptest.NewRequest(http.MethodGet, "/api/app", nil))
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || recorder.Code != http.StatusOK ||
		body["name"] != "acme-shop" || body["displayName"] != "Acme Shop" {
		t.Fatalf("status=%d body=%v error=%v", recorder.Code, body, err)
	}

	handler := newTestAPIServer(t, &memoryPlatformStore{}, User{Subject: "u"}, func() bool { return true })
	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/api/app", nil))
	if anonymous.Code != http.StatusOK {
		t.Fatalf("the application name must be readable before login, status = %d", anonymous.Code)
	}
}
