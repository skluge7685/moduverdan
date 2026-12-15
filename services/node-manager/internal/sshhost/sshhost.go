// Package sshhost connects only to a validated, pinned enrollment target.
package sshhost

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

var errObserved = errors.New("host key observed; authentication not attempted")

type dialer interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}

type Connector struct {
	dialer dialer
}

func NewConnector() *Connector { return &Connector{dialer: &net.Dialer{}} }

// Observe obtains an untrusted fingerprint without sending any credential.
// The administrator must verify it independently before Connect.
func (c *Connector) Observe(ctx context.Context, dest target.Destination) (string, error) {
	var fingerprint string
	cfg := &ssh.ClientConfig{
		User: "host-key-observation",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fingerprint = ssh.FingerprintSHA256(key)
			return errObserved
		},
	}
	_, _, err := c.handshake(ctx, dest, cfg)
	if errors.Is(err, errObserved) && fingerprint != "" {
		return fingerprint, nil
	}
	if err == nil {
		return "", errors.New("SSH observation unexpectedly authenticated")
	}
	return "", err
}

type Client struct {
	client *ssh.Client
	stop   func() bool
}

func (c *Client) Close() error {
	c.stop()
	return c.client.Close()
}

func (c *Client) NewSession() (*ssh.Session, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("SSH client is not connected")
	}
	return c.client.NewSession()
}

// Connect accepts only an independently confirmed SHA256 fingerprint.
// Cancelling or expiring ctx closes the SSH connection, including active work.
func (c *Connector) Connect(ctx context.Context, dest target.Destination, user, fingerprint string, auth ssh.AuthMethod) (*Client, error) {
	if user == "" || len(user) > 256 || strings.ContainsAny(user, "\x00\r\n") {
		return nil, errors.New("invalid SSH user")
	}
	if auth == nil {
		return nil, errors.New("SSH authentication is required")
	}
	if !ValidFingerprint(fingerprint) {
		return nil, errors.New("a confirmed SHA256 host fingerprint is required")
	}
	cfg := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{auth},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			actual := ssh.FingerprintSHA256(key)
			if subtle.ConstantTimeCompare([]byte(actual), []byte(fingerprint)) != 1 {
				return errors.New("SSH host key does not match the confirmed fingerprint")
			}
			return nil
		},
	}
	client, stop, err := c.handshake(ctx, dest, cfg)
	if err != nil {
		return nil, err
	}
	return &Client{client: client, stop: stop}, nil
}

// ValidFingerprint accepts canonical SHA256 SSH fingerprints.
func ValidFingerprint(fingerprint string) bool {
	if !strings.HasPrefix(fingerprint, "SHA256:") {
		return false
	}
	digest, err := base64.RawStdEncoding.Strict().DecodeString(strings.TrimPrefix(fingerprint, "SHA256:"))
	return err == nil && len(digest) == sha256.Size
}

func (c *Connector) handshake(ctx context.Context, dest target.Destination, cfg *ssh.ClientConfig) (*ssh.Client, func() bool, error) {
	address := dest.AddrPort()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > time.Hour {
		return nil, nil, errors.New("SSH operation requires a deadline within one hour")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !address.IsValid() || address.Port() == 0 {
		return nil, nil, errors.New("SSH destination is not validated")
	}
	raw, err := c.dialer.DialContext(ctx, "tcp", address.String())
	if err != nil {
		return nil, nil, fmt.Errorf("connect to SSH target: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	conn, chans, reqs, err := ssh.NewClientConn(raw, address.String(), cfg)
	if err != nil {
		stop()
		_ = raw.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("SSH handshake: %w", err)
	}
	if err := ctx.Err(); err != nil {
		stop()
		_ = conn.Close()
		return nil, nil, err
	}
	return ssh.NewClient(conn, chans, reqs), stop, nil
}
