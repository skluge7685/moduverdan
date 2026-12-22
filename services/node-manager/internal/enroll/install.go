package enroll

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

// bundlePaths are the repository files bootstrap.sh needs on the node. The
// layout must match the repository because the script resolves its own root.
var bundlePaths = []string{"scripts/k3s", "deploy/k3s", "services/node-manager/internal/preflight/host-preflight.sh"}

var (
	nodeNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	apiNamePattern  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
)

// SSHConnector is the pinned SSH connector used for node enrollment.
type SSHConnector interface {
	Connect(ctx context.Context, dest target.Destination, user, fingerprint string, auth ssh.AuthMethod) (*sshhost.Client, error)
}

// Host is a validated, pinned SSH target for one node.
type Host struct {
	Name        string
	Role        string
	Address     netip.Addr
	Destination target.Destination
	User        string
	Fingerprint string
	// Labels are passed to bootstrap as --label. The registry validates keys and
	// values, so they contain no shell metacharacters.
	Labels map[string]string
	// Auth returns fresh credentials and a cleanup func that clears any
	// plaintext copy once the connection has been established.
	Auth func() (ssh.AuthMethod, func(), error)
}

// Installer runs bootstrap.sh on a node over SSH. The join token travels inside
// the streamed archive, never on the command line or in logs.
type Installer struct {
	Connector    SSHConnector
	BundleDir    string
	APIName      string
	RegistryHost string
}

// Install copies the bootstrap bundle and token to a private temporary
// directory on the node, runs the agent bootstrap, and removes the directory.
func (i Installer) Install(ctx context.Context, host Host, token string) error {
	if !nodeNamePattern.MatchString(host.Name) || !host.Address.IsValid() || !apiNamePattern.MatchString(i.APIName) {
		return errors.New("invalid node or API name")
	}
	if i.RegistryHost != "" && !apiNamePattern.MatchString(i.RegistryHost) {
		return errors.New("invalid registry host")
	}
	if host.Role != "agent" && host.Role != "server" {
		return errors.New("node role must be agent or server")
	}
	if token == "" {
		return errors.New("join token is required")
	}
	archive, err := i.bundle(token)
	if err != nil {
		return err
	}
	return i.runRemote(ctx, host, archive, i.remoteCommand(host), "bootstrap")
}

// Cleanup removes K3s from the node: the packaged uninstall scripts, then stale
// runtime mounts and state. Enrollment calls it to clear an earlier failed run,
// and decommission calls it to remove the agent from a node being retired.
func (i Installer) Cleanup(ctx context.Context, host Host) error {
	if !nodeNamePattern.MatchString(host.Name) || !host.Address.IsValid() {
		return errors.New("invalid node name")
	}
	return i.runRemote(ctx, host, nil, cleanupCommand, "cleanup")
}

// cleanupCommand runs the packaged uninstall scripts when they exist, then removes
// everything K3s and scripts/k3s/bootstrap.sh leave on the host: runtime mounts,
// state, configuration, data, CNI and flannel interfaces, and the files bootstrap
// writes. It fails when any of those paths is still present. Kernel modules and
// sysctl values loaded into the running kernel stay until the next reboot.
const cleanupCommand = `set -eu; ` +
	`for uninstall in /usr/local/bin/k3s-agent-uninstall.sh /usr/local/bin/k3s-uninstall.sh; do ` +
	`if [ -x "$uninstall" ]; then "$uninstall"; fi; done; ` +
	`for path in /run/k3s /run/containerd /run/flannel; do ` +
	`for m in $(awk '{print $5}' /proc/self/mountinfo | grep -E "^$path(/|$)" | sort -r); do umount -l "$m"; done; ` +
	`rm -rf "$path"; done; ` +
	`for link in cni0 flannel.1 flannel-wg flannel-wg-v6; do ` +
	`if ip link show "$link" >/dev/null 2>&1; then ip link delete "$link"; fi; done; ` +
	`rm -f /etc/systemd/system/k3s.service /etc/systemd/system/k3s.service.env ` +
	`/etc/systemd/system/k3s-agent.service /etc/systemd/system/k3s-agent.service.env ` +
	`/etc/sysctl.d/90-moduverdan.conf /etc/modules-load.d/moduverdan.conf /etc/tmpfiles.d/moduverdan-kmsg.conf; ` +
	`rm -rf /usr/local/bin/k3s /etc/rancher /var/lib/rancher /var/lib/kubelet /var/lib/cni /etc/cni /opt/cni ` +
	`/var/log/pods /var/log/containers; ` +
	`systemctl daemon-reload; ` +
	`left=""; for path in /usr/local/bin/k3s /etc/rancher /var/lib/rancher /var/lib/kubelet /var/lib/cni ` +
	`/etc/cni /opt/cni /run/k3s /run/containerd /run/flannel /etc/systemd/system/k3s.service ` +
	`/etc/systemd/system/k3s-agent.service /etc/sysctl.d/90-moduverdan.conf /etc/modules-load.d/moduverdan.conf; do ` +
	`if [ -e "$path" ] || [ -L "$path" ]; then echo "left behind: $path" >&2; left=1; fi; done; ` +
	`[ -z "$left" ]`

// runRemote streams stdin to one remote command over a pinned SSH connection.
func (i Installer) runRemote(ctx context.Context, host Host, stdin []byte, command, label string) error {
	auth, cleanup, err := host.Auth()
	if err != nil {
		return fmt.Errorf("prepare SSH credential: %w", err)
	}
	defer cleanup()
	client, err := i.Connector.Connect(ctx, host.Destination, host.User, host.Fingerprint, auth)
	if err != nil {
		return fmt.Errorf("SSH connect: %w", err)
	}
	defer func() { _ = client.Close() }()
	session, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("open SSH session: %w", err)
	}
	defer func() { _ = session.Close() }()
	var stderr bytes.Buffer
	session.Stdin = bytes.NewReader(stdin)
	session.Stderr = &limitedWriter{buf: &stderr, limit: 512}
	session.Stdout = io.Discard
	if err := session.Run(command); err != nil {
		return fmt.Errorf("%s failed: %w: %s", label, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (i Installer) remoteCommand(host Host) string {
	args := []string{
		"./scripts/k3s/bootstrap.sh", "--api-name", i.APIName, "--role", host.Role,
		"--server", "https://" + i.APIName + ":6443", "--token-file", "token",
		"--node-name", host.Name, "--node-ip", host.Address.String(),
	}
	if i.RegistryHost != "" {
		args = append(args, "--registry", i.RegistryHost)
	}
	keys := make([]string, 0, len(host.Labels))
	for key := range host.Labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "--label", key+"="+host.Labels[key])
	}
	return strings.Join([]string{
		"set -eu",
		"umask 077",
		"install -d -m 700 /run/moduverdan",
		`d=$(mktemp -d /run/moduverdan/enroll.XXXXXX)`,
		`trap 'rm -rf "$d"' EXIT`,
		`tar -xzf - -C "$d"`,
		`cd "$d"`,
		strings.Join(args, " "),
	}, "; ")
}

// bundle builds the archive: the bootstrap files plus the token file.
func (i Installer) bundle(token string) ([]byte, error) {
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	for _, rel := range bundlePaths {
		root := filepath.Join(i.BundleDir, filepath.FromSlash(rel))
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			name, err := filepath.Rel(i.BundleDir, path)
			if err != nil {
				return err
			}
			return addFile(tw, filepath.ToSlash(name), path, info.Mode().Perm())
		})
		if err != nil {
			return nil, fmt.Errorf("read bootstrap bundle %s: %w", rel, err)
		}
	}
	header := &tar.Header{Name: "token", Mode: 0o600, Size: int64(len(token)), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(header); err != nil {
		return nil, err
	}
	if _, err := io.WriteString(tw, token); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// addFile reads a bundle file that the build placed under BundleDir; the path is never user input.
func addFile(tw *tar.Writer, name, path string, mode fs.FileMode) error {
	data, err := os.ReadFile(path) //nolint:gosec // G304: bundle paths come from the build's bootstrap directory

	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: int64(mode), Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err = tw.Write(data)
	return err
}

type limitedWriter struct {
	buf   *bytes.Buffer
	limit int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if room := w.limit - w.buf.Len(); room > 0 {
		if len(p) > room {
			w.buf.Write(p[:room])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}
