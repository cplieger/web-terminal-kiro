# How Web Terminal for Kiro works

This page covers how the kiro-cli install and the startup log work, and which projects the app is built on, for readers running or debugging it.

## One process per tab

A single Go server serves the web page and starts one `kiro-cli chat` process per browser tab, each in its own terminal. The browser draws kiro-cli's own screen from that terminal's output, the way an SSH session would. There is no chat layer, no history database and no translation in between. Sessions stay alive with no browser attached, which is what lets a tab come back after sleep. A session ends when you close its tab. When the container restarts, the tabs come back, as the next section explains.

Each tab learns which kiro-cli session it runs from kiro-cli itself. When kiro-cli loads a conversation, it reports the command that would resume it over `OSC 7577`, the [Program Resume Protocol](https://www.superlogical.com/rex/docs/build/program-resume). The terminal gives each tab's kiro-cli a secret token, and kiro-cli signs each report with it. The report carries the signature, never the token, and the terminal accepts a report only when the signature matches that tab's token. The server reads from the report only which conversation it names, and never runs the reported command. It then names the tab after the name you gave the session in kiro-cli or, if you gave none, after the session's own title. It gives the tab's page address that session id. kiro-cli keeps the names you give in `~/.kiro/sessions/dashboard-meta.json`, and the server looks there every few seconds. While a folder directly under kiro-cli's session store, `~/.kiro/sessions`, is a symbolic link, which kiro-cli refuses to read, no tab takes a session's own title, and neither does a tab whose conversation folder is a symbolic link. When kiro-cli in a tab stops holding a conversation, the tab drops that title and gets a new address. A session id is kiro-cli's own name for the conversation and grants no access to the terminal.

A workflow launched in a tab runs each step in its own kiro-cli session, and a step never reports. The tab keeps the title and address of the conversation that launched the workflow, and resumes it after a restart.

## Tabs after a restart

The server saves the open tabs to `/config/tabs.json` after every change: a tab opened, closed or moved, a new split or name, and a tab's kiro-cli reporting another conversation or ending one. It saves once more as it shuts down, after reading what each tab's kiro-cli wrote before the stop. A tab counts as holding a conversation only once the file holds it, so a container killed before the save lands brings back what the file held. A tab's close is answered once the file no longer holds the tab, after at most five seconds when the file cannot be written. Saving never holds up a tab's output. While the tabs are being restored, the file keeps every tab not yet back. The file holds their order, each tab's address name, its pinned name and the resume record its kiro-cli reported, and the split layout. At the next start it opens the same tabs in the same order. Each tab runs `kiro-cli chat --resume-id <session id>`, so kiro-cli replays the conversation, and the tab keeps its address, so a bookmarked address still opens it. A conversation kiro-cli runs in the cloud, with `--cloud`, comes back the same way. Its tab keeps its address and a name you gave it in kiro-cli, but not its own title or the mark of a workflow it runs, which the server cannot read for a cloud conversation, even when a local conversation has the same id. The split view and the selected pane come back too. A page that is open during the restart waits until the tabs are back, then shows them.

While a second web-terminal-kiro runs on the same `/config`, it keeps its tabs in `tabs-2.json`, so neither writes over the tabs of the other. Its log says so. The one that starts first has `tabs.json`, so after a restart of the machine the two can find each other's tabs. To keep them apart for good, give each a `/config` of its own. A server that finds `tabs.json` in use waits up to ten seconds first, in case the container before it is still ending.

Stopping the container ends every kiro-cli process, so a reply or command still running at that moment does not continue after the restart. The tab reopens the conversation as kiro-cli saved it. A workflow that was running when the container stopped picks up again when its tab's conversation loads, and retries the step that was cut off, as long as kiro-cli's `chat.workflow.continueInterrupted` setting is on, which is the default. kiro-cli continues on its own only a run that a restart, a shutdown or a lost connection cut off. With the setting off, that workflow stays paused too. A workflow you paused or stopped, or one waiting on your answer, stays paused. kiro-cli asks again for any tool permission you granted for that session only.

A tab whose conversation no longer exists, for example one deleted with `kiro-cli chat --delete-session`, opens a fresh chat under a new address instead. So does a tab whose kiro-cli ran in another directory than `WORK_DIR`, for example after `WORK_DIR` changed or when the saved directory no longer exists, because every tab starts in `WORK_DIR` and a resumed conversation would act on another tree. A tab whose kiro-cli chat had not started yet, for example a new tab still at its sign-in prompt, keeps its address and opens a fresh chat. When two tabs held the same conversation, only one comes back with it, the one whose address names it among those that can still resume it. A tab whose kiro-cli had just ended, saved with the short time its record still lasts, never takes the conversation from an earlier tab, so it cannot run out before its turn and leave neither tab with it. A local and a cloud conversation that share an id are two conversations, so both tabs come back, and only one of them takes the id as its address. A tab whose local conversation is gone, can no longer be read or no longer names that conversation by the time its kiro-cli starts opens a fresh chat, because kiro-cli would otherwise open a cloud conversation with the same id. Right before kiro-cli starts, the server's own binary reads the conversation's `session.json` and lets the tab resume only when it is complete JSON naming that conversation, when neither it nor the conversation's folder is a symbolic link, and when the folder holding that directly under kiro-cli's session store, `~/.kiro/sessions`, is not a symbolic link, which kiro-cli refuses to read. When that check cannot run, the tab says so and starts no chat; close it and open a new one. When the server cannot read kiro-cli's session store at start, `HOME` is empty or not an absolute path, or a folder directly under the store is a symbolic link, the tabs that resume a local conversation are not opened, and `/config/tabs.json` keeps them for the next start; replace such a link with a real folder. The same holds for one tab whose conversation cannot be read, for example a conversation folder that is a symbolic link or not a folder, or a `session.json` the server's user has no permission on, that is a symbolic link or not a regular file, that is over 1 MiB or that is not complete JSON naming the conversation, so a record kiro-cli is still writing or one repaired by hand resumes at a later start. A local conversation removed or overwritten in the moment between that check and kiro-cli's own read can still let kiro-cli open the cloud conversation with the same id, because kiro-cli has no option that limits `--resume-id` to the conversations on disk. When another tab saved that cloud conversation, both tabs then show it. No conversation is lost: the local one was already gone, and the cloud one stays in the cloud. The output of `!` shell commands and anything else outside kiro-cli's own transcript is not restored. A tab whose kiro-cli quit cleanly, for example after `/quit`, is not brought back. The saved record is a resume hint, though, kept on a best-effort basis: when the container is killed after kiro-cli quits but before the file records that, the tab comes back with its conversation, and a workflow that was running in it retries its cut-off step, as described above. The server only ever starts `kiro-cli chat --resume-id`, so reopening that conversation is the whole effect on the server's side; what the retried step does again is up to the workflow. A tab whose kiro-cli crashed, or refused to resume its conversation, comes back as a fresh chat under a new address, so a conversation that cannot load is not tried again at every start.

When kiro-cli is signed out at boot, for example because its token expired, every restored tab starts its own device sign-in at once. Confirm the code in each tab, and each tab then resumes its conversation. A restored tab keeps its conversation while it waits at the sign-in prompt, through another restart too. Closing a tab that is still at its sign-in prompt drops it from the saved tabs, as any close does.

Tabs saved before the app read kiro-cli's `OSC 7577` reports hold no resume record, so they come back once as fresh chats. Use `/sessions` in a tab to reopen an earlier conversation.

## Sign-in

When a tab opens and kiro-cli is not signed in, the tab runs kiro-cli's device sign-in first. Its menu offers a Builder ID, Google, GitHub and your organization. For a company account, choose your organization and enter what kiro-cli asks for, such as the start URL your administrator gave you. The terminal needs no setting for it.

kiro-cli then prints an address and a one-time code. Open the address in any browser, your phone included, and enter the code, and the chat then starts in the same tab. Your sign-in, settings and installed tools live on the `/config` volume and survive recreating the container.

## The kiro-cli install

kiro-cli is pinned to one version, downloaded on first start and checked against a pinned digest. It is not redistributed inside the image, and a newer version arrives by pulling a newer image tag. Automatic updates inside kiro-cli are turned off, because a binary that replaces itself would no longer match the digest.

A shell opened with `docker exec` finds the pinned kiro-cli through `/config/tools/kiro-cli-bin`, which comes before the tools folder `/config/tools/bin` on `PATH`. A tool in the tools list that is also named `kiro-cli` stays in `/config/tools/bin` and does not replace it.

The download runs after the server starts listening, so the web page and `/healthz` answer at once. New tabs answer `503` with the code `session_not_ready` and the message `kiro-cli installing` until the install finishes, and the message names the stage when something goes wrong.

`/config` must be on a filesystem that allows running programs. kiro-cli and every tool the container installs live there and run from there, so a `noexec` mount makes the install fail. The startup log reports that in one line that names the folder.

If an install fails for good, for example with no network on first start or a full disk, the container stays up so you can repair it. To retry the download, fix the cause and restart the container. If you repaired or restored a complete version folder under `/config/tools/kiro-cli-versions` in place, run `curl -X POST localhost:9848/api/kiro-cli/rescan` inside the container instead. It checks what is on disk again and downloads nothing. That address answers only from inside the container, like the tools commands.

## What a session leaves behind

A kiro-cli session starts language servers, `git` processes and node runtimes whose own parent exits. The kernel hands those orphans to the container's first process. In this image that is [tini](https://github.com/krallin/tini), a small init that collects them when they end. A compose file with `init: true` keeps working and is no longer needed.

## Health

The image runs `web-terminal-kiro health` every 30 seconds, after a 20-minute start period that covers the first kiro-cli download. It is a readiness check, which waits for kiro-cli and not only for the listener. Nothing restarts on an unhealthy state, so a broken install shows as `unhealthy` in `docker ps` without a restart loop. [Knowing the app is alive](monitoring.md#knowing-the-app-is-alive) gives the answers, the fields beside them and who is told.

## The version

`docker exec web-terminal-kiro /app/web-terminal-kiro version` prints the version of the image, or `dev` for an image that has none, such as one you built yourself. The `web-terminal-kiro listening` line of the log has it too.

## Startup failures

A startup failure writes exactly one `ERROR` line, `web-terminal-kiro exited with error`. Its `error` field carries the remedy, and its `stage` field names the step that failed:

| Stage | Meaning |
| --- | --- |
| `work_dir` | The `/workspace` mount is missing, cannot be entered or is not a folder. |
| `static` | The web page built into the image is unusable, which is a build defect. |
| `listen` | The port could not be opened. |
| `serve` | The web server stopped with an error. |
| `unknown` | A failure no stage covers. |

Base log searches on `stage`, not on the message text. The stage values stay the same between releases, and the wording may change.

## Refusals

A request that opens a WebSocket, or that has a method other than `GET`, `HEAD`, `OPTIONS` or `TRACE`, has to prove it comes from the page itself, or it is refused with `cross_origin_refused`. It passes with `Sec-Fetch-Site: same-origin`, which a browser sends with a write to an `https` or `localhost` address, or, with no `Sec-Fetch-Site`, with an `Origin` equal to the address it was sent to on a name or IP that `ALLOWED_HOSTS` lists. A WebSocket passes by that `Origin` on every host the server answers for. The tools API and the kiro-cli rescan are exempt, since they answer only a request from inside the container that carries neither header.

A refusal from the server is a JSON body with `code`, `message`, `remediation` and `request_id`. `remediation` says what to change before trying again. A `session_rate_limited` body also carries `retry_after_ms`, the wait in milliseconds, which the `Retry-After` header gives in whole seconds. The codes are `host_not_allowed` (403), `cross_origin_refused` (403), `loopback_only` (403, the tools API from outside the container), `session_rate_limited` (429, more than six new tabs at once or one more each second), `too_many_auth_failures` (429), `session_limit` (409, as many tabs are open as `MAX_SESSIONS` allows), `session_not_ready` (503, kiro-cli or the tools are still being installed), `session_restoring` (503, the tab restore is still running), `non_canonical_path` (400, any path with a doubled slash, a `.` or `..` segment, `%2e` spellings of a dot included, or a segment holding an encoded `/` or `\` such as `%2F` or `%5C`, answered on every route before the origin check), `method_not_allowed` (405), the image upload's `upload_too_large`, `upload_timeout`, `invalid_filename`, `invalid_upload` and `upload_failed`, the tools API's own codes, and `internal_error` (500). The terminal routes answer the same JSON body with codes of their own, such as `session_unknown` (404) for a tab id that was closed or never existed; [the engine's list of them](https://github.com/cplieger/web-terminal-engine/blob/main/docs/sessions.md#refusals) gives each one's status. A request to `/ws` that is not a WebSocket upgrade still gets a plain-text `426`.

## Related projects

- [web-terminal-engine](https://github.com/cplieger/web-terminal-engine) is the terminal engine behind this app, a Go server half and a TypeScript drawing half.
- [web-terminal-ui](https://github.com/cplieger/web-terminal-ui) is the touch-first browser page this app is built on.
- [@cplieger/ui](https://github.com/cplieger/ui) supplies the page's toasts and screen-reader announcements, so a copy, a paste or a failed start is shown and spoken. The engine uses that library's check to decide which terminal links can be opened. web-terminal-ui builds the split view's divider on that library's splitter.
- [toolbelt](https://github.com/cplieger/toolbelt) is the tools engine this app runs, and its `pin` package downloads, verifies and activates kiro-cli at runtime.
