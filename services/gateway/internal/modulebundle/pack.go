package modulebundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// PackDirectory builds a bundle from an unpacked module directory: the
// manifest, its signatures (if present) and the migrations the manifest lists.
// The archive is deterministic, so packing twice yields identical bytes.
func PackDirectory(directory string) ([]byte, error) {
	manifestPath := filepath.Join(directory, ManifestFile)
	manifest, err := os.ReadFile(manifestPath) //nolint:gosec // operator-supplied module directory
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", manifestPath, err)
	}
	var declared struct {
		Migrations []struct {
			Path string `json:"path"`
		} `json:"migrations"`
	}
	if err := json.Unmarshal(manifest, &declared); err != nil {
		return nil, fmt.Errorf("decode %s: %w", manifestPath, err)
	}

	files := map[string][]byte{ManifestFile: manifest}
	for _, optional := range []string{SignatureFile, SigstoreBundleFile} {
		content, err := os.ReadFile(filepath.Join(directory, optional)) //nolint:gosec // operator-supplied module directory
		switch {
		case err == nil:
			files[optional] = content
		case !os.IsNotExist(err):
			return nil, fmt.Errorf("read %s: %w", optional, err)
		}
	}
	for _, migration := range declared.Migrations {
		name, err := cleanName(migration.Path)
		if err != nil {
			return nil, fmt.Errorf("migration path: %w", err)
		}
		content, err := os.ReadFile(filepath.Join(directory, filepath.FromSlash(name))) //nolint:gosec // validated relative path
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		files[name] = content
	}
	return archive(files)
}

func archive(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	var buffer bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buffer, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	writer := tar.NewWriter(gz)
	for _, name := range names {
		header := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(files[name]))}
		if err := writer.WriteHeader(header); err != nil {
			return nil, err
		}
		if _, err := writer.Write(files[name]); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
