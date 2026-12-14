# ADR 0007: Configurable addressing

- Status: Accepted
- Date: 2026-12-14

## Context

The platform runs on one node today and on several nodes later. Any address that is spelled out in code, an
image or a chart (localhost, an IP, a node name, a host name) ties a service to one machine and breaks when
a workload moves, a node is replaced or the platform is installed under another domain.

## Decision

- No address is built into a deployment. The public domain (or explicit hosts), the namespaces and the image
  registry are Helm values; the gateway and module backends are configured through environment variables.
- Services reach each other through Kubernetes Service DNS names, never through a node or pod address.
- A service started without `PLATFORM_ENV=development` runs as production: every address must be set and
  `localhost`, loopback and IP literals are refused at start-up. Only development fills in local defaults.
- Pods resolve the public host names to the ingress controller through a cluster DNS rewrite, so OIDC
  discovery and callbacks work from inside the cluster and do not depend on routing back to a node's own
  address.
- The Kubernetes API is reached through one stable name that every node joins through.
- `scripts/check-charts.sh` enforces this in CI: each chart is rendered with two domains, every host must
  belong to the configured domain or be a cluster service, and no rendering may contain `localhost` or an IP
  literal.

## Consequences

Installing under another domain is a values change. A misconfigured production deployment fails at start
instead of quietly working against the wrong address. The Docker Compose stack stays a development
convenience (`DEV_HOST`) and is not a deployment target.
