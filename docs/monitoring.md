# Monitoring and alerts

This page says how to know that Sénéchal for Kiro is up, what it measures and what its log records. It is for whoever runs the server.

A person sees what is wrong in the sign at the top of the page, and at `/needs`, where whoever knows one already can mute it. A mute changes no figure and no alert. This page is for the time when nobody is there.

## What you get

| You run | You get | You set up |
| --- | --- | --- |
| Prometheus, Mimir or VictoriaMetrics | A figure for each thing that can be wrong | A scrape of port `9850` and the rules [below](#alert-rules) |
| An uptime prober | A message when the server is down or Kiro cannot start | A probe of `/healthz` on port `9850` |
| Docker or Unraid only | Docker health, which notifies nobody | Something that watches Docker health |

Port `9850` has no sign-in and tells nothing private. Publish it only where your monitoring needs it.

## Is it alive

`GET /healthz` answers `200` with `{"status":"ok"}`, or `503` with `{"status":"unhealthy","reasons":[...]}`. It is healthy while the server serves, its store is open and kiro-cli is installed. During the first download, and for a while after an update that brings a new kiro-cli, it answers `503` with `kiro-cli installing`. So let an alert wait 20 minutes.

It also answers `503` when it cannot write to a folder that you mounted for it: the disk is full, `/data` is gone, or the last backup could not be written. The server goes on all the same, and is healthy again once the folder is.

Four more fields say something and decide nothing:

| Field | Values |
| --- | --- |
| `tools` | `ok`, `syncing` during the first pass, or `degraded` when a tool of your list is missing |
| `tools_missing` | How many. It is left out while nobody knows |
| `sandbox` | `off`, `available` or `unavailable`, from the last [check](sandbox.md#the-check) |
| `home` | `shared` when [another account can reach](hardening.md#folders-other-accounts-can-reach) the folder with your sign-ins |

`GET /readyz` answers `200` as soon as the page can be opened, whatever Kiro does. Use it where something waits for the server alone.

The image asks `/healthz` every 30 seconds. Docker shows `starting` while kiro-cli is being installed, for 20 minutes at most, and marks the container `unhealthy` after three failures from then on. It tells nobody by itself, and does not restart it. A tab whose kiro-cli hangs concerns that tab alone.

Traefik's Docker provider sends nobody to a container that is unhealthy. While the server is red, open it by its own port to see what is wrong.

## What it measures

`GET /metrics` has the usual figures of a Go program and these:

| Name | What it is |
| --- | --- |
| `senechal_kiro_condition{code, id}` | 1 while this is wrong, 0 while it is not |
| `senechal_kiro_terminals` | Tabs that are open |
| `senechal_kiro_build_info{version}` | The version that runs |
| `senechal_kiro_store_...` | The size of the data, its limit, the room on the disk, and saves by how they ended. The [list of the store](https://github.com/cplieger/go/blob/dev/sqlitestore/docs/metrics.md) has each |
| `senechal_kiro_backup_...` | When the last good backup was made, how many failed, and by when the next is due |

The codes are those of `GET /api/status`. These are the ones to watch:

| Code | What it means |
| --- | --- |
| `kiro_unavailable` | No tab can start, because kiro-cli is not installed or cannot run |
| `sandbox_unavailable` | The sandbox is turned on and does not work, so Kiro cannot run commands |
| `tools_missing` | A tool of your list is not installed |
| `store_unreadable` | A file of the data does not open. `id` names it, and the page and the log say why and what helps. Without `accounts` nobody can sign in, and without `senechal_kiro` no tab opens |
| `key_file_missing`, `key_file_foreign`, `key_file_older`, `key_file_unusable` | The [key file](how-it-works.md) is gone, is another or an older one, or cannot be read, so authenticator apps and the GitHub token do not work |
| `key_file_gone` | The key file went away while the server runs. Write it back before you stop the server, which still has the key |
| `second_factor_off_outside` | Somebody has used the app from the internet while no second factor is asked for |
| `store_lost`, `store_gone`, `store_saves_failing`, `store_limit_reached`, `store_damaged` | Something is wrong with the data |
| `backup_failed`, `backup_late`, `backup_folder_gone` | The backups have stopped |
| `tls_files_failing`, `tls_files_expiring` | Your own certificate does not work, or runs out soon |

`GET /api/status/codes/all` has every code with its meaning.

## Alert rules

[`alerts/promql.yaml`](../alerts/promql.yaml) has the rules for Prometheus, Mimir and VictoriaMetrics. Name the scrape job `senechal-kiro`, because the first rule reads that name.

| Alert | Fires when | Severity |
| --- | --- | --- |
| `SenechalKiroDown` | the server has not answered for 5 minutes | critical |
| `SenechalKiroDataFailing` | its data is gone, does not open, is damaged or cannot be saved for 5 minutes | critical |
| `SenechalKiroNoTabs` | kiro-cli is not installed or cannot run for 20 minutes | warning |
| `SenechalKiroSandboxUnavailable` | the sandbox is turned on and has not worked for 10 minutes | warning |
| `SenechalKiroBackupFailed` | no backup could be made for an hour | warning |
| `SenechalKiroCertificateFailing` | your own certificate does not work or runs out, or the app could not renew its own | warning |
| `SenechalKiroNeedsYou` | something else waits for you for an hour: a setting that does not count, an address or a proxy that is not valid, or a disk that is nearly full | warning |
| `SenechalKiroErrorLogged` | the log has a line at `ERROR` that none of the rules above is for | warning |
| `SenechalKiroKeyFileAway` | the file at `KEY_PATH` is gone, is another one or cannot be read for 5 minutes | warning |
| `SenechalKiroOpenToTheInternet` | somebody has used the app from the internet while no second factor is asked for | critical |

A container that starts again and again looks the same for every app. The rule `ContainerRestarting` in the [guide on monitoring](https://github.com/escarcelle/docs/blob/main/docs/monitoring.md#container-rules) covers all of them.

## Logs

The server and the container's start script write one line of JSON for each event to standard error. Those of the start script have `"component":"entrypoint"`. The level and the form are settings: `info` and JSON at first, and **Text** writes `name=value` lines. [Log lines](logs.md) lists every line of the server. These matter most:

- `app.service.ready` says that the server serves, with its version and addresses.
- `app.service.failed` says why it does not start.
- `store.files.open_failed` says that the data does not open, and which command helps.
- `sandbox.check.passed` and `sandbox.check.failed` follow each change of the sandbox.
- `condition.state.began` and `condition.state.ended` say when something goes wrong and when it is over, with the `code` of the list above.
- One line for each call has who made it as `client_ip`, and the `request_id` that a refused call answers too. A call of `/healthz` is written at `debug` alone.

The log never holds what stands in a tab, your flags, a password, a key or a token.
