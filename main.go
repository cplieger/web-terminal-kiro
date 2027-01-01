// Package main serves Web Terminal for Kiro, a browser terminal around kiro-cli.
// Each created session launches one `kiro-cli chat` process in a PTY; WebSocket
// connections attach and reconnect to that session through web-terminal-engine.
package main

// Builds the JS bundle for `go:embed static`. The CSS bundle is concatenated by
// the Dockerfile instead, so no go:generate step covers it.
//
//go:generate static-src/node_modules/.bin/tsc --project static-src/tsconfig.json

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/kirocli"
	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/toolbelt/v3"
	"github.com/cplieger/toolbelt/v3/pin"
	"github.com/cplieger/web-terminal-engine/v6/osc52copy"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// staticFS holds the served asset tree. It embeds the DIRECTORY rather than a file
// list because app.js and style.css are gitignored build outputs and go:embed fails
// on a pattern matching nothing, so an allowlist would break `go vet ./...` on a
// fresh checkout. Purity is enforced outside the directive instead: add a pattern to
// BOTH .dockerignore and .gitignore before adding a step that writes into static/.
//
//go:embed static
var staticFS embed.FS

// proxies answers the proxies trusted now, and nil trusts none. Read it anew for
// each request: a trusted network leaves the host's own addresses out, and those
// can change.
type proxies func() []netip.Prefix

func (p proxies) live() []netip.Prefix {
	if p == nil {
		return nil
	}
	return p()
}

// watchTrustedProxies reads TRUSTED_PROXIES, a comma-separated list of proxy
// addresses and networks, and keeps the set current until ctx ends. Unset yields
// nil: X-Forwarded-For is ignored and the socket peer is the client. A refused
// entry counts for nothing and leaves the others alone; the warning gives
// positions only, since a compose mistake could put a credential here.
func watchTrustedProxies(ctx context.Context) proxies {
	const key = "TRUSTED_PROXIES"
	entries := strings.Split(envx.String(envx.K(key)), ",")
	if !slices.ContainsFunc(entries, func(e string) bool { return strings.TrimSpace(e) != "" }) {
		return nil
	}
	set, refused := httpserver.NewTrustedProxies(ctx, entries, slog.Default())
	if len(refused) > 0 {
		slog.Warn(key+" has refused entries; they count for nothing, the others are judged on their own",
			"positions", entryPositions(refused),
			"hint", "write a proxy as its address, such as 192.0.2.10, or as its network, such as 172.18.0.0/16; a network that names everybody, such as 0.0.0.0/0, is refused")
	}
	return set.Live
}

func entryPositions(indexes []int) []int {
	positions := make([]int, len(indexes))
	for i, idx := range indexes {
		positions[i] = idx + 1
	}
	return positions
}

// allowedHosts reads ALLOWED_HOSTS into the policy the host check and
// crossOrigin share. Rebinding makes Origin and Host agree, so only a Host
// allowlist closes it (CWE-346). The policy is always active: unset, blank or
// all-refused admits only a request over loopback
// (WithLoopbackExempt), such as the healthcheck. A refused entry is warned by
// position only, since a compose mistake could put a credential here.
func allowedHosts() *httpserver.HostPolicy {
	const key = "ALLOWED_HOSTS"
	policy, refused := httpserver.ParseHostSetting(key, httpserver.SplitHostSetting(envx.String(envx.K(key))),
		httpserver.WithLoopbackExempt(true))
	switch {
	case len(refused.Setting) > 0:
		slog.Warn(key+" has entries no browser-sent Host can match; dropped them, the host check stays active",
			"positions", entryPositions(refused.Setting), "kept", policy.Size(),
			"hint", "use bare host names or IPs only (no scheme, path or CIDR), e.g. localhost,192.0.2.5,webterm.example.com; a lone port like :9848 belongs in LISTEN_ADDR; with none kept, only a request over loopback is answered")
	case policy.Size() == 0:
		slog.Warn(key+" is unset or blank; every host is refused until it is listed, except over loopback",
			"hint", "set "+key+" to every host name or IP you browse to, e.g. localhost,192.0.2.5,webterm.example.com; a browser reaching a container through a published port is not on its loopback, so list localhost too")
	}
	return policy
}

// resolveScrollback reads the retained-history depth from the env var the ENGINE
// owns (terminal.ScrollbackEnvVar), returning nil when the operator set nothing so
// the session factory omits the option and the engine's own default applies. The
// variable is shared with web-terminal-server and marotte, so its name and its
// clamping policy live in the engine. This app owns only the failure posture: warn
// by NAME and fall back, because retained history is not a safety property.
func resolveScrollback() *int {
	// The error is deliberately NOT logged — it wraps *strconv.NumError, which
	// carries the rejected value.
	n, ok, err := envx.IntStrict(envx.K(terminal.ScrollbackEnvVar))
	if err != nil {
		slog.Warn("ignoring a malformed retained-history depth; using the engine default",
			"env", terminal.ScrollbackEnvVar, "default_lines", terminal.DefaultScrollbackCapacity)
		return nil
	}
	if !ok {
		return nil
	}
	capacity, reason := terminal.ClampScrollbackCapacity(n)
	if reason != "" {
		slog.Warn(reason)
	}
	return &capacity
}

// resolveMaxSessions reads how many tabs can be open at once from the env var the
// engine owns. With a value it cannot use, the engine's default stays. That is an error,
// named without the value: the limit guards the host's memory, and the default can be more
// than what was meant.
func resolveMaxSessions() int {
	n, ok, err := envx.IntStrict(envx.K(terminal.MaxSessionsEnvVar))
	if err != nil || n < 0 {
		slog.Error("ignoring an unusable limit for open tabs; using the default",
			"env", terminal.MaxSessionsEnvVar, "default", terminal.DefaultMaxSessions,
			"hint", "set a whole number, or 0 for no limit")
		return terminal.DefaultMaxSessions
	}
	if !ok {
		return terminal.DefaultMaxSessions
	}
	return n
}

// catalogRefreshKey is the env var parseCatalogRefresh interprets and names in its
// by-name-only warning. main() reads the value under the same name from here, so
// the key has one home.
const catalogRefreshKey = "TOOL_CATALOG_REFRESH"

// parseCatalogRefresh turns TOOL_CATALOG_REFRESH into the tools catalog's refresh
// interval through scheduler.ParseInterval, with toolbelt.DefaultCatalogRefresh as
// the default and toolbelt.MinCatalogRefresh and toolbelt.MaxCatalogRefresh as the
// bounds. Any result other than ModeBuiltin gives 0, which turns the schedule off.
func parseCatalogRefresh(raw string) time.Duration {
	s := scheduler.ParseInterval(raw, toolbelt.DefaultCatalogRefresh,
		scheduler.WithBounds(toolbelt.MinCatalogRefresh, toolbelt.MaxCatalogRefresh),
		scheduler.WithName(catalogRefreshKey))
	if s.Mode != scheduler.ModeBuiltin {
		return 0
	}
	return s.Interval
}

// sessionCommand builds the per-session PTY command: `kiro-cli chat` behind a sign-in
// guard that runs `kiro-cli login --use-device-flow` in the terminal first when `whoami`
// exits non-zero. The device flow is the only sign-in that works here: kiro-cli's
// default flow opens a browser on THIS host, a headless container. Only the final chat
// and resumeCheck get the tab's OSC7577_TOKEN. The script never interpolates cliPath or
// chatArgs ($0 and the positional params), so shell metacharacters cannot inject into
// it. Called once per SESSION, because cliPath is the manager's ACTIVE version directory.
func sessionCommand(cliPath string, chatArgs ...string) []string {
	const script = `if ! command -v "$0" >/dev/null 2>&1; then
printf '%s\n' 'kiro-cli is not installed or not on PATH. The first-boot install may have failed. Check the container logs and /healthz.'
exit 1
fi
if ! (unset OSC7577_TOKEN; exec "$0" whoami) >/dev/null 2>&1; then
printf '%s\n' 'kiro-cli is not signed in. Starting the device-flow sign-in.' 'Tap or click the URL it prints. Confirm the code there. The chat starts here on its own.' ''
(unset OSC7577_TOKEN; exec "$0" login --use-device-flow) || exit 1
fi
if [ -n "${WT_RESUME_RECORD-}" ]; then
"${WT_RESUME_CHECK-}" resume-check
case $? in
0) ;;
3)
printf '%s\n' 'The saved conversation is gone or damaged. Starting a new chat.'
skip='' opts=1
for a do
shift
if [ -n "$skip" ]; then skip=''; continue; fi
if [ "$a" = -- ]; then opts=''; fi
if [ -n "$opts" ] && [ "$a" = --resume-id ]; then skip=1; continue; fi
set -- "$@" "$a"
done
;;
*)
printf '%s\n' 'The saved conversation could not be checked. Close this tab and open a new one.'
exit 1
;;
esac
fi
unset WT_RESUME_RECORD WT_RESUME_CHECK
exec "$0" chat "$@"`
	return append([]string{"/bin/sh", "-c", script, cliPath}, chatArgs...)
}

// chatArgsAt is the index of the first chat arg in a sessionCommand argv.
const chatArgsAt = 4

// resumeRecordKey names the local record a restored tab resumes. sessionCommand drops the
// tab's --resume-id when, right before kiro-cli starts, resumeCheck finds the record no
// longer names the conversation: kiro-cli 3.8.0 resumes a remote session under an id it
// cannot read locally (tui.js Lgn), and no option forbids that.
const resumeRecordKey = "WT_RESUME_RECORD"

// version comes with the finished image, which is built and tested before it has one. A tab must
// not inherit the variable: a program that somebody builds there can read the same one.
var version = func() string {
	v := cmp.Or(os.Getenv("BUILD_VERSION"), "dev")
	_ = os.Unsetenv("BUILD_VERSION")
	return v
}()

// main is the process's ONLY exit site. Everything else lives in run, which
// reports failure by returning an error, so no startup branch can exit past a
// pending defer and skip the subsystem teardown.
func main() {
	// Started through the image's launcher link, this binary is kiro-cli's
	// agent-engine node (enginetuning.go), not the server.
	if filepath.Base(os.Args[0]) == kasNodeLauncherName {
		err := execKasNode(os.Getenv(kasRealNodeKey), os.Args[1:])
		fmt.Fprintln(os.Stderr, kasNodeLauncherName+":", err)
		os.Exit(127)
	}
	// Started through the image's xclip link, this binary is the clipboard tool
	// kiro-cli copies with.
	if slices.Contains(osc52copy.Names(), filepath.Base(os.Args[0])) {
		os.Exit(clipboardCopy())
	}
	// Started through the image's paplay link, this binary is the player kiro-cli
	// plays its notification tones with.
	if slices.Contains(toneStandinNames, filepath.Base(os.Args[0])) {
		os.Exit(toneMain(os.Args[1:], openControllingTTY, os.Stderr))
	}
	if len(os.Args) > 1 {
		os.Exit(command(os.Args[1:], os.Stdout, os.Stderr))
	}
	if err := run(); err != nil {
		reportStartupFailure(os.Stderr, err)
		os.Exit(1)
	}
}

// command runs the verb args names. Any other word would have started a second server on the
// same folder. It is not repeated in the answer, since it can be a secret.
func command(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 {
		switch args[0] {
		case resumeCheckArg:
			return resumeCheckMain()
		case "health":
			return healthMain(stderr)
		case "version":
			fmt.Fprintln(stdout, version)
			return 0
		}
	}
	fmt.Fprintln(stderr, "usage: web-terminal-kiro [health | version]\nWithout a word it starts the server.")
	return 2
}

// logFormat is the encoding of both the app's handler and the failure record.
const logFormat = slogx.Text

// reportStartupFailure writes the one record of a failed start through a
// private handler fixed at ERROR: LOG_LEVEL accepts levels above error, which
// would filter the record out, and lowering the shared level instead would let
// an in-flight request's own ERROR past the operator's filter. The failure
// branches in run carry their operator hint inside the returned error, so a
// startup failure produces exactly this one ERROR line. stage is what a log
// query keys on, so it stays a stable value.
func reportStartupFailure(w io.Writer, err error) {
	h, _ := slogx.NewHandler(slogx.Options{Output: w, Format: logFormat, Level: slog.LevelError})
	slog.New(h).Error("web-terminal-kiro exited with error", "stage", stageOf(err), "error", err)
}

func clipboardCopy() int {
	return osc52copy.Main(os.Args[0], os.Args[1:], osc52copy.Streams{Stdin: os.Stdin, Stderr: os.Stderr})
}

// shutdownGrace bounds the whole graceful stop: the drain, then the session
// teardown inside whatever the drain left. The engine's own budget guidance is
// larger than this (it bounds a stubborn child's reap at 5s, and the containment
// and marker ladders each spend several grace windows on top), so a stop with
// many live tabs can overrun it. That is the deliberate choice: this server would
// rather log the overrun than hold the container past its stop timeout.
const shutdownGrace = 5 * time.Second

// The startup stages a failure can be attributed to. Values, not messages: these
// are the strings an operator's log search matches, so changing one is a breaking
// change to the log surface.
const (
	stageWorkDir = "work_dir" // the /workspace mount is absent, cannot be entered or is not a directory
	stageStatic  = "static"   // the embedded static tree is unusable
	stageListen  = "listen"   // the listener could not bind
	stageServe   = "serve"    // the HTTP server exited with an error
	// stageUnknown is emitted for a failure nobody attributed, so the field is
	// ALWAYS present: an absent field would make a query distinguish "no stage"
	// from "no match", and a new failure path that forgets to attribute itself
	// shows up as an explicit unknown rather than as silence.
	stageUnknown = "unknown"
)

// stageError attributes a startup failure to a stage without changing what the
// error says. It carries no message of its own precisely so the wrapped text stays
// the operator's hint, unchanged.
type stageError struct {
	err   error
	stage string
}

func (e *stageError) Error() string { return e.err.Error() }

func (e *stageError) Unwrap() error { return e.err }

// atStage attributes err to a stage.
func atStage(stage string, err error) error {
	return &stageError{stage: stage, err: err}
}

// stageOf reports the stage a failure was attributed to, or stageUnknown.
func stageOf(err error) string {
	if se, ok := errors.AsType[*stageError](err); ok {
		return se.stage
	}
	return stageUnknown
}

// setupLogging installs the slog handler. Parse the level BEFORE Setup so the
// handler installs at the configured level; warn AFTER Setup so the warning emits
// through the configured handler (the slogx contract).
func setupLogging() {
	logLevel, ok := slogx.ParseLevel(envx.String(envx.K("LOG_LEVEL")), slog.LevelInfo)
	slogx.Setup(slogx.Options{Format: logFormat, Level: logLevel})
	if !ok {
		// Field-name-only: a compose expansion mistake could put a secret in the
		// value, so the raw string never reaches the log.
		slog.Warn("unparseable LOG_LEVEL; using the info default",
			"hint", "use debug, info, warn, or error")
	}
}

// checkWorkDir refuses a work directory this process cannot enter, in one of
// three shapes: absent, present but cannot be entered, or not a directory. Only an
// absent directory is a missing-mount mistake, and the other two would send the
// operator to add a mount that is already there, so each error carries its own
// remedy. No error names the path, which a miswired variable could fill with a
// credential (CWE-532).
func checkWorkDir(workDir string) error {
	fi, err := os.Stat(workDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return atStage(stageWorkDir, errors.New("WORK_DIR does not exist: bind-mount a host directory to /workspace in compose.yaml"))
	case err != nil:
		// Present but unstattable: EACCES on a parent, ELOOP on a symlinked
		// target, an EIO from the backing volume.
		return workDirNotEnterable(errors.Unwrap(err))
	// The engine sets cmd.Dir here, so a regular file passes startup and fails
	// only when the PTY child can't spawn on first connect.
	case !fi.IsDir():
		return atStage(stageWorkDir, errors.New("WORK_DIR is not a directory: the mount target is a file or device; bind-mount a host directory to /workspace in compose.yaml"))
	}
	if errno := workDirSearch(workDir); errno != nil {
		return workDirNotEnterable(errno)
	}
	return nil
}

// workDirSearch is searchErrno, held in a var so a test running as root, which
// the kernel never denies search, can still drive the refusal.
var workDirSearch = searchErrno

// workDirNotEnterable takes the errno alone: the *fs.PathError around it quotes
// the path.
func workDirNotEnterable(errno error) error {
	return atStage(stageWorkDir, fmt.Errorf("WORK_DIR cannot be entered: the mount exists but this process cannot enter it; check the bind source's permissions and its parent directories: %w", errno))
}

// warnIfExposed warns when LISTEN_ADDR is not loopback: a client that can
// reach the port gets an UNAUTHENTICATED kiro-cli PTY.
//
// An unparseable address warns, then fails at Listen with its own error. The
// warning omits the address, which a miswired variable could fill with a
// credential.
func warnIfExposed(addr string) {
	if !httpserver.ExposedBind(addr) {
		return
	}
	slog.Warn("LISTEN_ADDR is a non-loopback address serving an UNAUTHENTICATED kiro-cli shell; front it with an authenticating reverse proxy",
		"hint", "any client that can reach this port gets a kiro-cli PTY with filesystem access to /workspace and the /config home (auth tokens, ssh keys, gitconfig)")
}

// run is the composition root: it wires the tools engine, the kiro-cli install
// manager, the route table and the HTTP server, then blocks on the signal-driven
// lifecycle. Keeping the body here rather than in main is what lets the deferred
// teardown run on every failure path.
func run() error {
	stripInheritedResumeToken()
	setupLogging()

	// Every long-lived goroutine in run() exits on this context; the pre-drain hook
	// cancels it. Created before startTools so no goroutine gets context.Background().
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	addr := listenAddr()
	warnIfExposed(addr)
	// First side effect outside the process: TestPaplayToneReachesStatusStream relies on a
	// missing WORK_DIR exiting here before anything under /config is touched.
	workDir := cmp.Or(envx.String(envx.K("WORK_DIR")), "/workspace")
	if err := checkWorkDir(workDir); err != nil {
		return err
	}
	scrollback := resolveScrollback()

	// One read of the tools root, for toolbelt (ConfigDir and ToolsDir) and the
	// kiro-cli install manager (Root). Empty outside the container.
	kiroToolsDir := envx.String(envx.K("KIRO_CLI_TOOLS_DIR"))
	ghToken, ghTokenEnv, passedOver := githubToken()
	for _, err := range passedOver {
		slog.Warn("tools: a GitHub token setting gives no token and is passed over", "error", err,
			"hint", "give it a value, or remove the line")
	}

	tools := startTools(baseCtx, &baseTools{
		configDir:   configMountDir,
		toolsDir:    kiroToolsDir,
		catalogPath: cmp.Or(envx.String(envx.K("TOOL_CATALOG_PATH")), "/app/tool-catalog.json"),
		bundledToolsPaths: []string{
			cmp.Or(envx.String(envx.K("BUNDLED_TOOLS_PATH")), "/app/bundled-tools.json"),
		},
		// docs/tools.md, The catalog, says which catalog the engine uses at start
		// and how a refresh replaces it.
		catalogURL:      cmp.Or(envx.String(envx.K("TOOL_CATALOG_URL")), toolbelt.DefaultCatalogURL),
		refreshInterval: parseCatalogRefresh(envx.String(envx.K(catalogRefreshKey))),
		githubToken:     ghToken,
		githubTokenEnv:  ghTokenEnv,
	})

	trustedProxies := watchTrustedProxies(baseCtx)

	hostPolicy := allowedHosts()

	// KIRO_CLI_CHAT_ARGS appends extra launch flags to the per-session `kiro-cli
	// chat` command (whitespace-separated, e.g. "--effort high"). The values reach chat as
	// positional shell params (see sessionCommand), never via string splicing.
	chatArgs := strings.Fields(envx.String(envx.K("KIRO_CLI_CHAT_ARGS")))
	if len(chatArgs) > 0 {
		// Field-count-only: a compose expansion mistake or a value-bearing flag
		// could put a secret in the args.
		slog.Info("appending extra kiro-cli chat flags", "chat_args_count", len(chatArgs))
	}

	// No idle reaping: a session outliving its browser is the resume feature. The
	// engine's limit on open sessions and the create-rate limiter are the bounds.
	kiro := startKiroCLI(&baseKiro{
		version:     envx.String(envx.K("KIRO_CLI_VERSION")),
		sha256:      envx.String(envx.K("KIRO_CLI_SHA256")),
		sha256ARM64: envx.String(envx.K("KIRO_CLI_SHA256_ARM64")),
		toolsDir:    kiroToolsDir,
		chatArgs:    chatArgs,
	})
	sandbox := startSandbox(baseCtx, parseSandboxOptIn(), workDir, envx.String(envx.K("HOME")))
	go sandbox.watch(baseCtx)
	tuning := newEngineTuning(parseHighThroughput(), envx.String(envx.K(nodeValidatedKey)), kirocli.EnvFromOS(), kiro.engineBinary, kiro.engineVersion)

	mux := http.NewServeMux()
	var ready atomic.Bool

	// The saved tab set, read before anything can save over it.
	tabsFile, held := holdTabs(baseCtx, configMountDir, tabsLockWait)
	defer runtime.KeepAlive(held) // a lease that is collected gives its lock back; this one ends with the process
	store := newTabStore(configMountDir, tabsFile)
	if store == nil {
		slog.Info("tab restore off: no folder to keep the tabs in", "path", configMountDir)
	}
	set, restoreOK := store.load(baseCtx)

	// True from boot until the restorer finished; holds session creation, the layout read
	// and the pollers' alias changes meanwhile so nothing claims what the restore brings back.
	var restorePending atomic.Bool
	restorePending.Store(restoreOK && len(set.Sessions) > 0)

	pollers := newSessionPollers(envx.String(envx.K("HOME")), restorePending.Load)

	// The subsystem teardown, named once and deferred once, so a third subsystem is
	// added in one place. Every return below runs it.
	defer func() {
		kiro.stop()
		tools.close()
	}()

	// The static tree's two derivatives, assembled together and fail-loud, then
	// handed to their own consumers: the serving handler to the route table, the
	// hash-pinned CSP to buildHandler's SecurityHeaders layer. The root builds them
	// because it is the only place that consumes both.
	staticSrv, cspPolicy, err := buildStaticSurface(staticFS)
	if err != nil {
		return atStage(stageStatic, fmt.Errorf("the embedded static tree is unusable: %w"+
			" (this is a build defect, not a runtime setting: the embedded static/index.html must carry at least one inline <script> and exactly one inline <style> block;"+
			" rebuild the image — go generate ./... plus the Dockerfile static build. The container will crash-loop under its restart policy until it is rebuilt.)", err))
	}

	var pendingSet *terminal.SessionSet
	if restorePending.Load() {
		pendingSet = &set
	}
	deps := &routeDeps{
		static:          staticSrv,
		cmd:             kiro.cmd,
		sessionEnv:      sandbox.sessionEnv(kiro.env),
		engineEnv:       tuning.env,
		sessionActivity: pollers.workflows.sessionActivity,
		managerOptions:  store.managerOptions(pendingSet),
		workDir:         workDir,
		uploadDir:       defaultUploadDir,
		scrollback:      scrollback,
		maxSessions:     resolveMaxSessions(),
		ready:           &ready,
		kiroReady:       kiro.ready,
		restoring:       restorePending.Load,
		kiroRescan:      kiro.rescan,
		tools:           tools.engine,
		toolsSyncing:    tools.syncing,
		toolsState:      tools.state,
		toolsMissing:    tools.missing,
		containment:     startContainment(),
		sandbox:         sandbox.state,
		home:            homeState(envx.String(envx.K("HOME")), configMountDir),
	}
	build := newSessionBuilder(deps)
	mgr := registerRoutes(mux, deps, build(nil))
	shutdownSessions := newSessionShutdown(cancelBase, mgr)

	ln, err := httpserver.Listen(context.Background(), httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: addr})
	if err != nil {
		return atStage(stageListen, err)
	}

	// WithSlogErrorLog keeps net/http's own diagnostics in the slog stream; Warn, not
	// Error, since net/http's accept path retries itself.
	handler := buildHandler(mux, trustedProxies, cspPolicy, hostPolicy)
	newServer := func() *http.Server {
		srv := httpserver.New(handler, httpserver.WithSlogErrorLog(slog.LevelWarn))
		// BaseContext hands every request a context the WithPreDrain hook below
		// cancels on shutdown; see that hook for why cancelling baseCtx rather than
		// srv.Shutdown is what unblocks the always-open SSE stream.
		srv.BaseContext = func(net.Listener) context.Context { return baseCtx }
		return srv
	}

	// Bound to baseCtx, which the pre-drain hook cancels.
	go pollers.run(baseCtx, mgr)
	var restorer *tabRestorer
	if restorePending.Load() {
		restorer = newTabRestorer(pollers.titles, workDir, &set, build, &restorePending)
	}
	// The sweep goes first: a restored tab resuming onto a stale lock would refuse to open.
	go func() {
		sweepStaleKiroLocks(baseCtx, pollers.titles.sessionsRoot)
		if restorer != nil {
			restorer.run(baseCtx, mgr, func() bool {
				kiroOK, _ := kiro.ready()
				return kiroOK && !tools.syncing()
			})
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer stop()

	slog.Info("web-terminal-kiro listening", "version", version, "addr", addr, "work_dir", workDir)
	ready.Store(true)

	// The pre-drain hook flips readiness false and cancels baseCtx, which ends the
	// open /api/sessions/events streams; srv.Shutdown does not interrupt them.
	serveToolCommands(ctx, ln, newServer())
	if err := httpserver.Run(ctx, newServer(), ln,
		httpserver.WithTeardown(shutdownSessions),
		httpserver.WithShutdownGrace(shutdownGrace),
		httpserver.WithPreDrain(func(context.Context) {
			ready.Store(false)
			cancelBase()
			slog.Info("shutting down", "cause", context.Cause(ctx))
		})); err != nil {
		// Clear readiness before shutting sessions down: the fast-death Warn in
		// registerRoutes keys on it to distinguish app-initiated process
		// cancellation from a spontaneous early child failure, so this fatal path
		// must clear it too or a teardown emits a false broken-install alert.
		ready.Store(false)
		// This path gets its own budget: httpserver builds a teardown context only
		// on the graceful path, and it returns before the pre-drain hook here.
		tctx, cancelTeardown := context.WithTimeout(context.Background(), shutdownGrace)
		shutdownSessions(tctx)
		cancelTeardown()
		return atStage(stageServe, fmt.Errorf("http server exited: %w", err))
	}
	return nil
}

// The layout facts this app brings to the kiro-cli install: where the convenience
// symlink goes, and where the manager's former links sit.
const (
	// kiroLinkDir holds the convenience symlink a `docker exec` shell resolves
	// kiro-cli through. The install manager is its only writer, and the image PATH
	// lists it before toolbeltBinDir, so a toolbelt tool named kiro-cli cannot
	// take the bare name from the pinned binary.
	kiroLinkDir = "kiro-cli-bin"
	// toolbeltBinDir is the toolbelt engine's link dir. The manager's former
	// kiro-cli links can sit here, and the manager retracts them (FormerLinkDirs).
	toolbeltBinDir = "bin"
)

// baseKiro carries startKiroCLI's inputs: the three Renovate-pinned literals the
// entrypoint exports, the tools tree they install into and this deployment's extra
// chat flags.
type baseKiro struct {
	version     string
	sha256      string
	sha256ARM64 string
	toolsDir    string
	chatArgs    []string
}

// kiroRuntime is the running kiro-cli subsystem handed to the routes. Every field
// is a function because the answers CHANGE while the server runs: the install
// completes after the listener binds, so an argv or a PATH captured at boot would
// freeze the first (empty) answer forever.
type kiroRuntime struct {
	// cmd builds one session's argv. Called per session, so the next tab picks up
	// a version switch.
	cmd func() []string
	// env is the per-session environment overlay, or nil when there is nothing to
	// add. The engine appends it last, so PATH here wins.
	env func() []string
	// engineBinary is the active kiro-cli, the binary that embeds the agent
	// engine and its Node.js, or "" while none is installed.
	engineBinary func() string
	// engineVersion is the active kiro-cli's version, or "" while none is
	// active or, for a kiro-cli this app did not install, unknown.
	engineVersion func() string
	// ready is the /healthz and session-create verdict plus its 503 reason, or
	// nil when this app does not own the install (a bare `go run` with no pins)
	// and readiness stays pure-listener.
	ready func() (bool, string)
	// rescan re-derives the active version from disk without downloading, or nil
	// when there is no manager. It backs the loopback repair endpoint.
	rescan func(context.Context) (bool, error)
	// stop cancels the background install and waits for its end, so nothing writes
	// to the tools folder after it.
	stop func()
}

// unmanagedKiroRuntime is the runtime for a process with no pins in its
// environment: a bare `go run` outside the container. kiro-cli is resolved by bare
// name through the developer's own PATH and there is no install to gate on, so the
// readiness policy is total and permissive. In the image entrypoint.sh always
// exports the pins, so this shape is unreachable there.
func unmanagedKiroRuntime(chatArgs []string) kiroRuntime {
	argv := sessionCommand(kiroName, chatArgs...)
	return kiroRuntime{
		cmd: func() []string { return argv },
		env: func() []string { return nil },
		engineBinary: func() string {
			p, _ := exec.LookPath(kiroName)
			return p
		},
		engineVersion: func() string { return "" },
		ready:         func() (bool, string) { return true, "" },
		stop:          func() {},
	}
}

// unavailableKiroRuntime is the runtime for a container that CANNOT install
// kiro-cli: the pins it was handed are unusable, so no version can ever be
// activated. It reports unready rather than pretending, which gates session
// creation and surfaces the fault on /healthz instead of letting every terminal
// die one by one. Degraded, never fatal: the HTTP surface and the `docker exec`
// repair path stay alive, per this app's failure posture.
func unavailableKiroRuntime() kiroRuntime {
	return kiroRuntime{
		cmd:           func() []string { return sessionCommand(kiroName) },
		env:           func() []string { return nil },
		engineBinary:  func() string { return "" },
		engineVersion: func() string { return "" },
		ready:         func() (bool, string) { return false, reasonUnavailable },
		stop:          func() {},
	}
}

// The readiness reasons this app puts on the wire, one per operator situation.
//
// The install manager reports a TYPED reason because the wording a consumer shows
// its users is the consumer's. These four literals ARE that wording, and they are a
// published contract: an operator reads them from `docker inspect` and a monitoring
// probe, they are the 503 body of POST /api/sessions, and they are the reason text
// /healthz serves. kiroReasonText is the single place they are produced.
const (
	// reasonInstalling also covers the first activation's data dir cleanup.
	reasonInstalling = "kiro-cli installing"
	reasonRetrying   = "kiro-cli install retrying"
	// reasonUnavailable is also the fallback for a rescan with no verdict to read,
	// and for a reason a future library version adds: a state we cannot name still
	// blocks sessions.
	reasonUnavailable = "kiro-cli unavailable"
	// reasonSettings is pin.ReasonAssertion in this app's terms. The only
	// REQUIRED assertion here is app.disableAutoupdates, so
	// a withheld verdict means exactly that the binary may replace itself and
	// invalidate the verified digest.
	reasonSettings = "kiro-cli required settings not enforced"
)

// kiroReasonText renders the install manager's typed reason as the reason
// /healthz, the session-create gate and the repair hook serve. ReasonReady maps
// to "", which every one of those surfaces omits.
func kiroReasonText(why pin.Reason) string {
	switch why {
	case pin.ReasonReady:
		return ""
	case pin.ReasonInstalling:
		return reasonInstalling
	case pin.ReasonRetrying:
		return reasonRetrying
	case pin.ReasonUnavailable:
		return reasonUnavailable
	case pin.ReasonAssertion:
		return reasonSettings
	}
	return reasonUnavailable
}

// startKiroCLI builds the kiro-cli install manager and starts the install in the
// background, bind-first: the listener comes up immediately and only readiness and
// SESSION CREATION wait, so a first-boot download answers 503 with a reason instead
// of refusing connections. Three shapes come out of it — no pins (a bare `go run`),
// pins the manager cannot use (unready, so the fault is reported rather than
// hidden), and the managed install — and no operator input selects among them.
func startKiroCLI(cfg *baseKiro) kiroRuntime {
	if cfg.version == "" || cfg.toolsDir == "" {
		slog.Warn("no kiro-cli pins in the environment: resolving kiro-cli by bare name and installing nothing",
			"hint", "expected outside the container (bare `go run`); in the image entrypoint.sh exports KIRO_CLI_VERSION, both digests and KIRO_CLI_TOOLS_DIR")
		return unmanagedKiroRuntime(cfg.chatArgs)
	}
	mgr, err := pin.New(kiroInstallConfig(cfg))
	if err != nil {
		slog.Error("kiro-cli install manager could not be built from the exported pins; no version can be installed, so sessions stay gated",
			"error", err,
			"hint", "this is an image defect: check the KIRO_CLI_VERSION / KIRO_CLI_SHA256 / KIRO_CLI_SHA256_ARM64 literals in entrypoint.sh")
		return unavailableKiroRuntime()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cleanup := newKiroDataCleanup()
	var running sync.WaitGroup
	running.Go(func() { cleanup.watch(ctx, mgr.Version) })
	running.Go(func() {
		// EnsureWithRetry already logs the error with the attempt count and the
		// in-container repair hint, and nothing here could act on it: the server
		// must stay up either way.
		_ = mgr.EnsureWithRetry(ctx)
	})
	// Copied out of cfg so the long-lived closure below owns its own value rather
	// than a pointer into the composition root's config.
	chatArgs := cfg.chatArgs
	return kiroRuntime{
		cmd:           func() []string { return sessionCommand(mgr.Path(), chatArgs...) },
		env:           mgr.PathEnv,
		engineBinary:  mgr.Path,
		engineVersion: mgr.Version,
		ready:         managedReady(mgr.Ready, cleanup),
		rescan:        mgr.Rescan,
		stop: func() {
			cancel()
			running.Wait()
		},
	}
}

// managedReady is the install manager's verdict, held back until the data dir
// cleanup has run for the first version it activates, so no session starts
// while that cleanup deletes another version's runtime.
func managedReady(mgr func() (bool, pin.Reason), cleanup *kiroDataCleanup) func() (bool, string) {
	return func() (bool, string) {
		ok, why := mgr()
		if ok && !cleanup.settled() {
			return false, reasonInstalling
		}
		return ok, kiroReasonText(why)
	}
}

// The kiro-cli release profile: what is true of the package whatever deploys it.
const (
	kiroName        = "kiro-cli"
	kiroURLTemplate = "https://desktop-release.q.us-east-1.amazonaws.com/{version}/kirocli-{arch}.zip"
	kiroNotice      = "kiro-cli is proprietary AWS Content; by installing it you accept the AWS Customer Agreement at https://kiro.dev/license/"
	// noAutoUpdateVar turns kiro-cli's self-updater off under any HOME. Without it, or HOME's
	// app.disableAutoupdates, the updater replaces the executable the process ran from when it
	// exits, a pinned version directory included.
	noAutoUpdateVar = "KIRO_NO_AUTO_UPDATE"
)

// kiroSpawnEnv is env with kiro-cli's self-updater turned off as its last entry, which wins over
// an earlier value because os/exec keeps a key's last one. Every kiro-cli process this server
// starts takes its environment overlay from here. env is not modified.
func kiroSpawnEnv(env []string) []string {
	return append(slices.Clip(env), noAutoUpdateVar+"=1")
}

// kiroInstallConfig is this app's install of the kiro-cli release: the profile, the
// pins, the tools tree and the local policy.
//
// A function rather than an inline literal so the namespace test can build a manager
// from the EXACT configuration production runs: the collision it guards is a property
// of these values, not of a copy of them.
func kiroInstallConfig(cfg *baseKiro) *pin.Config {
	return &pin.Config{
		Name:        kiroName,
		URLTemplate: kiroURLTemplate,
		ArchTokens: map[string]string{
			"amd64": "x86_64-linux",
			"arm64": "aarch64-linux",
		},
		ArtifactDir: "kirocli/bin",
		ProbeArgs:   []string{"--version"},
		Notice:      kiroNotice,
		Version:     cfg.version,
		// Both pins travel, whatever this container runs on; the library validates
		// the digest for the resolved GOARCH and ignores the other.
		Digests: map[string]string{
			"amd64": cfg.sha256,
			"arm64": cfg.sha256ARM64,
		},
		Root:           cfg.toolsDir,
		LinkDir:        kiroLinkDir,
		FormerLinkDirs: []string{toolbeltBinDir},
		Assertions:     kiroSettings(),
		// The probe and the assertions run before app.disableAutoupdates is set, and under any HOME.
		Env: kiroSpawnEnv(nil),
	}
}

// kiroSettings is the kiro-cli settings this app depends on, re-asserted against the
// active binary on every boot so a user override cannot outlive a restart.
// app.disableAutoupdates is the one Required entry: kiro-cli updating itself would
// replace the binary whose digest was verified, so a failure withholds readiness.
// The notification pair sends kiro-cli's alerts as OSC 9, which the page shows, and
// the server owns tab titles.
// Nothing else is set: a preference is the user's, and kiro-cli's own default stands.
func kiroSettings() []pin.Assertion {
	gate := kiroSetting("app.disableAutoupdates", "true")
	gate.Required = true
	return []pin.Assertion{
		gate,
		kiroSetting("chat.enableNotifications", "true"),
		kiroSetting("chat.notificationMethod", "osc9"),
		kiroSetting("chat.terminalTitle", "false"),
	}
}

// kiroSetting is the assertion `kiro-cli settings <key> <value>`, named after its key.
func kiroSetting(key, value string) pin.Assertion {
	return pin.Assertion{Name: key, Args: []string{"settings", key, value}}
}

// configMountDir is the image's fixed persistence path, the bind mount every
// deployment gives this container.
const configMountDir = "/config"

// baseTools carries startTools's inputs (resolved paths + the catalog-refresh
// knobs).
type baseTools struct {
	// configDir is the persistence mount (configMountDir in the container, a temp
	// dir in tests). It is NOT toolbelt's ConfigDir: the engine's config and tools
	// dirs are both the tools root below, since the manifest, the machine state and
	// the catalog cache describe the tree they now sit in.
	configDir string
	// toolsDir is the tools tree both co-owners write to: the entrypoint's exported
	// KIRO_CLI_TOOLS_DIR when present, else derived from configDir. One resolution
	// site, so the toolbelt engine and the kiro-cli install manager cannot disagree
	// about where the tree is.
	toolsDir    string
	catalogPath string
	catalogURL  string
	// githubToken is sent with the engine's GitHub API reads, never a catalog download;
	// the zero value sends them anonymously. githubTokenEnv names the variable it came from.
	githubToken    masked.Secret
	githubTokenEnv string
	// bundledToolsPaths are this app's own bundled-tools files, applied by the
	// engine over every catalog it loads. A missing file is a hard engine
	// failure by design: the four language servers the seed names live only
	// here, so running without it would leave every seeded template
	// unresolvable at enable time with nothing saying why.
	bundledToolsPaths []string
	// refreshInterval is the engine refresh cadence under toolbelt's canonical
	// policy (zero = schedule disabled, manual refresh stays available via the
	// loopback tools API).
	refreshInterval time.Duration
}

// requiredToolsList is the same required-tools.txt the image build verifies the
// baked catalog against, embedded so the RUNTIME refresh applies the identical gate
// to every fetched catalog: one source of truth, two enforcement points.
//
//go:embed required-tools.txt
var requiredToolsList string

// toolsRuntime is the running tools subsystem handed to the routes. A zero value
// (engine nil, funcs nil) means "no tools surface" — bare `go run` and tests
// outside the container.
type toolsRuntime struct {
	engine *toolbelt.Engine
	// closeGitHub closes the engine's GitHub client; close calls it once the
	// engine has stopped. Nil when the runtime has no engine.
	closeGitHub func()
	// stop cancels and joins the goroutines startTools started. Nil when the
	// runtime has no engine.
	stop func()
	// syncing reports whether the boot convergence pass is still running; session
	// creation is gated on it so the first kiro-cli never spawns before the
	// manifest's tools are on PATH.
	syncing func() bool
	// state is the reducer's verdict: syncing | ok | degraded. LIVE, not
	// boot-only: after the boot verdict it tracks the engine's counted jobs.
	// toolsHealth folds it with missing for /healthz.
	state func() string
	// missing is whole-tree convergence: enabled entries not installed. ok is
	// false until the first recount, so a premature zero cannot read as
	// convergence.
	missing func() (n int, ok bool)
}

// The three documented values of /healthz's informational tools field. Each is
// named rather than inlined because every one is written from more than one site
// and a health consumer keys on the literal.
const (
	// toolsStateSyncing is the verdict while the boot convergence pass runs (the
	// window in which POST /api/sessions answers 503 "tools installing").
	toolsStateSyncing = "syncing"
	toolsStateOK      = "ok"
	// toolsStateDegraded is the verdict for a tools subsystem or job that FAILED,
	// or a tree with tools missing, as opposed to one deliberately absent (which
	// omits the field entirely).
	toolsStateDegraded = "degraded"
)

// toolsHealth is /healthz's tools value for one read of the reducer's state and
// the convergence count: "ok" stands only when a count says nothing is missing,
// so the field never contradicts the tools_missing written beside it.
func toolsHealth(state string, missing int, counted bool) string {
	if state == toolsStateOK && (!counted || missing > 0) {
		return toolsStateDegraded
	}
	return state
}

// toolsStatus is the reducer behind /healthz's informational tools field: the boot
// verdict once, then OnJobChanged, so a repair through the loopback API heals it live.
//
// `syncing` is the initial state and the only one never re-entered, which is what makes
// it safe for the session-create gate to be derived from this same cell. `booted`
// orders the two phases: toolbelt does not order the boot reconcile's own terminal
// callback against Wait's return, so it can run before recordBoot and would otherwise
// lift the gate early.
type toolsStatus struct {
	// state is the current value, and — through the syncing state — the
	// session-create gate's only predicate. atomic rather than a mutex because
	// the job callback writes it while request handlers read it.
	state atomic.Value // string: syncing | ok | degraded
	// poke asks the convergence watcher for a recount. Buffered depth 1 and
	// written with a NON-BLOCKING send, so the job callback never waits on a
	// count. Coalescing is the intent: several job transitions in a burst need
	// one recount, not one each.
	poke chan struct{}
	// missing is the whole-tree convergence count: enabled manifest entries not
	// installed. Negative means "not counted yet", a THIRD state a plain count
	// cannot carry — a premature 0 would read as convergence.
	missing atomic.Int64
	// booted reports whether the boot verdict has been recorded. Set last by
	// recordBoot so a job transition can never overtake the verdict.
	booted atomic.Bool
	// broken says that tools.json cannot be used, as watchManifest last read it.
	broken atomic.Bool
}

// newToolsStatus returns a reducer parked in the pre-verdict boot state.
func newToolsStatus() *toolsStatus {
	s := &toolsStatus{poke: make(chan struct{}, 1)}
	s.state.Store(toolsStateSyncing)
	s.missing.Store(-1) // not counted yet, which is not the same as "none"
	return s
}

// get reads the current value for /healthz.
func (s *toolsStatus) get() string {
	v, _ := s.state.Load().(string)
	return v
}

// missingCount reports the whole-tree convergence count, and whether one has
// been taken at all.
func (s *toolsStatus) missingCount() (int, bool) {
	n := s.missing.Load()
	if n < 0 {
		return 0, false
	}
	return int(n), true
}

// requestRecount asks the watcher for a fresh convergence count without ever
// blocking the caller.
//
// The natural place to recount is OnJobChanged, but the engine delivers every
// later job change only after that callback returns, and Engine.Inventory()
// probes the whole tree. The callback pokes; the watcher goroutine counts, once
// for a burst of changes.
func (s *toolsStatus) requestRecount() {
	select {
	case s.poke <- struct{}{}:
	default: // a recount is already pending, and it will see the newer state
	}
}

// watchConvergence owns every convergence recount for the process, which is what
// makes them serialized: one goroutine, so two counts can never interleave and
// store each other's answer out of order.
//
// count returns the number of enabled manifest entries that are not installed. A count
// that failed is taken again every recountRetry, since a repair by hand of the file it
// needs can end with no job that would ask for one.
func (s *toolsStatus) watchConvergence(ctx context.Context, count func() (int, error)) {
	failed := false
	recount := func() {
		n, err := count()
		if errors.Is(err, toolbelt.ErrShuttingDown) {
			return
		}
		again := failed
		failed = err != nil
		if err != nil {
			// Back to unknown: tools_missing is absent when the count is not known. Warn,
			// since an operator fixes the file the error names.
			s.missing.Store(-1)
			if again {
				return // said once
			}
			slog.Warn("tools: convergence recount failed; /healthz omits tools_missing until a recount succeeds and reports tools=degraded once the start pass ends",
				"error", err,
				"hint", inventoryFailureHint)
			return
		}
		s.missing.Store(int64(n))
	}
	recount() // answer the question before the first job transition arrives
	for {
		var retry <-chan time.Time
		if failed {
			retry = time.After(recountRetry)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.poke:
			recount()
		case <-retry:
			recount()
		}
	}
}

// watchManifest asks problem every recountRetry whether tools.json can be used, for shown:
// a list that breaks while the server runs ends no job and no count, and /healthz reads no
// file. The engine logs what a look finds.
func (s *toolsStatus) watchManifest(ctx context.Context, problem func() error) {
	tick := time.NewTicker(recountRetry)
	defer tick.Stop()
	for {
		s.broken.Store(problem() != nil)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// shown is the state for /healthz: get's, or degraded while tools.json cannot be used.
func (s *toolsStatus) shown() string {
	if state := s.get(); state != toolsStateOK || !s.broken.Load() {
		return state
	}
	return toolsStateDegraded
}

// recountRetry is a variable so that a test can shorten it.
var recountRetry = 10 * time.Second

// inventoryFailureHint is the repair hint of every failed inventory read. The
// error names the file toolbelt refused: the manifest or its install record.
const inventoryFailureHint = "fix tools.json, or repair or delete tools-state.json (deleting it forgets every install)"

// countMissingTools reports how many ENABLED manifest entries are not installed.
func countMissingTools(eng *toolbelt.Engine) func() (int, error) {
	return func() (int, error) {
		inv, err := eng.Inventory()
		if err != nil {
			return 0, err
		}
		return countMissingFromInventory(inv.Tools), nil
	}
}

// countMissingFromInventory is the counting RULE, split from the engine call so the
// policy is testable without standing up a toolbelt tree.
//
// Disabled entries are excluded because in toolbelt v2 a disabled entry is a
// TEMPLATE — recorded intent that is deliberately not installed — so counting one
// as outstanding would make a freshly seeded volume report its templates as
// missing forever. An entry still installing DOES count: it is not on PATH yet.
func countMissingFromInventory(tools []toolbelt.ToolInfo) int {
	n := 0
	// Indexed rather than a value range: ToolInfo is 160 bytes, so copying one per
	// entry is pure waste on a tree that can hold hundreds.
	for i := range tools {
		if !tools[i].Disabled && !tools[i].Installed {
			n++
		}
	}
	return n
}

// recordBoot stores the boot convergence pass's verdict and arms the live half.
// Called once; storing a terminal verdict is also what lifts the session-create
// gate. The store order is load-bearing: state first, then booted, so no job
// transition can land between them and be mistaken for the boot outcome.
func (s *toolsStatus) recordBoot(v string) {
	s.state.Store(v)
	s.booted.Store(true)
	// The boot pass is the largest single change to the tree, so recount as soon as
	// its verdict is in rather than waiting for the next job transition.
	s.requestRecount()
}

// observeJob is the Config.OnJobChanged reducer: it folds one job state transition
// into the field. The engine calls it one change at a time and delivers the
// next change only after it returns, so it never blocks: counting the tree is
// the watcher's.
func (s *toolsStatus) observeJob(j *toolbelt.Job) {
	// Every settled job changes the tree, so each asks for a recount, cancelled ones
	// included; toolsStatusCounts is the state verdict's policy, not this.
	switch j.State {
	case toolbelt.JobDone, toolbelt.JobFailed, toolbelt.JobCancelled:
		s.requestRecount()
	}
	if !toolsStatusCounts(j.Kind) || !s.booted.Load() {
		return
	}
	switch j.State {
	case toolbelt.JobDone:
		s.state.Store(toolsStateOK)
	case toolbelt.JobFailed:
		s.state.Store(toolsStateDegraded)
	}
	// JobQueued/JobRunning are in-flight, and JobCancelled is not a fault
	// (Engine.Shutdown cancels the active job on every shutdown); both leave the last
	// settled value in place.
}

// toolsStatusCounts is the job-kind policy for the informational tools field,
// enumerated rather than defaulted to "anything that failed", so a kind toolbelt adds
// later counts only once someone decides it should. It governs the state VERDICT only,
// never the convergence recount. Counted: install (also the REPAIR path, which is what
// makes recovery observable) and reconcile. Excluded: catalog-refresh and update, whose
// common failures change nothing on disk; check-servers, which installs nothing; uninstall and disable, which are removal —
// disable also on SUCCESS, since a clean removal storing "ok" whitewashes an unrelated
// install failure.
func toolsStatusCounts(kind string) bool {
	switch kind {
	case toolbelt.JobKindInstall, toolbelt.JobKindReconcile:
		return true
	default:
		return false
	}
}

// degradedRuntime is the engine-less runtime a startTools failure returns: engine
// stays nil (no /api/tools mount) and syncing reports false (sessions ungated) while
// state reports degraded so the failure is visible on /healthz instead of looking
// like a deliberate disable.
func degradedRuntime() toolsRuntime {
	return toolsRuntime{
		syncing: func() bool { return false },
		state:   func() string { return toolsStateDegraded },
		// Not zero: zero would claim convergence for a subsystem that failed to
		// start.
		missing: func() (int, bool) { return 0, false },
	}
}

// toolsShutdownGrace bounds the tools engine's stop, which runs after the
// session teardown's shutdownGrace: the two together stay under Docker's default
// 10 s stop timeout. An install still running then has its commands killed, and
// an apt install it interrupted reports dpkg as interrupted on the next attempt.
const toolsShutdownGrace = 3 * time.Second

// close stops the engine, waiting up to toolsShutdownGrace, then stops the
// runtime's goroutines and waits for them, so none of them logs or calls the
// engine after close returns. The engine stops first because its Shutdown ends
// the probes a recount may be waiting on. The engine's GitHub client is closed
// once the engine has stopped.
func (t *toolsRuntime) close() {
	if t.engine == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolsShutdownGrace)
	defer cancel()
	err := t.engine.Shutdown(ctx)
	t.stop()
	if err != nil {
		// The engine may still be ending its work, so its GitHub client stays
		// open until the process exits.
		slog.Warn("tools engine did not stop within its grace; the commands it still ran were killed",
			"grace", toolsShutdownGrace, "error", err)
		return
	}
	t.closeGitHub()
}

// warnIfToolsBinUnreachable warns when the engine's single PATH directory
// (<toolsDir>/bin) is absent from this process's PATH. Every tool then provisions
// successfully and /healthz reports tools=ok while no session, and therefore no
// kiro-cli PATH scan, can see any of it. Sessions inherit this process's environment,
// so this process's PATH is the right thing to test. Warn, never fatal: in the
// container the cause is a compose PATH override or an image whose ENV PATH dropped
// the segment, and outside it a bare `go run` is expected to lack the derived tree.
func warnIfToolsBinUnreachable(toolsDir string) {
	binDir := filepath.Clean(filepath.Join(toolsDir, "bin"))
	for entry := range strings.SplitSeq(os.Getenv("PATH"), string(os.PathListSeparator)) {
		// No empty-entry carve-out: binDir is the Clean of a Join ending in "bin",
		// so it can never be ".", the value Clean returns for both an empty element
		// and ".".
		if filepath.Clean(entry) == binDir {
			return
		}
	}
	slog.Warn("the tools tree is not on PATH: every tool the manifest installs will be invisible to kiro-cli and to terminal sessions, even though /healthz will report tools=ok",
		"tools_bin", binDir,
		"hint", "add "+binDir+" to this process's PATH. In the container that means the image's ENV PATH (or a compose override of it) no longer leads with the tools tree entrypoint.sh exported; outside it, a bare `go run` inherits the developer's PATH, so the derived tree is expected to be absent from it.")
}

// logRootIntegrityFindings turns a toolbelt root-integrity refusal into one
// operator-queryable line per offending root. toolbelt logs the refusal too, but as
// a single joined string, so without this the degraded /healthz verdict is backed
// only by a message nothing can be filtered on.
func logRootIntegrityFindings(err error, toolsRoot string) {
	var unfit *toolbelt.RootIntegrityError
	if !errors.As(err, &unfit) {
		return
	}
	for _, f := range unfit.Findings {
		slog.Error("the tools engine cannot use a directory of its folder and stays off",
			"root", findingDir(toolsRoot, f.Path), "reason", f.Reason,
			"hint", "put a real directory there, or a link to a place inside the tools folder, then restart the container")
	}
}

// findingDir is the directory a root-integrity finding names. toolbelt names
// the roots by their settings, ConfigDir and ToolsDir, both toolsRoot here, and
// a directory beneath ToolsDir by its path relative to it.
func findingDir(toolsRoot, path string) string {
	if path == "ConfigDir" || path == "ToolsDir" {
		return toolsRoot
	}
	return filepath.Join(toolsRoot, path)
}

// toolsConfig builds the engine configuration for one tools root. github is the
// reader of the engine's GitHub API reads, nil for the engine's anonymous one.
// onJob is the engine's OnJobChanged callback: the engine calls it one change
// at a time, so a slow one delays every later change.
func toolsConfig(cfg *baseTools, toolsRoot string, github toolbelt.ForgeReader, onJob func(*toolbelt.Job)) *toolbelt.Config {
	return &toolbelt.Config{
		ConfigDir:   toolsRoot,
		ToolsDir:    toolsRoot,
		CatalogPath: cfg.catalogPath,
		// The published catalog carries none of the language servers DefaultSeed names,
		// so without this overlay the seeded templates resolve to nothing.
		CatalogOverlays: cfg.bundledToolsPaths,
		Refresh: &toolbelt.CatalogRefresh{
			URL:      cfg.catalogURL,
			Require:  toolbelt.ParseRequireList(requiredToolsList),
			Interval: cfg.refreshInterval,
		},
		Seed:         toolbelt.DefaultSeed(),
		System:       []string{"git", "jq", "curl", "unzip", "xz", "ssh", "tar", "bash", "socat"},
		Logger:       slog.Default(),
		OnJobChanged: onJob,
		GitHub:       github,
	}
}

// startTools builds the toolbelt engine and launches the boot convergence pass
// (bind-first: the listener comes up while installs run; only session CREATION
// waits, via the syncing gate). The gate lifts regardless of per-tool failures —
// degraded-not-dead — and the health detail records the verdict, then keeps tracking
// the engine's counted jobs for the rest of the run. After convergence an async
// update pass refreshes unpinned tools, and a boot warning nudges when no language
// server is enabled (kiro-cli scans PATH for LSPs at session start).
func startTools(ctx context.Context, cfg *baseTools) toolsRuntime {
	// Only an absent dir is the out-of-container "tools off" shape; any other stat
	// failure or a non-directory is a failed subsystem, never reported as off.
	fi, statErr := os.Stat(cfg.configDir)
	switch {
	case errors.Is(statErr, fs.ErrNotExist):
		slog.Warn("tools engine disabled: config dir missing",
			"config_dir", cfg.configDir,
			"hint", "bind-mount the persistent config volume (compose.yaml)")
		// No tools surface: engine stays nil while the policies stay callable; ""
		// keeps health's omitempty tools field absent.
		return toolsRuntime{
			syncing: func() bool { return false },
			state:   func() string { return "" },
			// "not counted" is not convergence, so the health field stays ABSENT
			// rather than reporting 0.
			missing: func() (int, bool) { return 0, false },
		}
	case statErr != nil:
		slog.Error("tools engine failed to inspect config dir; continuing without it",
			"config_dir", cfg.configDir, "error", statErr)
		return degradedRuntime()
	case !fi.IsDir():
		slog.Error("tools engine config path is not a directory; continuing without it",
			"config_dir", cfg.configDir)
		return degradedRuntime()
	}
	// One root for both ToolsDir and ConfigDir, since toolbelt's metadata describes
	// the artifacts under ToolsDir. The derivation is the out-of-container fallback.
	toolsRoot := cfg.toolsDir
	if toolsRoot == "" {
		toolsRoot = filepath.Join(cfg.configDir, "tools")
	}
	manifestPath := manifestPathFor(toolsRoot)
	warnIfToolsBinUnreachable(toolsRoot)
	// Built BEFORE the engine so it can be wired as the engine's job-transition
	// callback: from here on the health field follows live job outcomes, not just
	// the boot verdict.
	status := newToolsStatus()
	limits := newForgeLimitReporter(cfg.githubTokenEnv)
	github, closeGitHub, err := openGitHubReader(ctx, cfg.githubToken)
	if err != nil {
		slog.Error("tools engine failed to start: its GitHub client could not be opened; continuing without it",
			"env", cfg.githubTokenEnv, "error", err)
		return degradedRuntime()
	}
	eng, err := toolbelt.New(toolsConfig(cfg, toolsRoot, github, func(j *toolbelt.Job) {
		status.observeJob(j)
		limits.observe(j)
	}))
	if err != nil {
		closeGitHub()
		slog.Error("tools engine failed to start; continuing without it", "error", err)
		// A root-integrity refusal names every offending path; break those out into
		// their own lines so "degraded" is diagnosable (no-op for any other error
		// class).
		logRootIntegrityFindings(err, toolsRoot)
		// Unlike the missing-config-dir path, a FAILED production subsystem must
		// stay visible on /healthz. The engine stays nil and syncing reports
		// false, so sessions remain ungated.
		return degradedRuntime()
	}
	announceGitHubToken(cfg.githubTokenEnv)
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup

	// recordBoot arms the reducer and lifts the session-create gate, derived from
	// the one-way "syncing" state, so tools=ok and "tools installing" never coexist.
	// A boot failure lifts the gate too (degraded, not dead).
	job, enqueued, rerr := eng.Reconcile(toolbelt.ReconcileMissing)
	switch {
	case rerr != nil:
		slog.Warn("tools: boot reconcile not enqueued", "error", rerr)
		verdict := toolsStateDegraded
		if eng.ManifestProblem() != nil {
			// No job failed. The count does until the list is right again, and
			// toolsHealth reports degraded for as long.
			verdict = toolsStateOK
		}
		status.recordBoot(verdict)
		warnIfNoLSPEnabled(eng, manifestPath)
	case !enqueued: // empty manifest: nothing to converge (v3 reports this directly)
		status.recordBoot(toolsStateOK)
		warnIfNoLSPEnabled(eng, manifestPath)
	default:
		// Mark the gated window OPENING. Without this the only boot-convergence
		// records are the terminal ones, so an operator looking at 503 "tools
		// installing" answers has no line saying the gate is closed, since when, or
		// which job to correlate with toolbelt's own job warnings.
		slog.Info("tools: boot convergence started; session creation is gated until it finishes",
			"job", job.ID,
			"hint", "POST /api/sessions answers 503 \"tools installing\" (Retry-After 5) and /healthz reports tools=syncing until this converges")
		wg.Go(func() { awaitBootConvergence(ctx, eng, job.ID, status.recordBoot, manifestPath) })
	}
	// After the reconcile enqueue, so the single-flight queue runs the boot-critical
	// reconcile first. A failure is routine before the publisher is reachable.
	if _, rerr := eng.RefreshCatalog(); rerr != nil {
		slog.Warn("tools: boot catalog refresh not enqueued", "error", rerr)
	}
	// Started only for a runtime that has an engine to count.
	wg.Go(func() { status.watchConvergence(ctx, countMissingTools(eng)) })
	wg.Go(func() { status.watchManifest(ctx, eng.ManifestProblem) })

	return toolsRuntime{
		engine:      eng,
		closeGitHub: closeGitHub,
		stop:        func() { cancel(); wg.Wait() },
		syncing:     func() bool { return status.get() == toolsStateSyncing },
		state:       status.shown,
		missing:     status.missingCount,
	}
}

// awaitBootConvergence blocks on the boot reconcile job, records the verdict
// (lifting the session-create gate via finish), then runs the freshness pass for
// unpinned entries off the boot path and the language-server nudge, whose
// `manifest` field is manifestPath. ctx is the process shutdown context, so a
// Wait on a job budgeted at up to 30 minutes ends with the process; a cancelled
// Wait is recorded like JobCancelled, as not a tool failure.
func awaitBootConvergence(ctx context.Context, eng *toolbelt.Engine, jobID string, finish func(string), manifestPath string) {
	final, werr := eng.Wait(ctx, jobID)
	switch {
	case errors.Is(werr, context.Canceled), errors.Is(werr, context.DeadlineExceeded):
		// Keyed on Wait's error, not ctx.Err(): a job finished as SIGTERM arrived returns
		// (job, nil). No post-convergence tail: Update() would start a network pass while
		// the process drains.
		slog.Info("tools: boot convergence abandoned at shutdown; not a tool failure",
			"cause", context.Cause(ctx))
		finish(toolsStateDegraded)
		return
	case werr != nil:
		slog.Warn("tools: boot reconcile wait failed", "error", werr)
		finish(toolsStateDegraded)
	case final.State == toolbelt.JobCancelled:
		// Cancellation comes from Engine.Shutdown or an operator CancelJob, not a fault, so
		// Info. The verdict still degrades, and the tail is skipped: a cancel stops the boot
		// work, the update pass included.
		slog.Info("tools: boot convergence cancelled; not a tool failure",
			"cause", final.CancelCause.String(),
			"hint", "expected during shutdown (the engine cancels the running job when it stops) or after an explicit tools-API job cancel")
		finish(toolsStateDegraded)
		return
	case final.State != toolbelt.JobDone:
		slog.Warn("tools: boot reconcile finished degraded",
			"state", final.State, "error", final.Error)
		finish(toolsStateDegraded)
	default:
		slog.Info("tools: boot reconcile converged")
		finish(toolsStateOK)
	}
	if _, uerr := eng.Update(); uerr != nil && !errors.Is(uerr, toolbelt.ErrShuttingDown) {
		slog.Warn("tools: update pass not enqueued", "error", uerr)
	}
	warnIfNoLSPEnabled(eng, manifestPath)
}

// manifestPathFor names toolbelt's manifest inside a tools root, by toolbelt's
// <ConfigDir>/tools.json convention, for this app's operator messages.
func manifestPathFor(toolsRoot string) string {
	return filepath.Join(toolsRoot, "tools.json")
}

// warnIfNoLSPEnabled logs the code-intelligence nudge when no language-server entry
// is enabled: kiro-cli scans PATH for language servers at session start, so a box
// without one silently lacks code intelligence. The manifest path is its own attribute
// and the hint text stays fixed, so the hint cannot grow an input-derived tail
// (CWE-532).
func warnIfNoLSPEnabled(e *toolbelt.Engine, manifestPath string) {
	inv, err := e.Inventory()
	if errors.Is(err, toolbelt.ErrShuttingDown) {
		return
	}
	if err != nil {
		// Warn: toolbelt returns this error without logging it. Not the "no language
		// servers enabled" wording, a different event a test counts.
		slog.Warn("tools: inventory read failed; cannot tell whether a language server is enabled",
			"error", err,
			"manifest", manifestPath,
			"hint", inventoryFailureHint)
		return
	}
	for i := range inv.Tools {
		if inv.Tools[i].Lsp && !inv.Tools[i].Disabled {
			return
		}
	}
	slog.Warn("no language servers enabled; kiro code intelligence will be limited",
		"manifest", manifestPath,
		"hint", `enable gopls (Go), typescript-language-server (TypeScript), or pyright (Python): set "disabled": false in the manifest and restart, or use the loopback tools API`)
}

// buildHandler wraps the route mux in the middleware stack: Logging -> Recoverer ->
// Gzip -> AttachLog -> SecurityHeaders -> host allowlist -> CanonicalPaths ->
// crossOrigin -> mux. The order is the contract: Logging outermost sees every final
// status; Recoverer inside it records the 500, and Gzip inside Recoverer still answers
// it; AttachLog outside the host gate logs a rejected Host; SecurityHeaders outside
// the origin gate decorates a refusal; the host allowlist before the origin gate, since
// rebinding makes Origin and Host agree; CanonicalPaths directly below it and above
// crossOrigin, so no dot segment carries a request past the loopback exemption.
func buildHandler(mux http.Handler, trustedProxies proxies, csp string, hostPolicy *httpserver.HostPolicy) http.Handler {
	clientIP := func(r *http.Request) string {
		return httpserver.ClientIP(r, trustedProxies.live()...)
	}
	return httpserver.Chain(mux,
		httpserver.Logging(
			httpserver.WithLogger(slog.Default()),
			// Skips only a response that switched protocols, whose line at socket close would
			// carry a session-length duration; every refusal, the 426 included, keeps its line.
			httpserver.WithSkipUpgrades(true),
			// SSE is a plain 200 held open until disconnect, so it needs its own skip. A
			// predicate, not WithSkipPaths: skip rules run before the chain, and a bare path
			// skip would also hide the 403s the host and origin checks write (CWE-778).
			httpserver.WithSkipFunc(func(r *http.Request) bool {
				return r.Method == http.MethodGet &&
					r.URL.Path == terminal.SessionEventsPath && hostPolicy.Allows(r)
			}),
			// /healthz is probed every 30s, so its access lines are Debug whatever the
			// status; the startup and kiro-cli install lines report a fault once.
			httpserver.WithProbeLogLevel(healthPath),
			// The session subtree logs its matched route template, never the raw path, so a
			// session id never reaches the access log. The engine declares the prefix.
			httpserver.WithTemplatePathsUnder(terminal.SessionsSubtreePath),
			httpserver.WithClientIPFunc(clientIP),
		),
		httpserver.Recoverer(httpserver.WithRecoverLogger(slog.Default()), httpserver.WithRecoverResponder(errorResponder)),
		// The default JSON-only type list keeps the SSE stream (text/event-stream)
		// unbuffered and identity; a /ws 101 is never a compression candidate and its
		// hijack passes through; StaticHandler's assets arrive already gzipped.
		httpserver.Gzip(),
		terminal.AttachLog(slog.Default(), clientIP),
		httpserver.SecurityHeaders(
			httpserver.WithCSP(csp),
			// Untrusted child output renders clickable OSC 8 links, so COOP severs
			// window.opener independently of the UI's rel="noopener". COOP is
			// secure-context-gated; Referrer-Policy also applies on a plain-HTTP bind.
			httpserver.WithCOOP("same-origin"),
			httpserver.WithReferrerPolicy("same-origin"),
			httpserver.WithPermissionsPolicy("camera=(), microphone=(), geolocation=()"),
		),
		hostGate(hostPolicy, listenAddr()),
		httpserver.CanonicalPaths(errorResponder),
		crossOrigin(hostPolicy),
	)
}

// hostGate is hosts' check, and lets the image's healthcheck in where it asks: a request for
// /healthz whose Host is the address in addr, LISTEN_ADDR, which ALLOWED_HOSTS need not name.
func hostGate(hosts *httpserver.HostPolicy, addr string) httpserver.Middleware {
	host, _, _ := net.SplitHostPort(addr) // an address that cannot be split fails at its bind
	own, _ := httpserver.ParseHostSetting("LISTEN_ADDR", []string{host})
	return func(next http.Handler) http.Handler {
		checked := hosts.Middleware(errorResponder)(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == healthPath && own.Allows(r) {
				next.ServeHTTP(w, r)
				return
			}
			checked.ServeHTTP(w, r)
		})
	}
}

// crossOrigin refuses, with the cross_origin_refused envelope, every unsafe write and every
// WebSocket that does not prove it came from the page's own origin: EveryWrite, since the credential
// here is network position, never a cookie. A browser omits Sec-Fetch-Site on plain HTTP
// except to localhost, so a browser write there passes only by its own Origin on a Host
// hosts lists.
// A loopbackExempt request skips the check: LoopbackOnly refuses any request carrying
// Origin or Sec-Fetch-Site, and a browser sends Origin on every write.
func crossOrigin(hosts *httpserver.HostPolicy) httpserver.Middleware {
	return func(next http.Handler) http.Handler {
		checked := httpserver.CrossOrigin(next, errorResponder, httpserver.CrossOriginConfig{EveryWrite: true, Hosts: hosts})
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if loopbackExempt(r) {
				next.ServeHTTP(w, r)
				return
			}
			checked.ServeHTTP(w, r)
		})
	}
}

// loopbackExempt reports whether r skips crossOrigin's check: its escaped path holds no
// percent-escape and names one of loopbackRoutes. Before routing, an escaped alias
// such as /api/%74ools reads differently from the route the mux picks, so any escape
// loses the exemption.
func loopbackExempt(r *http.Request) bool {
	p := r.URL.EscapedPath()
	if strings.Contains(p, "%") {
		return false
	}
	_, ok := loopbackSurface(p)
	return ok
}

// containCgroupRoot is the container's own cgroup v2 root under a private cgroup
// namespace, and containCgroupPrefix namespaces every cgroup this server creates
// beneath it.
//
// Not an env var, deliberately: a knob whose only effect is to silently disable a
// correctness feature does not belong in a config table. The entrypoint decides
// whether containment is possible (it owns the one-time remount), and the server
// discovers the answer by trying.
const (
	containCgroupRoot   = "/sys/fs/cgroup"
	containCgroupPrefix = "wt-"
)

// startContainment prepares per-session process containment, or returns nil after one
// warning when this host cannot support it. Nil is a fully supported outcome with
// ordinary causes: a `go run` outside the container, a kernel older than 5.19, a seccomp
// profile refusing clone3, or an entrypoint whose cgroup remount did not run. It costs
// ONLY the per-session peak numbers, because the engine reaps a closed session's
// surviving tree from an inherited environment marker with no host support.
func startContainment() *terminal.Containment {
	c, err := terminal.NewContainment(containCgroupRoot, containCgroupPrefix, slog.Default())
	if err != nil {
		// Warn: nothing else announces that containment is off, and no memory alert
		// covers stranded trees. Not fatal: marker-based reaping still closes the leak.
		slog.Warn("per-session cgroup containment unavailable; session trees are still reaped, but per-session peak memory and task counts will not be reported",
			"error", err,
			"hint", "containment needs a writable cgroup v2 root, which needs CAP_SYS_ADMIN for a one-time remount. Not granted by default: the engine's marker-based reaping closes the process leak without it.")
		return nil
	}
	return c
}

// programResumeTokenEnv is the variable the engine sets in each tab for OSC 7577 reports.
const programResumeTokenEnv = "OSC7577_TOKEN" // #nosec G101 -- a variable name, not a credential

// stripInheritedResumeToken drops the token of the terminal this server was started in, so
// no helper it starts (a probe, an install, a tool) inherits it. The engine mints each tab's
// own.
func stripInheritedResumeToken() {
	_ = os.Unsetenv(programResumeTokenEnv) // fails only on an invalid name
}
