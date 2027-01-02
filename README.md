# Sénéchal for Kiro

***sénéchal*** /se.ne.ʃal/ *n. m. The officer who ran a medieval lord's household and gave justice in his name.*

[![Image Size](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/escarcelle/senechal-kiro/badges/size.json)](https://github.com/escarcelle/senechal-kiro/pkgs/container/senechal-kiro) [![Platforms](https://img.shields.io/badge/platforms-amd64%20%7C%20arm64-blue)](https://github.com/escarcelle/senechal-kiro/pkgs/container/senechal-kiro) [![base: Debian](https://img.shields.io/badge/base-Debian-A81D33?logo=debian)](https://github.com/escarcelle/senechal-kiro/blob/dev/Dockerfile) [![Mutation](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/escarcelle/senechal-kiro/badges/mutation.json)](https://github.com/escarcelle/senechal-kiro/issues?q=is%3Aissue+%22Changes+that+no+test+notices%22) [![SBOM](https://img.shields.io/badge/SBOM-SPDX-1D4ED8)](https://github.com/escarcelle/senechal-kiro/releases)

> This README may describe changes that are not released yet. For the newest stable release, follow the [README on the `main` branch](https://github.com/escarcelle/senechal-kiro/blob/main/README.md).

<!-- hub-overview BEGIN -->
Sénéchal for Kiro is the Kiro CLI (`kiro-cli`) in a web terminal, on phone, tablet and computer. It runs on a server you host and shows kiro-cli's own terminal screen in your browser, with no chat layer on top. Until January 2027 it was called Web Terminal for Kiro.

![Sénéchal for Kiro running a kiro-cli chat that has fixed a bug and rerun the tests in a small Go project, with three more sessions open in the tab bar](docs/images/header.png)

## What it does

Work with the Kiro agent from any device and pick up each session where you left off.

- Gives each tab its own kiro-cli session, with a split view and a page address you can bookmark.
- Works on a phone, with on-screen keys for Tab, Esc, the arrows, Enter and Ctrl.
- Keeps each session running when you close the browser, your phone sleeps or the network drops.
- Marks each tab as working, done, failed or waiting for your answer.
- Installs the tools you list at each start, language servers included.
- Asks who you are, with an authenticator app or a passkey.

## Who it is for

Sénéchal for Kiro is for kiro-cli users who want it on every device, with nothing to install there. You need a Kiro account and a Docker host.

Consider [ttyd](https://github.com/tsl0922/ttyd) if you want a command-line tool that shares any program over the web. Consider [marotte](https://github.com/cplieger/marotte), by the same author, if you want Kiro with a chat, a file editor and git in the browser.

Sénéchal for Kiro is free software under the MPL-2.0 license.
<!-- hub-overview END -->

## Quick start

The image is on GitHub Container Registry, for `amd64` and `arm64`. This is the [`compose.yaml`](compose.yaml) in this repository.

```yaml
services:
  senechal-kiro:
    image: ghcr.io/escarcelle/senechal-kiro:dev
    container_name: senechal-kiro
    restart: unless-stopped

    ports:
      - "9848:9848"  # HTTPS. The first start makes the account that everybody after you has to sign in to.

    volumes:
      # The account, the settings, the open tabs and their backups. Without it the server does not start.
      - "/opt/appdata/senechal-kiro/data:/data"
      # kiro-cli with its sign-in, and the installed tools. The disk must allow running programs.
      - "/opt/appdata/senechal-kiro/config:/config"
      # Your repositories. Each new tab starts in this folder.
      - "/opt/appdata/senechal-kiro/workspace:/workspace"
      # Images you paste into a tab. Optional. Without it, they are lost when the container is recreated.
      - "/opt/appdata/senechal-kiro/uploads:/uploads"
```

1. Save the file as `compose.yaml`, and run `docker compose up -d` in the same folder.
2. Open `https://<server address>:9848` from another device on your network, such as `https://192.0.2.5:9848`. Your browser warns about the certificate, because the server has made it itself. Go on past the warning.
3. Make your account, with a password and an authenticator app or a passkey. From outside your network, the page asks for a code first, which `docker exec senechal-kiro senechal-kiro admin setup-token` prints.
4. In the first tab, choose how you sign in to Kiro: with a Builder ID, Google, GitHub or your organization. kiro-cli then prints an address and a one-time code. Open the address on any device, and enter the code. The chat then starts in that tab.

Until the download of kiro-cli has finished, a new tab says that the server is installing it. Run `docker ps`. You should see `healthy` once it is done.

If you come from version 5, follow [From version 5 to 6](docs/upgrade.md).

Each image pins one version of kiro-cli, which the server downloads and checks against a recorded digest. Installing kiro-cli means you accept the [AWS Customer Agreement](https://kiro.dev/license/).

The image runs as root, which Debian packages from the tools list need, so its files on the host belong to root. [Running without root](docs/hardening.md#running-without-root) shows how to change that. Tabs come back after a restart, each with its conversation, as [How it works](docs/how-it-works.md#tabs-after-a-restart) explains.

## Adding tools and language servers

The image ships `git` and basic utilities. Every other tool is listed in `/config/tools/tools.json` and installed at each start. The first start writes four disabled entries, for the Go, TypeScript, Python and Rust language servers. Set an entry's `"disabled"` to `false` and restart to install it. Add any of the about 900 tools in the [tool catalog](https://github.com/cplieger/tool-catalog) by name, or a Debian package. kiro-cli finds the language servers after you run `/code init` once in a workspace. [Tools](docs/tools.md) has the file format and the in-container commands.

## Adding MCP servers

kiro-cli reads MCP servers from `/config/home/.kiro/settings/mcp.json`, which stays on the volume. Edit that file, or run `docker exec -it senechal-kiro kiro-cli mcp add --scope global <name> ...`. Use `--scope global`, because the default scope applies only under `/workspace`. kiro-cli reads the file when a session starts, so open a new tab afterwards.

## Turning on the command sandbox

kiro-cli can run each command the agent starts in a [bubblewrap](https://github.com/containers/bubblewrap) sandbox, which keeps the system read-only, hides SSH keys and tokens, and blocks the network unless you allow it. Docker's default security profiles block bubblewrap. The sandbox needs the two profiles in this repository and a host with AppArmor, such as Debian or Ubuntu.

1. Copy [`sandbox/seccomp.json`](sandbox/seccomp.json) and [`sandbox/senechal-kiro-sandbox`](sandbox/senechal-kiro-sandbox) to `/opt/appdata/senechal-kiro/sandbox/`.
2. Run `sudo apparmor_parser -r -W /opt/appdata/senechal-kiro/sandbox/senechal-kiro-sandbox`, and copy that file to `/etc/apparmor.d/` so it loads after a reboot.
3. Add these lines to the service, and recreate the container.
4. In the settings of the page, under **Kiro**, turn on **Run Kiro's commands in a sandbox**.
5. In a new tab, run `/sandbox` and turn it on.

```yaml
    security_opt:
      - "seccomp=/opt/appdata/senechal-kiro/sandbox/seccomp.json"
      - "apparmor=senechal-kiro-sandbox"
```

When it cannot run, the sign at the top of the page says so, and the log has the reason. The sandbox stays unavailable until the container runs under the `senechal-kiro-sandbox` AppArmor profile in enforce mode. The seccomp profile alone does not limit mounts. [Command sandbox](docs/sandbox.md) explains that check and each profile rule.

## Configuration reference

Everything you can change is on the page itself, at `/settings`: where a tab starts and with which flags, the sandbox, the tools, the name of your server, who gets in and the backups. A change counts at once. [Configuration](docs/configuration.md) explains each one.

The compose file has only what the server needs before anybody can reach it.

| Mount | Description |
| --- | --- |
| `/data` | The account, the settings, the open tabs, the certificates and the backups |
| `/config` | kiro-cli with its sign-in and your conversations, the installed tools, your `~/.ssh` and git config |
| `/workspace` | Your repositories, where new tabs start |
| `/uploads` | Images you paste into a tab. Optional |

| Port | Description |
| --- | --- |
| `9848` | The web page, over HTTPS |
| `9849` | The same without encryption, for a reverse proxy you trust. It leads a browser to the HTTPS port |
| `9850` | `/healthz`, `/readyz` and `/metrics` for your monitoring |

| Variable | Description | Default |
| --- | --- | --- |
| `DATA_DIR` | The folder for the account, the settings, the certificates and the backups. | `/data` |
| `KEY_PATH` | The file with the key that locks the secrets in the settings. Put it elsewhere to keep it out of a copy of the folder. | `/data/keys/key` |
| `LISTEN_ADDR` | The HTTPS port, as `host:port`. | `:9848` |
| `PLAIN_LISTEN_ADDR` | The port without encryption. It leads a browser to the HTTPS port and serves a reverse proxy you trust. | `:9849` |
| `OPS_LISTEN_ADDR` | The port that answers `/healthz`, `/readyz` and `/metrics`. | `:9850` |
| `ADMIN_SOCKET` | Where the commands of `senechal-kiro admin` reach the server, as an absolute path. | `/data/admin/admin.sock` |

## Security

Whoever is signed in gets a shell with your files, your kiro-cli sign-in and your SSH keys. Treat it like SSH.

- There is one account, and it asks for a second factor from the start.
- A VPN is the better way to it from outside. If you open it to the internet, put a [reverse proxy](docs/configuration.md#behind-a-reverse-proxy) in front of it and use a passkey.
- Each tab's newest 200 lines stay in your browser until you sign out, and for seven days at most.

[Security](docs/hardening.md) has the rest.

## Troubleshooting

The sign at the top of the page says what is wrong, and `docker logs senechal-kiro` says more.

- **The container restarts again and again.** Read the last line of its log. Most often `/data` is not mounted.
- **A new tab says that the server is installing what the terminals need.** The first download needs internet access. When it stays that way, fix the network and restart the container.
- **The kiro-cli install fails with a permission error.** The disk behind `/config` must allow running programs.
- **No tab starts, and the page asks you to look at the settings.** Open them, look at what stands under **Kiro**, and confirm. This happens after a backup was brought back, and once after the update from version 5.
- **You cannot sign in any more.** `docker exec senechal-kiro senechal-kiro admin` lists the commands that help, such as a new password that works once.

[How it works](docs/how-it-works.md#startup-failures) explains startup failures.

## Monitoring

Sénéchal for Kiro serves Prometheus metrics at `/metrics` on port `9850`, with one figure for each thing that can be wrong. The image has a Docker healthcheck. [Monitoring and alerts](docs/monitoring.md) says what to watch.

## Documentation

- [Configuration](docs/configuration.md) explains every setting, the reverse proxy and the certificate.
- [From Web Terminal for Kiro](docs/upgrade.md) moves an installation you have.
- [Tools](docs/tools.md) covers the tool list, the catalog and the in-container commands.
- [Security](docs/hardening.md) covers what a tab can reach, another user, a read-only root and the image.
- [Command sandbox](docs/sandbox.md) explains the profiles and the check.
- [Features](docs/features.md) lists what the terminal supports on desktop and touch.
- [Monitoring and alerts](docs/monitoring.md) says how to know the terminal is up.
- [Log lines](docs/logs.md) names each line of the log.
- [Using the API](docs/api.md) is for scripts and for an agent that sets the server up. [The reference](docs/api-reference.md) lists every call.
- [How it works](docs/how-it-works.md) covers the kiro-cli install, startup failures and the projects underneath.

## Credits

Sénéchal for Kiro runs the [Kiro CLI](https://kiro.dev/cli/), and all credit for the agent goes to its makers at Kiro. Its terminal is [web-terminal-engine](https://github.com/cplieger/web-terminal-engine) and [web-terminal-ui](https://github.com/cplieger/web-terminal-ui). Its sign-in, its settings and its toasts come from [@cplieger/ui](https://github.com/cplieger/ui) and [access](https://github.com/cplieger/access), and [toolbelt](https://github.com/cplieger/toolbelt) downloads and checks kiro-cli. All five are by the same author.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

MPL-2.0. See [LICENSE](LICENSE). The image carries the license text of every bundled component under `/usr/share/licenses/`, those of the page's parts in `senechal-kiro/page/`.

The page redistributes fonts and icons under their own licenses: Monaspace Neon NF and Atkinson Hyperlegible under the SIL Open Font License 1.1, Web Terminal Glyphs under Apache-2.0, and icons drawn from Lucide and Feather under ISC and MIT.

The two profiles in `sandbox/` are modified copies of Docker's default profiles, under Apache-2.0. Third-party attributions are in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
