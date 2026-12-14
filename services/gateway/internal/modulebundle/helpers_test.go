package modulebundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type entry struct {
	name string
	body []byte
	typ  byte
}

func tarGz(t *testing.T, entries []entry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		header := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Size: int64(len(e.body))}
		if typ == tar.TypeSymlink {
			header.Linkname, header.Size = "/etc/passwd", 0
		}
		if typ == tar.TypeDir {
			header.Size = 0
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			if _, err := writer.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

type schemaValidator struct{ schema *jsonschema.Schema }

func (v schemaValidator) Validate(raw []byte) error {
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		return err
	}
	return v.schema.Validate(document)
}

func loadSchema(t *testing.T) schemaValidator {
	t.Helper()
	raw, err := os.ReadFile("../../../../docs/module-contract/manifest.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("schema.json", document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return schemaValidator{schema}
}

type fakeImages struct {
	err   error
	calls []string
}

func (f *fakeImages) VerifyImage(_ context.Context, repository, digest string) error {
	f.calls = append(f.calls, repository+"@"+digest)
	return f.err
}

type fakeBlob struct{ err error }

func (f fakeBlob) VerifyBlob(context.Context, []byte, []byte) error { return f.err }

// fixture builds valid bundles from the reference module and lets a test break one thing.
type fixture struct {
	t        *testing.T
	manifest map[string]any
	files    map[string][]byte
	private  ed25519.PrivateKey
	public   ed25519.PublicKey
	policy   Policy
	images   *fakeImages
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	raw, err := os.ReadFile("../../../../modules/reference/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, files: map[string][]byte{}, images: &fakeImages{}}
	if err := json.Unmarshal(raw, &f.manifest); err != nil {
		t.Fatal(err)
	}
	images := f.manifest["images"].(map[string]any)
	for role, name := range map[string]string{"frontend": "reference-frontend", "backend": "reference-backend"} {
		images[role] = map[string]any{"ref": "ghcr.io/example/" + name, "digest": "sha256:" + strings.Repeat("a", 64)}
	}
	for _, name := range []string{"001_messages.sql", "002_processed_events.sql"} {
		content, err := os.ReadFile("../../../../modules/reference/backend/migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		f.files["backend/migrations/"+name] = content
	}
	f.public, f.private, _ = ed25519.GenerateKey(rand.Reader)
	f.policy = Policy{
		Schema:               loadSchema(t),
		TrustAnchors:         []ed25519.PublicKey{f.public},
		ImageVerifier:        f.images,
		PlatformVersion:      "0.1.0",
		AllowedImagePrefixes: []string{"ghcr.io/example/"},
		MaxCPUMillis:         4000,
		MaxMemoryBytes:       8 << 30,
	}
	f.recompute()
	return f
}

// recompute refreshes migration checksums after a test changed the files.
func (f *fixture) recompute() {
	var migrations []any
	for index, name := range []string{"001_messages.sql", "002_processed_events.sql"} {
		path := "backend/migrations/" + name
		content, ok := f.files[path]
		if !ok {
			continue
		}
		sum := sha256.Sum256(content)
		migrations = append(migrations, map[string]any{"version": index + 1, "path": path, "checksum": "sha256:" + hex.EncodeToString(sum[:])})
	}
	f.manifest["migrations"] = migrations
}

func (f *fixture) set(path ...any) func(value any) {
	return func(value any) {
		var current any = f.manifest
		for i, key := range path {
			last := i == len(path)-1
			switch node := current.(type) {
			case map[string]any:
				if last {
					node[key.(string)] = value
				} else {
					current = node[key.(string)]
				}
			case []any:
				if last {
					node[key.(int)] = value
				} else {
					current = node[key.(int)]
				}
			}
		}
	}
}

func (f *fixture) build(sign bool) *Bundle {
	f.t.Helper()
	manifest, err := json.MarshalIndent(f.manifest, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	entries := []entry{{name: ManifestFile, body: manifest}}
	if sign {
		entries = append(entries, entry{name: SignatureFile, body: []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(f.private, manifest)))})
	}
	for name, content := range f.files {
		entries = append(entries, entry{name: name, body: content})
	}
	bundle, err := ReadBundle(bytes.NewReader(tarGz(f.t, entries)))
	if err != nil {
		f.t.Fatal(err)
	}
	return bundle
}

func (f *fixture) verify() Report { return Verify(context.Background(), f.build(true), f.policy) }

func check(t *testing.T, report Report, id string) Check {
	t.Helper()
	for _, c := range report.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("report has no %q check: %+v", id, report.Checks)
	return Check{}
}

func expect(t *testing.T, report Report, id string, status Status, detail string) {
	t.Helper()
	c := check(t, report, id)
	if c.Status != status || !strings.Contains(c.Detail, detail) {
		t.Fatalf("check %q = %s %q, want %s containing %q", id, c.Status, c.Detail, status, detail)
	}
}

var errBoom = errors.New("boom")
