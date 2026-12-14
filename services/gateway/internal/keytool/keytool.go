// Package keytool creates and uses the per-installation module signing key.
//
// The private key never leaves the installation: it is created with owner-only
// permissions in a directory that is not committed. Only the public trust
// anchor and the manifest signature are written next to the module bundle.
package keytool

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// EnsureSigningKey returns the signing key stored at path and creates it first
// if it does not exist. The boolean reports whether a new key was created.
func EnsureSigningKey(path string) (ed25519.PrivateKey, bool, error) {
	encoded, err := os.ReadFile(path) //nolint:gosec // operator-supplied key location
	switch {
	case err == nil:
		key, err := readKey(path, encoded)
		return key, false, err
	case !errors.Is(err, fs.ErrNotExist):
		return nil, false, fmt.Errorf("read signing key: %w", err)
	}

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, false, fmt.Errorf("generate signing key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, fmt.Errorf("create key directory: %w", err)
	}
	// O_EXCL makes concurrent initialisations fail instead of overwriting a key.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // operator-supplied key location
	if err != nil {
		return nil, false, fmt.Errorf("create signing key: %w", err)
	}
	if _, err := file.WriteString(base64.StdEncoding.EncodeToString(key.Seed()) + "\n"); err != nil {
		_ = file.Close()
		return nil, false, fmt.Errorf("write signing key: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, false, fmt.Errorf("write signing key: %w", err)
	}
	return key, true, nil
}

func readKey(path string, encoded []byte) (ed25519.PrivateKey, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect signing key: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("signing key %s must only be accessible by its owner (chmod 600)", path)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("signing key %s is not a base64 Ed25519 seed", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// SignManifest writes the trust anchor and the manifest signature. Ed25519
// signatures are deterministic, so running it again changes nothing.
func SignManifest(key ed25519.PrivateKey, manifestPath, signaturePath, trustAnchorPath string) error {
	manifest, err := os.ReadFile(manifestPath) //nolint:gosec // operator-supplied bundle path
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	publicKey, ok := key.Public().(ed25519.PublicKey)
	if !ok {
		return errors.New("unexpected public key type")
	}
	anchor := base64.StdEncoding.EncodeToString(publicKey) + "\n"
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)) + "\n"
	if err := os.WriteFile(trustAnchorPath, []byte(anchor), 0o644); err != nil { //nolint:gosec // public key
		return fmt.Errorf("write trust anchor: %w", err)
	}
	if err := os.WriteFile(signaturePath, []byte(signature), 0o644); err != nil { //nolint:gosec // public signature
		return fmt.Errorf("write manifest signature: %w", err)
	}
	return nil
}
