#!/bin/bash
# Prepares persistent user/tool state, closes the folder with the sign-ins, prepares
# per-session containment, exports the Renovate-pinned kiro-cli version
# and digests, and execs the server.
# Does NOT install kiro-cli: the server does (toolbelt's pin, main.go) after the
# listener binds, so a slow first-boot download answers 503. It is fetched at
# runtime because the image does not redistribute proprietary AWS Content.

set -u

# The token of a terminal this container was started from is not ours to pass on: no
# helper below, and not the server, may inherit it. The engine mints each tab's own.
unset OSC7577_TOKEN

# Must NOT resolve this script's own commands through /config/tools/bin: it
# leads PATH and lives on the persistent mount, so a planted binary there would
# be the oracle every directory check below trusts.
# WT_SESSION_PATH keeps the capture idempotent across the setpriv re-exec below:
# a plain SESSION_PATH="$PATH" would capture the already-narrowed value on the
# second pass and hand the server a PATH with no /config-resident tool dirs.
# Restored for the exec'd server at the bottom, then unset; not an operator knob.
# Pinned by tests/shell/session_path_test.sh.
SESSION_PATH="${WT_SESSION_PATH:-$PATH}"
export WT_SESSION_PATH="$SESSION_PATH"
PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

TOOLS="/config/tools"

# Log a fatal boot error, then throttle the restart:unless-stopped crash loop
# before failing. $2 carries any extra structured fields, already formatted.
fatal() {
  printf 'level=error msg="%s" %scomponent=entrypoint\n' "$1" "${2:+$2 }" >&2
  sleep 10
  exit 1
}

# Makes a value this script did not author safe inside a quoted logfmt
# field: an attacker-chosen filename off the /config bind mount could
# otherwise close the field early and append forged logfmt keys. Bounds the
# raw length first ($2, default 200) before doubling backslashes, so
# truncation cannot split a `\\` pair and leave an escaping trailing
# backslash.
logfmt_value() {
  local raw=$1 safe
  safe=${raw:0:${2:-200}}
  safe=${safe//\\/\\\\}
  safe=${safe//[![:print:]]/?}
  safe=${safe//\"/\'}
  printf '%s' "$safe"
}

# Gives the running uid a passwd entry homed at $HOME when it has none: OpenSSH
# resolves ~/.ssh through getpwuid(), never $HOME. /etc/passwd may be read-only,
# so nss_wrapper (https://cwrap.org/nss_wrapper.html) serves private copies via
# LD_PRELOAD to every dynamically linked descendant that keeps the environment
# (kiro-cli's sandbox clears it). ld.so ignores LD_PRELOAD in setuid programs
# (ld.so(8)), so only this uid's view changes. An earlier start's copies are
# removed first, since a writable root keeps /tmp across restarts. Warns and
# exports nothing when it cannot: the terminal still serves.
provide_passwd_entry() {
  local uid=$1 gid=$2 home=$3 tmp=${4:-${TMPDIR:-/tmp}} passwd=${5:-/etc/passwd} group=${6:-/etc/group}
  local dir reason=''
  if NSS_HOME=$home awk -F: -v uid="$uid" '$3 == uid && $6 == ENVIRON["NSS_HOME"] { found = 1 } END { exit !found }' "$passwd"; then
    return 0
  fi
  case "$home" in
    *:* | *$'\n'*) reason='HOME holds a character a passwd field cannot carry' ;;
  esac
  if [ -z "$reason" ]; then
    find "$tmp" -maxdepth 1 -name 'nss_wrapper.*' -type d -user "$uid" -exec rm -rf -- {} + 2>/dev/null
  fi
  if [ -z "$reason" ] && ! dir=$(mktemp -d "$tmp/nss_wrapper.XXXXXX" 2>/dev/null); then
    reason="cannot create a private directory under $tmp"
  fi
  if [ -z "$reason" ] && {
    ! NSS_HOME=$home awk -F: -v OFS=: -v uid="$uid" -v gid="$gid" '
      $3 == uid { $6 = ENVIRON["NSS_HOME"]; seen = 1 }
      { print }
      END { if (!seen) print "kiro", "x", uid, gid, "", ENVIRON["NSS_HOME"], "/bin/bash" }' "$passwd" >"$dir/passwd" \
      || ! awk -F: -v OFS=: -v gid="$gid" '
        $3 == gid { seen = 1 }
        { print }
        END { if (!seen) print "kiro", "x", gid, "" }' "$group" >"$dir/group"
  }; then
    rm -rf "$dir"
    reason="cannot write the passwd and group copies under $dir"
  fi
  if [ -n "$reason" ]; then
    printf 'level=warn msg="cannot give this uid a passwd entry, so git and gh over ssh fail with '\''No user exists for uid'\''" uid=%s gid=%s reason="%s" component=entrypoint\n' \
      "$uid" "$gid" "$(logfmt_value "${reason//$'\n'/ }")" >&2
    return 0
  fi
  export NSS_WRAPPER_PASSWD="$dir/passwd" NSS_WRAPPER_GROUP="$dir/group"
  export LD_PRELOAD="libnss_wrapper.so${LD_PRELOAD:+:$LD_PRELOAD}"
  printf 'level=info msg="serving a passwd entry homed at HOME for this uid through nss_wrapper" uid=%s gid=%s home="%s" passwd="%s" component=entrypoint\n' \
    "$uid" "$gid" "$(logfmt_value "$home")" "$dir/passwd" >&2
}

# Remounts the container's own cgroup tree rw so the server can put each tab's
# kiro-cli process tree in its own cgroup, then drops the capability that made
# the remount possible before running anything else. Marker-based session
# reaping already closes kiro-cli's setsid() leak; containment adds per-session
# peak stats and a kill domain a scrubbed-environment descendant cannot escape.
# Docker mounts /sys/fs/cgroup read-only, so the remount needs CAP_SYS_ADMIN and
# runs only in a deployment that grants it (the public compose grants none).
# WARN, never fatal: without containment the server still serves terminals.
enable_session_containment() {
  # cg_root is a parameter so a unit test can hand it a temp dir instead of the
  # host's real /sys/fs/cgroup.
  local cg_root=${1:-/sys/fs/cgroup} mount_err
  if ! mount_err=$(mount -o remount,rw "$cg_root" 2>&1); then
    # Carry mount's own error into the warn: it is the only discriminator between
    # "add the capability" and "this host cannot do this at all". Sanitized
    # through the shared logfmt_value; the newline flatten is a presentation
    # choice, done before the call so the RAW value is bounded first.
    mount_err=$(logfmt_value "${mount_err//$'\n'/ }")
    printf 'level=warn msg="cannot remount /sys/fs/cgroup rw; per-session containment cannot engage, so per-session peak memory and task counts will not be reported. Closed-tab process trees are still reaped without it" error="%s" hint="OPTIONAL, and only for a container running as root (a non-root uid cannot use the capability): add cap_add: [SYS_ADMIN] to the compose service to enable containment; the server and every terminal session drop the capability immediately after this remount. The grant is not fully transient: the container init at PID 1 keeps it for the container lifetime (inert -- it executes nothing; reaching its capability set needs code execution as root INSIDE the container, which is what this terminal already hands to anyone who can reach the port), docker exec processes receive it, and the widened seccomp profile persists. Not granted by default, because marker-based session reaping in the engine closes the process leak without it" component=entrypoint\n' "$mount_err" >&2
    return 1
  fi
  # Report ONLY what the remount proved, never that containment is available:
  # the server can still fail containment setup afterwards (EBUSY), and it logs
  # the real verdict at startup either way.
  # Do NOT vacate the cgroup root here: cgroup v2 forbids enabling a controller
  # on a cgroup still holding processes, NewContainment.vacateRoot already moves
  # every pid into its "wt-server" leaf, and an entrypoint-created leaf would make
  # verifyOwnRoot refuse the whole root for holding a child not prefixed "wt-".
  printf 'level=info msg="cgroup tree remounted rw, which is the only step here that needs privilege; whether per-session process containment engages is decided and logged by the server at startup" component=entrypoint\n' >&2
  return 0
}

# One remount, then drop the capability that allowed it, as early as possible:
# the server installs packages from the network and runs every PTY session, so
# it must not hold the broadest capability for one mount call. The marker is an
# env var so "$@" reaches the server untouched; the pre-flight below decides what
# a drop that cannot be made means.
# Must stay below enable_session_containment's definition: bash resolves the
# function at call time, and `|| true` would swallow "command not found".
if [ "${CONTAINMENT_CAPS_DROPPED:-}" != "1" ]; then
  enable_session_containment || true
  export CONTAINMENT_CAPS_DROPPED=1
  # PRE-FLIGHT the drop before committing: this is an `exec`, so a setpriv
  # that fails here ends the container rather than degrading it. Two known
  # failure causes on an image this one does not control -- setpriv absent
  # from a hand-built variant, and dropping from the BOUNDING set needing
  # CAP_SETPCAP, which a reduced-capability or non-root container lacks
  # ("setpriv: apply bounding set: Operation not permitted").
  if setpriv --bounding-set=-sys_admin --inh-caps=-sys_admin -- true 2>/dev/null; then
    exec setpriv --bounding-set=-sys_admin --inh-caps=-sys_admin -- "$0" "$@"
  fi
  # The drop is impossible here. If the capability is not actually HELD (the
  # public compose example), this is the ordinary degraded path: warn and
  # continue with containment off. If it IS held but undroppable, continuing
  # would run the server and every terminal with CAP_SYS_ADMIN for the
  # container's life -- a security regression this whole re-exec exists to
  # avoid, so it is one of the two cases "Failure posture" reserves fatal for.
  if [ "$((0x$(awk '$1 == "CapEff:" { print $2 }' /proc/self/status) & (1 << 21)))" -ne 0 ]; then
    fatal "CAP_SYS_ADMIN is held and cannot be dropped; refusing to run the server and terminal sessions with it" \
      'hint="setpriv could not drop the bounding set (needs CAP_SETPCAP). Remove cap_add: [SYS_ADMIN] from the compose service to run without containment."'
  fi
  printf 'level=warn msg="CAP_SYS_ADMIN not held and containment unavailable; continuing without it" component=entrypoint\n' >&2
fi

# Creates ONE level of a persistent directory and proves it is a real directory,
# not a symlink, before anything is written or deleted beneath it: `mkdir -p`
# follows a symlink at any component, so callers walk the chain parent to child
# and set modes after the walk (close_home_dirs).
make_config_dir() {
  local dir=$1
  if [ -L "$dir" ]; then
    fatal 'refusing to use a symlinked config path; its target may be outside the /config mount' "dir=\"$dir\""
  fi
  if ! mkdir -p "$dir"; then
    fatal 'failed to create config directory (is /config mounted and writable by this uid?)' "dir=\"$dir\" uid=$EUID"
  fi
  if [ ! -d "$dir" ]; then
    fatal 'config path is not a directory' "dir=\"$dir\""
  fi
}

# Keeps the folders with sign-ins and keys for this container's user alone: ssh keys,
# mcp.json tokens and credential stores live on the /config bind mount. A disk with
# permissions of its own can refuse or ignore it, and who may use the disk is its
# owner's decision, so the start goes on and the server says who can reach them.
close_home_dirs() {
  chmod -h 700 "$1" "$1/.local" "$1/.kiro" "$1/.kiro/settings" "$1/.ssh" 2>/dev/null
  return 0
}

# Proves each folder writable: mkdir -p succeeds on one that exists, read-only or
# another user's too. Ends the start with the folder's name instead of exec'ing a
# server that cannot install kiro-cli, sign in or keep a setting.
require_writable() {
  local dir probe
  for dir in "$@"; do
    if ! probe=$(mktemp "$dir/.write-probe.XXXXXX") || ! rm -f "$probe"; then
      fatal 'this uid cannot write to a folder the terminal needs (a read-only bind mount, or a host folder another uid owns?)' "dir=\"$dir\" uid=$EUID gid=$(id -g)"
    fi
  done
}

# Reports an install root the container cannot execute from: the manager stages
# and execs the pinned archive inside this directory, so a noexec mount fails the
# install with errors that never name the cause. Probed here rather than read from
# /proc/mounts, since a submount or security module decides execve on its own.
# Warn, never fatal: readiness already reports the install as unavailable.
warn_if_tools_noexec() {
  local dir=$1 probe out
  # Unwritable is the write probe's verdict, not this one's: warning here would
  # misattribute that failure to execution. mktemp's own stderr is dropped for the
  # same reason -- it is an unstructured line naming a temp path, arriving after the
  # fatal that owns the condition.
  probe=$(mktemp "$dir/.exec-probe.XXXXXX" 2>/dev/null) || return 0
  # The interpreter's own message carries the errno that separates a noexec mount
  # from a mangled binary, so it rides the structured line instead of stderr.
  # A share that keeps its own modes refuses chmod and may run the file all the same.
  if ! out=$({ printf '#!/bin/sh\nexit 0\n' >"$probe" && { chmod 700 "$probe" 2>/dev/null || :; } && timeout -k 2 10 "$probe"; } 2>&1); then
    printf 'level=warn msg="the tools tree cannot execute a file this script just created; if the error below is a permission error, the kiro-cli install fails the same way and names a staged path rather than the cause" dir="%s" error="%s" hint="the filesystem under this path is most likely mounted noexec; mount /config from a filesystem that permits execution" component=entrypoint\n' \
      "$dir" "$(logfmt_value "$out")" >&2
  fi
  if ! rm -f "$probe"; then
    printf 'level=warn msg="failed to remove the boot-time exec probe; it keeps occupying the /config volume" path="%s" component=entrypoint\n' "$probe" >&2
  fi
}

# --- kiro-cli dispatcher sweep ---------------------------------------------------
# A volume can hold kiro-cli dispatchers in $HOME/.local/bin, which is on PATH: an
# unpinned binary reachable by bare name (an installer resolving its prefix via
# getpwuid ignores HOME). $TOOLS/bin and $TOOLS/kiro-cli-bin belong to the tools
# engine and the install manager, so this never touches them. rm -rf, because
# `rm -f` fails on a directory; the return is always 0, because every session
# leads PATH with the active version's own directory.
sweep_legacy_dispatchers() {
  local dir=${1:-}
  # Never expand to /kiro-cli* on an unset/empty argument.
  [ -n "$dir" ] || return 0
  if [ -L "$dir" ] || [ ! -d "$dir" ]; then
    printf 'level=warn msg="legacy kiro-cli residue dir is a symlink or not a directory; refusing to sweep through it" dir="%s" component=entrypoint\n' "$(logfmt_value "$dir")" >&2
    return 0
  fi
  # find follows no link, the folder itself included.
  if ! find "$dir" -mindepth 1 -maxdepth 1 -name 'kiro-cli*' -exec rm -rf {} +; then
    printf 'level=warn msg="failed to remove legacy kiro-cli residue" dir="%s" component=entrypoint\n' "$dir" >&2
  fi
  return 0
}

# --- tool-metadata notice --------------------------------------------------------
# toolbelt's metadata files (tools.json, tools-state.json,
# tool-catalog.cached.json) live in $TOOLS. Copies at the /config root are never
# read, and the engine treats such a volume as fresh: enabled tools come back as
# disabled templates while their binaries still resolve on PATH. Say so at every
# boot until the operator deletes them; move, delete or create nothing.
warn_legacy_tool_metadata() {
  local from=$1 to=$2 name found=""
  for name in tools.json tools-state.json tool-catalog.cached.json; do
    if [ -e "$from/$name" ] || [ -L "$from/$name" ]; then
      found="${found:+$found }$name"
    fi
  done
  [ -n "$found" ] || return 0
  printf 'level=warn msg="tool metadata found at its OLD location and IGNORED: it now lives beside the tools tree it describes, so the engine seeded a fresh manifest -- previously enabled tools are back to disabled templates, and tools added by name are not in it at all. Their binaries still resolve on PATH, but the engine no longer records, updates or uninstalls them. Re-apply your selections in the new manifest, then delete the old files to silence this" files="%s" old="%s" new="%s" component=entrypoint\n' \
    "$found" "$from" "$to/tools.json" >&2
  return 0
}

# kiro-cli is pinned via Renovate against the public install manifest at
# https://desktop-release.q.us-east-1.amazonaws.com/index.json, with auto-update
# disabled so what runs matches the image tag. KIRO_CLI_SHA256 (x86_64) and
# KIRO_CLI_SHA256_ARM64 (aarch64) are the per-arch headless-zip digests, enforced at
# install; cplieger/.github's kiro-cli packageRule groups all three literals into one
# PR so neither arch's gate lands stale. They stay shell literals for Renovate's custom
# datasource; exported below for the server's install manager (main.go's
# kiroInstallConfig).

# COUPLING (re-verify on every bump): the per-tab status dots come from kiro-cli's
# OSC 7501 reports alone, a pending ask included; a bump that drops the reports, or
# reports an ask after an error as error again (kirodotdev/Kiro#11987), silently
# changes the dots. Also re-verify `kiro-cli settings app.disableAutoupdates true`
# succeeds: it gates publication of a staged install AND readiness on a boot that
# installs nothing, so a renamed key or subcommand makes every container report
# kiro-cli unavailable.
# renovate: datasource=custom.kiro-cli depName=kiro-cli
KIRO_CLI_VERSION="3.14.0"
KIRO_CLI_SHA256="71ff4460f103fc482eb5e4a44906e8355b95b3ce6594f26e62f1c93744360c40"
# The `# kiro-cli <version>` trailer is Renovate's version anchor for this
# arch's digest lookup — do not hand-edit or drop it.
# renovate: datasource=custom.kiro-cli-arm64 depName=kiro-cli-arm64
KIRO_CLI_SHA256_ARM64="e13f4ccd2465034688186ef92f06ff12779227a557e1cd18a8229f3d75f34d4b" # kiro-cli 3.14.0
# The Node.js bundled with the pinned kiro-cli that KIRO_CLI_HIGH_THROUGHPUT's
# flags were measured on. The image smoke test fails when the pin bundles another
# one: re-measure the flags on it, then update this literal. At runtime a tab whose
# Node.js differs starts without the flags (enginetuning.go).
KIRO_CLI_NODE_VALIDATED="22.23.4"

export KIRO_CLI_VERSION KIRO_CLI_SHA256 KIRO_CLI_SHA256_ARM64 KIRO_CLI_NODE_VALIDATED
KIRO_CLI_TOOLS_DIR="$TOOLS"
export KIRO_CLI_TOOLS_DIR

# $HOME (/config/home) roots every credential-bearing tree, and
# `mkdir -p "$HOME/.ssh"` would silently FOLLOW a symlinked $HOME outside the
# /config mount. Check the boundary before any child path is created.
if [ -L "$HOME" ]; then
  fatal 'refusing to use a symlinked HOME; its target may be outside the /config mount' "home=\"$HOME\""
fi
# Asserted on the RESOLVED path (-m, so a not-yet-created HOME still
# resolves), which accepts a HOME that lexically sits outside /config but
# RESOLVES inside it (an ancestor symlinked INTO the mount) -- everything the
# walk below creates through such a HOME still lands under /config. The -L
# test above stays: it enforces the stricter, separate policy that $HOME's
# own final component must not itself be a link.
home_real=$(realpath -m "$HOME" 2>/dev/null) || home_real=""
case "$home_real" in
  /config/?*) ;;
  *) fatal 'HOME does not resolve beneath the /config mount' "home=\"$HOME\" resolved=\"${home_real:-unknown}\"" ;;
esac

provide_passwd_entry "$EUID" "$(id -g)" "$HOME"

# Creates every persistent directory parent-to-child, proving each component
# is a real directory before its child is created: a single `mkdir -p` would
# follow a symlink planted at any component, and the sweep below deletes in
# $HOME/.local/bin.
printf 'level=info msg="preparing persistent directories" dir="%s" component=entrypoint\n' /config >&2
make_config_dir /config
make_config_dir "$TOOLS"
# The install manager's own link dir, ahead of $TOOLS/bin on PATH.
make_config_dir "$TOOLS/kiro-cli-bin"
# The version-addressed install root the manager writes into, created and
# validated HERE rather than by the manager's own MkdirAll, which cannot see
# a symlink planted on an inherited volume.
#
# A SIBLING of $TOOLS/opt, never a child: $TOOLS/opt's per-tool prune deletes
# every version directory not just installed, so a manifest entry literally
# named `kiro-cli` there could delete the active install and its retained
# predecessor.
make_config_dir "$TOOLS/kiro-cli-versions"
make_config_dir "$HOME/.local"
make_config_dir "$HOME/.local/bin"
make_config_dir "$HOME/.ssh"
make_config_dir "$HOME/.kiro"
# kiro-cli persists cli.json / mcp.json / permissions.yaml here.
make_config_dir "$HOME/.kiro/settings"

require_writable "$TOOLS"
# In this order: closing the home folders gives their owner back a write right a
# folder has lost.
close_home_dirs "$HOME"
require_writable "$HOME" "$HOME/.kiro/settings"

# Writable is not executable, and the install needs both (see the function).
warn_if_tools_noexec "$TOOLS/kiro-cli-versions"

# Best-effort: drop the write and exec probes orphaned by a hard container kill
# (the ordinary path removes each one where it is created), and nothing else: files,
# with mktemp's six characters. One left in the home folder stays. `rm -f` on an
# unmatched glob is already a silent no-op returning 0, so a non-zero status here
# is a REAL failure -- an immutable attribute, EPERM, a submount.
if ! rm -f "$TOOLS"/.write-probe.?????? "$TOOLS"/kiro-cli-versions/.exec-probe.??????; then
  printf 'level=warn msg="failed to remove orphaned boot-time temp artifacts; they keep occupying the /config volume" dir="%s" component=entrypoint\n' "$TOOLS" >&2
fi

# Reports tool metadata left at the /config root, which nothing reads; placed
# after the walk proved $TOOLS is a real directory.
warn_legacy_tool_metadata /config "$TOOLS"

sweep_legacy_dispatchers "$HOME/.local/bin"

# Repair an interrupted dpkg transaction before the listener binds (the tools
# engine cannot repair a database it does not own). The audit OUTPUT gates too:
# `dpkg --audit` exits 0 while reporting unconfigured packages, and a healthy
# tree prints nothing.
dpkg_audit_rc=0
dpkg_audit_out=$(timeout --signal=TERM --kill-after=30s 300s dpkg --audit 2>/dev/null) || dpkg_audit_rc=$?
dpkg_audit_summary=$(printf '%s' "${dpkg_audit_out:0:400}" | tr '\n' ' ')
if [ "$dpkg_audit_rc" -ne 0 ] || [ -n "$dpkg_audit_out" ] \
  || [ -n "$(ls -A /var/lib/dpkg/updates 2>/dev/null)" ]; then
  printf 'level=warn msg="dpkg is in an interrupted state (an install was killed mid-transaction); reconfiguring" audit_rc=%d audit="%s" component=entrypoint\n' \
    "$dpkg_audit_rc" "$(logfmt_value "$dpkg_audit_summary" 400)" >&2
  dpkg_fix_rc=0
  timeout --signal=TERM --kill-after=30s 300s dpkg --configure -a || dpkg_fix_rc=$?
  if [ "$dpkg_fix_rc" -ne 0 ]; then
    printf 'level=warn msg="dpkg --configure -a failed; apt installs will keep failing until the container is recreated" rc=%d component=entrypoint\n' "$dpkg_fix_rc" >&2
  fi
fi

# Hands the image's PATH back so the server and its PTY sessions keep
# /config/tools/kiro-cli-bin and /config/tools/bin first. Each PTY session additionally gets the ACTIVE
# kiro-cli version directory prepended by the server.
#
# The carry variable is dropped here rather than inherited: it exists only to
# survive the setpriv re-exec above, and nothing past this point re-execs
# this script.
PATH="$SESSION_PATH"
export PATH
unset WT_SESSION_PATH
# Same reason and lifetime as the PATH carry above: the setpriv re-exec
# marker, meaningful only until that exec has happened.
unset CONTAINMENT_CAPS_DROPPED
printf 'level=info msg="entrypoint complete; starting the web server" component=entrypoint\n' >&2
exec /app/web-terminal-kiro
