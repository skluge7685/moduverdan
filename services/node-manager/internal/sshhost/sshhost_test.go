package sshhost

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

type pipeDialer struct {
	config *ssh.ServerConfig
	calls  atomic.Int32
}

type failingDialer struct{}

func (failingDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("connection refused")
}

type stalledDialer struct{}

func (stalledDialer) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	context.AfterFunc(ctx, func() { _ = server.Close() })
	return client, nil
}

func (d *pipeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" || address != "192.0.2.3:2222" {
		return nil, errors.New("unexpected target")
	}
	d.calls.Add(1)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	go func() {
		defer func() { _ = listener.Close() }()
		server, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = server.Close() }()
		conn, channels, requests, err := ssh.NewServerConn(server, d.config)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		go ssh.DiscardRequests(requests)
		for ch := range channels {
			_ = ch.Reject(ssh.Prohibited, "no sessions")
		}
	}()
	client, err := (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
	if err != nil {
		_ = listener.Close()
	}
	return client, err
}

func fixture(t *testing.T) (*Connector, target.Destination, string, *atomic.Int32) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	authCalls := &atomic.Int32{}
	config := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			authCalls.Add(1)
			if string(password) != "test-password" {
				return nil, errors.New("invalid password")
			}
			return nil, nil
		},
	}
	config.AddHostKey(signer)
	p, err := target.NewPolicy(
		[]netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
		[]netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")},
		[]netip.Prefix{netip.MustParsePrefix("10.43.0.0/16")},
	)
	if err != nil {
		t.Fatal(err)
	}
	dest, err := p.Resolve(context.Background(), nil, "192.0.2.3", 2222)
	if err != nil {
		t.Fatal(err)
	}
	return &Connector{dialer: &pipeDialer{config: config}}, dest, ssh.FingerprintSHA256(signer.PublicKey()), authCalls
}

func timed(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestObserveDoesNotAuthenticate(t *testing.T) {
	c, dest, want, authCalls := fixture(t)
	got, err := c.Observe(timed(t), dest)
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	if authCalls.Load() != 0 {
		t.Fatal("sent credential before confirmation")
	}
}

func TestConnectPinsHostBeforeSendingCredentials(t *testing.T) {
	c, dest, fingerprint, authCalls := fixture(t)
	_, _, wrong, _ := fixture(t)
	if _, err := c.Connect(timed(t), dest, "admin", wrong, ssh.Password("test-password")); err == nil {
		t.Fatal("accepted changed host key")
	}
	if authCalls.Load() != 0 {
		t.Fatal("sent credentials to a changed host")
	}
	client, err := c.Connect(timed(t), dest, "admin", fingerprint, ssh.Password("test-password"))
	if err != nil {
		t.Fatal(err)
	}
	if authCalls.Load() != 1 {
		t.Fatal("expected exactly one credential attempt")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestConnectRejectsInvalidInputBeforeDial(t *testing.T) {
	c, dest, fingerprint, _ := fixture(t)
	dialer := c.dialer.(*pipeDialer)
	for _, tc := range []struct {
		name        string
		dest        target.Destination
		user, key   string
		auth        ssh.AuthMethod
		contextFunc func() context.Context
	}{
		{"unconfirmed host", dest, "admin", "", ssh.Password("x"), func() context.Context { return timed(t) }},
		{"bad fingerprint", dest, "admin", "SHA256:abc", ssh.Password("x"), func() context.Context { return timed(t) }},
		{"no auth", dest, "admin", fingerprint, nil, func() context.Context { return timed(t) }},
		{"invalid user", dest, "admin\nx", fingerprint, ssh.Password("x"), func() context.Context { return timed(t) }},
		{"unvalidated target", target.Destination{}, "admin", fingerprint, ssh.Password("x"), func() context.Context { return timed(t) }},
		{"no deadline", dest, "admin", fingerprint, ssh.Password("x"), context.Background},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.Connect(tc.contextFunc(), tc.dest, tc.user, tc.key, tc.auth); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
	if dialer.calls.Load() != 0 {
		t.Fatal("invalid input reached the network")
	}
}

func TestCancellationClosesConnection(t *testing.T) {
	c, dest, fingerprint, _ := fixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	client, err := c.Connect(ctx, dest, "admin", fingerprint, ssh.Password("test-password"))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	done := make(chan struct{})
	go func() {
		_ = client.client.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("connection not closed on cancellation")
	}
	_ = client.Close()
}

func TestFailedAuthenticationCanBeRetried(t *testing.T) {
	c, dest, fingerprint, calls := fixture(t)
	if _, err := c.Connect(timed(t), dest, "admin", fingerprint, ssh.Password("wrong")); err == nil {
		t.Fatal("accepted incorrect credentials")
	}
	client, err := c.Connect(timed(t), dest, "admin", fingerprint, ssh.Password("test-password"))
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("expected one authentication attempt per connection")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSessionsRequireAnAuthenticatedConnection(t *testing.T) {
	var unconnected Client
	if _, err := unconnected.NewSession(); err == nil {
		t.Fatal("unconnected client opened a session")
	}
	c, dest, fingerprint, _ := fixture(t)
	client, err := c.Connect(timed(t), dest, "admin", fingerprint, ssh.Password("test-password"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if _, err := client.NewSession(); err == nil {
		t.Fatal("server's rejection of the session was ignored")
	}
}

func TestObservationFailsOnNetworkErrorAndTimeout(t *testing.T) {
	_, dest, _, _ := fixture(t)
	c := &Connector{dialer: failingDialer{}}
	if _, err := c.Observe(timed(t), dest); err == nil {
		t.Fatal("accepted a failed connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	c.dialer = stalledDialer{}
	if _, err := c.Observe(ctx, dest); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
	if _, err := c.Observe(ctx, dest); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected expired context error, got %v", err)
	}
}
