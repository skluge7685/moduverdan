package preflight

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

var fixtureIDs = []string{
	"os", "architecture", "privileges", "cpu", "memory", "disk",
	"virtualization", "cgroups", "swap", "kernel-overlay", "kernel-br_netfilter",
	"dev-kmsg", "kernel-wireguard", "time-sync", "hostname", "machine-id",
	"port-6443", "port-10250", "port-80", "port-443", "existing-k3s",
	"api-name", "api-reachability", "reach-github.com", "reach-update.k3s.io", "registry-reachability",
	"host-clock", "runtime-state",
}

func hostOutput(failedID string) string {
	var out strings.Builder
	failures := 0
	for _, id := range fixtureIDs {
		status := "pass"
		if id == failedID {
			status = "fail"
			failures++
		}
		detail := "checked"
		if id == "host-clock" && status == "pass" {
			detail = fmt.Sprint(time.Now().Unix())
		}
		fmt.Fprintf(&out, "%s %s %s\n", status, id, detail)
	}
	fmt.Fprintf(&out, "\n%d failure(s), 0 warning(s)\n", failures)
	return out.String()
}

type testServer struct {
	client *ssh.Client
	seen   chan string
}

type failedCloseClient struct{ *ssh.Client }

func (c failedCloseClient) Close() error {
	_ = c.Client.Close()
	return errors.New("close failed")
}

func startServer(t *testing.T, output string, exitCode uint32) *testServer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 1)
	go func() {
		defer func() { _ = listener.Close() }()
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = raw.Close() }()
		conn, channels, requests, err := ssh.NewServerConn(raw, config)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			ch, reqs, err := incoming.Accept()
			if err != nil {
				continue
			}
			for request := range reqs {
				var payload struct{ Command string }
				if request.Type != "exec" || ssh.Unmarshal(request.Payload, &payload) != nil {
					_ = request.Reply(false, nil)
					continue
				}
				_ = request.Reply(true, nil)
				script, _ := io.ReadAll(io.LimitReader(ch, 128*1024))
				seen <- payload.Command + "\n" + string(script)
				_, _ = io.WriteString(ch, output)
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{exitCode}))
				_ = ch.Close()
				break
			}
		}
	}()
	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, chans, reqs, err := ssh.NewClientConn(raw, listener.Addr().String(), &ssh.ClientConfig{
		User: "test", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()),
	})
	if err != nil {
		t.Fatal(err)
	}
	client := ssh.NewClient(conn, chans, reqs)
	t.Cleanup(func() { _ = client.Close() })
	return &testServer{client: client, seen: seen}
}

func deadline(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestCollectRunsSharedScriptAndKeepsMissingChecksBlocked(t *testing.T) {
	server := startServer(t, hostOutput(""), 0)
	checks, err := collect(deadline(t), server.client, "agent", "api.cluster.example", "registry.example", false)
	if err != nil {
		t.Fatal(err)
	}
	commandAndScript := <-server.seen
	if !strings.HasPrefix(commandAndScript, "env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C bash --noprofile --norc -s -- --role agent --api-name api.cluster.example --registry registry.example --enrollment\n") ||
		!strings.Contains(commandAndScript, "kernel-br_netfilter") {
		t.Fatal("collector did not send the shared script with fixed arguments")
	}
	if err := Assess(Report{Role: "agent", ObservedAt: time.Now(), Checks: checks}, time.Now()); err == nil {
		t.Fatal("incomplete host-only report was approved")
	}
}

func TestRunClosesConnectionAndReturnsOnlyObservedEvidence(t *testing.T) {
	server := startServer(t, hostOutput(""), 0)
	report, err := run(deadline(t), "agent", "api.cluster.example", "registry.example", false, func() (sessionClient, error) {
		return server.client, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Role != "agent" || len(report.Checks) < 2 ||
		report.Checks[0].ID != "ssh-reachability" || report.Checks[1].ID != "ssh-host-key" {
		t.Fatalf("unexpected report: %#v", report)
	}
	if err := Assess(report, time.Now()); err == nil {
		t.Fatal("approved incomplete report")
	}
	if _, err := server.client.NewSession(); err == nil {
		t.Fatal("SSH connection was not closed after preflight")
	}
}

func TestRunRejectsExternalServerBeforeConnecting(t *testing.T) {
	connected := false
	_, err := run(deadline(t), "server", "api.example", "registry.example", true, func() (sessionClient, error) {
		connected = true
		return nil, errors.New("must not connect")
	})
	if err == nil || connected {
		t.Fatal("external server was not rejected before connecting")
	}
}

func TestRunRejectsInvalidConfigurationBeforeConnecting(t *testing.T) {
	connected := false
	connect := func() (sessionClient, error) {
		connected = true
		return nil, errors.New("must not connect")
	}
	for _, tc := range []struct {
		ctx       context.Context
		role, api string
	}{
		{deadline(t), "invalid", "api.example"},
		{deadline(t), "agent", "api.example;command"},
		{context.Background(), "agent", "api.example"},
	} {
		if _, err := run(tc.ctx, tc.role, tc.api, "registry.example", false, connect); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	if connected {
		t.Fatal("connected before validating configuration")
	}
}

func TestRunSurfacesConnectionAndCleanupFailures(t *testing.T) {
	ctx := deadline(t)
	_, err := Run(ctx, nil, target.Destination{}, "admin", "", ssh.Password("unused"), "agent", "api.example", "registry.example", false)
	if err == nil {
		t.Fatal("nil connector accepted")
	}
	_, err = Run(ctx, sshhost.NewConnector(), target.Destination{}, "admin", "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", ssh.Password("unused"), "agent", "api.example", "registry.example", false)
	if err == nil {
		t.Fatal("unvalidated destination accepted")
	}
	if _, err := run(ctx, "agent", "api.example", "registry.example", false, func() (sessionClient, error) {
		return nil, errors.New("connection failed")
	}); err == nil {
		t.Fatal("connection failure ignored")
	}
	server := startServer(t, hostOutput(""), 0)
	if _, err := run(ctx, "agent", "api.example", "registry.example", false, func() (sessionClient, error) {
		return failedCloseClient{server.client}, nil
	}); err == nil || !strings.Contains(err.Error(), "close failed") {
		t.Fatalf("cleanup failure ignored: %v", err)
	}
	server = startServer(t, "", 2)
	if _, err := run(ctx, "agent", "api.example", "registry.example", false, func() (sessionClient, error) {
		return server.client, nil
	}); err == nil {
		t.Fatal("remote preflight failure ignored")
	}
}

func TestCollectReportsHostFailures(t *testing.T) {
	server := startServer(t, hostOutput("kernel-wireguard"), 1)
	checks, err := collect(deadline(t), server.client, "agent", "api.cluster.example", "registry.example", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		if check.ID == "host-prerequisites" && check.Status == Fail {
			return
		}
	}
	t.Fatal("failed kernel check did not block host prerequisites")
}

func TestCollectBlocksWarningsInUnmappedHostChecks(t *testing.T) {
	output := strings.Replace(hostOutput(""), "pass kernel-wireguard checked", "warn kernel-wireguard unavailable", 1)
	output = strings.Replace(output, "0 warning(s)", "1 warning(s)", 1)
	server := startServer(t, output, 0)
	checks, err := collect(deadline(t), server.client, "agent", "api.cluster.example", "registry.example", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		if check.ID == "host-prerequisites" && check.Status == Fail {
			return
		}
	}
	t.Fatal("unverified WireGuard did not block host prerequisites")
}

func TestCollectRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name, role, host string
		ctx              context.Context
	}{
		{"role", "invalid", "api.example", deadline(t)},
		{"shell injection", "agent", "api.example;touch", deadline(t)},
		{"IP API", "agent", "192.0.2.1", deadline(t)},
		{"missing deadline", "agent", "api.example", context.Background()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := startServer(t, hostOutput(""), 0)
			if _, err := collect(tc.ctx, server.client, tc.role, tc.host, "registry.example", false); err == nil {
				t.Fatal("invalid input accepted")
			}
		})
	}
	if _, err := Collect(deadline(t), nil, "agent", "api.example", "registry.example", false); err == nil {
		t.Fatal("nil client accepted")
	}
}

func TestCollectLimitsRemoteOutput(t *testing.T) {
	server := startServer(t, strings.Repeat("x", outputLimit+1), 0)
	if _, err := collect(deadline(t), server.client, "agent", "api.example", "registry.example", false); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected output limit error, got %v", err)
	}
}

func TestCollectRejectsUnexpectedRemoteExitAndCancellation(t *testing.T) {
	server := startServer(t, "", 2)
	if _, err := collect(deadline(t), server.client, "agent", "api.example", "registry.example", false); err == nil {
		t.Fatal("unexpected remote exit accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := collect(ctx, server.client, "agent", "api.example", "registry.example", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestParseHostReportRejectsIncompleteOrForgedOutput(t *testing.T) {
	valid := hostOutput("")
	for _, output := range []string{
		"",
		strings.Replace(valid, "pass os checked\n", "", 1),
		strings.Replace(valid, "pass os checked\n", "pass os checked\npass os again\n", 1),
		strings.Replace(valid, "pass os checked", "maybe os checked", 1),
		strings.Replace(valid, "pass os checked", "pass os bad\x1bvalue", 1),
		strings.Replace(valid, "0 failure(s)", "1 failure(s)", 1),
		strings.Replace(valid, "pass os checked", "pass os "+strings.Repeat("x", 513), 1),
	} {
		if _, err := parseHostReport(output, 0, "agent", false, time.Now(), time.Now()); err == nil {
			t.Fatalf("accepted malformed report %q", output)
		}
	}
	if _, err := parseHostReport(valid, 1, "agent", false, time.Now(), time.Now()); err == nil {
		t.Fatal("accepted inconsistent exit status")
	}
	if _, err := parseHostReport(valid, 0, "server", false, time.Now(), time.Now()); err == nil {
		t.Fatal("server report missing etcd port checks was accepted")
	}
	server := strings.Replace(valid, "0 failure(s)", "pass port-2379 checked\npass port-2380 checked\n0 failure(s)", 1)
	if _, err := parseHostReport(server, 0, "server", false, time.Now(), time.Now()); err != nil {
		t.Fatalf("complete server report rejected: %v", err)
	}
}
