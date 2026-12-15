package preflight

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/target"
	"golang.org/x/crypto/ssh"
)

type sessionClient interface {
	sessionOpener
	Close() error
}

// Run connects to the already pinned destination and collects host evidence.
// The returned report is incomplete until trusted cluster-side checks are added.
func Run(ctx context.Context, connector *sshhost.Connector, dest target.Destination, user, fingerprint string, auth ssh.AuthMethod, role, apiName, registry string, external bool) (Report, error) {
	if connector == nil {
		return Report{}, errors.New("SSH connector is required")
	}
	return run(ctx, role, apiName, registry, external, func() (sessionClient, error) {
		return connector.Connect(ctx, dest, user, fingerprint, auth)
	})
}

func run(ctx context.Context, role, apiName, registry string, external bool, connect func() (sessionClient, error)) (report Report, err error) {
	if err := validateHostArguments(role, apiName, registry); err != nil {
		return Report{}, err
	}
	if external && role != "agent" {
		return Report{}, errors.New("external nodes must be agents")
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > time.Hour {
		return Report{}, errors.New("preflight requires a deadline within one hour")
	}
	observedAt := time.Now()
	client, err := connect()
	if err != nil {
		return Report{}, err
	}
	defer func() {
		if closeErr := client.Close(); closeErr != nil {
			report = Report{}
			err = errors.Join(err, fmt.Errorf("close preflight SSH connection: %w", closeErr))
		}
	}()
	checks, err := collect(ctx, client, role, apiName, registry, external)
	if err != nil {
		return Report{}, err
	}
	checks = append([]Check{
		{ID: "ssh-reachability", Status: Pass, Detail: "SSH connection established"},
		{ID: "ssh-host-key", Status: Pass, Detail: "confirmed host key matched"},
	}, checks...)
	return Report{Role: role, External: external, ObservedAt: observedAt, Checks: checks}, nil
}
