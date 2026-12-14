package appname

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewValidatesNamesAndDisplayNames(t *testing.T) {
	for _, valid := range [][2]string{{"acme", "Acme"}, {"acme-shop", "Acme Shop 2.0"}, {"ab", "A"}, {"a1-b2", "x_y-z"}} {
		if _, err := New(valid[0], valid[1]); err != nil {
			t.Errorf("%v must be accepted: %v", valid, err)
		}
	}
	for name, input := range map[string][2]string{
		"empty":             {"", "Acme"},
		"single character":  {"a", "Acme"},
		"uppercase":         {"Acme", "Acme"},
		"leading digit":     {"1acme", "Acme"},
		"leading hyphen":    {"-acme", "Acme"},
		"trailing hyphen":   {"acme-", "Acme"},
		"double hyphen":     {"ac--me", "Acme"},
		"underscore":        {"ac_me", "Acme"},
		"too long":          {strings.Repeat("a", 33), "Acme"},
		"reserved database": {"postgres", "Acme"},
		"reserved realm":    {"master", "Acme"},
		"empty display":     {"acme", ""},
		"quote in display":  {"acme", `Ac"me`},
		"sed delimiter":     {"acme", "Ac|me"},
		"slash in display":  {"acme", "Ac/me"},
		"newline":           {"acme", "Ac\nme"},
		"display too long":  {"acme", strings.Repeat("A", 41)},
	} {
		if _, err := New(input[0], input[1]); err == nil {
			t.Errorf("%s must be rejected: %v", name, input)
		}
	}
}

func TestDerivedNamesAreSafeIdentifiers(t *testing.T) {
	app, err := New("acme-shop", "Acme Shop")
	if err != nil {
		t.Fatal(err)
	}
	if app.Ident() != "acme_shop" || app.DBName() != "acme_shop" || app.CookiePrefix() != "acme_shop" {
		t.Fatalf("derived names: %q %q %q", app.Ident(), app.DBName(), app.CookiePrefix())
	}
}

func TestLoadAndSaveRoundTripAndRejectBadFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.json")
	app, _ := New("acme", "Acme")
	if err := app.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || loaded != app {
		t.Fatalf("loaded=%v error=%v", loaded, err)
	}

	for name, content := range map[string]string{
		"invalid JSON":  `{`,
		"unknown field": `{"name":"acme","displayName":"Acme","extra":1}`,
		"bad name":      `{"name":"Acme","displayName":"Acme"}`,
	} {
		bad := filepath.Join(dir, "bad.json")
		if err := os.WriteFile(bad, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(bad); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
	if _, err := Load(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("a missing file must be reported")
	}
	if err := app.Save(filepath.Join(dir, "no", "such", "dir.json")); err == nil {
		t.Error("an unwritable path must be reported")
	}
}
