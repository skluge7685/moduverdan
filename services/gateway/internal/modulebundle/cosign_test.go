package modulebundle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeCosign writes an executable that records its arguments and then exits as told.
func fakeCosign(t *testing.T, exitCode int, output string) (binary, argsFile string) {
	t.Helper()
	directory := t.TempDir()
	argsFile = filepath.Join(directory, "args")
	binary = filepath.Join(directory, "cosign")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argsFile + "'\nprintf '%s\\n' '" + output + "'\nexit " + string(rune('0'+exitCode)) + "\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil { //nolint:gosec // test helper must be executable
		t.Fatal(err)
	}
	return binary, argsFile
}

func TestCosignVerifyImagePassesOnlyTrustedIdentityAndPinnedDigest(t *testing.T) {
	binary, argsFile := fakeCosign(t, 0, "Verified OK")
	cosign := Cosign{Binary: binary, IdentityRegexp: `^https://github\.com/example/repo/\.github/workflows/release\.yml@refs/tags/v.*$`, Issuer: "https://token.actions.githubusercontent.com"}
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := cosign.VerifyImage(context.Background(), "ghcr.io/example/app", digest); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(argsFile)
	for _, want := range []string{"verify", "--certificate-identity-regexp", cosign.IdentityRegexp, "--certificate-oidc-issuer", cosign.Issuer, "ghcr.io/example/app@" + digest} {
		if !strings.Contains(string(args), want) {
			t.Errorf("cosign was not called with %q:\n%s", want, args)
		}
	}
}

func TestCosignReportsFailuresWithoutLeakingOutput(t *testing.T) {
	binary, _ := fakeCosign(t, 1, "first line\nError: no matching signatures")
	cosign := Cosign{Binary: binary, IdentityRegexp: ".*", Issuer: "https://issuer.example"}
	err := cosign.VerifyImage(context.Background(), "ghcr.io/example/app", "sha256:"+strings.Repeat("a", 64))
	if err == nil || !strings.Contains(err.Error(), "no matching signatures") || strings.Contains(err.Error(), "first line") {
		t.Fatalf("only the last line is reported: %v", err)
	}
	if err := cosign.VerifyBlob(context.Background(), []byte("manifest"), []byte("bundle")); err == nil {
		t.Fatal("a failing blob verification must be reported")
	}
}

func TestCosignVerifyBlobUsesTemporaryFilesAndCleansUp(t *testing.T) {
	binary, argsFile := fakeCosign(t, 0, "Verified OK")
	cosign := Cosign{Binary: binary, IdentityRegexp: ".*", Issuer: "https://issuer.example"}
	if err := cosign.VerifyBlob(context.Background(), []byte("manifest"), []byte("bundle")); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(argsFile)
	if !strings.Contains(string(args), "verify-blob") || !strings.Contains(string(args), "--bundle") {
		t.Fatalf("unexpected arguments:\n%s", args)
	}
	for _, line := range strings.Split(string(args), "\n") {
		if strings.HasSuffix(line, "bundle.json") {
			if _, err := os.Stat(line); !os.IsNotExist(err) {
				t.Fatalf("temporary bundle file %s must be removed", line)
			}
		}
	}
}

func TestCosignRefusesMalformedInputAndConfiguration(t *testing.T) {
	binary, argsFile := fakeCosign(t, 0, "Verified OK")
	cosign := Cosign{Binary: binary, IdentityRegexp: ".*", Issuer: "https://issuer.example"}
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, test := range [][2]string{
		{"ghcr.io/example/app; rm -rf /", digest}, {"--help", digest}, {"ghcr.io/example/app", "sha256:abc"},
		{"ghcr.io/example/app", digest + "x"}, {"", digest}, {"GHCR.io/Example", digest},
	} {
		if err := cosign.VerifyImage(context.Background(), test[0], test[1]); err == nil {
			t.Errorf("%v must be refused", test)
		}
	}
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("cosign must not even run for malformed input")
	}
	for _, bad := range []Cosign{{}, {Binary: binary}, {Binary: binary, IdentityRegexp: ".*"}, {Binary: binary, IdentityRegexp: "(", Issuer: "x"}} {
		if err := bad.VerifyImage(context.Background(), "ghcr.io/example/app", digest); err == nil {
			t.Errorf("%+v must be refused", bad)
		}
	}
}

func TestCosignTimesOut(t *testing.T) {
	directory := t.TempDir()
	binary := filepath.Join(directory, "cosign")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nsleep 5\n"), 0o700); err != nil { //nolint:gosec // test helper must be executable
		t.Fatal(err)
	}
	cosign := Cosign{Binary: binary, IdentityRegexp: ".*", Issuer: "x", Timeout: 100 * time.Millisecond}
	err := cosign.VerifyImage(context.Background(), "ghcr.io/example/app", "sha256:"+strings.Repeat("a", 64))
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("a hanging verification must time out: %v", err)
	}
	missing := Cosign{Binary: filepath.Join(directory, "missing"), IdentityRegexp: ".*", Issuer: "x"}
	if err := missing.VerifyImage(context.Background(), "ghcr.io/example/app", "sha256:"+strings.Repeat("a", 64)); err == nil {
		t.Fatal("a missing cosign binary must be reported")
	}
}
