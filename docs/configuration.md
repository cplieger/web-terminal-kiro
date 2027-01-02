# Configuration

This page explains every setting of Sénéchal for Kiro, how to open it by a name of your own, and which settings belong to kiro-cli. It is for whoever runs the server.

Settings are on the page itself, at `/settings`. A change counts at once and on every open page. When a value cannot work, its field says why, and nothing is saved.

## Kiro

| Setting | What it does | At first |
| --- | --- | --- |
| Folder | Where each new tab starts. It has to exist in the container | `/workspace` |
| Flags | What stands behind `kiro-cli chat` in each new tab, separated by spaces, such as `--effort high` | empty |
| Faster start for many tabs | Gives Kiro's engine more memory to work with. Experimental, and described [below](#faster-start-for-many-tabs) | off |
| Run Kiro's commands in a sandbox | Lets kiro-cli run its commands in a sandbox. It needs the two profiles of [Command sandbox](sandbox.md) | off |

A tab that is open keeps what it started with. Flags can allow Kiro every command without a question, and the sandbox holds its commands back. So an API key needs the right to run commands to change these four.

After you have brought a backup back, or on the first start over a folder in which Kiro was used before, no tab starts until you have looked at these settings and confirmed them. A sandbox you had turned on elsewhere would otherwise be off without a word.

### Flags in a tab that comes back

The flags go to every tab a restart brings back too, so a `--model` there takes the place of the one the conversation had. Such a tab drops the flags that would pick another conversation, such as `--resume`, and those that do something other than chat, such as `--list-models`. One that goes on with its conversation also drops `--cloud`, `--repo` and the flags for the agent engine, such as `--v2`, because the conversation decides these. The log says how many flags there are and never which.

### Faster start for many tabs

With it, each tab's kiro-cli starts its agent engine with two flags for its Node.js, `--max-semi-space-size=64` and `--experimental-async-context-frame`. Turn it on for tabs that run workflows or many subagents.

In a test with 32 sessions in one engine, they raised the speed from about 3 to 10 prompts a second and cut the time spent on cleaning up memory from about 40% to 12%. With one or two sessions they gave no more speed.

The flags were measured on one version of Node.js. The server checks before each tab that the kiro-cli in use brings exactly that one. When it does not, the tab starts as kiro-cli comes, and the log says why. The first tab after a new kiro-cli starts that way too, because kiro-cli unpacks its Node.js then.

## Tabs

| Setting | What it does | At first |
| --- | --- | --- |
| Open at once | How many tabs may be open, so that a script gone wrong does not use up the memory. `0` is no limit | `50` |
| Lines of history | How many lines the server keeps of each tab. A running tab keeps the number it started with | `100000` |

A tab whose kiro-cli has ended counts until you close it. A lower limit closes no tab. kiro-cli clears its history each time it redraws the whole screen, so a tab keeps about 3000 lines at most.

## Tools

| Setting | What it does | At first |
| --- | --- | --- |
| GitHub token | Raises GitHub's limit for looking up versions from 60 requests an hour to that of the token. It needs no rights | not set |
| Look for a new list every | How often the server fetches the list of tools it can install. `0` never does | 24 hours |
| Address of the tool list | Where that list comes from, such as a mirror. The address has to be readable without a token | the published list |

The token goes to GitHub's API and nowhere else, and not to the tabs. If you want `gh` in a tab to find a token, set `GH_TOKEN` in the compose file as well. The list says what is downloaded and run for each tool, so a key needs the right to run commands to change its address. [Tools](tools.md) explains the rest.

## Address

The address is the name you open the page by, such as `https://kiro.example.com`. Passkeys belong to it, so without one you sign in with a password and an authenticator app.

1. Open the page by the number of your server, such as `https://192.0.2.5:9848`.
2. Add the new name to the other names, and save.
3. Open the page by the new name, and make it the address there.

The last step has to happen on the page of the new name, so a typing mistake cannot shut you out.

When only a proxy can reach the server, run `docker exec senechal-kiro senechal-kiro admin set-address https://kiro.example.com` before you set it up.

## Behind a reverse proxy

A reverse proxy takes care of the name and the certificate, such as Caddy, nginx or Traefik. [Running an app behind a reverse proxy](https://github.com/escarcelle/docs/blob/main/docs/reverse-proxy.md) shows the proxy's side.

1. Point the proxy at port `9849`, which has no encryption, or at `9848` when it lies on another machine. The proxy has to pass on the `Host` header and say `X-Forwarded-Proto: https`.
2. Add the proxy's address to the trusted proxies, such as `172.18.0.5`. Only then does the server believe what the proxy says about a visitor.
3. Add the name as described under [Address](#address).

Name the proxy's own address where you can, not its whole network: every machine in a network you name can claim to be any visitor.

## Your own certificate

The server makes a certificate itself, which a browser does not know. You can do one of three things:

- **Go on past the warning.** The connection is encrypted all the same.
- **Tell your devices to trust it.** Copy `data/tls-public/bundle.pem` to the device and add it to its trusted certificates. It holds no key.
- **Give the server a certificate of your own.** Mount the folder in which certbot, acme.sh or your proxy keeps it, and name both files in the settings. The server takes a renewed file by itself.

## How people sign in

| Setting | What it does | At first |
| --- | --- | --- |
| Ask for a second factor | A password alone is not enough. A passkey always is | on |
| Trusted device | How many days a device stays signed in after its last use, once you called it trusted | `7` |
| Any other device | How many minutes it stays signed in after its last use | `30` |

A device counts as used while you are at the page. When the time is over while a tab is open, the page covers itself and asks you to sign in again. Kiro goes on working meanwhile.

## API keys

A key lets a script or another app use the server without a browser. Make one under **Account and security**. It is shown once. At first a new key can only look, and you tick what else it may do.

| Right | What it allows |
| --- | --- |
| View | See which tabs there are, with their names and states, but no settings |
| Read terminals | See what stands in a tab and in its history, which can hold secrets |
| Open and close tabs | Open, close, name and move tabs |
| Run commands | Type into a tab, and store pictures for Kiro |
| Settings | See and change the settings |
| Make API keys | Make keys with at most its own rights |
| Set up the sign-in | Change the address, the trusted proxies, the second factor and how long people stay signed in. **Whoever has this key can let themselves in for good** |
| Manage backups | Bring a backup back, delete one, and keep fewer or none |

Send it as `Authorization: Bearer <key>`. Your server describes every call at `/api/reference`, and as an OpenAPI document at `/api/openapi.json`. [Using the API](api.md) shows the first steps, and how to let an agent set everything up.

## Backups

| Setting | What it does | At first |
| --- | --- | --- |
| Hour | When the nightly backup is made | `2` |
| Nightly | How many nightly backups stay | `7` |
| By hand | How many of those stay that you made yourself | `7` |
| By API key | How many of those stay that a script made | `3` |

A backup holds the account, the settings and the list of open tabs. **It does not hold `/config`**, where kiro-cli keeps its sign-in and your conversations, nor your projects. Save those two folders with the rest of your server. The backups lie in `/data/backups`. To keep them elsewhere, mount a folder below `/backups` and choose it on the page.

## General and log

| Setting | What it does | At first |
| --- | --- | --- |
| Time zone | Whose night the backup waits for, such as `Europe/Paris` | the container's |
| What the log holds | Every step (`debug`), what the app does (`info`), warnings (`warn`) or errors (`error`) | What the app does |
| Form of a line | JSON, or text with a name and its value in turn | JSON |

## What stands in the compose file

These are read once at the start, because the server needs them before anybody can reach it.

| Variable | Description | Default |
| --- | --- | --- |
| `DATA_DIR` | The folder for the account, the settings, the certificates and the backups. | `/data` |
| `KEY_PATH` | The file with the key that locks the secrets in the settings. Put it elsewhere to keep it out of a copy of the folder. | `/data/keys/key` |
| `LISTEN_ADDR` | The HTTPS port, as `host:port`. | `:9848` |
| `PLAIN_LISTEN_ADDR` | The port without encryption. It leads a browser to the HTTPS port and serves a reverse proxy you trust. | `:9849` |
| `OPS_LISTEN_ADDR` | The port that answers `/healthz`, `/readyz` and `/metrics`. | `:9850` |
| `ADMIN_SOCKET` | Where the commands of `senechal-kiro admin` reach the server, as an absolute path. | `/data/admin/admin.sock` |

The programs in your tabs see every variable you add here. [From version 5 to 6](upgrade.md) names the variables of earlier versions that are settings of the page now. The log names each one it still finds, without its value.

## Settings of kiro-cli

kiro-cli keeps settings of its own in `/config/home`. Type `!kiro-cli settings <key> <value>` in a tab to change one. The `!` makes kiro-cli run the line as a command, and the value stays after a restart.

- **What Kiro sends to its makers:** kiro-cli has it on. `telemetry.enabled false` turns it off. Kiro's page on [data protection](https://kiro.dev/docs/privacy-and-security/data-protection/) says what is collected.
- **The warning about running as root:** `app.warnOnElevatedPrivileges false` turns it off. You can also run the container [as another user](hardening.md#running-without-root).
- **The tones:** kiro-cli plays one when a turn finishes, or when it asks you something, in a tab you are not looking at. The page plays it once you have clicked, tapped or typed in it. `chat.notificationSound` turns them off.

Four settings are put back at every start, because the app relies on them: `app.disableAutoupdates`, `chat.enableNotifications`, `chat.notificationMethod` and `chat.terminalTitle`. kiro-cli never updates itself here. A new image brings a new version.

Leave `KIRO_HOME` unset. With another home than `/config/home/.kiro`, a tab does not come back with its conversation after a restart.

## Pictures

Paste a picture into a tab with Ctrl+V, Cmd+V or Ctrl+Shift+V, or with the Paste menu of an iPhone or iPad. The page stores it in `/uploads` and types its path at the prompt. kiro-cli attaches it when you send the message.

Each file is named `pasted-<date>T<time>` in UTC, ending in `.png`, `.jpg` or `.webp`. The browser makes a picture larger than 2000 pixels smaller before it sends it. One paste stores at most 25.

Without a volume at `/uploads` the pictures are gone when the container is made anew. Nothing else deletes them.
