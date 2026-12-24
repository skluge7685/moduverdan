# Module bundles and installation

A module is installed from a **bundle**: a `tar.gz` that carries the manifest,
its signature and the migration files. The gateway verifies the bundle before
an administrator can approve it and verifies it again at installation time
against the current policy.

## Bundle format

| File | Purpose |
| --- | --- |
| `manifest.json` | Validated against [manifest.schema.json](manifest.schema.json). |
| `manifest.sig` | Base64 Ed25519 signature of `manifest.json` (trust-anchor keys). |
| `manifest.sigstore.json` | Sigstore bundle for `manifest.json` (keyless, e.g. GitHub Actions). |
| migration files | Exactly the paths listed in the manifest, nothing else. |

At least one valid signature is required. Anything else in the archive, unsafe
paths, links, more than 200 files, files over 2 MiB or archives over 10 MiB
(compressed or unpacked) are rejected.

## Checks

Every check is reported by name in the preview (a failed check never stops the
others); one failure blocks approval.

1. `schema` – manifest matches the contract.
2. `signature` – Ed25519 against `MODULE_TRUSTED_PUBLIC_KEY_PATH` and/or a
   Sigstore bundle against the configured identity. Missing signatures fail.
3. `identity` – the module id is not reserved for the platform.
4. `migrations` – files exist, match the checksums in the manifest and pass the
   unsafe-SQL scan (no foreign schemas, roles, grants, `COPY`, `SECURITY DEFINER`,
   `search_path` changes and similar).
5. `images` – pinned by digest and inside `MODULE_ALLOWED_IMAGE_PREFIXES`.
6. `image-signatures` – `cosign verify` for both images (`MODULE_IMAGE_VERIFICATION=cosign`).
7. `compatibility` – platform version satisfies the manifest constraint
   (a pre-release counts as its release); the Kubernetes constraint is
   enforced at approval when `KUBERNETES_VERSION` is configured (the platform
   deploys to that cluster version), when `bundletool verify` gets
   `--kubernetes-version` (the release workflow passes the K3s pin), and only
   reported otherwise.
8. `namespaces` – permissions, routes and menus stay in the module's namespace
   and menu permissions are declared.
9. `events` – published subjects start with the module id; consumers are idempotent.
10. `resources` – CPU/memory are valid, requests do not exceed limits and
    limits stay within the platform maximum.

## Sources

- **Reference module** shipped in the gateway image (`MODULE_REFERENCE_BUNDLE_DIR`).
- **Upload** – `POST /api/admin/modules/preview` with a multipart bundle.
- **GitHub release** – `repository`, `tag` and optionally `asset`. The repository
  must be listed in `MODULE_GITHUB_REPOSITORIES`; the asset must be named
  `module-bundle.tar.gz` or `<name>-module-bundle.tar.gz` (exactly one). Only
  https redirects are followed and the download size is limited. Private
  repositories need `MODULE_GITHUB_TOKEN`.

A successful preview returns a `candidateId` (valid for one hour);
`POST /api/admin/modules/install` with that id installs it. Modules other
than `reference` end as `approved` and are not routed or shown in the
navigation until a frontend is deployed for them.

## Configuration

| Variable | Meaning |
| --- | --- |
| `MODULE_ALLOWED_IMAGE_PREFIXES` | Required. Comma-separated registry prefixes. |
| `MODULE_TRUSTED_PUBLIC_KEY_PATH` | File with trusted Ed25519 public keys, one per line. |
| `MODULE_IMAGE_VERIFICATION` | `cosign` (verify) or `none` (development only; reported as *NOT verified*). |
| `MODULE_SIGSTORE_IDENTITY_REGEXP`, `MODULE_SIGSTORE_ISSUER` | Accepted keyless identity; required for `cosign`. |
| `MODULE_GITHUB_REPOSITORIES`, `MODULE_GITHUB_TOKEN`, `MODULE_GITHUB_API_URL` | GitHub release source. |
| `PLATFORM_VERSION` | Written by `scripts/init.sh` from `scaffold.json`. |
| `KUBERNETES_VERSION` | Cluster version the Kubernetes constraint is checked against. Set by the gateway chart from the K3s pin (`scripts/k8s-install.sh`). |

## Tooling

```sh
make bundle        # packs the signed reference module to .installation/reference-bundle.tar.gz
go -C services/gateway run ./cmd/bundletool verify --bundle ../../.installation/reference-bundle.tar.gz \
  --platform-version 0.1.0 --trust-anchor ../../.installation/trust-anchor.pub \
  --allowed-image-prefix ghcr.io/ --allow-placeholder-digests
```

`bundletool stage` pins image digests into a manifest, `pack` builds a
deterministic archive and `verify` runs the gateway's checks offline.

## Releases

`release.yml` publishes `reference-module-bundle.tar.gz` with every release:
the images are pinned by digest, the manifest is signed keylessly and the
finished bundle is verified (including image signatures) before it is
uploaded. Install it with the repository's workflow identity:
`MODULE_SIGSTORE_IDENTITY_REGEXP=^https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/tags/.*$`.

## Migrations

The module backend applies its versioned migrations itself at start. Each
migration is tracked with a checksum, and a retry is safe. Migrations run only
for the module's own schema and role. Per-module role and schema provisioning
at install time is still open in `AI-INBOX.md`.
