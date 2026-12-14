#!/usr/bin/env bash
# secure_tools_dir(): tighten what we can, and never brick boot over a tree the
# entrypoint does not own.
#
# The third argument encodes the app's failure posture. owned=1 is for the four
# directories the entrypoint creates itself (/config, $TOOLS, $TOOLS/kiro-cli-bin,
# $TOOLS/kiro-cli-versions) and the toolbelt engine's managed tree, every directory
# its root-integrity check judges ($TOOLS/bin, opt, npm, npm/bin, npm/lib,
# npm/lib/node_modules, python, python/bin, python/tools, python/interpreters),
# which toolbelt.New creates in the server and the boot only repairs when a volume
# already holds it. Two properties put a directory in that set and both are needed:
# this image or toolbelt CREATES it, so a symlink or a plain file there is
# unambiguously anomalous rather than the operator's shape, and a reinstall REPAIRS
# its contents (the toolbelt engine reinstalls a tool it finds missing, the kiro-cli
# manager reinstalls from the pinned archive), so refusing to boot costs a download
# rather than data.
#
# The npm and python roots are in that set for the same reason $TOOLS/bin is:
# $TOOLS/bin leads PATH and its entries are symlinks INTO opt/, npm/bin/ and
# python/bin/, so root executes what those trees hold — and no leaf-file chmod
# stops a foreign host user who can write the ROOT from replacing a launcher.
# The lib, tools and interpreters dirs hold the code those launchers run, and the
# engine refuses to start over any of them that is group- or other-writable.
#
# owned=0 is for $TOOLS/go and $TOOLS/go/bin, i.e. GOPATH/bin and its parent: on
# PATH but never created and never repaired here, and holding no integrity-gated
# binary (a `go install` lands whatever the operator asked for). This is a dev box
# whose operator reshapes /config on purpose, and `fatal` sleeps 10s and exits, so
# a boot that aborts on operator-owned state leaves no way in to fix it.
#
# Two halves below, and the second is not optional. The BEHAVIOURAL half drives the
# extracted function against temp dirs, one owned value at a time. The CALL-SITE
# half reads the shipped boot path and pins WHICH directory gets which value —
# nothing about the function's own behaviour can see that, so without it, flipping
# a fail-closed root to warn-only is a silent one-token edit.
#
# Lint directives for this whole file, each against a stated guarantee rather than
# an assumption:
#   SC2015 - the assertion form `[ cond ] && ok "..." || no "..."` cannot mis-fire,
#     because lib.sh's ok/no return 0 unconditionally by design (see their comment).
#   SC2016 - the call-site expectations below must stay single-quoted: they compare
#     the LITERAL text of the shipped script ($TOOLS as written, unexpanded).
#   SC2329 - the stat/chmod stubs below are invoked INDIRECTLY, by the extracted
#     function they shadow, which shellcheck cannot see.
# shellcheck disable=SC2015,SC2016,SC2329
set -u

# shellcheck source-path=SCRIPTDIR
. "$(dirname -- "$0")/lib.sh"
new_workdir >/dev/null

load_function secure_tools_dir

# fatal() is the abort under test: record the call and return non-zero instead of
# killing this harness. It does NOT unwind the way `exit` would -- every call site in
# secure_tools_dir is a bare `fatal ...`, so the function keeps running and the later
# guards fire too (a dangling symlink at an owned dir records THREE refusals in one
# call). FATALED therefore only answers "something refused"; FATAL_FIRST records the
# refusal production would have exited on, and that is the oracle the owned cases use
# wherever more than one guard can catch the same bait.
FATALED=0
FATAL_FIRST=""
fatal() {
  FATALED=1
  [ -n "$FATAL_FIRST" ] || FATAL_FIRST=$1
  return 1
}
tools_tree_was_writable=0

# run <owned> <shape-setup...> -> sets FATALED, RC, and WARNLOG
# stderr is kept per attempt: several assertions below claim a WARNING, and a
# warning claim that only inspects FATALED stays green when the warn line itself
# is deleted -- the loud degraded-mode signal is the contract, so the log is the
# observable.
attempt() {
  local dir=$1 owned=$2
  FATALED=0
  FATAL_FIRST=""
  tools_tree_was_writable=0
  WARNLOG="$WORK/warn.log"
  secure_tools_dir "$dir" 0 "$owned" >/dev/null 2>"$WARNLOG"
  RC=$?
}

warned() {
  grep -Fq "$1" "$WARNLOG"
}

mk() {
  ROOT=$(mktemp -d "$WORK/t.XXXXXX")
  printf '%s' "$ROOT"
}

# --- unowned (legacy PATH segments): must NEVER abort ---------------------------
R=$(mk) && ln -s /nonexistent-target "$R/seg"
attempt "$R/seg" 0
[ "$FATALED" -eq 0 ] && warned 'is a symlink; skipping it' \
  && ok "unowned symlink: warns, does not abort" \
  || no "unowned symlink" "fataled=$FATALED, warn log: $(cat "$WARNLOG")"

R=$(mk) && : >"$R/seg"
attempt "$R/seg" 0
[ "$FATALED" -eq 0 ] && warned 'is not a directory; skipping it' \
  && ok "unowned plain file: warns, does not abort" \
  || no "unowned plain file" "fataled=$FATALED, warn log: $(cat "$WARNLOG")"

R=$(mk) && mkdir -p "$R/seg" && chmod 0777 "$R/seg"
attempt "$R/seg" 0
if [ "$FATALED" -eq 0 ] && warned 'permits group/other writes; tightening it (no kiro-cli quarantine'; then
  ok "unowned world-writable: warns, does not abort"
else
  no "unowned world-writable" "fataled=$FATALED, warn log: $(cat "$WARNLOG")"
fi
# ...and it still TIGHTENS the mode, which is the part worth keeping.
MODE=$(stat -c '%a' "$R/seg" 2>/dev/null)
[ $((8#$MODE & 0022)) -eq 0 ] && ok "unowned world-writable: still tightened to $MODE" \
  || no "unowned tightening" "mode left at $MODE"

R=$(mk) && mkdir -p "$R/seg" && chmod 0755 "$R/seg"
attempt "$R/seg" 0
[ "$FATALED" -eq 0 ] && [ "$RC" -eq 0 ] && ok "unowned already-clean: no-op" \
  || no "unowned clean" "rc=$RC fataled=$FATALED"

# --- owned (/config, $TOOLS, $TOOLS/bin): must STILL abort ----------------------
# The refusal MESSAGE is the oracle here, not FATALED: a symlink also fails the
# not-a-directory check when it dangles, and fails the mode check when it does not
# (stat does not dereference, and a symlink's own mode is 0777), so no bait isolates
# the -L guard by outcome -- with the branch deleted this case stayed green. Naming
# the message is what makes it able to fail.
R=$(mk) && ln -s /nonexistent-target "$R/owned"
attempt "$R/owned" 1
[ "$FATAL_FIRST" = 'refusing to use a symlinked tools directory; its target may be outside the /config mount' ] \
  && ok "owned symlink: aborts BY the symlink guard" \
  || no "owned symlink" "first refusal was '$FATAL_FIRST', not the symlink guard -- the security gate was weakened"

R=$(mk) && : >"$R/owned"
attempt "$R/owned" 1
[ "$FATALED" -eq 1 ] && ok "owned plain file: still aborts" \
  || no "owned plain file" "did not abort"

R=$(mk) && mkdir -p "$R/owned" && chmod 0755 "$R/owned"
attempt "$R/owned" 1
[ "$FATALED" -eq 0 ] && ok "owned already-clean: no-op" || no "owned clean" "aborted"

# The owned + arm=1 path must still arm the kiro-cli quarantine on a writable tree.
R=$(mk) && mkdir -p "$R/owned" && chmod 0777 "$R/owned"
FATALED=0
tools_tree_was_writable=0
secure_tools_dir "$R/owned" 1 1 >/dev/null 2>&1
[ "$tools_tree_was_writable" -eq 1 ] && ok "owned writable + arm=1: quarantine armed" \
  || no "quarantine arm" "tools_tree_was_writable not set"

# The unowned path must NOT arm the quarantine (these trees never hold kiro-cli).
R=$(mk) && mkdir -p "$R/seg" && chmod 0777 "$R/seg"
attempt "$R/seg" 0
[ "$tools_tree_was_writable" -eq 0 ] && ok "unowned writable: quarantine NOT armed" \
  || no "unowned quarantine" "armed a kiro-cli quarantine for a tree that holds none"

# --- owned + arm=0: the package-manager roots' live shape -----------------------
# Every npm and python directory is called `secure_tools_dir <dir> 0 1`, a COMBINATION
# neither block above states: fail-closed like an owned tree, but no kiro-cli
# quarantine, because a package-manager tree never holds the pinned CLI. So a
# group/other-writable one must be tightened, must NOT arm the taint (that would
# re-download kiro-cli over an unrelated tree's mode), and must NOT abort — the
# mode is fixable, and only an UNFIXABLE state earns a fatal.
R=$(mk) && mkdir -p "$R/npm" && chmod 0777 "$R/npm"
attempt "$R/npm" 1
MODE=$(stat -c '%a' "$R/npm" 2>/dev/null)
if [ "$FATALED" -eq 0 ] && [ $((8#$MODE & 0022)) -eq 0 ] && [ "$tools_tree_was_writable" -eq 0 ] \
  && warned 'permits group/other writes; tightening it (no kiro-cli quarantine'; then
  ok "owned + arm=0 writable (the npm/python shape): tightened to $MODE, no quarantine, no abort"
else
  no "owned arm=0 writable" "fataled=$FATALED mode=$MODE armed=$tools_tree_was_writable log: $(cat "$WARNLOG")"
fi

# --- the owned fail-CLOSED postconditions: mode that cannot be PROVED clean -------
# These three are the point of the whole gate: the tree holds the first-on-PATH
# kiro-cli, so an unprovable or unfixable mode must stop the boot. Each failure is
# forced with a scoped stub for exactly one call shape; the filesystem cases above
# keep using the real commands.

# stat fails outright: the mode cannot be read, so it cannot be proved clean.
R=$(mk) && mkdir -p "$R/owned" && chmod 0755 "$R/owned"
stat() { return 1; }
attempt "$R/owned" 1
unset -f stat
[ "$FATALED" -eq 1 ] && ok "owned unreadable mode: fails closed instead of assuming clean" \
  || no "owned unreadable mode" "did not abort when stat failed"

# chmod is a no-op (an immutable or foreign-fs tree): the re-read still sees the
# write bits, and an owned tree that RESISTS tightening must stop the boot.
R=$(mk) && mkdir -p "$R/owned" && chmod 0777 "$R/owned"
chmod() { return 0; }
attempt "$R/owned" 1
unset -f chmod
[ "$FATALED" -eq 1 ] && ok "owned tighten-resistant tree: fails closed on the re-read" \
  || no "owned tighten-resistant" "kept trusting a tree that stayed group/other-writable"

# stat succeeds before tightening and fails after: the RESULT cannot be verified.
# The call count lives in a FILE because the function runs inside the extracted
# code's command substitutions -- a shell variable incremented there dies with the
# subshell and every call would see count 0.
R=$(mk) && mkdir -p "$R/owned" && chmod 0777 "$R/owned"
: >"$WORK/statcalls"
stat() {
  printf 'x\n' >>"$WORK/statcalls"
  [ "$(wc -l <"$WORK/statcalls")" -ge 2 ] && return 1
  command stat "$@"
}
attempt "$R/owned" 1
unset -f stat
[ "$FATALED" -eq 1 ] && ok "owned unverifiable tightening: fails closed on the second stat" \
  || no "owned unverifiable tightening" "trusted a tighten it could not re-read"

# --- the CALL SITES: which directories are fail-closed --------------------------
# Everything above tests the function GIVEN an owned value. This half tests the
# mapping, which is where the real risk lives: the policy is one token per call
# site, so demoting a fail-closed root to warn-only is a two-character edit that
# no behavioural assertion can notice.
#
# Field 4 of a call is the `owned` argument; ABSENT means the function's own
# default (`owned=${3:-1}`), which is how most owned calls are written, so
# the parse has to supply that default rather than reading a missing field as 0.
call_pairs() {
  grep -E '^[[:space:]]*secure_tools_dir ' "$ENTRYPOINT" \
    | sed 's/^[[:space:]]*//' \
    | awk '{ owned = ($4 == "" ? 1 : $4); gsub(/"/, "", $2); print $2, owned }'
}

# A precondition, not an assertion: with no call sites parsed, every set
# comparison below would compare two empty sets and report green.
CALLS=$(call_pairs)
if [ -z "$CALLS" ]; then
  printf 'harness error: no secure_tools_dir call sites parsed out of %s\n' "$ENTRYPOINT" >&2
  exit 1
fi

# The whole fail-closed set, as a set: this fails both when a root is demoted and
# when a NEW one is added, because either way the function's doc comment and this
# file have drifted from the code. Both sides go through the same `LC_ALL=C sort`, so the assertion
# is about membership and never about the collation order of `$` versus `/`.
# '$managed_dir' is the managed-tree loops' variable; the behavioural half below
# pins which directory each loop passes and with which arguments.
OWNED_EXPECTED=$(printf '%s\n' \
  /config '$TOOLS' '$TOOLS/kiro-cli-bin' '$TOOLS/kiro-cli-versions' '$managed_dir' | LC_ALL=C sort)
OWNED_ACTUAL=$(printf '%s\n' "$CALLS" | awk '$2 == 1 { print $1 }' | LC_ALL=C sort -u)
if [ "$OWNED_ACTUAL" = "$OWNED_EXPECTED" ]; then
  ok "the fail-closed (owned=1) call sites are the four directories the entrypoint creates and the managed-tree loops"
else
  no "owned=1 set drifted" "expected [$(printf '%s' "$OWNED_EXPECTED" | tr '\n' ' ')] but the boot path has [$(printf '%s' "$OWNED_ACTUAL" | tr '\n' ' ')] -- if intended, update secure_tools_dir's doc comment in the same change"
fi

# --- the managed-tree loops: repair what a volume holds, create nothing --------
# toolbelt.New creates each managed directory in the server, after this script, so
# a fresh volume must pass the boot with none of them present. One that exists is
# still repaired, since New changes no mode of a directory it finds.
managed_one=$(extract_range '^for managed_dir in "\$TOOLS\/bin"' '^done$' "$WORK/managed_one.sh") || exit 1
managed_two=$(extract_range '^for managed_dir in "\$TOOLS\/npm"' '^done$' "$WORK/managed_two.sh") || exit 1
MANAGED='bin opt npm npm/bin npm/lib npm/lib/node_modules python python/bin python/tools python/interpreters'

# run_managed <tools-root>: runs both loops with the real secure_tools_dir.
run_managed() {
  TOOLS=$1
  FATALED=0
  FATAL_FIRST=""
  tools_tree_was_writable=0
  WARNLOG="$WORK/warn.log"
  # shellcheck disable=SC1090
  { . "$managed_one" && . "$managed_two"; } >/dev/null 2>"$WARNLOG"
  RC=$?
}

R=$(mk) && mkdir "$R/tools"
run_managed "$R/tools"
entries=$(find "$R/tools" -mindepth 1 -printf '%P ')
if [ "$FATALED" -eq 0 ] && [ "$RC" -eq 0 ] && [ -z "$entries" ] && [ "$tools_tree_was_writable" -eq 0 ]; then
  ok "fresh volume: the managed-tree pass boots over an empty tools root and creates nothing"
else
  no "fresh volume managed pass" "rc=$RC fataled=$FATALED armed=$tools_tree_was_writable entries=[$entries] log: $(cat "$WARNLOG")"
fi

# Every managed dir planted, each call recorded: which directories, in which order
# (parents first, once $TOOLS is private), with which arm and owned values.
R=$(mk) && for d in $MANAGED; do mkdir -p "$R/tools/$d"; done
eval "real_$(declare -f secure_tools_dir)"
: >"$WORK/calls"
secure_tools_dir() { printf '%s %s %s\n' "${1#"$TOOLS"/}" "${2:-1}" "${3:-1}" >>"$WORK/calls"; }
run_managed "$R/tools"
eval "$(declare -f real_secure_tools_dir | sed '1s/^real_//')"
want=$(printf '%s\n' 'bin 1 1' 'opt 1 1' 'npm 0 1' 'npm/bin 0 1' 'npm/lib 0 1' 'npm/lib/node_modules 0 1' \
  'python 0 1' 'python/bin 0 1' 'python/tools 0 1' 'python/interpreters 0 1')
[ "$(cat "$WORK/calls")" = "$want" ] \
  && ok "an existing managed tree is repaired dir by dir, parents first: bin and opt arm the quarantine, npm and python do not, all fail closed" \
  || no "managed-tree calls" "got [$(tr '\n' ';' <"$WORK/calls")], want [$(printf '%s' "$want" | tr '\n' ';')]"
loops_at=$(grep -n '^for managed_dir in ' "$ENTRYPOINT" | head -1 | cut -d: -f1)
tools_at=$(grep -n '^secure_tools_dir "\$TOOLS"$' "$ENTRYPOINT" | head -1 | cut -d: -f1)
[ -n "$loops_at" ] && [ -n "$tools_at" ] && [ "$tools_at" -lt "$loops_at" ] \
  && ok "the managed-tree loops run after \$TOOLS itself is tightened" \
  || no "managed-tree order" "loops at line ${loops_at:-none}, secure_tools_dir \$TOOLS at line ${tools_at:-none}"

R=$(mk) && for d in $MANAGED; do mkdir -p "$R/tools/$d" && chmod 0775 "$R/tools/$d"; done
run_managed "$R/tools"
loose=""
for d in $MANAGED; do
  m=$(stat -c '%a' "$R/tools/$d") && [ $((8#$m & 0022)) -eq 0 ] || loose="$loose $d"
done
[ "$FATALED" -eq 0 ] && [ -z "$loose" ] && [ "$tools_tree_was_writable" -eq 1 ] \
  && ok "an inherited group-writable managed tree is tightened in place and arms the quarantine" \
  || no "managed-tree repair" "fataled=$FATALED still loose:[$loose] armed=$tools_tree_was_writable"

R=$(mk) && for d in npm npm/bin python python/tools; do mkdir -p "$R/tools/$d" && chmod 0775 "$R/tools/$d"; done
run_managed "$R/tools"
m=$(stat -c '%a' "$R/tools/python/tools")
[ "$FATALED" -eq 0 ] && [ $((8#$m & 0022)) -eq 0 ] && [ "$tools_tree_was_writable" -eq 0 ] && [ ! -e "$R/tools/bin" ] \
  && ok "a loose npm or python tree alone is tightened without the quarantine, and the absent dirs stay absent" \
  || no "package-manager repair" "fataled=$FATALED python/tools=$m armed=$tools_tree_was_writable"

# A DANGLING symlink fails [ -e ], so only the loops' [ -L ] lets the guard see it.
R=$(mk) && mkdir -p "$R/tools/python" && ln -s /nonexistent-target "$R/tools/python/tools"
run_managed "$R/tools"
[ "$FATAL_FIRST" = 'refusing to use a symlinked tools directory; its target may be outside the /config mount' ] \
  && ok "a dangling symlink in the managed tree aborts by the symlink guard before any chmod follows it" \
  || no "managed-tree symlink" "first refusal was '$FATAL_FIRST'"
R=$(mk) && mkdir -p "$R/tools" && ln -s /nonexistent-target "$R/tools/bin"
run_managed "$R/tools"
[ "$FATAL_FIRST" = 'refusing to use a symlinked tools directory; its target may be outside the /config mount' ] \
  && ok "a dangling symlink at \$TOOLS/bin aborts by the symlink guard" \
  || no "managed bin symlink" "first refusal was '$FATAL_FIRST'"

# --- the ORDER: every parent is tightened before its child ---------------------
# Both functions check a path and then chmod it by name, so a writer of its parent
# could swap it for a symlink in between; once the parent itself has been
# tightened, only root can. /config's parent is the image's own root. $HOME and
# $TOOLS are resolved to the image's values (Dockerfile ENV HOME, the script's
# TOOLS literal); a top-level call on any other variable is a harness error,
# because this check cannot place it.
IMAGE_HOME=$(sed -n 's/^ENV HOME=//p' "$REPO_ROOT/Dockerfile")
SCRIPT_TOOLS=$(sed -n 's/^TOOLS="\(.*\)"$/\1/p' "$ENTRYPOINT")
if [ -z "$IMAGE_HOME" ] || [ -z "$SCRIPT_TOOLS" ]; then
  printf 'harness error: HOME (%s) or TOOLS (%s) could not be read\n' "$IMAGE_HOME" "$SCRIPT_TOOLS" >&2
  exit 1
fi
ORDER=$(grep -E '^(secure_tools_dir|harden_config_dir) ' "$ENTRYPOINT" \
  | awk -v home="$IMAGE_HOME" -v tools="$SCRIPT_TOOLS" '{
      p = $2; gsub(/"/, "", p)
      if (index(p, "$HOME") == 1) p = home substr(p, 6)
      else if (index(p, "$TOOLS") == 1) p = tools substr(p, 7)
      print p
    }')
if [ "$(printf '%s\n' "$ORDER" | grep -c .)" -lt 9 ] || printf '%s\n' "$ORDER" | grep -qF '$'; then
  printf 'harness error: expected at least 9 top-level tightening calls on $HOME, $TOOLS or a literal path, parsed:\n%s\n' "$ORDER" >&2
  exit 1
fi
tightened='/'
out_of_order=''
while IFS= read -r path; do
  parent=${path%/*}
  [ -n "$parent" ] || parent=/
  printf '%s\n' "$tightened" | grep -qxF -- "$parent" || out_of_order="$out_of_order $path"
  tightened="$tightened
$path"
done <<<"$ORDER"
[ -z "$out_of_order" ] \
  && ok "every directory the boot tightens comes after the call that tightened its parent" \
  || no "tightening order" "tightened before (or without) its parent:$out_of_order"

# And the warn-only side, pinned in both directions: exactly one call site passes
# owned=0, it is the loop variable, and the loop feeding it iterates exactly
# GOPATH/bin and its parent. Without the second half, "only $path_dir is
# warn-only" would stay green while the loop was widened to sweep a fail-closed
# root into it.
OWNED0=$(printf '%s\n' "$CALLS" | awk '$2 == 0 { print $1 }' | LC_ALL=C sort)
[ "$OWNED0" = '$path_dir' ] \
  && ok "exactly one warn-only call site, and it is the legacy-PATH-segment loop" \
  || no "owned=0 set drifted" "warn-only call sites are [$(printf '%s' "$OWNED0" | tr '\n' ' ')], expected only the \$path_dir loop"

grep -qF 'for path_dir in "$TOOLS/go" "$TOOLS/go/bin"; do' "$ENTRYPOINT" \
  && ok "the warn-only loop iterates exactly \$TOOLS/go and \$TOOLS/go/bin" \
  || no "warn-only loop contents" "the loop feeding the owned=0 call no longer iterates exactly GOPATH/bin and its parent"

report
