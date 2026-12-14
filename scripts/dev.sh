#!/usr/bin/env bash
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ ! -f "$root/.env" ]]; then
  printf 'Missing %s; run `make setup` first.\n' "$root/.env" >&2
  exit 1
fi
if ! command -v docker >/dev/null 2>&1 || ! docker compose version >/dev/null 2>&1; then
  printf 'Docker Compose v2 is required to start PostgreSQL, NATS, and Keycloak.\n' >&2
  exit 1
fi
if ! command -v curl >/dev/null 2>&1; then
  printf 'curl is required to verify the local Keycloak OIDC endpoint.\n' >&2
  exit 1
fi

set -a
source "$root/.env"
set +a

docker compose -f "$root/docker-compose.yml" up -d --wait postgres nats keycloak
for attempt in $(seq 1 60); do
  if curl --fail --silent "$OIDC_ISSUER_URL/.well-known/openid-configuration" >/dev/null; then
    break
  fi
  if [[ "$attempt" -eq 60 ]]; then
    printf 'Keycloak did not become ready at %s.\n' "$OIDC_ISSUER_URL" >&2
    exit 1
  fi
  sleep 2
done

# Vite needs Node 22. Use the installed one when it is new enough; otherwise fetch it once,
# before the dev servers start, so two parallel `npm exec` calls never race in the npx cache.
if [[ "$(node --version 2>/dev/null | sed 's/^v\([0-9]*\).*/\1/')" -ge 22 ]] 2>/dev/null; then
  npm_run=(npm)
else
  npm_run=(npm exec --yes --package=node@22.24.0 --package=npm@11.6.2 -- npm)
  "${npm_run[@]}" --version >/dev/null
fi

# Job control gives every service its own process group, so stopping a service
# also stops the Node child processes that npm spawns.
set -m
pids=()
stop_services() {
  trap - EXIT INT TERM
  for pid in "${pids[@]}"; do
    kill -TERM -- "-$pid" 2>/dev/null || true
  done
  for pid in "${pids[@]}"; do
    wait "$pid" 2>/dev/null || true
  done
}
trap stop_services EXIT INT TERM

(
  cd "$root/services/gateway"
  exec "$root/bin/gateway"
) &
pids+=("$!")

(
  cd "$root/modules/reference/backend"
  DATABASE_URL="$REFERENCE_DATABASE_URL" exec "$root/bin/reference-backend"
) &
pids+=("$!")

(
  cd "$root/web"
  "${npm_run[@]}" run dev -- --host 0.0.0.0 --port 5173
) &
pids+=("$!")

(
  cd "$root/modules/reference/frontend"
  "${npm_run[@]}" run dev -- --host 0.0.0.0 --port 5174
) &
pids+=("$!")

printf 'Development services started; use Ctrl+C to stop application processes.\n'
wait -n "${pids[@]}"
