#!/usr/bin/env bash
# Creates the Kubernetes Secrets the Moduverdan charts read. Credentials are generated here and live
# only in the cluster: never in Helm values, release history or source control.
#
# Idempotent: an existing Secret is never changed, so running it again (or after an upgrade) keeps the
# credentials. A missing reference-module Secret is derived from the existing platform Secret.
#
# Usage: scripts/k8s-secrets.sh --context CONTEXT --values deploy/values/<environment>.yaml
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
context="" values=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --context) context="${2:?--context needs a value}"; shift 2 ;;
    --values) values="${2:?--values needs a file}"; shift 2 ;;
    *) printf 'usage: %s --context CONTEXT --values FILE\n' "$0" >&2; exit 2 ;;
  esac
done
[[ -n "$context" && -n "$values" ]] || { printf 'usage: %s --context CONTEXT --values FILE\n' "$0" >&2; exit 2; }

read_value() { python3 -c "
import sys, yaml
node = yaml.safe_load(open(sys.argv[1]))
for key in sys.argv[2].split('.'):
    node = (node or {}).get(key)
print(node if node is not None else '')" "$values" "$1"; }

app="$(read_value global.appName)"
platform_ns="$(read_value global.platformNamespace)"
modules_ns="$(read_value global.modulesNamespace)"
for item in app platform_ns modules_ns; do
  [[ -n "${!item}" ]] || { printf 'k8s-secrets: %s is missing in %s\n' "$item" "$values" >&2; exit 1; }
done
db="${app//-/_}"
kc=(kubectl --context "$context")

random() { openssl rand -hex 24; }
secret_value() { "${kc[@]}" -n "$1" get secret "$2" -o "jsonpath={.data.$3}" | base64 -d; }

if "${kc[@]}" -n "$platform_ns" get secret moduverdan-secrets >/dev/null 2>&1; then
  printf 'secret %s/moduverdan-secrets exists; keeping it\n' "$platform_ns"
else
  postgres_pw="$(random)"; platform_pw="$(random)"; reference_pw="$(random)"; keycloak_pw="$(random)"
  host="postgres-pooler.${platform_ns}.svc.cluster.local"
  "${kc[@]}" -n "$platform_ns" create secret generic moduverdan-secrets \
    --from-literal=postgres-password="$postgres_pw" \
    --from-literal=platform-db-password="$platform_pw" \
    --from-literal=reference-db-password="$reference_pw" \
    --from-literal=keycloak-db-password="$keycloak_pw" \
    --from-literal=keycloak-admin-password="$(random)" \
    --from-literal=oidc-client-secret="$(random)" \
    --from-literal=module-backend-shared-secret="$(random)" \
    --from-literal=database-url="postgres://platform:${platform_pw}@${host}:5432/${db}?sslmode=verify-full&sslrootcert=/etc/platform-ca/ca.crt" >/dev/null
  printf 'created secret %s/moduverdan-secrets\n' "$platform_ns"
fi

# CloudNativePG takes each managed role's password from a basic-auth Secret with the same password
# as the role's database URL.
for role in platform reference keycloak; do
  name="postgres-${role}"
  if "${kc[@]}" -n "$platform_ns" get secret "$name" >/dev/null 2>&1; then
    printf 'secret %s/%s exists; keeping it\n' "$platform_ns" "$name"
  else
    "${kc[@]}" -n "$platform_ns" create secret generic "$name" --type=kubernetes.io/basic-auth \
      --from-literal=username="$role" \
      --from-literal=password="$(secret_value "$platform_ns" moduverdan-secrets "${role}-db-password")" >/dev/null
    printf 'created secret %s/%s\n' "$platform_ns" "$name"
  fi
done

# node_manager keeps the password of its own database URL (node-manager-database); the managed role
# must use the same password so that the node manager keeps logging in after the role is adopted.
if "${kc[@]}" -n "$platform_ns" get secret postgres-node-manager >/dev/null 2>&1; then
  printf 'secret %s/postgres-node-manager exists; keeping it\n' "$platform_ns"
else
  if ! "${kc[@]}" -n "$platform_ns" get secret node-manager-database >/dev/null 2>&1; then
    nm_pw="$(random)"
    "${kc[@]}" -n "$platform_ns" create secret generic node-manager-database \
      --from-literal=database-url="postgres://node_manager:${nm_pw}@postgres-pooler.${platform_ns}.svc.cluster.local:5432/${db}?sslmode=verify-full&sslrootcert=/etc/node-manager/postgres-ca.crt" >/dev/null
    printf 'created secret %s/node-manager-database\n' "$platform_ns"
  fi
  nm_url="$("${kc[@]}" -n "$platform_ns" get secret node-manager-database -o jsonpath='{.data.database-url}' | base64 -d)"
  nm_pw="$(python3 -c "import sys, urllib.parse as u; print(u.urlsplit(sys.argv[1]).password or '')" "$nm_url")"
  [[ -n "$nm_pw" ]] || { printf 'k8s-secrets: node-manager-database has no password\n' >&2; exit 1; }
  "${kc[@]}" -n "$platform_ns" create secret generic postgres-node-manager --type=kubernetes.io/basic-auth \
    --from-literal=username=node_manager --from-literal=password="$nm_pw" >/dev/null
  printf 'created secret %s/postgres-node-manager\n' "$platform_ns"
fi

if "${kc[@]}" -n "$modules_ns" get secret reference-secrets >/dev/null 2>&1; then
  printf 'secret %s/reference-secrets exists; keeping it\n' "$modules_ns"
else
  reference_pw="$(secret_value "$platform_ns" moduverdan-secrets reference-db-password)"
  shared="$(secret_value "$platform_ns" moduverdan-secrets module-backend-shared-secret)"
  "${kc[@]}" -n "$modules_ns" create secret generic reference-secrets \
    --from-literal=database-url="postgres://reference:${reference_pw}@postgres-pooler.${platform_ns}.svc.cluster.local:5432/${db}?sslmode=verify-full&sslrootcert=/etc/module-ca/ca.crt" \
    --from-literal=shared-secret="$shared" >/dev/null
  printf 'created secret %s/reference-secrets\n' "$modules_ns"
fi
