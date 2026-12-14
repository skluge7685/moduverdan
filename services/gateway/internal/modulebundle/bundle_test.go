package modulebundle

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
)

func TestReadBundleAcceptsAWellFormedArchive(t *testing.T) {
	archive := tarGz(t, []entry{
		{name: "./manifest.json", body: []byte(`{}`)},
		{name: "manifest.sig", body: []byte("sig")},
		{name: "manifest.sigstore.json", body: []byte("sigstore")},
		{name: "backend", typ: tar.TypeDir},
		{name: "backend/migrations/001.sql", body: []byte("SELECT 1;")},
	})
	bundle, err := ReadBundle(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if string(bundle.Manifest) != "{}" || string(bundle.Ed25519Signature) != "sig" || string(bundle.SigstoreBundle) != "sigstore" ||
		string(bundle.Files["backend/migrations/001.sql"]) != "SELECT 1;" || len(bundle.Files) != 1 {
		t.Fatalf("unexpected content: %+v", bundle)
	}
	if !strings.HasPrefix(bundle.Digest, "sha256:") || len(bundle.Digest) != 71 || !bytes.Equal(bundle.Raw, archive) {
		t.Fatalf("digest=%q", bundle.Digest)
	}
}

func TestReadBundleRejectsHostileArchives(t *testing.T) {
	big := bytes.Repeat([]byte("a"), MaxFileBytes+1)
	many := make([]entry, 0, MaxFiles+2)
	many = append(many, entry{name: "manifest.json", body: []byte("{}")})
	for i := 0; i <= MaxFiles; i++ {
		many = append(many, entry{name: "f" + strings.Repeat("x", 1) + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676)), body: []byte("x")})
	}
	var chunks []entry
	chunks = append(chunks, entry{name: "manifest.json", body: []byte("{}")})
	for i := 0; i < 6; i++ {
		chunks = append(chunks, entry{name: "chunk" + string(rune('a'+i)), body: bytes.Repeat([]byte("b"), 1900<<10)})
	}

	for name, test := range map[string]struct {
		archive []byte
		want    string
	}{
		"not gzip":          {[]byte("plain text"), "gzip"},
		"no manifest":       {tarGz(t, []entry{{name: "other.txt", body: []byte("x")}}), "no manifest.json"},
		"path traversal":    {tarGz(t, []entry{{name: "manifest.json", body: []byte("{}")}, {name: "../evil", body: []byte("x")}}), "escapes"},
		"nested traversal":  {tarGz(t, []entry{{name: "manifest.json", body: []byte("{}")}, {name: "a/../../evil", body: []byte("x")}}), "escapes"},
		"absolute path":     {tarGz(t, []entry{{name: "manifest.json", body: []byte("{}")}, {name: "/etc/passwd", body: []byte("x")}}), "not allowed"},
		"backslash path":    {tarGz(t, []entry{{name: "manifest.json", body: []byte("{}")}, {name: `a\b`, body: []byte("x")}}), "not allowed"},
		"symlink":           {tarGz(t, []entry{{name: "manifest.json", body: []byte("{}")}, {name: "link", typ: tar.TypeSymlink}}), "not a regular file"},
		"duplicate":         {tarGz(t, []entry{{name: "manifest.json", body: []byte("{}")}, {name: "manifest.json", body: []byte("{}")}}), "twice"},
		"oversized file":    {tarGz(t, []entry{{name: "manifest.json", body: []byte("{}")}, {name: "big", body: big}}), "larger than"},
		"too many files":    {tarGz(t, many), "more than"},
		"expands too large": {tarGz(t, chunks), "expands to more"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadBundle(bytes.NewReader(test.archive))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want one containing %q", err, test.want)
			}
		})
	}
}

func TestReadBundleRejectsOversizedAndDamagedInput(t *testing.T) {
	if _, err := ReadBundle(bytes.NewReader(make([]byte, MaxBundleBytes+1))); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("an oversized upload must be rejected: %v", err)
	}
	valid := tarGz(t, []entry{{name: "manifest.json", body: bytes.Repeat([]byte("{}"), 5000)}})
	if _, err := ReadBundle(bytes.NewReader(valid[:len(valid)/2])); err == nil {
		t.Fatal("a truncated archive must be rejected")
	}
	if _, err := ReadBundle(errReader{}); err == nil {
		t.Fatal("a failing source must be reported")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errBoom }
