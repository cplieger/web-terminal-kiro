# Contributing to web-terminal-kiro

The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply. This page has what is special here.

## Scope

| Folder | What it is |
| --- | --- |
| `internal/app` | The app: its settings, its calls, its tabs, and what can be wrong with it |
| `internal/kiro` | How kiro-cli is installed, started and read |
| `internal/toolset`, `internal/sandbox`, `internal/tone` | The tools, the check of the command sandbox, and the tones of kiro-cli |
| `page/` | What Vite builds: the words, the settings' order, and the tests in real browsers |
| `sandbox/` | The two security profiles, and the programs that stand in for bubblewrap |
| `alerts/` | The alert rules with their tests |

The rest comes from libraries, so a change there belongs in their repositories:

- how kiro-cli is downloaded and checked, and the tools engine: [toolbelt](https://github.com/cplieger/toolbelt)
- how the terminal draws, takes input or reconnects: [web-terminal-ui](https://github.com/cplieger/web-terminal-ui)
- the server around a terminal, and the wire: [web-terminal-engine](https://github.com/cplieger/web-terminal-engine)
- the pages for the sign-in, the account and the settings: [@cplieger/ui](https://github.com/cplieger/ui)

## Rules

- Never log a value of the environment, a setting or a flag. Name it. A mistake in a compose file can put a password in any of them.
- A new thing that can be wrong gets a code in `internal/app/health.go`, a sentence in `page/web/words/en.json` and, when somebody has to act, a place in `alerts/promql.yaml`. Tests hold the three together.
- After a change of the calls or the settings, run `go run -tags noui ./cmd/wiregen`. It writes the API document and the client that the page uses.

## Checks

You need Go and Node.js in the versions of `go.mod` and `page/package.json`.

1. Run `go test -race -tags noui ./...`. The tag leaves the page out, which is not built yet.
2. Run `bash tests/shell/run.sh` for the start script.
3. Run `promtool test rules alerts/promql_test.yaml`.
4. For the app in a browser, run `npm ci && npx vitest --run` in `page`. It builds the page and the program, and starts it with a stand-in for kiro-cli.

To run it by hand, build the page with `npx vite build` in `page`, copy `page/dist` to `dist`, and run `go build`. Then start it with a data folder of its own:

```sh
DATA_DIR=/path/to/data HOME=/path/to/home ./web-terminal-kiro
```

With `KIRO_CLI_VERSION` or `KIRO_CLI_TOOLS_DIR` unset, the server installs nothing and runs the `kiro-cli` on your `PATH`. That can be a shell script, as in `page/test/server.ts`.
