package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/toolbelt/v3"
	"github.com/cplieger/toolbelt/v3/httpapi"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// App-owned route paths. Every engine route comes from the engine's exported
// terminal.* path constants; these are the surfaces this app mounts itself, named once
// so a mount, a handler's declared base path, and the middleware policy that keys on
// the same path cannot drift apart across files.
const (
	apiPrefix = "/api/"
	// healthPath is the health route; buildHandler's WithProbeLogLevel policy must name
	// the same path the mux registers, or its access lines stop being demoted to Debug.
	healthPath = "/healthz"
	// toolsPath is the loopback tools API mount; httpapi.Handler is told the same base
	// path so its own routing matches where it is mounted.
	toolsPath = apiPrefix + "tools"
	// kiroRescanPath is the loopback kiro-cli repair hook: it makes an install fixed
	// INSIDE the container observable to the running server. Registered with a method
	// pattern, so anything but POST is a 405 rather than a silent no-op.
	kiroRescanPath = apiPrefix + "kiro-cli/rescan"
	// uploadsPath receives pasted clipboard images; static-src/image-paste.ts posts to it.
	uploadsPath = apiPrefix + "uploads"
)

type routeDeps struct {
	// static is the embedded-static serving handler, built by the composition root
	// together with the hash-pinned CSP the same tree produces.
	static http.Handler
	ready  *atomic.Bool
	// nil is reserved for the two MOUNTING decisions (tools, kiroRescan); every other
	// policy function below is always non-nil, defaulted by the composition root's
	// off-shape constructors. toolsMissing's second return distinguishes "none
	// outstanding" from "not counted yet".
	tools        *toolbelt.Engine
	toolsSyncing func() bool
	toolsState   func() string
	toolsMissing func() (int, bool)
	// containment, when non-nil, puts each tab's kiro-cli process tree in its own
	// cgroup so ending the session ends the tree. `kiro-cli chat` is a four-deep tree
	// whose agent server calls setsid() and installs no stdin-EOF exit path, so it
	// can outlive the session that spawned it (measured: 13 stranded processes
	// holding 1.35 GB on a two-tab container).
	containment *terminal.Containment
	// kiroReady is the install manager's readiness verdict plus the reason to report
	// when false; gates /healthz and session creation.
	kiroReady func() (bool, string)
	// restoring is true from boot until the tab restore finished; it holds session
	// creation and the layout read (restorePendingGate).
	restoring func() bool
	// kiroRescan, when non-nil, re-derives the active kiro-cli version from disk
	// without downloading anything. Backs kiroRescanPath.
	kiroRescan func(context.Context) (bool, error)
	// cmd builds one session's argv. A FUNCTION, not a slice: the active kiro-cli
	// version can change while the server runs.
	cmd func() []string
	// sessionEnv returns the per-session environment overlay (the active version
	// directory leading PATH). A nil result adds no PATH lead.
	sessionEnv func() []string
	// engineEnv returns the high-throughput overlay for kiro-cli's agent engine
	// (engineTuning.env); nil, or a nil result, adds nothing.
	engineEnv func() []string
	// sessionActivity reports one tab's SECONDARY state — what a workflow run launched
	// in it is doing — which the engine carries beside Status and never merges into it.
	// A nil function OMITS the option, so every tab's activity stays empty.
	sessionActivity func(id terminal.SessionID) terminal.SessionActivity
	// scrollback is the operator's retained-history depth, or nil when unset (the
	// option is then OMITTED and the engine's own default applies). A POINTER
	// because 0 is a legal depth meaning "retain nothing" — an int sentinel would
	// silently disable scrollback in every hand-built routeDeps.
	scrollback *int
	workDir    string
	// uploadDir is where pasted images are written; empty leaves uploadsPath unmounted.
	uploadDir string
	// sandbox is the startup check's /healthz state; "" omits the field.
	sandbox string
	// managerOptions are added to the session manager's, tabStore.managerOptions among them.
	managerOptions []terminal.ManagerOption
}

// buildStaticSurface assembles the embedded-static serving surface: the static handler
// and the hash-pinned CSP policy built from the same tree, fail-loud on a malformed
// embed. httpserver.StaticHandler supplies content-hash ETags (embed.FS reports a zero
// ModTime, so a bare http.FileServer emits no validator) plus precomputed gzip; the
// per-path cache POLICY stays this app's (kiroCacheControl).
func buildStaticSurface(staticFS fs.FS) (http.Handler, string, error) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, "", err
	}
	cspPolicy, err := buildCSPPolicy(sub)
	if err != nil {
		return nil, "", err
	}
	staticSrv, err := httpserver.StaticHandler(sub, httpserver.WithStaticCacheControl(kiroCacheControl))
	if err != nil {
		return nil, "", err
	}
	return staticSrv, cspPolicy, nil
}

// sessionCreateGate throttles session creation in aggregate, because each
// admitted POST forks a PTY: a burst of six absorbs a user opening several tabs
// at once, and one token a second bounds sustained churn. Other methods on the
// sessions path pass through without spending a token.
func sessionCreateGate() httpserver.Middleware {
	return httpserver.RateLimiter(6, time.Second,
		httpserver.WithRateLimitWhen(func(r *http.Request) bool {
			return r.Method == http.MethodPost && r.URL.Path == terminal.SessionsPath
		}),
		httpserver.WithRateLimitError("rate_limited", "session creation rate exceeded"),
		httpserver.WithRateLimitResponder(errorResponder),
	)
}

// registerRoutes wires the full route table on mux and returns the session manager (for
// shutdown). factory builds each tab the browser creates; the caller owns it because
// the tab restorer builds from the same newSessionBuilder.
func registerRoutes(mux *http.ServeMux, deps *routeDeps, factory func(terminal.SessionID) *terminal.Handler) *terminal.SessionManager {
	mux.Handle("/", deps.static)

	mgrOpts := []terminal.ManagerOption{
		terminal.WithManagerLogger(slog.Default()),
		terminal.WithStatusClassifier(classifyNotification),
		terminal.WithErrors(terminal.ErrorResponder(errorResponder)),
	}
	if deps.sessionActivity != nil {
		mgrOpts = append(mgrOpts, terminal.WithSessionActivity(deps.sessionActivity))
	}
	mgrOpts = append(mgrOpts, deps.managerOptions...)
	mgr := terminal.NewSessionManager(factory, mgrOpts...)

	// The engine owns its route topology: MountAPI wires exactly its documented set,
	// so no engine-internal route can appear on this unauthenticated surface
	// unannounced.
	//
	// The create gate composes four layers, outermost first: kiro-cli install (a
	// session created during the first-boot download exits 1), the tools boot
	// convergence (kiro-cli scans PATH for language servers once at session start),
	// the tab restore (restorePendingGate), then the rate limit.
	toolsBlocked := func() (bool, string) { return deps.toolsSyncing(), "tools installing" }
	kiroBlocked := func() (bool, string) {
		ready, reason := deps.kiroReady()
		return !ready, reason
	}
	createGate := sessionCreateGate()
	createGate = restorePendingGate(createGate, deps.restoring, kiroBlocked, toolsBlocked)
	createGate = composeGate(createGate, toolsBlocked)
	createGate = composeGate(createGate, kiroBlocked)
	mgr.MountAPI(mux, terminal.WithCreateGate(createGate))

	// Tools REST surface, loopback-only. The consumer is an agent inside the
	// container via kiro-cli's `!` shell escape; the gate checks the socket peer and
	// the Host header, never forwarded headers, so it cannot be spoofed through a
	// proxy nor reached by a DNS-rebound page.
	if deps.tools != nil {
		toolsAPI := httpapi.Handler(deps.tools, toolsPath, httpapi.WithErrors(errorResponder))
		mountLoopback(mux, toolsPath, toolsAPI)
		mountLoopback(mux, toolsPath+"/", toolsAPI)
	}

	// kiro-cli repair hook, admitted the same way and for the same consumer: a
	// one-shot background install that exhausted its retries leaves the server
	// answering 503 forever, and a repair made inside the container is invisible to
	// it until recreated. Downloads nothing.
	if deps.kiroRescan != nil {
		mountLoopback(mux, "POST "+kiroRescanPath, handleKiroRescan(deps))
		// ServeMux synthesizes 405 only when NO pattern matches, and the "/" static mount
		// matches every path — so without this mount a GET here gets a bare 404. Less
		// specific than the POST pattern above, so POST still reaches the handler.
		mountLoopback(mux, kiroRescanPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", http.MethodPost)
			errorResponder(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "kiro-cli rescan is POST-only")
		}))
	}

	// Browser-facing, so it sits behind the same host allowlist and cross-origin check as
	// /ws and session creation; it grants nothing a tab's shell does not already have.
	if deps.uploadDir != "" {
		mux.Handle("POST "+uploadsPath, handleUpload(deps.uploadDir, maxUploadSize))
		// Same two-pattern shape as kiroRescanPath: the "/" mount would otherwise 404 a GET.
		mux.HandleFunc(uploadsPath, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", http.MethodPost)
			errorResponder(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "image upload is POST-only")
		})
	}

	mux.Handle("GET "+healthPath, handleHealth(deps))
	// Same two-pattern shape as kiroRescanPath: the "/" mount would otherwise serve
	// every other method.
	mux.HandleFunc(healthPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "GET, HEAD")
		errorResponder(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "the health check answers GET and HEAD only")
	})

	return mgr
}

// kiroRescanBody is the repair hook's response envelope. "ok" and "unready" report the
// install manager's verdict; "abandoned" means the rescan reached none.
type kiroRescanBody struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// reasonRescanAbandoned is the repair hook's 503 reason when the request was abandoned
// before pin reached any verdict. Deliberately NOT one of main.go's kiroReasonText
// strings: those name the install manager's readiness state, and this reaches no verdict
// about the install at all.
const reasonRescanAbandoned = "kiro-cli rescan not performed: request abandoned before any verdict"

// handleKiroRescan re-derives the active kiro-cli version from what is on disk right now
// and reports the resulting readiness: 200 when a version is active afterwards, 503 with
// the manager's own reason when none is.
func handleKiroRescan(deps *routeDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// pin owns both halves: WAITING for its operation slot honours this context, while
		// an ADMITTED rescan runs detached, so a Ctrl-C or --max-time cannot make every
		// candidate probe fail and have the manager record "no usable version".
		ok, err := deps.kiroRescan(r.Context())
		if ok {
			httpserver.WriteJSON(w, kiroRescanBody{Status: "ok"})
			return
		}
		// A context error means the request was ABANDONED before pin reached any
		// verdict (the caller's own cancellation, or this server's shutdown). Reporting
		// that as "no usable version" would be a false broken-install record, and
		// "unready" is wrong too — a rescan queued behind another can abandon on a
		// perfectly ready manager.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			slog.Debug("kiro-cli rescan abandoned before a verdict was reached",
				"error", err)
			httpserver.WriteJSONStatus(w, http.StatusServiceUnavailable,
				kiroRescanBody{Status: "abandoned", Reason: reasonRescanAbandoned})
			return
		}
		// The manager has already logged the specific fault; report the verdict rather
		// than the error text, which can name a filesystem path.
		reason := reasonUnavailable
		if _, why := deps.kiroReady(); why != "" {
			reason = why
		}
		// pin's Rescan's ordinary failure is (false, nil); a nil error attribute would
		// put "error":null there, indistinguishable from a state-write failure.
		attrs := []any{"reason", reason}
		if err != nil {
			attrs = append(attrs, "error", err)
		}
		slog.Warn("kiro-cli rescan found no usable version", attrs...)
		httpserver.WriteJSONStatus(w, http.StatusServiceUnavailable,
			kiroRescanBody{Status: "unready", Reason: reason})
	}
}

// childEnv is the environment overlay for one tab's kiro-cli process: the active version's
// PATH lead, the agent-engine overlay and kiroSpawnEnv's switches. Built as a fresh slice
// rather than appending to sessionEnv's return, so one session's overlay can never alias
// another's backing array.
func (d *routeDeps) childEnv() []string {
	var engine []string
	if d.engineEnv != nil {
		engine = d.engineEnv()
	}
	return kiroSpawnEnv(slices.Concat(d.sessionEnv(), engine))
}

// restoredTab is what the restorer decided for one tab: the kiro-cli conversation it
// resumes, with the saved OSC 7577 record it was decided from, or with conv nil a fresh chat.
// record is a local conversation's session.json, which sessionCommand requires at launch.
type restoredTab struct {
	conv   *kiroResume
	record string
	rec    terminal.ProgramResume
}

// env is env plus what sessionCommand's record check needs: a local resume's record and this
// binary, else empty, so a value the server inherited never reaches a launch. A binary
// os.Executable cannot name stays empty, which ends the launch.
func (r *restoredTab) env(env []string) []string {
	record, check := "", ""
	if r != nil && r.conv != nil && !r.conv.cloud {
		record = r.record
		check, _ = os.Executable()
	}
	return append(env, resumeRecordKey+"="+record, resumeCheckKey+"="+check)
}

// newSessionBuilder returns the per-session handler factory for one restored tab (nil
// starts a new tab's chat): one independent PTY-backed kiro-cli chat process with its own VT
// screen and scrollback. It owns six session-scoped policies — the argv and PATH resolved
// from the install manager AT session-create time, the resume argv, the restored record,
// the LogID-truncated per-session logger, the argv redaction, and the fast-death Warn hook
// that surfaces a broken kiro-cli install or a refused resume. The command is always the
// app's own; a restored tab only drops the configured options its restore decides and
// appends its resume arguments.
func newSessionBuilder(deps *routeDeps) func(*restoredTab) func(terminal.SessionID) *terminal.Handler {
	return func(r *restoredTab) func(terminal.SessionID) *terminal.Handler {
		return newSessionFactory(deps, r)
	}
}

func newSessionFactory(deps *routeDeps, restored *restoredTab) func(terminal.SessionID) *terminal.Handler {
	// The child gets the engine's real DEC 1004 focus, not WithKeepUnfocused: kiro-cli draws
	// its home ghost in colour and animates it only while focused, and tab status rides OSC
	// 7501, which focus does not gate.
	//
	// No TERM_PROGRAM override: the engine advertises iTerm.app, which puts kiro-cli in
	// its OSC 9;4 progress allowlist and enables DEC 2026 synchronized output.
	return func(id terminal.SessionID) *terminal.Handler {
		start := time.Now()
		// The session id doubles as the /ws attach + resume capability token, so only
		// the engine's LogID-truncated form is ever bound to a logger.
		safeID := terminal.LogID(id)
		// The argv carries the operator's KIRO_CLI_CHAT_ARGS values, which could hold a
		// credential from a compose interpolation mistake (CWE-532), so the engine is
		// told to log a fixed marker instead.
		sessionLogger := slog.Default().With("session", safeID)
		opts := []terminal.Option{
			terminal.WithWorkDir(deps.workDir),
			terminal.WithLogger(sessionLogger),
			terminal.WithCommandLogValue("[redacted]"),
			// childEnv owns the overlay; the engine appends WithEnv LAST, so its entries win.
			//
			// The engine's input-stream title deriver is deliberately NOT requested: every
			// discard key it does not model fuses abandoned text onto the next prompt.
			terminal.WithEnv(restored.env(deps.childEnv())),
			// kiro-cli reports the conversation a tab holds over OSC 7577; the app reads only
			// which conversation it names (kiroConversation) and never runs the reported argv.
			terminal.WithProgramResume(true),
			// kiro-cli colours a markdown link with SGR 34 (palette slot 4); under the
			// engine's earlier VGA palette that slot was #0000aa, 1.58:1 against black.
			// 4.5 is the WCAG AA floor for body text; backgrounds and default foregrounds
			// are never touched.
			terminal.WithMinimumContrast(4.5),
			// Closing a tab must end the whole tree, and for this app it otherwise does
			// not: `kiro-cli chat` starts the agent server as a descendant, and that
			// process calls setsid(), so no signal the engine can aim reaches it. A nil containment is a no-op.
			terminal.WithContainment(deps.containment, id),
			// A dev-box tab can live for days; containment reclaims only at teardown, so
			// a tab whose agent connection died while its TUI stays alive keeps holding
			// memory for as long as it stays open, deliberately. This log line is what
			// keeps closing it the user's decision.
			terminal.WithContainmentSampleInterval(sessionCostInterval),
			// A session whose process dies within seconds of spawn is the
			// kiro-cli-missing/broken signature, or on a resumed tab kiro-cli refusing an
			// id it cannot find; raise it to Warn (the engine logs child exit at Info).
			//
			// Gated on deps.ready: an app-initiated shutdown clears readiness before
			// mgr.Shutdown cancels the children, whose killed/canceled wait errors would
			// otherwise fire this as a false broken-install alert on every deploy.
			terminal.WithOnProcessExit(func(err error) {
				kiroReady, _ := deps.kiroReady()
				if err == nil || !deps.ready.Load() || !kiroReady || time.Since(start) >= 10*time.Second {
					return
				}
				const installHint = "check /healthz and the kiro-cli install under /config/tools/kiro-cli-versions"
				if restored != nil && restored.conv != nil {
					sessionLogger.Warn(sessionFastDeathMsg, "error", err, "resume", true,
						"hint", "kiro-cli also exits at once when it cannot find the conversation it was asked to resume, "+
							"and the tab shows that error. Otherwise "+installHint)
					return
				}
				sessionLogger.Warn(sessionFastDeathMsg, "error", err, "hint", installHint)
			}),
		}
		if deps.scrollback != nil {
			opts = append(opts, terminal.WithScrollbackCapacity(*deps.scrollback))
		}
		// The id rides sessionCommand's positional "$@" after chat, never the script text.
		argv := deps.cmd()
		switch {
		case restored == nil:
		case restored.conv == nil:
			argv = freshArgv(argv)
		default:
			argv = restored.conv.argv(argv)
			// Held from the first moment, so a save before kiro-cli reports (a tab at the
			// sign-in) keeps the conversation.
			opts = append(opts, terminal.WithRestoredProgram(restored.rec))
		}
		return terminal.NewHandler(argv, opts...)
	}
}

// reasonStarting is the /healthz reason while the listener is not serving: before
// startup completes and from the start of a drain.
const reasonStarting = "starting up or shutting down"

// kiroReasons are the kiro-cli faults /healthz can list, one check each, in this order.
var kiroReasons = []string{reasonInstalling, reasonRetrying, reasonUnavailable, reasonSettings}

// healthChecks reads listener readiness and the kiro-cli verdict once each. A refusal
// whose reason is not one of kiroReasons is reported as reasonUnavailable, so an
// unready install can never answer 200.
func healthChecks(deps *routeDeps) []health.Check {
	kiroFault := ""
	if ok, why := deps.kiroReady(); !ok {
		kiroFault = reasonUnavailable
		if slices.Contains(kiroReasons, why) {
			kiroFault = why
		}
	}
	checks := make([]health.Check, 0, 1+len(kiroReasons))
	checks = append(checks, health.Check{Signal: health.SignalFunc(deps.ready.Load), Reason: reasonStarting})
	for _, reason := range kiroReasons {
		checks = append(checks, health.Check{Signal: health.SignalFunc(func() bool { return kiroFault != reason }), Reason: reason})
	}
	return checks
}

// healthBody is the /healthz answer: the health library's status and reasons, then
// the informational keys, which never change the status code. ToolsMissing is a
// pointer so it is absent while uncounted, because zero means converged.
type healthBody struct { //nolint:govet // fieldalignment: the field order is the JSON key order
	Status       string   `json:"status"`
	Reasons      []string `json:"reasons,omitempty"`
	Tools        string   `json:"tools,omitempty"`
	ToolsMissing *int     `json:"tools_missing,omitempty"`
	Sandbox      string   `json:"sandbox,omitempty"`
}

// capturedResponse holds one handler's answer so handleHealth can extend it.
type capturedResponse struct {
	header http.Header
	body   bytes.Buffer
	code   int
}

func (c *capturedResponse) Header() http.Header { return c.header }

func (c *capturedResponse) WriteHeader(code int) {
	if c.code == 0 {
		c.code = code
	}
}

func (c *capturedResponse) Write(p []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	return c.body.Write(p)
}

// handleHealth answers /healthz with health.CheckHandler's verdict, code and headers,
// adding the tools, tools_missing and sandbox keys to its body.
func handleHealth(deps *routeDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := capturedResponse{header: http.Header{}}
		health.CheckHandler(healthChecks(deps)...).ServeHTTP(&answer, r)
		maps.Copy(w.Header(), answer.header)
		body := healthBody{Sandbox: deps.sandbox}
		n, counted := deps.toolsMissing()
		if counted {
			body.ToolsMissing = &n
		}
		body.Tools = toolsHealth(deps.toolsState(), n, counted)
		_ = json.Unmarshal(answer.body.Bytes(), &body)
		w.WriteHeader(answer.code)
		_ = json.NewEncoder(w).Encode(body)
	}
}

// sessionFastDeathMsg is the fast-death Warn's wording; a test asserts on it, and its
// quiet branch asserts an ABSENCE, which a reworded literal would satisfy vacuously.
const sessionFastDeathMsg = "session process exited almost immediately after start; kiro-cli may be missing or broken"

// classifyNotification maps kiro-cli's two ask notifications to StatusInput and leaves
// every other OSC 9 text unclassified, so done and error come from OSC 7501 alone. The
// engine shows a classified notification newer than the last OSC 7501 change until the
// next one, which covers kiro-cli reporting error over a pending ask
// (https://github.com/kirodotdev/Kiro/issues/11987). An ask comes bare from the chat, or as
// `<member name>: <ask>` from a background member (tui.js 3.8.0 `m3o`), and a member name
// may itself hold ": ", so the ask is the text after the last one.
func classifyNotification(msg string) (string, bool) {
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		msg = msg[i+len(": "):]
	}
	switch msg {
	case "Permission required", "Input required":
		return terminal.StatusInput, true
	}
	return "", false
}

// Cache-Control policies handed to httpserver.StaticHandler. Only a content-addressed asset may
// promise its bytes never change, so `immutable` is earned by the name.
const (
	fontAssetPrefix    = "vendor/fonts/"
	fingerprintedAsset = "public, max-age=31536000, immutable"
	revalidatedAsset   = "no-cache, must-revalidate"
)

// kiroCacheControl is the per-asset policy; asset paths arrive normalized, no leading slash.
// Reading the hash off the NAME rather than trusting the directory is what makes dropping
// scripts/font-fingerprint.sh degrade to revalidation instead of to a stale face.
func kiroCacheControl(assetPath string) string {
	if strings.HasPrefix(assetPath, fontAssetPrefix) && fingerprintedName(path.Base(assetPath)) {
		return fingerprintedAsset
	}
	return revalidatedAsset
}

// fingerprintedName reports whether name carries the `<stem>.<8 lowercase hex>.<ext>` hash
// scripts/font-fingerprint.sh stamps.
func fingerprintedName(name string) bool {
	ext := path.Ext(name)
	if ext == "" {
		return false
	}
	stem := strings.TrimSuffix(name, ext)
	hash := path.Ext(stem)
	if len(hash) != 9 { // a dot plus eight hex digits
		return false
	}
	for _, r := range hash[1:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// cspTemplate is the Content-Security-Policy applied to every response, with a %s
// placeholder for the script-src hash tokens and a second for the style-src hash token.
//
// index.html's single loading-overlay <style> is hash-pinned like the inline scripts, so
// an injected style block or style attribute cannot obscure or spoof the terminal UI. The
// renderer itself needs no relaxation: it styles via CSSOM property setters, which
// style-src does not govern, and neither the UI nor the engine emits a style= attribute.
const cspTemplate = "default-src 'self'; " +
	"script-src 'self' %s; " +
	"style-src 'self' %s; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
	"frame-ancestors 'none'; base-uri 'none'; object-src 'none'; " +
	"form-action 'none'"

// buildCSPPolicy reads index.html from sub, hashes every inline <script> in it plus its
// single inline <style> block, and assembles the full CSP string. This app's index.html
// carries TWO inline scripts, the importmap and the bootstrap watchdog.
//
// FAIL LOUD: a malformed build aborts startup rather than silently dropping the hardening.
// The one-block assertion stays HERE rather than in the library: "exactly one" is this
// app's contract about its own page, not a property of style hashing.
func buildCSPPolicy(sub fs.FS) (string, error) {
	html, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		return "", fmt.Errorf("buildCSPPolicy: read index.html: %w", err)
	}
	hashes := httpserver.InlineScriptHashes(html)
	if len(hashes) == 0 {
		return "", errors.New("buildCSPPolicy: no inline <script> blocks in index.html")
	}
	styleHashes := httpserver.InlineStyleHashes(html)
	if len(styleHashes) != 1 {
		return "", fmt.Errorf(
			"buildCSPPolicy: want exactly one inline <style> block in index.html, found %d",
			len(styleHashes),
		)
	}
	return fmt.Sprintf(cspTemplate, strings.Join(hashes, " "), styleHashes[0]), nil
}

// composeGate wraps a session-create gate with one more blocking check: while `blocked`
// reports true, only SESSION CREATION answers 503, so kiro-cli never spawns before its
// own install finishes or before the manifest's tools are on PATH. List/close/title
// requests through the same doubly-mounted handler pass through, and the inner gate
// applies once this layer clears — which is how the blocking checks and the rate
// limit stack without knowing about each other.
func composeGate(inner func(http.Handler) http.Handler, blocked func() (bool, string)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		gated := inner(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != terminal.SessionsPath {
				gated.ServeHTTP(w, r)
				return
			}
			if block, reason := blocked(); block {
				// Retry-After matches the inner rate limit's 429 contract. A fixed short
				// hint: neither a tools convergence nor a kiro-cli download has a
				// predictable remaining time, so a cheap re-poll beats a computed date.
				w.Header().Set("Retry-After", "5")
				errorResponder(w, r, http.StatusServiceUnavailable, "not_ready", reason)
				return
			}
			gated.ServeHTTP(w, r)
		})
	}
}

// restorePendingGate holds session creation and the layout read with 503 while pending
// reports true, and passes every other request (the list included) to inner. The layout
// read is held because a page reads it as the signal that the set is complete; a default
// layout served mid-restore would be paired with a partial list. A held layout read
// reports the first blocked outer check, since the page waits on it and never reaches
// the create those checks gate; otherwise both answer the engine's own restore refusal.
func restorePendingGate(inner func(http.Handler) http.Handler, pending func() bool,
	outer ...func() (bool, string),
) func(http.Handler) http.Handler {
	layoutPath := terminal.SessionsSubtreePath + "layout"
	return func(next http.Handler) http.Handler {
		gated := inner(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			layoutRead := r.Method == http.MethodGet && r.URL.Path == layoutPath
			held := layoutRead || (r.Method == http.MethodPost && r.URL.Path == terminal.SessionsPath)
			if !held || !pending() {
				gated.ServeHTTP(w, r)
				return
			}
			if layoutRead {
				if reason, block := firstBlocked(outer); block {
					w.Header().Set("Retry-After", "5") // composeGate's hint for the same wait
					errorResponder(w, r, http.StatusServiceUnavailable, "not_ready", reason)
					return
				}
			}
			// One second: the restore itself takes milliseconds once both outer gates
			// open, and a longer hint would hold pages on the overlay after the tabs exist.
			w.Header().Set("Retry-After", "1")
			errorResponder(w, r, http.StatusServiceUnavailable, terminal.ErrorCodeRestoring, terminal.RestoringMessage)
		})
	}
}

// firstBlocked returns the reason of the first check that blocks, in order.
func firstBlocked(checks []func() (bool, string)) (string, bool) {
	for _, blocked := range checks {
		if block, reason := blocked(); block {
			return reason, true
		}
	}
	return "", false
}

// loopbackRoutes are the routes httpserver.LoopbackOnly guards, each a path and, with
// subtree, every path under it, named by the surface its refusal names. It is the one
// list both mountLoopback and crossOrigin's exemption read, so a loopback route cannot
// be mounted without the exemption, or exempted without the gate.
var loopbackRoutes = []struct {
	path, surface string
	subtree       bool
}{
	{toolsPath, "tools API", true},
	{kiroRescanPath, "kiro-cli rescan hook", false},
}

// loopbackSurface reports the surface name of the loopback route path p falls under.
func loopbackSurface(p string) (string, bool) {
	for _, route := range loopbackRoutes {
		if p == route.path || route.subtree && strings.HasPrefix(p, route.path+"/") {
			return route.surface, true
		}
	}
	return "", false
}

// mountLoopback mounts next at pattern behind httpserver.LoopbackOnly, which admits
// only a request whose SOCKET PEER and Host header are both loopback and which carries
// no proxy or browser provenance header. The refusal names the surface loopbackRoutes
// gives the pattern's path and no setting value; the loopback_only remediation tells
// the caller where to call from. A path loopbackRoutes does not list is a bug in this
// file and panics at start.
func mountLoopback(mux *http.ServeMux, pattern string, next http.Handler) {
	route := pattern
	if _, after, ok := strings.Cut(pattern, " "); ok {
		route = after
	}
	surface, ok := loopbackSurface(route)
	if !ok {
		panic("mountLoopback: " + pattern + " is not in loopbackRoutes")
	}
	mux.Handle(pattern, httpserver.LoopbackOnly(httpserver.WithLoopbackError("loopback_only",
		surface+" is loopback-only"),
		httpserver.WithLoopbackResponder(errorResponder))(next))
}

// sessionCostInterval is how often a contained session logs what it is currently costing.
// Fifteen minutes because the question it answers is "what is this tab costing me", not
// "watch a leak develop" — a stranded process is already reported the instant it happens,
// by the engine's reclaim WARN at teardown.
const sessionCostInterval = 15 * time.Minute
