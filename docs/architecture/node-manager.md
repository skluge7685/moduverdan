# Node manager

The node-manager is a separately deployed Go service that adds and removes
hosts from the Administration. Its decisions and trust model are in
[ADR 0005](./adr/0005-node-enrollment-and-trust.md). This page records what is
implemented, how it is deployed, and the assumptions it relies on.

Source: `services/node-manager/`. Chart: `deploy/helm/node-manager/`.

## Components

- **Registry**: PostgreSQL, own role `node_manager` and schema `node_manager`
  (migrations `internal/registry/migrations/`). Records nodes, state,
  audit entries and consumed delegation nonces. Successful registrations,
  their audit entries and nonces are written in one transaction.
- **API**: mTLS listener. Lists and registers nodes, starts enrollment and
  decommission. The gateway forwards only authorized requests, and the
  node-manager checks `platform.nodes.read` and `platform.nodes.manage` again.
  Delegations are verified against `contracts/node-auth/v1`.
- **Enrollment job**: SSH target policy, host-key pinning, read-only preflight,
  idempotent bootstrap with a short-lived join token, wait for Ready, canary.
  The node is cordoned before the canary and uncordoned when it passes, then
  becomes `ready`. A failed step is
  recorded with a reason of at most 512 bytes.
- **Decommission job**: guard, cordon, drain, uninstall over SSH, Node deletion.

## Enrollment

- A run with no progress for two hours is abandoned on the next enrollment
  attempt. It is audited and the node is marked `failed`.
- Before a new attempt after a failure, the stale Node object is deleted, the
  packaged K3s uninstall scripts run, and stale runtime mounts are removed.
- The bootstrap token is issued for one run and expires within 15 minutes.
  It is never the cluster-wide token.
- **Server joins** (`role: server`) use the K3s server node-token, not a
  bootstrap token, because K3s requires it to join a control-plane node. The
  token is control-plane equivalent, so the platform never stores it in its
  database. The operator provisions it as the Secret
  `node-manager-server-token` in the platform namespace (key `token`), copied
  from `/var/lib/rancher/k3s/server/node-token` on the first server. Without the
  Secret a server join fails before any SSH work.
- Servers are accepted only on the internal address. The join dialog warns when
  the resulting server count is even; the warning does not block the join.
  The count comes from the `node-role.kubernetes.io/etcd` label of cluster
  nodes, so a server that is in the cluster but not in the registry still counts.

## Decommission

`POST /v1/nodes/{id}/decommission` (permission `platform.nodes.manage`,
gateway route `POST /api/admin/nodes/{id}/decommission`). The request body
carries a one-time SSH credential (`user`, `authType`, `credential`). It is
required for every removal, because the host cleanup always runs over SSH.

- Order: guard, cordon, drain, uninstall over SSH, then delete the Node object.
  The Node object is deleted last, so a failed run stays retryable.
- On success the registration is deleted in the same transaction: the node row
  and its enrollment job, host key, approval, and report rows. The audit row
  stays. A failed run sets the node to `failed`, so Remove can be retried.
- **Server quorum**: a `server` node is removed only if the remaining server
  count is at least three and odd. Otherwise the request is refused (409). This
  check cannot be overridden. The count comes from the `node-role.kubernetes.io/etcd`
  label. Whether K3s removes the etcd member when the Node object is deleted is
  not verified on a live cluster yet.
- Drain skips DaemonSet and mirror pods, blocks on unmanaged pods, and retries
  PodDisruptionBudget refusals (429).
- The data-tier guard refuses when a pod that has not finished has
  `app.kubernetes.io/component` set to `database` or `events`.
- **Override**: `override: true` with a non-blank `overrideReason` (at most 256
  characters) skips only the data-tier guard. The reason is stored in the audit
  row. An override field without its pair returns 400. The quorum check is not
  affected by override.
- **Host cleanup**: the uninstall step runs the packaged K3s uninstall scripts,
  unmounts and removes `/run/k3s`, `/run/containerd`, and `/run/flannel`,
  deletes the CNI and flannel links, removes the K3s units, the sysctl, modules
  and tmpfiles drop-ins, `/usr/local/bin/k3s`, `/etc/rancher`, `/var/lib/rancher`,
  `/var/lib/kubelet`, `/var/lib/cni`, `/etc/cni`, `/opt/cni`, and the K3s logs.
  It then runs `daemon-reload` and fails with "left behind" if any listed path
  remains. Sysctl values and kernel modules stay active until the next reboot.
- Decommission can start from `ready`, `failed`, or `decommissioning` (retry).
- The Administration > Nodes **Remove** dialog requires the node name to be
  typed before submit and shows the credential field once. While a removal runs,
  its row shows a spinner and the list refreshes until the row is gone or failed.

## RBAC

The chart grants the service account three sets of permissions:

- `node-manager-decommission` (ClusterRole): list pods, evict pods, delete
  nodes.
- `node-manager-monitoring` (ClusterRole): list nodes and pods, list node
  events, and list `metrics.k8s.io` node usage. Read-only.
- `node-manager-enrollment` (ClusterRole): create and delete namespaces, create
  and get pods. The grant is cluster-wide because the canary namespace name is
  generated per run and RBAC cannot restrict creation by name. This is a
  deliberate trade-off to review.
- `node-manager-bootstrap-tokens` (Role in `kube-system`): create and delete
  Secrets for bootstrap tokens.
- `node-manager-server-token` (Role in the platform namespace): get the single
  Secret `node-manager-server-token` by name, for server joins only.

## Monitoring

`GET /v1/monitoring/nodes` (permission `platform.nodes.read`, no body or query
parameters, audited as `node.monitor`) merges registry nodes with Kubernetes
Node status and running pod counts. Each node also lists its non-finished pods
(namespace, name, phase, waiting reason, ready containers, restarts, creation time).
The pod count in the table opens a popup with that list. Kubernetes nodes without a registry entry
are returned with `enrollmentState: "unregistered"`. Such a node is reported with
role `server` when it runs the control plane; the UI shows it as **Not managed**
without a Join button, because it was bootstrapped outside the node manager.

- Status rules (`internal/monitor/status.go`): `unknown` when the heartbeat is
  missing or older than 60 seconds, or when the node is not in the cluster;
  `down` when Ready is `False` or `Unknown` (the node controller lost contact);
  `degraded` when a pressure or network condition is `True` or the node is
  cordoned; otherwise `ok`. The heartbeat is the node's `kube-node-lease`
  `renewTime` (the kubelet renews it about every 10 seconds). The Ready
  condition's `lastHeartbeatTime` is only the fallback when no Lease exists,
  because the kubelet updates it rarely. Staleness uses that timestamp, not the
  fetch time.
- Fail closed: if the Kubernetes read fails or no cluster is configured, every
  registry node is `unknown` with the reason, and `clusterAvailable` is false.
- A registry read failure or audit failure returns 503.
- The delegation contract allows `GET /v1/monitoring/nodes` exactly. Pod lists
  are not paginated yet, so a very large cluster can exceed the 1 MiB response
  limit and fail the read.
- Each node also lists its conditions (`conditions`: type, status, reason,
  message, last transition time) as reported by the kubelet. The Administration
  table opens them with a **Details** button.
- Metrics: `cpuUsage` and `memoryUsage` come from `metrics.k8s.io` and are shown
  as raw quantities next to the allocatable values. Node-exporter values are not
  read yet. A failed metrics read sets `metricsError` and keeps the rest.
- Events: `events` holds at most 5 recent events per node (`type`, `reason`,
  `message`, `count`, `lastSeen`), newest first, from `involvedObject.kind=Node`.
  A failed events read sets `eventsError`.
- Data services: `dataServices` lists the platform data tier per node. A
  `postgres-N` pod in `moduverdan-platform` is PostgreSQL; its role is the
  CloudNativePG `cnpg.io/instanceRole` label (`primary` or `replica`, or
  `unknown` when the label is missing). A `nats-N` pod is NATS with role
  `JetStream peer`. A K3s server is `etcd` with role `member`. Replication lag
  is not read yet.
- Details history: the popup loads `GET /api/admin/nodes/{id}/history` when it
  opens. The endpoint (`GET /v1/nodes/{id}/history`, `platform.nodes.read`,
  audited as `node.history.read`) returns the last 5 enrollment runs and the
  latest preflight report. Enrollments come from `enrollment_jobs`. Preflight
  keeps only the latest report per node (`node_reports`).

The gateway exposes it as `GET /api/admin/monitoring/nodes`, GET only, checked
against `platform.nodes.read`. The Administration > Nodes page shows one table
with registry nodes and cluster-only nodes (status, reason, role, address,
enrollment state, Kubernetes version, CPU and memory, pod count with a pod popup, last check).
A cluster read failure shows a banner and marks every node `unknown`.

Zones are not a column of the node model. Migration `006_drop_zone.sql` removes the
former `zone` column and the API no longer accepts or returns it. Placement uses
node labels instead. The registry's `labels` map (up to 32 entries) is passed to
`bootstrap.sh` as `--label KEY=VALUE` and written to the K3s `node-label` setting.
The convention is `moduverdan.io/zone` for the failure domain and
`moduverdan.io/storage` for the storage class. Charts spread pods across the
zone label with `ScheduleAnyway`, so clusters without the label still schedule.
Labels take effect only when the node registers. K3s does not re-read the config
for an existing node, and `bootstrap.sh` refuses a differing config, so change
labels with `kubectl label` on the node and keep the registry in sync.

`POST /v1/nodes/{id}/cordon` and `POST /v1/nodes/{id}/uncordon` (permission
`platform.nodes.manage`) change scheduling on a `ready` node through the cluster
API. Each call consumes the delegation nonce in the same transaction as a
`started` audit row (`node.cordon` or `node.uncordon`), then records `completed`
or `failed`. A node that is not `ready` returns 409, an unknown node 404, and a
cluster failure 502. The monitoring JSON carries `cordoned`.

`POST /v1/nodes/{id}/drain` (same permission and `ready` precondition) starts a
drain and returns 202 with the node. The nonce, a `started` audit row
(`node.drain`) and a `running` row in `drain_jobs` are written first. The drain
runs in the background with a 30-minute bound and then sets the job to
`completed` or `failed` and writes the audit outcome. `GET /v1/nodes/{id}/drain`
(read permission, audited as `node.drain.read`) returns the latest job with
`state`, `startedBy`, `startedAt` and `finishedAt`, or 404 when the node was
never drained. Removing a node deletes its `drain_jobs` rows with the other job
tables. The backend does not require the cordon.

In the Administration > Nodes table, a `ready` node with manage permission shows:

- **Pause** (not cordoned): cordons the node, then drains it. The agent or server
  keeps running and no longer receives workloads.
- **Resume** (cordoned): uncordons the node.
- **Drain** (cordoned): drains again, for example after new pods were scheduled.
- **Remove**: opens the Remove dialog, which decommissions the node (see above).

The Administration > Nodes **Join** dialog runs the whole flow in one go, using
the existing routes with the `Manage` permission. The header Join opens it
empty. A **Join** button on a row (cluster-only agent, registered, approved or
failed) opens it prefilled with that node's name and internal address. Cluster-only
control-plane nodes show **Not managed** instead.

1. Register (`POST /api/admin/nodes`, port 22, role agent). Skipped when a node
   with that name is already registered.
2. Trust host key: observe (`observe-host-key`), then confirm the observed
   fingerprint (`confirm-host-key`). The operator does not verify the
   fingerprint independently, so the join trusts whatever the admin network
   presents. The fingerprint is recorded in the audit trail for later review.
3. Read-only preflight. The join stops here if approval is blocked. The
   registry-reachability check requests `https://<registry host>/v2/` from the
   node, so the node must trust the internal CA (see the `registry` chart in the README).
4. Approve. Skipped when the node is already `approved` or `failed`.
5. Enroll, then poll `GET /api/admin/nodes/{id}/enrollment` until `ready` or
   `failed`.

The SSH credential is entered once per join. It is sent to preflight and to
enroll, held only in that request flow, and cleared from the form when the join
starts. It is never stored. Nodes already `ready` cannot be joined again.

Not yet implemented: removal from the monitoring
view, node-exporter values, data-tier replica lag, pod pagination,
status-change events, and Playwright tests.

## Startup

At start the service opens the registry, which pings PostgreSQL and applies its
migrations. Each attempt has a 10-second timeout. Failed attempts are retried
with a backoff from 1 s to 10 s, for up to three minutes
(`registryStartupWindow` in `cmd/node-manager/main.go`). The retries log
`node registry not ready, retrying` at WARN level. PostgreSQL can still be
starting when the pod starts, so a refused connection no longer causes a crash
loop. A configuration that stays broken, such as a wrong password or a missing
database, still fails after the window and the pod restarts.

## Nonce retention

Delegations live 30 seconds, and `Verify` rejects `now >= exp` without leeway
(`contracts/node-auth/v1/delegation.go`). Consumed nonces are pruned in batches
(1 to 10000 rows) when `consumed_at` is older than one hour. The service runs
the pruning at start and every 10 minutes.

Assumption: gateway and service clocks stay within the one-hour margin. Clock
skew beyond that margin could allow a replay after pruning. The preflight
checks the host clock, not the gateway clock.

## Verification status

- Unit tests and PostgreSQL integration tests pass for the registry, API,
  enrollment, and decommission paths. The chart lints and renders.
- A live enrollment reached `ready` on a test VM, and the canary passed.
- Deployed on `modurivon-1` (`moduverdan-platform`): the pod is Ready with
  zero restarts after the startup retry change. Its database connection uses
  `verify-full`.
- Decommission is not yet verified on a real cluster.

## Integration test setup

`NODE_MANAGER_TEST_DATABASE_URL` must point at a database whose name contains
`/nodes_test?`. Create the role and schema, then connect as the `node_manager`
role, not as a superuser, so the REVOKE and GRANT checks are meaningful:

```sh
CREATE ROLE node_manager LOGIN;
CREATE DATABASE nodes_test OWNER node_manager;
CREATE SCHEMA node_manager AUTHORIZATION node_manager;
```

Run the tests against a fresh database. `TestPostgresRegistry` fails on a
database that already contains rows from an earlier run, because the same actor
name is used by `cmd/node-manager`. `TestPostgresRegistryRoleIsolation` needs
`NODE_MANAGER_TEST_FOREIGN_DATABASE_URL` and is skipped without it.
