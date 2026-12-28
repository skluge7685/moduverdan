# Moduverdan

Moduverdan is a modular application platform targeting K3s, Helm, Traefik,
PostgreSQL, NATS JetStream, and Keycloak OIDC. Its platform services use Go;
the web shell and module frontends use React, TypeScript, and Vite.

## Current implementation

The repository contains an early vertical slice: a Go OIDC gateway, a React
web shell with an admin module-approval flow, a separate Go reference backend,
and an isolated React reference frontend. The gateway persists module
installations and a JetStream outbox in PostgreSQL. The reference frontend and
backend are independently buildable.

The slice is verified end to end on Node 1 with Docker Compose: Keycloak OIDC
login, an admin installing the signed reference module, module data persisted
in its own PostgreSQL schema and role, a versioned `platform.modules.installed.v1`
JetStream event published through the transactional outbox and consumed
idempotently by the module (a `processed_events` marker and the resulting note
are written in one transaction), and server-side
authorization (see `e2e/`).

This is not yet a Kubernetes module installer: installation records metadata
and queues an event, but does not deploy module OCI images from a bundle. The
platform services themselves deploy to K3s with the Helm charts described under
[Kubernetes](#kubernetes), verified on a throw-away cluster. The GitHub Actions workflow (lint, tests with coverage gates, E2E, reproducible
image builds, vulnerability scans) passes on GitHub-hosted runners. See
[`AI-INBOX.md`](AI-INBOX.md) for acceptance criteria and status.

## Naming your application

The application's name is defined once, in the committed file `app.json`
(`name`: a lowercase slug such as `acme-shop`; `displayName`: shown to users).
`scripts/init.sh --name acme-shop --display-name "Acme Shop"` changes it and
derives everything else from it:

| Derived from the name | Where |
| --- | --- |
| PostgreSQL database (`acme_shop`) and Docker Compose project | `.env` (`APP_DB_NAME`, `COMPOSE_PROJECT_NAME`) |
| Keycloak realm and client (`acme-shop`, `acme-shop-local`) | rendered from `deploy/helm/data/files/realm.template.json` |
| Session and login cookies (`acme_shop_session`, ...) | gateway, so two applications on one host never share sessions |
| Display name, page title and brand mark | gateway `GET /api/app`, used by the web shell |

Event streams and subjects (`PLATFORM`, `platform.…`), the internal
`X-Platform-*` headers and the container paths are neutral and need no
renaming. What stays "moduverdan" is the scaffold's own identity: the Go module
paths, the manifest contract version `moduverdan.io/v1` and the
`-- moduverdan:allow-breaking:` migration annotation. `scripts/verify-app-name.sh`
checks a running stack, and CI runs the whole end-to-end suite under the default
name and under `acme-corp`. An existing `.env` is never overwritten; delete it
and run `scripts/init.sh` again if it predates `app.json`.

## Starting an application from moduverdan

moduverdan is the scaffold; a real application starts as either a **fork** or a
plain **copy** of this repository. For a copy, run `git init` in it first (the
secret scan needs a repository). Then initialise the installation:

```sh
scripts/init.sh        # or: make init
```

The script is idempotent and creates everything that must be unique per
installation, none of which is ever committed: `.env` with a generated
`MODULE_BACKEND_SHARED_SECRET`, the module signing key in `.installation/`
(owner-only), and the matching `trust-anchor.pub` and `manifest.sig` next to
the module bundle. The repository ships no trusted key, and the gateway refuses
to start without `MODULE_TRUSTED_PUBLIC_KEY_PATH`. Run `make init` again after
changing a module manifest to re-sign it. `dev/check_secrets.py` (part of
`make contracts` and CI) fails if a private key, token or any of these files
would be committed. Container deployments mount `manifest.sig` and
`trust-anchor.pub` at `/etc/platform/`.

## Updating from the original

An application keeps receiving updates from the original moduverdan repository.
This works the same for a fork and for a plain copy, because it does not rely on
a shared git history:

```sh
scripts/update.sh init              # once: record which release you started from, then commit .upstream.json
scripts/update.sh check             # what is new? (--pre includes pre-releases)
scripts/update.sh update            # prepare the update on its own branch update/upstream-<version>
scripts/update.sh update --apply    # ... and fast-forward your branch to it (also applies an already prepared branch)
scripts/update.sh rollback          # revert the last applied update
```

`init` reads `scaffold.json` (shipped by the original, matched against the
release tag by the release workflow) or `--repo URL --version X.Y.Z`. The record
in `.upstream.json` holds the repository, the release and its commit; a release
tag that later moves is refused. An update is a three-way merge of the recorded
release, your branch and the new release, computed on git objects only (git ≥
2.40), so your working tree is never touched. Rules:

- **Application-owned files** keep your version and never conflict: `app.json`,
  `.upstream.json`, any paths listed under `owned` in `.upstream.json`, and the
  untracked `.env` and `.installation/`. If you do not have such a file yet
  (for example `app.json` in a copy made before it existed), the original's
  version is added once as a starting value and never overwritten afterwards.
  Your own modules are additions the merge simply keeps.
- A conflict in any other file aborts the update with the file list; nothing is
  changed. `--keep-conflicts` leaves a separate worktree with conflict markers
  to resolve by hand.
- New or changed database migrations must pass `dev/check_migrations.py`
  (released migrations are immutable, no breaking statements); `--verify "make
  test"` additionally runs any command in a checkout of the result.
- `--apply` tags your previous state `pre-update/<version>`; `rollback` reverts
  the update commit. The database is not reverted: updates only add
  backward-compatible migrations, so the previous version keeps working.

After applying an update run `scripts/init.sh` again; it re-derives local files
and re-signs the module manifest. Start from a release tag (`git clone --branch
vX.Y.Z` or the release archive), not from an arbitrary commit of `main`.

## Local development

Requirements: Go (the modules declare their required toolchain), Python 3 with
`venv` support, Docker Compose v2, and network access to download Node.js
22/npm 11 and project dependencies. On minimal Ubuntu installs, add the
matching `python3-venv` package. `make setup` runs `make init`, installs the
Python schema validator, and installs Go and web dependencies.

```sh
make setup
make dev
```

The local demo uses Keycloak at `http://localhost:8082`, the shell at
`http://localhost:5173`, the reference frontend at `http://localhost:5174`,
and the gateway at `http://localhost:8080`. Demo credentials are defined only
for local development in the realm import; do not reuse them elsewhere.

### Opening the stack from another computer

When the stack runs on a VM (for example Node 1 over Remote SSH) and you open
the shell from another machine, tell the installation which address the
browser uses; `localhost` would point at your own computer:

```sh
scripts/init.sh --host 192.168.40.128   # the VM's IP or name
make dev                                # restart; Keycloak re-imports the realm on a fresh container
```

`DEV_HOST` in `.env` is set by this command (the default is `localhost`, and
it is kept when you run `init.sh` again). It rewrites `OIDC_ISSUER_URL`,
`OIDC_REDIRECT_URL`, `PUBLIC_ORIGIN`, `MODULE_FRONTEND_ORIGIN` and
`MODULE_FRONTEND_URL` in `.env` and the redirect URIs and web origins in the
Keycloak realm. Services still talk to each other over `localhost`. The
ports 5173, 5174, 8080 and 8082 must be reachable from your computer. If
Keycloak already ran with the old address, recreate its container
(`docker compose down`); the realm import only happens on first start. Over
plain HTTP, Keycloak accepts private network addresses only; a public address
needs TLS.

VS Code's **Run and Debug** profiles launch either Go service after starting
the local dependencies. The same checks are available as VS Code tasks and
`make` targets:

| Target | Purpose |
| --- | --- |
| `make lint` | golangci-lint, ESLint, and type checks |
| `make test` | manifest contract, Go unit tests, and Vitest coverage gates |
| `make test-integration` | Go tests against PostgreSQL and JetStream in a dedicated `moduverdan_test` database, with 85 % overall and 90 % authentication/authorization/module-management coverage gates |
| `make test-e2e` | Playwright against a running `make dev` stack (first run: `npx playwright install --with-deps chromium` in `e2e/`) |
| `make init` | create per-installation secrets and the signing key, and (re-)sign the module manifest; update migration checksums in the manifest first |

Module PostgreSQL roles may not create schemas: schemas and roles are
provisioned by `dev/postgres/init.sql`, and migrations only create objects
inside the module's own schema.

## Addresses

No address is built into a production deployment. The gateway runs as
`PLATFORM_ENV=production` unless told otherwise and then requires
`DATABASE_URL`, `NATS_URL`, `OIDC_ISSUER_URL`, `OIDC_REDIRECT_URL`,
`PUBLIC_ORIGIN`, `MODULE_BACKEND_URL`, `MODULE_FRONTEND_ORIGIN` and
`MODULE_FRONTEND_URL`. It refuses `localhost`, loopback and IP-literal
hosts in all of them: services are reached by Kubernetes Service DNS and the
public domain, so an address can move to another node without a change.
(`NATS_URL` may list several servers separated by commas. The GitHub API
address names an external service and is not covered.) Only
`PLATFORM_ENV=development`, which `.env.example` sets for the Compose stack,
fills in the local defaults and allows local addresses.

## Kubernetes

The platform runs on K3s. One Helm chart per service lives in `deploy/helm/`
(`gateway`, `shell`, `reference-module`, `data`) next to a cluster-level
`base` chart and a shared library chart; each is installed and upgraded on
its own, so a service can be released without the others. Values common to all
of them (domain, namespaces, registry) are in `deploy/values/<environment>.yaml`.

| Chart | Contents |
| --- | --- |
| `base` | Namespaces (`restricted` Pod Security), default-deny NetworkPolicies, certificate issuer (internal CA or ACME), certificates, DNS and HTTPS redirect settings |
| `data` | PostgreSQL as a CloudNativePG cluster (two instances, synchronous replication), NATS JetStream and Keycloak for the first two nodes; the multi-node data tier extends it |
| `gateway` | Gateway behind the ingress at `/api` and `/auth`, rate limit, network policy |
| `shell` | Web shell at the application host |
| `reference-module` | Reference backend and frontend in the modules namespace, on their own host |

Hosts derive from `global.domain` (`app.`, `id.` and `mod.` prefixes) or are set
explicitly under `global.hosts`; nothing else names an address.
`scripts/check-charts.sh` renders every chart with two domains and fails when
a host is spelled out, or when `localhost` or an IP literal appears.
Credentials are generated by `scripts/k8s-secrets.sh` straight into
Kubernetes Secrets and are never part of values or Helm history. Public
certificates come from cert-manager; pods reach the public host names through
a cluster DNS rewrite to the ingress, so the OIDC discovery works from inside
the cluster.

Install on an existing cluster (the context must be named; there is no
default target):

```sh
scripts/install-k8s-tools.sh                 # pinned helm, kubectl, k3d (checksums verified)
scripts/k8s-install.sh --context CONTEXT --values deploy/values/<environment>.yaml
scripts/k8s-install.sh --context CONTEXT --values ... --only gateway   # upgrade one service
```

The `data` chart needs `keycloak.image`: a Keycloak image built with
`deploy/keycloak/Dockerfile` (`kc.sh build` with PostgreSQL, Infinispan and
the Kubernetes discovery stack) and pushed to the registry. Keycloak starts
with `--optimized` and has no build step at runtime, so the Helm values must name
that image; the install fails without it.

The base chart also creates a `deployer` ServiceAccount in the platform and
modules namespaces (`deploy/helm/base/templates/deployer-rbac.yaml`). It can
manage only the namespaced objects of the charts (workloads, services, network
policies, certificates, CloudNativePG clusters and poolers, and so on). It cannot
grant RBAC, open a shell in a pod, mint tokens or touch cluster-scoped objects.
Two limits remain: Helm keeps its release records in Secrets, so the deployer
can read and write every Secret in those two namespaces, including the database
credentials; and a principal that can create pods can run them under any
ServiceAccount in the same namespace. Namespaces, ClusterIssuers, HelmChartConfig
and the operators stay with the administrator, who runs `scripts/k8s-install.sh`
and issues a token with `kubectl create token deployer -n NAMESPACE`.

The default install includes the `registry` chart (`deploy/helm/registry`): a
private image registry at `registry.<domain>` with TLS from the internal CA, used
by the node preflight to check reachability. Clients must trust the CA. The
node-manager reads the host from `global.registryHost`; it falls back to
`global.imageRegistry` when unset.

`scripts/k8s-smoke.sh` proves the deployment on a throw-away K3s cluster in
Docker (k3d): TLS and routing through Traefik, the OIDC login, the network
policies (a module backend reaches its database and the event stream but not
the gateway or another module), the deployer's permissions and the whole Playwright suite. It needs ports
80 and 443 and about 2 GiB of memory, and deletes the cluster afterwards.
The values in `deploy/values/k3d-test.yaml` are for that test only (internal
CA, demo users, no image verification). The same checks run against an existing
cluster with `scripts/k8s-smoke.sh --context CONTEXT --values FILE`; this also
installs or upgrades charts and creates test workloads and data.

### Preparing a host as a K3s node

```sh
scripts/k3s/preflight.sh --api-name API_NAME          # read-only checks, pass/warn/fail
scripts/k3s/bootstrap.sh --api-name API_NAME --dry-run  # shows every step without changing anything
sudo scripts/k3s/bootstrap.sh --api-name API_NAME
```

The first server is installed with embedded etcd and a stable API name
(`--tls-san`), so more servers and agents can join later through that name
without a datastore migration or new certificates; `flannel-backend` defaults
to `wireguard-native` for encrypted pod traffic. An external agent still needs
a separate private route to the API; Flannel does not provide that route. The K3s binary and
its install script are verified against the SHA-256 values pinned in
`deploy/k3s/k3s.env` before the host is touched, the join token is read from a
file and never printed, and an existing different configuration is never
overwritten. Inside an LXC container (such as Node 1 on Proxmox) the script
also provides `/dev/kmsg`; the host owns kernel modules, so `wireguard` cannot
be verified from inside. Network policies can fail there too: K3s' policy
controller needs a netlink buffer that the container cannot raise, and then
leaves some pods unprotected without any visible error, so run the smoke test
against such a node (below) before relying on module isolation. A VM or bare
metal host does not have this limitation. Ubuntu 26.04 (AppArmor 5 with containerd
2.3) is another case: containerd's default AppArmor profile denies signals inside a
container, so PostgreSQL cannot start. `--disable-apparmor` writes a containerd
drop-in that turns the profile off for the whole node; it is a documented,
loud deviation for test nodes only. Re-test on the chosen host before removing
this workaround.
`scripts/test-k3s-scripts.sh` tests
the scripts without installing anything, including that a tampered download is
rejected.

The node-manager's SSH preflight reuses the manual host script, but does not
yet collect all evidence required for approval. Non-root SSH users are
currently rejected because sudo authentication has not been implemented.
Nodes are managed under Administration > Nodes. A single table shows registered
nodes and cluster-only Kubernetes nodes. The Join dialog registers a node,
trusts its observed SSH host key, runs a read-only preflight, approves and
enrolls it. A row's Join button starts the same dialog for a node that is
already in the list.

The standalone node-manager binary and image expose the metadata registry
(`GET` and `POST /v1/nodes`), credential-free SSH host-key observation, and a
read-only SSH preflight; they do not join hosts. Observed fingerprints are untrusted until independently
verified on the host. An administrator can separately enter and confirm the
verified fingerprint; that decision is stored and audited.
The API requires TLS 1.3 client certificates and a request-bound, short-lived
Ed25519 delegation from the gateway. The optional gateway proxy and Nodes view
support registration, host-key observation and confirmation, read-only
preflight, approval, enrollment, and cordon, uncordon and drain. The API must
not be exposed publicly. Configure
`PLATFORM_ENV`, `NODE_MANAGER_DATABASE_URL`, `NODE_MANAGER_LISTEN`,
`NODE_MANAGER_HEALTH_LISTEN`, `NODE_MANAGER_TLS_CERT`,
`NODE_MANAGER_TLS_KEY`, `NODE_MANAGER_CLIENT_CA`,
`NODE_MANAGER_GATEWAY_PUBLIC_KEY`, `NODE_MANAGER_ALLOWED_SSH_CIDRS`,
`NODE_MANAGER_POD_CIDRS`, and `NODE_MANAGER_SERVICE_CIDRS` explicitly.
The database role must own an existing `node_manager` schema. Production
requires a database DNS name and `sslmode=verify-full`; the in-cluster database
meets this with the TLS certificate described below. The separate health listener
serves `/healthz` and `/readyz` and must be restricted to trusted probes.
To enable the gateway proxy, set `NODE_MANAGER_URL` to the service's HTTPS
origin and configure `NODE_MANAGER_CA`, `NODE_MANAGER_CLIENT_CERT`,
`NODE_MANAGER_CLIENT_KEY` and `NODE_MANAGER_DELEGATION_KEY` as paths to
trusted PEM files. The last file is an Ed25519 PKCS#8 private key whose public
key the node-manager trusts. All five settings are required together; leaving
them all unset disables the proxy. The proxy checks node permissions and
origin and does not forward browser credentials.

The opt-in `deploy/helm/node-manager` chart deploys the registry with a private
service and restrictive NetworkPolicies. It requires explicitly configured
`network.allowedSSH`, `network.podCIDRs` and `network.serviceCIDRs`, plus a
pre-provisioned database role and schema. The `node-manager-database` Secret
must contain `database-url` with `sslmode=verify-full` and an `sslrootcert`
pointing to `/etc/node-manager/postgres-ca.crt`. The `node-manager-trust` Secret
must contain `tls.crt`, `tls.key`, `client-ca.crt`, `gateway.pub`, and
`postgres-ca.crt`. When `nodeManager.enabled=true` in the gateway chart,
the `node-manager-gateway-trust` Secret must contain `ca.crt`, `tls.crt`,
`tls.key` and `delegation.key`. Certificates must identify the configured
service DNS names and be issued for the appropriate client/server usage. These
secrets and the database role are operator-provisioned; no keys or passwords
are generated by the chart. The `data` chart serves PostgreSQL over TLS with a
certificate from the cluster CA (`postgres-tls`), so `verify-full` works against
the in-cluster database. To permit host-key observation, the
operator must explicitly set `network.allowSSHObservation=true`; the chart then
permits TCP egress only to the configured SSH CIDRs. The service independently
checks each resolved target against its address policy before connecting. Set
`network.clusterAPIName` to the stable cluster API DNS name for monitoring and
the Join flow. Setting `network.kubeAPIURL` (for example
`https://kubernetes.default.svc:443`) and `network.kubeAPICIDR` (the control-plane
address) enables the cluster client: the chart mounts a projected service-account
token and the cluster CA, the service re-reads the rotated token on each request,
and egress is allowed to the API on 443 and to `kubeAPICIDR` on 6443.
Without `kubeAPIURL` the monitoring view reports that the cluster API is not
configured. The preflight reuses the manual host script, does not yet collect
all required evidence and cannot authorize enrollment. One-time credentials
are not stored or logged, and short-lived buffers are encrypted and cleared
on a best-effort basis; browser, Go runtime and SSH library copies cannot be
guaranteed erased. Non-root sudo and encrypted private keys are not supported
by the current preflight.

## Audit log

Security-relevant actions are written to the append-only `platform.audit_log`
table (database triggers reject UPDATE, DELETE and TRUNCATE): logins and
logouts, failed logins, module preview/installation, module writes and every
request denied by an authorization check, each with actor, outcome, remote
address and non-sensitive details. Cookies, tokens and secrets are never
recorded. Administrators can read the latest entries at
`GET /api/admin/audit?limit=50` (the read itself is audited). A failing audit
store is logged as an error but does not block the audited action.

## Releases

Pushing a tag `vX.Y.Z[-pre]` runs `.github/workflows/release.yml`: the full CI
must pass, then the gateway and reference images are built reproducibly,
pushed to `ghcr.io/<owner>/moduverdan/<image>`, signed by digest with keyless
cosign (GitHub OIDC), and the signature is verified in the workflow before a
GitHub release with `image-digests.txt` is created. Verify an image yourself:

```sh
cosign verify \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/<owner>/moduverdan/.github/workflows/release.yml@refs/tags/<tag> \
  ghcr.io/<owner>/moduverdan/<image>@<digest>
```

The reference frontend image is configured at start through `GATEWAY_ORIGIN`
and `SHELL_ORIGIN`; there are no environment-specific builds. Database
migrations are checked by `dev/check_migrations.py`: migrations that exist at the
latest `v*` release tag are immutable, and breaking statements in new migrations
need an explicit `-- moduverdan:allow-breaking: <reason>` comment. On `main`, CI
uses that release tag as the base instead of the previous push.

The deployable charts (`base`, `data`, `registry`, `gateway`, `node-manager`,
`shell`, `reference-module`) are published the same way as OCI artifacts at
`oci://ghcr.io/<owner>/moduverdan/charts/<chart>`, with the release version as
chart version and a keyless cosign signature on each chart digest. The
digests are listed in `image-digests.txt` with the images. Verify a chart:

```sh
cosign verify \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/<owner>/moduverdan/.github/workflows/release.yml@refs/tags/<tag> \
  ghcr.io/<owner>/moduverdan/charts/<chart>@<digest>
```

Every release also carries `reference-module-bundle.tar.gz`: the reference
module pinned to the published image digests, with a keyless Sigstore
signature, verified in the workflow. See
[module bundles](docs/module-contract/bundle.md) for the format, the checks
the gateway runs before approval and the sources (upload, GitHub release).

## Start here

- [Architecture overview](docs/architecture/overview.md)
- [Architecture decision records](docs/architecture/adr/)
- [Module manifest schema](docs/module-contract/manifest.schema.json)
- [Module bundles and installation](docs/module-contract/bundle.md)
- [Reference module manifest](modules/reference/manifest.json)
- [Contributor instructions](.github/copilot-instructions.md)

## Validate the current contract

Node 1 is an Ubuntu 24.04 development/test host. This repository does not yet
bootstrap it or deploy workloads. Do not point deployment tooling at a live
cluster until the target-scoped kubeconfig and deployment procedure are
implemented and reviewed.
