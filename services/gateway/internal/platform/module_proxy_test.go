package platform

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestReferenceProxySignsGatewayIdentityAndStripsClientHeaders(t *testing.T) {
	const secret = "local-development-secret-with-at-least-32-bytes"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/messages" {
			t.Errorf("backend path = %q, want /api/messages", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read backend request body: %v", err)
		}
		if string(body) != `{"body":"signed"}` {
			t.Errorf("backend body = %q, want signed request", body)
		}
		subject := r.Header.Get("X-Moduverdan-Subject")
		timestamp := r.Header.Get("X-Moduverdan-Timestamp")
		bodyHash := r.Header.Get("X-Moduverdan-Body-SHA256")
		signature, err := hex.DecodeString(r.Header.Get("X-Moduverdan-Signature"))
		if err != nil {
			t.Errorf("invalid signed identity header: %v", err)
			return
		}
		payload := r.Method + "\n" + r.URL.Path + "\n" + timestamp + "\n" + subject + "\n" + bodyHash
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(payload))
		if !hmac.Equal(signature, mac.Sum(nil)) {
			t.Error("gateway identity signature is invalid")
		}
		if subject != "authenticated-user" {
			t.Errorf("subject = %q, want authenticated identity", subject)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("user credentials must not be forwarded to the module backend")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()

	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewReferenceProxy(target, secret, logger)
	request := httptest.NewRequest(http.MethodPost, "/api/reference/messages", strings.NewReader(`{"body":"signed"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Moduverdan-Subject", "attacker")
	request.Header.Set("Cookie", "moduverdan_session=secret")
	request.Header.Set("Authorization", "Bearer secret")
	ctx := context.WithValue(request.Context(), userContextKey{}, User{Subject: "authenticated-user"})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request.WithContext(ctx))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("proxy status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
}

func TestReferenceProxyRequiresIdentityAndBoundsRequestBody(t *testing.T) {
	target, err := url.Parse("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewReferenceProxy(
		target,
		"local-development-secret-with-at-least-32-bytes",
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	for _, test := range []struct {
		name       string
		subject    string
		body       string
		wantStatus int
	}{
		{name: "missing identity", wantStatus: http.StatusUnauthorized},
		{name: "empty subject", subject: "", wantStatus: http.StatusUnauthorized},
		{name: "oversized body", subject: "user-1", body: strings.Repeat("x", moduleMaxRequestBody+1), wantStatus: http.StatusRequestEntityTooLarge},
		{name: "backend unavailable", subject: "user-1", wantStatus: http.StatusBadGateway},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/reference/messages", strings.NewReader(test.body))
			if test.name != "missing identity" {
				ctx := context.WithValue(request.Context(), userContextKey{}, User{Subject: test.subject})
				request = request.WithContext(ctx)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != test.wantStatus {
				t.Fatalf("proxy status = %d, want %d", recorder.Code, test.wantStatus)
			}
		})
	}
}
