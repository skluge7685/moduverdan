#!/usr/bin/env bash
# Prepares a fresh fork or copy of the repository for development.
#
# Everything that must be unique per installation is created here and never
# committed: the .env file with generated secrets, the module signing key
# (.moduverdan/), the matching trust anchor and the manifest signature.
# The script is idempotent; run it again after changing a module manifest.
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

for tool in go openssl; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'init: %s is required.\n' "$tool" >&2
    exit 1
  fi
done

if [[ ! -f .env ]]; then
  cp .env.example .env
  printf 'created .env from .env.example\n'
fi
chmod 600 .env

# Add settings that were introduced after this .env was created, without touching existing values.
while IFS= read -r line; do
  [[ "$line" =~ ^[A-Z_][A-Z0-9_]*= ]] || continue
  name="${line%%=*}"
  if ! grep -q "^${name}=" .env; then
    printf '%s\n' "$line" >> .env
    printf 'added %s to .env\n' "$name"
  fi
done < .env.example

# A generated value replaces the placeholder; an existing real value is never overwritten.
current="$(grep '^MODULE_BACKEND_SHARED_SECRET=' .env | cut -d= -f2-)"
if [[ -z "$current" || "$current" == "generated-by-scripts-init-sh" || ${#current} -lt 32 ]]; then
  secret="$(openssl rand -hex 32)"
  sed -i "s|^MODULE_BACKEND_SHARED_SECRET=.*|MODULE_BACKEND_SHARED_SECRET=${secret}|" .env
  printf 'generated MODULE_BACKEND_SHARED_SECRET\n'
fi

go -C services/gateway run ./cmd/keytool init-signing --key-dir ../../.moduverdan --module-dir ../../modules/reference

printf '\nInitialisation finished. Keep .moduverdan/ and .env private; they are not committed.\n'
