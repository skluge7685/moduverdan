package platform

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

type memoryAuditor struct {
	mu        sync.Mutex
	list      []AuditEntry
	recordErr error
	readErr   error
}

func (a *memoryAuditor) RecordAudit(_ context.Context, entry AuditEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recordErr != nil {
		return a.recordErr
	}
	a.list = append(a.list, entry)
	return nil
}

func (a *memoryAuditor) RecentAudit(_ context.Context, limit int) ([]AuditRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.readErr != nil {
		return nil, a.readErr
	}
	records := []AuditRecord{}
	for i, entry := range slices.Backward(a.list) {
		if len(records) == limit {
			break
		}
		records = append(records, AuditRecord{ID: int64(i + 1), Actor: entry.Actor, Action: entry.Action, Outcome: entry.Outcome, Details: entry.Details})
	}
	return records, nil
}

func (a *memoryAuditor) entries() []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.list)
}

func TestAdminActionsAreAuditedWithoutSecrets(t *testing.T) {
	auditor := &memoryAuditor{}
	admin := User{Subject: "admin-1", Roles: []string{"platform-admin"}}
	handler := newTestAPIServerWithAudit(t, &memoryPlatformStore{}, admin, func() bool { return true }, auditor)

	request := apiRequest(http.MethodGet, "/api/admin/modules/reference/preview", "", true)
	request.RemoteAddr = "203.0.113.7:4711"
	handler.ServeHTTP(httptest.NewRecorder(), request)

	install := apiRequest(http.MethodPost, "/api/admin/modules/reference/install", `{"approvedPermissions":["reference.read"]}`, true)
	install.Header.Set("Origin", "https://shell.example")
	install.AddCookie(&http.Cookie{Name: "other", Value: "must-not-be-logged"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, install)
	if response.Code != http.StatusCreated {
		t.Fatalf("install status = %d", response.Code)
	}

	entries := auditor.entries()
	if len(entries) != 2 {
		t.Fatalf("audit entries = %#v", entries)
	}
	if entries[0].Action != "module.preview" || entries[0].Outcome != AuditSuccess || entries[0].Actor != "admin-1" || entries[0].RemoteAddr != "203.0.113.7" {
		t.Fatalf("unexpected preview record: %#v", entries[0])
	}
	got := entries[1]
	if got.Action != "module.install" || got.Outcome != AuditSuccess || got.Details["module"] != "reference" || got.Details["version"] == nil {
		t.Fatalf("unexpected install record: %#v", got)
	}
	if granted, _ := got.Details["grantedPermissions"].([]string); !slices.Equal(granted, []string{"reference.read"}) {
		t.Fatalf("granted permissions must be recorded: %#v", got.Details)
	}
	for _, value := range got.Details {
		if text, ok := value.(string); ok && strings.Contains(text, "must-not-be-logged") {
			t.Fatal("cookies must never end up in the audit trail")
		}
	}
}

func TestDeniedAndRejectedRequestsAreAudited(t *testing.T) {
	auditor := &memoryAuditor{}
	store := &memoryPlatformStore{}
	reader := User{Subject: "reader-1", Roles: []string{"reference.read"}}
	handler := newTestAPIServerWithAudit(t, store, reader, func() bool { return true }, auditor)

	install := apiRequest(http.MethodPost, "/api/admin/modules/reference/install", `{"approvedPermissions":["reference.read"]}`, true)
	install.Header.Set("Origin", "https://shell.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, install)
	if response.Code != http.StatusForbidden || store.installs != 0 {
		t.Fatalf("reader install status=%d installs=%d", response.Code, store.installs)
	}
	entries := auditor.entries()
	if len(entries) != 1 || entries[0].Outcome != AuditDenied || entries[0].Actor != "reader-1" || entries[0].Action != "module.install" {
		t.Fatalf("a denied admin action must be audited with its actor: %#v", entries)
	}

	write := apiRequest(http.MethodPost, "/api/reference/messages", `{"body":"x"}`, true)
	write.Header.Set("Origin", "https://module.example")
	handler.ServeHTTP(httptest.NewRecorder(), write)
	entries = auditor.entries()
	if len(entries) != 2 || entries[1].Action != "module.reference.write" || entries[1].Outcome != AuditDenied {
		t.Fatalf("a denied module write must be audited: %#v", entries)
	}

	// Unauthenticated requests have no actor and are rejected before auditing.
	anonymous := newTestAPIServerWithAudit(t, store, reader, func() bool { return true }, auditor)
	handler = anonymous
	request := apiRequest(http.MethodGet, "/api/admin/modules/reference/preview", "", false)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || len(auditor.entries()) != 2 {
		t.Fatalf("anonymous status=%d entries=%d", response.Code, len(auditor.entries()))
	}
}

func TestAuditFailuresDoNotBreakTheAuditedAction(t *testing.T) {
	auditor := &memoryAuditor{recordErr: errors.New("audit store down")}
	admin := User{Subject: "admin-1", Roles: []string{"platform-admin"}}
	handler := newTestAPIServerWithAudit(t, &memoryPlatformStore{}, admin, func() bool { return true }, auditor)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, apiRequest(http.MethodGet, "/api/admin/modules/reference/preview", "", true))
	if response.Code != http.StatusOK {
		t.Fatalf("an unavailable audit store must not block the action, status = %d", response.Code)
	}
}

func TestAuditLogEndpointIsAdminOnlyAndValidatesInput(t *testing.T) {
	auditor := &memoryAuditor{}
	_ = auditor.RecordAudit(context.Background(), AuditEntry{Actor: "a", Action: "x", Outcome: AuditSuccess})

	reader := newTestAPIServerWithAudit(t, &memoryPlatformStore{}, User{Subject: "r"}, func() bool { return true }, auditor)
	response := httptest.NewRecorder()
	reader.ServeHTTP(response, apiRequest(http.MethodGet, "/api/admin/audit", "", true))
	if response.Code != http.StatusForbidden {
		t.Fatalf("a non-admin must not read the audit log, status = %d", response.Code)
	}

	admin := newTestAPIServerWithAudit(t, &memoryPlatformStore{}, User{Subject: "admin", Roles: []string{"admin"}}, func() bool { return true }, auditor)
	for _, test := range []struct {
		query string
		want  int
	}{{"", http.StatusOK}, {"?limit=1", http.StatusOK}, {"?limit=0", http.StatusBadRequest}, {"?limit=201", http.StatusBadRequest}, {"?limit=abc", http.StatusBadRequest}} {
		response = httptest.NewRecorder()
		admin.ServeHTTP(response, apiRequest(http.MethodGet, "/api/admin/audit"+test.query, "", true))
		if response.Code != test.want {
			t.Errorf("limit %q status = %d, want %d", test.query, response.Code, test.want)
		}
	}

	auditor.readErr = errors.New("unavailable")
	response = httptest.NewRecorder()
	admin.ServeHTTP(response, apiRequest(http.MethodGet, "/api/admin/audit", "", true))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("audit read failure status = %d", response.Code)
	}
}

func TestOutcomeForStatus(t *testing.T) {
	for status, want := range map[int]string{
		200: AuditSuccess, 201: AuditSuccess, 400: AuditRejected, 409: AuditRejected,
		401: AuditDenied, 403: AuditDenied, 500: AuditError, 503: AuditError,
	} {
		if got := outcomeForStatus(status); got != want {
			t.Errorf("status %d outcome = %q, want %q", status, got, want)
		}
	}
}

func TestStatusRecorderKeepsFirstStatusAndExposesWriter(t *testing.T) {
	inner := httptest.NewRecorder()
	recorder := &statusRecorder{ResponseWriter: inner}
	recorder.WriteHeader(http.StatusTeapot)
	recorder.WriteHeader(http.StatusOK)
	if recorder.status != http.StatusTeapot || recorder.Unwrap() != http.ResponseWriter(inner) {
		t.Fatalf("status=%d", recorder.status)
	}
	implicit := &statusRecorder{ResponseWriter: httptest.NewRecorder()}
	_, _ = implicit.Write([]byte("x"))
	if implicit.status != http.StatusOK {
		t.Fatalf("implicit status = %d", implicit.status)
	}
	if remoteHost(&http.Request{RemoteAddr: "no-port"}) != "no-port" {
		t.Fatal("an address without a port must be returned as-is")
	}
	setAuditDetail(context.Background(), "ignored", "outside an audited route")
}
