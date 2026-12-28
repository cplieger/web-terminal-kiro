# Tools

This page covers how Web Terminal for Kiro installs tools beyond kiro-cli, for readers who want language servers, the GitHub CLI or their own tools in every tab.

## The tool list

The image ships `git` and basic utilities, and the server installs kiro-cli itself. Every other tool is listed in `/config/tools/tools.json`, which the built-in tools engine, the [toolbelt](https://github.com/cplieger/toolbelt) library, reads at every start. Enabled entries are installed into `/config/tools/` and stay there across restarts. Disabled entries wait as templates. A tool install you remove from the list is cleaned up, except an `apt:` package, which stays installed until the container is recreated. The list has no settings page. Edit the file and restart the container, or use the commands in [From inside a session](#from-inside-a-session).

## Enable a bundled template

The first start writes the four language-server templates, all disabled. Set the ones you want to `"disabled": false` and restart:

```jsonc
{
  "version": 2,
  "tools": {
    "gopls":                      { "disabled": true },   // Go: set false to install (pulls the Go toolchain)
    "typescript-language-server": { "disabled": false },  // TypeScript LSP: enabled (pulls node)
    "pyright":                    { "disabled": true },   // Python LSP
    "rust-analyzer":              { "disabled": true }    // Rust LSP
  }
}
```

The GitHub CLI is not a template. Add it by name as `"gh": {}`.

Enabled language servers land on `PATH`, where kiro-cli's [code intelligence](https://kiro.dev/docs/cli/code-intelligence/) finds them. Run `/code init` once per workspace inside a session. `/code status` shows which servers it found.

The server asks each language server you turned on to begin work, as an editor does: once after its own start, and again when that language server was installed anew. If one cannot, the log says `an installed language server cannot serve`, and `GET localhost:9848/api/tools` inside the container gives the reason as `server_error`. The tool stays installed.

## Add more tools by name

Any name in the catalog works as an empty entry, and the engine fills in the rest:

```jsonc
"tools": {
  "ripgrep": {},                            // installed at the latest version, then auto-updated
  "shellcheck": { "pin": true },            // pinned: installed once, never auto-bumped
  "biome": { "source": "npm:@biomejs/biome" }, // a scoped npm package keeps its scope in source
  "jq-custom": {                            // full manual escape hatch
    "source": "manual",
    "version": "1.8.1",
    "install": "curl -fsSL -o ${BIN}/jq https://github.com/jqlang/jq/releases/download/jq-${VERSION}/jq-linux-${ARCH_AMD64_OR_ARM64} && chmod 755 ${BIN}/jq"
  }
}
```

These sources are supported:

- `aqua:owner/repo` binaries, checked against a checksum when upstream publishes one.
- `release:github/owner/repo` GitHub release files, and `release:gitlab/group/project` GitLab release files, subgroups included, picked by matching your architecture.
- `apt:package` Debian packages, described below.
- `npm:`, `pip:`, `cargo:` and `go:` packages.
- `manual` shell commands, with the `${VERSION}`, `${BIN}` and `${ARCH_*}` placeholders.

A tool's name, its key in the list, is one word of at most 80 letters, digits, `.`, `-`, `_`, `+` or `@`, with no `/`. Name a scoped npm package by the part after the slash, as `biome` above, and the commands below by that name.

Installed tools are linked into `/config/tools/bin`. The pinned kiro-cli has its own `/config/tools/kiro-cli-bin`, earlier on `PATH`, so a tool you name `kiro-cli` does not replace it.

## The catalog

Download addresses, checksums and dependencies come from a catalog of about 900 tools, built from the mise and aqua registries by [tool-catalog](https://github.com/cplieger/tool-catalog). A template carries no install commands, so it never goes stale. Dependencies come along on their own. Enabling `typescript-language-server` also installs `node` and the `typescript` package. That package stays at version 6.0.3, because the language server needs a file TypeScript 7 no longer ships. A project with a TypeScript of its own uses that one. The server refreshes the catalog at start and then every `TOOL_CATALOG_REFRESH`, keeping the last good copy when a refresh fails.

At start, before any refresh, the server uses the last catalog it downloaded, unless the catalog built into the image is newer, by the time each was built. A download that fails the checks a refresh makes is not used. [Configuration](configuration.md) lists the catalog settings.

## OS packages

Declare each Debian package as its own `apt:` entry:

```jsonc
"tools": {
  "gcc":       { "source": "apt:gcc" },
  "libc6-dev": { "source": "apt:libc6-dev" }
}
```

Compared with running `apt-get install` in a session, the entry is kept on the `/config` volume. Recreating the container reinstalls the package instead of losing it, and the entry reports the installed version.

An `apt:` entry needs the container to run as root with a writable root, so leave out a `user:` line and `read_only: true` while the list has one. Otherwise each entry fails at once, and `GET localhost:9848/api/tools/jobs` names the cause. [Running without root](hardening.md#running-without-root) and [Read-only root](hardening.md#read-only-root) explain why.

Use plain package names only. Each of these is refused with the reason:

- a version pin such as `pkg=1.2`, or `pkg:arch` or `pkg/release`
- a trailing `-`, which apt reads as a removal
- a name that is not in the package index
- a virtual package such as `awk`, where you name a real provider such as `mawk` instead

Removing an `apt:` entry logs a message and uninstalls nothing. Packages are shared, and the engine will not remove one it cannot prove nothing else needs.

## Install scripts of npm tools

An `npm:` tool installs without the scripts its packages bring, because such a script runs with every right of this container. When a package had one, `GET localhost:9848/api/tools` lists its name under `skipped_scripts` beside the tool. Few tools need theirs. If a tool does not work without it, such as `amp`, which downloads its program that way, allow the scripts for that one tool:

```bash
curl -s -X PATCH localhost:9848/api/tools/amp -d '{"allow_scripts": true}'   # installs it again
```

In `tools.json`, the same is `"allow_scripts": true` in the tool's entry.

## GitHub's and GitLab's request limits

Version checks and installs from GitHub releases go through GitHub's API. Without a token, GitHub allows 60 of those requests an hour for each IP address, so a long tool list can reach the limit. Set `GH_TOKEN`, described in [Configuration](configuration.md#gh_token), to raise it. Installs from GitLab releases go through GitLab's API, which has a limit of its own. The server sends GitLab no token.

When a limit stops a request, the install or update that needed it fails. Requests the server holds back without sending them fail the same way, whether a limit was reached or a request it already sent is still unanswered. The next start retries them, and so does an install from the commands below. When a job fails this way, the log warns at most once a minute for each forge and token, with the fix. An add answered `503` before any job starts logs no warning. A failed job or a `503` carries `reset_at`, a suggested time to try again, when one is known.

Inside the container, `GET localhost:9848/api/tools/jobs` shows the failed job with `error_code` set to `forge_rate_limited` and a `rate_limit` object. An add that needs the latest version answers `503` with the same code and object. The object has these fields:

- `family`: `github` or `gitlab`.
- `authenticated`: whether the client that read has a token.
- `secondary`: present and `true` for GitHub's limit on bursts of requests, rather than its hourly one.
- `reset_at`: a suggested time to try again, in Unix milliseconds, when one is known.

## When tabs open

New tabs wait for the first install pass at start, so the first tab sees every enabled tool on `PATH`. The web page and the health check stay reachable while it runs. If the pass fails, tabs open anyway, the failure is logged, and `/healthz` reports `"tools": "degraded"`.

The tools engine uses a tools folder that other accounts can write to, such as one on a network share or a NAS dataset with an app group. It then logs `another account can write to this directory, so it can replace a program this server runs`, with the account and the folder, where `ConfigDir` and `ToolsDir` both mean `/config/tools`. If that is not what you want, take the right away on the host. [Security](hardening.md#folders-other-accounts-can-reach) says what such an account can do.

The engine stays off when a folder it manages cannot be used: a file stands in its place, it is a link that leads out of `/config/tools`, or the container's user cannot read it. An `ERROR` line names the folder and the reason. Put a real folder there, or give the container's user the right to it, and restart the container. Until then tabs still open, a tool installed before works as far as its folders are intact, and `/healthz` reports `"tools": "degraded"`.

`/healthz` reports two tool fields, and neither changes the container's healthy or unhealthy state:

- `tools` is `"syncing"` during the start pass. After it, `tools` is `"ok"` when the last install succeeded and every enabled entry is installed, and `"degraded"` otherwise, so an entry that cannot install keeps it `"degraded"` whatever installs after it. A repair made inside the container turns it back to `"ok"` without a restart. An engine refused at start needs one, as above.
- `tools_missing` counts enabled entries that are not installed yet. Disabled templates never count, and an entry still installing does. The key is absent when the count is unknown, so `0` always means everything is installed.

kiro-cli's own readiness is the separate `status` and `reasons` keys.

## When tools.json is invalid

The engine refuses the whole file, never one entry, when any part of it is invalid. A JSON syntax error, an unknown source kind, or a `probe` that is a path or a name with a `/` each makes it invalid. Until you fix the file, `/healthz` reports `"tools": "degraded"`. Installed tools stay on `PATH` and keep working, and new tabs open. You do not have to restart the container.

- **Invalid when the container starts:** the engine installs, updates and removes nothing. Once the file is right, it goes on by itself within a few seconds.
- **Made invalid while the container runs:** the engine goes on, updates included, with the list it started with or last wrote itself. What you changed by hand since then does not count, a new pin included, so repair the file before you update all tools. Once the file is right, your edits count at the next command or at the next start.

An `ERROR` line with `tools.json cannot be used` names the problem in `error`, such as `tools.json: tools.jq.source: source kind must be one of aqua, release, apt, npm, pip, cargo, go or manual` for the `source` of the `jq` entry. An invalid name is reported by the rule it breaks, without the name, and a JSON syntax error by `parse:` and the place in the file.

The engine reads `tools.json` again on every command from the section below. While the file is invalid, adding, changing or removing a tool answers `400` with the code `tool_manifest_invalid` and the same message. After a start with an invalid file, the list of tools answers `500` with the code `tool_inventory_failed`, and an update fails with the message in its job.

## Let new versions wait

An update of all tools takes the newest version of each one that is not pinned. To let a new version wait some days first, put the number of days beside `tools` in `tools.json`:

```jsonc
{
  "version": 2,
  "min_release_age_days": 7,
  "tools": { "ripgrep": {} }
}
```

That gives others the time to find a broken or a poisoned release. It also holds back security fixes, so an update of one tool by its name, from the commands below, does not wait. Without the number, nothing waits.

## Go back to an earlier image

The engine keeps what it installed in `/config/tools/tools-state.json`. An earlier image refuses that file when it holds a field the earlier engine does not know, and then `/healthz` reports `"tools": "degraded"`. Before you start one, remove every `seen`, `source`, `refused`, `replaced`, `signed` and `signed_by` from the file, or delete the file, and the engine installs your tools again.

## From inside a session

The same engine answers on loopback only, so the commands work from a tab or from kiro-cli itself. They need the server to listen there, so do not name another address in [`LISTEN_ADDR`](configuration.md#listen_addr).

```bash
curl -s localhost:9848/api/tools | jq '.tools[] | {name, installed}'
curl -s -X PATCH localhost:9848/api/tools/gopls -d '{"disabled": false}'   # enable + install
curl -s -X POST  localhost:9848/api/tools -d '{"name": "ripgrep"}'         # add from the catalog
curl -s -X POST  localhost:9848/api/tools/update -d '{"names": ["ripgrep"]}'   # update now, to the newest version
```

`GET localhost:9848/api/tools/catalog` reports which catalog is loaded and where it came from. `POST localhost:9848/api/tools/catalog/refresh` refreshes it now. Both are loopback only.

These routes have no login. They admit a request made from inside the container's own network namespace to `localhost` or another loopback address, and refuse a request that carries a browser's or a proxy's headers (`Origin`, `Sec-Fetch-Site`, `Forwarded`, `X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto` or `X-Real-Ip`). So any process in that namespace can add, change and remove tools, including a `manual` tool whose install commands run as the server's user.

Docker gives each container its own namespace, and compose.yaml keeps that default. Keep it that way. Do not run Web Terminal for Kiro with `network_mode: host`, do not put it in another container's namespace with `network_mode: "container:<name>"` or `network_mode: "service:<service>"`, and do not let another service join its namespace that way. In Kubernetes, the containers of one Pod share a namespace, `hostNetwork: true` uses the host's, and `kubectl port-forward` to the Pod connects from inside it, so grant `pods/portforward` only to people who may install tools.

Do not forward a port from inside the namespace either, with socat or a sidecar for example: whoever reaches the forward reaches these routes. A caller outside the container that comes through a port Docker publishes on a bridge network, the setup compose.yaml uses, arrives from outside the namespace, so these routes refuse it.

## A warning names files outside /config/tools

The tool list and its state live in `/config/tools/`. Files at `/config/tools.json`, `/config/tools-state.json` and `/config/tool-catalog.cached.json` are ignored. While they exist, the container logs a warning at every start.

To clear the warning, declare the tools you want in `/config/tools/tools.json`, including any tool you added by name. Tools installed while those files were in use keep working on `PATH`, but the engine does not track them. To hand one back, list it in `/config/tools/tools.json` and delete its entry from `/config/tools/bin`, so the engine reinstalls and records it. Then delete the ignored files.
