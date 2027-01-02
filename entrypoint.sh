#!/bin/bash
# Prepares persistent user/tool state, closes the folder with the sign-ins, prepares
# per-session containment, exports the Renovate-pinned kiro-cli version
# and digests, and execs the server.
# Does NOT install kiro-cli: the server does (toolbelt's pin, internal/kiro) after the
# listener binds, so a slow first-boot download answers 503. It is fetched at
# runtime because the image does not redistribute proprietary AWS Content.

set -u

# The token of a terminal this container was started from is not ours to pass on: no
# helper below, and not the server, may inherit it. The engine mints each tab's own.
unset OSC7577_TOKEN

# The server's own commands need nothing of what follows.
case "${1:-}" in
  health | admin | store | version) exec /app/senechal-kiro "$@" ;;
esac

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

# say LEVEL NAME DETAIL [FIELD VALUE]... writes one line of the log in JSON, as the
# server writes its own at first.
say() {
  local line
  line="{\"time\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\",\"level\":\"$1\",\"msg\":\"$2\",\"component\":\"entrypoint\",\"detail\":\"$(json_text "$3" 2000)\""
  shift 3
  while [ "$#" -ge 2 ]; do
    line+=",\"$1\":\"$(json_text "$2")\""
    shift 2
  done
  printf '%s}\n' "$line" >&2
}

# Makes a value this script did not author safe inside a string of JSON: a file name
# off the /config mount that somebody else chose could otherwise close the string and
# add fields. Bounds the raw length first ($2, default 400), so that no escape is cut
# in two.
json_text() {
  local safe=${1:0:${2:-400}}
  safe=${safe//\\/\\\\}
  safe=${safe//\"/\\\"}
  printf '%s' "${safe//[![:print:]]/ }"
}

# fatal DETAIL [FIELD VALUE]... ends the start at once: Docker makes the pause before
# each new start longer, and begins anew once one has run for ten seconds.
fatal() {
  say ERROR app.start.failed "$1" stage entrypoint "${@:2}"
  exit 1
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
    say WARN entrypoint.passwd.not_served "This uid gets no passwd entry, so git and gh over ssh fail with 'No user exists for uid'." \
      uid "$uid" gid "$gid" reason "$reason"
    return 0
  fi
  export NSS_WRAPPER_PASSWD="$dir/passwd" NSS_WRAPPER_GROUP="$dir/group"
  export LD_PRELOAD="libnss_wrapper.so${LD_PRELOAD:+:$LD_PRELOAD}"
  say INFO entrypoint.passwd.served "This uid has a passwd entry homed at HOME now, through nss_wrapper." \
    uid "$uid" gid "$gid" home "$home" passwd "$dir/passwd"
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
    # mount's own error is the only thing that tells "add the capability" from "this
    # host cannot do this at all".
    say WARN entrypoint.cgroup.not_mounted "/sys/fs/cgroup stays read-only, so tabs get no cgroup of their own, and their memory and task counts are not reported. The processes of a closed tab end all the same." \
      error "$mount_err" hint "OPTIONAL, and only for a container running as root (a non-root uid cannot use the capability): add cap_add: [SYS_ADMIN] to the compose service to enable containment; the server and every terminal session drop the capability immediately after this remount. The grant is not fully transient: the container init at PID 1 keeps it for the container lifetime (inert -- it executes nothing; reaching its capability set needs code execution as root INSIDE the container, which is what this terminal already hands to anyone who can reach the port), docker exec processes receive it, and the widened seccomp profile persists. Not granted by default, because marker-based session reaping in the engine closes the process leak without it"
    return 1
  fi
  # Report ONLY what the remount proved, never that containment is available:
  # the server can still fail containment setup afterwards (EBUSY), and it logs
  # the real verdict at startup either way.
  # Do NOT vacate the cgroup root here: cgroup v2 forbids enabling a controller
  # on a cgroup still holding processes, NewContainment.vacateRoot already moves
  # every pid into its "wt-server" leaf, and an entrypoint-created leaf would make
  # verifyOwnRoot refuse the whole root for holding a child not prefixed "wt-".
  say INFO entrypoint.cgroup.mounted "The cgroup tree is writable, the only step here that needs a privilege. Whether each tab gets a cgroup of its own is the server's to say."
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
    fatal "CAP_SYS_ADMIN is held and cannot be dropped, so neither the server nor a tab is started with it." \
      hint "setpriv could not drop the bounding set, which needs CAP_SETPCAP. Take cap_add: [SYS_ADMIN] out of the compose file to run without cgroups for the tabs."
  fi
  say WARN entrypoint.cgroup.not_used "CAP_SYS_ADMIN is not held, so tabs get no cgroup of their own. Everything else works."
fi

# Creates ONE level of a persistent directory and proves it is a real directory,
# not a symlink, before anything is written or deleted beneath it: `mkdir -p`
# follows a symlink at any component, so callers walk the chain parent to child
# and set modes after the walk (close_home_dirs).
make_config_dir() {
  local dir=$1
  if [ -L "$dir" ]; then
    fatal 'This path is a link, and what it leads to can lie outside the /config mount.' dir "$dir"
  fi
  if ! mkdir -p "$dir"; then
    fatal 'This folder cannot be made. Is /config mounted, and may this uid write there?' dir "$dir" uid "$EUID"
  fi
  if [ ! -d "$dir" ]; then
    fatal 'This path is no folder.' dir "$dir"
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
      fatal 'This uid cannot write to a folder that the terminal needs. Is it mounted read-only, or does another uid own it on the host?' dir "$dir" uid "$EUID" gid "$(id -g)"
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
    say WARN entrypoint.tools.not_executable "A test program in the folder of the tools did not run, and kiro-cli and the tools are started from there." \
      dir "$dir" error "$out" hint "On a permission error the file system is mounted noexec, or a share gives its files no right to run. Use a disk or a mount that allows both."
  fi
  if ! rm -f "$probe"; then
    say WARN entrypoint.probe.not_removed "The test program stays where it is and takes room there." path "$probe"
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
    say WARN entrypoint.old_kiro.skipped "This path is a link or no folder, so old copies of kiro-cli behind it stay." dir "$dir"
    return 0
  fi
  # find follows no link, the folder itself included.
  if ! find "$dir" -mindepth 1 -maxdepth 1 -name 'kiro-cli*' -exec rm -rf {} +; then
    say WARN entrypoint.old_kiro.not_removed "An old copy of kiro-cli stays in this folder." dir "$dir"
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
  say WARN entrypoint.tool_lists.not_read "These lists of tools lie at their old place, where nothing reads them, so the tools you had turned on are off. Turn them on again in the new list, then delete the old files." \
    files "$found" old "$from" new "$to/tools.json"
  return 0
}

# kiro-cli is pinned via Renovate against the public install manifest at
# https://desktop-release.q.us-east-1.amazonaws.com/index.json, with auto-update
# disabled so what runs matches the image tag. KIRO_CLI_SHA256 (x86_64) and
# KIRO_CLI_SHA256_ARM64 (aarch64) are the per-arch headless-zip digests, enforced at
# install; escarcelle/ci's kiro-cli packageRule groups all three literals into one
# PR so neither arch's gate lands stale. They stay shell literals for Renovate's custom
# datasource; exported below for the server's install manager (internal/kiro/install.go).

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
export KIRO_CLI_VERSION KIRO_CLI_SHA256 KIRO_CLI_SHA256_ARM64
KIRO_CLI_TOOLS_DIR="$TOOLS"
export KIRO_CLI_TOOLS_DIR

# $HOME (/config/home) roots every credential-bearing tree, and
# `mkdir -p "$HOME/.ssh"` would silently FOLLOW a symlinked $HOME outside the
# /config mount. Check the boundary before any child path is created.
if [ -L "$HOME" ]; then
  fatal 'HOME is a link, and what it leads to can lie outside the /config mount.' home "$HOME"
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
  *) fatal 'HOME leads out of the /config mount.' home "$HOME" resolved "${home_real:-unknown}" ;;
esac

provide_passwd_entry "$EUID" "$(id -g)" "$HOME"

# Creates every persistent directory parent-to-child, proving each component
# is a real directory before its child is created: a single `mkdir -p` would
# follow a symlink planted at any component, and the sweep below deletes in
# $HOME/.local/bin.
say INFO entrypoint.folders.preparing "The folders below /config are made and checked." dir /config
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
if [ "$dpkg_audit_rc" -ne 0 ] || [ -n "$dpkg_audit_out" ] \
  || [ -n "$(ls -A /var/lib/dpkg/updates 2>/dev/null)" ]; then
  say WARN entrypoint.packages.interrupted "An install of a Debian package was cut off. It is finished now." \
    audit_rc "$dpkg_audit_rc" audit "$dpkg_audit_out"
  dpkg_fix_rc=0
  timeout --signal=TERM --kill-after=30s 300s dpkg --configure -a || dpkg_fix_rc=$?
  if [ "$dpkg_fix_rc" -ne 0 ]; then
    say WARN entrypoint.packages.not_repaired "Debian packages cannot be installed until the container is made anew." rc "$dpkg_fix_rc"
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
say INFO entrypoint.server.starting "Everything is prepared, and the server starts."
exec /app/senechal-kiro
