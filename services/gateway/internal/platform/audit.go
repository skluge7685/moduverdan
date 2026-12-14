package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Audit outcomes. They are stored as-is and constrained by the database.
const (
	AuditSuccess  = "success"
	AuditDenied   = "denied"
	AuditRejected = "rejected"
	AuditFailed   = "failed"
	AuditError    = "error"
)

type AuditEntry struct {
	Actor      string
	Action     string
	Target     string
	Outcome    string
	RemoteAddr string
	Details    map[string]any
}

type AuditRecord struct {
	ID         int64          `json:"id"`
	OccurredAt time.Time      `json:"occurredAt"`
	Actor      string         `json:"actor"`
	Action     string         `json:"action"`
	Target     string         `json:"target"`
	Outcome    string         `json:"outcome"`
	RemoteAddr string         `json:"remoteAddr"`
	Details    map[string]any `json:"details"`
}

type Auditor interface {
	RecordAudit(context.Context, AuditEntry) error
	RecentAudit(context.Context, int) ([]AuditRecord, error)
}

const auditWriteTimeout = 5 * time.Second

// recordAudit never fails the request: the action already happened or was
// refused, so a broken audit store is reported loudly instead.
func recordAudit(ctx context.Context, auditor Auditor, logger *slog.Logger, entry AuditEntry) {
	if auditor == nil {
		return
	}
	// A client that disconnects must not drop the audit record.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditWriteTimeout)
	defer cancel()
	if err := auditor.RecordAudit(writeCtx, entry); err != nil {
		logger.Error("write audit record", "action", entry.Action, "outcome", entry.Outcome, "error", err)
	}
}

type auditDetailsKey struct{}

type auditDetails struct {
	mu     sync.Mutex
	values map[string]any
}

// setAuditDetail attaches a non-sensitive fact to the audit record of the
// current request. It is a no-op outside an audited route.
func setAuditDetail(ctx context.Context, key string, value any) {
	details, ok := ctx.Value(auditDetailsKey{}).(*auditDetails)
	if !ok {
		return
	}
	details.mu.Lock()
	defer details.mu.Unlock()
	details.values[key] = value
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(data)
}

// Unwrap lets http.ResponseController reach Flush for streaming proxies.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func outcomeForStatus(status int) string {
	switch {
	case status >= 500:
		return AuditError
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return AuditDenied
	case status >= 400:
		return AuditRejected
	default:
		return AuditSuccess
	}
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// audited records every request that reaches it, including the ones the
// wrapped authorization checks refuse. It must be placed after RequireUser
// so that the actor is known, and outside the checks it should observe.
func (s *APIServer) audited(action string, next http.Handler) http.Handler {
	if s.audit == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		details := &auditDetails{values: map[string]any{}}
		recorder := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r.WithContext(context.WithValue(r.Context(), auditDetailsKey{}, details)))
		if recorder.status == 0 {
			recorder.status = http.StatusOK
		}

		actor := ""
		if user, ok := UserFromContext(r.Context()); ok {
			actor = user.Subject
		}
		details.mu.Lock()
		values := map[string]any{"method": r.Method, "path": r.URL.Path, "status": recorder.status}
		for key, value := range details.values {
			values[key] = value
		}
		details.mu.Unlock()
		recordAudit(r.Context(), s.audit, s.logger, AuditEntry{
			Actor:      actor,
			Action:     action,
			Outcome:    outcomeForStatus(recorder.status),
			RemoteAddr: remoteHost(r),
			Details:    values,
		})
	})
}

func (s *APIServer) listAudit(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			http.Error(w, "limit must be between 1 and 200", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	records, err := s.audit.RecentAudit(r.Context(), limit)
	if err != nil {
		s.logger.Error("read audit log", "error", err)
		http.Error(w, "audit log unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": records})
}

func (s *Store) RecordAudit(ctx context.Context, entry AuditEntry) error {
	details := entry.Details
	if details == nil {
		details = map[string]any{}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode audit details: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO platform.audit_log (actor, action, target, outcome, remote_addr, details)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, entry.Actor, entry.Action, entry.Target, entry.Outcome, entry.RemoteAddr, encoded); err != nil {
		return fmt.Errorf("persist audit record: %w", err)
	}
	return nil
}

func (s *Store) RecentAudit(ctx context.Context, limit int) ([]AuditRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, occurred_at, actor, action, target, outcome, remote_addr, details
		FROM platform.audit_log
		ORDER BY id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("query audit log: %w", err)
	}
	defer rows.Close()

	records := make([]AuditRecord, 0, limit)
	for rows.Next() {
		var record AuditRecord
		var details []byte
		if err := rows.Scan(&record.ID, &record.OccurredAt, &record.Actor, &record.Action, &record.Target, &record.Outcome, &record.RemoteAddr, &details); err != nil {
			return nil, fmt.Errorf("scan audit record: %w", err)
		}
		if err := json.Unmarshal(details, &record.Details); err != nil {
			return nil, fmt.Errorf("decode audit details: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit log: %w", err)
	}
	return records, nil
}
