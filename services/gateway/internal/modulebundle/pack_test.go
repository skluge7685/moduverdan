package modulebundle

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeModuleDirectory(t *testing.T, manifest string, withSignature bool) string {
	t.Helper()
	directory := t.TempDir()
	files := map[string]string{"manifest.json": manifest, "backend/migrations/001.sql": "SELECT 1;"}
	if withSignature {
		files["manifest.sig"] = "c2ln"
	}
	for name, content := range files {
		path := filepath.Join(directory, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

func TestPackDirectoryBuildsADeterministicReadableBundle(t *testing.T) {
	directory := writeModuleDirectory(t, `{"migrations":[{"path":"backend/migrations/001.sql"}]}`, true)
	first, err := PackDirectory(directory)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PackDirectory(directory)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatalf("packing must be deterministic: %v", err)
	}
	bundle, err := ReadBundle(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	if string(bundle.Ed25519Signature) != "c2ln" || string(bundle.Files["backend/migrations/001.sql"]) != "SELECT 1;" || len(bundle.SigstoreBundle) != 0 {
		t.Fatalf("unexpected bundle: %+v", bundle)
	}

	unsigned := writeModuleDirectory(t, `{"migrations":[{"path":"backend/migrations/001.sql"}]}`, false)
	packed, err := PackDirectory(unsigned)
	if err != nil {
		t.Fatal(err)
	}
	if bundle, _ := ReadBundle(bytes.NewReader(packed)); len(bundle.Ed25519Signature) != 0 {
		t.Fatal("a missing signature must stay missing; packing never invents one")
	}
}

func TestPackDirectoryReportsBrokenModules(t *testing.T) {
	for name, directory := range map[string]string{
		"no manifest":      t.TempDir(),
		"invalid manifest": writeModuleDirectory(t, `{`, false),
		"missing file":     writeModuleDirectory(t, `{"migrations":[{"path":"backend/migrations/002.sql"}]}`, false),
		"path traversal":   writeModuleDirectory(t, `{"migrations":[{"path":"../../etc/passwd"}]}`, false),
	} {
		if _, err := PackDirectory(directory); err == nil {
			t.Errorf("%s must be reported", name)
		}
	}
	directory := writeModuleDirectory(t, `{"migrations":[]}`, false)
	if err := os.Mkdir(filepath.Join(directory, "manifest.sig"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := PackDirectory(directory); err == nil || !strings.Contains(err.Error(), "manifest.sig") {
		t.Fatalf("an unreadable signature must be reported: %v", err)
	}
}
