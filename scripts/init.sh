#!/usr/bin/env bash
# Prepares a fresh fork or copy of the repository for development.
#
# Everything that must be unique per installation is created here and never
# committed: the .env file with generated secrets, the module signing key
# (.installation/), the matching trust anchor and the manifest signature.
# The script is idempotent; run it again after changing a module manifest.
#
# Usage: scripts/init.sh [--name SLUG] [--display-name "Display Name"] [--host HOST]
# The name is stored in app.json (commit it); everything else derives from it.
# --host is the address a browser uses to reach the stack (default: the DEV_HOST already in
# .env, else localhost). Use the VM's IP or name when you open the shell from another computer.
set -Eeuo pipefail

name_args=()
host_args=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --name) name_args+=(--set-name "${2:?--name needs a value}"); shift 2 ;;
    --display-name) name_args+=(--set-display-name "${2:?--display-name needs a value}"); shift 2 ;;
    --host) host_args+=(--dev-host "${2:?--host needs a value}"); shift 2 ;;
    *) printf 'usage: %s [--name SLUG] [--display-name TEXT] [--host HOST]\n' "$0" >&2; exit 2 ;;
  esac
done

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
# shellcheck source=k3s/output.sh
. "$root/scripts/k3s/output.sh"

for tool in go openssl; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    ui_die "$tool is required"
  fi
done

if [[ ! -f .env ]]; then
  cp .env.example .env
  ui_ok "created .env from .env.example"
fi
chmod 600 .env

# Add settings that were introduced after this .env was created, without touching existing values.
while IFS= read -r line; do
  [[ "$line" =~ ^[A-Z_][A-Z0-9_]*= ]] || continue
  name="${line%%=*}"
  case "$name" in APP_NAME|APP_DISPLAY_NAME|APP_DB_NAME|COMPOSE_PROJECT_NAME|PLATFORM_VERSION|DEV_HOST|OIDC_ISSUER_URL|OIDC_REDIRECT_URL|PUBLIC_ORIGIN|MODULE_FRONTEND_ORIGIN|MODULE_FRONTEND_URL) continue ;; esac  # written below
  if ! grep -q "^${name}=" .env; then
    printf '%s\n' "$line" >> .env
    ui_ok "added $name to .env"
  fi
done < .env.example

# A generated value replaces the placeholder; an existing real value is never overwritten.
current="$(grep '^MODULE_BACKEND_SHARED_SECRET=' .env | cut -d= -f2-)"
if [[ -z "$current" || "$current" == "generated-by-scripts-init-sh" || ${#current} -lt 32 ]]; then
  secret="$(openssl rand -hex 32)"
  sed -i "s|^MODULE_BACKEND_SHARED_SECRET=.*|MODULE_BACKEND_SHARED_SECRET=${secret}|" .env
  ui_ok "generated MODULE_BACKEND_SHARED_SECRET"
fi

# Derive the database, realm, compose project and display name from app.json.
go -C services/gateway run ./cmd/keytool init-app --app ../../app.json --env ../../.env --scaffold ../../scaffold.json \
  --realm-template ../../deploy/helm/data/files/realm.template.json --realm-out ../../.installation/keycloak/realm.json \
  ${name_args[@]+"${name_args[@]}"} ${host_args[@]+"${host_args[@]}"}

go -C services/gateway run ./cmd/keytool init-signing --key-dir ../../.installation --module-dir ../../modules/reference

# A fork or copy needs to know which original release it is based on to receive updates.
origin="$(git remote get-url origin 2>/dev/null || true)"
upstream="$(python3 -c "import json; print(json.load(open('scaffold.json'))['repository'])" 2>/dev/null || true)"
if [[ ! -f .upstream.json && -n "$upstream" && "${origin%.git}" != "${upstream%.git}" ]]; then
  ui_info "to receive updates from the original, run scripts/update.sh init and commit .upstream.json"
fi

ui_banner "initialisation finished"
ui_info "Keep .installation/ and .env private; they are not committed."
