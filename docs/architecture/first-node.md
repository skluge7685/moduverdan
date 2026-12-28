# First K3s node

The platform first ran on one VM (`modurivon-1`, Ubuntu 26.04, 192.168.40.217)
as a K3s v1.37.3 cluster with embedded etcd.

- API name: `moduverdan-k3s.local`, an `/etc/hosts` entry for now.
- Flannel backend: `wireguard-native`. Secrets are encrypted at rest.
- The kubeconfig is `~/.kube/moduverdan-vm.yaml` on Node 1, and the values are
  `.installation/values-vm.yaml`. Neither is in the repository.

Verification: `scripts/k8s-smoke.sh --context default --values
.installation/values-vm.yaml` passes all 17 cluster checks (routing, TLS, OIDC,
rate limit, default-deny, and a module backend reaching only its database and
the event stream) and all 7 Playwright tests. The same checks pass on k3d in CI.

An earlier attempt on Node 1, an LXC container, failed. K3s' policy controller
could not program iptables there (`Message too long`, a netlink buffer the
container cannot raise), so policies were not enforced. Node 1's K3s was
removed.

AppArmor deviation: on Ubuntu 26.04 (AppArmor 5, containerd 2.3) every
container process gets the label `cri-containerd.apparmor.d//&unconfined`. The
default profile then denies signals inside the container, so PostgreSQL cannot
start. The node runs with `scripts/k3s/bootstrap.sh --disable-apparmor`, a
containerd drop-in that removes the AppArmor layer on this node only. Seccomp,
non-root, dropped capabilities, read-only file systems, Pod Security and network
policies stay active. This is for the test node only.

PostgreSQL serves TLS on this node (cert-manager certificate `postgres-tls`). The
PgBouncer pooler accepts only TLS (`client_tls_sslmode=require`). The platform, the
reference module and Keycloak connect through the pooler with `sslmode=verify-full`
and the CA from the `global.tls.caSecret` Secret, which the install script copies into
the platform and modules namespaces. The node manager connects with `sslmode=verify-full`
as well. The `Cluster` also rejects plain connections (`pg_hba` rule
`hostnossl all all all reject`). The operator's replication and pooler rules are fixed
and stay TLS-only.

The web shell serves its fonts (DM Sans, Manrope) from its own origin, and its
CSP allows fonts only from `'self'`. Keycloak runs the image built from
`deploy/keycloak/Dockerfile`, not the stock image, and starts with `--optimized`.

Data tier on this node (`moduverdan-platform`): PostgreSQL runs as a CloudNativePG
cluster with two instances on modurivon-1 and modurivon-2 and synchronous
replication. PgBouncer (`postgres-pooler`, two replicas) sits between the
gateway, Keycloak and the reference backend and PostgreSQL. JetStream runs as
three peers (`nats-0..2`) and the `PLATFORM` stream is R3. Keycloak runs two
replicas that share sessions through Infinispan (`keycloak-discovery`). The
PodDisruptionBudgets cover NATS, Keycloak, the pooler, gateway, shell and
node manager.

Two nodes are not HA. Two of the three NATS peers and both Keycloak pods can share
a node, so losing modurivon-2 can cost JetStream quorum. Failover drill
(reboot of modurivon-2, 2026-12-18): the node was Ready again after about two
minutes. The PostgreSQL primary restarted in place and was not promoted. The
pooler, gateway and one Keycloak pod restarted; that Keycloak pod hit a JDBC
connection timeout through the pooler and recovered after about ten minutes,
so the pooler is a single point for Keycloak here. NATS kept its three-peer
quorum with the stream and consumer.

Deployer: a namespace-scoped ServiceAccount with a Role limited to the resources
the deployment needs; the smoke test checks its permissions.

Open items for this node are tracked in `AI-INBOX.md` under "Harden the first
deployment".
