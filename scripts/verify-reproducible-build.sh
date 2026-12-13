#!/usr/bin/env bash
# Builds an image twice without cache and fails if the OCI archives differ.
# Usage: verify-reproducible-build.sh <name> <dockerfile> [extra docker build args...]
set -Eeuo pipefail

if [[ $# -lt 2 ]]; then
  printf 'usage: %s <name> <dockerfile> [build args...]\n' "$0" >&2
  exit 2
fi
name="$1"
dockerfile="$2"
shift 2

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

for run in first second; do
  docker buildx build --no-cache --provenance=false --sbom=false \
    --build-arg SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-1704067200}" "$@" \
    -f "$root/$dockerfile" --output "type=oci,dest=$work/$run.tar,rewrite-timestamp=true" "$root" >/dev/null 2>"$work/$run.log" || { cat "$work/$run.log" >&2; exit 1; }
done

first="$(sha256sum "$work/first.tar" | cut -d' ' -f1)"
second="$(sha256sum "$work/second.tar" | cut -d' ' -f1)"
if [[ "$first" != "$second" ]]; then
  printf '%s is not reproducible: %s != %s\n' "$name" "$first" "$second" >&2
  exit 1
fi
printf '%s reproducible: sha256:%s\n' "$name" "$first"
