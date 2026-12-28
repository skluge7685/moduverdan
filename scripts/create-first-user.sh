#!/usr/bin/env bash
# Creates the first portal user in the Keycloak realm. The password is generated, shown once and written to
# the credentials file. The user must change it at the first login. An existing user is left unchanged.
#
# Usage: scripts/create-first-user.sh --user NAME [--realm REALM] [--context CONTEXT] [--credentials FILE]
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=k3s/output.sh
. "$root/scripts/k3s/output.sh"

user="" realm="moduverdan" context="default" credentials="/etc/moduverdan/first-login.txt"
platform_ns="moduverdan-platform"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --user) user="${2:?--user needs a value}"; shift 2 ;;
    --realm) realm="${2:?--realm needs a value}"; shift 2 ;;
    --context) context="${2:?--context needs a value}"; shift 2 ;;
    --credentials) credentials="${2:?--credentials needs a value}"; shift 2 ;;
    *) printf 'usage: %s --user NAME [--realm REALM] [--context CONTEXT] [--credentials FILE]\n' "$0" >&2; exit 2 ;;
  esac
done
[[ -n "$user" ]] || { printf 'usage: %s --user NAME [--realm REALM] [--context CONTEXT] [--credentials FILE]\n' "$0" >&2; exit 2; }
[[ "$user" =~ ^[a-zA-Z0-9@._-]+$ ]] || ui_die "invalid user name: $user"

kc=(kubectl --context "$context" -n "$platform_ns")
admin_pw="$("${kc[@]}" get secret moduverdan-secrets -o 'jsonpath={.data.keycloak-admin-password}' | base64 -d)"
port=$((20000 + RANDOM % 20000))
"${kc[@]}" port-forward svc/keycloak "$port:8080" >/dev/null 2>&1 &
forward=$!
trap 'kill "$forward" 2>/dev/null || true' EXIT
base="http://127.0.0.1:$port"
for _ in $(seq 1 30); do
  curl -fsS -o /dev/null "$base/realms/master" 2>/dev/null && break
  sleep 2
done

token="$(curl -fsS -X POST "$base/realms/master/protocol/openid-connect/token" \
  -d grant_type=password -d client_id=admin-cli -d username=admin --data-urlencode "password=$admin_pw" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])')"
auth=(-H "Authorization: Bearer $token")

existing="$(curl -fsS "${auth[@]}" "$base/admin/realms/$realm/users?username=$user&exact=true")"
if [[ "$existing" != "[]" ]]; then
  ui_ok "$user already exists in realm $realm; password unchanged"
  exit 0
fi

password="$(openssl rand -base64 24 | tr -dc 'A-Za-z0-9' | head -c 20)"
location="$(curl -fsS -D - -o /dev/null "${auth[@]}" -H 'Content-Type: application/json' \
  -X POST "$base/admin/realms/$realm/users" \
  -d "{\"username\":\"$user\",\"enabled\":true,\"emailVerified\":true,\"requiredActions\":[\"UPDATE_PASSWORD\"]}" \
  | tr -d '\r' | sed -n 's/^[Ll]ocation: .*\/users\///p')"
[[ -n "$location" ]] || ui_die "Keycloak did not return the new user id"
curl -fsS "${auth[@]}" -H 'Content-Type: application/json' -X PUT "$base/admin/realms/$realm/users/$location/reset-password" \
  -d "{\"type\":\"password\",\"value\":\"$password\",\"temporary\":true}"

umask 077
mkdir -p "$(dirname "$credentials")"
printf 'realm %s\nuser %s\npassword %s\n' "$realm" "$user" "$password" > "$credentials"
ui_ok "created $user in realm $realm"
ui_info "credentials written to $credentials (mode 600)"
