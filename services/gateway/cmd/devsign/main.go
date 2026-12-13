// Command devsign signs the reference manifest with a freshly generated,
// in-memory Ed25519 key and rewrites the development trust anchor. The
// private key is never persisted, so this is only suitable for local
// development and CI fixtures, never for released modules.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "devsign:", err)
		os.Exit(1)
	}
}

func run() error {
	dir := "../../modules/reference"
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	signature := ed25519.Sign(privateKey, manifest)
	if err := os.WriteFile(filepath.Join(dir, "dev-trust-anchor.pub"), []byte(base64.StdEncoding.EncodeToString(publicKey)+"\n"), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "manifest.sig"), []byte(base64.StdEncoding.EncodeToString(signature)+"\n"), 0o644)
}
