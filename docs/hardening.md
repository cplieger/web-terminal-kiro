# Security

This page is for readers who open Web Terminal for Kiro to more than their own machine, or who want to know what it protects, how to run it without root or with a read-only root, and what the image contains.

## What a sign-in gives

Whoever is signed in has a shell in the container, as root unless the service has a `user:` line. They read and write your files under `/workspace`, and can read kiro-cli's sign-in, your SSH keys and your git config under `/config/home`. Treat it like SSH.

- There is one person, the owner. The first one to set the server up becomes it.
- A stranger who finds a new server before you do is asked for a code that only a command on the server prints. At home, by the server's number, the page asks for none. It does ask when it finds a backup or the key of an older server.
- A second factor is on from the start. Wrong passwords and codes are limited, for each address and for all together.
- For changes that matter, such as a new way to sign in or bringing a backup back, the page asks for your sign-in again.
- The security log under **Account and security** says who signed in, from which device, and what they changed about it.

A page of another website cannot use your browser to reach the server. It answers only by its number in your network, by `localhost` and by the names you gave it, and it takes a write or a terminal connection from its own page alone.

kiro-cli can also run the agent's commands in a sandbox that makes the system read-only and hides SSH keys and tokens from them. [Command sandbox](sandbox.md) covers what it needs and what it allows.

## From the internet

A VPN such as WireGuard or Tailscale is the better way to a shell on your server. If you open it to the internet all the same:

- Put a [reverse proxy](configuration.md#behind-a-reverse-proxy) in front of it, and publish neither `9849` nor `9850`.
- Use a passkey, which a copied sign-in page cannot steal.

## What a tab can do to the server

A tab runs as the same user as the server, so a program in it can read `/data`, where the account and the keys lie. That goes for Kiro too. Whoever may type into a tab can do all that the owner can, so give the right **Run commands** to no key that should do less.

A program in a tab cannot make itself the first owner: it is always asked for the code. It needs an [API key](configuration.md#api-keys) to call the server.

## Folders other accounts can reach

The `/config` folder on the host holds your sign-ins and keys, and the programs this container runs. An account on the host that can read `config/home` can use your sign-ins, and one that can write to `config` can replace kiro-cli or a tool, which then runs as the container's user, root by default. At start, the container closes `config/home` to everybody but its own user, where the disk allows it.

A disk with permissions of its own, such as a network share, may not allow it. The terminal starts all the same, because who may use your disk is your decision. It says so in the log at start: `another account can reach the folder with your sign-ins and keys`, or `another account can write to this directory` for the folder with the programs. While the first holds, `/healthz` carries `"home": "shared"`, as it was at the last start. To end it, give the folder to the user the container runs as and to nobody else, mount an SMB share with `dir_mode=0700,file_mode=0700`, or keep `/config` on a disk of its own. The files need the right to run, because kiro-cli and the tools are started from there.

Closing the folder does not undo what such an account has already put there. If you do not trust it, stop the container and rename `config/tools`. Then create `config/tools` again, copy your old `tools.json` into it after reading it, and read the shell start files in `config/home` too. At the next start the container downloads kiro-cli and the tools of that list again. Programs you had put there yourself, such as with `go install`, are still in the renamed folder.

## Pasted images

Storing a pasted image needs the right **Run commands**, since a tab can write files anyway. The server names each file itself, writes only to `/uploads`, and refuses one larger than 256 MiB.

## Lines stored in the browser

The browser keeps up to 200 lines of each tab, and about 1 MB in all, in this site's `localStorage`. A phone that has thrown the page away then shows them at once and asks the server only for what is new.

- They can be read in that browser profile without the server.
- They go when you close the tab, when you sign out, when your sign-in ends, and after seven days in any case.
- Nothing is sent anywhere. The server neither gets nor reads these copies.

On a shared or borrowed device, use a private window and close it when you finish. The text size you choose is kept in the same place, as a number.

## Saved tabs

The server keeps the open tabs in its store in `/data`, so it can bring them back after a restart: each tab's place, its name, and which conversation its kiro-cli holds. It keeps nothing of what stood in a tab. A backup has them too.

kiro-cli reports which conversation it holds over the [Program Resume Protocol](https://www.superlogical.com/rex/docs/build/program-resume), with a command that would go on with it. **The server never runs a reported command.** It takes only the id of the conversation from it and starts its own `kiro-cli chat --resume-id`. So a program that has got hold of a tab's token can at most choose which of your conversations that tab opens after a restart. The protocol asks a terminal that runs as root to do this only when its user has agreed. For the same reason there is no such question here.

Each tab's kiro-cli gets a report token of its own in `OSC7577_TOKEN`. The sign-in before the chat does not get it, and with [Faster start for many tabs](configuration.md#faster-start-for-many-tabs) neither do the commands that Kiro runs.

A tab whose record nobody can read comes back in its place with a new chat. The unreadable list is kept beside the new one, and the log says so.

## Running without root

The image runs as root by default, so the files the container writes belong to root on the host. A `user:` line runs the server and every tab as that user instead:

```yaml
services:
  web-terminal-kiro:
    image: ghcr.io/cplieger/web-terminal-kiro:v6
    user: "1000:1000"
```

Before the next start, give that user the four host folders, for example with `sudo chown -R 1000:1000 /opt/appdata/web-terminal-kiro`. If the folders belonged to an account other than root that you do not trust as the new user, look first at what it left there, such as the shell start files under `config/home`, which then run as the new user. When the user cannot write a folder, the container exits at start, and the log names the folder and the user ID.

Under another user, these things change:

- SSH finds your keys as it does under root. OpenSSH looks up `~/.ssh` in the system's user list, which in the image names root only. At start, the container gives the running user an entry named `kiro` with the home folder `/config/home`, served by [nss_wrapper](https://cwrap.org/nss_wrapper.html). The entry lives in a private folder under `/tmp`, and dynamically linked programs started from a tab read it, so `getent passwd`, `ssh`, and `git` and `gh` over SSH all see it. Commands run in kiro-cli's [command sandbox](sandbox.md#inside-the-sandbox) do not, because kiro-cli clears their environment and gives them an empty `/tmp`. The log confirms it with `serving a passwd entry homed at HOME for this uid through nss_wrapper`. A user that the image already lists keeps its entry, with the home folder changed to `/config/home`.
- Debian packages from the tools list do not install, because apt needs root. Each `apt:` entry fails at once. The log says `toolbelt: apt packages are unavailable` once at start, with `apt packages need the container to run as root` in `reason`. Tools from the catalog install as before.
- kiro-cli's warning about running as root does not appear, since kiro-cli no longer runs as root. [Configuration](configuration.md#where-settings-live) describes that warning.
- The start log warns `cannot remount /sys/fs/cgroup rw`, as it does under root. The server then reports no per-tab memory or process counts, and it still cleans up the processes a closed tab leaves behind. `cap_add` cannot change this for a user other than root.

## Read-only root

Web Terminal for Kiro runs with `read_only: true` as long as `tools.json` lists no `apt:` entry, as root or with a `user:` line from [Running without root](#running-without-root). Nothing inside the container can then change the image's own files. It needs one `tmpfs` beside the four folders, which is a folder kept in memory that is emptied when the container stops. Add these lines to the service:

```yaml
    read_only: true
    cap_drop: [ALL]
    security_opt:
      - "no-new-privileges:true"
    tmpfs:
      - /tmp:exec,mode=1777,size=256m
```

`/tmp` holds whatever the programs in your tabs write there. With a `user:` line it also holds that user's entry in the user list. Docker mounts a `tmpfs` with `noexec` by default, so the line adds `exec`. `/uploads` has to stay a mount, because the image's own is on the read-only root. A program in a tab that writes anywhere else, such as `/var/tmp`, gets `Read-only file system`.

`cap_drop` and `no-new-privileges` work without `read_only` too. With `cap_drop: [ALL]` a tab that runs as root cannot read files of other users, so leave it out when your projects belong to several.

An `apt:` entry from [Tools](tools.md#os-packages) does not install on a read-only root. apt and dpkg write to four places. The package lists go to `/var/lib/apt/lists`, the downloads to `/var/cache/apt`, the package database to `/var/lib/dpkg`, and the package's own files under `/usr`. A `tmpfs` covers the first two only.

The package database must describe the programs already in the image, so a `tmpfs` over it would hide that record, and a mounted copy breaks as soon as dpkg fails to write `/usr`. `/usr` holds the image's own programs, so no `tmpfs` or mount can stand in for it. Leave out `read_only: true` when `tools.json` lists an `apt:` entry.

When an `apt:` entry fails this way, the container stays `healthy`, and the sign at the top of the page says that a tool is missing. The log names the step that failed.

The [command sandbox](sandbox.md) is separate from this setting. It makes the system read-only for the agent's commands only, inside their own namespaces. These lines were checked without the sandbox profiles.

## What lies in the data folder

| Folder | What it holds |
| --- | --- |
| `sqlite-live/` | The account, the settings with their history, and the open tabs |
| `backups/` | The backups, as one file for each |
| `keys/` | The key that locks the secrets in the settings. A backup does not hold it |
| `tls/` | The key and the certificate the server made for itself |
| `tls-public/` | The certificate for your devices to trust. It is no secret |
| `admin/` | Where the commands of `web-terminal-kiro admin` reach the server |

Keep a copy of `keys/key` somewhere else. Without it a backup still comes back, but you type each secret again.

## What the image contains

| Component | Source |
| --- | --- |
| Debian, slim variant | The base image, pinned by digest. Each build takes the current security updates |
| The server | Built from this repository, with the page in it |
| kiro-cli | Not in the image, for licensing reasons. Downloaded at the first start and checked against a pinned digest |
| [toolbelt](https://github.com/cplieger/toolbelt), [tool-catalog](https://github.com/cplieger/tool-catalog) | Install kiro-cli and the tools of your list |
| bubblewrap, socat | For kiro-cli's [command sandbox](sandbox.md). Tabs find bubblewrap only once the server's check has passed |
| git, jq, curl, SSH and other basic tools | For Kiro and for whoever works in a tab |
| [tini](https://github.com/krallin/tini) | The container's first process, which collects what a tab leaves behind |
| Monaspace Neon NF, [Web Terminal Glyphs](https://github.com/cplieger/web-terminal-glyphs) | Served to the page |

The page is built from packages whose contents a lock file names, and no script of a package runs at the build. Every other download at the build is checked against a recorded digest. The image carries the license text of everything in it under `/usr/share/licenses/`.
