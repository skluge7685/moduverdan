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
	if err := RenderRealm(template, out, app, "localhost"); err != nil {
		t.Fatal(err)
	}
	var realm map[string]string
	raw, _ := os.ReadFile(out)
	if err := json.Unmarshal(raw, &realm); err != nil || realm["realm"] != "acme" || realm["displayName"] != "Acme Shop" || realm["clientId"] != "acme-local" {
		t.Fatalf("realm=%v error=%v", realm, err)
	}
	if err := RenderRealm(filepath.Join(dir, "missing"), out, app, "localhost"); err == nil {
		t.Fatal("a missing template must be reported")
	}
	blocked := filepath.Join(dir, "blocked")
	_ = os.WriteFile(blocked, nil, 0o600)
	if err := RenderRealm(template, filepath.Join(blocked, "x", "realm.json"), app, "localhost"); err == nil {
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

func TestDevHostDrivesEveryBrowserFacingAddress(t *testing.T) {
	dir := t.TempDir()
	app, _ := appname.New("acme", "Acme Shop")
	values := DevURLValues(app, "192.168.40.128")
	for name, want := range map[string]string{
		"DEV_HOST":               "192.168.40.128",
		"OIDC_ISSUER_URL":        "http://192.168.40.128:8082/realms/acme",
		"OIDC_REDIRECT_URL":      "http://192.168.40.128:8080/auth/callback",
		"PUBLIC_ORIGIN":          "http://192.168.40.128:5173",
		"MODULE_FRONTEND_ORIGIN": "http://192.168.40.128:5174",
		"MODULE_FRONTEND_URL":    "http://192.168.40.128:5174/",
	} {
		if values[name] != want {
			t.Errorf("%s = %q, want %q", name, values[name], want)
		}
	}

	envPath := filepath.Join(dir, ".env")
	_ = os.WriteFile(envPath, []byte("PUBLIC_ORIGIN=http://localhost:5173\nDEV_HOST=\"lab.example\"\n"), 0o600)
	if got := ReadEnv(envPath, "DEV_HOST"); got != "lab.example" {
		t.Fatalf("ReadEnv = %q", got)
	}
	if got := ReadEnv(envPath, "NOPE"); got != "" {
		t.Fatalf("an unset variable must read as empty, got %q", got)
	}
	if got := ReadEnv(filepath.Join(dir, "missing"), "DEV_HOST"); got != "" {
		t.Fatalf("a missing file must read as empty, got %q", got)
	}
	if err := SetEnv(envPath, values); err != nil {
		t.Fatal(err)
	}
	if got := ReadEnv(envPath, "PUBLIC_ORIGIN"); got != "http://192.168.40.128:5173" {
		t.Fatalf("PUBLIC_ORIGIN = %q", got)
	}

	template := filepath.Join(dir, "realm.json.tmpl")
	_ = os.WriteFile(template, []byte(`{"redirectUris":["@OIDC_REDIRECT_URL@"],"origins":["@PUBLIC_ORIGIN@","@MODULE_FRONTEND_ORIGIN@"],"secret":"@CLIENT_SECRET@"}`), 0o600)
	out := filepath.Join(dir, "realm.json")
	if err := RenderRealm(template, out, app, "192.168.40.128"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(out)
	for _, want := range []string{"http://192.168.40.128:8080/auth/callback", "http://192.168.40.128:5173", "http://192.168.40.128:5174", "acme-local-client-secret"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("realm lacks %q: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), "@") {
		t.Fatalf("an unreplaced token is left in the realm: %s", raw)
	}
}

func TestValidateHostRejectsAnythingButAHostName(t *testing.T) {
	for _, ok := range []string{"localhost", "192.168.40.128", "lab-1.example.com"} {
		if err := ValidateHost(ok); err != nil {
			t.Errorf("%q must be accepted: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "http://x", "host:5173", "a/b", `a"b`, "-x", "x-", "a b", "a\nb"} {
		if err := ValidateHost(bad); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	if err := RenderRealm("unused", "unused", appname.App{}, "a/b"); err == nil {
		t.Fatal("RenderRealm must refuse an invalid host")
	}
}
