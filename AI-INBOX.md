# Moduverdan work queue

Work top to bottom unless a dependency requires otherwise. Keep an item until
all of its acceptance criteria are implemented and verified.

## Cluster and nodes (prioritized: do this before further module work)

Decisions (confirmed): the control plane uses embedded etcd from the first
install behind a stable, configurable API name; externally reachable nodes
join as agents only, through a private WireGuard tunnel; node enrollment uses
a one-time SSH credential that the platform discards afterwards. A persistent platform
access (SSH CA with short-lived certificates) is a later, explicit opt-in.
ADR 0005 records the node trust boundaries; ADR 0006 proposes the multi-node
data tier and still requires the stated verification. ADR 0007 covers
configurable addressing.

- [ ] **Harden the first deployment** (what remains from the first K3s node)
  - Background and verification: [first-node.md](docs/architecture/first-node.md).
  - Open: remove the AppArmor deviation on Ubuntu 26.04. `scripts/k3s/bootstrap.sh
    --disable-apparmor` (containerd drop-in, test node only) is used until
    the node moves to Ubuntu 24.04 LTS or a fixed containerd/AppArmor. Then
    re-run the smoke test without the flag. Background:
    [first-node.md](docs/architecture/first-node.md).
  - Remaining: a deployer credential limited to the target namespaces
    (workloads already get no Kubernetes API access); publishing the charts
    with the release (signed, as OCI artifacts); a Keycloak image built for
    production (it needs a writable root file system today); TLS between the
    services and PostgreSQL; a persistent API name in DNS instead of
    `/etc/hosts`; self-hosted fonts for the shell (they load from Google Fonts,
    and the shell CSP allows exactly that); the smoke test as a gate before a
    node is marked ready (see the enrollment item).
  - Note: evaluate the manifest's `compatibility.kubernetes` constraint (the
    bundle check only warns) and deploy modules from release bundles with real
    image digests.

- [ ] **Add nodes from Administration (enrollment and lifecycle)**
  - Open: sudo for non-root SSH users; the approval API; live verification
    that removing a server leaves the etcd cluster (agent removal is verified
    live on modurivon-2); a
    private WireGuard API tunnel before any external join; narrowing the
    cluster-wide namespace and pod RBAC of enrollment; a real server join on
    the cluster (create the `node-manager-server-token` Secret first, see
    [node-manager.md](docs/architecture/node-manager.md)); the replica minimum
    for decommission. Implementation and test record: same file.
  - Acceptance (registration and safety): the node manager and every new
    platform service refuse to start in production without configured
    addresses, as the gateway does (ADR 0007: `PLATFORM_ENV`, no localhost
    or IP literals). Addresses are checked against an
    operator-configured allow-list of CIDRs; loopback, link-local and cloud
    metadata ranges and the pod and service CIDRs are always refused; the name
    is resolved once and the address is pinned; only the configured SSH port
    is contacted. The SSH host key must be confirmed by the administrator
    (fingerprint shown, or supplied beforehand) and is pinned; there is no
    unchecked host-key mode. The one-time credential (key or password, plus
    sudo) is sent over authenticated TLS, held for the run only (at most one
    hour), and never logged, stored or shown again. Encrypt short-lived buffers
    and clear them on success, failure or timeout on a best-effort basis;
    verify that the implementation does not claim complete erasure of Go
    runtime copies. Registration, approval and every operation are audited.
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
    with a short-lived K3s bootstrap token of at most 15 minutes issued for this
    run (never the cluster-wide token; it is not cryptographically bound to
    one node), wait for Ready. A canary must then
    run on the node and pass, before the node is marked `ready`: a DNS and
    pod-to-pod check, a multi-process container (PostgreSQL's init or an
    nginx reload; it caught the AppArmor stacking on Ubuntu 26.04) and a
    network-policy check (a pod that only the default-deny selects reaches
    nothing; it caught the missing enforcement in an LXC container). A node
    that fails the canary stays `failed`, never `ready`. Re-running on a
    healthy node changes nothing.
    A failed run reports the step and reason and can be resumed or rolled
    back (cordon, drain, delete the node, uninstall K3s). The steps are the
    ones of `scripts/k3s/bootstrap.sh` (pinned K3s checksum, config file,
    verification), so the node manager and the script cannot drift apart.
  - Acceptance (network): external nodes are agents only and talk to the
    cluster API through a separate private WireGuard tunnel; flannel
    `wireguard-native` encrypts pod traffic but does not provide API access.
    The K3s API and etcd ports are never exposed publicly; server nodes are accepted
    only inside the internal network and only to reach an odd count (3, 5).
  - Acceptance (decommission): cordon, drain while respecting
    PodDisruptionBudgets, uninstall K3s over SSH (always, with the one-time
    credential), delete the node. Removal of a server is refused when it would
    break etcd quorum; this check cannot be overridden. Removal is also refused
    when it would leave the PostgreSQL or JetStream replica count below its safe
    minimum, unless explicitly overridden and audited.
  - Acceptance (tests): unit tests with an in-process SSH server for
    preflight, each bootstrap step, failure, retry, timeout and credential
    wiping; an integration test that enrolls a disposable VM or container
    host; an end-to-end test on a second real node once the operator provides
    one (no default target; never run against an unconfigured host).
  - Later opt-in: persistent platform access through an SSH CA with
    short-lived certificates for host-level repairs, per node, off by default.
  - Deferred (last): PostgreSQL/JetStream replica checks for decommission. Only
    the data-tier pod guard exists. The data chart runs one PostgreSQL and one
    NATS replica, so a numeric safe minimum needs a decision first.

- [ ] **Add node monitoring to Administration**
  - Open:
    - node-exporter values (disk, load, network, clock offset). CPU and memory
      use from metrics-server are done and shown in the Details popup
    - data-tier replica lag per node (PostgreSQL replicas, JetStream lag). Roles
      are done: PostgreSQL primary or instance, JetStream peer, etcd member
    - pagination of the pod list for large clusters
    - detail view: conditions, metrics, data services, recent events, and the
      enrollment and preflight history are done. The history loads when the
      popup opens
    - remaining actions with `platform.nodes.manage`, confirmation and audit.
      Done: Pause, Resume, Drain and Remove in the table; Remove requires the
      node name typed and a one-time SSH credential
    - drain status in the table (`drain running`, `completed`, `failed`) for
      cordoned nodes is done; `GET /v1/nodes/{id}/drain` backs it
    - `platform.nodes.status-changed.v1` event on status change
    - Playwright tests for the Nodes view (Join flow and merged monitoring table)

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
  - Progress: PostgreSQL runs as a CloudNativePG cluster with two instances on
    modurivon-1 and modurivon-2, synchronous replication, and the `postgres`
    Service. Data restored from the cutover dumps. PgBouncer (`postgres-pooler`,
    two replicas) sits between gateway, Keycloak and reference-backend and the
    database. JetStream runs as three peers (`nats-0..2`, cluster routes via
    `nats-headless`) and the `PLATFORM` stream is R3; the reference-backend
    durable consumer was recreated after the peer move. Keycloak runs two
    replicas that share sessions through Infinispan (`KC_CACHE_STACK=kubernetes`,
    DNS_PING via `keycloak-discovery`). PodDisruptionBudgets exist for NATS,
    Keycloak, pooler, gateway, shell and node-manager. Two nodes only: two of
    the three NATS peers and both Keycloak pods can share a node, so losing
    modurivon-2 can cost JetStream quorum. Failover drill (reboot of
    modurivon-2, 2026-12-18): the node was Ready again after about two minutes.
    The PostgreSQL primary restarted in place and was not promoted. The pooler,
    gateway and one Keycloak pod restarted. That Keycloak pod hit a JDBC
    connection acquisition timeout through the pooler and recovered after about
    ten minutes, which shows the pooler is a single point for Keycloak here.
    NATS kept a three-peer quorum with the stream and consumer. The slice is
    pushed to `origin/main` as `e4f6dea`; its CI run failed in the e2e job
    because the gateway forced `PLATFORM` to R3 against the single NATS of the
    development stack. Fixed in `360bfa6` (`PLATFORM_STREAM_REPLICAS`, default
    1, set to 3 in the gateway chart). CI fixes after that: `8f01a5b` installs
    the CNPG operator in the smoke cluster, `1734838` fixes gosec G118, and
    `dcf6133`/`72fe5b6`/`2f99084` fix the cosign CVE (cosign v3.1.7 built with
    Go 1.27.5, no `.trivyignore`). Run `50411747730` is green except
    `kubernetes`, which fails on cert-manager and CNPG operator readiness
    timeouts. This is not diagnosed yet.
    Incident 2026-12-21: the public `id.` endpoint returned 500 and the
    API server on modurivon-1 was down. etcd is a two-member cluster
    (modurivon-1, modurivon-2) and lost quorum: modurivon-2 was unhealthy as
    an etcd peer while its ping and port 2380 answered. k3s on modurivon-1 was
    restarted at 04:39 and again at 08:10 UTC. The API server came back at
    08:13 UTC. At 11:30 UTC `postgres-2` (CNPG replica), `registry` and
    `reference-backend` were in CrashLoopBackOff on modurivon-1 with `address
    already in use` (ports 5000 and 8010) inside the pod. At 11:35 UTC the
    three pods were deleted and recreated; they run again, the CNPG cluster is
    healthy with `ready=2` and primary `postgres-1`. `app.`, `id.` (realm
    `moduverdan`) and `mod.` return 200. The cause of the k3s restarts and of
    the pod-network bind error is open; the cause on modurivon-2 is open. SSH as `admin-it` to modurivon-2 is denied.
    Open: check and fix modurivon-2 (k3s, etcd member); find the cause of
    the k3s restarts; the `id.` 500; a promotion test that keeps the primary
    node down, backups, the PUBLIC `CONNECT` revoke, and managed role
    `node_manager`. The third node is still missing.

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
  - Remaining: automated role/schema provisioning at install time (currently
    `dev/postgres/init.sql`; in the cluster this uses the declarative role
    management of "Run the data tier on several nodes") and network policies
    (which need the cluster that now runs on the VM, see "Harden the first deployment").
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
