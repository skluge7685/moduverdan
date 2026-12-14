package modulebundle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ImageVerifier checks that a container image was signed by a trusted identity.
type ImageVerifier interface {
	VerifyImage(ctx context.Context, repository, digest string) error
}

// BlobVerifier checks a Sigstore bundle for a file such as the manifest.
type BlobVerifier interface {
	VerifyBlob(ctx context.Context, blob, bundle []byte) error
}

var (
	repositoryPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(:[0-9]+)?(/[a-z0-9][a-z0-9._-]*)+$`)
	digestPattern     = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// Cosign verifies Sigstore signatures by running the cosign binary. Only
// signatures from the configured certificate identity and OIDC issuer are
// accepted, e.g. the release workflow of the original repository.
type Cosign struct {
	Binary         string
	IdentityRegexp string
	Issuer         string
	Timeout        time.Duration
}

func (c Cosign) validate() error {
	if c.Binary == "" || c.IdentityRegexp == "" || c.Issuer == "" {
		return errors.New("cosign binary, certificate identity and OIDC issuer must all be configured")
	}
	if _, err := regexp.Compile(c.IdentityRegexp); err != nil {
		return fmt.Errorf("certificate identity pattern is invalid: %w", err)
	}
	return nil
}

func (c Cosign) run(ctx context.Context, args ...string) error {
	if err := c.validate(); err != nil {
		return err
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Arguments are passed as a list, never through a shell.
	command := exec.CommandContext(ctx, c.Binary, args...) //nolint:gosec // operator-configured binary, validated arguments
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("signature verification timed out after %s", timeout)
		}
		return fmt.Errorf("signature verification failed: %s", lastLine(output.String()))
	}
	return nil
}

func (c Cosign) VerifyImage(ctx context.Context, repository, digest string) error {
	if !repositoryPattern.MatchString(repository) || !digestPattern.MatchString(digest) {
		return errors.New("image reference or digest is malformed")
	}
	return c.run(ctx, "verify",
		"--certificate-identity-regexp", c.IdentityRegexp,
		"--certificate-oidc-issuer", c.Issuer,
		repository+"@"+digest)
}

func (c Cosign) VerifyBlob(ctx context.Context, blob, bundle []byte) error {
	directory, err := os.MkdirTemp("", "cosign-blob-")
	if err != nil {
		return fmt.Errorf("prepare signature verification: %w", err)
	}
	defer func() { _ = os.RemoveAll(directory) }()
	blobPath, bundlePath := filepath.Join(directory, "blob"), filepath.Join(directory, "bundle.json")
	if err := os.WriteFile(blobPath, blob, 0o600); err != nil {
		return fmt.Errorf("prepare signature verification: %w", err)
	}
	if err := os.WriteFile(bundlePath, bundle, 0o600); err != nil {
		return fmt.Errorf("prepare signature verification: %w", err)
	}
	return c.run(ctx, "verify-blob",
		"--bundle", bundlePath,
		"--certificate-identity-regexp", c.IdentityRegexp,
		"--certificate-oidc-issuer", c.Issuer,
		blobPath)
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if len(line) > 300 {
		line = line[:300]
	}
	if line == "" {
		return "no details"
	}
	return line
}
