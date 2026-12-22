#!/usr/bin/env bash
# Tests of the K3s host scripts that are safe on any machine: nothing is installed. The checks cover the
# dry run (must not change the host), refusal of unsafe or incomplete input, and the central guarantee
# that a tampered download is rejected before the host is touched.
# Usage: scripts/test-k3s-scripts.sh   (root or passwordless sudo is needed for the download test)
set -uo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
bootstrap="$root/scripts/k3s/bootstrap.sh"
preflight="$root/scripts/k3s/preflight.sh"
sudo_cmd=(); [[ "$(id -u)" -eq 0 ]] || sudo_cmd=(sudo -n)
work="$(mktemp -d)"
server_pid=""
trap '[[ -n "$server_pid" ]] && kill "$server_pid" 2>/dev/null; rm -rf "$work"' EXIT

failures=0
expect() { # description, expected exit (0 = success, 1 = failure), command...
  local description="$1" want="$2"; shift 2
  "$@" >"$work/out" 2>&1; local status=$?
  if { [[ "$want" == 0 && $status -eq 0 ]] || [[ "$want" == 1 && $status -ne 0 ]]; }; then printf '  ok    %s\n' "$description"
  else printf '  FAIL  %s (exit %s)\n' "$description" "$status"; sed 's/^/        /' "$work/out" | head -8; failures=$((failures + 1)); fi
}
snapshot() {
  local f
  for f in /etc/sysctl.d/90-moduverdan.conf /etc/rancher/k3s/config.yaml /etc/tmpfiles.d/moduverdan-kmsg.conf /usr/local/bin/k3s; do
    if [[ -e "$f" ]]; then sha256sum "$f"; else echo "absent $f"; fi
  done
}
# The host may already be a K3s node, so "untouched" means "the same as before the tests".
before="$(snapshot)"
host_untouched() { [[ "$(snapshot)" == "$before" ]]; }

preflight_ok=0; "$preflight" --api-name localhost >/dev/null 2>&1 && preflight_ok=1

expect "preflight rejects an unknown role" 1 "$preflight" --role manager
expect "bootstrap needs an API name" 1 "$bootstrap" --dry-run
expect "bootstrap rejects a malformed API name" 1 "$bootstrap" --dry-run --api-name 'bad name;x'
expect "bootstrap rejects a malformed node name" 1 "$bootstrap" --dry-run --api-name localhost --node-name 'Bad_Node'
expect "an agent needs a server and a token file" 1 "$bootstrap" --dry-run --role agent --api-name localhost
expect "an agent must join through the stable API name" 1 "$bootstrap" --dry-run --role agent --api-name api.example --server https://10.0.0.5:6443 --token-file /dev/null
expect "an unknown option is refused" 1 "$bootstrap" --dry-run --api-name localhost --turbo
expect "a label on the reserved kubernetes.io prefix is refused" 1 "$bootstrap" --dry-run --api-name localhost --label topology.kubernetes.io/zone=a
expect "a label key that is not a valid name is refused" 1 "$bootstrap" --dry-run --api-name localhost --label 'bad key=a'
expect "a label value with shell characters is refused" 1 "$bootstrap" --dry-run --api-name localhost --label 'moduverdan.io/zone=a;b'

if [[ "$preflight_ok" -eq 1 ]]; then
  if [[ -e /etc/rancher/k3s/config.yaml ]]; then
    # On an existing node the script refuses a different configuration by design, so a dry run with an
    # arbitrary API name is expected to fail there.
    printf '  skip  dry run: this host is already a K3s node\n'
  else
    expect "dry run succeeds and describes every step" 0 "$bootstrap" --dry-run --api-name localhost
    grep -q 'would' "$work/out" && printf '  ok    the dry run lists what it would do\n' || { printf '  FAIL  the dry run lists what it would do\n'; failures=$((failures + 1)); }
    expect "the dry run changed nothing on the host" 0 host_untouched
  fi

  # A server that hands out something other than the pinned release.
  release="$work/www/v1.37.3+k3s1"; mkdir -p "$release"
  printf 'not the real k3s\n' > "$release/k3s"; cp "$release/k3s" "$release/k3s-arm64"; printf '#!/bin/sh\necho owned\n' > "$release/install.sh"
  port=$(python3 -c "import socket; s=socket.socket(); s.bind(('127.0.0.1',0)); print(s.getsockname()[1])")
  python3 -m http.server "$port" --bind 127.0.0.1 --directory "$work/www" >/dev/null 2>&1 &
  server_pid=$!
  for _ in $(seq 1 30); do curl -fsS -o /dev/null "http://127.0.0.1:$port/" 2>/dev/null && break; sleep 0.2; done
  expect "a tampered binary is rejected" 1 "${sudo_cmd[@]}" env K3S_RELEASE_BASE="http://127.0.0.1:$port" K3S_RAW_BASE="http://127.0.0.1:$port" "$bootstrap" --api-name localhost
  grep -q 'checksum mismatch' "$work/out" && printf '  ok    the failure names the checksum mismatch\n' || { printf '  FAIL  the failure names the checksum mismatch\n'; sed 's/^/        /' "$work/out" | head -8; failures=$((failures + 1)); }
  expect "a rejected download left the host untouched" 0 host_untouched
else
  printf '  skip  dry run and download tests: preflight does not pass on this host\n'
fi

[[ "$failures" -eq 0 ]] || { printf '%s check(s) failed\n' "$failures" >&2; exit 1; }
printf 'k3s script tests passed\n'
