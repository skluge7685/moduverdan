package appinit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moduverdan/moduverdan/internal/appname"
)

func TestSetEnvUpdatesInPlaceAppendsMissingAndIsRepeatable(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	original := "# comment\nDATABASE_URL=postgres://x/${APP_DB_NAME}\nAPP_NAME=old\nOTHER=1\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	app, _ := appname.New("acme-shop", "Acme Shop")

	var first string
	for run := 0; run < 2; run++ {
		if err := SetEnv(path, EnvValues(app)); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(path)
		if run == 0 {
			first = string(raw)
		} else if string(raw) != first {
			t.Fatal("running again must not change the file")
		}
	}
	for _, want := range []string{"# comment", "DATABASE_URL=postgres://x/${APP_DB_NAME}", "APP_NAME=acme-shop", `APP_DISPLAY_NAME="Acme Shop"`, "APP_DB_NAME=acme_shop", "COMPOSE_PROJECT_NAME=acme-shop", "OTHER=1"} {
		if !strings.Contains(first, want) {
			t.Errorf("env file lacks %q:\n%s", want, first)
		}
	}
	if strings.Contains(first, "APP_NAME=old") {
		t.Fatal("an outdated value must be replaced")
	}
	if strings.Index(first, "APP_DB_NAME=") > strings.Index(first, "DATABASE_URL=") {
		t.Fatal("derived variables must be defined before the lines that interpolate them")
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("env file must stay owner-only: %v", info.Mode().Perm())
	}
	if err := SetEnv(filepath.Join(t.TempDir(), "missing"), EnvValues(app)); err == nil {
		t.Fatal("a missing env file must be reported")
	}
}

func TestRenderRealmProducesValidJSONForTheApplication(t *testing.T) {
	dir := t.TempDir()
	template := filepath.Join(dir, "realm.template.json")
	if err := os.WriteFile(template, []byte(`{"realm":"@APP_NAME@","displayName":"@APP_DISPLAY_NAME@","clientId":"@APP_NAME@-local"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	app, _ := appname.New("acme", "Acme Shop")
	out := filepath.Join(dir, "nested", "realm.json")
	if err := RenderRealm(template, out, app); err != nil {
		t.Fatal(err)
	}
	var realm map[string]string
	raw, _ := os.ReadFile(out)
	if err := json.Unmarshal(raw, &realm); err != nil || realm["realm"] != "acme" || realm["displayName"] != "Acme Shop" || realm["clientId"] != "acme-local" {
		t.Fatalf("realm=%v error=%v", realm, err)
	}
	if err := RenderRealm(filepath.Join(dir, "missing"), out, app); err == nil {
		t.Fatal("a missing template must be reported")
	}
	blocked := filepath.Join(dir, "blocked")
	_ = os.WriteFile(blocked, nil, 0o600)
	if err := RenderRealm(template, filepath.Join(blocked, "x", "realm.json"), app); err == nil {
		t.Fatal("an unusable output directory must be reported")
	}
}

func TestPlatformVersionComesFromTheScaffoldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scaffold.json")
	if err := os.WriteFile(path, []byte(`{"repository":"x","version":"0.1.0-rc.2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if version, err := PlatformVersion(path); err != nil || version != "0.1.0-rc.2" {
		t.Fatalf("version=%q error=%v", version, err)
	}
	for name, content := range map[string]string{"invalid": `{`, "no version": `{"repository":"x"}`} {
		bad := filepath.Join(dir, "bad.json")
		_ = os.WriteFile(bad, []byte(content), 0o600)
		if _, err := PlatformVersion(bad); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
	if _, err := PlatformVersion(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("a missing file must be reported")
	}
}
