package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/preflight"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

type fakeStore struct {
	registerErr          error
	listErr              error
	auditErr             error
	audits               []string
	registered           int
	actor                string
	nonce                string
	nodes                []registry.Node
	observeErr           error
	completeErr          error
	observeNode          registry.Node
	observed             int
	completed            string
	confirmErr           error
	confirmed            int
	preflightErr         error
	preflightNode        registry.Node
	preflightKey         string
	preflightStarted     int
	preflightOutcome     string
	preflightCompleteErr error
	reportSaved          int
	reportHostname       string
	reportDigest         string
	hostTaken            bool
	machineTaken         bool
	identityErr          error
	approveErr           error
	approved             int
	decommissionErr      error
	nodeOperationErr     error
	auditMu              sync.Mutex
}

func (s *fakeStore) SaveReport(_ context.Context, _, _ string, _ preflight.Report, hostname, digest string) error {
	s.reportSaved++
	s.reportHostname, s.reportDigest = hostname, digest
	return nil
}

func (s *fakeStore) IdentityConflicts(_ context.Context, _, _, _ string) (bool, bool, error) {
	return s.hostTaken, s.machineTaken, s.identityErr
}

func (s *fakeStore) ApproveNode(_ context.Context, actor, _, id string, _ time.Time) (registry.Approval, error) {
	s.approved++
	return registry.Approval{NodeID: id, ApprovedBy: actor}, s.approveErr
}

func (s *fakeStore) Register(_ context.Context, actor, nonce string, input registry.Input) (registry.Node, error) {
	s.registered++
	s.actor, s.nonce = actor, nonce
	return registry.Node{ID: "node-id", Input: input, State: "registered"}, s.registerErr
}

func (s *fakeStore) List(_ context.Context, after string, limit int) ([]registry.Node, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	start := 0
	for i, node := range s.nodes {
		if after != "" && node.ID == after {
			start = i + 1
			break
		}
	}
	end := min(start+limit, len(s.nodes))
	return s.nodes[start:end], nil
}

func (s *fakeStore) RecordAudit(_ context.Context, actor, action, outcome string) error {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	s.audits = append(s.audits, actor+":"+action+":"+outcome)
	return s.auditErr
}

// auditEntries returns a copy of the audit log for tests that read it while a
// background job may still be writing.
func (s *fakeStore) auditEntries() []string {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	return append([]string(nil), s.audits...)
}

func (s *fakeStore) BeginHostKeyObservation(_ context.Context, _, _, _ string) (registry.Node, error) {
	s.observed++
	return s.observeNode, s.observeErr
}

func (s *fakeStore) CompleteHostKeyObservation(_ context.Context, _, _, outcome string) error {
	s.completed = outcome
	return s.completeErr
}

func (s *fakeStore) ConfirmHostKey(_ context.Context, actor, _, id, address, fingerprint string) (registry.HostKey, error) {
	s.confirmed++
	return registry.HostKey{NodeID: id, AddressType: address, Fingerprint: fingerprint, ConfirmedBy: actor}, s.confirmErr
}

func (s *fakeStore) BeginPreflight(_ context.Context, _, _, _, _ string) (registry.Node, string, error) {
	s.preflightStarted++
	return s.preflightNode, s.preflightKey, s.preflightErr
}

func (s *fakeStore) CompletePreflight(_ context.Context, _, _, outcome string) error {
	s.preflightOutcome = outcome
	return s.preflightCompleteErr
}

func (s *fakeStore) BeginEnrollment(context.Context, string, string, string) (registry.Node, string, registry.Enrollment, error) {
	return registry.Node{}, "", registry.Enrollment{}, registry.ErrNotEnrollable
}

func (s *fakeStore) AdvanceEnrollment(context.Context, string, registry.JobState, registry.JobState, string) error {
	return nil
}

func (s *fakeStore) FinishEnrollment(context.Context, string, string, string, registry.JobState, string, string) error {
	return nil
}

func (s *fakeStore) LatestEnrollment(context.Context, string) (registry.Enrollment, error) {
	return registry.Enrollment{}, registry.ErrNoEnrollment
}

func (s *fakeStore) BeginDecommission(_ context.Context, _, _, id, _ string) (registry.Node, string, error) {
	return registry.Node{ID: id, State: "decommissioning"}, "SHA256:test", s.decommissionErr
}

func (s *fakeStore) FinishDecommission(context.Context, string, string, string, string) error {
	return nil
}

func (s *fakeStore) BeginNodeOperation(_ context.Context, _, _, id, _ string) (registry.Node, error) {
	return registry.Node{ID: id, Input: registry.Input{Name: "modurivon-2"}, State: "ready"}, s.nodeOperationErr
}

func (s *fakeStore) StartDrain(context.Context, string, string) (string, error) {
	return "0123456789abcdef0123456789abcdef", nil
}

func (s *fakeStore) FinishDrain(context.Context, string, string) error {
	return nil
}

func (s *fakeStore) LatestDrain(context.Context, string) (registry.DrainJob, error) {
	return registry.DrainJob{}, registry.ErrNoDrain
}

func (s *fakeStore) ListEnrollments(context.Context, string, int) ([]registry.Enrollment, error) {
	return []registry.Enrollment{}, nil
}

func (s *fakeStore) LatestReport(context.Context, string) (preflight.Report, error) {
	return preflight.Report{}, registry.ErrNoReport
}

type fakeResolver struct{ answers []netip.Addr }

type fakeObserver struct{}

func (fakeObserver) Observe(_ context.Context, dest target.Destination) (string, error) {
	if dest.AddrPort().Addr() != netip.MustParseAddr("192.0.2.5") {
		return "", errors.New("unexpected pinned destination")
	}
	return "SHA256:test-fingerprint", nil
}

func (r fakeResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return r.answers, nil
}

func setup(t *testing.T) (http.Handler, *fakeStore, ed25519.PrivateKey) {
	t.Helper()
	return setupWithEnrollment(t, nil)
}

func setupWithEnrollment(t *testing.T, enrollment *enrollmentRuntime) (http.Handler, *fakeStore, ed25519.PrivateKey) {
	t.Helper()
	store := &fakeStore{}
	handler, private := setupWithStore(t, store, enrollment, func(_ context.Context, _ target.Destination, _, _ string, _ ssh.AuthMethod, role, _, _ string, external bool) (preflight.Report, error) {
		return preflight.Report{Role: role, External: external, ObservedAt: time.Now()}, nil
	})
	return handler, store, private
}

func setupWithStore(t *testing.T, store Store, enrollment *enrollmentRuntime,
	runner func(context.Context, target.Destination, string, string, ssh.AuthMethod, string, string, string, bool) (preflight.Report, error)) (http.Handler, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := target.NewPolicy([]netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
		[]netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")}, []netip.Prefix{netip.MustParsePrefix("10.43.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := newHandler(store, public, policy, fakeResolver{[]netip.Addr{netip.MustParseAddr("192.0.2.5")}}, slog.New(slog.NewTextHandler(io.Discard, nil)), fakeObserver{},
		"k3s.example", "registry.example", enrollment, runner)
	if err != nil {
		t.Fatal(err)
	}
	return handler, private
}

func request(t *testing.T, key ed25519.PrivateKey, method, uri, body string, permissions ...string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, uri, strings.NewReader(body))
	req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{}}}
	token, err := nodeauth.Sign(key, "admin", permissions, method, req.URL.RequestURI(), []byte(body), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	return req
}

const validNode = `{"name":"worker","internalAddress":"192.0.2.5","sshPort":22,"role":"agent","labels":{}}`

func TestRegisterRequiresAuthorizationAndValidatedAddress(t *testing.T) {
	handler, store, key := setup(t)
	tests := []struct {
		name        string
		body        string
		permissions []string
		mutate      func(*http.Request)
		status      int
	}{
		{"success", validNode, []string{nodeauth.Manage}, nil, 201},
		{"missing TLS", validNode, []string{nodeauth.Manage}, func(r *http.Request) { r.TLS = nil }, 401},
		{"missing token", validNode, []string{nodeauth.Manage}, func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"invalid token", validNode, []string{nodeauth.Manage}, func(r *http.Request) { r.Header.Set("Authorization", "Bearer invalid") }, 401},
		{"read only", validNode, []string{nodeauth.Read}, nil, 403},
		{"wrong content type", validNode, []string{nodeauth.Manage}, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"unknown field", `{"credential":"secret"}`, []string{nodeauth.Manage}, nil, 400},
		{"trailing data", validNode + `{}`, []string{nodeauth.Manage}, nil, 400},
		{"invalid input", `{"name":"bad name"}`, []string{nodeauth.Manage}, nil, 400},
		{"loopback", strings.Replace(validNode, "192.0.2.5", "127.0.0.1", 1), []string{nodeauth.Manage}, nil, 422},
		{"external rejected", strings.Replace(validNode, `"sshPort"`, `"externalAddress":"169.254.169.254","sshPort"`, 1), []string{nodeauth.Manage}, nil, 422},
		{"DNS allowed", strings.Replace(validNode, "192.0.2.5", "node.example", 1), []string{nodeauth.Manage}, nil, 201},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := request(t, key, "POST", "/v1/nodes", tc.body, tc.permissions...)
			if tc.mutate != nil {
				tc.mutate(r)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}
	if store.registered != 2 || store.actor != "admin" || len(store.nonce) != 32 {
		t.Fatalf("unexpected store calls: %#v", store)
	}
}

func TestEnrollRequiresConfigurationAndValidInput(t *testing.T) {
	const nodeID = "0123456789abcdef0123456789abcdef"
	const valid = `{"address":"internal","user":"root","authType":"password","credential":"secret"}`
	tests := []struct {
		name       string
		enrollment *enrollmentRuntime
		body       string
		status     int
	}{
		{"disabled", nil, valid, 503},
		{"unknown field", &enrollmentRuntime{}, `{"address":"internal","user":"root","authType":"password","credential":"s","extra":1}`, 400},
		{"unknown auth type", &enrollmentRuntime{}, `{"address":"internal","user":"root","authType":"token","credential":"s"}`, 400},
		{"external address", &enrollmentRuntime{}, `{"address":"external","user":"root","authType":"password","credential":"s"}`, 422},
		{"not enrollable", &enrollmentRuntime{}, valid, 409},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, key := setupWithEnrollment(t, tc.enrollment)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+nodeID+"/enroll", tc.body, nodeauth.Manage))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}
}

func TestDecommissionRequiresConfigurationAndValidInput(t *testing.T) {
	const nodeID = "0123456789abcdef0123456789abcdef"
	tests := []struct {
		name       string
		enrollment *enrollmentRuntime
		storeErr   error
		body       string
		status     int
	}{
		{"disabled", nil, nil, `{}`, 503},
		{"unknown field", &enrollmentRuntime{}, nil, `{"extra":1}`, 400},
		{"without credential", &enrollmentRuntime{}, nil, `{"user":"root","authType":"password"}`, 400},
		{"not decommissionable", &enrollmentRuntime{}, registry.ErrNotDecommissionable, `{"user":"root","authType":"password","credential":"s"}`, 409},
		{"override without reason", &enrollmentRuntime{}, nil, `{"override":true}`, 400},
		{"reason without override", &enrollmentRuntime{}, nil, `{"overrideReason":"maintenance"}`, 400},
		{"not found", &enrollmentRuntime{}, registry.ErrNotFound, `{"user":"root","authType":"password","credential":"s"}`, 404},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, key := setupWithEnrollment(t, tc.enrollment)
			store.decommissionErr = tc.storeErr
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+nodeID+"/decommission", tc.body, nodeauth.Manage))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}
}

func TestRegisterRejectsReplayAndStorageFailures(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{registry.ErrReplay, 409}, {registry.ErrConflict, 409}, {errors.New("database down"), 503},
	} {
		handler, store, key := setup(t)
		store.registerErr = tc.err
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes", validNode, nodeauth.Manage))
		if w.Code != tc.status || len(store.audits) != 1 {
			t.Fatalf("status=%d audit=%v", w.Code, store.audits)
		}
	}
}

func TestListRequiresReadAndAuditsResults(t *testing.T) {
	handler, store, key := setup(t)
	store.nodes = []registry.Node{{ID: strings.Repeat("a", 32)}}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "GET", "/v1/nodes?limit=1", "", nodeauth.Read))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"nextCursor":"`+strings.Repeat("a", 32)+`"`) ||
		len(store.audits) != 1 || !strings.HasSuffix(store.audits[0], ":success") {
		t.Fatalf("unexpected response %d %s audit=%v", w.Code, w.Body.String(), store.audits)
	}
	for _, tc := range []struct {
		uri, body string
		perms     []string
		status    int
	}{
		{"/v1/nodes", "", []string{nodeauth.Manage}, 403},
		{"/v1/nodes", "body", []string{nodeauth.Read}, 400},
		{"/v1/nodes?limit=0", "", []string{nodeauth.Read}, 400},
		{"/v1/nodes?after=bad", "", []string{nodeauth.Read}, 400},
		{"/v1/nodes?other=x", "", []string{nodeauth.Read}, 400},
		{"/v1/nodes?limit=1&limit=2", "", []string{nodeauth.Read}, 400},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", tc.uri, tc.body, tc.perms...))
		if w.Code != tc.status {
			t.Fatalf("%s status=%d, want %d", tc.uri, w.Code, tc.status)
		}
	}
	store.listErr = errors.New("unavailable")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "GET", "/v1/nodes", "", nodeauth.Read))
	if w.Code != 503 {
		t.Fatalf("list failure status=%d", w.Code)
	}
	store.listErr, store.auditErr = nil, errors.New("audit unavailable")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "GET", "/v1/nodes", "", nodeauth.Read))
	if w.Code != 503 {
		t.Fatalf("audit failure status=%d", w.Code)
	}
}

func TestMonitoringRequiresReadAndReportsUnknownWithoutCluster(t *testing.T) {
	handler, store, key := setup(t)
	store.nodes = []registry.Node{{ID: strings.Repeat("b", 32), Input: registry.Input{Name: "agent-1"}, State: "enrolled"}}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "GET", "/v1/monitoring/nodes", "", nodeauth.Read))
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `"clusterAvailable":false`) ||
		!strings.Contains(body, `"status":"unknown"`) || !strings.Contains(body, "cluster API is not configured") ||
		len(store.audits) != 1 || !strings.HasSuffix(store.audits[0], ":success") {
		t.Fatalf("unexpected response %d %s audit=%v", w.Code, body, store.audits)
	}
	for _, tc := range []struct {
		uri, body string
		perms     []string
		status    int
	}{
		{"/v1/monitoring/nodes", "", []string{nodeauth.Manage}, 403},
		{"/v1/monitoring/nodes", "body", []string{nodeauth.Read}, 400},
		{"/v1/monitoring/nodes?x=1", "", []string{nodeauth.Read}, 400},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request(t, key, "GET", tc.uri, tc.body, tc.perms...))
		if w.Code != tc.status {
			t.Fatalf("%s status=%d, want %d", tc.uri, w.Code, tc.status)
		}
	}
	store.listErr = errors.New("unavailable")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "GET", "/v1/monitoring/nodes", "", nodeauth.Read))
	if w.Code != 503 {
		t.Fatalf("registry failure status=%d", w.Code)
	}
	store.listErr, store.auditErr = nil, errors.New("audit unavailable")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, request(t, key, "GET", "/v1/monitoring/nodes", "", nodeauth.Read))
	if w.Code != 503 {
		t.Fatalf("audit failure status=%d", w.Code)
	}
}

func TestAuthenticationFailureIsAuditedAndFailsClosed(t *testing.T) {
	handler, store, key := setup(t)
	r := request(t, key, "GET", "/v1/nodes", "", nodeauth.Read)
	r.Header.Del("Authorization")
	store.auditErr = errors.New("unavailable")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 503 {
		t.Fatalf("audit failure returned %d", w.Code)
	}
}

func TestRealMutualTLSRequiresClientCertificateAndDelegation(t *testing.T) {
	handler, _, key := setup(t)
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	clientPub, clientKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}, ca, clientPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	defer server.Close()
	noCert := server.Client()
	if response, err := noCert.Get(server.URL + "/v1/nodes"); err == nil {
		_ = response.Body.Close()
		t.Fatal("request without client certificate succeeded")
	}
	transport := noCert.Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.Certificates = []tls.Certificate{{Certificate: [][]byte{clientDER}, PrivateKey: clientKey}}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer transport.CloseIdleConnections()
	token, err := nodeauth.Sign(key, "admin", []string{nodeauth.Read}, "GET", "/v1/nodes", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), "GET", server.URL+"/v1/nodes", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authenticated request returned %d", response.StatusCode)
	}
}

func TestCordonAndUncordonReportOutcomesAndAudit(t *testing.T) {
	const nodeID = "0123456789abcdef0123456789abcdef"
	var kubeFails bool
	var lastPatch string
	kube := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		lastPatch = string(body)
		if kubeFails || r.Method != http.MethodPatch || r.URL.Path != "/api/v1/nodes/modurivon-2" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer kube.Close()
	cluster, err := enroll.NewCluster(kube.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: kube.Certificate().Raw}), "token")
	if err != nil {
		t.Fatalf("NewCluster: %v", err)
	}
	tests := []struct {
		name      string
		action    string
		storeErr  error
		noCluster bool
		failKube  bool
		status    int
		audit     string
		patch     string
	}{
		{"cordon", "cordon", nil, false, false, 200, "node.cordon:completed", `{"spec":{"unschedulable":true}}`},
		{"uncordon", "uncordon", nil, false, false, 200, "node.uncordon:completed", `{"spec":{"unschedulable":false}}`},
		{"cluster not configured", "cordon", nil, true, false, 503, "", ""},
		{"not found", "cordon", registry.ErrNotFound, false, false, 404, "node.cordon:rejected", ""},
		{"not ready", "cordon", registry.ErrNotReady, false, false, 409, "node.cordon:rejected", ""},
		{"replayed delegation", "uncordon", registry.ErrReplay, false, false, 409, "node.uncordon:rejected", ""},
		{"registry failure", "cordon", errors.New("database down"), false, false, 503, "node.cordon:failed", ""},
		{"cluster failure", "uncordon", nil, false, true, 502, "node.uncordon:failed", `{"spec":{"unschedulable":false}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &enrollmentRuntime{cluster: cluster}
			if tc.noCluster {
				runtime = nil
			}
			handler, store, key := setupWithEnrollment(t, runtime)
			store.nodeOperationErr = tc.storeErr
			kubeFails, lastPatch = tc.failKube, ""
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+nodeID+"/"+tc.action, "", nodeauth.Manage))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if tc.audit != "" && (len(store.audits) == 0 || !strings.HasSuffix(store.audits[len(store.audits)-1], ":"+tc.audit)) {
				t.Fatalf("audits %v, want last %q", store.audits, tc.audit)
			}
			if lastPatch != tc.patch && tc.patch != "" {
				t.Fatalf("patch %q, want %q", lastPatch, tc.patch)
			}
		})
	}
}

func TestDrainAcceptsReadyNodeAndRecordsOutcome(t *testing.T) {
	const nodeID = "0123456789abcdef0123456789abcdef"
	var kubeFails bool
	kube := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if kubeFails {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer kube.Close()
	cluster, err := enroll.NewCluster(kube.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: kube.Certificate().Raw}), "token")
	if err != nil {
		t.Fatalf("NewCluster: %v", err)
	}
	tests := []struct {
		name     string
		storeErr error
		failKube bool
		status   int
		audit    string
	}{
		{"drain completes", nil, false, http.StatusAccepted, "node.drain:completed"},
		{"drain fails", nil, true, http.StatusAccepted, "node.drain:failed"},
		{"not ready", registry.ErrNotReady, false, http.StatusConflict, "node.drain:rejected"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, store, key := setupWithEnrollment(t, &enrollmentRuntime{cluster: cluster})
			store.nodeOperationErr = tc.storeErr
			kubeFails = tc.failKube
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request(t, key, "POST", "/v1/nodes/"+nodeID+"/drain", "", nodeauth.Manage))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				entries := store.auditEntries()
				if len(entries) > 0 && strings.HasSuffix(entries[len(entries)-1], ":"+tc.audit) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("audits %v, want last %q", entries, tc.audit)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
