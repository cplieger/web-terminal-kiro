# Configuration

This page lists every setting of Web Terminal for Kiro and what each one changes, for readers who want more than the quick start sets.

## Where settings live

Settings are environment variables on the container, under `environment:` in `compose.yaml`. The server reads them once at start, so recreate the container after a change. The image ships working defaults, and every setting except `ALLOWED_HOSTS` is optional: without it the server refuses every browser. A malformed value logs a warning that names the variable, never the value, and the server falls back to the default. For `KIRO_CLI_SANDBOX` and `MAX_SESSIONS`, which guard something, it is an `ERROR` line. `ALLOWED_HOSTS` is the exception, described below.

Telemetry is kiro-cli's own setting, and kiro-cli has it on: it sends usage data to its makers. To turn it off, type `!kiro-cli settings telemetry.enabled false` in a tab. The `!` makes kiro-cli run the line as a command. Kiro's page on [data protection](https://kiro.dev/docs/privacy-and-security/data-protection/) says what is collected, and what differs for a company account.

When the container runs as root, kiro-cli warns in each tab that it runs as root. Type `!kiro-cli settings app.warnOnElevatedPrivileges false` in a tab to turn the warning off, or run the container as another user, as [Running without root](hardening.md#running-without-root) describes. When kiro-cli copies text, it runs the image's `xclip`, which sends the text to the terminal as `OSC 52`. The browser tab then puts it on your clipboard, as far as your browser's clipboard permissions allow.

A value you set with `!kiro-cli settings <key> <value>` in a tab stays after a restart. Four kiro-cli settings are reset at every start, because the app relies on them: `app.disableAutoupdates`, `chat.enableNotifications`, `chat.notificationMethod` and `chat.terminalTitle`.

The image also sets `KIRO_NO_AUTO_UPDATE=1`, so kiro-cli never updates itself, whichever `HOME` it runs under. A kiro-cli started from a tab or a `docker exec` shell cannot replace the installed version with a newer release. Image updates move kiro-cli to a new version.

kiro-cli plays a tone when a turn finishes in a tab that is not focused, and when it asks you something in a tab that is not known to be focused. The image's `paplay` sends that tone to the terminal as notes, and a connected browser page plays them once you have pressed a key or clicked or tapped in it, whether or not the page is in front, while the browser lets it play audio. After the browser stops the page's audio, for example while the phone is locked, the next key press, click or tap brings sound back. Turn the tones off with kiro-cli's `chat.notificationSound` setting, or mute the site in your browser. A phone's silent mode can also silence them.

Leave `KIRO_HOME` unset. kiro-cli reports a tab's conversation only when its home is `/config/home/.kiro`, so a `KIRO_HOME` that points anywhere else makes tabs come back after a restart as fresh chats.

## Every setting

| Variable | Description | Default |
| --- | --- | --- |
| `ALLOWED_HOSTS` | Comma-separated hostnames and IPs you open the terminal at, `localhost` included. Every other host is refused, reads included. Unset, the server answers only requests over the container's own loopback, such as its healthcheck, and logs a warning. | _(unset)_ |
| `TRUSTED_PROXIES` | The address of your reverse proxy, or its network, such as `172.18.0.0/16`. The access log then takes the real client address from the proxy's `X-Forwarded-For` header. Every machine in that network can claim to be any visitor. Leave it empty if you have no proxy. | _(unset)_ |
| `LISTEN_ADDR` | Listen address as `host:port`. The healthcheck asks the same address, or `127.0.0.1` when the host part is empty. To open the page at an address you name here, such as `192.0.2.5:9848`, list it in `ALLOWED_HOSTS`. The healthcheck needs no entry. | `:9848` |
| `KIRO_CLI_CHAT_ARGS` | Extra flags added to every tab's `kiro-cli chat` command, separated by spaces, for example `--effort high`. | _(unset)_ |
| `KIRO_CLI_HIGH_THROUGHPUT` | Experimental. `true` tunes each tab's kiro-cli for speed when it runs many sessions at once, as workflows and subagents do. | `false` |
| `LOG_LEVEL` | `debug`, `info`, `warn` or `error`. An unknown value falls back to `info` with a warning. | `info` |
| `WORK_DIR` | The folder each new tab starts in. It must exist. | `/workspace` |
| `SCROLLBACK` | Lines of history kept per tab. kiro-cli clears history on each full-screen redraw, so a tab keeps at most about 3000 lines. | `100000` |
| `MAX_SESSIONS` | How many tabs can be open at once, so that a script gone wrong does not use up the host's memory. `0` means no limit. | `50` |
| `TOOL_CATALOG_REFRESH` | How often the tool catalog is refreshed, as a duration such as `24h`. `off` or `0` stops the schedule. | `24h` |
| `TOOL_CATALOG_URL` | Where catalog refreshes come from. Point it at a fork or a mirror of the catalog. The download carries no GitHub token, so the address must be readable without one. | the [tool-catalog](https://github.com/cplieger/tool-catalog) latest release |
| `TOOL_CATALOG_PATH` | The catalog built into the image. [Tools](tools.md#the-catalog) says when it is used. | `/app/tool-catalog.json` |
| `BUNDLED_TOOLS_PATH` | The file in the image naming the four language servers no registry carries, merged over every loaded catalog. | `/app/bundled-tools.json` |
| `GH_TOKEN` | A GitHub token for the tools engine's GitHub API reads, such as a tool's latest release, which raises GitHub's limit of 60 requests an hour. Every tab sees it. Takes precedence over `GITHUB_TOKEN`. | _(unset)_ |
| `GITHUB_TOKEN` | Read in place of `GH_TOKEN` when that one is unset. | _(unset)_ |
| `GH_TOKEN_FILE`, `GITHUB_TOKEN_FILE` | The path of a file in the container that holds the token, in place of the variable without `_FILE`. The token stays out of every tab's environment when neither `GH_TOKEN` nor `GITHUB_TOKEN` is set. | _(unset)_ |
| `KIRO_CLI_SANDBOX` | Check at start and each hour that kiro-cli's command sandbox can run, and give it bubblewrap when it can. Needs the profiles in [Command sandbox](sandbox.md). | `false` |

## ALLOWED_HOSTS

List the exact names and addresses you type in the browser, for example `localhost,192.0.2.5,webterm.example.com`. Use bare names and addresses only, with no scheme, path or CIDR range such as `192.0.2.0/24`. This list is the check that stops DNS rebinding, described in [Security](hardening.md).

A request that is loopback on both ends is always admitted, so the healthcheck and commands run inside the container keep working. Both the client address and the `Host` must be loopback for that, as with `127.0.0.1:9848` or `localhost:9848`. Any other name or address needs to be in the list, also the one `LISTEN_ADDR` names. Only `/healthz` answers there without an entry, for the healthcheck. An uptime prober from outside must use a name in the list.

A request to a host the list does not name is refused with `403` and the code `host_not_allowed`, reads and writes alike, over HTTPS too, except the loopback requests described above. A write to a listed host, such as opening, renaming or closing a tab or pasting an image, must also show it comes from the page itself, or it is refused with `403` and the code `cross_origin_refused`. A browser marks a write to an `https` or `localhost` address with `Sec-Fetch-Site: same-origin`, which passes. It sends no such header to a plain-HTTP LAN address such as `http://192.0.2.5:9848`, so there the write passes only when its `Origin` is the address it was sent to and that name or IP is in the list. A script that writes to the page's routes sends `Sec-Fetch-Site: same-origin`. The tools commands and the kiro-cli rescan inside the container need no header.

A malformed entry, such as one with a scheme, a path, a CIDR range or a lone port such as `:9848`, is dropped, and startup goes on. One warning names each dropped entry's position in the list, counted from 1 with empty entries counted, never its text, and says how many distinct hosts were kept. When every entry is malformed, the server answers only requests over loopback.

Unset or blank, the server refuses every host, reads included, except the loopback requests described above, such as the healthcheck. A browser on the Docker host reaches the container through a published port, not over its loopback, so list `localhost` too. The server warns at start that every host is refused until it is listed, except over loopback.

## TRUSTED_PROXIES

With this unset, the access log records the address that opened the connection and ignores `X-Forwarded-For`, so nobody can fake the logged address. That is the right choice when the terminal is reached directly. Behind a proxy, set it to the proxy's address or its network, for example `192.0.2.10` or `172.18.0.0/16`, with a comma between two entries. A proxy in a container has no fixed address, so give the Docker network it shares with the terminal. Every machine in that network can then claim to be any visitor.

A network leaves out the default gateway and the container's own addresses, because Docker and Podman can hand on strangers under them. While the server cannot read those addresses, no network counts, and it warns. A proxy on the Docker host itself reaches the terminal under the gateway's address, so give that address as an entry of its own. The server warns about such an entry at start.

A malformed entry is refused, and so is a network that names everybody, such as `0.0.0.0/0`. A refused entry counts for nothing and does not affect the others. The server warns with its position, counted from 1, never its text, and startup continues.

## LISTEN_ADDR

The image's healthcheck asks `/healthz` at the host and port this value names, or on `127.0.0.1` when the host part is empty, `0.0.0.0` or `::`. To open the page at an address you name here, such as `192.0.2.5:9848`, list it in `ALLOWED_HOSTS`. The server then also answers the [tools commands](tools.md#from-inside-a-session) and the kiro-cli rescan, and nothing else, on `127.0.0.1` at the same port. If another program holds that port there, the log warns, and the commands reach that program. With host networking, an empty host part opens the port on every address of the host, so close it there with the host's firewall. Limit who can reach the port with the published port, for example `127.0.0.1:9848:9848`, or with a reverse proxy.

## KIRO_CLI_CHAT_ARGS

Use it for any flag `kiro-cli chat` accepts, for example `--effort high`, or `--v2` to keep the agent engine kiro-cli used before 3.0. The flags go only to `kiro-cli chat`, not to the sign-in commands. Their values never reach the log. The startup line records only how many flags there are.

The flags also apply to every tab restored after a restart, so a `--model` or `--agent` given here replaces the model or agent that conversation was using. A restored tab drops the flags that pick a conversation, `--resume`, `-r`, `--resume-id`, `--resume-picker`, `--list` and `--sessions`, because the restart already decided whether it resumes one. It also drops the flags that run another action instead of a chat, `-l`, `--list-sessions`, `--all-cwds`, `--list-models`, `-f`, `--format`, `-d`, `--delete-session` and `--session-source`, with their values. A new tab keeps all of these flags. A tab that resumes its conversation also drops the flags that pick where it runs, `--cloud` and `--repo`, and the agent engine, `--agent-engine`, `--v2`, `--v3`, `--legacy-ui` and `--classic`, because the saved conversation decides both. A `-r`, `-l` or `-d` inside a group of short flags is dropped from the group, so `-ra` keeps `-a`. Anything after `--` is kept as given.

## KIRO_CLI_HIGH_THROUGHPUT

Off unless you set it. With it on, each tab's kiro-cli starts its agent engine with `--max-semi-space-size=64` and `--experimental-async-context-frame`. The flags go on the engine's own command line, through kiro-cli's `KIRO_KAS_NODE_PATH`, and never into `NODE_OPTIONS`. Every command the agent runs inherits the engine's environment, and Node.js 26 and later refuse to start with the second flag in `NODE_OPTIONS`. A `NODE_OPTIONS` you set yourself still reaches the engine unchanged.

The flags were measured on Node.js 22.23.4, the version kiro-cli 2.37.1 bundled and 3.10.0 still bundles. Before each tab starts, the server finds the Node.js the active kiro-cli unpacked into its runtime folder, in the first place kiro-cli itself uses: `KIRO_RUNTIME_DIR` when you set that to an absolute path, else `lib/kiro-cli` beside the folder holding the kiro-cli binary when that exists, else `runtime` in kiro-cli's data folder, `$XDG_DATA_HOME/kiro-cli` when `XDG_DATA_HOME` is an absolute path or `$HOME/.local/share/kiro-cli` otherwise. It then checks that Node.js against the hash the active kiro-cli embeds and against that version. When any check fails, the tab starts as stock kiro-cli and the log carries one warning naming the reason, or both versions. A tab started before kiro-cli unpacked its Node.js also starts stock, and that start is what unpacks it. A `KIRO_KAS_NODE_PATH` already set on the container is left alone, with a warning, and the setting does nothing.

The gain depends on how many sessions one engine carries. The test drove a scratch engine with 32 concurrent sessions and a 4 GB heap. There the flags raised throughput from 2.6-3.0 to 10.1 prompts a second, cut time in garbage collection from 36-43% to 12%, and cut event-loop lag from 14-35 seconds to 4 seconds.

With one or two concurrent sessions, the load of a tab you type in, they cut the time in garbage collection from about 5% to 2.5% and gave no throughput gain. Turn it on for tabs that run workflows or many subagents. `--experimental-async-context-frame` is experimental in Node.js 22 and the default from Node.js 24.

## LOG_LEVEL

The value is read in any case, so `DEBUG` works too. `debug` adds the diagnostics behind each tab's name and the mark a workflow run puts on it, which help when one stays stuck.

## SCROLLBACK

History is held in memory and grows as a session produces it, so a large value costs nothing until a tab reaches it. kiro-cli clears its history on every full-screen repaint. A tab therefore keeps at most about 3000 lines, and raising it gains nothing. `0` keeps nothing beyond the live screen. A value from `1` to `2000` is raised to `2001` with a warning. Below that depth, the browser keeps its whole buffer instead. This variable has the same name and meaning in every app built on [web-terminal-engine](https://github.com/cplieger/web-terminal-engine).

## MAX_SESSIONS

While that many tabs are open, the page has no plus button, and any other try to open one is refused. A tab whose kiro-cli has ended counts until you close it. The limit holds back no tab that a restart of the container [brings back](how-it-works.md#tabs-after-a-restart). A value that is no whole number, or a negative one, is ignored with an `ERROR` line in the log, and the limit stays at `50`. This variable has the same name and meaning in every app built on [web-terminal-engine](https://github.com/cplieger/web-terminal-engine).

## TOOL_CATALOG_REFRESH

With the schedule off, a refresh still runs when a command inside the container asks for one, as `curl -X POST localhost:9848/api/tools/catalog/refresh`. [Tools](tools.md) covers the catalog.

## GH_TOKEN

The tools engine asks GitHub's API for the latest release or the tags of each tool hosted on GitHub, and for the list of a release's files. Without a token, GitHub allows 60 of those requests an hour for each IP address, shared with everything else behind that address. A token raises the limit to the token's own quota, 5,000 an hour for a personal access token. A fine-grained token with read-only access to public repositories is enough.

The server reads `GH_TOKEN`, or `GITHUB_TOKEN` when `GH_TOKEN` is unset. Each can come from a file: set `GH_TOKEN_FILE` to its path in the container, for example a Docker secret under `/run/secrets`. `GH_TOKEN_FILE` wins over `GH_TOKEN`, and both go before the `GITHUB_TOKEN` pair. One line break at the end of a file is not part of the token. The server sends the value of a variable exactly as set, so a stray line break there makes each of those requests fail. The first pair that gives a token decides. A variable that is empty, or whose file is missing, empty or a symbolic link, is passed over with a warning that names it, and the other pair is asked. A file that everybody can read gives a warning. The startup log names the variable it used, never the value. The token goes to `api.github.com` with those requests and with the check of GitHub's API version that comes before them. A file download carries none, and neither does a catalog refresh, even from a `TOOL_CATALOG_URL` on that host. Signing in with `gh auth login` inside a tab does not give the server a token, because the server reads only its own environment.

Every tab inherits the server's environment, so `gh` and other programs in a terminal can read a token set as `GH_TOKEN` or `GITHUB_TOKEN` too. Choose its access with that in mind. To keep the token out of it, use the file and set neither of the two. `gh` in a tab then does not find a token. A program in a tab can still read the file when its user may. [Tools](tools.md#githubs-and-gitlabs-request-limits) describes what happens when the limit is reached.

## KIRO_CLI_SANDBOX

Set it to `true` once the container runs with both the seccomp and AppArmor profiles from [Command sandbox](sandbox.md), which needs a host with AppArmor. At each start, and once an hour after it, the server then checks that the container runs under that AppArmor profile, and runs one command in kiro-cli's sandbox. It logs whether both worked at the start, and each change after it. Only when it worked does kiro-cli get a working bubblewrap, so `/sandbox` does not report a sandbox that cannot run.

`true`, `yes`, `on` and `1` turn it on, in any letter case, and `false`, `no`, `off` and `0` leave it off. Any other value also leaves it off, with an `ERROR` line in the log. `/healthz` reports the result in its `sandbox` field.

## Uploads

When you paste an image into a tab, the page uploads it to `/uploads` and types its path at the prompt, followed by a space. kiro-cli attaches the image when you send the message. Paste with Ctrl+V, Cmd+V or Ctrl+Shift+V, or use the Paste menu on an iPhone or iPad. Text pastes as before.

The container image creates the folder itself, so pasting works with no volume. Without a volume, though, the files are lost when the container is recreated. Mount a volume, writable by the user the container runs as, to keep them.

Each image is named `pasted-<date>T<time>` in UTC, ending in `.png`, `.jpg` or `.webp`. Ctrl+Shift+V reads the clipboard directly, which a browser allows only over HTTPS or on `localhost`. Elsewhere it shows `Clipboard unavailable`, and Ctrl+V and Cmd+V still paste.

The browser scales an image larger than 2000 pixels on its long edge down to 2000 before the upload. It refuses an image it cannot convert to one of those three types. One paste uploads at most 25 images, and the page says how many it skipped. The server refuses a paste larger than 256 MiB. The Paste item in the right-click and long-press menu still pastes text only.
