#!/usr/bin/env bash
# Pulls updates from the original moduverdan repository into this fork or copy.
# See dev/upstream_update.py and the README section "Updating from the original".
#
#   scripts/update.sh init                 record which original release you started from
#   scripts/update.sh check [--pre]        show what is new
#   scripts/update.sh update [--apply]     prepare (and apply) an update on its own branch
#   scripts/update.sh rollback             revert the last applied update
set -Eeuo pipefail
root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
exec python3 "$root/dev/upstream_update.py" --root "$root" "$@"
