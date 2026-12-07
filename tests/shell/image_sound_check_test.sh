#!/usr/bin/env bash
# sound_cleanup(), sound_fail() and sound_verdict() from tests/image-test.sh:
# the failure path removes the container and directory whatever bytes the
# temp path holds, and the verdict judges batches as the UI player does.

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
load_function sound_batches
load_function sound_verdict

command -v jq >/dev/null 2>&1 || {
  printf 'harness error: jq is required\n' >&2
  exit 1
}

# --- 1. the failure path under a TMPDIR holding an apostrophe -----------------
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

# --- 2. the verdict -----------------------------------------------------------
want='[{"volume":3,"duration":5,"note":13},{"volume":3,"duration":5,"note":17},{"volume":3,"duration":13,"note":20}]'
sync='data: {"id":"s","title":""}'
chime='data: {"id":"s","title":"","sound":[{"volume":3,"duration":5,"note":13},{"volume":3,"duration":5,"note":17},{"volume":3,"duration":13,"note":20}],"soundSeq":1}'
c1='data: {"id":"s","title":"","sound":[{"volume":3,"duration":5,"note":13}],"soundSeq":1}'
c23='data: {"id":"s","title":"","sound":[{"volume":3,"duration":5,"note":17},{"volume":3,"duration":13,"note":20}],"soundSeq":2}'
end='data: {"id":"s","title":"end"}'
extra='data: {"id":"s","title":"","sound":[{"volume":3,"duration":5,"note":1}],"soundSeq":2}'
object='data: {"id":"s","title":"","sound":{"a":{"volume":3,"duration":5,"note":13},"b":{"volume":3,"duration":5,"note":17},"c":{"volume":3,"duration":13,"note":20}},"soundSeq":1}'

# verdict <want-status> <name> <frame>...: one frame per line, a blank line after each.
verdict() {
  local want_rc=$1 name=$2 rc
  shift 2
  printf '%s\n\n' "$@" | sound_verdict s end "$want"
  rc=$?
  [ "$rc" -eq "$want_rc" ] && ok "$name" || no "$name" "sound_verdict returned $rc, want $want_rc"
}

verdict 0 "the chime, then the end title, passes" "$sync" "$chime" "$end"
verdict 0 "the chime split over two rising batches passes" "$sync" "$c1" "$c23" "$end"
verdict 0 "another session's frames are not judged" "$sync" "${extra/\"s\"/\"t\"}" "$chime" "$end"
verdict 0 "a note after the end title is not judged" "$sync" "$chime" "$end" "$extra"
verdict 1 "an extra note in a later batch fails" "$sync" "$chime" "$extra" "$end"
verdict 1 "an object-shaped sound fails" "$sync" "$object" "$end"
verdict 1 "an empty sound before the chime fails" "$sync" "${chime/\"sound\":\[*\],/\"sound\":[],}" "${chime/\"soundSeq\":1/\"soundSeq\":2}" "$end"
verdict 1 "a soundSeq with no sound fails" "$sync" 'data: {"id":"s","title":"","soundSeq":1}' "$chime" "$end"
verdict 1 "batches in note order with a falling soundSeq fail" "$sync" "${c1/\"soundSeq\":1/\"soundSeq\":2}" "${c23/\"soundSeq\":2/\"soundSeq\":1}" "$end"
verdict 1 "a repeated soundSeq fails" "$sync" "$c1" "${c23/\"soundSeq\":2/\"soundSeq\":1}" "$end"
verdict 1 "a fractional soundSeq fails" "$sync" "${chime/\"soundSeq\":1/\"soundSeq\":1.5}" "$end"
verdict 1 "a zero soundSeq fails" "$sync" "${chime/\"soundSeq\":1/\"soundSeq\":0}" "$end"
verdict 1 "an unsafe soundSeq fails" "$sync" "${chime/\"soundSeq\":1/\"soundSeq\":9007199254740992}" "$end"
verdict 1 "no end title fails" "$sync" "$chime"

note='{"volume":3,"duration":5,"note":1}'
notes17=$(printf "$note,%.0s" {1..16})$note
printf '%s\n\n' "$sync" "data: {\"id\":\"s\",\"title\":\"\",\"sound\":[$notes17],\"soundSeq\":1}" "$end" \
  | sound_verdict s end "[$notes17]"
rc=$?
[ "$rc" -eq 1 ] && ok "seventeen notes in one batch fail" || no "seventeen notes in one batch fail" "sound_verdict returned $rc, want 1"

report
