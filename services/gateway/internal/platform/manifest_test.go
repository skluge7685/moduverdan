package platform

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
)

func TestReferenceManifestMatchesSchema(t *testing.T) {
	validator, err := NewManifestValidator("../../../../docs/module-contract/manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile("../../../../modules/reference/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := validator.Validate(manifest); err != nil {
		t.Fatalf("reference manifest should be valid: %v", err)
	}
}

func TestBundledReferenceManifestHasTrustedSignature(t *testing.T) {
	manifest, err := os.ReadFile("../../../../modules/reference/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	signature, err := os.ReadFile("../../../../modules/reference/manifest.sig")
	if err != nil {
		t.Fatal(err)
	}
	trustedKey, err := os.ReadFile("../../../../modules/reference/dev-trust-anchor.pub")
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := DecodeTrustedKey(string(trustedKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyModuleSignature(publicKey, manifest, signature); err != nil {
		t.Fatalf("reference bundle signature should be valid: %v", err)
	}
}

func TestManifestRejectsInvalidDigestAndNonIdempotentConsumer(t *testing.T) {
	validator, err := NewManifestValidator("../../../../docs/module-contract/manifest.schema.json")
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

	badDigest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var invalidDigest map[string]any
	if err := json.Unmarshal(badDigest, &invalidDigest); err != nil {
		t.Fatal(err)
	}
	images := invalidDigest["images"].(map[string]any)
	frontend := images["frontend"].(map[string]any)
	frontend["digest"] = "sha256:not-a-digest"
	rawInvalidDigest, err := json.Marshal(invalidDigest)
	if err != nil {
		t.Fatal(err)
	}
	if err := validator.Validate(rawInvalidDigest); err == nil {
		t.Fatal("expected invalid image digest to be rejected")
	}

	consumer := map[string]any{
		"subject":       "moduverdan.reference.changed.v1",
		"schemaVersion": 1,
		"direction":     "consume",
		"idempotent":    false,
	}
	manifest["events"] = []any{consumer}
	rawNonIdempotent, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := validator.Validate(rawNonIdempotent); err == nil {
		t.Fatal("expected non-idempotent consumer to be rejected")
	}
}

func TestVerifyModuleSignature(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	manifest := []byte(`{"apiVersion":"moduverdan.io/v1"}`)
	signature := ed25519.Sign(privateKey, manifest)
	encodedSignature := []byte(base64.StdEncoding.EncodeToString(signature))
	if err := verifyModuleSignature(publicKey, manifest, encodedSignature); err != nil {
		t.Fatalf("valid module signature was rejected: %v", err)
	}
	if err := verifyModuleSignature(publicKey, append(manifest, ' '), encodedSignature); err == nil {
		t.Fatal("expected altered manifest to be rejected")
	}
	if err := verifyModuleSignature(publicKey, manifest, []byte("not-base64")); err == nil {
		t.Fatal("expected malformed signature encoding to be rejected")
	}
	if err := verifyModuleSignature(publicKey, manifest, []byte(base64.StdEncoding.EncodeToString([]byte("short")))); err == nil {
		t.Fatal("expected a signature with the wrong length to be rejected")
	}
}

func TestDecodeTrustedKeyRejectsInvalidEncodingAndLength(t *testing.T) {
	if _, err := DecodeTrustedKey("%%"); err == nil {
		t.Fatal("invalid base64 trusted key must be rejected")
	}
	if _, err := DecodeTrustedKey(base64.StdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Fatal("trusted key with the wrong length must be rejected")
	}
}

func TestManifestValidatorRejectsUnusableSchemas(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := dir + "/" + name
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, path := range map[string]string{
		"missing file":      dir + "/missing.json",
		"invalid JSON":      write("invalid.json", "{"),
		"uncompilable type": write("type.json", `{"type": 12}`),
	} {
		if _, err := NewManifestValidator(path); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
}
