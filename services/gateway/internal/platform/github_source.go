package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/moduverdan/moduverdan/internal/modulebundle"
)

const bundleAssetName = "module-bundle.tar.gz"

var (
	githubTagPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// ErrSourceNotAllowed marks a request for a repository the operator has not allowed.
	ErrSourceNotAllowed = errors.New("repository is not an allowed module source")
)

// GitHubSource downloads module bundles from GitHub releases. Only repositories
// the operator listed are reachable, the host is fixed by configuration and
// never taken from a request, and the download size is bounded.
type GitHubSource struct {
	APIURL       string
	Token        string
	Repositories []string
	Client       *http.Client
}

func NewGitHubSource(config Config) *GitHubSource {
	if len(config.GitHubRepositories) == 0 {
		return nil
	}
	api := strings.TrimRight(config.GitHubAPIURL, "/")
	return &GitHubSource{APIURL: api, Token: config.GitHubToken, Repositories: config.GitHubRepositories, Client: newGitHubClient(api)}
}

func newGitHubClient(api string) *http.Client {
	parsed, _ := url.Parse(api)
	return &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			// Release assets redirect to a signed download URL. Never follow a redirect
			// to plain HTTP, except when the configured API itself is plain HTTP (tests).
			if request.URL.Scheme != "https" && parsed.Scheme != "http" {
				return errors.New("refusing a redirect to an insecure URL")
			}
			return nil
		},
	}
}

// canonical returns the operator's spelling of an allowed repository, so every
// request uses configured text and never the requested one.
func (g *GitHubSource) canonical(repository string) (string, bool) {
	for _, candidate := range g.Repositories {
		if strings.EqualFold(candidate, repository) {
			return candidate, true
		}
	}
	return "", false
}

func (g *GitHubSource) get(ctx context.Context, rawURL, accept string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", accept)
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.Token != "" {
		request.Header.Set("Authorization", "Bearer "+g.Token)
	}
	return g.Client.Do(request) //nolint:gosec // the URL is built from the configured API and validated path segments
}

// Fetch downloads and bounds-checks the bundle attached to a release.
func (g *GitHubSource) Fetch(ctx context.Context, repository, tag string) (*modulebundle.Bundle, error) {
	if !githubRepositoryPattern.MatchString(repository) {
		return nil, ErrSourceNotAllowed
	}
	repository, allowed := g.canonical(repository)
	if !allowed {
		return nil, ErrSourceNotAllowed
	}
	if !githubTagPattern.MatchString(tag) {
		return nil, errors.New("release tag is invalid")
	}

	response, err := g.get(ctx, fmt.Sprintf("%s/repos/%s/releases/tags/%s", g.APIURL, repository, url.PathEscape(tag)), "application/vnd.github+json")
	if err != nil {
		return nil, errors.New("GitHub is unreachable")
	}
	defer func() { _ = response.Body.Close() }()
	switch {
	case response.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("release %s of %s was not found (or the token cannot see it)", tag, repository)
	case response.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("GitHub answered %d for the release", response.StatusCode)
	}
	var release struct {
		Assets []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&release); err != nil {
		return nil, errors.New("GitHub sent an unreadable release")
	}
	var assetID, size int64
	var matches int
	for _, asset := range release.Assets {
		if asset.Name == bundleAssetName || strings.HasSuffix(asset.Name, "-"+bundleAssetName) {
			assetID, size = asset.ID, asset.Size
			matches++
		}
	}
	switch {
	case matches == 0:
		return nil, fmt.Errorf("the release has no %s asset", bundleAssetName)
	case matches > 1:
		return nil, fmt.Errorf("the release has several module bundles; exactly one *%s asset is allowed", bundleAssetName)
	case size > modulebundle.MaxBundleBytes:
		return nil, fmt.Errorf("the bundle is larger than %d MiB", modulebundle.MaxBundleBytes>>20)
	}

	download, err := g.get(ctx, fmt.Sprintf("%s/repos/%s/releases/assets/%d", g.APIURL, repository, assetID), "application/octet-stream")
	if err != nil {
		return nil, errors.New("downloading the bundle failed")
	}
	defer func() { _ = download.Body.Close() }()
	if download.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered %d for the bundle download", download.StatusCode)
	}
	return modulebundle.ReadBundle(download.Body)
}
