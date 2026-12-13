package backend

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func setSignedHeaders(request *http.Request, subject, timestamp, secret string) {
	body, _ := io.ReadAll(request.Body)
	request.Body = io.NopCloser(strings.NewReader(string(body)))
	bodyHash := sha256.Sum256(body)
	bodyHashHex := hex.EncodeToString(bodyHash[:])
	payload := request.Method + "\n" + request.URL.Path + "\n" + timestamp + "\n" + subject + "\n" + bodyHashHex
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(payload))
	request.Header.Set(subjectHeader, subject)
	request.Header.Set(timestampHeader, timestamp)
	request.Header.Set(bodyHashHeader, bodyHashHex)
	request.Header.Set(signatureHeader, hex.EncodeToString(mac.Sum(nil)))
}

func TestVerifiedSubject(t *testing.T) {
	const secret = "local-development-secret-with-at-least-32-bytes"
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	request := httptest.NewRequest("POST", "/api/messages", strings.NewReader(`{"body":"verified"}`))
	setSignedHeaders(request, "user-123", timestamp, secret)

	subject, err := verifiedSubject(request, []byte(secret))
	if err != nil || subject != "user-123" {
		t.Fatalf("valid gateway identity was rejected: subject=%q error=%v", subject, err)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil || string(body) != `{"body":"verified"}` {
		t.Fatalf("verification did not restore the request body: body=%q error=%v", body, err)
	}

	request.Header.Set(subjectHeader, "attacker")
	if _, err := verifiedSubject(request, []byte(secret)); err == nil {
		t.Fatal("modified identity must not pass signature verification")
	}
}

func TestVerifiedSubjectRejectsExpiredAndMalformedIdentity(t *testing.T) {
	const secret = "local-development-secret-with-at-least-32-bytes"
	staleTimestamp := strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
	request := httptest.NewRequest("GET", "/api/messages", nil)
	setSignedHeaders(request, "user-123", staleTimestamp, secret)
	if _, err := verifiedSubject(request, []byte(secret)); err == nil {
		t.Fatal("expired gateway identity must be rejected")
	}

	request = httptest.NewRequest("GET", "/api/messages", nil)
	setSignedHeaders(request, "user\nforged", strconv.FormatInt(time.Now().Unix(), 10), secret)
	if _, err := verifiedSubject(request, []byte(secret)); err == nil {
		t.Fatal("newline in subject must be rejected")
	}
}

func TestVerifiedSubjectRejectsTamperedBodyAndOversizedBody(t *testing.T) {
	const secret = "local-development-secret-with-at-least-32-bytes"
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	request := httptest.NewRequest("POST", "/api/messages", strings.NewReader(`{"body":"original"}`))
	setSignedHeaders(request, "user-123", timestamp, secret)
	request.Body = io.NopCloser(strings.NewReader(`{"body":"modified"}`))
	if _, err := verifiedSubject(request, []byte(secret)); err == nil {
		t.Fatal("tampered request body must be rejected")
	}

	request = httptest.NewRequest("POST", "/api/messages", strings.NewReader(strings.Repeat("x", maxGatewayRequestBody+1)))
	setSignedHeaders(request, "user-123", timestamp, secret)
	if _, err := verifiedSubject(request, []byte(secret)); err == nil {
		t.Fatal("oversized request body must be rejected")
	}
}

type memoryMessageStore struct {
	pingErr     error
	messages    []Message
	messagesErr error
	added       *Message
	addErr      error
}

func (s *memoryMessageStore) Ping(context.Context) error {
	return s.pingErr
}

func (s *memoryMessageStore) Messages(context.Context) ([]Message, error) {
	return s.messages, s.messagesErr
}

func (s *memoryMessageStore) AddMessage(_ context.Context, body, createdBy string) (Message, error) {
	if s.addErr != nil {
		return Message{}, s.addErr
	}
	message := Message{ID: 1, Body: body, CreatedBy: createdBy, CreatedAt: time.Now()}
	s.added = &message
	return message, nil
}

func signedBackendRequest(method, body, secret string) *http.Request {
	request := httptest.NewRequest(method, "/api/messages", strings.NewReader(body))
	setSignedHeaders(request, "user-123", strconv.FormatInt(time.Now().Unix(), 10), secret)
	return request
}

func TestReferenceBackendReadyAndMessageHandlers(t *testing.T) {
	const secret = "local-development-secret-with-at-least-32-bytes"
	store := &memoryMessageStore{
		messages: []Message{{ID: 2, Body: "persisted", CreatedBy: "user-123"}},
	}
	handler := NewServer(store, secret, slog.New(slog.NewTextHandler(io.Discard, nil)))

	for _, test := range []struct {
		method string
		path   string
		body   string
		status int
	}{
		{method: http.MethodGet, path: "/healthz", status: http.StatusOK},
		{method: http.MethodGet, path: "/readyz", status: http.StatusOK},
		{method: http.MethodGet, path: "/api/messages", status: http.StatusOK},
		{method: http.MethodPost, path: "/api/messages", body: `{"body":"  saved note  "}`, status: http.StatusCreated},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			if test.path == "/api/messages" {
				setSignedHeaders(request, "user-123", strconv.FormatInt(time.Now().Unix(), 10), secret)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != test.status {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, test.status, recorder.Body.String())
			}
			if test.method == http.MethodGet && test.path == "/api/messages" {
				var response struct {
					Messages []Message `json:"messages"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || len(response.Messages) != 1 {
					t.Fatalf("list response is invalid: response=%#v error=%v", response, err)
				}
			}
		})
	}
	if store.added == nil || store.added.Body != "saved note" || store.added.CreatedBy != "user-123" {
		t.Fatalf("message was not normalized and attributed to the gateway user: %#v", store.added)
	}
}

func TestReferenceBackendRejectsInvalidMessagesAndReportsStorageFailures(t *testing.T) {
	const secret = "local-development-secret-with-at-least-32-bytes"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, test := range []struct {
		name   string
		body   string
		status int
	}{
		{name: "malformed JSON", body: `{`, status: http.StatusBadRequest},
		{name: "unknown field", body: `{"body":"ok","extra":true}`, status: http.StatusBadRequest},
		{name: "trailing JSON", body: `{"body":"ok"} {}`, status: http.StatusBadRequest},
		{name: "empty message", body: `{"body":"  "}`, status: http.StatusBadRequest},
		{name: "oversized message", body: `{"body":"` + strings.Repeat("x", 501) + `"}`, status: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &memoryMessageStore{}
			handler := NewServer(store, secret, logger)
			request := signedBackendRequest(http.MethodPost, test.body, secret)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != test.status || store.added != nil {
				t.Fatalf("status=%d added=%#v, want status=%d and no write", recorder.Code, store.added, test.status)
			}
		})
	}

	t.Run("identity required", func(t *testing.T) {
		handler := NewServer(&memoryMessageStore{}, secret, logger)
		request := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated status = %d, want %d", recorder.Code, http.StatusUnauthorized)
		}
	})

	t.Run("storage errors", func(t *testing.T) {
		store := &memoryMessageStore{
			pingErr:     errors.New("ping failed"),
			messagesErr: errors.New("query failed"),
			addErr:      errors.New("insert failed"),
		}
		handler := NewServer(store, secret, logger)
		for _, test := range []struct {
			method string
			path   string
			body   string
		}{
			{method: http.MethodGet, path: "/readyz"},
			{method: http.MethodGet, path: "/api/messages"},
			{method: http.MethodPost, path: "/api/messages", body: `{"body":"valid"}`},
		} {
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			if test.path == "/api/messages" {
				setSignedHeaders(request, "user-123", strconv.FormatInt(time.Now().Unix(), 10), secret)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusServiceUnavailable {
				t.Errorf("%s %s status = %d, want %d", test.method, test.path, recorder.Code, http.StatusServiceUnavailable)
			}
		}
	})
}
