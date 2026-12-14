package platform

import "testing"

func setValidConfig(t *testing.T) {
	t.Helper()
	for name, value := range map[string]string{
		"APP_NAME":                       "acme-shop",
		"APP_DISPLAY_NAME":               "Acme Shop",
		"DATABASE_URL":                   "postgres://platform:password@localhost/moduverdan",
		"OIDC_ISSUER_URL":                "https://identity.example/realms/moduverdan",
		"OIDC_CLIENT_ID":                 "moduverdan",
		"OIDC_CLIENT_SECRET":             "client-secret",
		"OIDC_REDIRECT_URL":              "https://gateway.example/auth/callback",
		"PUBLIC_ORIGIN":                  "https://shell.example",
		"MODULE_BACKEND_SHARED_SECRET":   "a-local-shared-secret-longer-than-thirty-two-bytes",
		"HTTP_ADDR":                      "",
		"NATS_URL":                       "",
		"MODULE_BACKEND_URL":             "",
		"MODULE_FRONTEND_ORIGIN":         "https://module.example",
		"MODULE_FRONTEND_URL":            "https://module.example/",
		"MODULE_MANIFEST_PATH":           "",
		"MODULE_SIGNATURE_PATH":          "",
		"MODULE_SCHEMA_PATH":             "",
		"MODULE_TRUSTED_PUBLIC_KEY_PATH": "/etc/platform/trust-anchor.pub",
		"SESSION_COOKIE_SECURE":          "",
	} {
		t.Setenv(name, value)
	}
}

func TestLoadConfigUsesSecureDefaultsAndAcceptsValidOverrides(t *testing.T) {
	setValidConfig(t)
	config, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.HTTPAddr != ":8080" || config.NATSURL != "nats://localhost:4222" || !config.SessionCookieSecure {
		t.Fatalf("unexpected secure defaults: %#v", config)
	}
	if config.ModuleManifestPath != "modules/reference/manifest.json" ||
		config.ModuleTrustedPublicKeyPath != "/etc/platform/trust-anchor.pub" {
		t.Fatalf("unexpected manifest defaults: %#v", config)
	}

	if config.App.Name != "acme-shop" || config.App.DisplayName != "Acme Shop" {
		t.Fatalf("application identity was not loaded: %#v", config.App)
	}

	t.Setenv("HTTP_ADDR", "127.0.0.1:8085")
	t.Setenv("SESSION_COOKIE_SECURE", "false")
	t.Setenv("MODULE_BACKEND_URL", "http://backend.example:8081")
	t.Setenv("MODULE_FRONTEND_URL", "https://module.example/app/")
	config, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.HTTPAddr != "127.0.0.1:8085" || config.SessionCookieSecure ||
		config.ModuleFrontendURL != "https://module.example/app/" {
		t.Fatalf("valid overrides were not applied: %#v", config)
	}
}

func TestLoadConfigRejectsInvalidSecuritySettings(t *testing.T) {
	for _, test := range []struct {
		name string
		set  func(*testing.T)
	}{
		{name: "invalid cookie flag", set: func(t *testing.T) { t.Setenv("SESSION_COOKIE_SECURE", "sometimes") }},
		{name: "missing issuer", set: func(t *testing.T) { t.Setenv("OIDC_ISSUER_URL", "") }},
		{name: "missing application name", set: func(t *testing.T) { t.Setenv("APP_NAME", "") }},
		{name: "invalid application name", set: func(t *testing.T) { t.Setenv("APP_NAME", "Acme Shop!") }},
		{name: "invalid display name", set: func(t *testing.T) { t.Setenv("APP_DISPLAY_NAME", `A"B`) }},
		{name: "missing trust anchor", set: func(t *testing.T) { t.Setenv("MODULE_TRUSTED_PUBLIC_KEY_PATH", "") }},
		{name: "short backend secret", set: func(t *testing.T) { t.Setenv("MODULE_BACKEND_SHARED_SECRET", "short") }},
		{name: "same shell and module origin", set: func(t *testing.T) {
			t.Setenv("MODULE_FRONTEND_ORIGIN", "https://shell.example")
			t.Setenv("MODULE_FRONTEND_URL", "https://shell.example/")
		}},
		{name: "mismatched frontend origin", set: func(t *testing.T) {
			t.Setenv("MODULE_FRONTEND_URL", "https://other.example/")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			setValidConfig(t)
			test.set(t)
			if _, err := LoadConfig(); err == nil {
				t.Fatal("invalid configuration must return an error")
			}
		})
	}
}
