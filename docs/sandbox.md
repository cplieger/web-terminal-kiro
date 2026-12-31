# Command sandbox

This page explains what the two sandbox profiles allow and why, how a check decides whether kiro-cli gets its sandbox, and what changes for a command that runs inside it. The README section [Turning on the command sandbox](../README.md#turning-on-the-command-sandbox) has the setup steps.

## What the sandbox is

kiro-cli's `/sandbox` setting runs each command the agent starts inside [bubblewrap](https://github.com/containers/bubblewrap), whose command is `bwrap`. bubblewrap gives the command its own mount and process namespaces, and by default its own network namespace. Inside them the system is read-only, the workspace and `~/.kiro` stay writable, a fresh `/tmp` is empty, and kiro-cli hides credentials such as `~/.ssh`, `~/.config/gh` and AWS keys, plus shell histories. It also hides its own login database, `~/.local/share/kiro-cli/data.sqlite3`, and the folder of every other kiro-cli session, other tabs' included. The command's own session folder is read-only. kiro-cli also gives every command a seccomp filter of its own, which bubblewrap loads before the command starts.

kiro-cli does the sandboxing. Web Terminal for Kiro ships bubblewrap and `socat`, the profiles that let them work inside a container, and the check below.

The sandbox covers only the agent's commands. To make the whole container's own files read-only, [Read-only root](hardening.md#read-only-root) has the compose settings.

## Why Docker blocks it

The server and every tab run without the `CAP_SYS_ADMIN` capability, as root or as the user of a `user:` line. bubblewrap then needs a user namespace, which the image asks for on every `bwrap` call. That namespace gives bubblewrap the capabilities it needs over its new namespaces and nothing outside them. Docker's default profiles refuse every step:

- The default seccomp profile refuses `clone` with any namespace flag, and refuses `mount`, `umount2` and `pivot_root` without `CAP_SYS_ADMIN`. The [Docker seccomp docs](https://docs.docker.com/engine/security/seccomp/) list each one.
- The default AppArmor profile, `docker-default`, denies every mount. The [Docker AppArmor docs](https://docs.docker.com/engine/security/apparmor/) describe it.

Under those defaults bubblewrap fails with `Creating new namespace failed: Operation not permitted`.

## What the seccomp profile adds

[`sandbox/seccomp.json`](../sandbox/seccomp.json) is Docker's default profile from [moby/profiles](https://github.com/moby/profiles/blob/6fe7deb1b9fb7c0397a4593480d7d22b9ee8caef/seccomp/default.json), unchanged except for three rules placed after Docker's own `clone` rules. Each carries a `comment` field.

| Rule | Why bubblewrap needs it |
| --- | --- |
| `clone` when the namespace flags are exactly new mount, user, process and network namespaces | Every command in kiro-cli's "block all" and "common dependencies" network modes, and the check |
| `clone` when the namespace flags are exactly new mount, user and process namespaces | Every command in kiro-cli's "allow all" network mode, which keeps the container's network |
| `mount`, `umount2`, `pivot_root` | Building the command's view of the file system inside its own mount namespace, then switching to it |

The `mount`, `umount2` and `pivot_root` rules do not check their arguments. The AppArmor profile below is what limits them to the mounts bubblewrap makes, so the seccomp profile is never used without it, and the sandbox needs a host with AppArmor.

The `clone` rules match the namespace flags exactly, so a process cannot also create new IPC, host name or cgroup namespaces. `unshare`, `setns` and `clone3` stay refused, and so do the newer mount calls `mount_setattr`, `open_tree`, `move_mount`, `fsopen`, `fsmount` and `fspick`, because bubblewrap does not use them here. On s390 and s390x the added `clone` rules do not apply.

Loading kiro-cli's seccomp filter needs no added rule. bubblewrap loads it with `prctl`, which Docker's default profile allows.

## What the AppArmor profile adds

[`sandbox/web-terminal-kiro-sandbox`](../sandbox/web-terminal-kiro-sandbox) is Docker's `docker-default` profile, rendered from [moby/profiles](https://github.com/moby/profiles/blob/a21872828a8e5745d79e2fc1a07ee6dad8aedffa/apparmor/template.go), with its `deny mount,` replaced by the mounts bubblewrap makes:

| Rule | Why bubblewrap needs it |
| --- | --- |
| `mount options in (rslave, silent) -> /,` | Stops mounts inside the sandbox from reaching the container |
| `mount fstype=tmpfs options in (nodev, nosuid, silent) -> /**,` | The new root, `/tmp`, `/run`, `/dev` and the empty `/proc` |
| `mount fstype=devpts options in (noexec, nosuid, silent) -> /**,` | `/dev/pts` inside the new `/dev` |
| `mount options in (bind, rbind, silent) -> /**,` | The read-only system, the writable workspace and `~/.kiro`, and the device files |
| `mount options in (rprivate, silent) -> /**,` | Detaching the old root without sending events back to the container |
| `remount /**,` | Making the system read-only and adding `nosuid` and `nodev`. It cannot loosen a mount inherited from the container, as [mount_namespaces(7)](https://man7.org/linux/man-pages/man7/mount_namespaces.7.html) describes |
| `pivot_root,` | Switching to the new root |
| `deny mount fstype=proc,` | Refuses a fresh `/proc` without logging it. Docker hides parts of `/proc`, so a fresh one cannot mount there anyway |

The profile keeps Docker's `abi <abi/3.0>`, so it loads on hosts with AppArmor 3.0 or later.

With both profiles, any process in the container can create its own user namespace and mount file systems inside it, which Docker's defaults refuse. Docker reads the seccomp file on the machine you run `docker compose` from, so `security_opt` needs its full path there.

## The check

With **Run Kiro's commands in a sandbox** turned on in the [settings](configuration.md#kiro), the server checks the sandbox when you turn it on, at each start and again each hour. A new tab waits for the first answer. While the sandbox is unavailable it checks each minute, and an available one counts as gone when two checks in a row fail. The log has a line each time the answer changes. A new tab goes by the last answer. A tab that is open keeps what it got, so close it and open another one after a change. AppArmor applies a replaced profile or a changed mode to the running container at once, so the next check sees it. After you removed the profile and loaded it again, restart the container, because AppArmor confines only what starts after that. If the profile was removed, Docker refuses to start the container until you load the profile again. Docker stores the seccomp file's content in the container's configuration when it creates the container, so a changed seccomp file needs the container recreated, for example with `docker compose up -d --force-recreate`.

1. It reads the container's AppArmor confinement from `/proc/self/attr/apparmor/current`, or `/proc/self/attr/current` on kernels older than 5.8. Unless it names the `web-terminal-kiro-sandbox` profile in enforce mode, the sandbox is unavailable and no command runs. Docker ignores `apparmor=web-terminal-kiro-sandbox` on a host without AppArmor, and the seccomp profile's `mount` rules are then limited by nothing.
2. It runs kiro-cli's own bubblewrap probe, which asks for a fresh `/proc`. The image adds a PID namespace to every `bwrap` call, as kiro-cli's commands already have, so the probe tests the same `/proc` mount those commands need.
3. It runs `/bin/true` with the seccomp, namespace and mount arguments kiro-cli uses for a command in "block all" mode. Like kiro-cli, it asks for a fresh `/proc` if the probe worked and an empty one if it did not. In place of kiro-cli's filter it hands bubblewrap one that allows every call, so a host where bubblewrap cannot load a seccomp filter fails here instead of failing every command later.
4. If that command ran, the sandbox is available. If it failed or took more than 5 seconds, the sandbox is unavailable, the first time at once and later when the next try fails too.

The image keeps bubblewrap off `PATH`. With the setting on, the server puts a folder holding only a `bwrap` first on each tab's `PATH`, so kiro-cli finds that one before any other. When the check passed, that `bwrap` is bubblewrap. When it failed, that `bwrap` refuses every command, and kiro-cli reports its sandbox as unavailable.

kiro-cli then says the system `bwrap` could not be loaded and suggests reinstalling it. In this image that message means that the sandbox could not run when the tab was opened, and the server log says why. This matters because kiro-cli reports its sandbox as on when its `bwrap` fails in most other ways, so a sandbox that cannot start would look on. That is [kirodotdev/Kiro#11941](https://github.com/kirodotdev/Kiro/issues/11941).

`/healthz` carries the result in its `sandbox` field, on both 200 and 503 answers. It never decides whether the instance is healthy.

| `sandbox` | Meaning |
| --- | --- |
| `off` | The setting is off. No check ran. |
| `available` | A sandboxed command ran. The log shows `kiro-cli sandbox available`. |
| `unavailable` | The container is not under the `web-terminal-kiro-sandbox` profile in enforce mode, or the sandboxed command failed. The log warns `kiro-cli sandbox unavailable` with the confinement it found or bubblewrap's own error. |

With the setting off, tabs keep their `PATH` as it is. The server then warns at start when a `bwrap` is on its `PATH`, for example one installed through the tools list, because kiro-cli would find that one and could report a sandbox that cannot run. A `bwrap` installed after the start is not checked. With the setting on, tabs never find such a `bwrap`, even one installed later.

## Inside the sandbox

- Commands run as the container's user inside their own user namespace, which maps only that user. A workspace file owned by another host user shows as owned by `nobody`, and the command can change it only through its group or other write permission.
- Under a `user:` line, the passwd entry the container gives its user through nss_wrapper ([Running without root](hardening.md#running-without-root)) does not reach sandboxed commands, because kiro-cli clears their environment and gives them an empty `/tmp`. `ssh`, and `git` or `gh` over SSH, fail there with `No user exists for uid`.
- `/proc` inside the sandbox is empty, because Docker's hidden `/proc` paths stop a fresh one from mounting. Tools that read `/proc`, such as `ps`, see nothing.
- In "block all" mode the command has its own network with only a loopback device. In "common dependencies" mode kiro-cli runs a local proxy with an allowlist, through `socat` and a socket under `/run/user/<uid>`, which the server creates for its own user ID when the sandbox is available. In "allow all" mode the command uses the container's network.
- The profiles work with `security_opt: ["no-new-privileges"]` and with `cap_add: [SYS_ADMIN]`. With `SYS_ADMIN` granted, the processes that keep it, the container's init and `docker exec` shells, can also make the mounts above in the container itself, which `docker-default` would refuse.
