// Package appinit writes the values derived from the application name into the
// files that other tools (Docker Compose, the dev scripts, Keycloak) read.
package appinit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/moduverdan/moduverdan/internal/appname"
)

// EnvValues returns the environment variables derived from the application name.
func EnvValues(app appname.App) map[string]string {
	return map[string]string{
		"APP_NAME":             app.Name,
		"APP_DISPLAY_NAME":     `"` + app.DisplayName + `"`,
		"APP_DB_NAME":          app.DBName(),
		"COMPOSE_PROJECT_NAME": app.Name,
	}
}

// DefaultDevHost is the address a browser uses to reach the development stack.
const DefaultDevHost = "localhost"

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// ValidateHost accepts a host name or IPv4 address, nothing that could carry a port, path or JSON.
func ValidateHost(host string) error {
	if !hostPattern.MatchString(host) {
		return fmt.Errorf("%q is not a valid host name or IPv4 address (no scheme, port or path)", host)
	}
	return nil
}

// DevURLValues returns the variables that contain the address a browser uses. The services themselves
// keep talking to each other over localhost; only what the browser sees follows the host.
func DevURLValues(app appname.App, host string) map[string]string {
	return map[string]string{
		"DEV_HOST":               host,
		"OIDC_ISSUER_URL":        "http://" + host + ":8082/realms/" + app.Name,
		"OIDC_REDIRECT_URL":      "http://" + host + ":8080/auth/callback",
		"PUBLIC_ORIGIN":          "http://" + host + ":5173",
		"MODULE_FRONTEND_ORIGIN": "http://" + host + ":5174",
		"MODULE_FRONTEND_URL":    "http://" + host + ":5174/",
	}
}

// ReadEnv returns the value of a variable in an env file, or "" if it is not set.
func ReadEnv(path, name string) string {
	raw, err := os.ReadFile(path) //nolint:gosec // operator-supplied configuration path
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if key, value, found := strings.Cut(line, "="); found && key == name {
			return strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	return ""
}

// SetEnv updates the given variables in an env file in place and appends the
// ones that are missing at the top. All other lines, including comments, stay untouched.
func SetEnv(path string, values map[string]string) error {
	raw, err := os.ReadFile(path) //nolint:gosec // operator-supplied configuration path
	if err != nil {
		return fmt.Errorf("read env file: %w", err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	seen := map[string]bool{}
	for i, line := range lines {
		name, _, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		if value, managed := values[name]; managed {
			lines[i] = name + "=" + value
			seen[name] = true
		}
	}
	// Missing variables go first: later lines interpolate them (${APP_DB_NAME}),
	// and the order is fixed so repeated runs are byte-identical.
	var missing []string
	for _, name := range []string{"APP_NAME", "APP_DISPLAY_NAME", "APP_DB_NAME", "COMPOSE_PROJECT_NAME", "PLATFORM_VERSION", "DEV_HOST", "OIDC_ISSUER_URL", "OIDC_REDIRECT_URL", "PUBLIC_ORIGIN", "MODULE_FRONTEND_ORIGIN", "MODULE_FRONTEND_URL"} {
		if value, managed := values[name]; managed && !seen[name] {
			missing = append(missing, name+"="+value)
		}
	}
	lines = append(missing, lines...)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil { //nolint:gosec // operator-supplied configuration path
		return fmt.Errorf("write env file: %w", err)
	}
	return nil
}

// RenderRealm fills the Keycloak realm template for this application. The
// validated name, display name and host cannot break out of the JSON strings.
func RenderRealm(templatePath, outPath string, app appname.App, host string) error {
	if err := ValidateHost(host); err != nil {
		return err
	}
	template, err := os.ReadFile(templatePath) //nolint:gosec // repository-controlled template path
	if err != nil {
		return fmt.Errorf("read realm template: %w", err)
	}
	// The values are the same ones init writes to .env, so the realm always matches the running stack.
	urls := DevURLValues(app, host)
	rendered := strings.NewReplacer(
		"@APP_NAME@", app.Name,
		"@APP_DISPLAY_NAME@", app.DisplayName,
		"@CLIENT_SECRET@", app.Name+"-local-client-secret",
		"@OIDC_REDIRECT_URL@", urls["OIDC_REDIRECT_URL"],
		"@PUBLIC_ORIGIN@", urls["PUBLIC_ORIGIN"],
		"@MODULE_FRONTEND_ORIGIN@", urls["MODULE_FRONTEND_ORIGIN"],
	).Replace(string(template))
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil { //nolint:gosec // non-secret local import directory
		return fmt.Errorf("create realm directory: %w", err)
	}
	if err := os.WriteFile(outPath, []byte(rendered), 0o644); err != nil { //nolint:gosec // local demo realm, no real secrets
		return fmt.Errorf("write realm: %w", err)
	}
	return nil
}

// PlatformVersion reads the release this tree was cut from (scaffold.json).
func PlatformVersion(scaffoldPath string) (string, error) {
	raw, err := os.ReadFile(scaffoldPath) //nolint:gosec // repository-controlled path
	if err != nil {
		return "", fmt.Errorf("read scaffold file: %w", err)
	}
	var scaffold struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &scaffold); err != nil || scaffold.Version == "" {
		return "", fmt.Errorf("%s must contain a version", scaffoldPath)
	}
	return scaffold.Version, nil
}
