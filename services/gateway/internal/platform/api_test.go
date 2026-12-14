package platform

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/moduverdan/moduverdan/internal/appname"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type memoryPlatformStore struct {
	modules    []InstalledModule
	modulesErr error
	pingErr    error
	installErr error
	installs   int
}

func (s *memoryPlatformStore) Ping(context.Context) error {
	return s.pingErr
}

func (s *memoryPlatformStore) Modules(context.Context) ([]InstalledModule, error) {
	return s.modules, s.modulesErr
}

func (s *memoryPlatformStore) InstallModule(_ context.Context, manifest []byte, moduleID, version, frontendURL string, granted []string) error {
	s.installs++
	if s.installErr != nil {
		return s.installErr
	}
	s.modules = append(s.modules, InstalledModule{
		ID:                 moduleID,
		Version:            version,
		Status:             "installed",
		Manifest:           append(json.RawMessage(nil), manifest...),
		GrantedPermissions: granted,
		FrontendURL:        frontendURL,
	})
	return nil
}

func newTestAPIServer(t *testing.T, store ModuleStore, user User, natsConnected func() bool) http.Handler {
	t.Helper()
	return newTestAPIServerWithAudit(t, store, user, natsConnected, nil)
}

func newTestAPIServerWithAudit(t *testing.T, store ModuleStore, user User, natsConnected func() bool, auditor Auditor) http.Handler {
	t.Helper()
	validator, err := NewManifestValidator("../../../../docs/module-contract/manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	signaturePath, trustedKey := testBundle(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewAPIServer(
		testOIDC(&testSessions{user: user}),
		store,
		validator,
		ServerConfig{
			PublicOrigin:           "https://shell.example",
			ModuleFrontendOrigin:   "https://module.example",
			ModuleFrontendURL:      "https://module.example/",
			ModuleManifestPath:     "../../../../modules/reference/manifest.json",
			ModuleSignaturePath:    signaturePath,
			ModuleTrustedPublicKey: trustedKey,
		},
		http.NotFoundHandler(),
		logger,
		natsConnected,
		auditor,
	)
}

func newTestAPIHandlers(t *testing.T, store ModuleStore) *APIServer {
	t.Helper()
	validator, err := NewManifestValidator("../../../../docs/module-contract/manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	signaturePath, trustedKey := testBundle(t)
	return &APIServer{
		store:     store,
		validator: validator,
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: ServerConfig{
			PublicOrigin:           "https://shell.example",
			ModuleFrontendOrigin:   "https://module.example",
			ModuleFrontendURL:      "https://module.example/",
			ModuleManifestPath:     "../../../../modules/reference/manifest.json",
			ModuleSignaturePath:    signaturePath,
			ModuleTrustedPublicKey: trustedKey,
		},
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

func TestAPIServerPreviewsAndInstallsOnlyApprovedSignedModules(t *testing.T) {
	store := &memoryPlatformStore{}
	admin := User{Subject: "admin", Roles: []string{"platform-admin"}}
	handler := newTestAPIServer(t, store, admin, func() bool { return true })

	preview := httptest.NewRecorder()
	handler.ServeHTTP(preview, apiRequest(http.MethodGet, "/api/admin/modules/reference/preview", "", true))
	if preview.Code != http.StatusOK {
		t.Fatalf("preview status = %d: %s", preview.Code, preview.Body.String())
	}
	var previewResponse struct {
		ID                string `json:"id"`
		SignatureVerified bool   `json:"signatureVerified"`
	}
	if err := json.Unmarshal(preview.Body.Bytes(), &previewResponse); err != nil {
		t.Fatal(err)
	}
	if !previewResponse.SignatureVerified || previewResponse.ID != "reference" {
		t.Fatalf("unexpected signed module preview: %#v", previewResponse)
	}

	install := apiRequest(http.MethodPost, "/api/admin/modules/reference/install",
		`{"approvedPermissions":["reference.read"]}`, true)
	install.Header.Set("Origin", "https://shell.example")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, install)
	if recorder.Code != http.StatusCreated || store.installs != 1 || len(store.modules) != 1 {
		t.Fatalf("approved installation status=%d installs=%d modules=%d", recorder.Code, store.installs, len(store.modules))
	}
	if len(store.modules[0].GrantedPermissions) != 1 || store.modules[0].GrantedPermissions[0] != "reference.read" {
		t.Fatalf("installation did not persist only approved permissions: %#v", store.modules[0])
	}

	unapproved := apiRequest(http.MethodPost, "/api/admin/modules/reference/install",
		`{"approvedPermissions":["reference.delete"]}`, true)
	unapproved.Header.Set("Origin", "https://shell.example")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, unapproved)
	if recorder.Code != http.StatusBadRequest || store.installs != 1 {
		t.Fatalf("unrequested permission status=%d installs=%d", recorder.Code, store.installs)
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
	install := apiRequest(http.MethodPost, "/api/admin/modules/reference/install",
		`{"approvedPermissions":["reference.read"]}`, true)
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

func TestReferenceInstallRejectsInvalidManifestAndMissingSignature(t *testing.T) {
	server := newTestAPIHandlers(t, &memoryPlatformStore{})
	tempDir := t.TempDir()
	invalidManifestPath := tempDir + "/manifest.json"
	if err := os.WriteFile(invalidManifestPath, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	server.config.ModuleManifestPath = invalidManifestPath
	request := httptest.NewRequest(http.MethodPost, "/install", strings.NewReader(`{"approvedPermissions":["reference.read"]}`))
	request.Header.Set("Origin", "https://shell.example")
	recorder := httptest.NewRecorder()
	server.installReference(recorder, request)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid manifest status = %d", recorder.Code)
	}

	server.config.ModuleManifestPath = "../../../../modules/reference/manifest.json"
	server.config.ModuleSignaturePath = "missing-signature.sig"
	request = httptest.NewRequest(http.MethodPost, "/install", strings.NewReader(`{"approvedPermissions":["reference.read"]}`))
	request.Header.Set("Origin", "https://shell.example")
	recorder = httptest.NewRecorder()
	server.installReference(recorder, request)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("missing signature status = %d", recorder.Code)
	}
}

func TestReferenceModuleHandlersReturnExplicitBundleAndStoreErrors(t *testing.T) {
	server := newTestAPIHandlers(t, &memoryPlatformStore{})
	request := httptest.NewRequest(http.MethodGet, "/preview", nil)
	recorder := httptest.NewRecorder()

	server.config.ModuleManifestPath = "missing-manifest.json"
	server.previewReference(recorder, request)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("missing preview manifest status = %d", recorder.Code)
	}

	server.config.ModuleManifestPath = "../../../../modules/reference/manifest.json"
	server.config.ModuleSignaturePath = "missing-signature.sig"
	recorder = httptest.NewRecorder()
	server.previewReference(recorder, request)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("missing preview signature status = %d", recorder.Code)
	}

	server.config.ModuleSignaturePath = testSignaturePath(t)
	tempDir := t.TempDir()
	badManifest := tempDir + "/manifest.json"
	if err := os.WriteFile(badManifest, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	server.config.ModuleManifestPath = badManifest
	recorder = httptest.NewRecorder()
	server.previewReference(recorder, request)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid preview manifest status = %d", recorder.Code)
	}

	server.config.ModuleManifestPath = "../../../../modules/reference/manifest.json"
	badSignature := tempDir + "/manifest.sig"
	if err := os.WriteFile(badSignature, []byte("not-a-signature"), 0o600); err != nil {
		t.Fatal(err)
	}
	server.config.ModuleSignaturePath = badSignature
	recorder = httptest.NewRecorder()
	server.previewReference(recorder, request)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid preview signature status = %d", recorder.Code)
	}

	server = newTestAPIHandlers(t, &memoryPlatformStore{})
	for _, test := range []struct {
		name   string
		body   string
		status int
	}{
		{name: "malformed JSON", body: `{`, status: http.StatusBadRequest},
		{name: "unknown approval field", body: `{"approvedPermissions":["reference.read"],"extra":true}`, status: http.StatusBadRequest},
		{name: "trailing JSON", body: `{"approvedPermissions":["reference.read"]} {}`, status: http.StatusBadRequest},
		{name: "empty approvals", body: `{"approvedPermissions":[]}`, status: http.StatusBadRequest},
		{name: "oversized request", body: strings.Repeat("x", 16*1024+1), status: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			install := httptest.NewRequest(http.MethodPost, "/install", strings.NewReader(test.body))
			install.Header.Set("Origin", "https://shell.example")
			recorder := httptest.NewRecorder()
			server.installReference(recorder, install)
			if recorder.Code != test.status {
				t.Fatalf("install status = %d, want %d", recorder.Code, test.status)
			}
		})
	}

	server.config.ModuleManifestPath = "missing-manifest.json"
	install := httptest.NewRequest(http.MethodPost, "/install", strings.NewReader(`{"approvedPermissions":["reference.read"]}`))
	install.Header.Set("Origin", "https://shell.example")
	recorder = httptest.NewRecorder()
	server.installReference(recorder, install)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("missing install manifest status = %d", recorder.Code)
	}
}

func TestReferenceModuleInstallReportsSignatureAndPersistenceFailures(t *testing.T) {
	store := &memoryPlatformStore{installErr: errors.New("database unavailable")}
	server := newTestAPIHandlers(t, store)
	tempDir := t.TempDir()
	badSignature := tempDir + "/manifest.sig"
	if err := os.WriteFile(badSignature, []byte("not-a-signature"), 0o600); err != nil {
		t.Fatal(err)
	}
	server.config.ModuleSignaturePath = badSignature
	request := httptest.NewRequest(http.MethodPost, "/install", strings.NewReader(`{"approvedPermissions":["reference.read"]}`))
	request.Header.Set("Origin", "https://shell.example")
	recorder := httptest.NewRecorder()
	server.installReference(recorder, request)
	if recorder.Code != http.StatusUnprocessableEntity || store.installs != 0 {
		t.Fatalf("invalid signature status=%d installs=%d", recorder.Code, store.installs)
	}

	server.config.ModuleSignaturePath = testSignaturePath(t)
	request = httptest.NewRequest(http.MethodPost, "/install", strings.NewReader(`{"approvedPermissions":["reference.read"]}`))
	request.Header.Set("Origin", "https://shell.example")
	recorder = httptest.NewRecorder()
	server.installReference(recorder, request)
	if recorder.Code != http.StatusInternalServerError || store.installs != 1 {
		t.Fatalf("persistence failure status=%d installs=%d", recorder.Code, store.installs)
	}

	store.installErr = ErrModuleAlreadyInstalled
	request = httptest.NewRequest(http.MethodPost, "/install", strings.NewReader(`{"approvedPermissions":["reference.read"]}`))
	request.Header.Set("Origin", "https://shell.example")
	recorder = httptest.NewRecorder()
	server.installReference(recorder, request)
	if recorder.Code != http.StatusConflict || store.installs != 2 {
		t.Fatalf("duplicate installation status=%d installs=%d", recorder.Code, store.installs)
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
