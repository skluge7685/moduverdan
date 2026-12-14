# Moduverdan work queue

Work top to bottom unless a dependency requires otherwise. Keep an item until
all of its acceptance criteria are implemented and verified.

## Platform foundation

- [ ] **Implement independently deployable platform services**
  - Acceptance: gateway, web shell, module manager, support, and MCP each have
    isolated build/deploy artifacts, health checks, and documented APIs.

## Module lifecycle

- [ ] **Implement validated module installation**
  - Acceptance: schema-versioned bundles and GitHub Releases are supported;
    manifest, image signature, requested permissions, compatibility, and
    resource constraints are checked before approval; failures are explicit.
  - Done: bundle format, ten checks (schema, signature, identity, migrations,
    images, image signatures, compatibility, namespaces, events, resources),
    upload and GitHub-release sources, re-verification at install, release
    workflow that publishes a signed, verified bundle with real digests.
  - Remaining: verify the first release that includes the bundle
    (`reference-module-bundle.tar.gz`) end to end against GitHub, then remove
    this item. `modules/reference/manifest.json` keeps placeholder digests on
    purpose; the release bundle carries the real ones. The Kubernetes
    constraint is only evaluated once modules are deployed to a cluster.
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
