#!/usr/bin/env bash
# Lints every chart and proves that no address is built into them:
#  - each chart is rendered with two different domains; after swapping the domain the two renderings
#    must be identical, so every host name comes from the values;
#  - no rendering contains localhost or an IP literal (the CIDR ranges a NetworkPolicy excludes are the
#    only exception).
# Usage: scripts/check-charts.sh
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
values="$root/deploy/values/k3d-test.yaml"
charts=(base data gateway node-manager shell reference-module)
# Required values that have no default and are not in the shared values file.
gateway_args=(--set "moduleTrust.publicKeys=key" --set "moduleTrust.referenceSignature=sig" --set "global.platformVersion=0.1.0" --set "global.kubernetesVersion=1.37.3"
  --set "moduleTrust.githubRepositories=owner/repository" --set "nodeManager.enabled=true")
node_args=(--set "network.allowedSSH=192.0.2.0/24" --set "network.podCIDRs=10.42.0.0/16" --set "network.serviceCIDRs=10.43.0.0/16")
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

failures=0
for chart in "${charts[@]}"; do
  helm dependency build "$root/deploy/helm/$chart" >/dev/null
  args=()
  [[ "$chart" == gateway ]] && args=("${gateway_args[@]}")
  [[ "$chart" == node-manager ]] && args=("${node_args[@]}")
  if ! helm lint "$root/deploy/helm/$chart" -f "$values" "${args[@]}" >"$work/lint.log" 2>&1; then
    cat "$work/lint.log"; failures=$((failures + 1)); continue
  fi
  for domain in first.example second.example; do
    helm template "$chart" "$root/deploy/helm/$chart" -f "$values" --set "global.domain=$domain" "${args[@]}" > "$work/$chart.$domain.yaml"
  done
  # Checksum annotations are hashes of the rendered content, so they legitimately follow the domain.
  normalize() { sed -E 's/(checksum\/[a-z]+: ).*/\1<hash>/'; }
  sed 's/first\.example/second.example/g' "$work/$chart.first.example.yaml" | normalize > "$work/$chart.swapped.yaml"
  normalize < "$work/$chart.second.example.yaml" > "$work/$chart.second.normalized.yaml"
  if ! diff -u "$work/$chart.swapped.yaml" "$work/$chart.second.normalized.yaml" >"$work/diff.log"; then
    printf '%s: the rendering depends on something other than the domain:\n' "$chart"; head -20 "$work/diff.log"; failures=$((failures + 1))
  fi
  # A host that is spelled out is the same in both renderings, so the comparison cannot see it. Every
  # host must therefore belong to the configured domain or be a cluster-internal service name.
  if ! python3 - "$work/$chart.first.example.yaml" first.example <<'PY'
import re, sys
text, domain = open(sys.argv[1]).read(), sys.argv[2]
hosts = set(re.findall(r"[A-Za-z][A-Za-z0-9+.-]*://(?:[^@/\s\"']*@)?([A-Za-z0-9.-]+)", text))
hosts |= set(re.findall(r"^\s*(?:- )?host: ([^\s#]+)", text, re.M))
hosts |= set(re.findall(r"^\s*dnsNames:\n\s*- ([^\s#]+)", text, re.M))
hosts |= {h.strip() for group in re.findall(r"hosts: \[([^\]]+)\]", text) for h in group.split(",")}
hosts |= {h for pair in re.findall(r"rewrite name exact (\S+) (\S+)", text) for h in pair}
internal = lambda h: h.endswith(".svc.cluster.local") or h in {"postgres", "postgres-pooler", "nats"}
bad = sorted(h for h in hosts if not (h == domain or h.endswith("." + domain) or internal(h)))
if bad:
    print("hosts that are neither under the configured domain nor cluster services:", ", ".join(bad))
    sys.exit(1)
PY
  then failures=$((failures + 1)); fi
  # Lines that carry network ranges on purpose (excluded private ranges) are not addresses of the platform.
  if grep -Ev 'cidr:|except:|NODE_MANAGER_(ALLOWED_SSH_CIDRS|POD_CIDRS|SERVICE_CIDRS)' "$work/$chart.first.example.yaml" | grep -nE 'localhost|127\.0\.0\.1|\b[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\b'; then
    printf '%s: the rendering contains localhost or an IP literal\n' "$chart"; failures=$((failures + 1))
  fi
  if grep -nE '^\s*nodeName:' "$work/$chart.first.example.yaml"; then
    printf '%s: a workload pins a specific node by name\n' "$chart"; failures=$((failures + 1))
  fi
  printf 'ok    %s\n' "$chart"
done
# The KEDA path is off by default, so it is rendered explicitly; HPA and KEDA must not both scale the backend.
if ! helm template reference-module "$root/deploy/helm/reference-module" -f "$values" --set backend.keda.enabled=true \
  | grep -q 'kind: ScaledObject'; then
  printf 'reference-module: backend.keda.enabled did not render a ScaledObject\n' >&2; failures=$((failures + 1))
fi
if helm template reference-module "$root/deploy/helm/reference-module" -f "$values" --set backend.keda.enabled=true \
  --set backend.autoscaling.enabled=true >/dev/null 2>&1; then
  printf 'reference-module: KEDA and HPA were both accepted for the backend\n' >&2; failures=$((failures + 1))
fi
if helm template node-manager "$root/deploy/helm/node-manager" -f "$values" >/dev/null 2>&1; then
  printf 'node-manager: missing CIDRs were accepted\n' >&2
  failures=$((failures + 1))
fi
[[ "$failures" -eq 0 ]] || { printf '%s chart check(s) failed\n' "$failures" >&2; exit 1; }
