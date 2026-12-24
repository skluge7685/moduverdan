package platform

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/moduverdan/moduverdan/internal/modulebundle"
)

func writeAnchors(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "anchors")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func encodedKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(public)
}

func TestTrustAnchorsMayListSeveralKeysWithComments(t *testing.T) {
	path := writeAnchors(t, "# release key\n"+encodedKey(t)+"\n\n  "+encodedKey(t)+"  \n# retired\n")
	keys, err := LoadTrustAnchors(path)
	if err != nil || len(keys) != 2 {
		t.Fatalf("keys=%d error=%v", len(keys), err)
	}
	if keys, err := LoadTrustAnchors(""); err != nil || keys != nil {
		t.Fatalf("no file means no anchors, not an error: %v %v", keys, err)
	}
}

func TestTrustAnchorFilesAreValidatedStrictly(t *testing.T) {
	for name, path := range map[string]string{
		"missing file":  filepath.Join(t.TempDir(), "missing"),
		"only comments": writeAnchors(t, "# nothing\n\n"),
		"bad base64":    writeAnchors(t, "%%%\n"),
		"wrong length":  writeAnchors(t, base64.StdEncoding.EncodeToString([]byte("short"))+"\n"),
		"one bad line":  writeAnchors(t, encodedKey(t)+"\nnot a key\n"),
	} {
		if _, err := LoadTrustAnchors(path); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
}

func TestModulePolicyFollowsTheConfiguredTrust(t *testing.T) {
	schema, err := NewManifestValidator("../../../../docs/module-contract/manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	base := Config{
		PlatformVersion: "1.2.3", KubernetesVersion: "1.37.3", AllowedImagePrefixes: []string{"ghcr.io/acme/"}, CosignBinary: "cosign",
		ModuleTrustedPublicKeyPath: writeAnchors(t, encodedKey(t)+"\n"), ImageVerification: "none",
	}

	policy, err := NewModulePolicy(base, schema)
	if err != nil {
		t.Fatal(err)
	}
	if len(policy.TrustAnchors) != 1 || policy.ImageVerifier != nil || policy.BlobVerifier != nil || !policy.AllowPlaceholderDigests ||
		policy.PlatformVersion != "1.2.3" || policy.KubernetesVersion != "1.37.3" || policy.MaxCPUMillis != maxModuleCPUMillis || policy.MaxMemoryBytes != maxModuleMemoryBytes {
		t.Fatalf("development policy: %+v", policy)
	}

	signed := base
	signed.ImageVerification = "cosign"
	signed.SigstoreIdentityRegex, signed.SigstoreIssuer = "^https://github.com/acme/.*$", "https://token.actions.githubusercontent.com"
	policy, err = NewModulePolicy(signed, schema)
	if err != nil {
		t.Fatal(err)
	}
	cosign, ok := policy.ImageVerifier.(modulebundle.Cosign)
	if !ok || cosign.IdentityRegexp != signed.SigstoreIdentityRegex || cosign.Issuer != signed.SigstoreIssuer || policy.BlobVerifier == nil {
		t.Fatalf("a production policy verifies images and manifests with the configured identity: %+v", policy)
	}
	if policy.AllowPlaceholderDigests {
		t.Fatal("placeholder digests must never be allowed when images are verified")
	}

	manifestsOnly := signed
	manifestsOnly.ImageVerification = "none"
	policy, _ = NewModulePolicy(manifestsOnly, schema)
	if policy.BlobVerifier == nil || policy.ImageVerifier != nil {
		t.Fatalf("manifest signatures can be trusted while image verification is off: %+v", policy)
	}

	broken := base
	broken.ModuleTrustedPublicKeyPath = filepath.Join(t.TempDir(), "missing")
	if _, err := NewModulePolicy(broken, schema); err == nil {
		t.Fatal("an unreadable trust anchor file must stop the platform from starting")
	}
}
