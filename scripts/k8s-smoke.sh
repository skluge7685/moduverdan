#!/usr/bin/env bash
# Smoke test of the Kubernetes deployment. By default it builds a throw-away K3s cluster in Docker (k3d),
# loads the images, installs the charts and deletes the cluster afterwards. With --context and --values it
# checks an existing cluster instead - an explicitly named target, never a default one.
#
# Usage: scripts/k8s-smoke.sh [--keep] [--skip-build] [--skip-e2e] [--context CONTEXT --values FILE]
#   --keep        leave the k3d cluster running afterwards (delete it with: k3d cluster delete moduverdan-smoke)
#   --skip-build  reuse the local/*:ci images that already exist
#   --skip-e2e    only run the cluster checks, not the Playwright suite
#   --context     check this existing cluster; its images must already be loaded and --values must be the
#                 values file it was installed with. The cluster is not created, loaded or deleted.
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
keep=0 build=1 e2e=1 external_context=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --keep) keep=1; shift ;;
    --skip-build) build=0; shift ;;
    --skip-e2e) e2e=0; shift ;;
    --context) external_context="${2:?--context needs a value}"; shift 2 ;;
    --values) values="${2:?--values needs a file}"; shift 2 ;;
    *) printf 'usage: %s [--keep] [--skip-build] [--skip-e2e] [--context CONTEXT --values FILE]\n' "$0" >&2; exit 2 ;;
  esac
done
if [[ -n "$external_context" && "$values" == "$root/deploy/values/k3d-test.yaml" ]]; then
  printf 'smoke: --context needs the --values file of that cluster\n' >&2; exit 2
fi
read_value() { python3 -c "
import sys, yaml
node = yaml.safe_load(open(sys.argv[1]))
for key in sys.argv[2].split('.'):
    node = (node or {}).get(key)
print(node if node is not None else '')" "$values" "$1"; }
domain="$(read_value global.domain)"
platform_ns="$(read_value global.platformNamespace)"
modules_ns="$(read_value global.modulesNamespace)"
probe_image="$(read_value global.imageRegistry)/shell:$(read_value image.tag)"
app="$(python3 -c "import json; print(json.load(open('$root/app.json'))['name'])")"
if [[ -n "$external_context" ]]; then
  # An existing cluster is only checked (and its charts upgraded, which changes nothing when they are
  # current): it is never created, loaded with images or deleted here.
  context="$external_context"
fi

tools=(kubectl helm curl python3)
[[ -n "$external_context" ]] || tools+=(docker k3d)
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null 2>&1 || { printf 'smoke: %s is required\n' "$tool" >&2; exit 1; }
done
if [[ -z "$external_context" ]]; then
  # K3s' own service load balancer holds 80/443 through iptables, not a listening socket, so also try to
  # connect, and never create a second cluster next to a K3s that runs on this host.
  if systemctl is-active --quiet k3s 2>/dev/null; then
    printf 'smoke: K3s runs on this host; use --context CONTEXT --values FILE to check it instead\n' >&2
    exit 1
  fi
  # GitHub-hosted runners are fresh VMs whose listeners can differ from a workstation; k3d reports a real port
  # conflict itself, so the pre-check is skipped there.
  for port in 80 443; do
    [[ "${GITHUB_ACTIONS:-}" == true ]] && break
    if ss -ltn 2>/dev/null | awk '{print $4}' | grep -Eq "[:.]${port}\$" || (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
      printf 'smoke: port %s is in use; the test cluster publishes the ingress on 80 and 443\n' "$port" >&2
      exit 1
    fi
  done
fi

failures=0
checks_total=24 # keep in step with the checks below (the e2e suite is not counted)
checks_done=0
progress() { # description: prints the position of the next check; the result follows on the same line
  checks_done=$((checks_done + 1))
  printf '  [%2d/%d %3d%%] %s ...' "$checks_done" "$checks_total" $((checks_done * 100 / checks_total)) "$1"
}
check() { # description, command...  (retried for up to 40 s: Traefik needs a moment to pick up new routes)
  local description="$1" attempt; shift
  progress "$description"
  for attempt in $(seq 1 20); do
    if "$@" >/dev/null 2>&1; then printf ' ok\n'; return 0; fi
    sleep 2
  done
  printf ' FAIL\n'; failures=$((failures + 1))
}

cleanup() {
  if [[ "$keep" -eq 0 && -z "$external_context" ]]; then k3d cluster delete "$cluster" >/dev/null 2>&1 || true; fi
  rm -f "${work:-/nonexistent}"/* 2>/dev/null || true
}
work="$(mktemp -d)"
trap cleanup EXIT

if [[ -z "$external_context" ]]; then
  if [[ "$build" -eq 1 ]]; then
    docker build -q -f "$root/services/gateway/Dockerfile" -t local/gateway:ci "$root" >/dev/null
    docker build -q -f "$root/web/Dockerfile" -t local/shell:ci "$root" >/dev/null
    docker build -q -f "$root/modules/reference/backend/Dockerfile" -t local/reference-backend:ci "$root" >/dev/null
    docker build -q -f "$root/modules/reference/frontend/Dockerfile" -t local/reference-frontend:ci "$root" >/dev/null
    docker build -q -t moduverdan/keycloak:26.0.7 "$root/deploy/keycloak" >/dev/null
  fi
  k3d cluster delete "$cluster" >/dev/null 2>&1 || true
  # The load balancer can fail to bind 80/443 while a previous listener is still releasing the port;
  # retry once after printing who holds the port, so a persistent conflict is visible in the log.
  for attempt in 1 2 3; do
    k3d cluster create "$cluster" --image "$K3S_IMAGE" --servers 1 --agents 0 \
      --port "80:80@loadbalancer" --port "443:443@loadbalancer" --wait --timeout 300s && break
    if [[ "$attempt" -eq 3 ]]; then exit 1; fi
    printf 'k3d cluster create failed (attempt %s); listeners on 443 and containers:\n' "$attempt" >&2
    ss -ltnp 'sport = :443' >&2 || true
    docker ps -a >&2 || true
    k3d cluster delete "$cluster" >/dev/null 2>&1 || true
    sleep 20
  done
  # Docker's resolver address for the k3d network (172.18.0.1) does not answer on this host, so
  # the node cannot resolve image registries. Point it at the host's real upstream resolvers.
  upstream=$(grep -h '^nameserver' /run/systemd/resolve/resolv.conf 2>/dev/null | grep -v '^nameserver 127\.' || true)
  [[ -n "$upstream" ]] || upstream=$(grep '^nameserver' /etc/resolv.conf)
  docker exec "k3d-$cluster-server-0" sh -c "printf '%s\n' \"\$1\" > /etc/resolv.conf" _ "$upstream"
  for _ in $(seq 60); do kubectl --context "k3d-$cluster" get nodes >/dev/null 2>&1 && break; sleep 3; done
  kubectl --context "k3d-$cluster" wait --for=condition=Ready node --all --timeout=240s >/dev/null
  # k3s can still restart after the node reports Ready; wait until the container is stable and has its containerd socket.
  stable=0
  for _ in $(seq 60); do
    state="$(docker inspect -f '{{.State.Restarting}} {{.State.Running}}' "k3d-$cluster-server-0")"
    if [[ "$state" == "false true" ]] && docker exec "k3d-$cluster-server-0" test -S /run/k3s/containerd/containerd.sock 2>/dev/null; then
      stable=1
      break
    fi
    sleep 3
  done
  if [[ "$stable" -eq 0 ]]; then
    printf 'k3s server container is not stable (state: %s); container details and last log lines:\n' "$state" >&2
    docker inspect -f 'exit={{.State.ExitCode}} oom={{.State.OOMKilled}} error={{.State.Error}} restarts={{.RestartCount}}' "k3d-$cluster-server-0" >&2 || true
    docker logs --tail 300 "k3d-$cluster-server-0" >&2 || true
    exit 1
  fi
  # k3d prints import errors but may still exit 0, so the output is checked as well.
  for attempt in 1 2 3 4 5; do
    if out="$(k3d image import -c "$cluster" local/gateway:ci local/shell:ci local/reference-backend:ci local/reference-frontend:ci moduverdan/keycloak:26.0.7 2>&1)" && ! grep -q 'ERRO' <<<"$out"; then
      break
    fi
    if [[ "$attempt" -eq 5 ]]; then
      printf 'image import failed after %s attempts:\n%s\n' "$attempt" "$out" >&2
      docker inspect -f 'exit={{.State.ExitCode}} oom={{.State.OOMKilled}} error={{.State.Error}} restarts={{.RestartCount}}' "k3d-$cluster-server-0" >&2 || true
      docker logs --tail 300 "k3d-$cluster-server-0" >&2 || true
      exit 1
    fi
    sleep 15
  done
fi
printf 'target: context %s\n' "$context"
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
    answer="$("${kc[@]}" -n "$1" run "$name" --rm -i --restart=Never --quiet --image="$probe_image" \
      --labels="$2" \
      --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"'"$name"'","image":"'"$probe_image"'","imagePullPolicy":"IfNotPresent","command":["sh","-c","i=0; while [ $i -lt 6 ]; do nc -z -w 3 '"$3"' '"$4"' && echo OPEN && exit 0; i=$((i+1)); sleep 3; done; echo BLOCKED"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' 2>/dev/null | grep -Eo 'OPEN|BLOCKED' | head -1)"
    [[ -n "$answer" ]] && break
    sleep 3
  done
  printf '%s' "$answer"
}
expect_connection() { # description, OPEN|BLOCKED, probe arguments...
  local description="$1" wanted="$2" answer; shift 2
  progress "$description"
  answer="$(probe "$@")"
  if [[ "$answer" == "$wanted" ]]; then printf ' ok\n'
  else
    printf ' FAIL (probe answered: %s)\n' "${answer:-nothing, the probe pod did not run}"; failures=$((failures + 1))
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

# The deployer ServiceAccount installs the namespaced charts and nothing more.
deployer_can() { # namespace of the deployer, namespace checked, yes|no, verb resource[/subresource]...
  local sa_ns="$1" ns="$2" want="$3"; shift 3
  [[ "$("${kc[@]}" auth can-i "$@" -n "$ns" --as="system:serviceaccount:${sa_ns}:deployer")" == "$want" ]]
}
check "deployer can manage deployments in the platform namespace" deployer_can "$platform_ns" "$platform_ns" yes create deployments
check "deployer can manage deployments in the modules namespace" deployer_can "$modules_ns" "$modules_ns" yes update deployments
check "deployer cannot grant RBAC in its namespace" deployer_can "$platform_ns" "$platform_ns" no create rolebindings
check "deployer cannot read secrets of another namespace" deployer_can "$platform_ns" kube-system no get secrets
check "deployer cannot open a shell in a pod" deployer_can "$platform_ns" "$platform_ns" no create pods --subresource=exec
check "deployer cannot mint service account tokens" deployer_can "$platform_ns" "$platform_ns" no create serviceaccounts --subresource=token
deployer_cluster_can_not() { # verb resource
  [[ "$("${kc[@]}" auth can-i "$@" --as="system:serviceaccount:${platform_ns}:deployer")" == no ]]
}
check "deployer cannot manage cluster-scoped objects" deployer_cluster_can_not create namespaces

if [[ "$e2e" -eq 1 ]]; then
  printf '\nend-to-end suite against %s\n' "$app_url"
  (cd "$root/e2e" && SHELL_URL="$app_url" GATEWAY_URL="$app_url" PW_IGNORE_HTTPS_ERRORS=1 \
    npm exec --yes --package=node@22.24.0 --package=npm@11.6.2 -- npx playwright test) || failures=$((failures + 1))
fi

if [[ "$failures" -gt 0 ]]; then printf '\nsmoke test failed: %s check(s)\n' "$failures" >&2; exit 1; fi
printf '\nsmoke test passed\n'
