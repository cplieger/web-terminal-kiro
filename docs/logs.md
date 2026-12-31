# Log lines

This page lists the lines that Web Terminal for Kiro writes itself, for whoever searches its log or alerts on it. Each line has a fixed name in `msg` and a sentence for a person in `detail`. The names stay the same whatever happens, and the rest of a line can change.

The parts that this server is made of have lists of their own: the [terminals and the server around them](https://github.com/cplieger/web-terminal-engine/blob/dev/docs/logs.md) with `terminal.`, `app.`, `store.` and `backup.`, the [tools engine](https://github.com/cplieger/toolbelt/blob/dev/docs/logs.md) with `tools.` and `pin.`, and the [web server](https://github.com/cplieger/go/blob/dev/httpserver/docs/logs.md) with `httpserver.`, such as `httpserver.request.answered` for each call.

## Kiro

| Line | Level | What it says |
| --- | --- | --- |
| `app.service.failed` | `ERROR` | The server ends. `error` says why. |
| `kiro.install.not_set_up` | `ERROR` | No kiro-cli can be installed, so no tab starts. |
| `kiro.data_folder.open_failed` | `WARN` | What older versions of kiro-cli have left stays. |
| `kiro.data_folder.read_failed` | `WARN` | What older versions of kiro-cli have left stays. |
| `kiro.data_folder.refused` | `WARN` | This folder of kiro-cli is a link, so nothing behind it is removed. Or: This is no folder of kiro-cli, so it stays as it is. |
| `kiro.engine.flags_off` | `WARN` | This tab starts Kiro's engine without the flags for many sessions. Or: Kiro's engine ran without the flags for many sessions. |
| `kiro.home.not_absolute` | `WARN` | HOME is no full path, so tabs get no title from Kiro, and those with a conversation are kept for the next start. |
| `kiro.home.reach_unknown` | `WARN` | Nobody can tell who reaches the folder with your sign-ins and keys. |
| `kiro.home.reachable` | `WARN` | Another account can reach the folder with your sign-ins and keys. |
| `kiro.lock.kept` | `WARN` | This lock of a conversation could not be judged or removed, so the conversation may refuse to open. |
| `kiro.locks.folder_unreadable` | `WARN` | The locks of conversations in this folder stay. |
| `kiro.locks.processes_unreadable` | `WARN` | Nobody can tell which locks of conversations are stale, so all stay. |
| `kiro.locks.store_unreadable` | `WARN` | Stale locks of conversations stay, so a conversation may refuse to open. |
| `kiro.node.read_failed` | `WARN` | The Node.js of an older kiro-cli stays. |
| `kiro.node.remove_failed` | `WARN` | The Node.js of an older kiro-cli stays. |
| `kiro.pinned_program.remove_failed` | `WARN` | An unused program of kiro-cli stays on the disk. |
| `kiro.pinned_programs.list_failed` | `WARN` | Unused programs of kiro-cli stay on the disk. |
| `kiro.rescan.nothing_found` | `WARN` | No kiro-cli on this server can be used. |
| `kiro.runtime.remove_failed` | `WARN` | An unused agent runtime of kiro-cli stays on the disk. |
| `kiro.runtimes.list_failed` | `WARN` | Unused agent runtimes of kiro-cli stay on the disk. |
| `kiro.tab.ended_early` | `WARN` | The program of this tab ended almost at once. Kiro can be missing or damaged. |
| `kiro.version.not_named` | `WARN` | No version of kiro-cli is named, so the one on PATH is used and none is installed. |
| `kiro.workflow.status_unknown` | `WARN` | This run of Kiro lights no mark. |
| `pictures.add.failed` | `WARN` | The folder for pictures cannot be written to. |
| `kiro.locks.cleared` | `INFO` | Locks of conversations were removed, since their programs no longer run. |
| `kiro.node.removed` | `INFO` | The Node.js of an older kiro-cli was removed. |
| `kiro.pinned_program.removed` | `INFO` | An unused program of kiro-cli was removed. |
| `kiro.runtime.removed` | `INFO` | An unused agent runtime of kiro-cli was removed. |
| `kiro.runtime.unknown` | `INFO` | This entry beside kiro-cli's agent runtimes has a name that the app does not know, so it stays. |
| `pictures.add.done` | `INFO` | A picture was put on the server for Kiro. `name` is its file. |
| `kiro.workflow.beat_malformed` | `DEBUG` | Nobody can tell whether this run of Kiro still works. |
| `kiro.workflow.beat_unreadable` | `DEBUG` | Nobody can tell whether this run of Kiro still works. |
| `kiro.workflow.conversations_unreadable` | `DEBUG` | The marks for runs of Kiro stay as they are. |
| `kiro.workflow.marks_changed` | `DEBUG` | Tabs have another mark for the runs in them. |
| `kiro.workflow.state_malformed` | `DEBUG` | This run of Kiro lights no mark. |
| `kiro.workflow.state_unreachable` | `DEBUG` | This run of Kiro lights no mark. |
| `kiro.workflow.state_unreadable` | `DEBUG` | This run of Kiro lights no mark. |
| `kiro.workflow.store_unreadable` | `DEBUG` | The runs of Kiro in this folder light no mark. |

## Tabs

| Line | Level | What it says |
| --- | --- | --- |
| `tabs.restore.failed` | `ERROR` | No tab came back. |
| `tabs.restore.none_started` | `ERROR` | No tab could be started. The list keeps them for the next start. |
| `tabs.restore.unreadable` | `ERROR` | No tab comes back. The list is kept in the store as "unread". |
| `tabs.figures.not_kept` | `WARN` | How much memory a tab has used stands nowhere. Its programs are ended with it all the same. |
| `tabs.restore.conversation_unreadable` | `WARN` | Kiro's conversation of this tab cannot be read. The tab is kept for the next start. |
| `tabs.restore.store_unreadable` | `WARN` | Kiro's conversations cannot be read. Their tabs are kept for the next start. |
| `tabs.restore.conversation_gone` | `INFO` | Kiro no longer has the conversation of this tab, so it begins with a new one. |
| `tabs.restore.conversation_taken` | `INFO` | Another tab has the same conversation, so this one does not come back. |
| `tabs.restore.other_folder` | `INFO` | The conversation of this tab ran in another folder, so the tab begins with a new one. |
| `tabs.restore.record_ended` | `INFO` | Kiro had ended in this tab, and it was too old to go on, so the tab does not come back. Or: What was kept of this tab was too old to go on, so it begins with a new conversation. |
| `tabs.restore.record_foreign` | `INFO` | What was kept of this tab names no conversation of Kiro, so it begins with a new one. |
| `tabs.address.not_taken` | `DEBUG` | The tab does not have the address of its conversation yet. It is tried again while the tab is open. |
| `tabs.title.conversation_unreadable` | `DEBUG` | Kiro's conversation of this tab cannot be read, so the tab has its usual title. |
| `tabs.title.names_unreadable` | `DEBUG` | Kiro's names of conversations cannot be read, so the last ones stay. |
| `tabs.title.no_conversation` | `DEBUG` | No open tab names a conversation, so each has its usual title. |
| `tabs.title.taken` | `DEBUG` | The tab has the title of its conversation. |

## Tools

| Line | Level | What it says |
| --- | --- | --- |
| `tools.engine.folder_refused` | `ERROR` | A folder of the tools cannot be used, so the app goes on without its tools. |
| `tools.engine.github_failed` | `ERROR` | The client for GitHub could not be opened. The app goes on without its tools. |
| `tools.engine.start_failed` | `ERROR` | The tools engine did not start. The app goes on without its tools. |
| `tools.settings.not_applied` | `ERROR` | The tools go on with what was set before. |
| `tools.count.failed` | `WARN` | Nobody can tell how many tools are missing, so /healthz leaves the number out and says degraded. |
| `tools.engine.killed` | `WARN` | The tools engine did not end in time, so the commands it still ran were ended. |
| `tools.engine.off` | `WARN` | No folder is named for the tools, so there are none. |
| `tools.first_install.failed` | `WARN` | A missing tool could not be installed. Tabs open all the same, without it. |
| `tools.first_install.not_queued` | `WARN` | Missing tools are not installed at this start. |
| `tools.first_install.unknown` | `WARN` | Nobody can tell how the installation of missing tools ended. Tabs open all the same. |
| `tools.first_refresh.not_queued` | `WARN` | The list of what can be installed stays as it is until the next look. |
| `tools.first_update.not_queued` | `WARN` | Newer versions of the tools wait for the next look. |
| `tools.folder.not_on_path` | `WARN` | Neither Kiro nor a tab finds the tools that are installed, although /healthz says ok. |
| `tools.github.limited_with_token` | `WARN` | GitHub holds back what is asked, so a job failed. Others can fail like it meanwhile. |
| `tools.github.limited_without_token` | `WARN` | GitHub holds back what is asked, so a job failed. Others can fail like it meanwhile. |
| `tools.gitlab.limited` | `WARN` | GitLab holds back what is asked, so a job failed. Others can fail like it meanwhile. |
| `tools.language_servers.none` | `WARN` | No language server is turned on, so Kiro knows less of your code. |
| `tools.language_servers.unknown` | `WARN` | The list of tools cannot be read, so nobody can tell whether a language server is turned on. |
| `tools.first_install.cancelled` | `INFO` | The installation of missing tools was called off. No tool is at fault, and tabs open all the same. |
| `tools.first_install.done` | `INFO` | Every tool that is turned on is there. |
| `tools.first_install.started` | `INFO` | Missing tools are being installed. No tab opens until that has ended. |
| `tools.first_install.stopped` | `INFO` | The app ended before the missing tools were installed. No tool is at fault. |
| `tools.github.with_token` | `INFO` | The reads of GitHub carry the token of the settings. |
| `tools.github.without_token` | `INFO` | GitHub allows 60 requests an hour for each address. |

## Sandbox

| Line | Level | What it says |
| --- | --- | --- |
| `sandbox.bwrap.unexpected` | `WARN` | The sandbox is off, and yet a bwrap is on PATH. Kiro can say that it is on, while no command runs. |
| `sandbox.check.failed` | `WARN` | The sandbox does not work on this host, so Kiro cannot run commands. |
| `sandbox.network_folder.not_created` | `WARN` | The network mode "common dependencies" of the sandbox does not work. "Block all" and "allow all" do. |
| `sandbox.check.passed` | `INFO` | Kiro's commands run in the sandbox. |
