package keytool

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureSigningKeyCreatesOnceWithOwnerOnlyPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "module-signing.key")
	first, created, err := EnsureSigningKey(path)
	if err != nil || !created {
		t.Fatalf("created=%t error=%v", created, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private key must be owner-only: %v %v", info.Mode().Perm(), err)
	}
	second, created, err := EnsureSigningKey(path)
	if err != nil || created || !first.Equal(second) {
		t.Fatalf("an existing key must be reused: created=%t error=%v", created, err)
	}
}

func TestEnsureSigningKeyRejectsUnsafeOrInvalidKeys(t *testing.T) {
	dir := t.TempDir()
	open := filepath.Join(dir, "open.key")
	if _, _, err := EnsureSigningKey(open); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureSigningKey(open); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("a world-readable key must be rejected: %v", err)
	}

	garbage := filepath.Join(dir, "garbage.key")
	if err := os.WriteFile(garbage, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureSigningKey(garbage); err == nil {
		t.Fatal("an invalid key must be rejected")
	}

	// A path below a regular file can be neither read nor created.
	if _, _, err := EnsureSigningKey(filepath.Join(garbage, "nested.key")); err == nil {
		t.Fatal("an unusable key path must be reported")
	}
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureSigningKey(filepath.Join(blocked, "sub", "x.key")); err == nil {
		t.Fatal("a key directory that cannot be created must be reported")
	}
}

func TestSignManifestIsDeterministicAndVerifiable(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{"apiVersion":"moduverdan.io/v1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	key, _, err := EnsureSigningKey(filepath.Join(dir, "k.key"))
	if err != nil {
		t.Fatal(err)
	}
	signature, anchor := filepath.Join(dir, "manifest.sig"), filepath.Join(dir, "trust-anchor.pub")
	for run := 0; run < 2; run++ {
		if err := SignManifest(key, manifest, signature, anchor); err != nil {
			t.Fatal(err)
		}
	}
	rawSignature, _ := os.ReadFile(signature)
	rawAnchor, _ := os.ReadFile(anchor)
	decodedSignature, err1 := base64.StdEncoding.DecodeString(strings.TrimSpace(string(rawSignature)))
	decodedAnchor, err2 := base64.StdEncoding.DecodeString(strings.TrimSpace(string(rawAnchor)))
	content, _ := os.ReadFile(manifest)
	if err1 != nil || err2 != nil || !ed25519.Verify(decodedAnchor, content, decodedSignature) {
		t.Fatal("the written signature must verify against the written trust anchor")
	}

	if err := SignManifest(key, filepath.Join(dir, "missing.json"), signature, anchor); err == nil {
		t.Fatal("a missing manifest must be reported")
	}
	if err := SignManifest(key, manifest, filepath.Join(dir, "no", "dir", "sig"), anchor); err == nil {
		t.Fatal("an unwritable signature path must be reported")
	}
	if err := SignManifest(key, manifest, signature, filepath.Join(dir, "no", "dir", "anchor")); err == nil {
		t.Fatal("an unwritable trust anchor path must be reported")
	}
}
