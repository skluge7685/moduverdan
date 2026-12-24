package platform

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/moduverdan/moduverdan/internal/appname"
)

// Environments. Production has no built-in addresses; development fills in the local stack.
const (
	EnvironmentProduction  = "production"
	EnvironmentDevelopment = "development"
)

type Config struct {
	Environment               string
	HTTPAddr                  string
	DatabaseURL               string
	NATSURL                   string
	// PlatformStreamReplicas is the replica count of the PLATFORM stream (1 for a single NATS server).
	PlatformStreamReplicas    int
	OIDCIssuerURL             string
	OIDCClientID              string
	OIDCClientSecret          string
	OIDCRedirectURL           string
	PublicOrigin              string
	ModuleBackendURL          string
	ModuleBackendSharedSecret string
	ModuleFrontendOrigin      string
	ModuleFrontendURL         string
	// ReferenceBundleDir holds the reference module as an unpacked bundle.
	ReferenceBundleDir         string
	ModuleSchemaPath           string
	ModuleTrustedPublicKeyPath string
	SessionCookieSecure        bool
	App                        appname.App

	PlatformVersion       string
	KubernetesVersion     string
	AllowedImagePrefixes  []string
	ImageVerification     string // "cosign" or "none"
	CosignBinary          string
	SigstoreIdentityRegex string
	SigstoreIssuer        string
	GitHubRepositories    []string
	GitHubToken           string
	GitHubAPIURL          string
	NodeManagerURL        string
	NodeManagerCA         string
	NodeManagerClientCert string
	NodeManagerClientKey  string
	NodeDelegationKey     string
}

var githubRepositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+$`)

func listEnv(name string) []string {
	var items []string
	for _, item := range strings.Split(os.Getenv(name), ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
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

	environment := env("PLATFORM_ENV", EnvironmentProduction)
	if environment != EnvironmentProduction && environment != EnvironmentDevelopment {
		return Config{}, fmt.Errorf("PLATFORM_ENV must be %s or %s", EnvironmentProduction, EnvironmentDevelopment)
	}
	// Only development may fall back to the local stack; anywhere else an address that is not
	// configured is an error, so a deployment can never quietly talk to localhost.
	local := func(name, fallback string) string {
		if environment == EnvironmentDevelopment {
			return env(name, fallback)
		}
		return os.Getenv(name)
	}

	platformStreamReplicas, err := strconv.Atoi(env("PLATFORM_STREAM_REPLICAS", "1"))
	if err != nil || platformStreamReplicas < 1 {
		return Config{}, fmt.Errorf("PLATFORM_STREAM_REPLICAS must be a positive integer")
	}

	config := Config{
		Environment:                environment,
		App:                        app,
		HTTPAddr:                   env("HTTP_ADDR", ":8080"),
		DatabaseURL:                os.Getenv("DATABASE_URL"),
		NATSURL:                    local("NATS_URL", "nats://localhost:4222"),
		PlatformStreamReplicas:     platformStreamReplicas,
		OIDCIssuerURL:              os.Getenv("OIDC_ISSUER_URL"),
		OIDCClientID:               os.Getenv("OIDC_CLIENT_ID"),
		OIDCClientSecret:           os.Getenv("OIDC_CLIENT_SECRET"),
		OIDCRedirectURL:            os.Getenv("OIDC_REDIRECT_URL"),
		PublicOrigin:               os.Getenv("PUBLIC_ORIGIN"),
		ModuleBackendURL:           local("MODULE_BACKEND_URL", "http://localhost:8081"),
		ModuleBackendSharedSecret:  os.Getenv("MODULE_BACKEND_SHARED_SECRET"),
		ModuleFrontendOrigin:       local("MODULE_FRONTEND_ORIGIN", "http://localhost:5174"),
		ModuleFrontendURL:          local("MODULE_FRONTEND_URL", "http://localhost:5174/"),
		ReferenceBundleDir:         env("MODULE_REFERENCE_BUNDLE_DIR", "modules/reference"),
		ModuleSchemaPath:           env("MODULE_SCHEMA_PATH", "docs/module-contract/manifest.schema.json"),
		ModuleTrustedPublicKeyPath: os.Getenv("MODULE_TRUSTED_PUBLIC_KEY_PATH"),
		SessionCookieSecure:        cookieSecure,
		PlatformVersion:            os.Getenv("PLATFORM_VERSION"),
		KubernetesVersion:          os.Getenv("KUBERNETES_VERSION"),
		AllowedImagePrefixes:       listEnv("MODULE_ALLOWED_IMAGE_PREFIXES"),
		ImageVerification:          env("MODULE_IMAGE_VERIFICATION", "cosign"),
		CosignBinary:               env("COSIGN_BINARY", "cosign"),
		SigstoreIdentityRegex:      os.Getenv("MODULE_SIGSTORE_IDENTITY_REGEXP"),
		SigstoreIssuer:             os.Getenv("MODULE_SIGSTORE_ISSUER"),
		GitHubRepositories:         listEnv("MODULE_GITHUB_REPOSITORIES"),
		GitHubToken:                os.Getenv("MODULE_GITHUB_TOKEN"),
		GitHubAPIURL:               env("MODULE_GITHUB_API_URL", "https://api.github.com"),
		NodeManagerURL:             os.Getenv("NODE_MANAGER_URL"),
		NodeManagerCA:              os.Getenv("NODE_MANAGER_CA"),
		NodeManagerClientCert:      os.Getenv("NODE_MANAGER_CLIENT_CERT"),
		NodeManagerClientKey:       os.Getenv("NODE_MANAGER_CLIENT_KEY"),
		NodeDelegationKey:          os.Getenv("NODE_MANAGER_DELEGATION_KEY"),
	}
	required := map[string]string{
		"DATABASE_URL":                 config.DatabaseURL,
		"NATS_URL":                     config.NATSURL,
		"MODULE_BACKEND_URL":           config.ModuleBackendURL,
		"MODULE_FRONTEND_ORIGIN":       config.ModuleFrontendOrigin,
		"MODULE_FRONTEND_URL":          config.ModuleFrontendURL,
		"OIDC_ISSUER_URL":              config.OIDCIssuerURL,
		"OIDC_CLIENT_ID":               config.OIDCClientID,
		"OIDC_CLIENT_SECRET":           config.OIDCClientSecret,
		"OIDC_REDIRECT_URL":            config.OIDCRedirectURL,
		"PUBLIC_ORIGIN":                config.PublicOrigin,
		"MODULE_BACKEND_SHARED_SECRET": config.ModuleBackendSharedSecret,
		"PLATFORM_VERSION":             config.PlatformVersion,
	}
	for name, value := range required {
		if value == "" {
			return Config{}, fmt.Errorf("%s must be set", name)
		}
	}
	if err := config.validateModuleTrust(); err != nil {
		return Config{}, err
	}
	if err := config.validateNodeManager(); err != nil {
		return Config{}, err
	}
	if environment == EnvironmentProduction {
		if err := config.validateAddresses(); err != nil {
			return Config{}, err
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

func (c Config) validateNodeManager() error {
	values := []string{c.NodeManagerURL, c.NodeManagerCA, c.NodeManagerClientCert, c.NodeManagerClientKey, c.NodeDelegationKey}
	set := 0
	for _, value := range values {
		if value != "" {
			set++
		}
	}
	if set == 0 {
		return nil
	}
	if set != len(values) {
		return fmt.Errorf("node-manager URL, CA, client certificate, client key and delegation key must be configured together")
	}
	target, err := url.Parse(c.NodeManagerURL)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil ||
		(target.Path != "" && target.Path != "/") || target.RawQuery != "" || target.Fragment != "" {
		return fmt.Errorf("NODE_MANAGER_URL must be an HTTPS origin without credentials")
	}
	if c.Environment == EnvironmentProduction {
		if err := checkNamedHost(target.Hostname()); err != nil {
			return fmt.Errorf("NODE_MANAGER_URL: %w", err)
		}
		origin, err := url.Parse(c.PublicOrigin)
		if err != nil || origin.Scheme != "https" || origin.Hostname() == "" {
			return fmt.Errorf("PUBLIC_ORIGIN must use HTTPS when node-manager is enabled")
		}
	}
	return nil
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

// validateAddresses keeps production free of addresses that only work on one machine: services are
// reached by name (Kubernetes Service DNS or the public domain), never by loopback or a fixed IP.
// The GitHub API address is excluded: it names an external service, not a platform component.
func (c Config) validateAddresses() error {
	for name, value := range map[string]string{
		"DATABASE_URL":           c.DatabaseURL,
		"NATS_URL":               c.NATSURL,
		"OIDC_ISSUER_URL":        c.OIDCIssuerURL,
		"OIDC_REDIRECT_URL":      c.OIDCRedirectURL,
		"PUBLIC_ORIGIN":          c.PublicOrigin,
		"MODULE_BACKEND_URL":     c.ModuleBackendURL,
		"MODULE_FRONTEND_ORIGIN": c.ModuleFrontendOrigin,
		"MODULE_FRONTEND_URL":    c.ModuleFrontendURL,
	} {
		// A NATS client may be given several servers.
		for _, address := range strings.Split(value, ",") {
			parsed, err := url.Parse(strings.TrimSpace(address))
			if err != nil || parsed.Hostname() == "" {
				return fmt.Errorf("%s must be a URL with a host name", name)
			}
			if err := checkNamedHost(parsed.Hostname()); err != nil {
				return fmt.Errorf("%s: %w (PLATFORM_ENV=development allows local addresses)", name, err)
			}
		}
	}
	return nil
}

func checkNamedHost(host string) error {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("%q is a loopback name; use the service or public domain name", host)
	}
	if net.ParseIP(host) != nil {
		return fmt.Errorf("%q is an IP address; use a DNS name so the address can move with the node", host)
	}
	return nil
}

// validateModuleTrust makes sure modules can only be installed against an
// explicit trust decision. Nothing is trusted by default.
func (c Config) validateModuleTrust() error {
	if len(c.AllowedImagePrefixes) == 0 {
		return fmt.Errorf("MODULE_ALLOWED_IMAGE_PREFIXES must list the registries modules may use, e.g. ghcr.io/your-org/")
	}
	sigstore := c.SigstoreIdentityRegex != "" || c.SigstoreIssuer != ""
	if sigstore && (c.SigstoreIdentityRegex == "" || c.SigstoreIssuer == "") {
		return fmt.Errorf("MODULE_SIGSTORE_IDENTITY_REGEXP and MODULE_SIGSTORE_ISSUER must be set together")
	}
	switch c.ImageVerification {
	case "cosign":
		if !sigstore {
			return fmt.Errorf("MODULE_IMAGE_VERIFICATION=cosign needs MODULE_SIGSTORE_IDENTITY_REGEXP and MODULE_SIGSTORE_ISSUER; use MODULE_IMAGE_VERIFICATION=none only for local development")
		}
	case "none":
	default:
		return fmt.Errorf("MODULE_IMAGE_VERIFICATION must be cosign or none")
	}
	// No trust anchor is built in: every installation creates its own (scripts/init.sh) or trusts a Sigstore identity.
	if c.ModuleTrustedPublicKeyPath == "" && !sigstore {
		return fmt.Errorf("set MODULE_TRUSTED_PUBLIC_KEY_PATH and/or MODULE_SIGSTORE_IDENTITY_REGEXP: no module publisher is trusted by default")
	}
	for _, repository := range c.GitHubRepositories {
		if !githubRepositoryPattern.MatchString(repository) {
			return fmt.Errorf("MODULE_GITHUB_REPOSITORIES entry %q must look like owner/repository", repository)
		}
	}
	api, err := url.Parse(c.GitHubAPIURL)
	if err != nil || api.Host == "" || api.User != nil || (api.Scheme != "https" && api.Scheme != "http") {
		return fmt.Errorf("MODULE_GITHUB_API_URL must be an absolute http(s) URL")
	}
	return nil
}
