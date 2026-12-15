package enroll

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// canaryLog records each request as "METHOD path" so tests can see which calls were made.
type canaryLog struct {
	mu   sync.Mutex
	seen []string
}

func (l *canaryLog) add(entry string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = append(l.seen, entry)
}

func (l *canaryLog) has(prefix string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, entry := range l.seen {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}

// canaryAPI answers the canary calls with a healthy cluster unless override handles the request first.
func canaryAPI(t *testing.T, override func(*http.Request) (int, string, bool)) (*Cluster, *canaryLog) {
	t.Helper()
	log := &canaryLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r.Method + " " + r.URL.Path)
		status, body, ok := 0, "", false
		if override != nil {
			status, body, ok = override(r)
		}
		if !ok {
			status, body = healthyCanaryReply(r)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Cluster{base: srv.URL, token: "test", client: srv.Client()}, log
}

func healthyCanaryReply(r *http.Request) (int, string) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces":
		return http.StatusCreated, ""
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pods"):
		return http.StatusCreated, ""
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/server"):
		return http.StatusOK, `{"status":{"phase":"Running","podIP":"10.42.0.7"}}`
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/client"):
		return http.StatusOK, `{"status":{"phase":"Succeeded"}}`
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/canary-"):
		return http.StatusOK, ""
	}
	return http.StatusNotFound, ""
}

func TestRunCanaryFailuresAreReportedAndCleanedUp(t *testing.T) {
	podCreates := 0
	for _, tc := range []struct {
		name      string
		override  func(*http.Request) (int, string, bool)
		timeout   time.Duration
		wantErr   string
		wantNoDel bool // the namespace was never created, so there is nothing to delete
	}{
		{
			name: "namespace refused",
			override: func(r *http.Request) (int, string, bool) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces" {
					return http.StatusForbidden, "", true
				}
				return 0, "", false
			},
			wantErr:   "create canary namespace",
			wantNoDel: true,
		},
		{
			name: "server pod refused",
			override: func(r *http.Request) (int, string, bool) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pods") {
					return http.StatusInternalServerError, "", true
				}
				return 0, "", false
			},
			wantErr: "create canary server pod",
		},
		{
			name: "server pod failed",
			override: func(r *http.Request) (int, string, bool) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/server") {
					return http.StatusOK, `{"status":{"phase":"Failed"}}`, true
				}
				return 0, "", false
			},
			wantErr: "server pod failed",
		},
		{
			name:    "server pod never ready",
			timeout: 200 * time.Millisecond,
			override: func(r *http.Request) (int, string, bool) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/server") {
					return http.StatusOK, `{"status":{"phase":"Pending"}}`, true
				}
				return 0, "", false
			},
			wantErr: "canary pod server timed out",
		},
		{
			name: "client pod refused",
			override: func(r *http.Request) (int, string, bool) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pods") {
					podCreates++
					if podCreates == 2 {
						return http.StatusForbidden, "", true
					}
				}
				return 0, "", false
			},
			wantErr: "create canary client pod",
		},
		{
			name:    "client check never finishes",
			timeout: 200 * time.Millisecond,
			override: func(r *http.Request) (int, string, bool) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/client") {
					return http.StatusOK, `{"status":{"phase":"Running"}}`, true
				}
				return 0, "", false
			},
			wantErr: "canary pod client timed out",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			podCreates = 0
			cluster, log := canaryAPI(t, tc.override)
			ctx := context.Background()
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			err := cluster.RunCanary(ctx, "modurivon-2")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("RunCanary error = %v, want %q", err, tc.wantErr)
			}
			if tc.wantNoDel {
				if log.has("DELETE ") {
					t.Fatal("canary tried to delete a namespace it never created")
				}
				return
			}
			if !log.has("DELETE /api/v1/namespaces/canary-") {
				t.Fatal("canary namespace was not deleted after the failure")
			}
		})
	}
}
