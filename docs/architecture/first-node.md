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

Open items for this node are tracked in `AI-INBOX.md` under "Harden the first
deployment", including the AppArmor deviation on Ubuntu 26.04.
