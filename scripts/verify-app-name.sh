#!/usr/bin/env bash
# Verifies that a running local stack uses the application name from app.json
# everywhere, and that a renamed application carries no trace of the scaffold's
# default name. Run it while `make dev` is up.
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
set -a
source "$root/.env"
set +a
scaffold="moduverdan"
failures=0

check() {
  local description="$1"
  shift
  if "$@" >/dev/null 2>&1; then
    printf 'ok    %s\n' "$description"
  else
    printf 'FAIL  %s\n' "$description" >&2
    failures=$((failures + 1))
  fi
}

psql_admin() { docker compose -f "$root/docker-compose.yml" exec -T postgres psql -U postgres -tAc "$1"; }

check "compose project is ${APP_NAME}" \
  test "$(docker compose -f "$root/docker-compose.yml" ps -q | head -1 | xargs docker inspect --format '{{ index .Config.Labels "com.docker.compose.project" }}')" = "$APP_NAME"
check "database ${APP_DB_NAME} exists" \
  test "$(psql_admin "SELECT 1 FROM pg_database WHERE datname = '${APP_DB_NAME}'")" = 1
check "Keycloak realm ${APP_NAME} answers" \
  curl --fail --silent "http://localhost:8082/realms/${APP_NAME}/.well-known/openid-configuration"
check "gateway reports the display name" \
  bash -c "curl --fail --silent http://localhost:8080/api/app | grep -q '\"name\":\"${APP_NAME}\"'"
check "event stream PLATFORM exists" \
  bash -c "curl --fail --silent http://localhost:8222/jsz?streams=true | grep -Eq '\"name\": *\"PLATFORM\"'"

if [[ "$APP_NAME" != "$scaffold" ]]; then
  check "no database named after the scaffold" \
    test -z "$(psql_admin "SELECT datname FROM pg_database WHERE datname LIKE '%${scaffold}%'")"
  check "no Keycloak realm named after the scaffold" \
    bash -c "! curl --fail --silent http://localhost:8082/realms/${scaffold}/.well-known/openid-configuration"
  check "no container, volume or network named after the scaffold" \
    bash -c "test -z \"\$(docker ps -a --format '{{.Names}}'; docker volume ls -q; docker network ls --format '{{.Name}}')\" || ! (docker ps -a --format '{{.Names}}'; docker volume ls -q; docker network ls --format '{{.Name}}') | grep -q '${scaffold}'"
fi

if [[ "$failures" -gt 0 ]]; then
  printf '%d check(s) failed.\n' "$failures" >&2
  exit 1
fi
printf 'The stack consistently uses the application name "%s".\n' "$APP_NAME"
