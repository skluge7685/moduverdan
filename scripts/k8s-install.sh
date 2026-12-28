#!/usr/bin/env bash
# Installs or upgrades the platform on an existing Kubernetes (K3s) cluster with Helm.
#
# There is deliberately no default target: the kube context must be named, and the script prints the
# cluster it is about to change. Every chart is installed on its own, so each service can later be
# upgraded independently with the same command and --only.
#
# Usage: scripts/k8s-install.sh --context CONTEXT --values deploy/values/<environment>.yaml
#                               [--only base,data,registry,gateway,node-manager,shell,reference-module]
#                               [--trust-anchor FILE] [--reference-signature FILE]
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=k3s/output.sh
. "$root/scripts/k3s/output.sh"
CERT_MANAGER_VERSION="${CERT_MANAGER_VERSION:-v1.21.3}"
CNPG_CHART_VERSION="${CNPG_CHART_VERSION:-0.29.2}"

context="" values="" only="base,data,registry,gateway,shell,reference-module"
anchor="$root/modules/reference/trust-anchor.pub"
signature="$root/modules/reference/manifest.sig"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --context) context="${2:?--context needs a value}"; shift 2 ;;
    --values) values="${2:?--values needs a file}"; shift 2 ;;
    --only) only="${2:?--only needs a list}"; shift 2 ;;
    --trust-anchor) anchor="${2:?--trust-anchor needs a file}"; shift 2 ;;
    --reference-signature) signature="${2:?--reference-signature needs a file}"; shift 2 ;;
    *) printf 'usage: %s --context CONTEXT --values FILE [--only charts]\n' "$0" >&2; exit 2 ;;
  esac
done
[[ -n "$context" && -n "$values" ]] || { printf 'usage: %s --context CONTEXT --values FILE [--only charts]\n' "$0" >&2; exit 2; }
[[ -n "$context" && -n "$values" ]] || { printf 'usage: %s --context CONTEXT --values FILE [--only charts]\n' "$0" >&2; exit 2; }
for tool in kubectl helm python3; do
  command -v "$tool" >/dev/null 2>&1 || ui_die "$tool is required"
done
kubectl config get-contexts -o name | grep -Fxq "$context" || ui_die "unknown kube context $context"
ui_info "target: context $context ($(kubectl config view -o jsonpath="{.clusters[?(@.name=='$(kubectl config view -o jsonpath="{.contexts[?(@.name=='$context')].context.cluster}")')].cluster.server}"))"

read_value() { python3 -c "
import sys, yaml
node = yaml.safe_load(open(sys.argv[1]))
for key in sys.argv[2].split('.'):
    node = (node or {}).get(key)
print(node if node is not None else '')" "$values" "$1"; }

platform_ns="$(read_value global.platformNamespace)"
modules_ns="$(read_value global.modulesNamespace)"
tls_mode="$(read_value tls.mode)"
ca_secret="$(read_value global.tls.caSecret)"
issuer="$(read_value global.tls.issuerName)"
version="$(python3 -c "import json; print(json.load(open('$root/scaffold.json'))['version'])")"
# The Kubernetes version is the K3s release without its "+k3s" suffix.
kube_version="$(sed -n "s/^K3S_VERSION='v\([0-9.]*\)+.*/\1/p" "$root/deploy/k3s/k3s.env")"
[[ -n "$kube_version" ]] || ui_die "K3S_VERSION is not set in deploy/k3s/k3s.env"
kube=(--kube-context "$context")
wants() { [[ ",$only," == *",$1,"* ]]; }
# Helm --wait only reports the first resource that is not ready; the pods and events show why.
diagnose() {
  ui_fail "install failed; cluster state follows"
  kubectl --context "$context" get pods -A -o wide >&2 || true
  kubectl --context "$context" get events -A --sort-by=.lastTimestamp 2>/dev/null | tail -40 >&2 || true
  local ns pod
  for ns in "$platform_ns" "$modules_ns"; do
    for pod in $(kubectl --context "$context" -n "$ns" get pods -o name 2>/dev/null); do
      printf -- '--- %s/%s (previous, then current)\n' "$ns" "$pod" >&2
      kubectl --context "$context" -n "$ns" logs --all-containers --previous --tail=40 "$pod" >&2 2>&1 || true
      kubectl --context "$context" -n "$ns" logs --all-containers --tail=40 "$pod" >&2 2>&1 || true
    done
  done
}
trap diagnose ERR

install_chart() { # name namespace [extra helm args...]
  local chart="$1" namespace="$2"; shift 2
  ui_sub "installing $chart"
  helm dependency build "$root/deploy/helm/$chart" >/dev/null
  helm upgrade --install "$chart" "$root/deploy/helm/$chart" "${kube[@]}" --namespace "$namespace" \
    -f "$values" --wait --timeout 10m "$@" >/dev/null
  ui_ok "$chart installed"
}

if wants base; then
  ui_sub "installing cert-manager and CloudNativePG"
  helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager --version "$CERT_MANAGER_VERSION" \
    "${kube[@]}" --namespace cert-manager --create-namespace --set crds.enabled=true --wait --timeout 10m >/dev/null
  # The data chart's PostgreSQL Cluster needs the CloudNativePG operator and its CRDs.
  helm upgrade --install cnpg cloudnative-pg --repo https://cloudnative-pg.github.io/charts --version "$CNPG_CHART_VERSION" \
    "${kube[@]}" --namespace cnpg-system --create-namespace --wait --timeout 10m >/dev/null
  ui_ok "cert-manager and CloudNativePG installed"
  install_chart base kube-system
fi

"$root/scripts/k8s-secrets.sh" --context "$context" --values "$values"

# Pods trust the cluster's own CA only through its public certificate; the CA key never leaves cert-manager.
if [[ "$tls_mode" == "internal-ca" && -n "$ca_secret" ]]; then
  for _ in $(seq 1 60); do
    kubectl --context "$context" -n cert-manager get secret "${issuer}-ca" >/dev/null 2>&1 && break
    sleep 2
  done
  kubectl --context "$context" -n cert-manager get secret "${issuer}-ca" -o 'jsonpath={.data.tls\.crt}' | base64 -d > "${TMPDIR:-/tmp}/moduverdan-ca.crt"
  for ns in "$platform_ns" "$modules_ns"; do
    kubectl --context "$context" -n "$ns" create secret generic "$ca_secret" \
      --from-file=ca.crt="${TMPDIR:-/tmp}/moduverdan-ca.crt" --dry-run=client -o yaml | kubectl --context "$context" apply -f - >/dev/null
  done
  rm -f "${TMPDIR:-/tmp}/moduverdan-ca.crt"
fi

wants data && install_chart data "$platform_ns"
wants registry && install_chart registry "$platform_ns"
wants node-manager && install_chart node-manager "$platform_ns"
if wants gateway; then
  [[ -f "$anchor" && -f "$signature" ]] || ui_die "trust anchor $anchor and reference signature $signature are needed (run scripts/init.sh)"
  install_chart gateway "$platform_ns" --set "global.platformVersion=$version" --set "global.kubernetesVersion=$kube_version" \
    --set-file "moduleTrust.publicKeys=$anchor" --set-file "moduleTrust.referenceSignature=$signature"
fi
wants shell && install_chart shell "$platform_ns"
wants reference-module && install_chart reference-module "$modules_ns"
ui_ok "charts installed: $only"
