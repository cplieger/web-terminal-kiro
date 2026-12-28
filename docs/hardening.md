# Security

This page is for anyone opening Web Terminal for Kiro beyond their own machine. It covers what an exposed terminal gives away, how to put it behind a reverse proxy, how to run it without root or with a read-only root, and what the image contains.

## What a tab can reach

A browser tab is an interactive shell, running as root unless the service has a `user:` line. It reads and writes your files under `/workspace`, and it can read kiro-cli's stored sign-in plus the SSH keys and git config under `/config/home`. Anyone who can reach the port can use it, and Web Terminal for Kiro has no login of its own. Everyone who opens it shares one kiro-cli sign-in and one set of files. Before you expose it beyond your own machine, do at least one of these, and ideally both:

- Put it behind a reverse proxy that asks for a login, such as Caddy forward-auth, oauth2-proxy or Authentik.
- Keep the published port on loopback or a private network.

The server logs a warning at startup when it listens on an address beyond loopback, and another when `ALLOWED_HOSTS` is unset, since it then refuses every browser.

kiro-cli can also run the agent's commands in a sandbox that makes the system read-only and hides SSH keys and tokens from them. [Command sandbox](sandbox.md) covers what it needs and what it allows.

## DNS rebinding and ALLOWED_HOSTS

Neither step above stops DNS rebinding. A malicious web page open in your own browser can point its own hostname at `127.0.0.1`, or at your LAN address, and drive even a terminal that listens on loopback only. The request then comes from your own machine, and its `Origin` matches the address it was sent to.

Set [`ALLOWED_HOSTS`](configuration.md#allowed_hosts) to the exact names you open the terminal at. The host list is the check that refuses a rebound request, and the origin check admits a write by its matching `Origin` only on a name the list holds. With the list unset the server refuses every host except over the container's own loopback.

## Folders other accounts can reach

The `/config` folder on the host holds your sign-ins and keys, and the programs this container runs. An account on the host that can read `config/home` can use your sign-ins, and one that can write to `config` can replace kiro-cli or a tool, which then runs as the container's user, root by default. At start, the container closes `config/home` to everybody but its own user, where the disk allows it.

A disk with permissions of its own, such as a network share, may not allow it. The terminal starts all the same, because who may use your disk is your decision. It says so in the log at start: `another account can reach the folder with your sign-ins and keys`, or `another account can write to this directory` for the folder with the programs. While the first holds, `/healthz` carries `"home": "shared"`, as it was at the last start. To end it, give the folder to the user the container runs as and to nobody else, mount an SMB share with `dir_mode=0700,file_mode=0700`, or keep `/config` on a disk of its own. The files need the right to run, because kiro-cli and the tools are started from there.

Closing the folder does not undo what such an account has already put there. If you do not trust it, stop the container and rename `config/tools`. Then create `config/tools` again, copy your old `tools.json` into it after reading it, and read the shell start files in `config/home` too. At the next start the container downloads kiro-cli and the tools of that list again. Programs you had put there yourself, such as with `go install`, are still in the renamed folder.

## Behind a reverse proxy

Terminate TLS at the proxy and require a login there: HTTP Basic auth at minimum, or forward auth with Authentik, oauth2-proxy or Caddy forward-auth for single sign-on. [Running an app behind a reverse proxy](https://github.com/cplieger/docs/blob/main/docs/reverse-proxy.md) has complete Caddy, nginx, Traefik and Nginx Proxy Manager setups for the WebSocket and the headers. Its examples add no login, so add one as below.

The login protects nothing while the port can be reached without the proxy. Make the proxy the only way in:

- With the proxy on the Docker host, publish the port on loopback only, `"127.0.0.1:9848:9848"` under `ports:` in compose.yaml, and point the proxy at `127.0.0.1:9848`.
- With the proxy in a container, put both containers on one Docker network, remove the `ports:` entry, and point the proxy at `web-terminal-kiro:9848`.

This Caddy site asks for a password and passes WebSocket connections through on its own:

```caddyfile
webterm.example.com {
	basic_auth {
		# Your user name, then the output of: caddy hash-password
		alice <password hash>
	}
	reverse_proxy web-terminal-kiro:9848
}
```

Put `webterm.example.com` in `ALLOWED_HOSTS`. The terminal has no login of its own, so whoever reaches its port gets past the proxy's. Where the proxy runs decides how you close the port:

- **In a container on the same Docker network:** delete the `ports:` lines. The example above fits this case.
- **On the Docker host:** publish the port as `127.0.0.1:9848:9848`, and write `reverse_proxy 127.0.0.1:9848`.
- **On another machine:** let a firewall admit only that machine to the port, and write the Docker host's address. Docker's published ports pass by some host firewalls, such as ufw, so check from a third machine that the port does not answer.

Never run the proxy in this container's network namespace. The tools API admits every process in that namespace, as [From inside a session](tools.md#from-inside-a-session) explains.

Set [`TRUSTED_PROXIES`](configuration.md#trusted_proxies) to the proxy's address or its network, as [Telling the app about the proxy](https://github.com/cplieger/docs/blob/main/docs/reverse-proxy.md#telling-the-app-about-the-proxy) explains.

### The session id in the proxy log

A terminal's WebSocket address carries the session id as a query parameter, `/ws?session=<id>`, and that id works like a key. Anyone who can reach the port and send it attaches to that live session. Sessions have no idle timeout, so the id stays valid until the tab is closed or the container restarts. This server never logs it.

A proxy usually logs the full request address by default, such as Caddy's `uri` field or nginx's `$request`. Drop or redact the query string for `/ws` in the proxy's access log before you ship that log anywhere.

## Pasted images

The page posts a pasted image to `/api/uploads`. That address passes the same host check and cross-origin check as the terminal, and it has no login either. It grants nothing a tab does not already have, since a tab is a shell with the same access. The server writes only to `/uploads`, under a name that must match the `pasted-<date>T<time>` pattern, and refuses a request larger than 256 MiB.

## Stored scrollback

Each tab's newest 200 lines are kept in your browser's `localStorage`. A phone that discarded the page then asks the server only for what it missed, instead of pulling every tab's history again. Terminal output is not always something you want on disk, so here is what that keeps:

- The lines can be read from that browser without reaching this server, and they outlive the tab. An entry is deleted when you close its terminal, and otherwise after seven days.
- Nothing is sent anywhere. The server neither receives nor reads these copies.
- Lines from a previous run of the container are cleared, so a restart never leaves the last run's history on screen.
- On a shared or borrowed device, use a private window and close every private tab when you finish. The browser decides whether a private window's storage is unavailable or only temporary.

No setting turns this off.

## Saved tabs

The server keeps the open tabs in `/config/tabs.json` so it can bring them back after a restart. The file has mode 0600. It holds each tab's position, its pinned name, its address name and its resume record, plus the split layout. The resume record is the command and working folder kiro-cli reported for the tab's conversation. The server reads from it only the session id and whether the conversation runs in the cloud, and builds its own command from them. It holds no terminal session id, so the file grants no access to a terminal.

The file also names the user ID the server ran as when it saved the records. A record is resumed only by a server running as that same user, with equal real and effective user IDs, from a file that user owns and that no other account can read or write. Otherwise each tab comes back with its name and place in the layout and a fresh chat, and the log says `tabs.json is not private to this user` when the file is the cause. The server then rewrites the file at start with mode 0600 and without those records, so changing the file's mode or owner afterwards does not bring them back. When that rewrite fails, the file is moved aside as below. When it can be neither rewritten nor moved, the tabs still come back, the file is left as it was, and nothing is saved until you move or delete it by hand and restart the server: closing a tab then answers 503, and a tab restored from the file returns at the next start while one opened since does not. So after you change the `user:` line from [Running without root](#running-without-root), the next start opens fresh chats in the saved tabs.

The image runs as root by default, and it accepts and restores these records with no setting to turn them on. The [Program Resume Protocol](https://www.superlogical.com/rex/docs/build/program-resume) asks a terminal that runs as root not to do that without the user's opt-in. Its reason is that a program with fewer rights than root that kept a tab's token could report a command, and the terminal would later run that command as root. This server never runs a reported command. It reads from a record only a kiro-cli session id, which must be a UUID as kiro-cli's own ids are, and whether the conversation runs in the cloud. It then starts its own `kiro-cli chat --resume-id <session id>` in `WORK_DIR`. So a program that kept the token can at most choose which of this user's kiro-cli conversations a tab reopens after a restart. An opt-in setting would guard against nothing more, so there is none.

Each tab's kiro-cli gets its own report token in `OSC7577_TOKEN`. The sign-in check and the device sign-in that run before the chat do not get it. Nor does kiro-cli's agent engine when [`KIRO_CLI_HIGH_THROUGHPUT`](configuration.md#kiro_cli_high_throughput) starts it, so no command the agent runs gets it from there. Nothing the server starts outside a tab gets one. When the container or the server is started from a terminal that set `OSC7577_TOKEN`, that value is dropped at start.

A damaged or unreadable file is logged and moved to `/config/tabs.json.unreadable`, and the next save writes a fresh one. When that name is taken by an earlier copy, the file goes to the first free `tabs.json.unreadable.1`, `.2` and on, and the log names it; no earlier copy is overwritten. On a filesystem that cannot rename without replacing (Linux `renameat2` with `RENAME_NOREPLACE`, which overlayfs, ext4, xfs, btrfs and tmpfs support, while NFS and a FUSE filesystem without rename flags do not), the file is left in place and logged. Every start then fails the same move, so nothing is saved until you move or delete the file by hand and restart the server. A record the server would not resume is never read, so a damaged one costs no tab. A file saved by a newer version is moved aside the same way, so renaming it back after you upgrade again restores it. A symlink in place of the file is refused on read and on write, logged, and moved aside. The link is moved, never its target.

## Running without root

The image runs as root by default, so the files the container writes to `/config`, `/workspace` and `/uploads` belong to root on the host. A `user:` line runs the server and every tab as that user instead:

```yaml
services:
  web-terminal-kiro:
    image: ghcr.io/cplieger/web-terminal-kiro:v5
    user: "1000:1000"
```

Before the next start, give that user the three host folders, for example with `sudo chown -R 1000:1000 /opt/appdata/web-terminal-kiro/config /opt/appdata/web-terminal-kiro/workspace /opt/appdata/web-terminal-kiro/uploads`. If the folders belonged to an account other than root that you do not trust as the new user, delete `config/tabs.json` before the `chown`. That account could have written the new user's ID into the file, and once the file belongs to the new user the server would resume the conversations it names. The same caution applies to everything else that account left in the folders, such as the shell startup files under `config/home`, which then run as the new user. When the user cannot write a folder, the container exits at start, and the log names the folder and the user ID.

Under another user, these things change:

- SSH finds your keys as it does under root. OpenSSH looks up `~/.ssh` in the system's user list, which in the image names root only. At start, the container gives the running user an entry named `kiro` with the home folder `/config/home`, served by [nss_wrapper](https://cwrap.org/nss_wrapper.html). The entry lives in a private folder under `/tmp`, and dynamically linked programs started from a tab read it, so `getent passwd`, `ssh`, and `git` and `gh` over SSH all see it. Commands run in kiro-cli's [command sandbox](sandbox.md#inside-the-sandbox) do not, because kiro-cli clears their environment and gives them an empty `/tmp`. The log confirms it with `serving a passwd entry homed at HOME for this uid through nss_wrapper`. A user that the image already lists keeps its entry, with the home folder changed to `/config/home`.
- Debian packages from the tools list do not install, because apt needs root. Each `apt:` entry fails at once. The log says `toolbelt: apt packages are unavailable` once at start, with `apt packages need the container to run as root` in `reason`, and the failed install in `GET localhost:9848/api/tools/jobs` ends with the same words. Tools from the catalog install as before.
- kiro-cli's warning about running as root does not appear, since kiro-cli no longer runs as root. [Configuration](configuration.md#where-settings-live) describes that warning.
- The start log warns `cannot remount /sys/fs/cgroup rw`, as it does under root. The server then reports no per-tab memory or process counts, and it still cleans up the processes a closed tab leaves behind. `cap_add` cannot change this for a user other than root.

## Read-only root

Web Terminal for Kiro runs with `read_only: true` as long as `tools.json` lists no `apt:` entry, as root or with a `user:` line from [Running without root](#running-without-root). `read_only: true` stops anything inside the container from changing the image's own files. The image then needs one `tmpfs` beside the three folders the example already mounts. A `tmpfs` is a folder kept in memory that is emptied when the container stops. Add `read_only: true` and the `tmpfs:` line to the service:

```yaml
services:
  web-terminal-kiro:
    image: ghcr.io/cplieger/web-terminal-kiro:v5
    read_only: true
    tmpfs:
      - /tmp:exec,mode=1777,size=256m
    volumes:
      - "/opt/appdata/web-terminal-kiro/config:/config"
      - "/opt/appdata/web-terminal-kiro/workspace:/workspace"
      - "/opt/appdata/web-terminal-kiro/uploads:/uploads"
```

Each folder holds this:

- `/tmp` holds whatever the programs in your tabs write there. With a `user:` line it also holds that user's entry in the user list, which `mode=1777` lets the user write. The server itself writes nothing there, so the 256 MB are room for those programs. Docker mounts a `tmpfs` with `noexec` by default, so the line adds `exec`, the only setting this profile was checked with.
- `/config` holds the kiro-cli sign-in and install, the tools the tools engine installs, your settings and the saved tabs.
- `/workspace` holds your repositories.
- `/uploads` holds the images you paste. Under `read_only: true` it must stay a mount, because the image's own `/uploads` is on the read-only root.

Each `tmpfs` counts against the container's memory limit. A program in a tab that writes anywhere else, such as `/var/tmp`, gets `Read-only file system`.

An `apt:` entry from [Tools](tools.md#os-packages) does not install on a read-only root. apt and dpkg write to four places. The package lists go to `/var/lib/apt/lists`, the downloads to `/var/cache/apt`, the package database to `/var/lib/dpkg`, and the package's own files under `/usr`. A `tmpfs` covers the first two only.

The package database must describe the programs already in the image, so a `tmpfs` over it would hide that record, and a mounted copy breaks as soon as dpkg fails to write `/usr`. `/usr` holds the image's own programs, so no `tmpfs` or mount can stand in for it. Leave out `read_only: true` when `tools.json` lists an `apt:` entry.

When an `apt:` entry fails this way, the Docker healthcheck still shows `healthy`, and `/healthz` answers `"tools":"degraded"`. The engine does not check for a read-only root ahead, so apt-get runs and fails. The log line `toolbelt: job failed` carries `job`, `kind` and `reason`, whose `operation`, `exit_status` and `class` name the failed step and how it ended, without apt-get's output. The failed install in `GET localhost:9848/api/tools/jobs` ends with apt-get's own error, which names `Read-only file system`. With a `user:` line, the install fails before apt-get runs, with the reason from [Running without root](#running-without-root) instead.

The [command sandbox](sandbox.md) is separate from this setting. It makes the system read-only for the agent's commands only, inside their own namespaces. This profile was checked without the sandbox profiles.

## What the image contains

| Dependency | Source |
| --- | --- |
| Debian trixie-slim | Base image, pinned by digest. `apt-get upgrade` runs at build time. |
| `kiro-cli` | Downloaded at first start and checked against a pinned digest, never baked into the image, for licensing reasons. |
| `web-terminal-engine`, `@cplieger/web-terminal-ui` | The terminal engine and the browser page. |
| `@cplieger/ui` | The page's toasts, screen-reader announcements and split view divider, with the stylesheet, fonts and icons they use. Its link gate decides which terminal links open: web links only, a `//host` destination opened as `https:`, refused when it holds user info, a control or bidi character, or a backslash. |
| Monaspace Neon NF | The terminal's web font, fetched at build time and checked against a digest per face. |
| `web-terminal-glyphs` | The overlay font for box drawing, blocks, shades, braille and mosaics, digest-checked at build time. Its cell sizes gate the build against the served CSS. |
| `toolbelt`, `tool-catalog` | The tools engine and the catalog it installs from. |
| `toolbelt/pin` | The installer that downloads, verifies and activates the pinned kiro-cli. |
| `httpserver`, `envx`, `slogx`, `filesafe` | HTTP handling, settings, logging and safe file writes. |
| `bubblewrap` | kiro-cli's command sandbox, kept off `PATH` until the server's startup check has run a sandboxed command. See [Command sandbox](sandbox.md). |
| `socat` | The local network proxy kiro-cli runs inside the sandbox in its "common dependencies" mode. |

Every version is pinned, and every download at build time is checked against a recorded sha256. Updates arrive as automated pull requests and ship in a new image build.
