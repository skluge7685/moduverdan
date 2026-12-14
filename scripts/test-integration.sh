#!/usr/bin/env bash
# Runs the Go tests that need PostgreSQL and NATS against a dedicated
# database, so destructive test setup never touches the development data.
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ ! -f "$root/.env" ]]; then
  printf 'Missing %s; run scripts/init.sh first.\n' "$root/.env" >&2
  exit 1
fi
set -a
source "$root/.env"
set +a
compose=(docker compose -f "$root/docker-compose.yml")
# A dedicated database keeps destructive test setup away from development data.
database="${APP_DB_NAME:?APP_DB_NAME is not set; run scripts/init.sh}_test"

"${compose[@]}" up -d --wait postgres nats

psql_admin() {
  "${compose[@]}" exec -T postgres psql -U postgres -v ON_ERROR_STOP=1 -q "$@"
}

if ! psql_admin -d postgres -tAc "SELECT 1 FROM pg_database WHERE datname = '$database'" | grep -q 1; then
  psql_admin -d postgres -c "CREATE DATABASE $database"
fi
psql_admin -d "$database" <<SQL
REVOKE ALL ON DATABASE $database FROM PUBLIC;
GRANT CONNECT ON DATABASE $database TO platform, reference;
CREATE SCHEMA IF NOT EXISTS platform AUTHORIZATION platform;
CREATE SCHEMA IF NOT EXISTS reference AUTHORIZATION reference;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
SQL

mkdir -p "$root/bin"
export TEST_NATS_URL="${TEST_NATS_URL:-nats://localhost:4222}"
platform_url="postgres://platform:platform-local-password@localhost:5432/$database?sslmode=disable"
reference_url="postgres://reference:reference-local-password@localhost:5432/$database?sslmode=disable"
TEST_DATABASE_URL="$platform_url" TEST_FOREIGN_DATABASE_URL="$reference_url" \
  go -C "$root/services/gateway" test -race -count=1 -coverprofile="$root/bin/gateway-coverage.out" ./internal/...
TEST_DATABASE_URL="$reference_url" TEST_FOREIGN_DATABASE_URL="$platform_url" \
  go -C "$root/modules/reference/backend" test -race -count=1 -coverprofile="$root/bin/reference-backend-coverage.out" ./internal/...

python3 "$root/dev/check_coverage.py" "$root/bin/gateway-coverage.out" --total 85 \
  --group audit.go,auth.go,http.go,manifest.go,module_proxy.go,store.go,modules_api.go,github_source.go,module_policy.go,verify.go,bundle.go,cosign.go,sql.go,semver.go,quantity.go,pack.go=90
python3 "$root/dev/check_coverage.py" "$root/bin/reference-backend-coverage.out" --total 85 --group server.go=90
