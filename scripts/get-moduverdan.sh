#!/bin/sh
# Downloads the Moduverdan repository and starts the single-node installation. Run it as root:
#
#   curl -fsSL https://raw.githubusercontent.com/skluge7685/moduverdan/main/scripts/get-moduverdan.sh -o get-moduverdan.sh
#   sh get-moduverdan.sh [install options]
#   rm get-moduverdan.sh
#
# Environment:
#   MODUVERDAN_DIR  clone location (default: /opt/moduverdan)
#   MODUVERDAN_REF  branch, tag or commit to install (default: main)
#   MODUVERDAN_REPO clone URL (default: the public GitHub repository)
# Every argument is passed to scripts/install.sh, for example --api-name or --dry-run.
set -eu

repo="${MODUVERDAN_REPO:-https://github.com/skluge7685/moduverdan.git}"
dir="${MODUVERDAN_DIR:-/opt/moduverdan}"
ref="${MODUVERDAN_REF:-main}"

if [ -z "${NO_COLOR:-}" ] && [ -t 1 ]; then g=$(printf '\033[32m') r=$(printf '\033[0m'); else g='' r=''; fi
if [ -z "${NO_COLOR:-}" ] && [ -t 2 ]; then e=$(printf '\033[31m') er=$(printf '\033[0m'); else e='' er=''; fi
die() { printf '%serror:%s %s\n' "$e" "$er" "$*" >&2; exit 1; }
ok() { printf '    %s[ ok ]%s %s\n' "$g" "$r" "$*"; }

printf '\n==================== Moduverdan bootstrap ====================\n'
[ "$(uname -s)" = Linux ] || die "Linux is required"
[ "$(id -u)" -eq 0 ] || die "run as root, for example: curl ... | sudo sh"
[ -r /etc/os-release ] || die "cannot read /etc/os-release"
# shellcheck disable=SC1091
. /etc/os-release
case "${ID:-}" in ubuntu|debian) ;; *) die "Ubuntu or Debian is required, found ${ID:-unknown}" ;; esac
ok "Linux, root, ${PRETTY_NAME:-$ID}"

if ! command -v git >/dev/null 2>&1 || ! command -v curl >/dev/null 2>&1; then
  printf '  > installing git and curl\n'
  DEBIAN_FRONTEND=noninteractive apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends ca-certificates curl git
  ok "git and curl installed"
fi

if [ -d "$dir/.git" ]; then
  printf '  > updating %s\n' "$dir"
  git -C "$dir" fetch --quiet --tags origin
else
  [ ! -e "$dir" ] || die "$dir exists and is not a Moduverdan clone; set MODUVERDAN_DIR"
  printf '  > cloning %s into %s\n' "$repo" "$dir"
  git clone --quiet "$repo" "$dir"
fi

git -C "$dir" -c advice.detachedHead=false checkout --quiet "$ref" ||
  die "cannot check out $ref in $dir"
# A branch follows its remote; a tag or commit stays fixed.
if git -C "$dir" symbolic-ref -q HEAD >/dev/null; then
  git -C "$dir" merge --ff-only --quiet "origin/$ref" || die "$dir has local changes or diverged; fix them or set MODUVERDAN_DIR"
fi

ok "repository ready: $ref ($(git -C "$dir" rev-parse --short HEAD)) in $dir"
exec bash "$dir/scripts/install.sh" "$@"
