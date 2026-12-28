#!/usr/bin/env bash
# Installs a single-node Moduverdan platform on a fresh Ubuntu or Debian VM with one command:
#
#   git clone https://github.com/skluge7685/moduverdan.git && cd moduverdan && sudo scripts/install.sh
#
# The steps run in order and each one is safe to repeat: the preflight gates everything, existing
# installation files are kept, and the K3s, chart and secret steps are idempotent. A failed step stops the
# script and names the step. Nothing is changed by --dry-run, which prints the plan.
#
# Usage: sudo scripts/install.sh [--api-name NAME] [--domain DOMAIN] [--image-registry HOST/PATH]
#          [--image-tag TAG] [--first-user NAME] [--disable-apparmor] [--dry-run]
#   --api-name        stable name of the cluster API (default: the VM's primary IPv4 address)
#   --domain          base domain of the public names (default: <ip>.nip.io, or the API name if it is a DNS name)
#   --image-registry  where the release images live (default: ghcr.io/skluge7685/moduverdan)
#   --image-tag       release image tag (default: v plus the version in scaffold.json, as the release workflow tags it)
#   --first-user      first portal login (default: admin@moduverdan.local); its password is generated and shown at the end
#   --disable-apparmor  passed to bootstrap.sh; only for test VMs (see docs/architecture/first-node.md)
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
values="$root/.installation/values-single-node.yaml"
kubeconfig="/etc/moduverdan/kubeconfig"
version="$(sed -n 's/.*"version": *"\([^"]*\)".*/\1/p' "$root/scaffold.json" | head -1)"

api_name="" domain="" image_registry="ghcr.io/skluge7685/moduverdan" image_tag="v$version" first_user="admin@moduverdan.local"
disable_apparmor=0 dry_run=0 current_step="start" steps_done=0 steps_total=9

usage() { printf 'usage: sudo %s [--api-name NAME] [--domain DOMAIN] [--image-registry HOST/PATH] [--image-tag TAG] [--first-user NAME] [--disable-apparmor] [--dry-run]\n' "$0" >&2; exit 2; }
while [[ $# -gt 0 ]]; do
  case "$1" in
    --api-name) api_name="${2:?--api-name needs a value}"; shift 2 ;;
    --domain) domain="${2:?--domain needs a value}"; shift 2 ;;
    --image-registry) image_registry="${2:?--image-registry needs a value}"; shift 2 ;;
    --image-tag) image_tag="${2:?--image-tag needs a value}"; shift 2 ;;
    --first-user) first_user="${2:?--first-user needs a value}"; shift 2 ;;
    --disable-apparmor) disable_apparmor=1; shift ;;
    --dry-run) dry_run=1; shift ;;
    -h|--help) usage ;;
    *) usage ;;
  esac
done

die() { printf 'install: %s\n' "$*" >&2; exit 1; }
step() { current_step="$1"; steps_done=$((steps_done + 1)); printf '\n==> [%d/%d %d%%] %s\n' "$steps_done" "$steps_total" $((steps_done * 100 / steps_total)) "$1"; }
run() { if [[ "$dry_run" -eq 1 ]]; then printf '    would run: %s\n' "$*"; else "$@"; fi; }
trap 'die "stopped during step: ${current_step}. Fix the reason above and run the command again; it is safe to repeat."' ERR

[[ "$(uname -s)" == Linux ]] || die "Linux is required"
[[ -n "$version" ]] || die "cannot read the version from scaffold.json"
[[ "$dry_run" -eq 1 || "$(id -u)" -eq 0 ]] || die "run as root: sudo $0"
# shellcheck disable=SC1091
. /etc/os-release 2>/dev/null || die "cannot read /etc/os-release"
case "${ID:-}" in ubuntu|debian) ;; *) die "Ubuntu or Debian is required, found ${ID:-unknown}" ;; esac

if [[ -z "$api_name" ]]; then
  api_name="$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -1)"
  [[ -n "$api_name" ]] || die "cannot find the primary IPv4 address; pass --api-name"
fi
[[ "$api_name" =~ ^[a-z0-9.-]+$ ]] || die "--api-name must be lowercase letters, digits, dots and dashes: $api_name"
if [[ -z "$domain" ]]; then
  if [[ "$api_name" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then domain="$api_name.nip.io"; else domain="$api_name"; fi
fi
printf 'install: Moduverdan %s on %s (API name %s, domain %s, images %s:%s)\n' \
  "$version" "${PRETTY_NAME:-$ID}" "$api_name" "$domain" "$image_registry" "$image_tag"
[[ "$dry_run" -eq 0 ]] || printf 'install: dry run, nothing is changed\n'
printf 'install: this installs K3s (single node), cert-manager (internal CA), CloudNativePG (PostgreSQL),\n'
printf 'install: Keycloak (login), the gateway, the shell (portal), the node manager, a registry and the\n'
printf 'install: reference module. Secrets are generated on this VM; the end of the run shows what to note.\n'

step "preflight (read-only)"
if ! "$root/scripts/k3s/preflight.sh" --role server --api-name "$api_name" --new-cluster; then
  [[ "$dry_run" -eq 1 ]] || die "preflight failed; fix the failing checks above"
  printf 'install: preflight has failures; a real run would stop here\n'
fi

step "base packages and Kubernetes tools"
run env DEBIAN_FRONTEND=noninteractive apt-get update
run env DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
  ca-certificates curl git openssl python3 python3-yaml golang-go
run "$root/scripts/install-k8s-tools.sh" --bin-dir /usr/local/bin

step "environment values (kept if present)"
if [[ -f "$values" ]]; then
  printf '    keeping %s\n' "$values"
  if [[ "$dry_run" -eq 0 ]]; then
    python3 - "$values" "$image_registry" "$image_tag" <<'PY'
import sys
import re
import yaml

path, registry, tag = sys.argv[1:]
with open(path, encoding="utf-8") as handle:
    values = yaml.safe_load(handle)
changed = False
keycloak = values.setdefault("keycloak", {})
if not keycloak.get("image"):
    keycloak["image"] = f"{registry}/keycloak:{tag}"
    changed = True
trust = values.setdefault("moduleTrust", {})
if not trust.get("sigstoreIdentityRegexp"):
    repo = "/".join(registry.split("/")[1:])
    trust["sigstoreIdentityRegexp"] = "^https://github\\.com/" + re.escape(repo) + r"/\.github/workflows/release\.yml@refs/tags/v.+$"
    changed = True
if changed:
    with open(path, "w", encoding="utf-8") as handle:
        yaml.safe_dump(values, handle, sort_keys=False)
    print(f"    backfilled missing image and trust settings in {path}")
PY
  fi
elif [[ "$dry_run" -eq 1 ]]; then
  printf '    would write %s\n' "$values"
else
  mkdir -p "$root/.installation"
  python3 - "$root/deploy/values/single-node.yaml" "$values" "$domain" "$image_registry" "$image_tag" <<'PY'
import re
import sys
import yaml

base, out, domain, registry, tag = sys.argv[1:]
values = yaml.safe_load(open(base, encoding="utf-8"))
values["global"]["domain"] = domain
values["global"]["imageRegistry"] = registry
values.setdefault("image", {})["tag"] = tag
for chart in ("backend", "frontend"):
    values.setdefault(chart, {}).setdefault("image", {})["tag"] = tag
values.setdefault("keycloak", {})["image"] = f"{registry}/keycloak:{tag}"
values.setdefault("moduleTrust", {})["allowedImagePrefixes"] = registry.split("/")[0] + "/"
values["moduleTrust"]["sigstoreIdentityRegexp"] = (
    "^https://github\\.com/" + re.escape("/".join(registry.split("/")[1:])) + r"/\.github/workflows/release\.yml@refs/tags/v.+$"
)
with open(out, "w", encoding="utf-8") as handle:
    yaml.safe_dump(values, handle, sort_keys=False)
PY
  chmod 600 "$values"
  printf '    wrote %s\n' "$values"
fi

step "installation secrets and signing key (scripts/init.sh)"
run bash "$root/scripts/init.sh" --host "$domain"

step "single-node K3s cluster (scripts/k3s/bootstrap.sh)"
bootstrap_args=(--role server --api-name "$api_name" --kubeconfig-out "$kubeconfig")
[[ "$disable_apparmor" -eq 0 ]] || bootstrap_args+=(--disable-apparmor)
run "$root/scripts/k3s/bootstrap.sh" "${bootstrap_args[@]}"
if [[ "$dry_run" -eq 0 ]]; then chmod 600 "$kubeconfig"; fi

export KUBECONFIG="$kubeconfig"
step "platform charts (scripts/k8s-install.sh)"
run "$root/scripts/k8s-install.sh" --context default --values "$values"

step "final gate: cluster checks (scripts/k8s-smoke.sh)"
if [[ "$(systemd-detect-virt --container 2>/dev/null || true)" == lxc ]]; then
  printf '    WARNING: LXC container detected, the cluster checks are skipped. kube-router cannot program\n'
  printf '    NetworkPolicies in an LXC container (sendmsg: Message too long), so the checks would fail here.\n'
  printf '    Use a KVM VM for a verified install. The charts were applied and waited for above.\n'
else
  run "$root/scripts/k8s-smoke.sh" --context default --values "$values" --skip-e2e
fi

step "first portal user (scripts/create-first-user.sh)"
credentials="/etc/moduverdan/first-login.txt"
run "$root/scripts/create-first-user.sh" --user "$first_user" --context default --credentials "$credentials"

step "done"
printf '\n==================== Moduverdan is installed ====================\n'
printf 'Portal URL:      https://app.%s\n' "$domain"
printf 'Login user:      %s\n' "$first_user"
if [[ "$dry_run" -eq 0 && -f "$credentials" ]]; then
  printf 'Login password:  %s   (temporary: you must change it at the first login)\n' \
    "$(sed -n 's/^password //p' "$credentials")"
fi
if [[ "$dry_run" -eq 0 ]]; then
  printf 'Keycloak admin:  admin / %s   (admin console is not public; for operators only)\n' \
    "$(KUBECONFIG="$kubeconfig" kubectl -n moduverdan-platform get secret moduverdan-secrets \
       -o 'jsonpath={.data.keycloak-admin-password}' 2>/dev/null | base64 -d 2>/dev/null || echo '(not readable)')"
fi
printf 'Kubeconfig:      %s (KUBECONFIG=%s kubectl get nodes)\n' "$kubeconfig" "$kubeconfig"
printf 'Settings:        %s (change them and run this script again)\n' "$values"
printf 'Note these secrets now; the login password is also in %s (mode 600).\n' "$credentials"
printf '=================================================================\n'
