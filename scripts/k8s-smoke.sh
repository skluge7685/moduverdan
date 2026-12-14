#!/usr/bin/env bash
# Smoke test of the Kubernetes deployment on a throw-away K3s cluster in Docker (k3d). It never touches
# the host's own K3s or any other cluster: the kube context is the one k3d creates for this run.
#
# Usage: scripts/k8s-smoke.sh [--keep] [--skip-build] [--skip-e2e]
#   --keep        leave the cluster running afterwards (delete it with: k3d cluster delete moduverdan-smoke)
#   --skip-build  reuse the local/*:ci images that already exist
#   --skip-e2e    only run the cluster checks, not the Playwright suite
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cluster="moduverdan-smoke"
context="k3d-${cluster}"
K3S_IMAGE="${K3S_IMAGE:-}"
if [[ -z "$K3S_IMAGE" ]]; then
  # shellcheck source=../deploy/k3s/k3s.env
  . "$root/deploy/k3s/k3s.env"
  K3S_IMAGE="rancher/k3s:${K3S_VERSION//+/-}"
fi
values="$root/deploy/values/k3d-test.yaml"
domain="$(python3 -c "import yaml; print(yaml.safe_load(open('$values'))['global']['domain'])")"
app="$(python3 -c "import json; print(json.load(open('$root/app.json'))['name'])")"
platform_ns="$(python3 -c "import yaml; print(yaml.safe_load(open('$values'))['global']['platformNamespace'])")"
modules_ns="$(python3 -c "import yaml; print(yaml.safe_load(open('$values'))['global']['modulesNamespace'])")"

keep=0 build=1 e2e=1
for argument in "$@"; do
  case "$argument" in
    --keep) keep=1 ;;
    --skip-build) build=0 ;;
    --skip-e2e) e2e=0 ;;
    *) printf 'usage: %s [--keep] [--skip-build] [--skip-e2e]\n' "$0" >&2; exit 2 ;;
  esac
done
for tool in docker k3d kubectl helm curl python3; do
  command -v "$tool" >/dev/null 2>&1 || { printf 'smoke: %s is required\n' "$tool" >&2; exit 1; }
done
for port in 80 443; do
  if ss -ltn 2>/dev/null | awk '{print $4}' | grep -Eq "[:.]${port}\$"; then
    printf 'smoke: port %s is in use; the test cluster publishes the ingress on 80 and 443\n' "$port" >&2
    exit 1
  fi
done

failures=0
check() { # description, command...  (retried for up to 40 s: Traefik needs a moment to pick up new routes)
  local description="$1" attempt; shift
  for attempt in $(seq 1 20); do
    if "$@" >/dev/null 2>&1; then printf '  ok    %s\n' "$description"; return 0; fi
    sleep 2
  done
  printf '  FAIL  %s\n' "$description"; failures=$((failures + 1))
}

cleanup() {
  if [[ "$keep" -eq 0 ]]; then k3d cluster delete "$cluster" >/dev/null 2>&1 || true; fi
  rm -f "${work:-/nonexistent}"/* 2>/dev/null || true
}
work="$(mktemp -d)"
trap cleanup EXIT

if [[ "$build" -eq 1 ]]; then
  docker build -q -f "$root/services/gateway/Dockerfile" -t local/gateway:ci "$root" >/dev/null
  docker build -q -f "$root/web/Dockerfile" -t local/shell:ci "$root" >/dev/null
  docker build -q -f "$root/modules/reference/backend/Dockerfile" -t local/reference-backend:ci "$root" >/dev/null
  docker build -q -f "$root/modules/reference/frontend/Dockerfile" -t local/reference-frontend:ci "$root" >/dev/null
fi

k3d cluster delete "$cluster" >/dev/null 2>&1 || true
k3d cluster create "$cluster" --image "$K3S_IMAGE" --servers 1 --agents 0 \
  --port "80:80@loadbalancer" --port "443:443@loadbalancer" --wait --timeout 300s
k3d image import -c "$cluster" local/gateway:ci local/shell:ci local/reference-backend:ci local/reference-frontend:ci >/dev/null

"$root/scripts/k8s-install.sh" --context "$context" --values "$values"

printf '\ncluster checks\n'
kc=(kubectl --context "$context")
ca="$work/ca.crt"
"${kc[@]}" -n cert-manager get secret moduverdan-issuer-ca -o 'jsonpath={.data.tls\.crt}' | base64 -d > "$ca"
app_url="https://app.${domain}" id_url="https://id.${domain}" mod_url="https://mod.${domain}"

check "HTTP is redirected to HTTPS" bash -c "curl -s -o /dev/null -w '%{http_code}' http://app.${domain}/ | grep -Eq '^30[18]\$'"
check "shell is served over TLS with a certificate from the cluster CA" bash -c "curl -fsS --cacert '$ca' '$app_url/' | grep -q 'id=\"root\"'"
check "shell sends a CSP that allows only the module origin as frame" bash -c "curl -fsSI --cacert '$ca' '$app_url/' | grep -i content-security-policy | grep -q 'frame-src $mod_url'"
check "gateway answers /api/app through the same host" bash -c "curl -fsS --cacert '$ca' '$app_url/api/app' | grep -q '\"name\":\"$app\"'"
check "protected API rejects anonymous requests" bash -c "[ \"\$(curl -s -o /dev/null -w '%{http_code}' --cacert '$ca' '$app_url/api/modules')\" = 401 ]"
check "login redirects to the identity provider host" bash -c "curl -s -o /dev/null -w '%{redirect_url}' --cacert '$ca' '$app_url/auth/login' | grep -q '^$id_url/realms/$app/'"
check "OIDC discovery is public" bash -c "curl -fsS --cacert '$ca' '$id_url/realms/$app/.well-known/openid-configuration' | grep -q '\"issuer\":\"$id_url/realms/$app\"'"
check "Keycloak admin console and master realm are not exposed" bash -c "[ \"\$(curl -s -o /dev/null -w '%{http_code}' --cacert '$ca' '$id_url/admin/master/console/')\" = 404 ] && [ \"\$(curl -s -o /dev/null -w '%{http_code}' --cacert '$ca' '$id_url/realms/master')\" != 200 ]"
check "module frontend is served from its own origin" bash -c "curl -fsS --cacert '$ca' '$mod_url/' | grep -q 'id=\"root\"'"
check "module frontend only lets the shell frame it" bash -c "curl -fsSI --cacert '$ca' '$mod_url/' | grep -i content-security-policy | grep -q 'frame-ancestors $app_url'"
check "gateway rate limit answers 429 under a burst" bash -c "codes=\$(for i in \$(seq 1 120); do curl -s -o /dev/null -w '%{http_code}\n' --cacert '$ca' '$app_url/api/app'; done); echo \"\$codes\" | grep -q 429"

# Network policies are tested with throw-away pods that carry the labels of the real workloads, so the
# policies written for those workloads apply to them. The pods satisfy the namespaces' restricted policy
# and use an image that is already in the cluster (no registry pull). A probe answers OPEN or BLOCKED;
# when no answer arrives the probe itself failed, which never counts as "blocked".
# A new pod is allowed through its policies only once the policy controller has programmed them, which
# can take a few seconds on a busy node, so a probe tries for about 15 s before it answers BLOCKED.
probe() { # namespace, labels, host, port  -> prints OPEN or BLOCKED, nothing if the pod did not run
  local name="probe-$RANDOM" answer="" attempt
  for attempt in 1 2 3; do
    answer="$("${kc[@]}" -n "$1" run "$name" --rm -i --restart=Never --quiet --image=local/shell:ci \
      --labels="$2" \
      --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"'"$name"'","image":"local/shell:ci","imagePullPolicy":"IfNotPresent","command":["sh","-c","i=0; while [ $i -lt 6 ]; do nc -z -w 3 '"$3"' '"$4"' && echo OPEN && exit 0; i=$((i+1)); sleep 3; done; echo BLOCKED"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' 2>/dev/null | grep -Eo 'OPEN|BLOCKED' | head -1)"
    [[ -n "$answer" ]] && break
    sleep 3
  done
  printf '%s' "$answer"
}
expect_connection() { # description, OPEN|BLOCKED, probe arguments...
  local description="$1" wanted="$2" answer; shift 2
  answer="$(probe "$@")"
  if [[ "$answer" == "$wanted" ]]; then printf '  ok    %s\n' "$description"
  else
    printf '  FAIL  %s (probe answered: %s)\n' "$description" "${answer:-nothing, the probe pod did not run}"; failures=$((failures + 1))
    # Evidence for the log: what the policies select and where the pods run.
    "${kc[@]}" get networkpolicy -A 2>&1 | sed 's/^/        /' | head -20
    "${kc[@]}" get pods -A -o wide 2>&1 | sed 's/^/        /' | head -30
  fi
}
backend_labels="app.kubernetes.io/name=reference-backend,app.kubernetes.io/instance=reference-module,moduverdan.io/tier=module"
shell_labels="app.kubernetes.io/name=shell,app.kubernetes.io/instance=shell,moduverdan.io/tier=platform"
expect_connection "reference backend can reach its database" OPEN "$modules_ns" "$backend_labels" "postgres.${platform_ns}.svc.cluster.local" 5432
expect_connection "reference backend can reach the event stream" OPEN "$modules_ns" "$backend_labels" "nats.${platform_ns}.svc.cluster.local" 4222
expect_connection "reference backend cannot call the gateway" BLOCKED "$modules_ns" "$backend_labels" "gateway.${platform_ns}.svc.cluster.local" 8080
expect_connection "a module backend cannot call another module workload" BLOCKED "$modules_ns" "$backend_labels" "reference-frontend.${modules_ns}.svc.cluster.local" 8080
expect_connection "the shell cannot reach the database" BLOCKED "$platform_ns" "$shell_labels" "postgres.${platform_ns}.svc.cluster.local" 5432
expect_connection "a pod that no policy opens gets no access (default deny)" BLOCKED "$platform_ns" "app.kubernetes.io/name=unlisted" "postgres.${platform_ns}.svc.cluster.local" 5432

if [[ "$e2e" -eq 1 ]]; then
  printf '\nend-to-end suite against %s\n' "$app_url"
  (cd "$root/e2e" && SHELL_URL="$app_url" GATEWAY_URL="$app_url" PW_IGNORE_HTTPS_ERRORS=1 \
    npm exec --yes --package=node@22.24.0 --package=npm@11.6.2 -- npx playwright test) || failures=$((failures + 1))
fi

if [[ "$failures" -gt 0 ]]; then printf '\nsmoke test failed: %s check(s)\n' "$failures" >&2; exit 1; fi
printf '\nsmoke test passed\n'
