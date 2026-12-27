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

Download addresses, checksums and dependencies come from a catalog of about 900 tools, built from the mise and aqua registries by [tool-catalog](https://github.com/cplieger/tool-catalog). A template carries no install commands, so it never goes stale. Dependencies come along on their own. Enabling `typescript-language-server` also installs `node` and the `typescript` package. The server refreshes the catalog at start and then every `TOOL_CATALOG_REFRESH`, keeping the last good copy when a refresh fails.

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

The tools engine does not start over a tools folder it cannot trust. It refuses a folder it manages that is a symlink, is not a folder, or can be changed by another account through its owner, its mode or an access-control list. The container's start script tightens modes, but it changes no owner and removes no access-control list.

Fix an owner inside the container with `chown root:root <folder>`. With a `user:` line, run `chown <uid>:<gid> <folder>` on the host instead, with that line's IDs. Remove an access-control-list grant on the host, because the image has no ACL tools: `setfacl -b <folder>` for a POSIX list, or the host's NFSv4 ACL tool for an NFSv4 list, as on ZFS or NFS. Replace a symlink or a file with a real folder.

For a user that owns a folder or holds a grant on it, you can list its uid in `TRUSTED_INSTALL_UIDS` instead. That never clears a group grant, or a managed folder that is itself a symlink or a file. Then restart the container. Until then the engine stays off, tabs still open, and `/healthz` reports `"tools": "degraded"`.

`/healthz` reports two tool fields, and neither changes the container's healthy or unhealthy state:

- `tools` is `"syncing"` during the start pass. After it, `tools` is `"ok"` when the last install succeeded and every enabled entry is installed, and `"degraded"` otherwise, so an entry that cannot install keeps it `"degraded"` whatever installs after it. A repair made inside the container turns it back to `"ok"` without a restart. An engine refused at start needs one, as above.
- `tools_missing` counts enabled entries that are not installed yet. Disabled templates never count, and an entry still installing does. The key is absent when the count is unknown, so `0` always means everything is installed.

kiro-cli's own readiness is the separate `status` and `reasons` keys.

## When tools.json is invalid

The engine refuses the whole file, never one entry, when any part of it is invalid. A JSON syntax error, an unknown source kind, or a `probe` that is a path or a name with a `/` each makes it invalid. When the file is invalid at start, the engine does not start: until you fix the file and restart the container, the engine installs, updates and removes nothing. The commands below answer `404`, and `/healthz` reports `"tools": "degraded"`. Tools installed before the edit stay on `PATH` and keep working.

The `ERROR` line `tools engine failed to start; continuing without it` names the problem in `error`, such as `tools.json: tools.jq.source: source kind must be one of aqua, release, apt, npm, pip, cargo, go or manual` for the `source` of the `jq` entry. An invalid name is reported by the rule it breaks, without the name, and a JSON syntax error by `parse:` and the byte where the last complete token ends.

The engine reads `tools.json` again on every command, so an edit made while the container runs is seen at once. A valid edit applies at the next command. While the file is invalid, an add, change or remove from the commands below answers `400` with the code `tool_manifest_invalid` and the same message. Until you fix the file, the engine keeps working from the list it read at start or the one it last wrote itself. A valid edit you made by hand since then is not kept while the file is invalid.

## From inside a session

The same engine answers on loopback only, so the commands work from a tab or from kiro-cli itself:

```bash
curl -s localhost:9848/api/tools | jq '.tools[] | {name, installed}'
curl -s -X PATCH localhost:9848/api/tools/gopls -d '{"disabled": false}'   # enable + install
curl -s -X POST  localhost:9848/api/tools -d '{"name": "ripgrep"}'         # add from the catalog
```

`GET localhost:9848/api/tools/catalog` reports which catalog is loaded and where it came from. `POST localhost:9848/api/tools/catalog/refresh` refreshes it now. Both are loopback only.

These routes have no login. They admit a request made from inside the container's own network namespace to `localhost`, a loopback address or the container's own address, and refuse a request that carries a browser's or a proxy's headers (`Origin`, `Sec-Fetch-Site`, `Forwarded`, `X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto` or `X-Real-Ip`). So any process in that namespace can add, change and remove tools, including a `manual` tool whose install commands run as the server's user.

Docker gives each container its own namespace, and compose.yaml keeps that default. Keep it that way. Do not run Web Terminal for Kiro with `network_mode: host`, do not put it in another container's namespace with `network_mode: "container:<name>"` or `network_mode: "service:<service>"`, and do not let another service join its namespace that way. In Kubernetes, the containers of one Pod share a namespace, `hostNetwork: true` uses the host's, and `kubectl port-forward` to the Pod connects from inside it.

Do not forward a port from inside the namespace either, with socat or a sidecar for example: whoever reaches the forward reaches these routes. A caller outside the container that comes through a port Docker publishes on a bridge network, the setup compose.yaml uses, arrives from outside the namespace, so these routes refuse it.

## A warning names files outside /config/tools

The tool list and its state live in `/config/tools/`. Files at `/config/tools.json`, `/config/tools-state.json` and `/config/tool-catalog.cached.json` are ignored. While they exist, the container logs a warning at every start.

To clear the warning, declare the tools you want in `/config/tools/tools.json`, including any tool you added by name. Tools installed while those files were in use keep working on `PATH`, but the engine does not track them. To hand one back, list it in `/config/tools/tools.json` and delete its entry from `/config/tools/bin`, so the engine reinstalls and records it. Then delete the ignored files.
