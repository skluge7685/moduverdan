package enroll

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

var errConnectRefused = errors.New("connection refused")

// recordingConnector records how it was called and always fails, so tests never need a live SSH session.
type recordingConnector struct {
	calls       int
	user        string
	fingerprint string
}

func (c *recordingConnector) Connect(_ context.Context, _ target.Destination, user, fingerprint string, _ ssh.AuthMethod) (*sshhost.Client, error) {
	c.calls++
	c.user, c.fingerprint = user, fingerprint
	return nil, errConnectRefused
}

// The cleanup script is one long shell line; a syntax error would only surface on a host.
func TestCleanupCommandIsValidShell(t *testing.T) {
	if out, err := exec.Command("sh", "-n", "-c", cleanupCommand).CombinedOutput(); err != nil {
		t.Fatalf("cleanup command does not parse: %v: %s", err, out)
	}
}

// testHost returns a valid Host whose Auth cleanup increments cleaned.
func testHost(cleaned *int) Host {
	return Host{
		Name:        "modurivon-2",
		Role:        "agent",
		Address:     netip.MustParseAddr("192.0.2.3"),
		User:        "admin",
		Fingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		Auth: func() (ssh.AuthMethod, func(), error) {
			return ssh.Password("unused"), func() { *cleaned++ }, nil
		},
	}
}

// makeBundle lays out the bootstrap files under a relative directory inside the package.
func makeBundle(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp(".", "bundle-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	files := map[string]string{
		"scripts/k3s/bootstrap.sh":                                   "#!/bin/sh\n",
		"deploy/k3s/values.yaml":                                     "a: 1\n",
		"services/node-manager/internal/preflight/host-preflight.sh": "#!/bin/sh\n",
		"secret.txt": "not part of the bundle",
	}
	for rel, body := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "scripts/k3s/bootstrap.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bootstrap.sh", filepath.Join(root, "scripts/k3s/link.sh")); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestInstallRejectsInvalidInputBeforeConnecting(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*Host)
		apiName  string
		registry string
		token    string
	}{
		{name: "node name", mutate: func(h *Host) { h.Name = "Modurivon_2" }, apiName: "api.example", token: "tok"},
		{name: "missing address", mutate: func(h *Host) { h.Address = netip.Addr{} }, apiName: "api.example", token: "tok"},
		{name: "API name", apiName: "-api", token: "tok"},
		{name: "registry host", apiName: "api.example", registry: "bad host", token: "tok"},
		{name: "empty token", apiName: "api.example"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cleaned := 0
			host := testHost(&cleaned)
			if tc.mutate != nil {
				tc.mutate(&host)
			}
			connector := &recordingConnector{}
			installer := Installer{Connector: connector, BundleDir: "no-such-bundle", APIName: tc.apiName, RegistryHost: tc.registry}
			if err := installer.Install(context.Background(), host, tc.token); err == nil {
				t.Fatal("Install returned nil for invalid input")
			}
			if connector.calls != 0 || cleaned != 0 {
				t.Fatalf("connected %d times and touched the credential %d times; want none", connector.calls, cleaned)
			}
		})
	}
}

func TestInstallReportsMissingBundleBeforeConnecting(t *testing.T) {
	cleaned := 0
	connector := &recordingConnector{}
	installer := Installer{Connector: connector, BundleDir: "no-such-bundle", APIName: "api.example"}
	err := installer.Install(context.Background(), testHost(&cleaned), "tok")
	if err == nil || !strings.Contains(err.Error(), "read bootstrap bundle") {
		t.Fatalf("Install error = %v, want bundle read failure", err)
	}
	if connector.calls != 0 {
		t.Fatal("Install connected before the bundle was read")
	}
}

func TestInstallReleasesCredentialWhenSSHFails(t *testing.T) {
	root := makeBundle(t)
	t.Run("credential unavailable", func(t *testing.T) {
		connector := &recordingConnector{}
		host := Host{
			Name: "modurivon-2", Role: "agent", Address: netip.MustParseAddr("192.0.2.3"),
			Auth: func() (ssh.AuthMethod, func(), error) { return nil, nil, errors.New("vault sealed") },
		}
		err := Installer{Connector: connector, BundleDir: root, APIName: "api.example"}.Install(context.Background(), host, "tok")
		if err == nil || !strings.Contains(err.Error(), "prepare SSH credential") || !strings.Contains(err.Error(), "vault sealed") {
			t.Fatalf("Install error = %v, want credential failure", err)
		}
		if connector.calls != 0 {
			t.Fatal("connected without a credential")
		}
	})
	t.Run("connect fails", func(t *testing.T) {
		cleaned := 0
		connector := &recordingConnector{}
		err := Installer{Connector: connector, BundleDir: root, APIName: "api.example"}.Install(context.Background(), testHost(&cleaned), "tok")
		if !errors.Is(err, errConnectRefused) || !strings.Contains(err.Error(), "SSH connect") {
			t.Fatalf("Install error = %v, want wrapped connect failure", err)
		}
		if connector.user != "admin" || connector.fingerprint != testHost(&cleaned).Fingerprint {
			t.Fatalf("connector got user %q fingerprint %q; want the pinned values", connector.user, connector.fingerprint)
		}
		if cleaned != 1 {
			t.Fatalf("credential cleanup ran %d times, want 1", cleaned)
		}
	})
}

func TestCleanupRejectsInvalidHostBeforeConnecting(t *testing.T) {
	cleaned := 0
	host := testHost(&cleaned)
	host.Address = netip.Addr{}
	connector := &recordingConnector{}
	if err := (Installer{Connector: connector}).Cleanup(context.Background(), host); err == nil {
		t.Fatal("Cleanup returned nil for an invalid address")
	}
	host = testHost(&cleaned)
	host.Name = "-bad"
	if err := (Installer{Connector: connector}).Cleanup(context.Background(), host); err == nil {
		t.Fatal("Cleanup returned nil for an invalid name")
	}
	if connector.calls != 0 || cleaned != 0 {
		t.Fatalf("connected %d times; want none", connector.calls)
	}
}

func TestCleanupReleasesCredentialWhenConnectFails(t *testing.T) {
	cleaned := 0
	connector := &recordingConnector{}
	err := (Installer{Connector: connector}).Cleanup(context.Background(), testHost(&cleaned))
	if !errors.Is(err, errConnectRefused) {
		t.Fatalf("Cleanup error = %v, want connect failure", err)
	}
	if cleaned != 1 {
		t.Fatalf("credential cleanup ran %d times, want 1", cleaned)
	}
}

func TestBundleContainsOnlyBootstrapFilesAndToken(t *testing.T) {
	root := makeBundle(t)
	archive, err := Installer{BundleDir: root}.bundle("tok-123")
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	bodies := map[string]string{}
	modes := map[string]int64{}
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		bodies[header.Name] = string(body)
		modes[header.Name] = header.Mode
	}
	names := make([]string, 0, len(bodies))
	for name := range bodies {
		names = append(names, name)
	}
	sort.Strings(names)
	want := []string{
		"deploy/k3s/values.yaml",
		"scripts/k3s/bootstrap.sh",
		"services/node-manager/internal/preflight/host-preflight.sh",
		"token",
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("archive entries = %v, want %v", names, want)
	}
	if bodies["token"] != "tok-123" || modes["token"] != 0o600 {
		t.Fatalf("token entry = %q mode %o, want the token with mode 600", bodies["token"], modes["token"])
	}
	if modes["scripts/k3s/bootstrap.sh"] != 0o755 {
		t.Fatalf("bootstrap.sh mode = %o, want 755", modes["scripts/k3s/bootstrap.sh"])
	}
}

func TestRemoteCommandPinsAgentArgumentsWithoutToken(t *testing.T) {
	cleaned := 0
	host := testHost(&cleaned)
	command := Installer{APIName: "api.example", RegistryHost: "registry.example"}.remoteCommand(host)
	for _, want := range []string{
		"umask 077", "--api-name api.example", "--server https://api.example:6443",
		"--token-file token", "--node-name modurivon-2", "--node-ip 192.0.2.3", "--registry registry.example",
	} {
		if !strings.Contains(command, want) {
			t.Fatalf("command %q does not contain %q", command, want)
		}
	}
	if strings.Contains(Installer{APIName: "api.example"}.remoteCommand(host), "--registry") {
		t.Fatal("registry flag was passed without a registry host")
	}
	server := host
	server.Role = "server"
	if command := (Installer{APIName: "api.example"}).remoteCommand(server); !strings.Contains(command, "--role server") ||
		!strings.Contains(command, "--token-file token") || strings.Contains(command, "--role agent") {
		t.Fatalf("server command %q does not pass --role server with the token file", command)
	}
	host.Labels = map[string]string{"moduverdan.io/zone": "zone-a", "moduverdan.io/storage": "ssd"}
	if command := (Installer{APIName: "api.example"}).remoteCommand(host); !strings.Contains(command,
		"--label moduverdan.io/storage=ssd --label moduverdan.io/zone=zone-a") {
		t.Fatalf("command %q does not pass sorted --label flags", command)
	}
}

func TestInstallRejectsUnknownRole(t *testing.T) {
	cleaned := 0
	host := testHost(&cleaned)
	host.Role = "control"
	err := Installer{APIName: "api.example", BundleDir: t.TempDir()}.Install(context.Background(), host, "K10::token")
	if err == nil || !strings.Contains(err.Error(), "agent or server") {
		t.Fatalf("Install error = %v, want role rejection", err)
	}
}

func TestLimitedWriterKeepsOnlyTheFirstBytes(t *testing.T) {
	var buf bytes.Buffer
	w := &limitedWriter{buf: &buf, limit: 8}
	for _, chunk := range []string{"abcdef", "ghijkl", "mnop"} {
		n, err := w.Write([]byte(chunk))
		if err != nil || n != len(chunk) {
			t.Fatalf("Write(%q) = %d, %v; want the full length", chunk, n, err)
		}
	}
	if buf.String() != "abcdefgh" {
		t.Fatalf("buffer = %q, want the first 8 bytes", buf.String())
	}
}
