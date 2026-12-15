package platform

import "testing"

func setValidConfig(t *testing.T) {
	t.Helper()
	for name, value := range map[string]string{
		"APP_NAME":                        "acme-shop",
		"APP_DISPLAY_NAME":                "Acme Shop",
		"DATABASE_URL":                    "postgres://platform:password@postgres-rw.platform.svc/moduverdan",
		"OIDC_ISSUER_URL":                 "https://identity.example/realms/moduverdan",
		"OIDC_CLIENT_ID":                  "moduverdan",
		"OIDC_CLIENT_SECRET":              "client-secret",
		"OIDC_REDIRECT_URL":               "https://gateway.example/auth/callback",
		"PUBLIC_ORIGIN":                   "https://shell.example",
		"MODULE_BACKEND_SHARED_SECRET":    "a-local-shared-secret-longer-than-thirty-two-bytes",
		"HTTP_ADDR":                       "",
		"PLATFORM_ENV":                    "",
		"NATS_URL":                        "nats://nats.platform.svc:4222",
		"MODULE_BACKEND_URL":              "http://reference-backend.modules.svc:8081",
		"MODULE_FRONTEND_ORIGIN":          "https://module.example",
		"MODULE_FRONTEND_URL":             "https://module.example/",
		"MODULE_REFERENCE_BUNDLE_DIR":     "",
		"MODULE_SCHEMA_PATH":              "",
		"MODULE_TRUSTED_PUBLIC_KEY_PATH":  "/etc/platform/trust-anchor.pub",
		"SESSION_COOKIE_SECURE":           "",
		"PLATFORM_VERSION":                "0.1.0",
		"MODULE_ALLOWED_IMAGE_PREFIXES":   "ghcr.io/acme/, ghcr.io/other/",
		"MODULE_IMAGE_VERIFICATION":       "",
		"COSIGN_BINARY":                   "",
		"MODULE_SIGSTORE_IDENTITY_REGEXP": "^https://github.com/acme/.*$",
		"MODULE_SIGSTORE_ISSUER":          "https://token.actions.githubusercontent.com",
		"MODULE_GITHUB_REPOSITORIES":      "acme/modules",
		"MODULE_GITHUB_TOKEN":             "",
		"MODULE_GITHUB_API_URL":           "",
		"NODE_MANAGER_URL":                "",
		"NODE_MANAGER_CA":                 "",
		"NODE_MANAGER_CLIENT_CERT":        "",
		"NODE_MANAGER_CLIENT_KEY":         "",
		"NODE_MANAGER_DELEGATION_KEY":     "",
	} {
		t.Setenv(name, value)
	}
}

func TestNodeManagerRequiresCompleteSecureConfiguration(t *testing.T) {
	setValidConfig(t)
	t.Setenv("NODE_MANAGER_URL", "https://node-manager.platform.svc:8443")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("partial node-manager configuration accepted")
	}
	for name, value := range map[string]string{
		"NODE_MANAGER_CA": "/ca", "NODE_MANAGER_CLIENT_CERT": "/cert",
		"NODE_MANAGER_CLIENT_KEY": "/key", "NODE_MANAGER_DELEGATION_KEY": "/delegation",
	} {
		t.Setenv(name, value)
	}
	if _, err := LoadConfig(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PUBLIC_ORIGIN", "http://shell.example")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("node-manager accepted a plain HTTP public origin")
	}
	t.Setenv("PUBLIC_ORIGIN", "https://shell.example")
	for _, invalid := range []string{"http://node-manager.platform.svc", "https://127.0.0.1", "https://localhost",
		"https://user:pass@node-manager.platform.svc", "https://node-manager.platform.svc/path", "https://node-manager.platform.svc?x=y"} {
		t.Setenv("NODE_MANAGER_URL", invalid)
		if _, err := LoadConfig(); err == nil {
			t.Fatalf("unsafe node-manager URL accepted: %s", invalid)
		}
	}
}

func TestLoadConfigUsesSecureDefaultsAndAcceptsValidOverrides(t *testing.T) {
	setValidConfig(t)
	config, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.HTTPAddr != ":8080" || config.Environment != EnvironmentProduction || !config.SessionCookieSecure {
		t.Fatalf("unexpected secure defaults: %#v", config)
	}
	if config.ReferenceBundleDir != "modules/reference" || config.ImageVerification != "cosign" || config.CosignBinary != "cosign" ||
		config.GitHubAPIURL != "https://api.github.com" || len(config.AllowedImagePrefixes) != 2 || config.AllowedImagePrefixes[1] != "ghcr.io/other/" ||
		config.ModuleTrustedPublicKeyPath != "/etc/platform/trust-anchor.pub" {
		t.Fatalf("unexpected manifest defaults: %#v", config)
	}

	if config.App.Name != "acme-shop" || config.App.DisplayName != "Acme Shop" {
		t.Fatalf("application identity was not loaded: %#v", config.App)
	}

	t.Setenv("HTTP_ADDR", "127.0.0.1:8085")
	t.Setenv("SESSION_COOKIE_SECURE", "false")
	t.Setenv("MODULE_BACKEND_URL", "http://backend.example:8081")
	t.Setenv("NATS_URL", "nats://nats-0.platform.svc:4222, nats://nats-1.platform.svc:4222")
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
		{name: "no module trust at all", set: func(t *testing.T) {
			t.Setenv("MODULE_TRUSTED_PUBLIC_KEY_PATH", "")
			t.Setenv("MODULE_SIGSTORE_IDENTITY_REGEXP", "")
			t.Setenv("MODULE_SIGSTORE_ISSUER", "")
			t.Setenv("MODULE_IMAGE_VERIFICATION", "none")
		}},
		{name: "cosign verification without an identity", set: func(t *testing.T) {
			t.Setenv("MODULE_SIGSTORE_IDENTITY_REGEXP", "")
			t.Setenv("MODULE_SIGSTORE_ISSUER", "")
		}},
		{name: "half a sigstore identity", set: func(t *testing.T) { t.Setenv("MODULE_SIGSTORE_ISSUER", "") }},
		{name: "unknown verification mode", set: func(t *testing.T) { t.Setenv("MODULE_IMAGE_VERIFICATION", "trust-me") }},
		{name: "no allowed image registry", set: func(t *testing.T) { t.Setenv("MODULE_ALLOWED_IMAGE_PREFIXES", " , ") }},
		{name: "missing platform version", set: func(t *testing.T) { t.Setenv("PLATFORM_VERSION", "") }},
		{name: "malformed GitHub repository", set: func(t *testing.T) { t.Setenv("MODULE_GITHUB_REPOSITORIES", "acme/modules, not a repo") }},
		{name: "GitHub API with credentials", set: func(t *testing.T) { t.Setenv("MODULE_GITHUB_API_URL", "https://user:pw@api.example") }},
		{name: "GitHub API not http", set: func(t *testing.T) { t.Setenv("MODULE_GITHUB_API_URL", "ftp://api.example") }},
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

func TestProductionRefusesAddressesThatOnlyWorkOnOneMachine(t *testing.T) {
	for name, set := range map[string]func(*testing.T){
		"NATS not configured":      func(t *testing.T) { t.Setenv("NATS_URL", "") },
		"module backend not set":   func(t *testing.T) { t.Setenv("MODULE_BACKEND_URL", "") },
		"module frontend not set":  func(t *testing.T) { t.Setenv("MODULE_FRONTEND_ORIGIN", ""); t.Setenv("MODULE_FRONTEND_URL", "") },
		"localhost database":       func(t *testing.T) { t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db") },
		"loopback NATS":            func(t *testing.T) { t.Setenv("NATS_URL", "nats://127.0.0.1:4222") },
		"IP in a NATS server list": func(t *testing.T) { t.Setenv("NATS_URL", "nats://nats.platform.svc:4222,nats://10.0.0.5:4222") },
		"IP as public origin":      func(t *testing.T) { t.Setenv("PUBLIC_ORIGIN", "http://192.168.40.128:5173") },
		"localhost issuer":         func(t *testing.T) { t.Setenv("OIDC_ISSUER_URL", "http://localhost:8082/realms/x") },
		"IPv6 loopback backend":    func(t *testing.T) { t.Setenv("MODULE_BACKEND_URL", "http://[::1]:8081") },
		"subdomain of localhost":   func(t *testing.T) { t.Setenv("OIDC_REDIRECT_URL", "http://shell.localhost/auth/callback") },
		"address without host":     func(t *testing.T) { t.Setenv("NATS_URL", "nats://") },
		"unknown environment":      func(t *testing.T) { t.Setenv("PLATFORM_ENV", "staging") },
	} {
		t.Run(name, func(t *testing.T) {
			setValidConfig(t)
			set(t)
			if _, err := LoadConfig(); err == nil {
				t.Fatal("production must refuse this configuration")
			}
		})
	}
}

func TestDevelopmentFillsInTheLocalStackAndAllowsLocalAddresses(t *testing.T) {
	setValidConfig(t)
	t.Setenv("PLATFORM_ENV", "development")
	t.Setenv("NATS_URL", "")
	t.Setenv("MODULE_BACKEND_URL", "")
	t.Setenv("MODULE_FRONTEND_ORIGIN", "")
	t.Setenv("MODULE_FRONTEND_URL", "")
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
	t.Setenv("PUBLIC_ORIGIN", "http://192.168.40.128:5173")
	config, err := LoadConfig()
	if err != nil {
		t.Fatalf("development must load with local addresses: %v", err)
	}
	if config.NATSURL != "nats://localhost:4222" || config.ModuleBackendURL != "http://localhost:8081" ||
		config.ModuleFrontendURL != "http://localhost:5174/" || config.Environment != EnvironmentDevelopment {
		t.Fatalf("local defaults missing: %#v", config)
	}
}

func TestLoadConfigAllowsSigningWithoutSigstoreAndUnverifiedImagesOnlyWhenExplicit(t *testing.T) {
	setValidConfig(t)
	t.Setenv("MODULE_SIGSTORE_IDENTITY_REGEXP", "")
	t.Setenv("MODULE_SIGSTORE_ISSUER", "")
	t.Setenv("MODULE_IMAGE_VERIFICATION", "none")
	t.Setenv("MODULE_GITHUB_REPOSITORIES", "")
	config, err := LoadConfig()
	if err != nil {
		t.Fatalf("a development setup with only a trust anchor must load: %v", err)
	}
	if config.ImageVerification != "none" || len(config.GitHubRepositories) != 0 {
		t.Fatalf("%#v", config)
	}
	if NewGitHubSource(config) != nil {
		t.Fatal("GitHub installation must stay disabled until a repository is allowed")
	}
}
