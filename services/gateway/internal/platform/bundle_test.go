package platform

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/moduverdan/moduverdan/internal/keytool"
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

func testSignaturePath(t *testing.T) string {
	t.Helper()
	signature, _ := testBundle(t)
	return signature
}
