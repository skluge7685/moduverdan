# Moduverdan work queue

Work top to bottom unless a dependency requires otherwise. Keep an item until
all of its acceptance criteria are implemented and verified.

## Cluster and nodes (do this before further module work)

- [ ] **One-command install of Node 1 on a clean Linux VM**
  - Goal: a fresh `git clone` of the repository on any Ubuntu 24.04/26.04 or Debian 12
    VM (amd64 or arm64), then one command (`sudo scripts/install.sh`), gives a working
    single-node platform. Everything else (domain, image registry, demo users) has
    defaults and is changed later.
  - Steps:
    1. `scripts/install.sh` runs the read-only preflight first and stops on any `fail`.
    2. Installs the base packages (apt) and the pinned helm, kubectl and k3d through
       `scripts/install-k8s-tools.sh`; checks the Go version that `scripts/init.sh` needs.
    3. Writes `.installation/values-single-node.yaml` once (not committed). It is built
       from the committed `deploy/values/single-node.yaml` plus the VM's API name, domain
       and image registry and tag. An existing file is never overwritten.
    4. Runs `scripts/init.sh` (secrets, signing key, trust anchor), then
       `scripts/k3s/bootstrap.sh --role server --cluster-init` with the API name, and writes
       the admin kubeconfig to `/etc/moduverdan/kubeconfig` (mode 0600).
    5. Runs `scripts/k8s-install.sh` for all charts, then `scripts/k8s-smoke.sh --context
       default --values ...` as the final gate.
    6. `--dry-run` prints every step and changes nothing. `--disable-apparmor` is passed
       through only when given explicitly (see "Harden the first deployment").
  - Defaults: API name = the VM's primary IPv4 address; domain = `<ip>.nip.io`; image
    registry `ghcr.io/skluge7685`, tag = `scaffold.json` version. Each can be overridden
    with `--api-name`, `--domain`, `--image-registry`, `--image-tag`.
  - Acceptance: on a fresh VM the command runs to a passing smoke test; a second run
    changes nothing; `--dry-run` on any host changes nothing; a failed step names the
    step and the reason and can be repeated. Documented in
    [first-node.md](docs/architecture/first-node.md).
  - Open before the first real run:
    - the images and charts of the release (`release.yml`) must exist in `ghcr.io` for
      the chosen tag; the release run has not been verified on GitHub yet
    - a clean VM is needed (none running now; both modurivon VMs are off)
    - whether the default API name should be a DNS name instead of an IP
  - Status 2026-12-28: script and dry-run implemented and checked locally. Test VM
    192.168.40.72 (LXC) installs to the end: all platform charts are applied and waited for,
    and `app.` and `mod.` answer 200. The final smoke gate is skipped on LXC with a
    warning, because kube-router cannot program NetworkPolicies there (`Message too long`).
    Acceptance for the smoke test is therefore open until a KVM VM runs the full install.
    Progress is shown as `==> [n/9  NN%] Title`, sub-steps as `  > Title`, results as `    [ ok ]` / `[warn]` / `[fail]`; the smoke test shows `[NN/24 NN%]` per check. The shared format is in `scripts/k3s/output.sh`.

Decided (ADRs [0004](docs/architecture/adr/0004-node-one-and-ha.md) to
[0007](docs/architecture/adr/0007-configurable-addressing.md)): embedded etcd
from the first install behind a stable, configurable API name; external nodes
join as agents only, through a private WireGuard tunnel; enrollment uses a
one-time SSH credential that is discarded afterwards. Persistent SSH access
(short-lived CA certificates) is a later, explicit opt-in. The multi-node data
tier ([ADR 0006](docs/architecture/adr/0006-multi-node-data-tier.md)) still
needs its stated verification.

- [ ] **Harden the first deployment** (background: [first-node.md](docs/architecture/first-node.md))
  - Open:
    - Remove the AppArmor deviation (`scripts/k3s/bootstrap.sh --disable-apparmor`,
      test node only) once the node runs Ubuntu 24.04 LTS or a fixed
      containerd/AppArmor; then re-run the smoke test without the flag.
    - Verify the `charts` job in `release.yml` on the first release run (signed
      OCI charts, not yet run on GitHub).
    - Persistent API name in DNS instead of `/etc/hosts`.
    - Smoke test as a gate before a node is marked `ready` (enrollment item).
  - Acceptance: the smoke test passes on Node 1 without `--disable-apparmor`,
    the charts install from the release's signed OCI artifacts, and the API
    name resolves through DNS.

- [ ] **Add nodes from Administration (enrollment and lifecycle)**
  - Status and verification: [node-manager.md](docs/architecture/node-manager.md#verification-status).
  - Open:
    - sudo for non-root SSH users; the approval API
    - a live server removal that keeps the etcd cluster (agent removal is verified on modurivon-2)
    - a private WireGuard API tunnel before any external join
    - narrowing the cluster-wide namespace and pod RBAC of enrollment
    - a real server join (create the `node-manager-server-token` Secret first, see
      [node-manager.md](docs/architecture/node-manager.md))
    - the replica minimum for decommission (deferred, see below)
  - Acceptance (registration and safety): the node manager and every new platform
    service refuse to start in production without configured addresses (ADR 0007).
    Target addresses must lie in an operator-configured CIDR allow-list; loopback,
    link-local, cloud metadata, pod and service CIDRs are always refused. The name
    is resolved once and pinned; only the configured SSH port is contacted. The host
    key is confirmed by the administrator and pinned; there is no unchecked mode.
    The one-time credential is sent over authenticated TLS, held for at most one hour,
    never logged, stored or shown again, and cleared on success, failure or timeout
    on a best-effort basis. Do not claim erasure of Go runtime copies. Registration,
    approval and every operation are audited.
  - Acceptance (preflight, read-only, named pass/warn/fail checks, nothing changed on
    the host): SSH reachability and host key; OS and architecture (Ubuntu 22.04/24.04,
    Debian 12; amd64, arm64); sudo; CPU, memory and disk against the role minimums;
    cgroup v2; swap; time sync and skew; unique hostname and machine-id (cloned VMs);
    free ports; no leftover K3s or container-runtime state; reachability of the API
    name, registry and GitHub; WireGuard UDP for external nodes. Any failed check
    blocks approval.
  - Acceptance (bootstrap, idempotent and retry-safe; each step is check, apply,
    verify and recorded): kernel modules and sysctl; swap off; host firewall that
    admits only cluster and WireGuard ports; time sync; the K3s binary at the pinned
    version with its checksum verified (no piped install script); `config.yaml` with
    addresses, labels, taints and reservations; systemd unit; join with a bootstrap
    token valid at most 15 minutes, issued per run (never the cluster-wide token);
    wait for Ready. The canary must then pass before `ready`: DNS and pod-to-pod,
    a multi-process container (PostgreSQL init or an nginx reload), and a
    network-policy check (a pod under default-deny reaches nothing). A failed canary
    leaves the node `failed`. Failed runs report step and reason and can be resumed
    or rolled back (cordon, drain, delete node, uninstall K3s). The steps are those
    of `scripts/k3s/bootstrap.sh`, so the two cannot drift. Re-running on a healthy
    node changes nothing.
  - Acceptance (network): external nodes are agents only and reach the API through a
    separate private WireGuard tunnel (flannel `wireguard-native` encrypts pod traffic
    but gives no API access). The K3s API and etcd ports are never public. Server nodes
    are accepted only on the internal network, in an odd count (3 or 5).
  - Acceptance (decommission): cordon, drain while respecting PodDisruptionBudgets,
    uninstall K3s over SSH with the one-time credential, delete the node. Removing a
    server that would break etcd quorum is refused and cannot be overridden. Removal
    that drops PostgreSQL or JetStream replicas below their safe minimum is refused
    unless explicitly overridden and audited.
  - Acceptance (tests): unit tests with an in-process SSH server for preflight, each
    bootstrap step, failure, retry, timeout and credential wiping; an integration test
    that enrolls a disposable VM or container host; an end-to-end test on a second real
    node once the operator provides one (never against an unconfigured host).
  - Later opt-in: persistent access through an SSH CA with short-lived certificates,
    per node, off by default.
  - Deferred: PostgreSQL and JetStream replica checks for decommission. Only the
    data-tier pod guard exists, and the data chart runs one PostgreSQL and one NATS
    replica, so a numeric safe minimum needs a decision first.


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
  - Status and incident record: [first-node.md](docs/architecture/first-node.md)
    (data tier) and the local dev notes.
  - Open:
    - Repair modurivon-2 (k3s, etcd member)
    - Find the causes of the k3s restarts on modurivon-1 and of the pod-network
      `address already in use` error. Status 2026-12-28: two orphaned processes
      from containers of 2026-12-21 (cert-manager webhook on :6080, pgbouncer
      manager on :9127) were no longer known to containerd and held the ports. Killed
      them (one needed SIGKILL), recreated both pods, and both run. Still open: why
      the processes outlived their containers.
    - Find the root cause of the `id.` 500 incident of 2026-12-21 (the pooler
      may have lost its database entry). Status 2026-12-28: the logs from that
      date are gone, so the cause is not confirmed. During the PostgreSQL
      primary restart of the TLS rollout (about 11:24 to 11:31), the gateway
      readiness check failed and the pooler on modurivon-1 reported
      `server_login_retry`. Both recovered without a manual step. Keycloak lost
      Infinispan data from an abrupt leaver in the same window.
      Status 2026-12-28: the gateway was the only client without TLS. Its
      secret still had `sslmode=disable`, and the live pooler did not have
      `client_tls_sslmode=require`. Both are fixed live (gateway `verify-full`,
      pooler `require`). Verified: only the local pgbouncer admin socket
      logs `tls=no`.
    - node-manager crashed on 2026-12-28 with `address already in use` on :8443.
      The cause was the same orphaned process (PID 1505288, its container was
      unknown to containerd). Killed it and recreated the pod. It runs again.
      The same happened to metrics-server (kube-system, :10250, PID 1433994 from
      a container of 2026-12-21). Killed it and recreated the pod. `kubectl top`
      works again. Still open: the reason the processes outlive their containers.
      The k3s unit on modurivon-1 shows 20 restarts (`NRestarts`).
    - modurivon-2: Ready and an etcd voter, but not healthy. Status 2026-12-28:
      root key login works (see the local dev notes). k3s shows NRestarts=18. The
      restarts of 2026-12-27 end with `leaderelection lost for k3s-etcd` (fatal),
      after the etcd peer link drops (`lost TCP streaming connection`). In the
      last two hours there were 19 leader or stream-loss messages and about 7000
      slow `apply request took` warnings. The disk shows no I/O error. The root
      disk is a ZFS subvolume, so the cause is probably the host or the network
      between the nodes. Still open: confirm on the Proxmox host (I/O load,
      network), then fix before any further change to the etcd membership.
    - modurivon-1 after the 2026-12-28 incident: I/O pressure about 95 percent and
      steal time 25 percent while etcd lost its leader. k3s was restarted once
      (approved), NRestarts 0 since. The `nats-0` and `reference-frontend` pods were
      in CrashLoopBackOff on :8222 and :8080. Their orphaned containers were unknown
      to containerd. Killed those processes and recreated both pods; both run.
    - Promotion test: controlled switchover done (2026-12-28, approved). Primary
      moved from postgres-1 (modurivon-2) to postgres-2 (modurivon-1) through
      `status.targetPrimary`. Replication stayed sync, a write on the new primary
      reached the replica, and the old primary rejoined as a replica. The gateway
      readiness check failed for about 10 seconds (`server_login_retry` at the
      pooler), then recovered. Still open: the drill with the primary node down
      (not done, it would drop etcd quorum while modurivon-2 is unstable).
    - modurivon-2 host analysis (2026-12-28, read-only): it is a Proxmox LXC
      (`systemd-detect-virt` = lxc). I/O pressure full avg10 about 17 percent. The
      eth0 interface shows 829317 RX drops and no TX drops. The journal holds about
      8255 etcd stream-loss and slow-apply messages in 2 hours. The cause is most
      likely host storage latency plus receive drops on the host bridge. The fix must
      be made on the Proxmox host, which is not reachable from the LXC. Next: check
      `zpool status`, `zpool iostat -v 5`, `pveperf`, and `ip -s link` on the host.
      No etcd or k3s change until then. etcd in the last 2 hours: 9 slow
      `fdatasync` warnings (up to 1.24 s, expected 1 s), 7193 `apply request took`
      warnings, 8 `lost TCP` and 11 `lost leader`. This points to disk latency
      on the Proxmox storage. The Proxmox host is maintained manually by the
      operator, so the host checks are for the operator.
    - PostgreSQL backups
    - Third node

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
  - Note: deploy modules from release bundles pinned to real image digests.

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
