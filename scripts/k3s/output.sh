# shellcheck shell=bash
# Output format shared by the install scripts. Source it; it runs nothing.
#
#   ==================== title ====================   banner for the start and the end of a run
#   ==> [3/9  33%] Title                              numbered step (scripts/install.sh)
#     > Title                                          sub-step inside a script
#       [ ok ] text                                    finished check or action
#       [warn] text                                    finding that does not stop the run
#       text                                           detail or next action
#   error: text                                        the script stops (stderr)
#
# This file lives in scripts/k3s because node enrollment copies that directory to remote nodes.

# Colours only on a terminal; NO_COLOR turns them off (https://no-color.org).
# stdout and stderr are checked separately, so a redirected stream never gets escape codes.
if [ -z "${NO_COLOR:-}" ] && [ -t 1 ]; then
  o_bold=$'\033[1m' o_ok=$'\033[32m' o_warn=$'\033[33m' o_reset=$'\033[0m'
else
  o_bold='' o_ok='' o_warn='' o_reset=''
fi
if [ -z "${NO_COLOR:-}" ] && [ -t 2 ]; then
  e_fail=$'\033[31m' e_reset=$'\033[0m'
else
  e_fail='' e_reset=''
fi

ui_banner() { printf '\n%s==================== %s ====================%s\n' "$o_bold" "$*" "$o_reset"; }
ui_step() { # number total title
  printf '\n%s==> [%d/%d %3d%%] %s%s\n' "$o_bold" "$1" "$2" $(($1 * 100 / $2)) "$3" "$o_reset"
}
ui_sub() { printf '  > %s\n' "$*"; }
ui_ok() { printf '    %s[ ok ]%s %s\n' "$o_ok" "$o_reset" "$*"; }
ui_warn() { printf '    %s[warn]%s %s\n' "$o_warn" "$o_reset" "$*"; }
ui_fail() { printf '    %s[fail]%s %s\n' "$e_fail" "$e_reset" "$*" >&2; }
ui_info() { printf '    %s\n' "$*"; }
ui_kv() { printf '  %-16s %s\n' "$1" "$2"; }
ui_error() { printf '%serror:%s %s\n' "$e_fail" "$e_reset" "$*" >&2; }
ui_die() { ui_error "$*"; exit 1; }
# Progress for a check that prints its result on the same line: ui_progress N TOTAL TEXT, then ui_tag ok or ui_tag fail.
ui_progress() { printf '    [%d/%d %3d%%] %s ...' "$1" "$2" $(($1 * 100 / $2)) "$3"; }
# Coloured result tag for the end of a line: ui_tag ok|fail. Writes to stdout, or stderr for fail.
ui_tag() {
  case "$1" in
    ok) printf ' %s[ ok ]%s\n' "$o_ok" "$o_reset" ;;
    fail) printf ' %s[fail]%s\n' "$e_fail" "$e_reset" ;;
  esac
}
