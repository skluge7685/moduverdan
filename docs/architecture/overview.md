# Architecture overview

Moduverdan hosts independently deployable applications ("modules") on K3s.
Platform services own platform concerns; module workloads remain isolated and
communicate asynchronously rather than calling one another.

## Service boundaries

| Component | Responsibility | Deployment boundary |
| --- | --- | --- |
| Gateway | TLS entry, routing, rate limits, OIDC integration points | Independent Go service / Traefik configuration |
| Web shell | Login experience, admin panel, manifest-driven navigation, isolated module embedding | React + TypeScript + Vite web deployment |
| Module manager | Manifest and signature validation, approval, installation, migrations, module inventory | Independent Go service and Kubernetes operator |
| Support | Diagnostics, module documentation, runbook discovery | Independent Go service |
| MCP | Authenticated, role-limited tools and audit | Independent Go service |
| Module frontend/backend | User interface and API for one module | Separate OCI images and Kubernetes workloads per module |

PostgreSQL stores platform metadata and separate schemas for modules. Each
module gets a dedicated database role with access only to its own schema.
JetStream carries versioned platform and module events. Consumers must be
idempotent. Explicitly approved database interfaces are the only exception to
event-based cross-module exchange.

## Trust boundaries

- Treat uploaded bundles, manifests, images, SQL migrations, events, and
  runbooks as untrusted until validated and approved.
- OIDC identity is authenticated at the platform boundary; authorization is
  enforced by APIs and services, not by hiding shell navigation.
- Module UIs are isolated when embedded. Backend services do not make
  module-to-module HTTP requests.
- Kubernetes NetworkPolicies and database grants enforce workload and data
  boundaries independently of application conventions.
- Secrets are delivered by the deployment environment and are never stored in
  manifests, images, source control, or logs.

## Deployment path

Node 1 is the initial development and K3s test node, not an HA cluster. The
operator will run idempotent host preflight and join operations; Kubernetes
places workloads using resource requests, capacity, and distribution rules.
The HA transition requires additional nodes, a documented quorum plan, and
successful PostgreSQL and JetStream restore drills before production use.

## Initial implementation status

The current vertical slice includes the gateway, OIDC login flow, PostgreSQL
module inventory and transactional JetStream outbox, reference module backend
and frontend, and a web shell with admin approval. Local development uses
Docker Compose for PostgreSQL, NATS, and Keycloak. The platform services deploy
to K3s with one Helm chart per service (`deploy/helm/`), verified on a
throw-away cluster by `scripts/k8s-smoke.sh`: TLS and routing through Traefik,
OIDC login, network policies and the Playwright suite. Module approval
records metadata and publishes a versioned event; it does not yet schedule or
deploy module OCI workloads from a bundle. Installing K3s on Node 1 itself, node
enrollment from the Administration, monitoring and the multi-node data tier
remain open. Track implementation and acceptance checks in
[`AI-INBOX.md`](../../AI-INBOX.md).
