package platform

import (
	"fmt"
	"github.com/moduverdan/moduverdan/internal/appname"
	"net/url"
	"os"
	"strconv"
)

type Config struct {
	HTTPAddr                   string
	DatabaseURL                string
	NATSURL                    string
	OIDCIssuerURL              string
	OIDCClientID               string
	OIDCClientSecret           string
	OIDCRedirectURL            string
	PublicOrigin               string
	ModuleBackendURL           string
	ModuleBackendSharedSecret  string
	ModuleFrontendOrigin       string
	ModuleFrontendURL          string
	ModuleManifestPath         string
	ModuleSignaturePath        string
	ModuleSchemaPath           string
	ModuleTrustedPublicKeyPath string
	SessionCookieSecure        bool
	App                        appname.App
}

func LoadConfig() (Config, error) {
	cookieSecure, err := boolEnv("SESSION_COOKIE_SECURE", true)
	if err != nil {
		return Config{}, err
	}

	app, err := appname.New(os.Getenv("APP_NAME"), os.Getenv("APP_DISPLAY_NAME"))
	if err != nil {
		return Config{}, fmt.Errorf("APP_NAME and APP_DISPLAY_NAME (set by scripts/init.sh): %w", err)
	}

	config := Config{
		App:                        app,
		HTTPAddr:                   env("HTTP_ADDR", ":8080"),
		DatabaseURL:                os.Getenv("DATABASE_URL"),
		NATSURL:                    env("NATS_URL", "nats://localhost:4222"),
		OIDCIssuerURL:              os.Getenv("OIDC_ISSUER_URL"),
		OIDCClientID:               os.Getenv("OIDC_CLIENT_ID"),
		OIDCClientSecret:           os.Getenv("OIDC_CLIENT_SECRET"),
		OIDCRedirectURL:            os.Getenv("OIDC_REDIRECT_URL"),
		PublicOrigin:               os.Getenv("PUBLIC_ORIGIN"),
		ModuleBackendURL:           env("MODULE_BACKEND_URL", "http://localhost:8081"),
		ModuleBackendSharedSecret:  os.Getenv("MODULE_BACKEND_SHARED_SECRET"),
		ModuleFrontendOrigin:       env("MODULE_FRONTEND_ORIGIN", "http://localhost:5174"),
		ModuleFrontendURL:          env("MODULE_FRONTEND_URL", "http://localhost:5174/"),
		ModuleManifestPath:         env("MODULE_MANIFEST_PATH", "modules/reference/manifest.json"),
		ModuleSignaturePath:        env("MODULE_SIGNATURE_PATH", "modules/reference/manifest.sig"),
		ModuleSchemaPath:           env("MODULE_SCHEMA_PATH", "docs/module-contract/manifest.schema.json"),
		ModuleTrustedPublicKeyPath: os.Getenv("MODULE_TRUSTED_PUBLIC_KEY_PATH"),
		SessionCookieSecure:        cookieSecure,
	}
	required := map[string]string{
		"DATABASE_URL":                 config.DatabaseURL,
		"OIDC_ISSUER_URL":              config.OIDCIssuerURL,
		"OIDC_CLIENT_ID":               config.OIDCClientID,
		"OIDC_CLIENT_SECRET":           config.OIDCClientSecret,
		"OIDC_REDIRECT_URL":            config.OIDCRedirectURL,
		"PUBLIC_ORIGIN":                config.PublicOrigin,
		"MODULE_BACKEND_SHARED_SECRET": config.ModuleBackendSharedSecret,
		// No trust anchor is built in: every installation creates its own (scripts/init.sh).
		"MODULE_TRUSTED_PUBLIC_KEY_PATH": config.ModuleTrustedPublicKeyPath,
	}
	for name, value := range required {
		if value == "" {
			return Config{}, fmt.Errorf("%s must be set", name)
		}
	}
	if len(config.ModuleBackendSharedSecret) < 32 {
		return Config{}, fmt.Errorf("MODULE_BACKEND_SHARED_SECRET must contain at least 32 characters")
	}
	if validSameOrigin(config.ModuleFrontendOrigin, config.PublicOrigin) {
		return Config{}, fmt.Errorf("MODULE_FRONTEND_ORIGIN must differ from PUBLIC_ORIGIN for iframe isolation")
	}
	frontendURL, err := url.Parse(config.ModuleFrontendURL)
	if err != nil || frontendURL.Scheme == "" || frontendURL.Host == "" || frontendURL.User != nil ||
		frontendURL.Scheme+"://"+frontendURL.Host != config.ModuleFrontendOrigin {
		return Config{}, fmt.Errorf("MODULE_FRONTEND_URL must use the configured MODULE_FRONTEND_ORIGIN")
	}
	return config, nil
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func boolEnv(name string, fallback bool) (bool, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean: %w", name, err)
	}
	return parsed, nil
}
