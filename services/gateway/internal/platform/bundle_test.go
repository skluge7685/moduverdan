package platform

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/moduverdan/moduverdan/internal/keytool"
	"github.com/moduverdan/moduverdan/internal/modulebundle"
)

// Cookie name when no application is configured (see defaultCookiePrefix).
const sessionCookieName = "app_session"

// The repository ships no signature and no trust anchor: every installation
// creates its own. Tests therefore sign a copy of the reference manifest with
// a throwaway key, exactly like scripts/init.sh does.
var (
	bundleOnce      sync.Once
	bundleDir       string
	bundleSignature string
	bundleKey       ed25519.PublicKey
	bundleErr       error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if bundleDir != "" {
		_ = os.RemoveAll(bundleDir)
	}
	os.Exit(code)
}

func testBundle(t *testing.T) (signaturePath string, trusted ed25519.PublicKey) {
	t.Helper()
	bundleOnce.Do(func() {
		bundleDir, bundleErr = os.MkdirTemp("", "moduverdan-bundle-")
		if bundleErr != nil {
			return
		}
		manifest, err := os.ReadFile("../../../../modules/reference/manifest.json")
		if err != nil {
			bundleErr = err
			return
		}
		manifestPath := filepath.Join(bundleDir, "manifest.json")
		if bundleErr = os.WriteFile(manifestPath, manifest, 0o600); bundleErr != nil {
			return
		}
		if bundleErr = copyMigrations("../../../../modules/reference/backend/migrations", filepath.Join(bundleDir, "backend", "migrations")); bundleErr != nil {
			return
		}
		key, _, err := keytool.EnsureSigningKey(filepath.Join(bundleDir, "module-signing.key"))
		if err != nil {
			bundleErr = err
			return
		}
		bundleSignature = filepath.Join(bundleDir, "manifest.sig")
		anchorPath := filepath.Join(bundleDir, "trust-anchor.pub")
		if bundleErr = keytool.SignManifest(key, manifestPath, bundleSignature, anchorPath); bundleErr != nil {
			return
		}
		anchor, err := os.ReadFile(anchorPath)
		if err != nil {
			bundleErr = err
			return
		}
		bundleKey, bundleErr = DecodeTrustedKey(string(anchor))
	})
	if bundleErr != nil {
		t.Fatal(bundleErr)
	}
	return bundleSignature, bundleKey
}

func copyMigrations(from, to string) error {
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(from, entry.Name())) //nolint:gosec // test fixture path
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(to, entry.Name()), content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// testReferenceDirectory is the signed reference module as an unpacked bundle.
func testReferenceDirectory(t *testing.T) string {
	t.Helper()
	testBundle(t)
	return bundleDir
}

// testPolicy accepts the throwaway test key and allows what local development allows.
func testPolicy(t *testing.T) modulebundle.Policy {
	t.Helper()
	_, key := testBundle(t)
	schema, err := NewManifestValidator("../../../../docs/module-contract/manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return modulebundle.Policy{
		Schema:                  schema,
		TrustAnchors:            []ed25519.PublicKey{key},
		PlatformVersion:         "0.1.0",
		AllowedImagePrefixes:    []string{"ghcr.io/"},
		AllowPlaceholderDigests: true,
		MaxCPUMillis:            maxModuleCPUMillis,
		MaxMemoryBytes:          maxModuleMemoryBytes,
	}
}

// makeModuleDirectory writes a signed module with its own id, schema and migration.
func makeModuleDirectory(t *testing.T, id string) string {
	t.Helper()
	signaturePath, _ := testBundle(t)
	key, _, err := keytool.EnsureSigningKey(filepath.Join(bundleDir, "module-signing.key"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../../modules/reference/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	migration := []byte("CREATE TABLE IF NOT EXISTS " + id + ".items (id BIGINT PRIMARY KEY);\n")
	sum := sha256.Sum256(migration)
	manifest["metadata"] = map[string]any{"id": id, "name": id, "version": "1.0.0", "description": "test module"}
	manifest["permissions"] = []any{id + ".read"}
	manifest["routes"] = []any{map[string]any{"path": "/" + id, "target": "frontend", "methods": []any{"GET"}}}
	manifest["menus"] = []any{map[string]any{"id": id + "-home", "label": id, "path": "/" + id, "permission": id + ".read"}}
	manifest["migrations"] = []any{map[string]any{"version": 1, "path": "backend/migrations/001_items.sql", "checksum": "sha256:" + hex.EncodeToString(sum[:])}}
	manifest["events"] = []any{}

	directory := t.TempDir()
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "manifest.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(directory, "backend", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "backend", "migrations", "001_items.sql"), migration, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := keytool.SignManifest(key, filepath.Join(directory, "manifest.json"), filepath.Join(directory, "manifest.sig"), filepath.Join(directory, "trust-anchor.pub")); err != nil {
		t.Fatal(err)
	}
	_ = signaturePath
	return directory
}
