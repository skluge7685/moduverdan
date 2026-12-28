# First K3s node

## One-command install on a clean Linux VM

On a fresh Ubuntu or Debian VM, download the bootstrap script and run it as root. Minimal images may
not have `curl`, so install it first (`apt-get update && apt-get install -y curl`). The script then
installs git, clones the public repository to `/opt/moduverdan` and starts the installation:

```sh
curl -fsSL https://raw.githubusercontent.com/skluge7685/moduverdan/main/scripts/get-moduverdan.sh -o get-moduverdan.sh
sudo sh get-moduverdan.sh --api-name <ip-or-dns> [--domain <host>] [--disable-apparmor]
rm get-moduverdan.sh
```

`MODUVERDAN_DIR` and `MODUVERDAN_REF` (branch, tag or commit) change the clone location and version.
The same arguments can be passed to `scripts/install.sh` from an existing clone.
`--dry-run` prints the plan and changes nothing. The script runs in order: a read-only
preflight (`scripts/k3s/preflight.sh --new-cluster`), base packages, the pinned tools
from `scripts/install-k8s-tools.sh`, the values file `.installation/values-single-node.yaml`
(written once, then kept), `scripts/init.sh`, `scripts/k3s/bootstrap.sh` as the first server,
`scripts/k8s-install.sh` with `deploy/values/single-node.yaml` as the base, and the
`scripts/k8s-smoke.sh` gate, which is skipped inside an LXC container (see below). The kubeconfig is written to `/etc/moduverdan/kubeconfig`.

The defaults are a single PostgreSQL instance, internal CA TLS and no demo users. Change
parameters in `.installation/values-single-node.yaml` and run the script again.
`--disable-apparmor` is only needed on Ubuntu 26.04 with containerd 2.3 (see below).
Inside an LXC container the final `k8s-smoke.sh` gate is skipped with a warning, because
kube-router cannot program NetworkPolicies there. Use a KVM VM for a verified install.
The script shows progress as `==> [n/9  NN%] Title` for each step, sub-steps as `  > Title`, and results as `    [ ok ]`, `    [warn]` or `    [fail]`. The smoke test shows `[NN/24 NN%] check ... [ ok ]`. The shared output code is in `scripts/k3s/output.sh`.
At the end it prints the portal URL, the first login user and its generated password (a
temporary password, changed at the first login), and the Keycloak admin password. The first
user is created by `scripts/create-first-user.sh` through the Keycloak admin API. The
credentials are also written to `/etc/moduverdan/first-login.txt` (mode 600). The install
log `/var/log/moduverdan-install.log` contains the same output if you tee it there.
Images are pulled from `ghcr.io/skluge7685` at the tag of the scaffold version by default.
The first real run on a clean VM is still open (see `AI-INBOX.md`).

The notes below describe the first node that was set up by hand.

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
