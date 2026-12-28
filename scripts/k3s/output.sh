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

ui_banner() { printf '\n==================== %s ====================\n' "$*"; }
ui_step() { # number total title
  printf '\n==> [%d/%d %3d%%] %s\n' "$1" "$2" $(($1 * 100 / $2)) "$3"
}
ui_sub() { printf '  > %s\n' "$*"; }
ui_ok() { printf '    [ ok ] %s\n' "$*"; }
ui_warn() { printf '    [warn] %s\n' "$*"; }
ui_fail() { printf '    [fail] %s\n' "$*" >&2; }
ui_info() { printf '    %s\n' "$*"; }
ui_kv() { printf '  %-16s %s\n' "$1" "$2"; }
ui_error() { printf 'error: %s\n' "$*" >&2; }
ui_die() { ui_error "$*"; exit 1; }
# Progress for a check that prints its result on the same line: ui_progress N TOTAL TEXT, then ' [ ok ]' or ' [fail]'.
ui_progress() { printf '    [%d/%d %3d%%] %s ...' "$1" "$2" $(($1 * 100 / $2)) "$3"; }
