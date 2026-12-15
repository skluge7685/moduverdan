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
  - Done and verified (kept here as the record): the platform runs on a VM
    (`modurivon-1`, Ubuntu 26.04, 192.168.40.217) as a K3s v1.37.3 cluster with
    embedded etcd, API name `moduverdan-k3s.local` (an `/etc/hosts` entry for
    now), flannel `wireguard-native`, secrets encrypted at rest. The
    kubeconfig is `~/.kube/moduverdan-vm.yaml` on Node 1 and the values are
    `.installation/values-vm.yaml` (neither is in the repository).
    `scripts/k8s-smoke.sh --context default --values .installation/values-vm.yaml`
    passes all 17 cluster checks (routing, TLS, OIDC, rate limit, default-deny,
    a module backend reaches only its database and the event stream) and all 7
    Playwright tests, and the same checks pass on k3d in CI. The first
    attempt on Node 1 (an LXC container) failed: K3s' policy controller could
    not program iptables there (`Message too long`, a netlink buffer the
    container cannot raise), so policies were not enforced; Node 1's K3s was
    removed.
  - Deviation to remove: Ubuntu 26.04 (AppArmor 5, containerd 2.3) stacks the
    label of every container process as `cri-containerd.apparmor.d//&unconfined`
    and the default profile then denies signals inside a container, so
    PostgreSQL cannot start. The VM runs with
    `scripts/k3s/bootstrap.sh --disable-apparmor` (a containerd drop-in), which
    drops the AppArmor layer for all containers on that node; seccomp, non-root,
    dropped capabilities, read-only file systems, Pod Security and network
    policies stay. Test node only. Remove it by moving to Ubuntu 24.04 LTS (or
    a fixed containerd/AppArmor) and re-running the smoke test without the flag.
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
  - In progress: the standalone node-manager Go module contains a fail-closed
    SSH target policy, fingerprint observation without credentials, pinned-key
    SSH connections with deadlines, a read-only host preflight runner and a
    report evaluator. The runner reuses the manual host script, but only
    supplies some of the required evidence; missing checks block approval.
    An isolated PostgreSQL registry atomically records successful registrations,
    their audit entries and consumed delegation nonces. An initial mTLS API
    lists and registers metadata, verifies short-lived request-bound gateway
    delegations and fails closed if auditing fails. A service binary and image,
    an optional mTLS gateway proxy, a Nodes view for metadata registration
    and untrusted host-key observation, independently confirmed host-key
    pinning, a credential-based read-only preflight and an opt-in Helm chart
    are present. The preflight reports TCP ports, known K3s/container-runtime state and
    clock skew against the service clock, failing closed if skew cannot be
    bounded within 30 seconds. An enrollment job now runs preflight, approval,
    idempotent bootstrap with a short-lived join token, Ready wait and a canary;
    a node becomes `ready` only after the canary passes, and a failed outcome is
    always recorded with its step and a reason bounded to 512 bytes. A live run
    on a test VM reached `ready` and the canary passed. A run with no progress
    for two hours is abandoned on the next enrollment attempt (audited, node
    `failed`), so a crashed process no longer blocks the node. After a failed
    run, a new enrollment deletes the stale Node object, runs the packaged K3s
    uninstall scripts, and removes stale runtime mounts before preflight.
    Decommission is implemented (`POST /v1/nodes/{id}/decommission`: guard,
    cordon, PodDisruptionBudget-aware drain, optional uninstall, Node
    deletion, audited; unit tests and PostgreSQL migration tests pass) but is
    not yet verified on a real cluster. Server-role nodes are refused, so the
    etcd quorum is not reduced by this path. An explicit, audited override
    (`override` with `overrideReason`) skips only the data-tier pod guard. The
    chart grants decommission RBAC (pods list, eviction, node delete) through
    the `node-manager-decommission` ClusterRole, and enrollment RBAC
    (namespace create/delete, canary pod create/get, and bootstrap token
    Secrets in `kube-system` only) through `node-manager-enrollment` and
    `node-manager-bootstrap-tokens`. The namespace and pod grants are
    cluster-wide because the canary namespace name is generated per run.
    Consumed delegation nonces are pruned in bounded batches after one hour,
    which exceeds the 30-second delegation lifetime; this assumes gateway and
    service clocks stay within that margin. Sudo
    for non-root SSH users and the approval API are not implemented. The code
    has focused tests and CI coverage enforcement. The Nodes view starts the
    enrollment job. Before external joins, provide a
    separately managed private API tunnel:
    flannel WireGuard alone encrypts pod traffic, not the initial API access.
    K3s bootstrap tokens are time-limited but not intrinsically bound to a node;
    server joining needs a separately reviewed credential design.
  - Design: a new independently deployable Go service, `node-manager` (own
    image, chart, PostgreSQL role and schema, not reachable from outside the
    cluster). The gateway only forwards requests that passed authorization;
    node-manager checks the permission again (`platform.nodes.read`,
    `platform.nodes.manage`). The flow mirrors module installation:
    register, preflight report, administrator approval, idempotent
    bootstrap, verification. A node has an internal address, an optional
    external address, an SSH port, a role (`agent` or `server`), a zone and
    labels.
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
  - Deferred (last): PostgreSQL/JetStream replica checks for decommission. Only
    the data-tier pod guard exists. The data chart runs one PostgreSQL and one
    NATS replica, so a numeric safe minimum needs a decision first.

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
