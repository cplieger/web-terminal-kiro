# How Web Terminal for Kiro works

This page covers how the kiro-cli install and the startup log work, and which projects the app is built on, for readers running or debugging it.

## One process per tab

One server serves the page and runs one `kiro-cli chat` for each tab, each in a terminal of its own. The browser draws kiro-cli's own screen, the way an SSH session would. There is no chat layer and no translation in between. A tab goes on with no browser attached, which is what lets it come back after your phone has slept. It ends when you close it.

Each tab learns from kiro-cli which conversation it holds, over the [Program Resume Protocol](https://www.superlogical.com/rex/docs/build/program-resume). The server names the tab after the name you gave the conversation in kiro-cli, or after the conversation's own title, and gives the tab's page address its id. The id is kiro-cli's own name for the conversation and gives no access to the terminal.

A workflow that you start in a tab runs each step in a conversation of its own. The tab keeps the title and the address of the one that started it.

## Tabs after a restart

The server writes down which tabs are open after every change, and once more as it stops. At the next start it opens the same tabs in the same order, each at its old address and with the split view as it was. Each one goes on with its conversation, which kiro-cli shows again. An open page waits until the tabs are back.

A restart ends every kiro-cli, so an answer or a command that was under way does not continue. A workflow that was cut off goes on by itself once its tab is back, and tries the step again, as long as kiro-cli's `chat.workflow.continueInterrupted` is on, which it is at first. One that you had paused, or that waits for your answer, stays as it is. kiro-cli asks again for a permission you gave for that session alone.

A tab opens a new chat instead when

- its conversation is gone, or was never begun,
- it ran in another folder than the one in the [settings](configuration.md#kiro), since it would work on other files than before,
- another tab holds the same conversation already, or
- its kiro-cli crashed or could not load the conversation, so that this does not happen at every start.

A tab whose kiro-cli you had ended yourself, such as with `/quit`, does not come back. When a conversation cannot be read right now, such as one whose folder is a symbolic link, its tab stays in the list and is tried again at the next start.

When kiro-cli is signed out at the start, each tab asks for the sign-in, and then goes on with its conversation. What `!` commands have written is not brought back.

## Two sign-ins

You sign in to the page with the account you made at the first start. kiro-cli signs in to Kiro by itself, and only once: when it is not signed in, a new tab runs its device sign-in first. Its menu offers a Builder ID, Google, GitHub and your organization. For a company account, choose your organization and enter what kiro-cli asks for, such as the start URL your administrator gave you.

kiro-cli then prints an address and a one-time code. Open the address in any browser, your phone included, and enter the code, and the chat starts in the same tab. This sign-in lives in `/config` and stays when the container is made anew.

## The kiro-cli install

kiro-cli is pinned to one version, downloaded on first start and checked against a pinned digest. It is not redistributed inside the image, and a newer version arrives by pulling a newer image tag. Automatic updates inside kiro-cli are turned off, because a binary that replaces itself would no longer match the digest.

A shell opened with `docker exec` finds the pinned kiro-cli through `/config/tools/kiro-cli-bin`, which comes before the tools folder `/config/tools/bin` on `PATH`. A tool in the tools list that is also named `kiro-cli` stays in `/config/tools/bin` and does not replace it.

The download runs while the page is there already. A new tab says that the server is installing what it needs, and starts once that is done. When something goes wrong, it says so.

`/config` must be on a filesystem that allows running programs. kiro-cli and every tool the container installs live there and run from there, so a `noexec` mount makes the install fail. The startup log reports that in one line that names the folder.

If an install fails for good, for example with no network on first start or a full disk, the container stays up so you can repair it. To retry the download, fix the cause and restart the container. If you have put a complete version folder under `/config/tools/kiro-cli-versions` back in place, the call `POST /api/kiro/rescan` with an [API key](configuration.md#api-keys) is enough. It looks at the disk again and downloads nothing.

## What a session leaves behind

A kiro-cli session starts language servers, `git` processes and node runtimes whose own parent exits. The kernel hands those orphans to the container's first process. In this image that is [tini](https://github.com/krallin/tini), a small init that collects them when they end. A compose file with `init: true` keeps working and is no longer needed.

## Health

The image runs `web-terminal-kiro health` every 30 seconds, after a 20-minute start period that covers the first kiro-cli download. It is a readiness check, which waits for kiro-cli and not only for the listener. Nothing restarts on an unhealthy state, so a broken install shows as `unhealthy` in `docker ps` without a restart loop. [Knowing the app is alive](monitoring.md#knowing-the-app-is-alive) gives the answers, the fields beside them and who is told.

## The version

`docker exec web-terminal-kiro web-terminal-kiro version` prints the version of the image, or `dev` for an image that has none, such as one you built yourself. `app.service.ready` in the log has it too.

## Startup failures

A server that cannot start writes one `ERROR` line, `app.service.failed`, whose `error` says what to do. These are the usual ones:

| What the line says | What to do |
| --- | --- |
| the data folder is not mounted | Add the volume for `/data` from the [example](../compose.yaml) |
| the folder where a tab starts is not there | Mount the folder that stands in the settings under **Kiro**, or bring it back. The first is `/workspace` |
| another copy is running on the data folder | Stop the other container. Two servers cannot share one `/data` |
| the address is in use | Another program has the port. Publish another one |

**A store that does not open** is no such failure: when a file in `/data` is damaged, the server starts and says so on the page and on `/healthz`. No tab opens, and the files stay as they are. While the accounts are intact, you can still sign in and bring a backup back on the page. Without the page, stop the server and use its commands:

```sh
docker compose stop web-terminal-kiro
docker compose run --rm web-terminal-kiro store backups
docker compose run --rm web-terminal-kiro store restore NAME NAME
docker compose up -d web-terminal-kiro
```

`store backups` lists the backups, each with two files. Give `store restore` both names, or only that of the damaged file. What was there before is kept for 30 days, and `store back` returns to it. When it cannot read the damaged file, it says what would be lost, and which option to add.

**Without its key file** (`KEY_PATH`) the server goes on without what the key had locked: the authenticator apps and the GitHub token. Tabs, API keys and passkeys work as before, and `/healthz` says what is wrong with the file. It does the same with a key file that is damaged, too old, belongs to another user or comes from another installation. No backup is deleted until you can sign in again. Stop the container, put the right file back, and start it again. If it is lost for good, `docker exec web-terminal-kiro web-terminal-kiro admin new-key` makes a new one, or goes on with an older copy that lies there. After a restart, set up your authenticator app and enter the token again.

**A store that is gone** while a backup or the key is still there makes the page ask for the code of `web-terminal-kiro admin setup-token`. It then offers to bring a backup back or to begin with nothing. Until somebody has chosen, no backup is made and `/healthz` answers `503`, also after a restart. Setting the app up anew is the choice to begin with nothing, and the old backups stay.

## Refusals

A refused call answers with a `code`, a `message` for a person, a `remediation` that says what to change, and a `request_id` that stands in the log too. The codes of each call are in the [API reference](api-reference.md).

A script sends an [API key](configuration.md#api-keys) and needs no other header. A browser has to show that a change comes from the page itself, or it is refused with `cross_origin_refused`.

## Related projects

- [web-terminal-engine](https://github.com/cplieger/web-terminal-engine) is the terminal engine behind this app, a Go server half and a TypeScript drawing half.
- [web-terminal-ui](https://github.com/cplieger/web-terminal-ui) is the touch-first browser page this app is built on.
- [@cplieger/ui](https://github.com/cplieger/ui) has the pages for the sign-in, the account and the settings, and the messages the page shows and speaks.
- [access](https://github.com/cplieger/access) keeps the account and checks who comes in.
- [toolbelt](https://github.com/cplieger/toolbelt) is the tools engine this app runs, and its `pin` package downloads, verifies and activates kiro-cli at runtime.
