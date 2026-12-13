# Moduverdan work queue

Work top to bottom unless a dependency requires otherwise. Keep an item until
all of its acceptance criteria are implemented and verified.

## In progress

- [ ] **Run the CI workflow on GitHub**
  - Acceptance: the `ci.yml` jobs (contracts, gateway, reference-backend, web,
    reference-frontend, container-images, e2e) pass on a GitHub-hosted runner.
    All commands pass locally on Node 1; the repository has no commit or remote
    yet, so the workflow itself is unverified.
  - Dependencies: a GitHub remote.

## Platform foundation

- [ ] **Create reproducible local development and CI**
  - Acceptance: VS Code tasks cover setup, start, debug, lint, test, and deploy;
    GitHub Actions run Go and web checks, integration and browser tests,
    security/dependency scans, and reproducible builds; required coverage
    thresholds are enforced and the workflow passes.
  - Remaining: signed GHCR image publishing; backward-compatibility checks for
    database migrations; the workflow passing on GitHub (see In progress).
- [ ] **Implement independently deployable platform services**
  - Acceptance: gateway, web shell, module manager, support, and MCP each have
    isolated build/deploy artifacts, health checks, and documented APIs.
- [ ] **Implement identity, authorization, and audit**
  - Acceptance: Keycloak OIDC login, role/permission checks on every protected
    server operation, secure session handling, and auditable admin actions have
    focused tests.

## Module lifecycle

- [ ] **Implement validated module installation**
  - Acceptance: schema-versioned bundles and GitHub Releases are supported;
    manifest, image signature, requested permissions, compatibility, and
    resource constraints are checked before approval; failures are explicit.
- [ ] **Deliver the reference module**
  - Acceptance: separately built frontend/backend images, migrations, an
    idempotent versioned event consumer, health checks, and a passing
    Playwright end-to-end test.
  - Remaining: the idempotent event consumer. Images, migration, health checks
    and the Playwright test exist and pass locally.
- [ ] **Enforce module data boundaries**
  - Acceptance: per-module database roles/schemas and migration execution are
    automated; cross-schema writes and module-to-module HTTP are denied by
    database grants, network policy, and tests.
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
