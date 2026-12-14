package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moduverdan/moduverdan/internal/modulebundle"
)

type fakeAsset struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type githubFake struct {
	server        *httptest.Server
	assets        []fakeAsset
	releaseStatus int
	releaseBody   string
	assetStatus   int
	archive       []byte
	assetCalls    atomic.Int32
	lastAuth      atomic.Value
}

func newGitHubFake(t *testing.T, archive []byte) *githubFake {
	t.Helper()
	fake := &githubFake{archive: archive, releaseStatus: http.StatusOK, assetStatus: http.StatusOK}
	fake.assets = []fakeAsset{{ID: 7, Name: "module-bundle.tar.gz", Size: int64(len(archive))}}
	fake.lastAuth.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/modules/releases/tags/{tag}", func(w http.ResponseWriter, r *http.Request) {
		fake.lastAuth.Store(r.Header.Get("Authorization"))
		if fake.releaseStatus != http.StatusOK {
			w.WriteHeader(fake.releaseStatus)
			return
		}
		if fake.releaseBody != "" {
			_, _ = w.Write([]byte(fake.releaseBody))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"assets": fake.assets})
	})
	mux.HandleFunc("/repos/acme/modules/releases/assets/{id}", func(w http.ResponseWriter, r *http.Request) {
		fake.assetCalls.Add(1)
		if fake.assetStatus != http.StatusOK {
			w.WriteHeader(fake.assetStatus)
			return
		}
		_, _ = w.Write(fake.archive)
	})
	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *githubFake) source(token string) *GitHubSource {
	return &GitHubSource{APIURL: f.server.URL, Token: token, Repositories: []string{"acme/modules"}, Client: newGitHubClient(f.server.URL)}
}

func validArchive(t *testing.T) []byte {
	t.Helper()
	archive, err := modulebundle.PackDirectory(testReferenceDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

func TestGitHubSourceDownloadsTheReleaseBundle(t *testing.T) {
	fake := newGitHubFake(t, validArchive(t))
	bundle, err := fake.source("").Fetch(context.Background(), "acme/modules", "v1.0.0")
	if err != nil || len(bundle.Manifest) == 0 || !strings.HasPrefix(bundle.Digest, "sha256:") {
		t.Fatalf("bundle=%v error=%v", bundle, err)
	}
	if fake.lastAuth.Load() != "" {
		t.Fatal("no credentials must be sent when no token is configured")
	}

	if _, err := fake.source("secret-token").Fetch(context.Background(), "ACME/Modules", "v1.0.0"); err != nil {
		t.Fatalf("repository names are case-insensitive: %v", err)
	}
	if fake.lastAuth.Load() != "Bearer secret-token" {
		t.Fatalf("the configured token must be sent: %v", fake.lastAuth.Load())
	}

	fake.assets = []fakeAsset{{ID: 7, Name: "reference-module-bundle.tar.gz", Size: int64(len(fake.archive))}, {ID: 8, Name: "checksums.txt", Size: 10}}
	if _, err := fake.source("").Fetch(context.Background(), "acme/modules", "v1.0.0"); err != nil {
		t.Fatalf("a prefixed bundle asset name is accepted: %v", err)
	}
}

func TestGitHubSourceOnlyReachesAllowedRepositoriesAndValidTags(t *testing.T) {
	fake := newGitHubFake(t, validArchive(t))
	source := fake.source("")
	for _, repository := range []string{"acme/other", "evil/modules", "../../etc/passwd", "acme", "", "acme/modules/extra", "acme/mod ules"} {
		if _, err := source.Fetch(context.Background(), repository, "v1.0.0"); !errors.Is(err, ErrSourceNotAllowed) {
			t.Errorf("repository %q: error = %v, want ErrSourceNotAllowed", repository, err)
		}
	}
	for _, tag := range []string{"", "../x", "v1/../../x", "a b", "-v1", strings.Repeat("a", 65), "v1?x=1", "v1#frag"} {
		if _, err := source.Fetch(context.Background(), "acme/modules", tag); err == nil || errors.Is(err, ErrSourceNotAllowed) {
			t.Errorf("tag %q must be rejected as invalid: %v", tag, err)
		}
	}
	if fake.assetCalls.Load() != 0 {
		t.Fatal("nothing may be downloaded for rejected requests")
	}
}

func TestGitHubSourceReportsReleaseProblemsExplicitly(t *testing.T) {
	archive := validArchive(t)
	for name, test := range map[string]struct {
		setup func(f *githubFake)
		want  string
	}{
		"release missing":    {func(f *githubFake) { f.releaseStatus = http.StatusNotFound }, "was not found"},
		"GitHub failure":     {func(f *githubFake) { f.releaseStatus = http.StatusInternalServerError }, "GitHub answered 500"},
		"unreadable release": {func(f *githubFake) { f.releaseBody = "not json" }, "unreadable release"},
		"no bundle asset":    {func(f *githubFake) { f.assets = []fakeAsset{{ID: 1, Name: "notes.txt", Size: 5}} }, "no module-bundle.tar.gz asset"},
		"two bundle assets": {func(f *githubFake) {
			f.assets = []fakeAsset{{ID: 1, Name: "module-bundle.tar.gz", Size: 5}, {ID: 2, Name: "x-module-bundle.tar.gz", Size: 5}}
		}, "several module bundles"},
		"declared too large": {func(f *githubFake) { f.assets[0].Size = modulebundle.MaxBundleBytes + 1 }, "larger than"},
		"download refused":   {func(f *githubFake) { f.assetStatus = http.StatusForbidden }, "answered 403 for the bundle download"},
		"not a bundle":       {func(f *githubFake) { f.archive = []byte("plain text") }, "gzip"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newGitHubFake(t, archive)
			test.setup(fake)
			_, err := fake.source("").Fetch(context.Background(), "acme/modules", "v1.0.0")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want one containing %q", err, test.want)
			}
			if name == "declared too large" && fake.assetCalls.Load() != 0 {
				t.Fatal("an oversized asset must be refused before it is downloaded")
			}
		})
	}

	unreachable := &GitHubSource{APIURL: "http://127.0.0.1:1", Repositories: []string{"acme/modules"}, Client: newGitHubClient("http://127.0.0.1:1")}
	if _, err := unreachable.Fetch(context.Background(), "acme/modules", "v1"); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("an unreachable GitHub must be reported: %v", err)
	}
}

func TestGitHubSourceRefusesRedirectsToInsecureURLs(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("plain")) }))
	defer plain.Close()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/acme/modules/releases/tags/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"assets": []fakeAsset{{ID: 7, Name: "module-bundle.tar.gz", Size: 5}}})
			return
		}
		http.Redirect(w, r, plain.URL+"/asset", http.StatusFound)
	}))
	defer api.Close()

	client := api.Client()
	client.CheckRedirect = newGitHubClient(api.URL).CheckRedirect
	source := &GitHubSource{APIURL: api.URL, Repositories: []string{"acme/modules"}, Client: client}
	if _, err := source.Fetch(context.Background(), "acme/modules", "v1"); err == nil || !strings.Contains(err.Error(), "downloading the bundle failed") {
		t.Fatalf("a redirect to plain HTTP must be refused: %v", err)
	}
}

func TestGitHubRedirectLimit(t *testing.T) {
	client := newGitHubClient("https://api.github.com")
	via := make([]*http.Request, 5)
	request, _ := http.NewRequest(http.MethodGet, "https://example.test/x", nil)
	if err := client.CheckRedirect(request, via); err == nil {
		t.Fatal("a redirect chain must be bounded")
	}
	if err := client.CheckRedirect(request, via[:1]); err != nil {
		t.Fatalf("a normal https redirect must be followed: %v", err)
	}
}

func TestNewGitHubSourceIsDisabledWithoutAllowedRepositories(t *testing.T) {
	if NewGitHubSource(Config{GitHubAPIURL: "https://api.github.com"}) != nil {
		t.Fatal("no allowed repository means no GitHub source")
	}
	source := NewGitHubSource(Config{GitHubAPIURL: "https://api.github.com/", GitHubRepositories: []string{"acme/modules"}, GitHubToken: "t"})
	if source == nil || source.APIURL != "https://api.github.com" || source.Token != "t" {
		t.Fatalf("%#v", source)
	}
}
