#!/usr/bin/env bash
# An OSC7577_TOKEN inherited from the terminal the container was started in must be gone
# before the entrypoint runs any command, so no helper and not the server can read it.
# SC2015: lib.sh's ok/no always return 0. SC2016: the child's script is literal text.
# shellcheck disable=SC2015,SC2016
set -u

# shellcheck source-path=SCRIPTDIR
. "$(dirname -- "$0")/lib.sh"
new_workdir >/dev/null

# The first top-level statement after `set -u`, comments and blank lines skipped.
first=$(awk 'seen && !/^[[:space:]]*(#|$)/ { print; exit } /^set -u$/ { seen = 1 }' "$ENTRYPOINT")
[ "$first" = "unset OSC7577_TOKEN" ] \
  && ok "the token is unset before the entrypoint's first command" \
  || no "the token is unset before the entrypoint's first command" "first statement after set -u is: ${first:-<none>}"

printf '%s\n' "$first" 'printf "%s" "${OSC7577_TOKEN-unset}"' >"$WORK/head.sh"
seen=$(OSC7577_TOKEN=outer bash "$WORK/head.sh")
[ "$seen" = "unset" ] \
  && ok "a child started after that statement does not see the outer token" \
  || no "a child started after that statement does not see the outer token" "saw ${seen}"

report
