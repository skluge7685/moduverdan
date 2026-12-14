# Moduverdan work queue

Work top to bottom unless a dependency requires otherwise. Keep an item until
all of its acceptance criteria are implemented and verified.

## Cluster and nodes (prioritized: do this before further module work)

Decisions (confirmed): the control plane uses embedded etcd from the first
install behind a stable, configurable API name; externally reachable nodes
join as agents only, through WireGuard; node enrollment uses a one-time SSH
credential that the platform discards afterwards. A persistent platform
access (SSH CA with short-lived certificates) is a later, explicit opt-in.
Record these in ADR 0005 (nodes and trust), ADR 0006 (multi-node data tier)
and ADR 0007 (configurable addressing) before implementing them.

- [ ] **Remove hardcoded addresses from the platform**
  - Acceptance: production configuration contains no `localhost`, IP literal,
    or fixed host name. The public domain, the cluster API name and all
    service addresses come from Helm values or the platform config; services
    reach each other by Kubernetes Service DNS, never by a node address. In
    production the gateway, module backends and node manager refuse to start
    when an address is unset (the current `localhost` defaults in
    `services/gateway/internal/platform/config.go` apply only with
    `PLATFORM_ENV=development`). A CI check renders the chart with two
    different domains and fails on any literal address outside the values.
  - Done: the gateway runs as production by default, requires every address
    and refuses localhost, loopback and IP literals (`PLATFORM_ENV`, tested,
    verified against the gateway image); the dev stack opts in with
    `PLATFORM_ENV=development`.
  - Remaining: the chart-rendering CI check (needs the Helm charts from the
    next item), and the same fail-fast rule in the node manager and any new
    platform service when they are created.
  - Note: `DEV_HOST` and `scripts/init.sh --host` stay the mechanism for the
    Docker Compose dev stack only. Module frontend addresses already follow
    the configuration instead of the value stored at install time.

- [ ] **Deploy the platform to the first K3s node**
  - Acceptance: documented preflight and idempotent bootstrap/join tooling,
    Traefik TLS routing, RBAC, network policies, secrets, and a successful
    smoke test on an explicitly configured target.
  - Acceptance (cluster shape, so nodes can be added later without rework):
    Node 1 is installed with embedded etcd (`--cluster-init`) and with
    `--tls-san` for a stable, configurable API name (DNS name or a kube-vip
    address). Agents and servers join through that name, never through Node
    1's own address. TLS certificates come from cert-manager (ACME or an
    internal CA); one Helm chart per platform service takes domain, replicas
    and resources as values.
  - Note: evaluate the manifest's `compatibility.kubernetes` constraint (the
    bundle check only warns) and deploy modules from release bundles with real
    image digests.

- [ ] **Add nodes from Administration (enrollment and lifecycle)**
  - Design: a new independently deployable Go service, `node-manager` (own
    image, chart, PostgreSQL role and schema, not reachable from outside the
    cluster). The gateway only forwards requests that passed authorization;
    node-manager checks the permission again (`platform.nodes.read`,
    `platform.nodes.manage`). The flow mirrors module installation:
    register, preflight report, administrator approval, idempotent
    bootstrap, verification. A node has an internal address, an optional
    external address, an SSH port, a role (`agent` or `server`), a zone and
    labels.
  - Acceptance (registration and safety): addresses are checked against an
    operator-configured allow-list of CIDRs; loopback, link-local and cloud
    metadata ranges and the pod and service CIDRs are always refused; the name
    is resolved once and the address is pinned; only the configured SSH port
    is contacted. The SSH host key must be confirmed by the administrator
    (fingerprint shown, or supplied beforehand) and is pinned; there is no
    unchecked host-key mode. The one-time credential (key or password, plus
    sudo) is sent over TLS, held encrypted in memory for the run only (at most
    one hour), wiped on success, failure or timeout, and never logged, stored
    or shown again. Registration, approval and every operation are audited.
  - Acceptance (preflight, read-only, named checks as pass/warn/fail with
    nothing changed on the host): SSH reachability and host key; OS and
    architecture (Ubuntu 22.04/24.04 and Debian 12; amd64 and arm64); sudo;
    CPU, memory and free disk against the role (agent and server minimums);
    cgroup v2; swap state; time synchronisation and clock skew; unique
    hostname and machine-id (cloned VMs); ports free; no leftover K3s or
    container-runtime state; reachability of the cluster API name, registry
    and GitHub; for external nodes, WireGuard UDP reachability. Any failed
    check blocks approval, as in the module pipeline.
  - Acceptance (bootstrap, idempotent and safe to retry; every step is check,
    apply, verify, recorded with its result): kernel modules and sysctl, swap
    off, host firewall that only admits the cluster and WireGuard ports,
    time sync, the K3s binary at the cluster's pinned version with its
    checksum verified (no piped install script), `config.yaml` with node
    addresses, labels, taints and kubelet reservations, systemd unit, join
    with a short-lived K3s bootstrap token of at most 15 minutes for this
    node (never the cluster-wide token), wait for Ready. A canary job must
    then run on the node and pass a DNS and pod-to-pod network check before
    the node is marked `ready`. Re-running on a healthy node changes nothing.
    A failed run reports the step and reason and can be resumed or rolled
    back (cordon, drain, delete the node, uninstall K3s).
  - Acceptance (network): external nodes are agents only and talk to the
    cluster through a WireGuard tunnel (flannel `wireguard-native`); the K3s
    API and etcd ports are never exposed publicly; server nodes are accepted
    only inside the internal network and only to reach an odd count (3, 5).
  - Acceptance (decommission): cordon, drain while respecting
    PodDisruptionBudgets, delete the node, optional uninstall. Removal is
    refused when it would break etcd quorum or leave the PostgreSQL or
    JetStream replica count below its safe minimum, unless explicitly
    overridden and audited.
  - Acceptance (tests): unit tests with an in-process SSH server for
    preflight, each bootstrap step, failure, retry, timeout and credential
    wiping; an integration test that enrolls a disposable VM or container
    host; an end-to-end test on a second real node once the operator provides
    one (no default target; never run against an unconfigured host).
  - Later opt-in: persistent platform access through an SSH CA with
    short-lived certificates for host-level repairs, per node, off by default.

- [ ] **Add node monitoring to Administration**
  - Design: node-manager reads the Kubernetes API (node conditions, capacity,
    allocatable and requested resources, taints, cordon state), metrics-server
    and node-exporter (disk, load, network, clock offset), plus the
    enrollment state and the role each node plays for the data tier
    (PostgreSQL primary or replica and lag, JetStream peer, etcd member).
    Prometheus keeps the history. The shell never talks to Prometheus
    directly; it uses a monitoring API of node-manager.
  - Acceptance: an Administration "Nodes" view lists every node with status
    (`ok`, `degraded`, `down`, `unknown`) and the reason, role, zone,
    internal and external address, Kubernetes version, CPU, memory and disk
    use, pod count, last check, and enrollment state. Data older than 60
    seconds shows as `unknown`, never as healthy. A detail view shows
    conditions, recent events, preflight and bootstrap history and the data
    services running on that node. Actions (re-run preflight, cordon, drain,
    remove) need `platform.nodes.manage`, a confirmation, and are audited. A
    status change publishes a versioned `platform.nodes.status-changed.v1`
    event for support, runbooks and MCP. Tests cover the status rules
    (including stale data and partial outages), the authorization of each
    endpoint and the view in Playwright.

- [ ] **Run the data tier on several nodes**
  - Design: PostgreSQL through CloudNativePG (one primary, replicas with
    synchronous replication, anti-affinity across nodes, PgBouncer pooler,
    applications use the read-write service so a failover needs no
    reconfiguration); JetStream as a 3-peer cluster with replicated streams
    (R3); Keycloak with at least two replicas sharing the database. Node 1
    starts with one instance of each using the same definitions; instances
    are added as nodes join.
  - Acceptance: with three ready nodes in separate failure domains, PostgreSQL
    runs three instances, JetStream three peers with R3 streams, and
    gateway, shell and Keycloak at least two replicas, spread by topology
    constraints and covered by PodDisruptionBudgets. The Administration view
    shows an "HA readiness" summary (what is replicated, what is missing and
    why); adding capacity is proposed there and applied after approval, and
    removing it is guarded. Failing the node that holds the PostgreSQL
    primary leads to a promoted replica, no lost committed data and working
    logins and module requests within a documented time; the same drill for a
    JetStream peer loses no acknowledged event. Per-module roles and schemas
    are created through the cluster's declarative role management (this
    replaces `dev/postgres/init.sql` outside development).

- [ ] **Add scheduling and workload scaling**
  - Acceptance: resource requests/limits drive Kubernetes scheduling, HPA
    scales stateless workloads, and KEDA queue scaling is verified under load.
    Workloads are spread across nodes and zones by topology spread
    constraints; nodes carry labels (zone, storage) that placement rules use;
    nothing refers to a specific node by name.

- [ ] **Prove backup, restore, and HA transition**
  - Acceptance: PostgreSQL (base backups plus WAL for point-in-time restore)
    and JetStream backup/restore drills pass; the Node 1-to-HA procedure
    documents quorum, failure modes, and rollback, and is exercised by adding
    two nodes through the Administration flow above.

## Platform foundation

- [ ] **Implement independently deployable platform services**
  - Acceptance: gateway, web shell, module manager, node manager, support,
    and MCP each have isolated build/deploy artifacts, health checks, and
    documented APIs.

## Module lifecycle

- [ ] **Enforce module data boundaries**
  - Acceptance: per-module database roles/schemas and migration execution are
    automated; cross-schema writes and module-to-module HTTP are denied by
    database grants, network policy, and tests.
  - Done: the module backend applies its versioned migrations itself, tracked
    with checksums and safe to retry.
  - Remaining: automated role/schema provisioning at install time (currently
    `dev/postgres/init.sql`; in the cluster this uses the declarative role
    management of "Run the data tier on several nodes") and network policies
    (which need the cluster from "Deploy the platform to the first K3s node").
    Database grants and role isolation are tested (`TEST_FOREIGN_DATABASE_URL`).

## Operations and resilience

Cluster, node and data-tier items are in "Cluster and nodes" above.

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
