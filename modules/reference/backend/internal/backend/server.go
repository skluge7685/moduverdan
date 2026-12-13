package backend

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	subjectHeader   = "X-Moduverdan-Subject"
	timestampHeader = "X-Moduverdan-Timestamp"
	signatureHeader = "X-Moduverdan-Signature"
	bodyHashHeader  = "X-Moduverdan-Body-SHA256"
)

const maxGatewayRequestBody = 4096

type MessageStore interface {
	Ping(context.Context) error
	Messages(context.Context) ([]Message, error)
	AddMessage(context.Context, string, string) (Message, error)
}

type Server struct {
	store  MessageStore
	secret []byte
	logger *slog.Logger
}

func NewServer(store MessageStore, secret string, logger *slog.Logger) http.Handler {
	server := &Server{store: store, secret: []byte(secret), logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.Handle("GET /readyz", http.HandlerFunc(server.ready))
	mux.Handle("GET /api/messages", server.authenticateGateway(http.HandlerFunc(server.listMessages)))
	mux.Handle("POST /api/messages", server.authenticateGateway(http.HandlerFunc(server.addMessage)))
	return mux
}

type identityContextKey struct{}

func (s *Server) authenticateGateway(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subject, err := verifiedSubject(r, s.secret)
		if err != nil {
			http.Error(w, "trusted platform identity required", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), identityContextKey{}, subject)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		s.logger.Error("module readiness check", "error", err)
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ready\n")
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	messages, err := s.store.Messages(r.Context())
	if err != nil {
		s.logger.Error("list module messages", "error", err)
		http.Error(w, "module storage unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
}

func (s *Server) addMessage(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var request struct {
		Body string `json:"body"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid message", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid message", http.StatusBadRequest)
		return
	}
	body := strings.TrimSpace(request.Body)
	if body == "" || len(body) > 500 {
		http.Error(w, "message must contain 1 to 500 characters", http.StatusBadRequest)
		return
	}
	subject, ok := r.Context().Value(identityContextKey{}).(string)
	if !ok {
		http.Error(w, "trusted platform identity required", http.StatusUnauthorized)
		return
	}
	message, err := s.store.AddMessage(r.Context(), body, subject)
	if err != nil {
		s.logger.Error("save module message", "error", err)
		http.Error(w, "module storage unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusCreated, message)
}

func verifiedSubject(r *http.Request, secret []byte) (string, error) {
	subject := r.Header.Get(subjectHeader)
	timestamp := r.Header.Get(timestampHeader)
	bodyHash := r.Header.Get(bodyHashHeader)
	signature, err := hex.DecodeString(r.Header.Get(signatureHeader))
	if err != nil || subject == "" || strings.ContainsAny(subject, "\r\n") {
		return "", errors.New("invalid gateway identity")
	}
	unixTime, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return "", errors.New("invalid gateway timestamp")
	}
	delta := time.Since(time.Unix(unixTime, 0))
	if delta < -30*time.Second || delta > 30*time.Second {
		return "", errors.New("gateway identity expired")
	}
	if r.Body == nil {
		r.Body = http.NoBody
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxGatewayRequestBody+1))
	if err != nil {
		return "", fmt.Errorf("read gateway request body: %w", err)
	}
	if len(body) > maxGatewayRequestBody {
		return "", errors.New("gateway request body is too large")
	}
	if r.Body != nil {
		_ = r.Body.Close()
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	expectedBodyHash := sha256.Sum256(body)
	expectedBodyHashHex := hex.EncodeToString(expectedBodyHash[:])
	if !hmac.Equal([]byte(bodyHash), []byte(expectedBodyHashHex)) {
		return "", errors.New("gateway request body hash is invalid")
	}
	payload := r.Method + "\n" + r.URL.Path + "\n" + timestamp + "\n" + subject + "\n" + bodyHash
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(payload))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return "", errors.New("invalid gateway signature")
	}
	return subject, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("write module JSON response", "error", err)
	}
}
