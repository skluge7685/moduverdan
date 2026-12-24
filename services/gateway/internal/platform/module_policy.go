package platform

import (
	"crypto/ed25519"
	"fmt"
	"os"
	"strings"

	"github.com/moduverdan/moduverdan/internal/modulebundle"
)

const (
	maxModuleCPUMillis   = 4000
	maxModuleMemoryBytes = 8 << 30
)

// LoadTrustAnchors reads Ed25519 public keys, one base64 key per line. Blank
// lines and lines starting with # are ignored.
func LoadTrustAnchors(path string) ([]ed25519.PublicKey, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path) //nolint:gosec // operator-supplied configuration path
	if err != nil {
		return nil, fmt.Errorf("read trust anchors: %w", err)
	}
	var keys []ed25519.PublicKey
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, err := DecodeTrustedKey(line)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("trust anchor file %s contains no key", path)
	}
	return keys, nil
}

// NewModulePolicy turns the configuration into the policy every bundle is
// verified against.
func NewModulePolicy(config Config, schema *ManifestValidator) (modulebundle.Policy, error) {
	anchors, err := LoadTrustAnchors(config.ModuleTrustedPublicKeyPath)
	if err != nil {
		return modulebundle.Policy{}, err
	}
	policy := modulebundle.Policy{
		Schema:               schema,
		TrustAnchors:         anchors,
		PlatformVersion:      config.PlatformVersion,
		KubernetesVersion:    config.KubernetesVersion,
		AllowedImagePrefixes: config.AllowedImagePrefixes,
		MaxCPUMillis:         maxModuleCPUMillis,
		MaxMemoryBytes:       maxModuleMemoryBytes,
	}
	if config.SigstoreIdentityRegex != "" {
		cosign := modulebundle.Cosign{Binary: config.CosignBinary, IdentityRegexp: config.SigstoreIdentityRegex, Issuer: config.SigstoreIssuer}
		policy.BlobVerifier = cosign
		if config.ImageVerification == "cosign" {
			policy.ImageVerifier = cosign
		}
	}
	// Unpublished modules (placeholder digests) can only be installed when image
	// verification is explicitly switched off, i.e. in local development.
	policy.AllowPlaceholderDigests = config.ImageVerification == "none"
	return policy, nil
}
