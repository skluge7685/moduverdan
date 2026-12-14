// Package appname holds the one place where an application's name is defined.
//
// moduverdan is the scaffold; a real application is a fork or copy of it with
// its own name. The name is configured once (app.json) and everything that has
// to be unique per application is derived from it here.
package appname

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var (
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}[a-z0-9]$`)
	displayPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)
	// These would collide with names PostgreSQL or Keycloak already use.
	reserved = map[string]bool{"postgres": true, "template0": true, "template1": true, "master": true}
)

// App is an application's identity.
type App struct {
	// Name is a short lowercase slug, e.g. "acme-shop". It is used in DNS-like
	// names: compose project, Keycloak realm and client.
	Name string `json:"name"`
	// DisplayName is shown to users, e.g. "Acme Shop".
	DisplayName string `json:"displayName"`
}

// New validates and returns an application identity.
func New(name, displayName string) (App, error) {
	if !namePattern.MatchString(name) || strings.Contains(name, "--") {
		return App{}, fmt.Errorf("application name %q must be 2-32 characters of lowercase letters, digits and single hyphens, starting with a letter", name)
	}
	if reserved[name] {
		return App{}, fmt.Errorf("application name %q is reserved", name)
	}
	if !displayPattern.MatchString(displayName) {
		return App{}, fmt.Errorf("display name %q must be 1-40 characters of letters, digits, spaces, dots, underscores and hyphens", displayName)
	}
	return App{Name: name, DisplayName: displayName}, nil
}

// Load reads and validates an app.json file.
func Load(path string) (App, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // operator-supplied configuration path
	if err != nil {
		return App{}, fmt.Errorf("read application config: %w", err)
	}
	var app App
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&app); err != nil {
		return App{}, fmt.Errorf("decode application config %s: %w", path, err)
	}
	return New(app.Name, app.DisplayName)
}

// Save writes the identity as app.json.
func (a App) Save(path string) error {
	encoded, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return fmt.Errorf("encode application config: %w", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil { //nolint:gosec // committed, non-secret
		return fmt.Errorf("write application config: %w", err)
	}
	return nil
}

// Ident is the name as an identifier (hyphens become underscores). It is safe
// in database names and cookie names.
func (a App) Ident() string { return strings.ReplaceAll(a.Name, "-", "_") }

// DBName is the name of the application's PostgreSQL database.
func (a App) DBName() string { return a.Ident() }

// CookiePrefix keeps two applications on the same host (cookies ignore ports)
// from overwriting each other's sessions.
func (a App) CookiePrefix() string { return a.Ident() }
