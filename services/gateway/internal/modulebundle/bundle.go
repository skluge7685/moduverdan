// Package modulebundle reads module bundles and verifies them before anything
// is approved or executed. A bundle is untrusted input: every limit and check
// here exists so that a hostile bundle can only fail verification.
//
// Bundle layout (a gzip-compressed tar archive):
//
//	manifest.json            required: the module manifest
//	manifest.sig             Ed25519 signature of manifest.json (base64)
//	manifest.sigstore.json   Sigstore bundle for manifest.json
//	<migration paths>        the SQL files the manifest lists, at exactly those paths
//
// Nothing else is allowed.
package modulebundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

const (
	ManifestFile       = "manifest.json"
	SignatureFile      = "manifest.sig"
	SigstoreBundleFile = "manifest.sigstore.json"

	MaxBundleBytes = 10 << 20 // compressed
	MaxTotalBytes  = 10 << 20 // uncompressed, all files
	MaxFileBytes   = 2 << 20
	MaxFiles       = 200
)

// Bundle is the content of a bundle archive. Nothing in it is trusted yet.
type Bundle struct {
	Manifest         []byte
	Ed25519Signature []byte
	SigstoreBundle   []byte
	// Files holds every other file by its relative path.
	Files map[string][]byte
	// Digest identifies the archive: "sha256:<hex>" of the compressed bytes.
	Digest string
	// Raw is the archive as received.
	Raw []byte
}

// ReadBundle reads and bounds-checks a bundle archive.
func ReadBundle(source io.Reader) (*Bundle, error) {
	raw, err := io.ReadAll(io.LimitReader(source, MaxBundleBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read bundle: %w", err)
	}
	if len(raw) > MaxBundleBytes {
		return nil, fmt.Errorf("bundle is larger than %d MiB", MaxBundleBytes>>20)
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("bundle is not a gzip-compressed tar archive")
	}
	defer func() { _ = gz.Close() }()

	digest := sha256.Sum256(raw)
	bundle := &Bundle{Files: map[string][]byte{}, Digest: "sha256:" + hex.EncodeToString(digest[:]), Raw: raw}
	reader := tar.NewReader(gz)
	var total, count int
	seen := map[string]bool{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("bundle archive is damaged")
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("bundle entry %q is not a regular file", header.Name)
		}
		name, err := cleanName(header.Name)
		if err != nil {
			return nil, err
		}
		if seen[name] {
			return nil, fmt.Errorf("bundle contains %q twice", name)
		}
		seen[name] = true
		if count++; count > MaxFiles {
			return nil, fmt.Errorf("bundle has more than %d files", MaxFiles)
		}
		if header.Size > MaxFileBytes {
			return nil, fmt.Errorf("bundle file %q is larger than %d MiB", name, MaxFileBytes>>20)
		}
		content, err := io.ReadAll(io.LimitReader(reader, MaxFileBytes+1))
		if err != nil {
			return nil, errors.New("bundle archive is damaged")
		}
		if len(content) > MaxFileBytes {
			return nil, fmt.Errorf("bundle file %q is larger than %d MiB", name, MaxFileBytes>>20)
		}
		if total += len(content); total > MaxTotalBytes {
			return nil, fmt.Errorf("bundle expands to more than %d MiB", MaxTotalBytes>>20)
		}
		switch name {
		case ManifestFile:
			bundle.Manifest = content
		case SignatureFile:
			bundle.Ed25519Signature = content
		case SigstoreBundleFile:
			bundle.SigstoreBundle = content
		default:
			bundle.Files[name] = content
		}
	}
	if len(bundle.Manifest) == 0 {
		return nil, fmt.Errorf("bundle has no %s", ManifestFile)
	}
	return bundle, nil
}

func cleanName(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\\\x00") || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("bundle entry name %q is not allowed", name)
	}
	cleaned := path.Clean(strings.TrimPrefix(name, "./"))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("bundle entry name %q escapes the bundle", name)
	}
	return cleaned, nil
}
