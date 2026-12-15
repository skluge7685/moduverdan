package config

import (
	"strings"
	"testing"
)

func validConfig(t *testing.T) {
	t.Helper()
	for name, value := range map[string]string{
		"PLATFORM_ENV":                    "production",
		"NODE_MANAGER_DATABASE_URL":       "postgres://node_manager:password@postgres.example/nodes?sslmode=verify-full",
		"NODE_MANAGER_LISTEN":             ":8443",
		"NODE_MANAGER_HEALTH_LISTEN":      ":8081",
		"NODE_MANAGER_TLS_CERT":           "/cert",
		"NODE_MANAGER_TLS_KEY":            "/key",
		"NODE_MANAGER_CLIENT_CA":          "/ca",
		"NODE_MANAGER_GATEWAY_PUBLIC_KEY": "/gateway.pub",
		"NODE_MANAGER_ALLOWED_SSH_CIDRS":  "192.168.0.0/16,2001:db8::/32",
		"NODE_MANAGER_POD_CIDRS":          "10.42.0.0/16",
		"NODE_MANAGER_SERVICE_CIDRS":      "10.43.0.0/16",
		"NODE_MANAGER_CLUSTER_API_NAME":   "k3s.example",
	} {
		t.Setenv(name, value)
	}
}

func TestLoadRequiresExplicitSecureProductionConfiguration(t *testing.T) {
	validConfig(t)
	cfg, err := Load()
	if err != nil || !cfg.Policy.Configured() {
		t.Fatalf("valid configuration rejected: %v", err)
	}
	for _, tc := range []struct {
		name, value string
	}{
		{"PLATFORM_ENV", "other"},
		{"NODE_MANAGER_DATABASE_URL", ""},
		{"NODE_MANAGER_DATABASE_URL", "postgres://user:pass@127.0.0.1/db?sslmode=verify-full"},
		{"NODE_MANAGER_DATABASE_URL", "postgres://user:pass@localhost/db?sslmode=verify-full"},
		{"NODE_MANAGER_DATABASE_URL", "postgres://user:pass@db.example/db?sslmode=disable"},
		{"NODE_MANAGER_DATABASE_URL", "postgres://user:pass@db.example/db?sslmode=verify-full&sslmode=disable"},
		{"NODE_MANAGER_DATABASE_URL", "not-a-url"},
		{"NODE_MANAGER_LISTEN", ":0"},
		{"NODE_MANAGER_LISTEN", ":99999"},
		{"NODE_MANAGER_HEALTH_LISTEN", ""},
		{"NODE_MANAGER_TLS_CERT", ""},
		{"NODE_MANAGER_TLS_KEY", ""},
		{"NODE_MANAGER_CLIENT_CA", ""},
		{"NODE_MANAGER_GATEWAY_PUBLIC_KEY", ""},
		{"NODE_MANAGER_ALLOWED_SSH_CIDRS", ""},
		{"NODE_MANAGER_ALLOWED_SSH_CIDRS", "not-cidr"},
		{"NODE_MANAGER_POD_CIDRS", ""},
		{"NODE_MANAGER_SERVICE_CIDRS", ""},
		{"NODE_MANAGER_CLUSTER_API_NAME", "127.0.0.1"},
		{"NODE_MANAGER_CLUSTER_API_NAME", "localhost"},
	} {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			validConfig(t)
			t.Setenv(tc.name, tc.value)
			if _, err := Load(); err == nil {
				t.Fatal("invalid configuration accepted")
			} else if strings.Contains(err.Error(), "password") {
				t.Fatal("database credential leaked in error")
			}
		})
	}
}

func TestDevelopmentAcceptsLocalDatabaseButNotMissingTrust(t *testing.T) {
	validConfig(t)
	t.Setenv("PLATFORM_ENV", "development")
	t.Setenv("NODE_MANAGER_DATABASE_URL", "postgres://user:pass@127.0.0.1/db?sslmode=disable")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NODE_MANAGER_CLIENT_CA", "")
	if _, err := Load(); err == nil {
		t.Fatal("development accepted missing client trust")
	}
}
