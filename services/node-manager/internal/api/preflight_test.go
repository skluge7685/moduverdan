package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

func TestPreflightRequiresConfirmedKeyAndDoesNotApproveIncompleteEvidence(t *testing.T) {
	id := strings.Repeat("a", 32)
	path := "/v1/nodes/" + id + "/preflight"
	body := `{"address":"internal","user":"root","authType":"password","credential":"test-password"}`
	for _, tc := range []struct {
		name, path, body string
		perms            []string
		beginErr         error
		completeErr      error
		address          string
		wantStatus       int
		started          int
		outcome          string
	}{
		{"incomplete evidence", path, body, []string{nodeauth.Manage}, nil, nil, "192.0.2.5", 200, 1, "success"},
		{"missing key", path, body, []string{nodeauth.Manage}, registry.ErrHostKeyNotConfirmed, nil, "", 409, 1, ""},
		{"missing address", path, body, []string{nodeauth.Manage}, registry.ErrAddressNotConfigured, nil, "", 409, 1, ""},
		{"not found", path, body, []string{nodeauth.Manage}, registry.ErrNotFound, nil, "", 404, 1, ""},
		{"replay", path, body, []string{nodeauth.Manage}, registry.ErrReplay, nil, "", 409, 1, ""},
		{"database failure", path, body, []string{nodeauth.Manage}, errors.New("db down"), nil, "", 503, 1, ""},
		{"audit failure", path, body, []string{nodeauth.Manage}, nil, errors.New("audit down"), "192.0.2.5", 503, 1, "success"},
		{"blocked target", path, body, []string{nodeauth.Manage}, nil, nil, "127.0.0.1", 502, 1, "failed"},
		{"read only", path, body, []string{nodeauth.Read}, nil, nil, "", 403, 0, ""},
		{"invalid ID", "/v1/nodes/bad/preflight", body, []string{nodeauth.Manage}, nil, nil, "", 400, 0, ""},
		{"empty secret", path, strings.Replace(body, "test-password", "", 1), []string{nodeauth.Manage}, nil, nil, "", 400, 0, ""},
		{"oversized secret", path, strings.Replace(body, "test-password", strings.Repeat("x", 12001), 1), []string{nodeauth.Manage}, nil, nil, "", 400, 0, ""},
		{"unknown method", path, strings.Replace(body, "password", "other", 1), []string{nodeauth.Manage}, nil, nil, "", 400, 0, ""},
		{"unknown field", path, body[:len(body)-1] + `,"host":"127.0.0.1"}`, []string{nodeauth.Manage}, nil, nil, "", 400, 0, ""},
		{"trailing data", path, body + "{}", []string{nodeauth.Manage}, nil, nil, "", 400, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, key := setup(t)
			store.preflightErr, store.preflightCompleteErr = tc.beginErr, tc.completeErr
			store.preflightNode = registry.Node{Input: registry.Input{InternalAddress: tc.address, SSHPort: 22, Role: "agent"}}
			store.preflightKey = "fingerprint"
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, http.MethodPost, tc.path, tc.body, tc.perms...))
			if w.Code != tc.wantStatus || store.preflightStarted != tc.started || store.preflightOutcome != tc.outcome {
				t.Fatalf("status=%d started=%d outcome=%q body=%s", w.Code, store.preflightStarted, store.preflightOutcome, w.Body.String())
			}

			if strings.Contains(w.Body.String(), "test-password") {
				t.Fatal("credential was returned to the caller")
			}
			if tc.wantStatus == 200 && !strings.Contains(w.Body.String(), `"approvalReady":false`) {
				t.Fatalf("incomplete report was approved: %s", w.Body.String())
			}
		})
	}
}

func TestPreflightAcceptsPrivateKeyAndRejectsMalformedKey(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		credential string
		status     int
	}{
		{string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), 200},
		{"invalid-private-key", 502},
	} {
		handler, store, signingKey := setup(t)
		store.preflightNode = registry.Node{Input: registry.Input{InternalAddress: "192.0.2.5", SSHPort: 22, Role: "agent"}}
		payload, err := json.Marshal(map[string]string{"address": "internal", "user": "root", "authType": "privateKey", "credential": tc.credential})
		if err != nil {
			t.Fatal(err)
		}
		path := "/v1/nodes/" + strings.Repeat("a", 32) + "/preflight"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, signingKey, http.MethodPost, path, string(payload), nodeauth.Manage))
		if w.Code != tc.status || strings.Contains(w.Body.String(), tc.credential) {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

func TestSealedCredentialClearsAndDetectsTampering(t *testing.T) {
	plaintext := []byte("example-secret")
	secret, err := sealCredential(plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(secret.ciphertext, plaintext) {
		t.Fatal("credential stored in plaintext")
	}
	opened, err := secret.open()
	if err != nil || !bytes.Equal(opened, plaintext) {
		t.Fatalf("credential did not round trip: %v", err)
	}
	clear(opened)
	secret.ciphertext[0] ^= 1
	if _, err := secret.open(); err == nil {
		t.Fatal("tampered credential was accepted")
	}
	secret.clear()
	if !bytes.Equal(secret.key[:], make([]byte, len(secret.key))) ||
		!bytes.Equal(secret.ciphertext, make([]byte, len(secret.ciphertext))) {
		t.Fatal("credential buffer was not cleared")
	}
	if _, err := sealCredential(nil); err == nil {
		t.Fatal("empty credential was accepted")
	}
}

func TestApproveMapsStoreOutcomes(t *testing.T) {
	path := "/v1/nodes/" + strings.Repeat("a", 32) + "/approve"
	for _, tc := range []struct {
		name       string
		body       string
		perms      []string
		approveErr error
		wantStatus int
		approved   int
	}{
		{"approved", `{}`, []string{nodeauth.Manage}, nil, 200, 1},
		{"not approvable", `{}`, []string{nodeauth.Manage}, registry.NotApprovableError{Reason: "no preflight report is stored for this node"}, 409, 1},
		{"replay", `{}`, []string{nodeauth.Manage}, registry.ErrReplay, 409, 1},
		{"not found", `{}`, []string{nodeauth.Manage}, registry.ErrNotFound, 404, 1},
		{"database failure", `{}`, []string{nodeauth.Manage}, errors.New("db down"), 503, 1},
		{"read only", `{}`, []string{nodeauth.Read}, nil, 403, 0},
		{"unknown field", `{"force":true}`, []string{nodeauth.Manage}, nil, 400, 0},
		{"trailing data", `{}{}`, []string{nodeauth.Manage}, nil, 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, key := setup(t)
			store.approveErr = tc.approveErr
			w := httptest.NewRecorder()
			req := request(t, key, http.MethodPost, path, tc.body, tc.perms...)
			handler.ServeHTTP(w, req)
			if w.Code != tc.wantStatus || store.approved != tc.approved {
				t.Fatalf("status=%d approved=%d body=%s", w.Code, store.approved, w.Body.String())
			}
		})
	}
}

func TestRecordReportDoesNotStoreConflictingIdentity(t *testing.T) {
	store := &fakeStore{hostTaken: true}
	s := &Server{store: store, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	report := preflight.Report{Checks: []preflight.Check{
		{ID: "hostname-unique", Status: preflight.Warn, Detail: "node-a.example"},
		{ID: "machine-id-unique", Status: preflight.Warn, Detail: "sha256:" + strings.Repeat("b", 64)},
	}}
	if err := s.recordReport(context.Background(), "actor", strings.Repeat("a", 32), &report); err != nil {
		t.Fatal(err)
	}
	if store.reportHostname != "" || store.reportDigest != strings.Repeat("b", 64) {
		t.Fatalf("stored hostname=%q digest=%q", store.reportHostname, store.reportDigest)
	}
	if !strings.Contains(report.Checks[0].Detail, "used by another node") || report.Checks[0].Status != preflight.Fail {
		t.Fatalf("hostname check was not failed: %+v", report.Checks[0])
	}
}

func TestRecordReportDropsConflictingIdentityAndStoresUnique(t *testing.T) {
	digest := strings.Repeat("d", 64)
	for _, tc := range []struct {
		name                 string
		hostTaken, machTaken bool
		wantHost, wantDigest string
		wantHostS, wantDigS  preflight.Status
	}{
		{name: "host taken", hostTaken: true, wantHost: "", wantDigest: digest, wantHostS: preflight.Fail, wantDigS: preflight.Pass},
		{name: "machine taken", machTaken: true, wantHost: "node-01", wantDigest: "", wantHostS: preflight.Pass, wantDigS: preflight.Fail},
		{name: "unique", wantHost: "node-01", wantDigest: digest, wantHostS: preflight.Pass, wantDigS: preflight.Pass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeStore{hostTaken: tc.hostTaken, machineTaken: tc.machTaken}
			server := &Server{store: store}
			report := preflight.Report{Role: "agent", Checks: []preflight.Check{
				{ID: "hostname-unique", Status: preflight.Warn, Detail: "node-01"},
				{ID: "machine-id-unique", Status: preflight.Warn, Detail: "sha256:" + digest},
			}}
			if err := server.recordReport(context.Background(), "admin", strings.Repeat("a", 32), &report); err != nil {
				t.Fatal(err)
			}
			if store.reportHostname != tc.wantHost || store.reportDigest != tc.wantDigest {
				t.Fatalf("stored hostname=%q digest=%q", store.reportHostname, store.reportDigest)
			}
			if report.Checks[0].Status != tc.wantHostS || report.Checks[1].Status != tc.wantDigS {
				t.Fatalf("checks=%#v", report.Checks)
			}
		})
	}
}
