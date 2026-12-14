package platform

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/moduverdan/moduverdan/internal/appname"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

type testSessions struct {
	user       User
	sessionErr error
	createErr  error
	deleteErr  error
	deleted    int
	gotHash    []byte
}

func (s *testSessions) CreateSession(_ context.Context, tokenHash []byte, user User, _ time.Time) error {
	s.gotHash = append([]byte(nil), tokenHash...)
	s.user = user
	return s.createErr
}

func (s *testSessions) Session(_ context.Context, tokenHash []byte) (User, time.Time, error) {
	s.gotHash = append([]byte(nil), tokenHash...)
	if s.sessionErr != nil {
		return User{}, time.Time{}, s.sessionErr
	}
	return s.user, time.Now().Add(time.Hour), nil
}

func (s *testSessions) DeleteSession(_ context.Context, tokenHash []byte) error {
	s.gotHash = append([]byte(nil), tokenHash...)
	s.deleted++
	return s.deleteErr
}

func testOIDC(sessions SessionRepository) *OIDC {
	return &OIDC{
		sessions:     sessions,
		publicOrigin: "https://shell.example",
		cookieSecure: true,
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestUserAuthorization(t *testing.T) {
	tests := []struct {
		name        string
		user        User
		permission  string
		wantAllowed bool
	}{
		{
			name:        "granted permission",
			user:        User{Permissions: []string{"reference.read"}},
			permission:  "reference.read",
			wantAllowed: true,
		},
		{
			name:       "missing permission",
			user:       User{Permissions: []string{"reference.read"}},
			permission: "reference.admin",
		},
		{
			name:        "platform admin",
			user:        User{Roles: []string{"platform-admin"}},
			permission:  "reference.admin",
			wantAllowed: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			ctx := context.WithValue(request.Context(), userContextKey{}, test.user)
			recorder := httptest.NewRecorder()
			handler := RequirePermission(test.permission, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			handler.ServeHTTP(recorder, request.WithContext(ctx))
			if test.wantAllowed && recorder.Code != http.StatusNoContent {
				t.Fatalf("expected permission to be allowed, got %d", recorder.Code)
			}
			if !test.wantAllowed && recorder.Code != http.StatusForbidden {
				t.Fatalf("expected permission to be denied, got %d", recorder.Code)
			}
		})
	}
}

func TestOIDCLoginSetsStateNonceAndPKCECookies(t *testing.T) {
	handler := testOIDC(&testSessions{})
	handler.oauthConfig = oauth2.Config{
		ClientID:    "client",
		RedirectURL: "https://gateway.example/auth/callback",
		Endpoint: oauth2.Endpoint{
			AuthURL: "https://identity.example/authorize",
		},
	}
	request := httptest.NewRequest(http.MethodGet, "/auth/login", nil)
	recorder := httptest.NewRecorder()
	handler.Login(recorder, request)

	if recorder.Code != http.StatusFound {
		t.Fatalf("login status = %d, want %d", recorder.Code, http.StatusFound)
	}
	location, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	query := location.Query()
	if query.Get("state") == "" || query.Get("nonce") == "" || query.Get("code_challenge") == "" {
		t.Fatalf("OIDC redirect is missing state, nonce, or PKCE: %s", location)
	}
	cookies := recorder.Result().Cookies()
	if len(cookies) != 3 {
		t.Fatalf("login set %d flow cookies, want 3", len(cookies))
	}
	for _, cookie := range cookies {
		if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
			t.Errorf("flow cookie is missing security attributes: %#v", cookie)
		}
		if cookie.Path != "/auth/callback" || cookie.MaxAge <= 0 {
			t.Errorf("flow cookie has unexpected scope or lifetime: %#v", cookie)
		}
	}
}

func TestOIDCCallbackRejectsInvalidStateAndProviderErrors(t *testing.T) {
	for _, test := range []struct {
		name   string
		target string
		cookie string
		status int
	}{
		{
			name:   "state mismatch",
			target: "/auth/callback?state=wrong&code=code",
			cookie: "app_oidc_state=expected",
			status: http.StatusBadRequest,
		},
		{
			name:   "provider error",
			target: "/auth/callback?state=expected&error=access_denied",
			cookie: "app_oidc_state=expected; app_oidc_nonce=nonce; app_oidc_verifier=verifier",
			status: http.StatusUnauthorized,
		},
		{
			name:   "missing nonce and verifier",
			target: "/auth/callback?state=expected&code=code",
			cookie: "app_oidc_state=expected",
			status: http.StatusBadRequest,
		},
		{
			name:   "missing code",
			target: "/auth/callback?state=expected",
			cookie: "app_oidc_state=expected; app_oidc_nonce=nonce; app_oidc_verifier=verifier",
			status: http.StatusBadRequest,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := testOIDC(&testSessions{})
			request := httptest.NewRequest(http.MethodGet, test.target, nil)
			request.Header.Set("Cookie", test.cookie)
			recorder := httptest.NewRecorder()
			handler.Callback(recorder, request)
			if recorder.Code != test.status {
				t.Fatalf("callback status = %d, want %d", recorder.Code, test.status)
			}
			cookies := recorder.Header().Values("Set-Cookie")
			if len(cookies) != 3 {
				t.Fatalf("callback must clear all OIDC flow cookies: %v", recorder.Header().Values("Set-Cookie"))
			}
			for _, cookie := range cookies {
				if !strings.Contains(cookie, "Max-Age=0") || !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "Secure") {
					t.Errorf("callback did not safely clear flow cookie: %q", cookie)
				}
			}
		})
	}
}

func TestOIDCLogoutChecksOriginAndDeletesSession(t *testing.T) {
	sessions := &testSessions{}
	handler := testOIDC(sessions)

	request := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	recorder := httptest.NewRecorder()
	handler.Logout(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("logout without an allowed origin status = %d", recorder.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	request.Header.Set("Origin", handler.publicOrigin)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-token"})
	sessions.deleteErr = errors.New("database unavailable")
	recorder = httptest.NewRecorder()
	handler.Logout(recorder, request)
	if recorder.Code != http.StatusInternalServerError || sessions.deleted != 1 {
		t.Fatalf("failed session deletion status=%d deletes=%d", recorder.Code, sessions.deleted)
	}
	expectedHash := sha256.Sum256([]byte("session-token"))
	if !bytes.Equal(expectedHash[:], sessions.gotHash) {
		t.Fatal("logout did not delete by the hashed session token")
	}

	sessions.deleteErr = nil
	auditor := &memoryAuditor{}
	handler.SetAuditor(auditor)
	request = httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	request.Header.Set("Origin", handler.publicOrigin)
	request = request.WithContext(context.WithValue(request.Context(), userContextKey{}, User{Subject: "leaving-user"}))
	recorder = httptest.NewRecorder()
	handler.Logout(recorder, request)
	if entries := auditor.entries(); len(entries) != 1 || entries[0].Action != "auth.logout" || entries[0].Actor != "leaving-user" {
		t.Fatalf("a logout must be audited: %#v", entries)
	}
	if recorder.Code != http.StatusNoContent || sessions.deleted != 1 {
		t.Fatalf("logout without a cookie status=%d deletes=%d", recorder.Code, sessions.deleted)
	}
}

func TestRequireUserHandlesSessionOutcomes(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		cookie bool
		status int
	}{
		{name: "missing cookie", status: http.StatusUnauthorized},
		{name: "expired session", err: ErrSessionNotFound, cookie: true, status: http.StatusUnauthorized},
		{name: "cancelled lookup", err: context.Canceled, cookie: true, status: http.StatusRequestTimeout},
		{name: "repository failure", err: errors.New("database unavailable"), cookie: true, status: http.StatusServiceUnavailable},
		{name: "valid session", cookie: true, status: http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			sessions := &testSessions{user: User{Subject: "user-1"}, sessionErr: test.err}
			handler := testOIDC(sessions).RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, ok := UserFromContext(r.Context())
				if !ok || user.Subject != "user-1" {
					t.Error("authenticated user was not added to the request context")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if test.cookie {
				request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-token"})
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != test.status {
				t.Fatalf("RequireUser status = %d, want %d", recorder.Code, test.status)
			}
			if test.cookie {
				expected := sha256.Sum256([]byte("session-token"))
				if !bytes.Equal(expected[:], sessions.gotHash) {
					t.Fatal("session lookup did not use a hashed token")
				}
			}
		})
	}
}

func TestRequireAdminEnforcesPlatformRoles(t *testing.T) {
	for _, test := range []struct {
		name    string
		user    User
		hasUser bool
		status  int
	}{
		{name: "missing user", status: http.StatusForbidden},
		{name: "regular user", user: User{Subject: "reader"}, hasUser: true, status: http.StatusForbidden},
		{name: "administrator", user: User{Roles: []string{"platform-admin"}}, hasUser: true, status: http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if test.hasUser {
				ctx := context.WithValue(request.Context(), userContextKey{}, test.user)
				request = request.WithContext(ctx)
			}
			recorder := httptest.NewRecorder()
			RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(recorder, request)
			if recorder.Code != test.status {
				t.Fatalf("admin authorization status = %d, want %d", recorder.Code, test.status)
			}
		})
	}
}

func TestWriteJSONReportsEncodingFailuresAfterSettingResponse(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeJSON(recorder, http.StatusOK, make(chan int))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("JSON response status=%d headers=%v", recorder.Code, recorder.Header())
	}
}

func TestNewOIDCReportsDiscoveryFailure(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer provider.Close()
	_, err := NewOIDC(
		context.Background(),
		provider.URL,
		"client",
		"secret",
		"https://gateway.example/auth/callback",
		"https://shell.example",
		&testSessions{},
		true,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err == nil {
		t.Fatal("OIDC discovery failure must be returned")
	}
}

func TestOIDCCallbackExchangesCodeVerifiesNonceAndCreatesSession(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const (
		clientID = "test-client"
		nonce    = "test-nonce"
	)
	var issuer string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			issuer = "http://" + r.Host
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 issuer,
				"authorization_endpoint": issuer + "/authorize",
				"token_endpoint":         issuer + "/token",
				"jwks_uri":               issuer + "/jwks",
			})
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			if r.Form.Get("code") == "bad-code" {
				http.Error(w, "invalid authorization code", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			response := map[string]string{
				"access_token": "access-token",
				"token_type":   "Bearer",
				"id_token":     signTestIDToken(t, privateKey, issuer, clientID, nonce),
			}
			if r.Form.Get("code") == "missing-id-token" {
				delete(response, "id_token")
			}
			if r.Form.Get("code") == "invalid-id-token" {
				response["id_token"] = "not-a-jwt"
			}
			if r.Form.Get("code") == "malformed-claims" {
				response["id_token"] = signTestIDTokenWithClaims(t, privateKey, issuer, clientID, nonce, map[string]any{
					"email": map[string]string{"unexpected": "object"},
				})
			}
			_ = json.NewEncoder(w).Encode(response)
		case "/jwks":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]string{{
					"kty": "RSA",
					"kid": "test-key",
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(privateKey.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(privateKey.PublicKey.E)).Bytes()),
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	sessions := &testSessions{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler, err := NewOIDC(
		context.Background(),
		provider.URL,
		clientID,
		"client-secret",
		"https://gateway.example/auth/callback",
		"https://shell.example",
		sessions,
		true,
		logger,
	)
	if err != nil {
		t.Fatal(err)
	}
	auditor := &memoryAuditor{}
	handler.SetAuditor(auditor)
	callCallback := func(code, cookieNonce string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/auth/callback?state=test-state&code="+code, nil)
		request.AddCookie(&http.Cookie{Name: "app_oidc_state", Value: "test-state"})
		request.AddCookie(&http.Cookie{Name: "app_oidc_nonce", Value: cookieNonce})
		request.AddCookie(&http.Cookie{Name: "app_oidc_verifier", Value: "test-verifier"})
		recorder := httptest.NewRecorder()
		handler.Callback(recorder, request)
		return recorder
	}
	recorder := callCallback("auth-code", nonce)
	if entries := auditor.entries(); len(entries) != 1 || entries[0].Action != "auth.login" ||
		entries[0].Outcome != AuditSuccess || entries[0].Actor != "subject-123" {
		t.Fatalf("a successful login must be audited: %#v", entries)
	}

	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != "https://shell.example/" {
		t.Fatalf("callback response status=%d location=%q", recorder.Code, recorder.Header().Get("Location"))
	}
	if sessions.user.Subject != "subject-123" || sessions.user.Name != "Preferred Name" ||
		!slices.Contains(sessions.user.Roles, "reference.read") {
		t.Fatalf("OIDC claims were not mapped to the user session: %#v", sessions.user)
	}
	var sessionCookie *http.Cookie
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == sessionCookieName {
			sessionCookie = cookie
			break
		}
	}
	if sessionCookie == nil {
		t.Fatal("OIDC callback did not set a session cookie")
	}
	expectedTokenHash := sha256.Sum256([]byte(sessionCookie.Value))
	if !bytes.Equal(expectedTokenHash[:], sessions.gotHash) {
		t.Fatal("session token was not hashed before persistence")
	}
	if !sessionCookie.HttpOnly || !sessionCookie.Secure {
		t.Fatalf("session cookie is missing security attributes: %#v", sessionCookie)
	}

	for _, test := range []struct {
		code        string
		cookieNonce string
		name        string
	}{
		{code: "auth-code", cookieNonce: "wrong-nonce", name: "nonce mismatch"},
		{code: "bad-code", cookieNonce: nonce, name: "token exchange failure"},
		{code: "missing-id-token", cookieNonce: nonce, name: "missing ID token"},
		{code: "invalid-id-token", cookieNonce: nonce, name: "invalid ID token"},
		{code: "malformed-claims", cookieNonce: nonce, name: "malformed claims"},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := len(auditor.entries())
			response := callCallback(test.code, test.cookieNonce)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("callback status = %d, want %d", response.Code, http.StatusUnauthorized)
			}
			recorded := auditor.entries()[before:]
			audited := test.name == "nonce mismatch" || test.name == "token exchange failure" || test.name == "invalid ID token"
			if audited && (len(recorded) != 1 || recorded[0].Action != "auth.login" || recorded[0].Outcome != AuditFailed) {
				t.Fatalf("a failed login must be audited: %#v", recorded)
			}
			for _, entry := range recorded {
				if entry.Outcome == AuditSuccess {
					t.Fatalf("a failed login must never be audited as success: %#v", entry)
				}
			}
		})
	}

	sessions.createErr = errors.New("database unavailable")
	if response := callCallback("auth-code", nonce); response.Code != http.StatusInternalServerError {
		t.Fatalf("session persistence failure status = %d", response.Code)
	}
}

func signTestIDToken(t *testing.T, privateKey *rsa.PrivateKey, issuer, clientID, nonce string) string {
	return signTestIDTokenWithClaims(t, privateKey, issuer, clientID, nonce, map[string]any{
		"iss":                issuer,
		"sub":                "subject-123",
		"aud":                []string{clientID},
		"exp":                time.Now().Add(5 * time.Minute).Unix(),
		"iat":                time.Now().Unix(),
		"nonce":              nonce,
		"preferred_username": "Preferred Name",
		"email":              "user@example.test",
		"realm_access":       map[string][]string{"roles": {"reference.read"}},
		"permissions":        []string{"reference.write"},
	})
}

func signTestIDTokenWithClaims(t *testing.T, privateKey *rsa.PrivateKey, issuer, clientID, nonce string, claims map[string]any) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "RS256", "kid": "test-key", "typ": "JWT"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := claims["iss"]; !ok {
		claims["iss"] = issuer
	}
	if _, ok := claims["sub"]; !ok {
		claims["sub"] = "subject-123"
	}
	if _, ok := claims["aud"]; !ok {
		claims["aud"] = []string{clientID}
	}
	if _, ok := claims["exp"]; !ok {
		claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
	}
	if _, ok := claims["iat"]; !ok {
		claims["iat"] = time.Now().Unix()
	}
	if _, ok := claims["nonce"]; !ok {
		claims["nonce"] = nonce
	}
	if _, ok := claims["preferred_username"]; !ok {
		claims["preferred_username"] = "Preferred Name"
	}
	if _, ok := claims["email"]; !ok {
		claims["email"] = "user@example.test"
	}
	if _, ok := claims["realm_access"]; !ok {
		claims["realm_access"] = map[string][]string{"roles": {"reference.read"}}
	}
	if _, ok := claims["permissions"]; !ok {
		claims["permissions"] = []string{"reference.write"}
	}
	encodedClaims, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(encodedClaims)
	digest := sha256.Sum256([]byte(input))
	signature, err := rsa.SignPKCS1v15(rand.Reader, privateKey, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func TestValidSameOrigin(t *testing.T) {
	tests := []struct {
		name     string
		origin   string
		expected string
		valid    bool
	}{
		{name: "same origin", origin: "https://shell.example", expected: "https://shell.example", valid: true},
		{name: "different port", origin: "http://localhost:5174", expected: "http://localhost:5173"},
		{name: "path is not an origin", origin: "https://shell.example/path", expected: "https://shell.example"},
		{name: "different scheme", origin: "http://shell.example", expected: "https://shell.example"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := validSameOrigin(test.origin, test.expected); got != test.valid {
				t.Fatalf("validSameOrigin() = %t, want %t", got, test.valid)
			}
		})
	}
}

func TestSessionAndFlowCookiesAreNamedAfterTheApplication(t *testing.T) {
	app, err := appname.New("acme-shop", "Acme Shop")
	if err != nil {
		t.Fatal(err)
	}
	sessions := &testSessions{user: User{Subject: "u"}}
	handler := testOIDC(sessions)
	handler.SetApp(app)

	protected := handler.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	named := httptest.NewRequest(http.MethodGet, "/", nil)
	named.AddCookie(&http.Cookie{Name: "acme_shop_session", Value: "token"})
	recorder := httptest.NewRecorder()
	protected.ServeHTTP(recorder, named)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("the application's session cookie must authenticate, status = %d", recorder.Code)
	}
	other := httptest.NewRequest(http.MethodGet, "/", nil)
	other.AddCookie(&http.Cookie{Name: "app_session", Value: "token"})
	recorder = httptest.NewRecorder()
	protected.ServeHTTP(recorder, other)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("another application's session cookie must not authenticate, status = %d", recorder.Code)
	}

	logout := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	logout.Header.Set("Origin", handler.publicOrigin)
	recorder = httptest.NewRecorder()
	handler.Logout(recorder, logout)
	callback := httptest.NewRecorder()
	handler.Callback(callback, httptest.NewRequest(http.MethodGet, "/auth/callback", nil))

	names := map[string]bool{}
	for _, cookie := range append(recorder.Result().Cookies(), callback.Result().Cookies()...) {
		names[cookie.Name] = true
	}
	for _, want := range []string{"acme_shop_session", "acme_shop_oidc_state", "acme_shop_oidc_nonce", "acme_shop_oidc_verifier"} {
		if !names[want] {
			t.Errorf("cookie %q was not set; got %v", want, names)
		}
	}
	for name := range names {
		if !strings.HasPrefix(name, "acme_shop_") {
			t.Errorf("cookie %q is not prefixed with the application name", name)
		}
	}
}
