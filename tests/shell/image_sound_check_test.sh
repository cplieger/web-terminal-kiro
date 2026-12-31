#!/usr/bin/env bash
# sound_cleanup() and sound_fail() from tests/image-test.sh: the failure path
# removes the container and directory whatever bytes the temp path holds.

# SC2015: lib.sh's ok/no return 0, so `cond && ok || no` cannot mis-fire.
# SC2034, SC2329: sound_dir, sound_cid and the stubs are used by the extracted functions.
# shellcheck disable=SC2015,SC2034,SC2329
set -u
set -o pipefail

# shellcheck source-path=SCRIPTDIR
. "$(dirname -- "$0")/lib.sh"
new_workdir >/dev/null

# Overridable so a red-check can point this file at a mutated /tmp copy.
ENTRYPOINT="${IMAGE_TEST:-$REPO_ROOT/tests/image-test.sh}"
load_function sound_cleanup
load_function sound_fail

# --- the failure path under a TMPDIR holding an apostrophe --------------------
mkdir "$WORK/Pat's builds" || exit 1
docker() {
  printf '%s\n' "$*" >>"$WORK/docker.argv"
}
(
  export TMPDIR="$WORK/Pat's builds"
  trap sound_cleanup EXIT
  sound_dir=$(mktemp -d)
  printf '%s\n' "$sound_dir" >"$WORK/made"
  sound_cid=cid-1
  sound_fail "" "bait" 2>/dev/null
)
rc=$?
made=$(cat "$WORK/made" 2>/dev/null) || made=""
case $made in
  "$WORK/Pat's builds/"*) ok "the check's directory was made under the apostrophe TMPDIR" ;;
  *) no "the check's directory was made under the apostrophe TMPDIR" "mktemp gave '$made'" ;;
esac
[ "$rc" -eq 1 ] && ok "sound_fail exits 1" || no "sound_fail exits 1" "exit $rc"
[ -n "$made" ] && [ ! -e "$made" ] && ok "the EXIT trap removed the directory" \
  || no "the EXIT trap removed the directory" "'$made' is still there"
[ "$(cat "$WORK/docker.argv" 2>/dev/null)" = "rm -f cid-1" ] && ok "the EXIT trap removed the created container" \
  || no "the EXIT trap removed the created container" "docker saw '$(cat "$WORK/docker.argv" 2>/dev/null)'"
unset -f docker

report
