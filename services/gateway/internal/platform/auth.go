package platform

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/moduverdan/moduverdan/internal/appname"
)

const (
	sessionDuration = 8 * time.Hour
	flowCookieAge   = 5 * time.Minute
	// Used when no application is configured, e.g. in unit tests.
	defaultCookiePrefix = "app"
)

var flowCookieKinds = []string{"oidc_state", "oidc_nonce", "oidc_verifier"}

type User struct {
	Subject     string   `json:"subject"`
	Email       string   `json:"email"`
	Name        string   `json:"name"`
	Roles       []string `json:"roles"`
	Permissions []string `json:"permissions"`
}

func (u User) IsAdmin() bool {
	return slices.Contains(u.Roles, "platform-admin") || slices.Contains(u.Roles, "admin")
}

func (u User) Can(permission string) bool {
	return u.IsAdmin() || slices.Contains(u.Permissions, permission) || slices.Contains(u.Roles, permission)
}

type SessionRepository interface {
	CreateSession(context.Context, []byte, User, time.Time) error
	Session(context.Context, []byte) (User, time.Time, error)
	DeleteSession(context.Context, []byte) error
}

type OIDC struct {
	oauthConfig  oauth2.Config
	verifier     *oidc.IDTokenVerifier
	sessions     SessionRepository
	publicOrigin string
	cookieSecure bool
	logger       *slog.Logger
	audit        Auditor
	cookiePrefix string
}

func NewOIDC(ctx context.Context, issuerURL, clientID, clientSecret, redirectURL, publicOrigin string, sessions SessionRepository, cookieSecure bool, logger *slog.Logger) (*OIDC, error) {
	provider, err := oidc.NewProvider(ctx, issuerURL)
	if err != nil {
		return nil, fmt.Errorf("discover OIDC provider: %w", err)
	}
	return &OIDC{
		oauthConfig: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURL,
			Endpoint:     provider.Endpoint(),
			Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
		},
		verifier:     provider.Verifier(&oidc.Config{ClientID: clientID}),
		sessions:     sessions,
		publicOrigin: publicOrigin,
		cookieSecure: cookieSecure,
		logger:       logger,
	}, nil
}

// SetApp derives the cookie names from the application name, so that two
// applications on the same host (cookies ignore ports) never share sessions.
func (o *OIDC) SetApp(app appname.App) { o.cookiePrefix = app.CookiePrefix() }

func (o *OIDC) cookieName(kind string) string {
	prefix := o.cookiePrefix
	if prefix == "" {
		prefix = defaultCookiePrefix
	}
	return prefix + "_" + kind
}

// SetAuditor enables audit records for login and logout. A nil auditor disables them.
func (o *OIDC) SetAuditor(auditor Auditor) { o.audit = auditor }

func (o *OIDC) record(r *http.Request, actor, action, outcome, reason string) {
	details := map[string]any{}
	if reason != "" {
		details["reason"] = reason
	}
	recordAudit(r.Context(), o.audit, o.logger, AuditEntry{
		Actor: actor, Action: action, Outcome: outcome, RemoteAddr: remoteHost(r), Details: details,
	})
}

func (o *OIDC) Login(w http.ResponseWriter, r *http.Request) {
	state, err := randomToken(32)
	if err != nil {
		o.logger.Error("create OIDC state", "error", err)
		http.Error(w, "authentication could not be started", http.StatusInternalServerError)
		return
	}
	nonce, err := randomToken(32)
	if err != nil {
		o.logger.Error("create OIDC nonce", "error", err)
		http.Error(w, "authentication could not be started", http.StatusInternalServerError)
		return
	}
	verifier := oauth2.GenerateVerifier()
	setFlowCookie(w, o.cookieName("oidc_state"), state, o.cookieSecure)
	setFlowCookie(w, o.cookieName("oidc_nonce"), nonce, o.cookieSecure)
	setFlowCookie(w, o.cookieName("oidc_verifier"), verifier, o.cookieSecure)

	http.Redirect(w, r, o.oauthConfig.AuthCodeURL(
		state,
		oauth2.SetAuthURLParam("nonce", nonce),
		oauth2.S256ChallengeOption(verifier),
	), http.StatusFound)
}

func (o *OIDC) Callback(w http.ResponseWriter, r *http.Request) {
	// Must happen before anything is written: headers set afterwards are lost.
	o.clearFlowCookies(w)

	stateCookie, err := r.Cookie(o.cookieName("oidc_state"))
	if err != nil || stateCookie.Value == "" || r.URL.Query().Get("state") != stateCookie.Value {
		http.Error(w, "invalid authentication state", http.StatusBadRequest)
		return
	}
	nonceCookie, nonceErr := r.Cookie(o.cookieName("oidc_nonce"))
	verifierCookie, verifierErr := r.Cookie(o.cookieName("oidc_verifier"))
	if nonceErr != nil || verifierErr != nil {
		http.Error(w, "authentication flow expired", http.StatusBadRequest)
		return
	}
	if providerError := r.URL.Query().Get("error"); providerError != "" {
		http.Error(w, "identity provider rejected authentication", http.StatusUnauthorized)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "identity provider response is incomplete", http.StatusBadRequest)
		return
	}
	token, err := o.oauthConfig.Exchange(r.Context(), code, oauth2.VerifierOption(verifierCookie.Value))
	if err != nil {
		o.logger.Warn("OIDC code exchange failed", "error", err)
		o.record(r, "", "auth.login", AuditFailed, "code exchange failed")
		http.Error(w, "authentication failed", http.StatusUnauthorized)
		return
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		http.Error(w, "identity provider response is incomplete", http.StatusUnauthorized)
		return
	}
	idToken, err := o.verifier.Verify(r.Context(), rawIDToken)
	if err != nil {
		o.logger.Warn("OIDC token verification failed", "error", err)
		o.record(r, "", "auth.login", AuditFailed, "token verification failed")
		http.Error(w, "authentication failed", http.StatusUnauthorized)
		return
	}
	if idToken.Nonce != nonceCookie.Value {
		o.record(r, idToken.Subject, "auth.login", AuditFailed, "nonce mismatch")
		http.Error(w, "invalid authentication nonce", http.StatusUnauthorized)
		return
	}

	var claims struct {
		Subject           string `json:"sub"`
		Email             string `json:"email"`
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
		RealmAccess       struct {
			Roles []string `json:"roles"`
		} `json:"realm_access"`
		Permissions []string `json:"permissions"`
	}
	if err := idToken.Claims(&claims); err != nil {
		o.logger.Warn("decode OIDC claims", "error", err)
		http.Error(w, "authentication failed", http.StatusUnauthorized)
		return
	}
	displayName := claims.Name
	if displayName == "" {
		displayName = claims.PreferredUsername
	}
	user := User{
		Subject:     claims.Subject,
		Email:       claims.Email,
		Name:        displayName,
		Roles:       claims.RealmAccess.Roles,
		Permissions: claims.Permissions,
	}
	if user.Subject == "" {
		http.Error(w, "identity provider response is incomplete", http.StatusUnauthorized)
		return
	}
	sessionToken, err := randomToken(32)
	if err != nil {
		o.logger.Error("create session token", "error", err)
		http.Error(w, "authentication failed", http.StatusInternalServerError)
		return
	}
	expiresAt := time.Now().Add(sessionDuration)
	if err := o.sessions.CreateSession(r.Context(), hashToken(sessionToken), user, expiresAt); err != nil {
		o.logger.Error("persist session", "error", err)
		http.Error(w, "authentication failed", http.StatusInternalServerError)
		return
	}
	//nolint:gosec // Secure is only disabled for local plain-HTTP development.
	http.SetCookie(w, &http.Cookie{
		Name:     o.cookieName("session"),
		Value:    sessionToken,
		Path:     "/",
		Expires:  expiresAt,
		MaxAge:   int(sessionDuration.Seconds()),
		HttpOnly: true,
		Secure:   o.cookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
	o.record(r, user.Subject, "auth.login", AuditSuccess, "")
	// The callback is served by the gateway, but users must land in the web shell.
	http.Redirect(w, r, strings.TrimRight(o.publicOrigin, "/")+"/", http.StatusSeeOther)
}

func (o *OIDC) Logout(w http.ResponseWriter, r *http.Request) {
	if !validSameOrigin(r.Header.Get("Origin"), o.publicOrigin) {
		http.Error(w, "request origin is not allowed", http.StatusForbidden)
		return
	}
	if cookie, err := r.Cookie(o.cookieName("session")); err == nil {
		if err := o.sessions.DeleteSession(r.Context(), hashToken(cookie.Value)); err != nil {
			o.logger.Error("delete session", "error", err)
			http.Error(w, "logout failed", http.StatusInternalServerError)
			return
		}
	}
	//nolint:gosec // Secure is only disabled for local plain-HTTP development.
	http.SetCookie(w, &http.Cookie{
		Name:     o.cookieName("session"),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   o.cookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
	if user, ok := UserFromContext(r.Context()); ok {
		o.record(r, user.Subject, "auth.logout", AuditSuccess, "")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (o *OIDC) RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(o.cookieName("session"))
		if err != nil || cookie.Value == "" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		user, _, err := o.sessions.Session(r.Context(), hashToken(cookie.Value))
		if err != nil {
			if errors.Is(err, ErrSessionNotFound) {
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
			if errors.Is(err, context.Canceled) {
				http.Error(w, "request canceled", http.StatusRequestTimeout)
				return
			}
			o.logger.Error("load session", "error", err)
			http.Error(w, "authentication service unavailable", http.StatusServiceUnavailable)
			return
		}
		ctx := context.WithValue(r.Context(), userContextKey{}, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type userContextKey struct{}

func UserFromContext(ctx context.Context) (User, bool) {
	user, ok := ctx.Value(userContextKey{}).(User)
	return user, ok
}

func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok || !user.IsAdmin() {
			http.Error(w, "administrator role required", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func RequirePermission(permission string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok || !user.Can(permission) {
			http.Error(w, "permission denied", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func randomToken(size int) (string, error) {
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func setFlowCookie(w http.ResponseWriter, name, value string, secure bool) {
	//nolint:gosec // Secure is only disabled for local plain-HTTP development.
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/auth/callback",
		MaxAge:   int(flowCookieAge.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (o *OIDC) clearFlowCookies(w http.ResponseWriter) {
	for _, kind := range flowCookieKinds {
		name, secure := o.cookieName(kind), o.cookieSecure
		//nolint:gosec // Secure is only disabled for local plain-HTTP development.
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/auth/callback",
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   secure,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

func DecodeTrustedKey(encoded string) (ed25519.PublicKey, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("decode trusted module key: %w", err)
	}
	if len(key) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("trusted module key must be %d bytes", ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(key), nil
}

func verifyModuleSignature(publicKey ed25519.PublicKey, manifest, signature []byte) error {
	decodedSignature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(signature)))
	if err != nil {
		return fmt.Errorf("decode module manifest signature: %w", err)
	}
	if len(decodedSignature) != ed25519.SignatureSize || !ed25519.Verify(publicKey, manifest, decodedSignature) {
		return errors.New("module manifest signature is invalid")
	}
	return nil
}

func validSameOrigin(origin, expected string) bool {
	parsedOrigin, err := url.Parse(origin)
	if err != nil || parsedOrigin.Scheme == "" || parsedOrigin.Host == "" || parsedOrigin.User != nil ||
		parsedOrigin.Path != "" || parsedOrigin.RawQuery != "" || parsedOrigin.Fragment != "" {
		return false
	}
	parsedExpected, err := url.Parse(expected)
	if err != nil || parsedExpected.Scheme == "" || parsedExpected.Host == "" || parsedExpected.User != nil ||
		parsedExpected.Path != "" || parsedExpected.RawQuery != "" || parsedExpected.Fragment != "" {
		return false
	}
	return parsedOrigin.Scheme == parsedExpected.Scheme && parsedOrigin.Host == parsedExpected.Host
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("write JSON response", "error", err)
	}
}

func hasPermission(granted []string, requested string) bool {
	return slices.Contains(granted, requested)
}
