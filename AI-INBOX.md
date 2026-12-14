# Moduverdan work queue

Work top to bottom unless a dependency requires otherwise. Keep an item until
all of its acceptance criteria are implemented and verified.

## Platform foundation

- [ ] **Treat moduverdan as the scaffold for a named real application**
  - Requirement: moduverdan is always the foundation. A real application gets
    its own name, and everything else (images, namespaces, hostnames, database
    names, release and package names, UI branding) derives from that name.
  - Acceptance: the application name is configured in one place; nothing
    outside that configuration and the unchanged upstream code hard-codes
    "moduverdan"; a test builds and starts a stack under a different name.
- [ ] **Start every application as a fork of the original repository**
  - Requirement: the starting point of every application is a fork of the
    original moduverdan code, which is the basis for development. Anything
    that has to be created per installation (keys, trust anchors, secrets,
    OIDC clients, database roles, tokens) is created by an initialization
    script, never committed and never shipped as a shared default.
  - Acceptance: one documented, idempotent init script prepares a fresh fork
    (including the release signing material for validated module
    installation) and can be re-run safely; CI fails if a private key or
    secret is committed; the repository contains no key that is trusted by
    default outside local development.
  - Dependencies: decides the signing-key question for "Implement validated
    module installation".
- [ ] **Pull updates from the original code into forks**
  - Requirement: forks keep receiving updates from the original moduverdan
    code whenever they are available.
  - Acceptance: a documented, scripted update path fetches upstream changes
    and reports what is new; fork-specific files (application name,
    configuration, own modules) are separated from upstream files so merges
    do not conflict on them; the path is tested by merging an upstream change
    into a fork with local changes; upstream database migrations follow the
    backward-compatibility checks; a failed or conflicting update leaves the
    fork unchanged and can be rolled back.

- [ ] **Implement independently deployable platform services**
  - Acceptance: gateway, web shell, module manager, support, and MCP each have
    isolated build/deploy artifacts, health checks, and documented APIs.

## Module lifecycle

- [ ] **Implement validated module installation**
  - Acceptance: schema-versioned bundles and GitHub Releases are supported;
    manifest, image signature, requested permissions, compatibility, and
    resource constraints are checked before approval; failures are explicit.
- [ ] **Enforce module data boundaries**
  - Acceptance: per-module database roles/schemas and migration execution are
    automated; cross-schema writes and module-to-module HTTP are denied by
    database grants, network policy, and tests.
  - Done: the module backend applies its versioned migrations itself, tracked
    with checksums and safe to retry.
  - Remaining: automated role/schema provisioning at install time (currently
    `dev/postgres/init.sql`) and network policies. Database grants and role
    isolation are tested (`TEST_FOREIGN_DATABASE_URL`).

## Operations and resilience

- [ ] **Deploy the platform to the first K3s node**
  - Acceptance: documented preflight and idempotent bootstrap/join tooling,
    Traefik TLS routing, RBAC, network policies, secrets, and a successful
    smoke test on an explicitly configured target.
- [ ] **Add scheduling and workload scaling**
  - Acceptance: resource requests/limits drive Kubernetes scheduling, HPA
    scales stateless workloads, and KEDA queue scaling is verified under load.
- [ ] **Prove backup, restore, and HA transition**
  - Acceptance: PostgreSQL and JetStream backup/restore drills pass; the
    Node 1-to-HA procedure documents quorum, failure modes, and rollback.
- [ ] **Add staged platform updates**
  - Acceptance: signed GitHub Release artifacts deploy to staging first,
    health checks gate promotion, database changes pass backward-compatibility
    checks, and a tested rollback is documented.
- [ ] **Add bounded self-healing**
  - Acceptance: signed/versioned runbooks have retry limits, authorization,
    reversible actions, success checks, and audit records; diagnostics link to
    relevant module docs and runbooks.

## MCP and support

- [ ] **Add authenticated role-based MCP tools**
  - Acceptance: tools are allow-listed by role, validate inputs, enforce
    authorization server-side, and write an audit event for every action.
- [ ] **Connect support diagnostics to operational knowledge**
  - Acceptance: support views can correlate health, events, module docs, and
    runbooks without exposing secrets or bypassing module boundaries.
