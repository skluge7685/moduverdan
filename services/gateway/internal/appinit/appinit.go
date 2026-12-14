// Package appinit writes the values derived from the application name into the
// files that other tools (Docker Compose, the dev scripts, Keycloak) read.
package appinit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	for _, name := range []string{"APP_NAME", "APP_DISPLAY_NAME", "APP_DB_NAME", "COMPOSE_PROJECT_NAME", "PLATFORM_VERSION"} {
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
// validated name and display name cannot break out of the JSON strings.
func RenderRealm(templatePath, outPath string, app appname.App) error {
	template, err := os.ReadFile(templatePath) //nolint:gosec // repository-controlled template path
	if err != nil {
		return fmt.Errorf("read realm template: %w", err)
	}
	rendered := strings.NewReplacer("@APP_NAME@", app.Name, "@APP_DISPLAY_NAME@", app.DisplayName).Replace(string(template))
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
