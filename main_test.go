package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/slogx/capture"
	"github.com/cplieger/toolbelt/v3"
	"github.com/cplieger/toolbelt/v3/pin"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// fakeCLI writes an executable shell stub standing in for kiro-cli. Its whoami
// exits with whoamiRC (mirroring the real binary: 0 logged in, 1 not); login
// records its argv to a marker file and succeeds; chat records its argv
// (newline-separated, so a space inside one arg is distinguishable from two
// args) and prints a sentinel. The stub lets the sessionCommand wrapper be
// executed for real, so the guard's actual runtime behavior is pinned, not
// just the script text.
func fakeCLI(t *testing.T, dir string, whoamiRC int) (cliPath, loginMarker, chatMarker string) {
	t.Helper()
	cliPath = filepath.Join(dir, "fake kiro-cli") // space: pins the $0 quoting
	loginMarker = filepath.Join(dir, "login-args")
	chatMarker = filepath.Join(dir, "chat-args")
	stub := `#!/bin/sh
case "$1" in
whoami) exit ` + strconv.Itoa(whoamiRC) + ` ;;
login) shift; printf '%s' "$*" > ` + shellQuote(loginMarker) + `; exit 0 ;;
chat) shift; printf '%s\n' "$@" > ` + shellQuote(chatMarker) + `; echo CHAT_STARTED ;;
esac
`
	if err := os.WriteFile(cliPath, []byte(stub), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatalf("write fake cli: %v", err)
	}
	return cliPath, loginMarker, chatMarker
}

// TestSessionCommand_loginGuard executes the wrapper against a fake kiro-cli
// and pins the guard's contract: a logged-out CLI (whoami exits 1) gets the
// DEVICE-flow login before chat — the only sign-in flow that works from a
// browser terminal on a headless container (the default flow tries to open a
// local browser, fails, and used to leave a dead session wedging the page) —
// and a logged-in CLI goes straight to chat with no login call.
func TestSessionCommand_loginGuard(t *testing.T) {
	cases := []struct {
		name      string
		whoamiRC  int
		wantLogin bool
	}{
		{name: "logged out: device-flow login runs, then chat", whoamiRC: 1, wantLogin: true},
		{name: "logged in: straight to chat, no login", whoamiRC: 0, wantLogin: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cliPath, loginMarker, _ := fakeCLI(t, dir, tc.whoamiRC)

			argv := sessionCommand(cliPath)
			out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput() // #nosec G204 -- test executes its own wrapper
			if err != nil {
				t.Fatalf("wrapper run: %v\noutput: %s", err, out)
			}
			if !strings.Contains(string(out), "CHAT_STARTED") {
				t.Errorf("chat did not start; output: %s", out)
			}

			args, readErr := os.ReadFile(loginMarker) // #nosec G304 -- test-owned temp path
			if tc.wantLogin {
				if readErr != nil {
					t.Fatalf("login was not invoked (marker missing): %v", readErr)
				}
				if got := string(args); got != "--use-device-flow" {
					t.Errorf("login args = %q, want %q (the browser-opening default flow cannot work headless)", got, "--use-device-flow")
				}
				if !strings.Contains(string(out), "device-flow sign-in") {
					t.Errorf("missing the sign-in explainer line; output: %s", out)
				}
			} else {
				if readErr == nil {
					t.Errorf("login was invoked for a logged-in CLI; args: %s", args)
				}
				if strings.Contains(string(out), "device-flow sign-in") {
					t.Errorf("sign-in explainer printed for a logged-in CLI; output: %s", out)
				}
			}
		})
	}
}

// TestSessionCommand_extraChatArgs pins the KIRO_CLI_CHAT_ARGS contract: extra
// launch flags (e.g. --tui) are appended to the chat invocation as separate,
// LITERAL argv entries — an arg carrying shell metacharacters or spaces must
// arrive verbatim (positional-param passing, not string splicing into the
// script) — and they never leak into the login call. Without extra args, chat
// runs with an empty argv tail (no stray empty-string argument).
func TestSessionCommand_extraChatArgs(t *testing.T) {
	t.Run("args reach chat verbatim, login unaffected", func(t *testing.T) {
		dir := t.TempDir()
		cliPath, loginMarker, chatMarker := fakeCLI(t, dir, 1) // logged out: login runs too

		injection := `$(touch ` + filepath.Join(dir, "pwned") + `); two words`
		argv := sessionCommand(cliPath, "--tui", "--effort", "high", injection)
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput() // #nosec G204 -- test executes its own wrapper
		if err != nil {
			t.Fatalf("wrapper run: %v\noutput: %s", err, out)
		}

		got, readErr := os.ReadFile(chatMarker) // #nosec G304 -- test-owned temp path
		if readErr != nil {
			t.Fatalf("chat was not invoked (marker missing): %v", readErr)
		}
		want := "--tui\n--effort\nhigh\n" + injection + "\n"
		if string(got) != want {
			t.Errorf("chat argv = %q, want %q (args must pass as literal positional params)", got, want)
		}

		login, readErr := os.ReadFile(loginMarker) // #nosec G304 -- test-owned temp path
		if readErr != nil {
			t.Fatalf("login was not invoked (marker missing): %v", readErr)
		}
		if string(login) != "--use-device-flow" {
			t.Errorf("login args = %q, want %q (chat args must not leak into login)", login, "--use-device-flow")
		}
		if _, statErr := os.Stat(filepath.Join(dir, "pwned")); statErr == nil {
			t.Error("injection canary fired: a chat arg was shell-evaluated instead of passed literally")
		}
	})

	t.Run("no args: chat argv tail is empty", func(t *testing.T) {
		dir := t.TempDir()
		cliPath, _, chatMarker := fakeCLI(t, dir, 0)

		argv := sessionCommand(cliPath)
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput() // #nosec G204 -- test executes its own wrapper
		if err != nil {
			t.Fatalf("wrapper run: %v\noutput: %s", err, out)
		}
		got, readErr := os.ReadFile(chatMarker) // #nosec G304 -- test-owned temp path
		if readErr != nil {
			t.Fatalf("chat was not invoked (marker missing): %v", readErr)
		}
		// `printf '%s\n' "$@"` with zero params still prints one empty line;
		// anything beyond that means a stray argument reached chat.
		if string(got) != "\n" {
			t.Errorf("chat argv tail = %q, want none (a stray empty arg would become kiro-cli's [INPUT])", got)
		}
	})
}

// TestSessionCommand_loginFailureAborts pins the guard's failure mode: when the
// device-flow login itself fails (user hit Esc, network down), the wrapper
// exits non-zero WITHOUT starting chat — the session ends cleanly (the engine
// closes it as process-exited) instead of dropping into a chat that would just
// re-prompt for sign-in and dead-end on the browser open.
func TestSessionCommand_loginFailureAborts(t *testing.T) {
	dir := t.TempDir()
	cliPath := filepath.Join(dir, "kiro-cli")
	stub := `#!/bin/sh
case "$1" in
whoami) exit 1 ;;
login) exit 1 ;;
chat) echo CHAT_STARTED ;;
esac
`
	if err := os.WriteFile(cliPath, []byte(stub), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatalf("write fake cli: %v", err)
	}

	argv := sessionCommand(cliPath)
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput() // #nosec G204 -- test executes its own wrapper
	if err == nil {
		t.Fatalf("wrapper succeeded despite login failure; output: %s", out)
	}
	if strings.Contains(string(out), "CHAT_STARTED") {
		t.Errorf("chat started despite login failure; output: %s", out)
	}
}

// writeToolsManifest plants a tools.json where startTools' engine reads it: the
// tools ROOT (<configDir>/tools), which is the engine's ConfigDir and its
// ToolsDir both, since the manifest, the machine state and the catalog cache now
// live beside the artifacts they describe. Tests that construct toolbelt.New
// directly still choose their own two directories; this is only for the ones
// driving the real composition root.
func writeToolsManifest(t *testing.T, configDir, manifest string) {
	t.Helper()
	root := filepath.Join(configDir, "tools")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("create tools root: %v", err)
	}
	// MkdirAll's mode is a REQUEST, not a setting: it is masked by the umask
	// and, on a filesystem carrying an inheritable group-write ACL, the
	// directory is born group-writable whatever was asked for (measured on a
	// ZFS nfs4acl dataset: 0770 from a 0o700 MkdirAll -- the same condition
	// this app's own docs record for pin's install root, where
	// "os.MkdirAll with dirMode = 0o755 cannot beat a ZFS inheritable ACL").
	// toolbelt's VerifyRootIntegrity then refuses to construct the engine over
	// a group-writable managed root, so every test below reaches the
	// root-integrity refusal instead of the shape it means to exercise. Chmod
	// is the only call that SETS the mode.
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("make the tools root private: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

// TestStartTools_configDirMissing pins the out-of-container shape: a missing
// config dir disables the tools engine (bare `go run` / tests), returning the
// engine-less runtime whose nil engine makes registerRoutes skip /api/tools
// while its policies stay callable and report the off-shape defaults (not
// syncing, empty state, which health's omitempty drops), with a Warn naming the
// fix. close() on that runtime must be a safe no-op. This test mutates the
// process-global default logger, so it runs serially (no t.Parallel).
func TestStartTools_configDirMissing(t *testing.T) {
	records := capture.Default(t)

	rt := startTools(t.Context(), &baseTools{
		configDir:   filepath.Join(t.TempDir(), "absent"),
		catalogPath: filepath.Join(t.TempDir(), "absent-catalog.json"),
	})

	if rt.engine != nil {
		t.Fatal("engine is non-nil for a missing config dir; want no engine (no tools surface outside the container)")
	}
	if rt.syncing == nil || rt.state == nil {
		t.Fatal("syncing/state funcs are nil; the route layer's policy contract is total, so a nil policy panics on first call")
	}
	if rt.syncing() {
		t.Error("syncing reports true for a missing config dir; sessions must remain ungated")
	}
	if got := rt.state(); got != "" {
		t.Errorf("state = %q, want %q (health's omitempty then drops the tools field)", got, "")
	}
	rt.close() // engine-less close must not panic
	if got := records.CountLevel(slog.LevelWarn, "tools engine disabled"); got != 1 {
		t.Errorf("log = %q, want exactly one config-dir-missing Warn (got %d)", records.Messages(), got)
	}
}

// TestStartTools_configDirUnusable pins the third and fourth stat outcomes,
// which used to collapse into the missing-dir path: a config path that is a
// regular FILE, and one whose stat FAILS for a reason other than absence (a
// self-referential symlink is a deterministic ELOOP). Both are a broken mount
// of a production subsystem, not the deliberate out-of-container disable, so
// they follow degraded-not-dead: the engine stays nil (no /api/tools mount) and
// syncing reports false (sessions ungated) but state() reports "degraded" so
// /healthz carries the informational tools field instead of omitting it and
// presenting a failed subsystem as intentionally off. Serial: mutates the global
// default logger.
func TestStartTools_configDirUnusable(t *testing.T) {
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Skipf("symlink unsupported here: %v", err)
	}
	file := filepath.Join(t.TempDir(), "config-as-file")
	if err := os.WriteFile(file, []byte("not a dir\n"), 0o600); err != nil {
		t.Fatalf("write file config path: %v", err)
	}

	for name, tc := range map[string]struct {
		configDir string
		wantMsg   string
	}{
		"regular file": {configDir: file, wantMsg: "tools engine config path is not a directory"},
		"stat failure": {configDir: loop, wantMsg: "tools engine failed to inspect config dir"},
	} {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)

			rt := startTools(t.Context(), &baseTools{
				configDir:   tc.configDir,
				catalogPath: filepath.Join(t.TempDir(), "absent-catalog.json"),
			})

			if rt.engine != nil {
				t.Error("engine is non-nil for an unusable config path; want no engine")
			}
			if rt.syncing == nil {
				t.Fatal("syncing is nil for an unusable config path; the route layer's policy contract is total, so a nil policy panics on first call")
			}
			if rt.syncing() {
				t.Error("syncing reports true for an unusable config path; sessions must remain ungated")
			}
			if rt.state == nil {
				t.Fatal("state is nil for an unusable config path; the health tools field would be omitted, hiding a broken mount")
			}
			if got := rt.state(); got != "degraded" {
				t.Errorf("state = %q, want %q", got, "degraded")
			}
			rt.close()
			if got := records.CountLevel(slog.LevelError, tc.wantMsg); got != 1 {
				t.Errorf("log = %q, want exactly one %q Error (got %d)", records.Messages(), tc.wantMsg, got)
			}
		})
	}
}

// TestStartTools_engineStartFailure pins degraded-not-dead for a NON-integrity
// engine failure: a manifest in the retired v1 format fails toolbelt.New (strict
// v2 schema), and startTools logs the Error and continues without an engine
// instead of taking the server down. Unlike the missing-config-dir path (an
// intentionally disabled subsystem: no engine, empty state, health omits the
// tools field entirely), a FAILED production subsystem must stay visible: the
// returned runtime carries state "degraded" so /healthz reports
// {"status":"ok","tools":"degraded"} per the documented
// tools=syncing|ok|degraded contract, while the engine stays nil and syncing
// reports false so sessions remain ungated.
//
// It also pins the other half of the root-integrity wiring: this error is not a
// *toolbelt.RootIntegrityError, so the errors.As recovery adds nothing and the
// single failed-to-start line is all an operator gets — the integrity path's
// per-root lines must not appear for every unrelated failure. Serial: mutates
// the global default logger.
func TestStartTools_engineStartFailure(t *testing.T) {
	records := capture.Default(t)

	dir := t.TempDir()
	// The manifest lives in the tools root now (ConfigDir == ToolsDir), so that
	// is where a retired-format one has to be planted to be read at all.
	writeToolsManifest(t, dir, `{"runtimes":{"node":{"enabled":false}}}`)

	rt := startTools(t.Context(), &baseTools{configDir: dir, catalogPath: filepath.Join(dir, "absent-catalog.json")})

	if rt.engine != nil {
		t.Fatal("engine is non-nil despite a failed toolbelt.New; want no engine (degraded-not-dead)")
	}
	if rt.syncing == nil {
		t.Fatal("syncing is nil despite a failed toolbelt.New; the route layer's policy contract is total, so a nil policy panics on first call")
	}
	if rt.syncing() {
		t.Error("syncing reports true despite a failed toolbelt.New; sessions must remain ungated")
	}
	if rt.state == nil {
		t.Fatal("state is nil despite a failed toolbelt.New; the health tools field would be omitted, hiding the failure from health consumers")
	}
	if got := rt.state(); got != "degraded" {
		t.Errorf("state after failed engine start = %q, want %q", got, "degraded")
	}
	rt.close()
	if got := records.CountLevel(slog.LevelError, "tools engine failed to start"); got != 1 {
		t.Errorf("log = %q, want exactly one failed-to-start Error (got %d)", records.Messages(), got)
	}
	if got := records.CountLevel(slog.LevelError, "tools engine refused a managed root"); got != 0 {
		t.Errorf("log = %q, want no per-root integrity line for a schema failure (got %d); errors.As must find nothing outside the ErrRootIntegrity class", records.Messages(), got)
	}

	// Focused health assertion: an engine-initialization failure surfaces as
	// {"status":"ok","tools":"degraded"} — readiness is unaffected (kiro-cli
	// is the only core dependency) but the dependency failure is visible.
	deps := newTestDeps(true)
	deps.tools = rt.engine
	deps.toolsState = rt.state
	mux, _, _ := mustRegisterRoutes(t, deps)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", http.NoBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tools":"degraded"`) {
		t.Errorf("health after failed engine start = %d %s, want 200 with tools:degraded", rec.Code, rec.Body.String())
	}
}

// TestStartTools_invalidManifestNamesTheProblemAndKeepsInstalledTools pins what
// docs/tools.md "When tools.json is invalid" promises: toolbelt refuses the whole
// file, so the engine does not start and installs, updates and removes nothing,
// while a tool installed before the edit stays linked on PATH. The start log is
// the one place that names the problem, since /healthz reports only
// tools=degraded: the field once its key is valid, the broken rule for an
// invalid key, the parse error for a file that is not JSON. None names the
// config dir's absolute path.
func TestStartTools_invalidManifestNamesTheProblemAndKeepsInstalledTools(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		want     string // in the error attribute
		absent   string // never in it; empty when no value needs keeping out
	}{
		{"bad source names the field", `{"version":2,"tools":{"ripgrep":{},"jq":{"source":"bogus:jq"}}}`, "tools.jq.source", ""},
		{"invalid key names the rule, not the key", `{"version":2,"tools":{"ripgrep":{},"@acme/widget":{}}}`, "invalid tool name", "@acme/widget"},
		{"syntax error is a parse error", `{"version":2,"tools":{`, "parse:", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			records := capture.Default(t)

			dir := t.TempDir()
			writeToolsManifest(t, dir, tc.manifest)
			// A link toolbelt wrote before the edit, standing in for an installed tool.
			binDir := filepath.Join(dir, "tools", toolbeltBinDir)
			if err := os.MkdirAll(binDir, 0o700); err != nil {
				t.Fatalf("create bin dir: %v", err)
			}
			installed := filepath.Join(binDir, "rg")
			if err := os.WriteFile(installed, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatalf("plant installed tool: %v", err)
			}

			rt := startTools(t.Context(), &baseTools{configDir: dir, catalogPath: filepath.Join(dir, "absent-catalog.json")})
			t.Cleanup(rt.close)

			if rt.engine != nil {
				t.Fatal("engine is non-nil over an invalid tools.json; want no engine, so nothing is installed, updated or removed from that file")
			}
			if got := rt.state(); got != toolsStateDegraded {
				t.Errorf("state = %q, want %q", got, toolsStateDegraded)
			}
			const failedMsg = "tools engine failed to start; continuing without it"
			if got := records.CountLevel(slog.LevelError, failedMsg); got != 1 {
				t.Fatalf("log = %q, want exactly one failed-to-start Error (got %d)", records.Messages(), got)
			}
			got, _ := records.AttrValueExact(failedMsg, "error")
			if !strings.Contains(got, tc.want) {
				t.Errorf("error = %q, want it to contain %q", got, tc.want)
			}
			if tc.absent != "" && strings.Contains(got, tc.absent) {
				t.Errorf("error = %q, want it without %q", got, tc.absent)
			}
			if strings.Contains(got, dir) {
				t.Errorf("error = %q, want it without the config dir's absolute path %q", got, dir)
			}
			if _, err := os.Stat(installed); err != nil {
				t.Errorf("installed tool link after the refused start: %v; want it kept, since an invalid file removes nothing", err)
			}
		})
	}
}

// TestStartTools_bootConvergenceLiftsGate pins the bind-first boot contract on
// the happy path: with a real (empty) config dir the engine seeds the default
// all-disabled manifest, the boot reconcile has nothing to install, and the
// syncing gate LIFTS with verdict "ok" -- the property that keeps session
// creation from answering 503 "tools installing" forever. All seeded entries
// are disabled, so the pass is offline and fast; the poll is a bounded
// eventually-check on the atomic-backed funcs (race-free).
func TestStartTools_bootConvergenceLiftsGate(t *testing.T) {
	dir := t.TempDir()
	rt := startTools(t.Context(), &baseTools{configDir: dir, catalogPath: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.close)

	deadline := time.Now().Add(10 * time.Second)
	for rt.syncing() {
		if time.Now().After(deadline) {
			t.Fatal("boot convergence gate never lifted; session creation would 503 forever")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := rt.state(); got != "ok" {
		t.Errorf("state after convergence = %q, want %q (all seeded templates are disabled: nothing to install)", got, "ok")
	}
}

// TestStartTools_toolsRootResolution pins the tool subsystem's ONE root: the
// engine's ConfigDir (tools.json, tools-state.json, tool-catalog.cached.json)
// and its ToolsDir (bin/opt/npm/python) are the same directory, and both resolve
// to the path the entrypoint exported and hardened (baseTools.toolsDir, from
// KIRO_CLI_TOOLS_DIR) when it is set, falling back to <configDir>/tools only
// outside the container where no pin is exported.
//
// Before this, the metadata followed a config knob while the artifacts followed
// the entrypoint's export, so the two halves of one subsystem could sit on
// different volumes: state describing a tree that was not there, and a
// hand-authored manifest the engine no longer read. Observable because
// toolbelt.New creates <ToolsDir>/bin (its single PATH dir) and seeds
// <ConfigDir>/tools.json as it starts.
func TestStartTools_toolsRootResolution(t *testing.T) {
	for name, exportRoot := range map[string]bool{
		"the exported root wins over the derivation":     true,
		"derives from the config mount when none is set": false,
	} {
		t.Run(name, func(t *testing.T) {
			configDir := t.TempDir()
			var exported string
			wantRoot := filepath.Join(configDir, "tools")
			if exportRoot {
				exported = filepath.Join(t.TempDir(), "exported-tools")
				wantRoot = exported
			}

			rt := startTools(t.Context(), &baseTools{
				configDir:   configDir,
				toolsDir:    exported,
				catalogPath: filepath.Join(configDir, "absent-catalog.json"),
			})
			if rt.engine == nil {
				t.Fatal("engine is nil for an existing config dir; want a running tools engine")
			}
			t.Cleanup(rt.close)

			// bin/ proves ToolsDir, tools.json proves ConfigDir. Both under the
			// same root is the whole point: one subsystem, one home.
			for _, entry := range []string{"bin", "tools.json"} {
				if _, err := os.Stat(filepath.Join(wantRoot, entry)); err != nil {
					t.Errorf("stat %s = %v; want the engine's %s under the resolved tools root (the tree entrypoint.sh hardened and every session has on PATH)", filepath.Join(wantRoot, entry), err, entry)
				}
			}
			// The metadata must not stay at the mount root, which is where the
			// deleted config knob used to put it.
			if _, err := os.Stat(filepath.Join(configDir, "tools.json")); err == nil {
				t.Errorf("the manifest was seeded at %s, beside the mount instead of inside the tools tree it describes", filepath.Join(configDir, "tools.json"))
			}
			if exportRoot {
				if _, err := os.Stat(filepath.Join(configDir, "tools")); err == nil {
					t.Errorf("the engine provisioned into the derived %s/tools instead of the exported root; every tool would land off the session PATH", configDir)
				}
			}
		})
	}
}

// TestStartTools_rootIntegrityRefusalDegrades pins the app's half of toolbelt's
// Config.VerifyRootIntegrity: this process runs as root and the engine's install
// probe executes what it finds in <ToolsDir>/bin, so a symlinked or foreign-
// writable managed root is refused. (1) The refusal DEGRADES rather than aborting
// boot, so a dev box stays reachable and its volume can be repaired from inside
// (state projection pinned by TestStartTools_engineStartFailure). (2) The findings
// are logged one line per root with path and reason as fields, so an operator
// sees which root and why. Serial: mutates the global default logger.
func TestStartTools_rootIntegrityRefusalDegrades(t *testing.T) {
	const perPathMsg = "tools engine refused a managed root"

	for name, tc := range map[string]struct {
		// unfit makes the tools root at path, or a directory beneath it, unfit
		// for the engine.
		unfit      func(t *testing.T, path string)
		wantReason string
		// rel is the refused directory, relative to the tools root.
		rel string
	}{
		"symlinked root": {
			unfit: func(t *testing.T, path string) {
				t.Helper()
				target := t.TempDir()
				if err := os.Symlink(target, path); err != nil {
					t.Skipf("symlink unsupported here: %v", err)
				}
			},
			wantReason: "is a symlink",
		},
		"group- or other-writable root": {
			unfit: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatalf("create tools root: %v", err)
				}
				// chmod, not the Mkdir perm: umask filters the latter, so a
				// 0o777 request can silently land clean.
				if err := os.Chmod(path, 0o777); err != nil {
					t.Fatalf("loosen tools root: %v", err)
				}
			},
			wantReason: "can be modified by",
		},
		"group- or other-writable directory beneath the root": {
			unfit: func(t *testing.T, path string) {
				t.Helper()
				child := filepath.Join(path, "npm", "lib")
				if err := os.MkdirAll(child, 0o755); err != nil {
					t.Fatalf("create npm/lib: %v", err)
				}
				if err := os.Chmod(child, 0o777); err != nil {
					t.Fatalf("loosen npm/lib: %v", err)
				}
			},
			wantReason: "can be modified by",
			rel:        filepath.Join("npm", "lib"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)
			configDir := t.TempDir()
			root := filepath.Join(configDir, "tools")
			tc.unfit(t, root)

			rt := startTools(t.Context(), &baseTools{
				configDir:   configDir,
				catalogPath: filepath.Join(configDir, "absent-catalog.json"),
			})
			t.Cleanup(rt.close)

			if rt.engine != nil {
				t.Fatal("engine is non-nil over an unfit managed root; want no engine (toolbelt refuses, the app degrades)")
			}
			if rt.syncing == nil || rt.state == nil {
				t.Fatal("syncing/state funcs are nil; the route layer's policy contract is total, so a nil policy panics on first call")
			}
			if rt.syncing() {
				t.Error("syncing reports true after a refusal; sessions must remain ungated (degraded-not-dead)")
			}
			if got := rt.state(); got != toolsStateDegraded {
				t.Errorf("state = %q, want %q so /healthz reports the failed subsystem instead of omitting the field", got, toolsStateDegraded)
			}
			// The check runs before anything is written: no seeded manifest, no
			// bin/ inside the tree it refused.
			for _, entry := range []string{"tools.json", "bin"} {
				if _, err := os.Stat(filepath.Join(root, entry)); err == nil {
					t.Errorf("%s exists; the refusal must precede every write to the root it judged unfit", filepath.Join(root, entry))
				}
			}

			if got := records.CountLevel(slog.LevelError, "tools engine failed to start"); got != 1 {
				t.Errorf("log = %q, want exactly one failed-to-start Error (got %d)", records.Messages(), got)
			}
			// One unfit directory gives ONE line naming it: the shared root, which
			// toolbelt judges once for ConfigDir and ToolsDir, or npm/lib in the
			// child case.
			if got := records.CountLevel(slog.LevelError, perPathMsg); got != 1 {
				t.Errorf("log = %q, want exactly one per-root Error naming the offending root (got %d)", records.Messages(), got)
			}
			if refused := filepath.Join(root, tc.rel); !records.HasAttr(perPathMsg, "root", refused) {
				t.Errorf("log = %q, want a root=%s field so an operator can see WHICH root was refused", records.Messages(), refused)
			}
			if !records.AttrContains(perPathMsg, "reason", tc.wantReason) {
				t.Errorf("log = %q, want a reason field containing %q so an operator can see WHY", records.Messages(), tc.wantReason)
			}
		})
	}
}

// TestHostAllowlist pins the ALLOWED_HOSTS anti-DNS-rebinding gate
// through the real middleware stack (buildHandler): a rebinding attack makes
// an attacker-controlled hostname resolve to this server, so Origin and Host
// AGREE and an Origin check alone admits both session creation and the
// /ws upgrade — the exact-host allowlist must reject those requests BEFORE
// the terminal routes, while an explicitly allowed Host still reaches them.
// Also pins canonicalization (port/case/trailing dot/IPv6 spelling), that
// X-Forwarded-Host cannot bypass the check, that the cross-origin guard still
// runs AFTER an allowed host, and that an unset allowlist checks no Host.
func TestHostAllowlist(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sessions", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated) // stands in for REST session creation
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK) // stands in for the WebSocket upgrade route
	})
	do := func(h http.Handler, method, url, origin, xfh string) int {
		req := httptest.NewRequest(method, url, http.NoBody)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if xfh != "" {
			req.Header.Set("X-Forwarded-Host", xfh)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	t.Setenv("ALLOWED_HOSTS", "localhost, 192.168.1.5, ::1, Webterm.Example.COM.")
	h := buildHandler(mux, nil, "default-src 'self'", allowedHosts())

	cases := []struct {
		name        string
		method, url string
		origin, xfh string
		want        int
	}{
		{
			name:   "rebound host + matching Origin: session creation rejected",
			method: "POST", url: "http://attacker.evil:9848/api/sessions",
			origin: "http://attacker.evil:9848", want: http.StatusForbidden,
		},
		{
			name:   "rebound host: ws upgrade rejected",
			method: "GET", url: "http://attacker.evil:9848/ws", want: http.StatusForbidden,
		},
		{
			name:   "X-Forwarded-Host cannot smuggle an allowed name",
			method: "GET", url: "http://attacker.evil:9848/ws",
			xfh: "localhost", want: http.StatusForbidden,
		},
		{
			name:   "allowed host: session creation passes",
			method: "POST", url: "http://localhost:9848/api/sessions",
			origin: "http://localhost:9848", want: http.StatusCreated,
		},
		{
			name:   "allowed host: ws upgrade passes",
			method: "GET", url: "http://localhost:9848/ws", want: http.StatusOK,
		},
		{
			name:   "allowed IP passes",
			method: "GET", url: "http://192.168.1.5:9848/ws", want: http.StatusOK,
		},
		{
			name:   "case + trailing dot + port canonicalize",
			method: "GET", url: "http://WEBTERM.example.com:1234/ws", want: http.StatusOK,
		},
		{
			name:   "IPv6 spelling canonicalizes",
			method: "GET", url: "http://[0:0:0:0:0:0:0:1]:9848/ws", want: http.StatusOK,
		},
		{
			name:   "allowed host but cross-origin POST still rejected",
			method: "POST", url: "http://localhost:9848/api/sessions",
			origin: "http://attacker.evil", want: http.StatusForbidden,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(h, tc.method, tc.url, tc.origin, tc.xfh); got != tc.want {
				t.Errorf("%s %s = %d, want %d", tc.method, tc.url, got, tc.want)
			}
		})
	}

	t.Run("unset allowlist stays permissive", func(t *testing.T) {
		open := buildHandler(mux, nil, "default-src 'self'", nil)
		if got := do(open, "GET", "http://anything.example:9848/ws", "", ""); got != http.StatusOK {
			t.Errorf("GET /ws with nil allowlist = %d, want %d (unset ALLOWED_HOSTS checks no Host)", got, http.StatusOK)
		}
	})
}

// TestHostAllowlist_loopbackCarveOut pins the container-internal carve-out
// through the real middleware stack: with a browser-facing allowlist that
// names NO loopback entry, the image's own consumers — the Docker healthcheck
// (Host 127.0.0.1) and in-container tools clients (Host localhost) — must
// still be admitted because BOTH their socket peer and Host are loopback,
// while each attack shape the gate exists for stays rejected: a same-host
// browser hit by DNS rebinding presents a loopback PEER but the attacker's
// HOST (Host leg fails), and a remote client forging Host: 127.0.0.1 is not
// a loopback PEER (peer leg fails). A malformed RemoteAddr fails closed.
func TestHostAllowlist_loopbackCarveOut(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	t.Setenv("ALLOWED_HOSTS", "webterm.example.com") // deliberately no loopback entry
	h := buildHandler(mux, nil, "default-src 'self'", allowedHosts())

	do := func(url, remoteAddr string) int {
		req := httptest.NewRequest(http.MethodGet, url, http.NoBody)
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	cases := []struct {
		name       string
		url        string
		remoteAddr string
		want       int
	}{
		{
			name: "healthcheck shape: loopback peer + 127.0.0.1 Host admitted",
			url:  "http://127.0.0.1:9848/ws", remoteAddr: "127.0.0.1:54321",
			want: http.StatusOK,
		},
		{
			name: "tools shape: loopback peer + localhost Host admitted",
			url:  "http://localhost:9848/ws", remoteAddr: "127.0.0.1:54321",
			want: http.StatusOK,
		},
		{
			name: "IPv6 loopback peer + ::1 Host admitted",
			url:  "http://[::1]:9848/ws", remoteAddr: "[::1]:54321",
			want: http.StatusOK,
		},
		{
			name: "rebinding via same-host browser: loopback peer + attacker Host rejected",
			url:  "http://attacker.evil:9848/ws", remoteAddr: "127.0.0.1:54321",
			want: http.StatusForbidden,
		},
		{
			name: "forged loopback Host from remote peer rejected",
			url:  "http://127.0.0.1:9848/ws", remoteAddr: "192.168.1.50:44444",
			want: http.StatusForbidden,
		},
		{
			name: "malformed RemoteAddr fails closed",
			url:  "http://127.0.0.1:9848/ws", remoteAddr: "not-an-addr",
			want: http.StatusForbidden,
		},
		{
			name: "allowlisted host from remote peer still passes (unchanged)",
			url:  "http://webterm.example.com:9848/ws", remoteAddr: "192.168.1.50:44444",
			want: http.StatusOK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(tc.url, tc.remoteAddr); got != tc.want {
				t.Errorf("GET %s (peer %s) = %d, want %d", tc.url, tc.remoteAddr, got, tc.want)
			}
		})
	}
}

// TestHostAllowlist_blankConfigurationAnswersOnlyLoopback drives a configured but
// blank ALLOWED_HOSTS (only commas and whitespace) through the real allowedHosts
// into the chain. httpserver's ParseHostSetting returns an always-active policy, so
// an empty list admits only what its options admit, here the loopback exemption,
// and refuses every other Host, reads included.
func TestHostAllowlist_blankConfigurationAnswersOnlyLoopback(t *testing.T) {
	capture.Default(t)
	t.Setenv("ALLOWED_HOSTS", "  ,  , ")
	mux := http.NewServeMux()
	mux.HandleFunc("/probe", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h := buildHandler(mux, nil, "default-src 'self'", allowedHosts())

	for _, c := range []struct {
		name, host, remote string
		want               int
	}{
		{"a LAN read", "192.168.1.5:9848", "192.168.1.50:44444", http.StatusForbidden},
		{"a name read", "webterm.example.com:9848", "192.168.1.50:44444", http.StatusForbidden},
		{"a remote peer naming localhost", "localhost:9848", "192.168.1.50:44444", http.StatusForbidden},
		{"a loopback read", "localhost:9848", "127.0.0.1:54321", http.StatusNoContent},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+c.host+"/probe", http.NoBody)
			req.RemoteAddr = c.remote
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("blank ALLOWED_HOSTS: GET /probe on Host %s from %s = %d, want %d", c.host, c.remote, rec.Code, c.want)
			}
		})
	}
}

// TestStartTools_reconcileFailureLiftsGateDegraded pins the degraded-not-dead
// contract on the FAILURE path, which the happy-path convergence test cannot
// reach: a manifest with an enabled tool the (absent) catalog cannot resolve
// makes the boot reconcile job finish failed, and the syncing gate must STILL
// lift — with verdict "degraded" — so session creation never answers 503
// "tools installing" forever after a broken install. The install failure is
// local (no catalog knowledge), so the test is offline and fast.
func TestStartTools_reconcileFailureLiftsGateDegraded(t *testing.T) {
	dir := t.TempDir()
	writeToolsManifest(t, dir, `{"version":2,"tools":{"no-such-tool-xyz":{}}}`)

	rt := startTools(t.Context(), &baseTools{configDir: dir, catalogPath: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.close)

	deadline := time.Now().Add(10 * time.Second)
	for rt.syncing() {
		if time.Now().After(deadline) {
			t.Fatal("boot convergence gate never lifted after a failed reconcile; session creation would 503 forever")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := rt.state(); got != "degraded" {
		t.Errorf("state after failed reconcile = %q, want %q (a failed install must degrade, not stay syncing or report ok)", got, "degraded")
	}
}

// TestStartTools_emptyManifestSkipsGate pins the job==nil short-circuit: a
// pre-existing EMPTY manifest gives the boot reconcile nothing to converge
// (Reconcile returns a nil job), so the gate must never engage and the verdict
// is immediately "ok" — session creation is never blocked on a no-op pass.
func TestStartTools_emptyManifestSkipsGate(t *testing.T) {
	dir := t.TempDir()
	writeToolsManifest(t, dir, `{"version":2,"tools":{}}`)

	rt := startTools(t.Context(), &baseTools{configDir: dir, catalogPath: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.close)

	if rt.syncing() {
		t.Error("syncing gate engaged for an empty manifest; want an immediate no-op (nothing to converge)")
	}
	if got := rt.state(); got != "ok" {
		t.Errorf("state for an empty manifest = %q, want %q", got, "ok")
	}
}

// TestWarnIfNoLSPEnabled pins both silent branches of the code-intelligence
// nudge, which the boot-convergence path only exercises on the warning side:
// an ENABLED catalog-marked language server must silence the Warn (the whole
// point of the Lsp inventory marker), while an inventory read failure must report
// its own Warn without emitting the no-LSP nudge. Serial: mutates the
// process-global default logger.
func TestWarnIfNoLSPEnabled(t *testing.T) {
	const warnMsg = "no language servers enabled"

	// Returns the engine and the RESOLVED manifest path, which is both what
	// warnIfNoLSPEnabled must echo in its `manifest` field and the file the
	// held-manifest subtest corrupts.
	newEngine := func(t *testing.T, manifest, catalog string) (*toolbelt.Engine, string) {
		t.Helper()
		dir := t.TempDir()
		manifestPath := filepath.Join(dir, "tools.json")
		if err := os.WriteFile(manifestPath, []byte(manifest), 0o644); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		catalogPath := filepath.Join(dir, "catalog.json")
		if catalog == "" {
			catalogPath = filepath.Join(dir, "absent-catalog.json")
		} else if err := os.WriteFile(catalogPath, []byte(catalog), 0o644); err != nil {
			t.Fatalf("write catalog: %v", err)
		}
		eng, err := toolbelt.New(&toolbelt.Config{
			ConfigDir:   dir,
			ToolsDir:    filepath.Join(dir, "tools"),
			CatalogPath: catalogPath,
		})
		if err != nil {
			t.Fatalf("toolbelt.New: %v", err)
		}
		t.Cleanup(stopEngine(t, eng))
		return eng, manifestPath
	}
	t.Run("enabled catalog-marked LSP silences the warn", func(t *testing.T) {
		eng, manifestPath := newEngine(t,
			`{"version":2,"tools":{"gopls":{}}}`,
			`{"entries":{"gopls":{"name":"gopls","source":"go:golang.org/x/tools/gopls","lsp":true}}}`)
		records := capture.Default(t)
		warnIfNoLSPEnabled(eng, manifestPath)
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 0 {
			t.Errorf("log = %q; an enabled Lsp-marked tool must silence the nudge (got %d Warns)", records.Messages(), got)
		}
	})

	t.Run("no enabled LSP warns", func(t *testing.T) {
		// gopls present but disabled (a template), so the nudge must fire.
		eng, manifestPath := newEngine(t,
			`{"version":2,"tools":{"gopls":{"disabled":true}}}`,
			`{"entries":{"gopls":{"name":"gopls","source":"go:golang.org/x/tools/gopls","lsp":true}}}`)
		records := capture.Default(t)
		warnIfNoLSPEnabled(eng, manifestPath)
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 1 {
			t.Errorf("log = %q, want exactly one %q Warn (no enabled language server; got %d)", records.Messages(), warnMsg, got)
		}
		// The nudge tells an operator to edit a file, so it must name the file the
		// engine actually reads. Both hints used to spell "/config/tools.json"
		// literally and went stale when the manifest moved under /config/tools/,
		// sending the operator to a path that no longer exists. Pinning the field
		// to the resolved path is what makes that regression fail here.
		// AttrValue (substring), not AttrValueExact: warnMsg is the stable prefix
		// the count assertions key on, while the emitted message carries a
		// "; kiro code intelligence will be limited" tail.
		if got, ok := records.AttrValue(warnMsg, "manifest"); !ok || got != manifestPath {
			t.Errorf("manifest attr = %q (present=%t), want %q; the nudge must name the manifest the engine reads, not a hardcoded path", got, ok, manifestPath)
		}
	})

	t.Run("a manifest broken after start reads as the last good one", func(t *testing.T) {
		eng, manifestPath := newEngine(t,
			`{"version":2,"tools":{"gopls":{}}}`,
			`{"entries":{"gopls":{"name":"gopls","source":"go:golang.org/x/tools/gopls","lsp":true}}}`)
		// toolbelt holds the manifest it last applied while the file on disk is
		// unreadable (until SyncManifest adopts a new read), so Inventory still
		// answers the enabled gopls: neither the nudge nor the read-failure Warn.
		if err := os.WriteFile(manifestPath, []byte("{not json"), 0o644); err != nil {
			t.Fatalf("corrupt manifest: %v", err)
		}
		records := capture.Default(t)
		warnIfNoLSPEnabled(eng, manifestPath)
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 0 {
			t.Errorf("log = %q; the held manifest enables gopls, so the nudge must stay silent (got %d)", records.Messages(), got)
		}
		const readFailMsg = "tools: inventory read failed; cannot tell whether a language server is enabled"
		if got := records.CountLevel(slog.LevelWarn, readFailMsg); got != 0 {
			t.Errorf("log = %q; Inventory answers the held manifest, so no read-failure Warn (got %d)", records.Messages(), got)
		}
	})

	t.Run("an unreadable install record warns without the nudge", func(t *testing.T) {
		eng, manifestPath := newEngine(t, `{"version":2,"tools":{}}`, "")
		// toolbelt refuses a tools-state.json it cannot decode on every read.
		statePath := filepath.Join(filepath.Dir(manifestPath), "tools-state.json")
		if err := os.WriteFile(statePath, []byte("{not json"), 0o644); err != nil {
			t.Fatalf("corrupt install record: %v", err)
		}
		records := capture.Default(t)
		warnIfNoLSPEnabled(eng, manifestPath)
		const readFailMsg = "tools: inventory read failed; cannot tell whether a language server is enabled"
		if got := records.CountLevel(slog.LevelWarn, readFailMsg); got != 1 {
			t.Errorf("log = %q, want exactly one read-failure Warn (got %d)", records.Messages(), got)
		}
		if hint, ok := records.AttrValue(readFailMsg, "hint"); !ok || !strings.Contains(hint, "tools-state.json") {
			t.Errorf("hint = %q (present=%t); the repair hint must name the install record, which is the file refused here", hint, ok)
		}
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 0 {
			t.Errorf("log = %q; a failed read says nothing about language servers, so no nudge (got %d)", records.Messages(), got)
		}
	})
}

// TestAllowedHosts pins ALLOWED_HOSTS as docs/configuration.md states it and
// httpserver's ParseHostSetting docs back it: unset answers only loopback, with a
// warning that says so; a refused entry is dropped and named in one Warn line by
// its position, counted from 1 with blank entries counted, never by its text,
// while the server keeps serving the listed hosts; an all-refused list admits only
// a request this machine sends to itself. Serial: capture.Default mutates the
// process-global default logger.
func TestAllowedHosts(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/probe", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	get := func(t *testing.T, policy *httpserver.HostPolicy, host, remoteAddr string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://"+host+"/probe", http.NoBody)
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		buildHandler(mux, nil, "default-src 'self'", policy).ServeHTTP(rec, req)
		return rec.Code
	}

	t.Run("unset answers only loopback and says so", func(t *testing.T) {
		records := capture.Default(t)
		t.Setenv("ALLOWED_HOSTS", "")
		policy := allowedHosts()
		if got := get(t, policy, "anything.example:9848", "192.168.1.50:44444"); got != http.StatusForbidden {
			t.Errorf("unset ALLOWED_HOSTS: remote GET = %d, want 403", got)
		}
		if got := get(t, policy, "localhost:9848", "127.0.0.1:54321"); got != http.StatusNoContent {
			t.Errorf("unset ALLOWED_HOSTS: loopback GET = %d, want 204", got)
		}
		if got := records.CountLevel(slog.LevelWarn, "ALLOWED_HOSTS"); got != 1 {
			t.Fatalf("log = %q, want exactly one Warn naming ALLOWED_HOSTS (got %d)", records.Messages(), got)
		}
		if !records.Contains("every host is refused, except a request this machine sends to itself, until it is listed") {
			t.Errorf("warning = %q, want it to say every host is refused until it is listed", records.Messages())
		}
	})

	t.Run("a refused entry is reported by position and the rest keeps serving", func(t *testing.T) {
		records := capture.Default(t)
		// The third entry, counting the blank second, is a URL with a credential.
		const secret = "hunter2-sekret-token"
		t.Setenv("ALLOWED_HOSTS", "webterm.example.com,,https://user:"+secret+"@shell.example.net,192.168.1.5")
		policy := allowedHosts()
		if got := records.CountLevel(slog.LevelWarn, "ALLOWED_HOSTS"); got != 1 {
			t.Fatalf("log = %q, want exactly one Warn naming ALLOWED_HOSTS (got %d)", records.Messages(), got)
		}
		if got, ok := records.AttrValue("ALLOWED_HOSTS", "positions"); !ok || got != "[3]" {
			t.Errorf("Warn positions = %q (present=%v), want [3]", got, ok)
		}
		if got, ok := records.AttrValue("ALLOWED_HOSTS", "kept"); !ok || got != "2" {
			t.Errorf("Warn kept = %q (present=%v), want 2", got, ok)
		}
		if logContains(records, secret) || logContains(records, "shell.example.net") {
			t.Errorf("log %q carries the refused entry's text; only its position may be logged", records.Messages())
		}
		for host, want := range map[string]int{
			"webterm.example.com:9848": http.StatusNoContent,
			"192.168.1.5:9848":         http.StatusNoContent,
			"shell.example.net:9848":   http.StatusForbidden,
			"http:9848":                http.StatusForbidden,
		} {
			if got := get(t, policy, host, "192.168.1.50:44444"); got != want {
				t.Errorf("GET on Host %s = %d, want %d", host, got, want)
			}
		}
	})

	t.Run("an all-refused list admits only loopback", func(t *testing.T) {
		records := capture.Default(t)
		t.Setenv("ALLOWED_HOSTS", ":9848,192.0.2.0/24")
		policy := allowedHosts()
		if got := records.CountLevel(slog.LevelWarn, "ALLOWED_HOSTS"); got != 1 {
			t.Fatalf("log = %q, want exactly one Warn naming ALLOWED_HOSTS (got %d)", records.Messages(), got)
		}
		if got, ok := records.AttrValue("ALLOWED_HOSTS", "positions"); !ok || got != "[1 2]" {
			t.Errorf("Warn positions = %q (present=%v), want [1 2]", got, ok)
		}
		if got, ok := records.AttrValue("ALLOWED_HOSTS", "kept"); !ok || got != "0" {
			t.Errorf("Warn kept = %q (present=%v), want 0", got, ok)
		}
		if logContains(records, "192.0.2.0/24") {
			t.Errorf("log %q carries a refused entry's text", records.Messages())
		}
		if got := get(t, policy, "webterm.example.com:9848", "192.168.1.50:44444"); got != http.StatusForbidden {
			t.Errorf("all-refused list: remote GET = %d, want 403; the host check must stay active", got)
		}
		if got := get(t, policy, "127.0.0.1:9848", "127.0.0.1:54321"); got != http.StatusNoContent {
			t.Errorf("all-refused list: loopback GET = %d, want 204", got)
		}
	})
}

// TestSessionCommand_missingBinaryAborts pins the guard script's first
// branch, which the fakeCLI-based tests never reach (their stub always
// exists): when the configured kiro-cli path does not resolve (a failed
// first-boot install on the persistent volume), the wrapper exits non-zero
// with the operator-facing install hint -- naming /healthz -- and never
// falls through to the device-flow login or chat. Without this branch the
// user would instead see the misleading "not signed in" explainer followed
// by a shell command-not-found error (verified by running the script with
// the guard removed).
func TestSessionCommand_missingBinaryAborts(t *testing.T) {
	cliPath := filepath.Join(t.TempDir(), "no-such-kiro-cli")

	argv := sessionCommand(cliPath)
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput() // #nosec G204 -- test executes its own wrapper
	if err == nil {
		t.Fatalf("wrapper succeeded despite a missing kiro-cli binary; output: %s", out)
	}
	if !strings.Contains(string(out), "kiro-cli is not installed or not on PATH") {
		t.Errorf("missing the operator-facing install hint; output: %s", out)
	}
	if !strings.Contains(string(out), "/healthz") {
		t.Errorf("hint does not point at /healthz; output: %s", out)
	}
	if strings.Contains(string(out), "CHAT_STARTED") || strings.Contains(string(out), "device-flow sign-in") {
		t.Errorf("guard fell through to login/chat despite a missing binary; output: %s", out)
	}
}

func TestEmbeddedRequiredToolsNonEmpty(t *testing.T) {
	names := toolbelt.ParseRequireList(requiredToolsList)
	if len(names) == 0 {
		t.Fatal("embedded required-tools.txt parses to zero names")
	}
	// The seed templates must stay covered: the runtime refresh gate
	// protects exactly what the image-build verify gate protects.
	for name := range toolbelt.DefaultSeed().Tools {
		if !slices.Contains(names, name) {
			t.Errorf("required-tools.txt missing seed name %q", name)
		}
	}
	// Earlier images seeded gh, so existing manifests still carry its row.
	if !slices.Contains(names, "gh") {
		t.Error(`required-tools.txt missing "gh", which manifests seeded by earlier images still name`)
	}
}

// TestAwaitBootConvergence_waitFailureLiftsGateDegraded pins the Wait-error
// branch of awaitBootConvergence, which the startTools-driven tests cannot
// reach (they always hand it a real job ID): when the engine cannot report
// the boot reconcile job's outcome (Wait errors, e.g. an unknown job id),
// the verdict must be recorded as "degraded" exactly once -- the gate-lift
// invariant that keeps session creation from answering 503 "tools
// installing" forever -- and the failure must be operator-visible as the
// boot-reconcile-wait Warn. Serial: capture.Default mutates the
// process-global default logger.
func TestAwaitBootConvergence_waitFailureLiftsGateDegraded(t *testing.T) {
	records := capture.Default(t)
	dir := t.TempDir()
	eng, err := toolbelt.New(&toolbelt.Config{
		ConfigDir: dir,
		ToolsDir:  filepath.Join(dir, "tools"),
	})
	if err != nil {
		t.Fatalf("toolbelt.New: %v", err)
	}
	t.Cleanup(stopEngine(t, eng))

	var verdicts []string
	awaitBootConvergence(t.Context(), eng, "no-such-job-id", func(v string) { verdicts = append(verdicts, v) }, filepath.Join(dir, "tools.json"))

	if len(verdicts) != 1 || verdicts[0] != "degraded" {
		t.Fatalf("verdicts = %v, want exactly one \"degraded\" (the syncing gate must lift even when the job outcome is unknowable)", verdicts)
	}
	if got := records.CountLevel(slog.LevelWarn, "boot reconcile wait failed"); got != 1 {
		t.Errorf("log = %q, want exactly one wait-failed Warn (got %d)", records.Messages(), got)
	}
}

// jobEvent builds one OnJobChanged callback argument for the reducer table
// below, in the shape toolbelt's jobQueue hands out (a *Job view).
func jobEvent(kind, state string) *toolbelt.Job {
	return &toolbelt.Job{Kind: kind, State: state}
}

// TestToolsStatus_reducerTransitions pins the /healthz tools field's state
// machine, one row per transition the reducer must or must NOT make: degraded ->
// ok is reachable, so a repair heals the field live; catalog-refresh, update,
// uninstall and disable never move it, since a refresh fails routinely before the
// publisher is reachable; and before the boot verdict no job moves it, since the
// boot reconcile's own terminal callback can run before startTools records the
// verdict, and moving the field out of syncing then would open the session gate
// early.
func TestToolsStatus_reducerTransitions(t *testing.T) {
	t.Parallel()

	// noBoot means the boot verdict has not been recorded yet: the reducer's
	// live half must still be disarmed.
	const noBoot = ""

	for name, tc := range map[string]struct {
		boot string          // boot verdict, or noBoot
		jobs []*toolbelt.Job // OnJobChanged transitions, in order
		want string
	}{
		"initial state is syncing": {boot: noBoot, want: toolsStateSyncing},
		"pre-verdict success is ignored": {
			boot: noBoot,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindReconcile, toolbelt.JobDone)},
			want: toolsStateSyncing,
		},
		"pre-verdict failure is ignored": {
			boot: noBoot,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobFailed)},
			want: toolsStateSyncing,
		},
		"boot failure then a successful install heals": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobDone)},
			want: toolsStateOK,
		},
		"boot failure then a successful reconcile heals": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindReconcile, toolbelt.JobDone)},
			want: toolsStateOK,
		},
		"failed install degrades": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobFailed)},
			want: toolsStateDegraded,
		},
		"failed reconcile degrades": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindReconcile, toolbelt.JobFailed)},
			want: toolsStateDegraded,
		},
		"failed catalog refresh does not degrade": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindCatalogRefresh, toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"successful catalog refresh does not heal": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindCatalogRefresh, toolbelt.JobDone)},
			want: toolsStateDegraded,
		},
		"failed update does not degrade": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindUpdate, toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"successful update does not heal": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindUpdate, toolbelt.JobDone)},
			want: toolsStateDegraded,
		},
		"failed uninstall does not degrade": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindUninstall, toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"successful uninstall does not whitewash": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindUninstall, toolbelt.JobDone)},
			want: toolsStateDegraded,
		},
		"failed disable does not degrade": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindDisable, toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"successful disable does not whitewash": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindDisable, toolbelt.JobDone)},
			want: toolsStateDegraded,
		},
		"an unrecognized future job kind is ignored": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent("some-kind-toolbelt-adds-later", toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"queued and running are in flight, not verdicts": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobQueued),
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobRunning),
			},
			want: toolsStateOK,
		},
		"cancellation is not a fault": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobCancelled)},
			want: toolsStateOK,
		},
		"cancellation does not heal either": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobCancelled)},
			want: toolsStateDegraded,
		},
		"the last counted job wins": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobFailed),
				jobEvent(toolbelt.JobKindCatalogRefresh, toolbelt.JobFailed),
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobDone),
			},
			want: toolsStateOK,
		},
		"a repair followed by a regression degrades again": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobDone),
				jobEvent(toolbelt.JobKindReconcile, toolbelt.JobFailed),
			},
			want: toolsStateDegraded,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newToolsStatus()
			if got := s.get(); got != toolsStateSyncing {
				t.Fatalf("initial state = %q, want %q", got, toolsStateSyncing)
			}
			if tc.boot != noBoot {
				s.recordBoot(tc.boot)
			}
			for _, j := range tc.jobs {
				s.observeJob(j)
			}
			if got := s.get(); got != tc.want {
				t.Errorf("state = %q, want %q", got, tc.want)
			}
			// syncing is entered once and never re-entered: a health consumer
			// reads it as the gated boot window, so a post-verdict job must
			// never put the field back there.
			if tc.boot != noBoot && s.get() == toolsStateSyncing {
				t.Errorf("state fell back to %q after the boot verdict; that value means the session-create gate is closed", toolsStateSyncing)
			}
		})
	}
}

// TestStartTools_toolsFieldRecoversLiveWithoutTouchingGates drives the reducer
// through the real engine and the OnJobChanged wiring startTools installs: a
// failed boot reconcile, a repair install, a failed install, a removal and a
// converging install, then a failed catalog refresh that must leave the verdict.
// /healthz's tools field follows the job verdict only while nothing is missing,
// so the repair alone leaves it degraded. After each install stage the
// session-create gate stays lifted (composeGate with rt.syncing, the predicate
// registerRoutes installs) and kiro-cli readiness keeps health at 200.
func TestStartTools_toolsFieldRecoversLiveWithoutTouchingGates(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash unavailable; the manual install below is the offline success path: %v", err)
	}
	dir := t.TempDir()
	// faketool installs offline via a manual command (no catalog, no network);
	// no-such-tool-xyz has no source and no catalog to hydrate from, so its
	// install always fails. Both enabled, so the boot reconcile fails overall.
	manifest := `{"version":2,"tools":{` +
		`"no-such-tool-xyz":{},` +
		`"faketool":{"source":"manual","version":"1.0.0","probe":"faketool",` +
		`"install":"printf '#!/bin/sh\nexit 0\n' > \"$BIN/faketool\"; chmod 0755 \"$BIN/faketool\""}` +
		`}}`
	writeToolsManifest(t, dir, manifest)

	rt := startTools(t.Context(), &baseTools{configDir: dir, catalogPath: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.close)

	// The create gate, driven by the production predicate. A real POST would
	// spawn a PTY whose logging goroutines leak into later capture tests, so
	// the inner handler is a stub.
	inner := 0
	gated := composeGate(
		func(next http.Handler) http.Handler { return next },
		func() (bool, string) { return rt.syncing(), "tools installing" },
	)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		inner++
		w.WriteHeader(http.StatusCreated)
	}))

	// kiro-cli readiness: a stub this test never flips, so any change in the
	// health status field would have to come from the tools reducer.
	var kiroReadyCalls atomic.Int64
	deps := newTestDeps(true)
	deps.toolsState = rt.state
	deps.toolsMissing = rt.missing
	deps.kiroReady = func() (bool, string) {
		kiroReadyCalls.Add(1)
		return true, ""
	}
	health := handleHealth(deps)

	assertStage := func(stage, wantState, wantHealth string, wantMissing int) {
		t.Helper()
		// Wait's return does not mean OnJobChanged has seen the terminal state,
		// and the recount runs on its own goroutine after that, so poll.
		settled := func() bool {
			n, ok := rt.missing()
			return rt.state() == wantState && ok && n == wantMissing
		}
		for deadline := time.Now().Add(10 * time.Second); !settled() && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		if n, ok := rt.missing(); rt.state() != wantState || !ok || n != wantMissing {
			t.Fatalf("%s: tools state = %q, missing = %d (counted %v), want %q and %d", stage, rt.state(), n, ok, wantState, wantMissing)
		}
		if rt.syncing() {
			t.Fatalf("%s: the session-create gate re-closed; the reducer must not be able to reach it", stage)
		}
		before := inner
		rec := httptest.NewRecorder()
		gated.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, terminal.SessionsPath, http.NoBody))
		if rec.Code != http.StatusCreated || inner != before+1 {
			t.Fatalf("%s: session create = %d (body %s), want 201 pass-through; the tools field must never gate creation",
				stage, rec.Code, rec.Body.String())
		}
		hrec := httptest.NewRecorder()
		health(hrec, httptest.NewRequest(http.MethodGet, "/healthz", http.NoBody))
		if hrec.Code != http.StatusOK {
			t.Fatalf("%s: health = %d (body %s), want 200; tool convergence never gates readiness",
				stage, hrec.Code, hrec.Body.String())
		}
		want := fmt.Sprintf(`{"status":"ok","tools":%q,"tools_missing":%d}`, wantHealth, wantMissing)
		if got := strings.TrimSpace(hrec.Body.String()); got != want {
			t.Fatalf("%s: health body = %s, want %s", stage, got, want)
		}
	}

	// Boot: the reconcile fails, the gate lifts anyway, the field degrades.
	deadline := time.Now().Add(30 * time.Second)
	for rt.syncing() {
		if time.Now().After(deadline) {
			t.Fatal("boot convergence gate never lifted after a failed reconcile; session creation would 503 forever")
		}
		time.Sleep(10 * time.Millisecond)
	}
	assertStage("after a failed boot reconcile", toolsStateDegraded, toolsStateDegraded, 1)

	runJob := func(stage string, enqueue func() (*toolbelt.Job, error), wantState string) {
		t.Helper()
		j, err := enqueue()
		if err != nil {
			t.Fatalf("%s: enqueue: %v", stage, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		final, err := rt.engine.Wait(ctx, j.ID)
		if err != nil {
			t.Fatalf("%s: wait: %v", stage, err)
		}
		if final.State != wantState {
			t.Fatalf("%s: job state = %q (error %q), want %q", stage, final.State, final.Error, wantState)
		}
	}

	// A repair through the loopback tools API enqueues exactly this install job:
	// the verdict heals with no restart, but the other entry is still missing.
	runJob("repair install", func() (*toolbelt.Job, error) { return rt.engine.Install("faketool") }, toolbelt.JobDone)
	assertStage("after a successful repair install", toolsStateOK, toolsStateDegraded, 1)

	runJob("failing install", func() (*toolbelt.Job, error) { return rt.engine.Install("no-such-tool-xyz") }, toolbelt.JobFailed)
	assertStage("after a failed install", toolsStateDegraded, toolsStateDegraded, 1)

	// A removal is not a counted job, so the failed verdict stands with nothing missing.
	runJob("remove the failing entry", func() (*toolbelt.Job, error) {
		j, _, err := rt.engine.Remove("no-such-tool-xyz")
		return j, err
	}, toolbelt.JobDone)
	assertStage("after removing the failing entry", toolsStateDegraded, toolsStateDegraded, 0)

	runJob("converging install", func() (*toolbelt.Job, error) { return rt.engine.Install("faketool") }, toolbelt.JobDone)
	assertStage("after a converging install", toolsStateOK, toolsStateOK, 0)

	if kiroReadyCalls.Load() == 0 {
		t.Error("kiroReady was never consulted; the health assertions above never proved readiness stayed separate")
	}

	// A failed catalog refresh must NOT touch the verdict. It runs last: only a
	// Shutdown that returns nil proves its change reached OnJobChanged, and a
	// later counted job would overwrite what it did. The URL is empty here (no
	// TOOL_CATALOG_URL), so the fetch fails.
	runJob("catalog refresh", rt.engine.RefreshCatalog, toolbelt.JobFailed)
	stopEngine(t, rt.engine)()
	if got := rt.state(); got != toolsStateOK {
		t.Errorf("tools state after a failed catalog refresh = %q, want %q; a routine refresh failure must not degrade the field", got, toolsStateOK)
	}
}

// TestToolsStatus_callbackAndHealthReadAreRaceClean pins the concurrency
// contract the reducer was written for: OnJobChanged runs one call at a time,
// on whichever goroutine delivers the change, while /healthz reads the field on
// request goroutines. Meaningful under -race, which CI runs; without it the
// assertions still catch a torn or unexpected value.
func TestToolsStatus_callbackAndHealthReadAreRaceClean(t *testing.T) {
	t.Parallel()

	s := newToolsStatus()
	s.recordBoot(toolsStateDegraded)

	deps := newTestDeps(true)
	deps.toolsState = s.get
	deps.toolsMissing = s.missingCount
	health := handleHealth(deps)

	const rounds = 200
	var wg sync.WaitGroup
	// The one writer: the callback path, alternating a failing and a
	// succeeding counted job plus an excluded one.
	wg.Go(func() {
		for i := range rounds {
			state := toolbelt.JobDone
			if i%2 == 1 {
				state = toolbelt.JobFailed
			}
			for _, kind := range []string{toolbelt.JobKindInstall, toolbelt.JobKindReconcile, toolbelt.JobKindCatalogRefresh} {
				s.observeJob(jobEvent(kind, state))
			}
		}
	})
	// Readers: the health handler, plus the raw getter registerRoutes wires.
	for range 3 {
		wg.Go(func() {
			for range rounds {
				rec := httptest.NewRecorder()
				health(rec, httptest.NewRequest(http.MethodGet, "/healthz", http.NoBody))
				if rec.Code != http.StatusOK {
					t.Errorf("health during concurrent job transitions = %d, want 200", rec.Code)
					return
				}
				switch got := s.get(); got {
				case toolsStateOK, toolsStateDegraded:
				default:
					t.Errorf("state read = %q, want ok or degraded (syncing is never re-entered after the boot verdict)", got)
					return
				}
			}
		})
	}
	wg.Wait()
}

// The TRUSTED_INSTALL_UIDS warning, duplicated verbatim from
// parseTrustedInstallUIDs (main.go). Duplicating the prose is the point, as it is
// for the TRUSTED_PROXIES hints: this record is the ONLY thing an operator sees
// about a dropped entry, and an entry can be a compose-interpolated credential
// (CWE-532), so both strings must stay FIXED and cannot grow an input-derived
// tail. A deliberate rewording updates both sides; anything else is the
// regression these pins exist to fail.
const (
	trustedUIDsBadMsg  = "dropping unusable TRUSTED_INSTALL_UIDS entries; the kiro-cli install and the tools engine keep enforcing custody against those identities"
	trustedUIDsBadHint = "each entry is a single numeric uid greater than 0 (e.g. 1000,1001); root is trusted already, and every identity listed must be at least as privileged as this server"
)

// TestParseTrustedInstallUIDs pins the whole TRUSTED_INSTALL_UIDS contract:
// the EMPTY default (no trust grant, so pin's custody check applies in
// full), the drop-the-unusable-keep-the-rest posture, the two numeric shapes that
// are rejected as well as non-numeric text (0 is root, which the library trusts
// anyway; a negative is not an identity), deduplication, first-seen order, and
// the by-name-and-count-only warning.
//
// Order is asserted exactly rather than as a set, because it is the property that
// makes the value handed to the library reproducible for an operator reading the
// list back.
//
// Two forms of the confidentiality assertion: a needle sweep proves a specific
// value stayed out, and assertAttrSchema pins the record's EXACT attr set so a
// value reaching the log under any name, in any shape, fails even where a needle
// would be vacuous (the fixed hint necessarily contains "1000", "1001" and "0").
//
// Serial: capture.Default mutates the process-global default logger.
func TestParseTrustedInstallUIDs(t *testing.T) {
	const key = "TRUSTED_INSTALL_UIDS"
	const token = "s3cr3t-token-abc123"
	cases := map[string]struct {
		raw   string
		unset bool
		want  []int
		// wantInvalid is the dropped-entry count the warning must report; 0 means
		// no warning at all is expected.
		wantInvalid int
		// rawMustStayOut asks for the needle form of the confidentiality
		// assertion, and is set only where finding the value in the log would PROVE
		// a leak. It is off for the numeric cases, whose digits appear in the fixed
		// hint's own examples.
		rawMustStayOut bool
	}{
		// The default, in all three spellings of "the operator declared nothing":
		// no grant, and silence — the strict custody check is the expected
		// behaviour here, not a degraded one worth reporting.
		"unset grants nothing":            {unset: true},
		"empty grants nothing":            {raw: ""},
		"whitespace only grants nothing":  {raw: "   \t "},
		"a lone separator grants nothing": {raw: ","},

		// The usable shapes.
		"one uid":                       {raw: "1000", want: []int{1000}},
		"several uids":                  {raw: "1000,1001,1002", want: []int{1000, 1001, 1002}},
		"surrounding whitespace trims":  {raw: " 1000 ,\t1001 ", want: []int{1000, 1001}},
		"blank entries are skipped":     {raw: "1000,,1001,", want: []int{1000, 1001}},
		"a duplicate collapses":         {raw: "1000,1000,1001,1000", want: []int{1000, 1001}},
		"first-seen order is preserved": {raw: "1002,1000,1001", want: []int{1002, 1000, 1001}},

		// The rejected shapes, each dropped with one by-name warning rather than
		// failing the boot.
		"a non-numeric entry is dropped": {raw: "notauid", wantInvalid: 1, rawMustStayOut: true},
		"zero is dropped":                {raw: "0", wantInvalid: 1},
		"a negative uid is dropped":      {raw: "-1000", wantInvalid: 1},
		"a float is dropped":             {raw: "1000.5", wantInvalid: 1, rawMustStayOut: true},

		// The shape that motivates naming the key only: a compose interpolation
		// mistake (TRUSTED_INSTALL_UIDS: ${SOME_TOKEN}) puts a credential here.
		"a token-shaped value is dropped": {raw: token, wantInvalid: 1, rawMustStayOut: true},

		// Mixed: the usable entries survive, and every dropped one is counted.
		"valid entries survive alongside invalid ones": {
			raw: "1000,notauid,0,-5,1001", want: []int{1000, 1001}, wantInvalid: 3, rawMustStayOut: false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)
			// t.Setenv first even for the unset case: it registers the restore of
			// whatever the ambient environment held, and the Unsetenv then makes
			// the key genuinely absent for this subtest rather than empty.
			t.Setenv(key, tc.raw)
			if tc.unset {
				if err := os.Unsetenv(key); err != nil {
					t.Fatalf("unset %s: %v", key, err)
				}
			}

			got := parseTrustedInstallUIDs()
			if !slices.Equal(got, tc.want) {
				t.Errorf("parseTrustedInstallUIDs() with %s=%q (unset=%v) = %v, want %v", key, tc.raw, tc.unset, got, tc.want)
			}
			wantWarns := 0
			if tc.wantInvalid > 0 {
				wantWarns = 1
			}
			if n := records.CountLevel(slog.LevelWarn, ""); n != wantWarns {
				t.Errorf("log = %q, want exactly %d Warn (got %d)", records.Messages(), wantWarns, n)
			}
			if wantWarns == 0 {
				return
			}
			// Exact message, not a substring: a regression that appends the
			// rejected entries to the sentence keeps every substring match green.
			if n := records.CountExact(trustedUIDsBadMsg); n != 1 {
				t.Errorf("log = %q, want exactly one Warn whose message is exactly %q (got %d); the message must be a fixed string with no input-derived tail",
					records.Messages(), trustedUIDsBadMsg, n)
			}
			assertAttrSchema(t, records, slog.LevelWarn, trustedUIDsBadMsg, map[string]attrCheck{
				"invalid_count": wantInt(tc.wantInvalid),
				"hint":          wantString(trustedUIDsBadHint),
			})
			if tc.rawMustStayOut && logContains(records, tc.raw) {
				t.Errorf("log = %q carries the raw %s value; a compose interpolation mistake can put a credential on this key, so a dropped entry must be warned about by NAME and COUNT only",
					records.Messages(), key)
			}
		})
	}
}

// TestParseCatalogRefresh_warnsByNameOnly pins which TOOL_CATALOG_REFRESH values
// warn, each warning's message and exact attribute set, and that no supplied value
// reaches a log record: a compose expansion mistake can put a credential on this
// key (CWE-532).
// Serial: capture.Default mutates the process-global default logger.
func TestParseCatalogRefresh_warnsByNameOnly(t *testing.T) {
	const token = "s3cr3t-token-abc123"
	const unparseable = "cannot parse interval, using default"
	fellBack := map[string]attrCheck{
		"name": wantString(catalogRefreshKey), "default": wantString(toolbelt.DefaultCatalogRefresh.String()),
	}
	clampedTo := func(bound time.Duration) map[string]attrCheck {
		return map[string]attrCheck{"name": wantString(catalogRefreshKey), "clamped_to": wantString(bound.String())}
	}
	cases := map[string]struct {
		raw  string
		want time.Duration
		// msg is the one Warn's message, and schema its attributes; an empty msg
		// means the value is silent.
		msg    string
		schema map[string]attrCheck
	}{
		"token-shaped value falls back and warns by name": {token, toolbelt.DefaultCatalogRefresh, unparseable, fellBack},
		"negative duration falls back and warns by name": {
			"-5m", toolbelt.DefaultCatalogRefresh, "interval is negative, using default", fellBack,
		},
		// Go duration units are case-sensitive, so a case-varied unit is rejected
		// even though "OFF" is accepted.
		"a case-varied unit is rejected": {"24H", toolbelt.DefaultCatalogRefresh, unparseable, fellBack},
		"below the minimum is clamped with a warn": {
			"30m", toolbelt.MinCatalogRefresh, "interval clamped", clampedTo(toolbelt.MinCatalogRefresh),
		},
		"above the maximum is clamped with a warn": {
			"721h", toolbelt.MaxCatalogRefresh, "interval clamped", clampedTo(toolbelt.MaxCatalogRefresh),
		},
		"unset is the silent default":            {raw: "", want: toolbelt.DefaultCatalogRefresh},
		"off disables the schedule silently":     {raw: "off", want: 0},
		"zero disables the schedule silently":    {raw: "0", want: 0},
		"a duration inside the bounds is silent": {raw: "6h", want: 6 * time.Hour},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)

			if got := parseCatalogRefresh(tc.raw); got != tc.want {
				t.Errorf("parseCatalogRefresh(%q) = %v, want %v", tc.raw, got, tc.want)
			}
			wantWarns := 0
			if tc.msg != "" {
				wantWarns = 1
			}
			if got := records.CountLevel(slog.LevelWarn, ""); got != wantWarns {
				t.Errorf("log = %q, want exactly %d Warn (got %d)", records.Messages(), wantWarns, got)
			}
			if tc.msg != "" {
				if got := records.Messages(); len(got) != 1 || got[0] != tc.msg {
					t.Errorf("log = %q, want the single message %q", got, tc.msg)
				}
				assertAttrSchema(t, records, slog.LevelWarn, tc.msg, tc.schema)
			}
			if tc.raw != "" && logContains(records, tc.raw) {
				t.Errorf("log = %q carries the raw TOOL_CATALOG_REFRESH value; a compose expansion mistake can put a credential on this key, so a rejected or clamped value must be warned about by NAME only",
					records.Messages())
			}
		})
	}
}

// accessLinesFor returns the httpserver access-log records captured for path, in
// order, as attribute maps. Pass "" to get every access line whatever its
// recorded path — needed for requests under the /api/sessions/ subtree, whose
// recorded path is the route template (or the "(unmatched)" marker) rather than
// the raw one, because WithTemplatePathsUnder keeps session tokens out of the
// log. The access line's message is httpserver's "http", so every other record the
// server emits (the engine's session and attach lines) is filtered out.
// capture.Recorder is concurrency-safe, so it works while an httptest server serves.
func accessLinesFor(rec *capture.Recorder, path string) []map[string]string {
	var out []map[string]string
	for _, r := range rec.Records() {
		if r.Message != "http" {
			continue
		}
		attrs := make(map[string]string, r.NumAttrs())
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		if path == "" || attrs["path"] == path {
			out = append(out, attrs)
		}
	}
	return out
}

// awaitAccessLines waits until at least want access records exist for path and
// returns them. Polling rather than reading once: the line is written from a
// DEFERRED call inside the middleware, so it can land after the client has
// already read the response, and for a hijacked stream it lands only when the
// handler returns. Counting is what makes each case's assertion exact — several
// refusal shapes share status 400, so "a 400 line exists" would be satisfied by
// an earlier case's line.
func awaitAccessLines(t *testing.T, rec *capture.Recorder, path string, want int) []map[string]string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if lines := accessLinesFor(rec, path); len(lines) >= want {
			return lines
		}
		if time.Now().After(deadline) {
			t.Fatalf("access log has %d lines for %s, want %d; a refused upgrade must keep its line (records: %v)",
				len(accessLinesFor(rec, path)), path, want, rec.Messages())
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestAccessLogSkipsOnlyCompletedUpgrades is the payoff test for the access
// log's move from a local willUpgrade predicate (a request-shaped PREDICTION of
// what the engine's websocket.Accept would admit) to httpserver.WithSkipUpgrades (a
// response-shaped OUTCOME: a recorded 101 or a bare hijack). It drives a REAL
// handshake against the engine over a real server, because that is the only way
// the outcome exists at all: no fake mux can be skipped by this option, and a
// predicate test could only ever restate the app's own guess.
//
// One completed upgrade, then every refusal shape, then the count check that
// ties them together: the number of /ws access lines must equal the number of
// REFUSALS, so the completed upgrade contributed none and no refusal was
// swallowed. Two of the refusals are the cases the deleted predicate got WRONG
// and could not have got right without copying more of coder/websocket into this
// app — a malformed Sec-WebSocket-Key VALUE (Accept base64-decodes it and
// requires 16 bytes; the predicate only counted the field) and the cross-origin
// 403 (the predicate deliberately did not model the engine's origin policy).
// Both were suppressed as if they had upgraded, losing status, duration, request
// id and client ip for exactly the requests an operator greps for when a browser
// cannot attach.
//
// Serial: capture.Default mutates the process-global default logger.
func TestAccessLogSkipsOnlyCompletedUpgrades(t *testing.T) {
	rec := capture.Default(t)
	mux, _, csp, id := mustStartSession(t, newTestDeps(true))
	srv := httptest.NewServer(buildHandler(mux, nil, csp, nil))
	t.Cleanup(srv.Close)

	// A COMPLETED handshake: the one shape whose access line would be a lie
	// (status 101 recorded now, the line emitted hours later at socket close
	// with a session-length duration).
	resp, err := srv.Client().Do(newWSUpgradeRequest(t, srv.URL, string(id), srv.URL))
	if err != nil {
		t.Fatalf("/ws handshake: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Body.Close()
		t.Fatalf("/ws handshake status = %d, want 101; without a real upgrade this test proves nothing about suppression", resp.StatusCode)
	}
	// Closing the hijacked connection is what makes the engine's handler return,
	// which is when the deferred access log runs for this request.
	resp.Body.Close()

	// 16 zero bytes, base64: structurally valid, so it isolates the OTHER
	// mangles from the key-validity refusal below.
	const key = "AAAAAAAAAAAAAAAAAAAAAA=="
	refusals := []struct {
		name       string
		mangle     func(*http.Request)
		wantStatus int
	}{
		{
			name:       "missing upgrade headers are answered 426 and logged",
			mangle:     func(r *http.Request) { r.Header.Del("Upgrade"); r.Header.Del("Connection") },
			wantStatus: http.StatusUpgradeRequired,
		},
		{
			name: "a non-GET is answered 405 and logged",
			// Same-origin fetch metadata, so the method is the only refusal.
			mangle: func(r *http.Request) {
				r.Method = http.MethodPost
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			},
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "a wrong Sec-WebSocket-Version is answered 400 and logged",
			mangle:     func(r *http.Request) { r.Header.Set("Sec-WebSocket-Version", "8") },
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "a missing Sec-WebSocket-Key is answered 400 and logged",
			mangle:     func(r *http.Request) { r.Header.Del("Sec-WebSocket-Key") },
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "a DUPLICATED Sec-WebSocket-Key is answered 400 and logged",
			mangle:     func(r *http.Request) { r.Header.Add("Sec-WebSocket-Key", key) },
			wantStatus: http.StatusBadRequest,
		},
		{
			// The predicate counted this header; Accept decodes it. This 400 was
			// silently suppressed before.
			name:       "a malformed Sec-WebSocket-Key VALUE is answered 400 and logged",
			mangle:     func(r *http.Request) { r.Header.Set("Sec-WebSocket-Key", "not-base64-16-bytes") },
			wantStatus: http.StatusBadRequest,
		},
		{
			// The engine's own origin policy, which the predicate deliberately
			// did not model — so this 403 was suppressed too.
			name:       "a cross-origin upgrade is answered 403 and logged",
			mangle:     func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
			wantStatus: http.StatusForbidden,
		},
	}
	for i, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			req := newWSUpgradeRequest(t, srv.URL, string(id), srv.URL)
			tc.mangle(req)
			refused, doErr := srv.Client().Do(req)
			if doErr != nil {
				t.Fatalf("/ws request: %v", doErr)
			}
			defer refused.Body.Close()
			if refused.StatusCode != tc.wantStatus {
				t.Errorf("status = %d, want %d (the refusal shape this case pins is not the one the engine produced)", refused.StatusCode, tc.wantStatus)
			}
			line := awaitAccessLines(t, rec, terminal.WSPath, i+1)[i]
			if got := line["status"]; got != strconv.Itoa(tc.wantStatus) {
				t.Errorf("access line status = %s, want %d; a refusal must be logged with its REAL status (line: %v)", got, tc.wantStatus, line)
			}
		})
	}

	lines := accessLinesFor(rec, terminal.WSPath)
	if len(lines) != len(refusals) {
		t.Errorf("got %d /ws access lines for %d refusals plus one completed upgrade, want %d; an extra line means the admitted stream was logged (a bogus status with a session-length duration), a missing one means a refusal was swallowed (lines: %v)",
			len(lines), len(refusals), len(refusals), lines)
	}
	for _, line := range lines {
		if line["status"] == strconv.Itoa(http.StatusSwitchingProtocols) {
			t.Errorf("access log carries a 101 line (%v); a completed upgrade must leave no record", line)
		}
	}
}

// TestAccessLogKeepsStreamPathRefusals pins the half of the stream skip that the
// SSE path skip could quietly break. The skip rules are evaluated BEFORE the
// chain runs, so a BARE path skip (httpserver.WithSkipPaths) on the SSE route would
// also swallow the 403 hostPolicy.Middleware writes — WriteError logs nothing
// itself and the engine handler never runs — leaving a wrong-Host or DNS-rebound
// attempt on this unauthenticated PTY with no record anywhere (CWE-778). That is
// why the SSE skip is a predicate carrying a hostPolicy.Allows conjunct, and
// this test is the only thing standing between that conjunct and a simplifying
// edit.
//
// The /ws leg needs no conjunct and is asserted for the same reason from the
// other side: WithSkipUpgrades cannot suppress a 403, because a rejected request
// never switched protocols.
//
// Serial: capture.Default mutates the process-global default logger.
func TestAccessLogKeepsStreamPathRefusals(t *testing.T) {
	rec := capture.Default(t)
	t.Setenv("ALLOWED_HOSTS", "webterm.example.com")

	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	mux.HandleFunc("GET "+terminal.WSPath, ok)
	mux.HandleFunc("GET "+terminal.SessionEventsPath, ok)
	h := buildHandler(mux, nil, "default-src 'self'", allowedHosts())

	upgradeShaped := func(r *http.Request) {
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "keep-alive, Upgrade")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", "AAAAAAAAAAAAAAAAAAAAAA==")
	}

	for _, tc := range []struct {
		name, url string
		// method is the request method; empty means GET. Only the cross-origin
		// case needs an UNSAFE method, because that is the only shape
		// crossOrigin checks.
		method   string
		decorate func(*http.Request)
		// wantPath is the path the LINE must carry, which is not always the
		// requested one: /api/sessions/events sits under the token-bearing
		// subtree, so WithTemplatePathsUnder records the matched template or the
		// "(unmatched)" marker for a request the mux never routed — a rejected
		// Host is exactly that.
		wantPath string
	}{
		{
			name:     "a rebound Host on the ws upgrade keeps its 403 line",
			url:      "http://attacker.evil:9848" + terminal.WSPath,
			decorate: upgradeShaped, wantPath: terminal.WSPath,
		},
		{
			name:     "a rebound Host on the SSE stream keeps its 403 line",
			url:      "http://attacker.evil:9848" + terminal.SessionEventsPath,
			decorate: func(*http.Request) {},
			wantPath: terminal.SessionsSubtreePath + "(unmatched)",
		},
		{
			// The sibling refusal shape on the same path, one gate further in:
			// crossOrigin sits INSIDE the stream skip, so a skip keyed
			// on the path alone would delete this 403's only record. The GET
			// conjunct in the predicate is what keeps it.
			name:   "a cross-origin non-GET on the SSE stream keeps its 403 line",
			url:    "http://webterm.example.com:9848" + terminal.SessionEventsPath,
			method: http.MethodPost,
			decorate: func(r *http.Request) {
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			},
			wantPath: terminal.SessionsSubtreePath + "(unmatched)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(accessLinesFor(rec, ""))
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			req := httptest.NewRequest(method, tc.url, http.NoBody)
			tc.decorate(req)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if w.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (the host gate must reject this request, or the logging assertion below means nothing)", w.Code)
			}
			lines := accessLinesFor(rec, "")
			if len(lines) != before+1 {
				t.Fatalf("got %d access lines, want %d; a host-policy refusal on a stream path must stay logged (lines: %v)", len(lines), before+1, lines)
			}
			line := lines[len(lines)-1]
			if got := line["status"]; got != strconv.Itoa(http.StatusForbidden) {
				t.Errorf("access line status = %s, want 403 (line: %v)", got, line)
			}
			if got := line["path"]; got != tc.wantPath {
				t.Errorf("access line path = %s, want %s (line: %v)", got, tc.wantPath, line)
			}
		})
	}

	// The other half of the conjunct: with an ALLOWED Host the SSE stream is
	// skipped, which is the behavior the path skip exists to preserve. Without
	// it the status stream would emit one misleading line per connection, with a
	// session-length duration and a status decided at close.
	t.Run("an allowed Host on the SSE stream emits no line", func(t *testing.T) {
		before := len(accessLinesFor(rec, ""))
		req := httptest.NewRequest(http.MethodGet,
			"http://webterm.example.com:9848"+terminal.SessionEventsPath, http.NoBody)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (an allowed Host must reach the stream route)", w.Code)
		}
		if got := accessLinesFor(rec, ""); len(got) != before {
			t.Errorf("got %d access lines, want %d; the status stream must stay skipped (SSE never switches protocols, so WithSkipUpgrades cannot cover it — it needs the path skip) (lines: %v)", len(got), before, got[before:])
		}
	})
}

// TestWSAttachLogIsWiredIntoTheChain pins where buildHandler mounts the engine's
// attach line, the part the engine cannot own: outside the host gate, so a rebound
// Host presenting a session id is still recorded (CWE-778); inside Logging, so the
// line carries the request id the refusal does; and with the TRUSTED_PROXIES
// resolver, so client_ip is the forwarded client, not the proxy. The line's fields
// are the engine's contract, tested there. Serial: capture.Default mutates the
// process-global default logger.
func TestWSAttachLogIsWiredIntoTheChain(t *testing.T) {
	// The engine's message, spelled out: operators' log queries key on it.
	const attachMsg = "terminal attach attempt"
	records := capture.Default(t)
	t.Setenv("ALLOWED_HOSTS", "webterm.example.com")

	proxies := []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")} // httptest.NewRequest's RemoteAddr
	h := buildHandler(http.NewServeMux(), proxies, "default-src 'self'", allowedHosts())

	req := httptest.NewRequest(http.MethodGet,
		"http://attacker.evil:9848"+terminal.WSPath+"?session=0123456789abcdef0123456789abcdef", http.NoBody)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("X-Forwarded-For", "203.0.113.5")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("GET %s with a rebound Host = %d, want the host gate's 403", terminal.WSPath, w.Code)
	}
	if got := records.CountLevel(slog.LevelInfo, attachMsg); got != 1 {
		t.Fatalf("%q Info count = %d, want 1; the attach line must sit OUTSIDE the host gate; log = %q",
			attachMsg, got, records.Messages())
	}
	if got, ok := records.AttrValue(attachMsg, "client_ip"); !ok || got != "203.0.113.5" {
		t.Errorf("attach line client_ip = %q (present=%v), want the forwarded 203.0.113.5 the trusted proxy vouches for", got, ok)
	}
	want := w.Header().Get(httpserver.HeaderRequestID)
	if got, ok := records.AttrValue(attachMsg, "request_id"); !ok || want == "" || got != want {
		t.Errorf("attach line request_id = %q (present=%v), want the refusal's %s %q; the line must sit inside Logging",
			got, ok, httpserver.HeaderRequestID, want)
	}
}

// TestAwaitBootConvergence_cancellationIsNotAToolFailure pins the JobCancelled
// arm for a stop (Engine.Shutdown cancels the queued and running jobs): the
// verdict is recorded exactly once, so the session gate lifts, and the record is
// Info, not the broken-install Warn every deploy would raise.
// Serial: capture.Default mutates the process-global default logger.
func TestAwaitBootConvergence_cancellationIsNotAToolFailure(t *testing.T) {
	records := capture.Default(t)
	dir := t.TempDir()
	// A manual-source install that blocks, so the enqueued job is still queued
	// or running when Shutdown cancels it: the branch is reached deterministically
	// instead of racing the reconcile to completion.
	manifest := `{"version":2,"tools":{"sleepytool":{"source":"manual","version":"1.0.0",` +
		`"probe":"sleepytool","install":"sleep 300"}}}`
	if err := os.WriteFile(filepath.Join(dir, "tools.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	eng, err := toolbelt.New(&toolbelt.Config{
		ConfigDir:   dir,
		ToolsDir:    filepath.Join(dir, "tools"),
		CatalogPath: filepath.Join(dir, "absent-catalog.json"),
	})
	if err != nil {
		t.Fatalf("toolbelt.New: %v", err)
	}
	job, _, rerr := eng.Reconcile(toolbelt.ReconcileMissing)
	if rerr != nil || job == nil {
		t.Fatalf("Reconcile = %v, %v; want an enqueued job for Shutdown to cancel", job, rerr)
	}
	stopEngine(t, eng)() // the SIGTERM shape: Engine.Shutdown cancels the active job

	var verdicts []string
	awaitBootConvergence(t.Context(), eng, job.ID, func(v string) { verdicts = append(verdicts, v) }, filepath.Join(dir, "tools.json"))

	if !slices.Equal(verdicts, []string{toolsStateDegraded}) {
		t.Fatalf("verdicts = %v, want exactly one %q; the syncing gate must lift on a cancelled boot pass too",
			verdicts, toolsStateDegraded)
	}
	if got := records.CountLevel(slog.LevelInfo, "boot convergence cancelled"); got != 1 {
		t.Errorf("log = %q, want exactly one cancellation Info (got %d)", records.Messages(), got)
	}
	if got := records.CountLevel(slog.LevelWarn, "boot reconcile finished degraded"); got != 0 {
		t.Errorf("log = %q; a shutdown cancellation must not be reported as a tool failure -- that Warn is the false broken-install alert on every deploy (got %d)",
			records.Messages(), got)
	}
}

// TestAwaitBootConvergence_anOperatorCancelSkipsTheTail covers a cancelled boot job
// while the engine still accepts work, where a tail that ran would be seen.
// Serial: capture.Default mutates the process-global default logger.
func TestAwaitBootConvergence_anOperatorCancelSkipsTheTail(t *testing.T) {
	records := capture.Default(t)
	dir := t.TempDir()
	manifest := `{"version":2,"tools":{"sleepytool":{"source":"manual","version":"1.0.0",` +
		`"probe":"sleepytool","install":"sleep 300"}}}`
	if err := os.WriteFile(filepath.Join(dir, "tools.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	var seen struct {
		sync.Mutex
		kinds []string
	}
	eng, err := toolbelt.New(&toolbelt.Config{
		ConfigDir:   dir,
		ToolsDir:    filepath.Join(dir, "tools"),
		CatalogPath: filepath.Join(dir, "absent-catalog.json"),
		OnJobChanged: func(j *toolbelt.Job) {
			seen.Lock()
			defer seen.Unlock()
			seen.kinds = append(seen.kinds, j.Kind)
		},
	})
	if err != nil {
		t.Fatalf("toolbelt.New: %v", err)
	}
	t.Cleanup(stopEngine(t, eng))
	job, _, rerr := eng.Reconcile(toolbelt.ReconcileMissing)
	if rerr != nil || job == nil {
		t.Fatalf("Reconcile = %v, %v; want an enqueued job to cancel", job, rerr)
	}
	if !eng.CancelJob(job.ID) {
		t.Fatalf("CancelJob(%q) = false; want the queued or running boot job cancelled", job.ID)
	}

	var verdicts []string
	awaitBootConvergence(t.Context(), eng, job.ID, func(v string) { verdicts = append(verdicts, v) }, filepath.Join(dir, "tools.json"))

	if !slices.Equal(verdicts, []string{toolsStateDegraded}) {
		t.Fatalf("verdicts = %v, want exactly one %q", verdicts, toolsStateDegraded)
	}
	if got := records.CountLevel(slog.LevelInfo, "boot convergence cancelled"); got != 1 {
		t.Errorf("log = %q, want exactly one cancellation Info (got %d)", records.Messages(), got)
	}
	// sleepytool is no language server, so a tail that ran would log the nudge.
	if got := records.CountLevel(slog.LevelWarn, "no language servers enabled"); got != 0 {
		t.Errorf("log = %q; the language-server check ran after a cancelled boot pass (got %d)", records.Messages(), got)
	}
	// Shutdown returns once every job change queued so far reached the
	// callback, so the kinds then name every job the tail enqueued.
	stopEngine(t, eng)()
	seen.Lock()
	defer seen.Unlock()
	if slices.Contains(seen.kinds, toolbelt.JobKindUpdate) {
		t.Errorf("an update job followed the cancelled boot pass (job kinds %v)", seen.kinds)
	}
}

// TestAwaitBootConvergence_aStopDuringTheTailIsQuiet: a stop that lands after the
// boot pass converged is the process ending, not a fault of the tail's steps.
// Serial: capture.Default mutates the process-global default logger.
func TestAwaitBootConvergence_aStopDuringTheTailIsQuiet(t *testing.T) {
	records := capture.Default(t)
	dir := t.TempDir()
	// A disabled template: the reconcile has nothing to install and converges.
	manifest := `{"version":2,"tools":{"sleepytool":{"source":"manual","version":"1.0.0",` +
		`"probe":"sleepytool","install":"sleep 300","disabled":true}}}`
	if err := os.WriteFile(filepath.Join(dir, "tools.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	eng, err := toolbelt.New(&toolbelt.Config{
		ConfigDir:   dir,
		ToolsDir:    filepath.Join(dir, "tools"),
		CatalogPath: filepath.Join(dir, "absent-catalog.json"),
	})
	if err != nil {
		t.Fatalf("toolbelt.New: %v", err)
	}
	t.Cleanup(stopEngine(t, eng))
	job, enqueued, rerr := eng.Reconcile(toolbelt.ReconcileMissing)
	if rerr != nil || !enqueued {
		t.Fatalf("Reconcile = %v, %v, %v; want an enqueued job", job, enqueued, rerr)
	}
	if final, werr := eng.Wait(t.Context(), job.ID); werr != nil || final.State != toolbelt.JobDone {
		t.Fatalf("Wait = %v, %v; want the boot job done before the stop", final, werr)
	}
	stopEngine(t, eng)()

	var verdicts []string
	awaitBootConvergence(t.Context(), eng, job.ID, func(v string) { verdicts = append(verdicts, v) }, filepath.Join(dir, "tools.json"))

	if !slices.Equal(verdicts, []string{toolsStateOK}) {
		t.Fatalf("verdicts = %v, want exactly one %q", verdicts, toolsStateOK)
	}
	for _, msg := range []string{"update pass not enqueued", "inventory read failed", "no language servers enabled"} {
		if got := records.CountLevel(slog.LevelWarn, msg); got != 0 {
			t.Errorf("log = %q; a stop during the tail is not a fault, but %q fired %d time(s)", records.Messages(), msg, got)
		}
	}
}

// TestAwaitBootConvergence_shutdownAbandonsWithoutTheTail covers a cancelled
// Wait while the engine still accepts work: the server's pre-drain hook cancels
// the context before tools.close() runs, so a tail Update would be enqueued on a
// draining process. The Wait must record Info (never the broken-install Warn),
// lift the gate as degraded, and return before the tail.
// Serial: capture.Default mutates the process-global default logger.
func TestAwaitBootConvergence_shutdownAbandonsWithoutTheTail(t *testing.T) {
	records := capture.Default(t)
	dir := t.TempDir()
	manifest := `{"version":2,"tools":{"sleepytool":{"source":"manual","version":"1.0.0",` +
		`"probe":"sleepytool","install":"sleep 300"}}}`
	if err := os.WriteFile(filepath.Join(dir, "tools.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	var seen struct {
		sync.Mutex
		kinds []string
	}
	eng, err := toolbelt.New(&toolbelt.Config{
		ConfigDir:   dir,
		ToolsDir:    filepath.Join(dir, "tools"),
		CatalogPath: filepath.Join(dir, "absent-catalog.json"),
		OnJobChanged: func(j *toolbelt.Job) {
			seen.Lock()
			defer seen.Unlock()
			seen.kinds = append(seen.kinds, j.Kind)
		},
	})
	if err != nil {
		t.Fatalf("toolbelt.New: %v", err)
	}
	t.Cleanup(stopEngine(t, eng))
	job, _, rerr := eng.Reconcile(toolbelt.ReconcileMissing)
	if rerr != nil || job == nil {
		t.Fatalf("Reconcile = %v, %v; want an enqueued job still running when the ctx is cancelled", job, rerr)
	}

	// Cancel the shutdown context with the engine still open: the pre-drain
	// window, not the post-Shutdown one.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var verdicts []string
	awaitBootConvergence(ctx, eng, job.ID, func(v string) { verdicts = append(verdicts, v) }, filepath.Join(dir, "tools.json"))

	if !slices.Equal(verdicts, []string{toolsStateDegraded}) {
		t.Fatalf("verdicts = %v, want exactly one %q; the syncing gate must lift at shutdown too", verdicts, toolsStateDegraded)
	}
	if got := records.CountLevel(slog.LevelInfo, "boot convergence abandoned at shutdown"); got != 1 {
		t.Errorf("log = %q, want exactly one shutdown Info (got %d)", records.Messages(), got)
	}
	if got := records.CountLevel(slog.LevelWarn, "boot reconcile wait failed"); got != 0 {
		t.Errorf("log = %q; a shutdown cancellation must not be reported as a wait failure -- that Warn is the false broken-install alert on every deploy (got %d)",
			records.Messages(), got)
	}
	if got := records.CountLevel(slog.LevelWarn, "no language servers enabled"); got != 0 {
		t.Errorf("log = %q; the post-convergence tail must be skipped at shutdown, but the language-server check ran (got %d)",
			records.Messages(), got)
	}
	// The engine is still open, so the tail's Update enqueue would succeed
	// silently. Shutdown returns once every job change queued so far reached
	// the callback, so the kinds then name every job the tail enqueued.
	stopEngine(t, eng)()
	seen.Lock()
	defer seen.Unlock()
	if slices.Contains(seen.kinds, toolbelt.JobKindUpdate) {
		t.Errorf("the tail enqueued an update job at shutdown (job kinds %v); it would land on a draining process", seen.kinds)
	}
}

// TestStartTools_logsTheGatedWindowOpening pins the one record that marks the
// gated window OPENING. The terminal boot-convergence records (converged /
// degraded / cancelled) are all asserted elsewhere, but they only say when the
// gate lifted: without this Info line an operator staring at 503 "tools
// installing" answers has nothing saying the gate is closed, since when, or
// which toolbelt job to correlate with the engine's own job-timeout and
// job-failed warnings. The job attribute is what makes that correlation
// possible, so it is asserted as well as the message.
//
// Serial: capture.Default mutates the process-global default logger.
func TestStartTools_logsTheGatedWindowOpening(t *testing.T) {
	const msg = "tools: boot convergence started"
	records := capture.Default(t)
	dir := t.TempDir()

	rt := startTools(t.Context(), &baseTools{configDir: dir, catalogPath: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.close)

	if got := records.CountLevel(slog.LevelInfo, msg); got != 1 {
		t.Fatalf("log = %q, want exactly one %q Info (got %d); without it a 503 \"tools installing\" answer has no record of when the gate closed",
			records.Messages(), msg, got)
	}
	if got, ok := records.AttrValue(msg, "job"); !ok || got == "" {
		t.Errorf("gated-window record job = %q (present=%v), want the toolbelt job id the engine's own job warnings carry", got, ok)
	}

	deadline := time.Now().Add(10 * time.Second)
	for rt.syncing() {
		if time.Now().After(deadline) {
			t.Fatal("boot convergence gate never lifted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The convergence goroutine logs the language-server nudge after lifting the gate.
	// Wait for it, or that record lands in a later test's log capture.
	for records.CountLevel(slog.LevelWarn, "no language servers enabled") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the post-convergence language-server nudge never logged")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestWarnIfToolsBinUnreachable pins the PATH-reachability nudge added for h-f1:
// its CONDITION (both arms) and its level. Nothing else asserts it, so the check
// could invert, go silent, or move to Error with the suite green -- and it fires on
// every bare `go run`, which is a supported shape, so its wording has to name an
// action that shape's reader can take.
//
// Serial: capture.Default mutates the process-global default logger, and t.Setenv
// forbids t.Parallel.
func TestWarnIfToolsBinUnreachable(t *testing.T) {
	const warnMsg = "the tools tree is not on PATH: every tool the manifest installs will be invisible to kiro-cli and to terminal sessions, even though /healthz will report tools=ok"

	t.Run("tools bin on PATH stays silent", func(t *testing.T) {
		toolsDir := t.TempDir()
		// A second, unrelated entry alongside it: the check must scan the whole
		// list, not just the first entry.
		t.Setenv("PATH", "/usr/bin"+string(os.PathListSeparator)+filepath.Join(toolsDir, "bin"))
		records := capture.Default(t)
		warnIfToolsBinUnreachable(toolsDir)
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 0 {
			t.Errorf("log = %q; a tools bin that IS on PATH must not warn (got %d)", records.Messages(), got)
		}
	})

	t.Run("tools bin absent from PATH warns once, and names the directory", func(t *testing.T) {
		toolsDir := t.TempDir()
		t.Setenv("PATH", "/usr/bin")
		records := capture.Default(t)
		warnIfToolsBinUnreachable(toolsDir)
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 1 {
			t.Errorf("log = %q, want exactly one %q Warn (got %d)", records.Messages(), warnMsg, got)
		}
		// The directory is the actionable half: a hint telling the reader to add a
		// path must say WHICH path, and the tools_bin attr is where it appears.
		want := filepath.Join(toolsDir, "bin")
		named := false
		for _, r := range records.Records() {
			r.Attrs(func(a slog.Attr) bool {
				if strings.Contains(a.Value.String(), want) {
					named = true
				}
				return true
			})
		}
		if !named {
			t.Errorf("log = %q carries no attr naming the unreachable bin dir %q; the nudge asks the reader to add a directory to PATH, so it must say which", records.Messages(), want)
		}
	})
}

// The whole-tree convergence signal is a SECOND question from the tools field,
// and these tests pin the distinction that motivated adding it: the field
// answers "did the last job succeed", the count answers "is the tree
// converged", and a partial repair makes them disagree on purpose.

func TestCountMissingFromInventory(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tools []toolbelt.ToolInfo
		want  int
	}{
		"no entries": {want: 0},
		"all installed": {
			tools: []toolbelt.ToolInfo{{Name: "gh", Installed: true}, {Name: "jq", Installed: true}},
			want:  0,
		},
		"one enabled entry missing": {
			tools: []toolbelt.ToolInfo{{Name: "gh", Installed: true}, {Name: "jq"}},
			want:  1,
		},
		// A disabled entry is a TEMPLATE: recorded intent that is deliberately
		// not installed. Counting one would make a freshly seeded volume report
		// its seeded templates as missing forever.
		"disabled entries are not outstanding": {
			tools: []toolbelt.ToolInfo{{Name: "gopls", Disabled: true}, {Name: "pyright", Disabled: true}},
			want:  0,
		},
		"disabled and installed is still not outstanding": {
			tools: []toolbelt.ToolInfo{{Name: "gopls", Disabled: true, Installed: true}},
			want:  0,
		},
		// Not on PATH yet is exactly what the number is about, so an in-flight
		// install counts rather than being excused.
		"an installing entry still counts": {
			tools: []toolbelt.ToolInfo{{Name: "jq", Installing: true}},
			want:  1,
		},
		"mixed tree": {
			tools: []toolbelt.ToolInfo{
				{Name: "gh", Installed: true},
				{Name: "jq"},
				{Name: "rust-analyzer", Disabled: true},
				{Name: "pyright", Installing: true},
			},
			want: 2,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := countMissingFromInventory(tc.tools); got != tc.want {
				t.Errorf("countMissingFromInventory() = %d, want %d", got, tc.want)
			}
		})
	}
}

// "Not counted yet" is a third state a bare integer cannot carry, and conflating
// it with zero would publish convergence for a tree nobody has looked at.
func TestToolsStatus_missingCountIsUnknownBeforeTheFirstRecount(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	if n, ok := s.missingCount(); ok {
		t.Errorf("missingCount() = (%d, true) before any recount, want ok=false", n)
	}
	s.missing.Store(0)
	if n, ok := s.missingCount(); !ok || n != 0 {
		t.Errorf("missingCount() = (%d, %v) after a zero recount, want (0, true)", n, ok)
	}
}

func TestToolsStatus_watchConvergenceRecountsOnPoke(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	counts := make(chan int, 8)
	next := 3
	go s.watchConvergence(t.Context(), func() (int, error) {
		n := next
		next--
		counts <- n
		return n, nil
	})

	// The watcher counts once at startup, without being asked: the question has
	// an answer before the first job transition arrives.
	select {
	case <-counts:
	case <-time.After(5 * time.Second):
		t.Fatal("watchConvergence never took an initial count")
	}
	waitForMissing(t, s, 3)

	s.requestRecount()
	waitForMissing(t, s, 2)
}

// A failed count must return the field to UNKNOWN rather than freeze the last
// answer: tools_missing is absent when the count is not known, so a stale number
// would assert a convergence the engine can no longer confirm.
func TestToolsStatus_watchConvergenceReturnsToUnknownOnAFailedRecount(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	var fail atomic.Bool
	// Unbuffered: each FAILING recount blocks inside the fake counter until the
	// test acknowledges it, and that ordering is what replaces the sleep this
	// test used to carry. A sleep cannot do this job: under load the watcher may
	// not process the poke in time, and the assertion then reads the
	// pre-failure (7, true) state and fails spuriously.
	entered := make(chan struct{})
	go s.watchConvergence(t.Context(), func() (int, error) {
		if fail.Load() {
			entered <- struct{}{}
			return 99, errors.New("inventory unavailable")
		}
		return 7, nil
	})
	waitForMissing(t, s, 7)

	// watchConvergence is ONE sequential goroutine, so observing it enter the
	// SECOND failing recount proves it already finished the first — including
	// the unknown store this test is about, which happens after count() returns.
	awaitFailingRecount := func() {
		t.Helper()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the convergence watcher never ran the failing recount, so the unknown branch was never exercised")
		}
	}
	fail.Store(true)
	s.requestRecount()
	awaitFailingRecount()
	s.requestRecount()
	awaitFailingRecount()
	if n, ok := s.missingCount(); ok {
		t.Errorf("missingCount() = (%d, %v) after a failed recount, want unknown (0, false)", n, ok)
	}
}

// TestToolsStatus_watchConvergenceKeepsTheCountAtAStop: a recount refused because
// the engine is stopping says nothing about the tree.
func TestToolsStatus_watchConvergenceKeepsTheCountAtAStop(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	var stopping atomic.Bool
	entered := make(chan struct{})
	go s.watchConvergence(t.Context(), func() (int, error) {
		if stopping.Load() {
			entered <- struct{}{}
			return 0, fmt.Errorf("inventory: %w", toolbelt.ErrShuttingDown)
		}
		return 7, nil
	})
	waitForMissing(t, s, 7)
	stopping.Store(true)
	// The watcher is one goroutine, so entering the second refused recount
	// proves the first one returned.
	for range 2 {
		s.requestRecount()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the convergence watcher never ran the refused recount")
		}
	}
	if n, ok := s.missingCount(); !ok || n != 7 {
		t.Errorf("missingCount() = (%d, %v) after a recount refused at a stop, want the last count (7, true)", n, ok)
	}
}

// requestRecount is called from OnJobChanged, and the engine delivers no later
// job change, nor returns from the call delivering this one, until the callback
// returns. So it must never block, even with no watcher draining its channel.
func TestToolsStatus_requestRecountNeverBlocks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newToolsStatus() // no watcher: nothing drains the one-slot channel
		var returned atomic.Int32
		go func() {
			for range 2 {
				s.requestRecount()
				returned.Add(1)
			}
		}()
		synctest.Wait()
		if got := returned.Load(); got != 2 {
			<-s.poke // let the blocked send finish so the bubble can end
			t.Fatalf("requestRecount blocked with no watcher draining (%d of 2 calls returned); inside OnJobChanged that stalls every later job change", got)
		}
	})
}

// The count is a fact about the tree, not a verdict about this boot, so it is
// requested even before the boot verdict is recorded — unlike the tools field,
// whose live half stays disarmed until then.
func TestToolsStatus_observeJobRequestsARecountBeforeBootWithoutChangingTheField(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	s.observeJob(jobEvent(toolbelt.JobKindInstall, toolbelt.JobDone))

	if got := s.get(); got != toolsStateSyncing {
		t.Errorf("tools field = %q after a pre-verdict job, want %q (the live half must stay disarmed)", got, toolsStateSyncing)
	}
	select {
	case <-s.poke:
	default:
		t.Error("no recount was requested for a settled pre-verdict job; the count would stay unknown until the next transition")
	}
}

// An excluded job kind must not move the tools FIELD — the kind policy is the
// state verdict's alone. It must still provoke a recount: the count is a fact
// about the tree, and a disable, an uninstall or a half-finished update all
// change which enabled entries are installed without meaning the boot failed.
func TestToolsStatus_observeJobIgnoresUncountedKindsForTheVerdictOnly(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	s.recordBoot(toolsStateOK)
	drainPoke(s)

	s.observeJob(jobEvent(toolbelt.JobKindCatalogRefresh, toolbelt.JobFailed))
	if got := s.get(); got != toolsStateOK {
		t.Errorf("tools field = %q after an uncounted job, want %q", got, toolsStateOK)
	}
	select {
	case <-s.poke:
	default:
		t.Error("an uncounted but settled job did not request a convergence recount; the published count would assert a convergence the engine has not confirmed")
	}
}

// A CANCELLED job is settled: toolbelt cancels RUNNING jobs, so one that already
// changed the tree must provoke a recount even though cancellation is not a fault
// and so must not move the verdict field.
func TestToolsStatus_observeJobRecountsOnCancellation(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	s.recordBoot(toolsStateOK)
	drainPoke(s)

	s.observeJob(jobEvent(toolbelt.JobKindInstall, toolbelt.JobCancelled))
	if got := s.get(); got != toolsStateOK {
		t.Errorf("tools field = %q after a cancelled job, want %q (cancellation is not a fault)", got, toolsStateOK)
	}
	select {
	case <-s.poke:
	default:
		t.Error("a cancelled job did not request a convergence recount; a job cancelled after it changed the tree would leave the published count asserting the pre-job state")
	}
}

// recordBoot recounts because the boot pass is the largest single change to the
// tree; waiting for the next job transition would leave the count unknown on
// every healthy boot, which is most of them.
func TestToolsStatus_recordBootRequestsARecount(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	drainPoke(s)
	s.recordBoot(toolsStateOK)
	select {
	case <-s.poke:
	default:
		t.Error("recordBoot did not request a convergence recount")
	}
}

func waitForMissing(t *testing.T, s *toolsStatus, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if n, ok := s.missingCount(); ok && n == want {
			return
		}
		if time.Now().After(deadline) {
			n, ok := s.missingCount()
			t.Fatalf("missingCount() = (%d, %v), want (%d, true)", n, ok, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func drainPoke(s *toolsStatus) {
	select {
	case <-s.poke:
	default:
	}
}

// The stage field is the discriminator that replaced five named ERROR messages.
// Consolidating them into one exit-site line removed the only thing a log query
// or alert rule could key on, and three of the five names do not even survive as
// substrings of the wrapped error. These tests pin the replacement: a stable
// VALUE per startup stage, always present.

func TestStageOf(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"nil error":                  {err: nil, want: stageUnknown},
		"unattributed error":         {err: errors.New("boom"), want: stageUnknown},
		"attributed":                 {err: atStage(stageListen, errors.New("boom")), want: stageListen},
		"attributed then re-wrapped": {err: fmt.Errorf("outer: %w", atStage(stageServe, errors.New("boom"))), want: stageServe},
		// The outermost attribution wins, which is what lets a caller re-attribute
		// a failure it has reinterpreted.
		"doubly attributed": {err: atStage(stageStatic, atStage(stageListen, errors.New("boom"))), want: stageStatic},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := stageOf(tc.err); got != tc.want {
				t.Errorf("stageOf() = %q, want %q", got, tc.want)
			}
		})
	}
}

// Attribution must not change what the operator reads: the wrapped text IS the
// hint, and a stage wrapper that prefixed or reworded it would defeat the
// consolidation it exists to make queryable.
func TestAtStagePreservesTheMessageAndTheChain(t *testing.T) {
	t.Parallel()
	inner := errors.New("mount target is a file")
	wrapped := fmt.Errorf("work directory /workspace is not a directory: %w", inner)
	got := atStage(stageWorkDir, wrapped)

	if got.Error() != wrapped.Error() {
		t.Errorf("Error() = %q, want the wrapped text unchanged %q", got.Error(), wrapped.Error())
	}
	if !errors.Is(got, inner) {
		t.Error("attribution broke the error chain; errors.Is no longer reaches the cause")
	}
}

// Every startup failure path must be attributed, or the field it exists for
// reports unknown exactly when an operator needs it. checkWorkDir is the one
// path a test can drive end to end without binding a port or embedding a broken
// static tree.
func TestCheckWorkDirAttributesItsStage(t *testing.T) {
	t.Parallel()
	t.Run("missing directory", func(t *testing.T) {
		t.Parallel()
		err := checkWorkDir(filepath.Join(t.TempDir(), "absent"))
		if err == nil {
			t.Fatal("checkWorkDir accepted an absent directory")
		}
		if got := stageOf(err); got != stageWorkDir {
			t.Errorf("stage = %q, want %q", got, stageWorkDir)
		}
	})
	t.Run("path is a file", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "not-a-dir")
		if werr := os.WriteFile(file, []byte("x"), 0o600); werr != nil {
			t.Fatalf("write fixture: %v", werr)
		}
		err := checkWorkDir(file)
		if err == nil {
			t.Fatal("checkWorkDir accepted a plain file")
		}
		if got := stageOf(err); got != stageWorkDir {
			t.Errorf("stage = %q, want %q", got, stageWorkDir)
		}
	})
}

// The stage values are the log surface, so they are pinned as literals here:
// renaming one is a breaking change to an operator's query and must fail a test
// rather than pass silently.
func TestStageValuesAreStable(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		stageWorkDir: "work_dir",
		stageStatic:  "static",
		stageListen:  "listen",
		stageServe:   "serve",
		stageUnknown: "unknown",
	} {
		if got != want {
			t.Errorf("stage value = %q, want %q (an operator's log query keys on this literal)", got, want)
		}
	}
}

// TestParseCatalogRefreshOutcomes pins what each TOOL_CATALOG_REFRESH value
// gives, so an operator's setting keeps meaning what it meant across a change of
// parser.
func TestParseCatalogRefreshOutcomes(t *testing.T) {
	const def = toolbelt.DefaultCatalogRefresh
	for raw, want := range map[string]time.Duration{
		"": def, " ": def,
		"off": 0, "OFF": 0, "disabled": 0, "Disabled": 0, "off ": 0, " disabled ": 0,
		"0": 0, "0s": 0, "-0": 0, "-0s": 0,
		"24h": 24 * time.Hour, "90m": 90 * time.Minute, "1h30m": 90 * time.Minute,
		// Go duration units are case-sensitive.
		"24H": def, "1H30M": def,
		"-5m": def, "5": def, "5min": def, "abc": def, "24 h": def, "1e3s": def,
		"0x10s": def, "9999999h": def,
		"+24h": 24 * time.Hour, ".5h": time.Hour, "1.5h": 90 * time.Minute,
		// Clamped to [MinCatalogRefresh, MaxCatalogRefresh].
		"30m": time.Hour, "1ns": time.Hour, "721h": 720 * time.Hour,
		// Not words that turn the schedule off.
		"none": def, "false": def, "never": def,
		// Only ASCII letters fold, so U+0130 cannot turn "dİsabled" into "disabled".
		"d\u0130sabled": def,
	} {
		t.Run("value="+raw, func(t *testing.T) {
			if got := parseCatalogRefresh(raw); got != want {
				t.Errorf("parseCatalogRefresh(%q) = %v, want %v", raw, got, want)
			}
		})
	}
}

// The protection itself: whatever the operator set must never reach the log.
// Mutates the process-global default logger, so no t.Parallel.
func TestParseCatalogRefreshNeverLogsTheValue(t *testing.T) {
	// Values chosen to look like a misrouted credential rather than a duration,
	// which is the case the by-name-only warning exists for: a compose expansion
	// mistake putting ${SOME_TOKEN} on this key.
	for _, secret := range []string{
		"hunter2-not-a-duration",
		"ghp_0123456789abcdefghijklmnopqrstuvwxyz",
		"postgres://user:pa55w0rd@db:5432/app",
	} {
		t.Run(secret[:8], func(t *testing.T) {
			records := capture.Default(t)
			if got := parseCatalogRefresh(secret); got == 0 {
				t.Fatalf("parseCatalogRefresh(%q) = 0; an unusable value must fall back to a positive cadence", secret)
			}
			for _, r := range records.Records() {
				if strings.Contains(r.Message, secret) {
					t.Errorf("the rejected value reached a log MESSAGE: %q", r.Message)
				}
				r.Attrs(func(a slog.Attr) bool {
					if strings.Contains(a.Value.String(), secret) {
						t.Errorf("the rejected value reached log attr %q = %q", a.Key, a.Value)
					}
					return true
				})
			}
		})
	}
}

// The by-name-only warning must still FIRE, or the redaction has been achieved by
// saying nothing at all — which would leave an operator with a silently ignored
// setting.
func TestParseCatalogRefreshStillWarnsByName(t *testing.T) {
	records := capture.Default(t)
	parseCatalogRefresh("definitely-not-a-duration")

	for _, r := range records.Records() {
		if strings.Contains(r.Message, catalogRefreshKey) {
			return
		}
		found := false
		r.Attrs(func(a slog.Attr) bool {
			if strings.Contains(a.Value.String(), catalogRefreshKey) {
				found = true
			}
			return true
		})
		if found {
			return
		}
	}
	t.Errorf("no warning named %s for an unusable value; the operator gets no diagnostic at all", catalogRefreshKey)
}

// setupLoggingStderr runs setupLogging with os.Stderr replaced by a pipe and
// returns everything the handler it INSTALLED wrote while doing so. Nothing
// cheaper works: setupLogging's own slogx.Setup replaces the default logger, so
// capture.Default's handler is gone before the warning is emitted, and
// slogx.NewHandler reads os.Stderr at construction — which is exactly why the
// swap has to happen before the call and is enough to observe it.
//
// Every global is restored on cleanup, so a later test sees the process it
// started with.
func setupLoggingStderr(t *testing.T) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	capture.SwapDefault(t, slog.New(slog.DiscardHandler))
	prevStderr := os.Stderr
	t.Cleanup(func() {
		os.Stderr = prevStderr
		_ = r.Close()
	})
	os.Stderr = w

	setupLogging()

	// Close the write end so ReadAll terminates. The record is one short line and
	// a pipe buffers far more, so the write above never blocked on this read.
	if err := w.Close(); err != nil {
		t.Fatalf("close the pipe writer: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read the captured stderr: %v", err)
	}
	return string(out)
}

// TestSetupLoggingInstallsTheParsedLevelAndWarnsByNameOnly pins two silent
// regressions: the parsed LOG_LEVEL reaches the INSTALLED handler and an
// unparseable value falls back to info (moving slogx.Setup above ParseLevel
// compiles and pins info, hiding the classifyStatus debug trace), and the
// warning names the KEY with no copy of the VALUE (CWE-532). Assertions name
// one record because a PTY session from an earlier test may still be logging.
// Serial: it replaces the default logger and os.Stderr.
func TestSetupLoggingInstallsTheParsedLevelAndWarnsByNameOnly(t *testing.T) {
	const (
		token   = "s3cr3t-token-abc123"
		warnMsg = "unparseable LOG_LEVEL"
	)
	cases := []struct {
		name      string
		raw       string
		absent    bool // the variable is not in the environment at all
		wantDebug bool // the installed handler admits Debug
		wantInfo  bool // ... and Info
		wantWarn  bool // the unparseable-level warning was emitted
		// rawMustStayOut asks for the confidentiality assertion, and is set only
		// for values distinctive enough that finding one PROVES a leak: "debug"
		// and "info" appear in this warning's own hint by design.
		rawMustStayOut bool
	}{
		{name: "absent installs the info default", absent: true, wantInfo: true},
		{name: "blank installs the info default", raw: "", wantInfo: true},
		{name: "debug installs debug", raw: "debug", wantDebug: true, wantInfo: true},
		{name: "error installs error", raw: "error"},
		{name: "case and padding are the library's tolerance, not a local one", raw: " DEBUG ", wantDebug: true, wantInfo: true},
		{
			name: "an unparseable level falls back to info and warns by name",
			raw:  "verbose", wantInfo: true, wantWarn: true, rawMustStayOut: true,
		},
		{
			name: "a token-shaped value cannot reach the log",
			raw:  token, wantInfo: true, wantWarn: true, rawMustStayOut: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// t.Setenv first either way: it records the pre-test value and
			// restores it at cleanup, so the Unsetenv below is safe (the shape
			// TestResolveScrollback uses for its absent case).
			t.Setenv("LOG_LEVEL", tc.raw)
			if tc.absent {
				if err := os.Unsetenv("LOG_LEVEL"); err != nil {
					t.Fatalf("Unsetenv(LOG_LEVEL): %v", err)
				}
			}

			out := setupLoggingStderr(t)

			ctx := t.Context()
			if got := slog.Default().Enabled(ctx, slog.LevelDebug); got != tc.wantDebug {
				t.Errorf("with LOG_LEVEL=%q the installed handler admits Debug = %v, want %v", tc.raw, got, tc.wantDebug)
			}
			if got := slog.Default().Enabled(ctx, slog.LevelInfo); got != tc.wantInfo {
				t.Errorf("with LOG_LEVEL=%q the installed handler admits Info = %v, want %v", tc.raw, got, tc.wantInfo)
			}
			// Error is always admitted; asserting it makes "the handler is a real
			// leveled handler" explicit rather than assumed by the two above.
			if !slog.Default().Enabled(ctx, slog.LevelError) {
				t.Errorf("with LOG_LEVEL=%q the installed handler drops Error records", tc.raw)
			}
			if got := strings.Count(out, warnMsg); (got > 0) != tc.wantWarn {
				t.Errorf("stderr = %q, want the %q warning present = %v", out, warnMsg, tc.wantWarn)
			}
			if tc.rawMustStayOut && strings.Contains(out, tc.raw) {
				t.Errorf("stderr = %q carries the raw LOG_LEVEL value; a compose expansion mistake can put a credential on this key, so a rejected value must be warned about by NAME only",
					out)
			}
		})
	}
}

// TestKiroSettingsRequiresOnlyTheAutoUpdateGate pins the integrity gate this app now
// writes itself: app.disableAutoupdates set to true, once, and the only Required
// assertion, so a kiro-cli that could replace its verified binary withholds readiness
// while a failing best-effort setting only warns.
func TestKiroSettingsRequiresOnlyTheAutoUpdateGate(t *testing.T) {
	var required []pin.Assertion
	gates := 0
	for _, a := range kiroSettings() {
		if a.Required {
			required = append(required, a)
		}
		if a.Name == "app.disableAutoupdates" {
			gates++
		}
	}
	want := []string{"settings", "app.disableAutoupdates", "true"}
	if gates != 1 || len(required) != 1 || required[0].Name != "app.disableAutoupdates" || !slices.Equal(required[0].Args, want) {
		t.Errorf("Required assertions = %+v with %d auto-update entries, want exactly one Required %q", required, gates, want)
	}
}

// TestToolsConfigCarriesTheTrustedInstallUIDs pins that TRUSTED_INSTALL_UIDS reaches the
// tools engine's integrity check as well as the kiro-cli install.
func TestToolsConfigCarriesTheTrustedInstallUIDs(t *testing.T) {
	cfg := toolsConfig(&baseTools{trustedUIDs: []int{1000, 1001}}, t.TempDir(), nil, nil)
	if !slices.Equal(cfg.TrustedUIDs, []int{1000, 1001}) {
		t.Errorf("toolsConfig().TrustedUIDs = %v, want [1000 1001]", cfg.TrustedUIDs)
	}
}

// TestKiroInstallConfigCarriesTheReleaseShape pins the published kiro-cli release's
// facts: a wrong host, archive name, arch token or archive directory breaks every
// fresh install, and nothing else in the suite downloads one.
func TestKiroInstallConfigCarriesTheReleaseShape(t *testing.T) {
	cfg := kiroInstallConfig(&baseKiro{version: "2.0.0"})
	wantTokens := map[string]string{"amd64": "x86_64-linux", "arm64": "aarch64-linux"}
	switch {
	case cfg.Name != "kiro-cli":
		t.Errorf("Name = %q, want kiro-cli", cfg.Name)
	case cfg.URLTemplate != "https://desktop-release.q.us-east-1.amazonaws.com/{version}/kirocli-{arch}.zip":
		t.Errorf("URLTemplate = %q, want the desktop-release kirocli-{arch}.zip archive", cfg.URLTemplate)
	case !maps.Equal(cfg.ArchTokens, wantTokens):
		t.Errorf("ArchTokens = %v, want %v", cfg.ArchTokens, wantTokens)
	case cfg.ArtifactDir != "kirocli/bin":
		t.Errorf("ArtifactDir = %q, want kirocli/bin", cfg.ArtifactDir)
	case !slices.Equal(cfg.ProbeArgs, []string{"--version"}):
		t.Errorf("ProbeArgs = %q, want [--version]", cfg.ProbeArgs)
	case !strings.Contains(cfg.Notice, "https://kiro.dev/license/"):
		t.Errorf("Notice = %q, want the licence link", cfg.Notice)
	case cfg.LinkDir != "kiro-cli-bin":
		t.Errorf("LinkDir = %q, want kiro-cli-bin, a dir toolbelt never writes", cfg.LinkDir)
	}
}

// TestKiroDefaultSettingsFile pins the image's kiro-cli preferences file: kiro-cli
// ignores a KIRO_DEFAULT_SETTINGS file over 1 MiB or that is not a JSON object, and a
// key also asserted by kiroSettings would be reset every boot, so its default is dead.
func TestKiroDefaultSettingsFile(t *testing.T) {
	raw, err := os.ReadFile("kiro-cli-defaults.json")
	if err != nil {
		t.Fatalf("read kiro-cli-defaults.json: %v", err)
	}
	if len(raw) > 1<<20 {
		t.Errorf("kiro-cli-defaults.json is %d bytes; kiro-cli ignores a defaults file over 1 MiB", len(raw))
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("kiro-cli-defaults.json is not a JSON object: %v", err)
	}
	// app.warnOnElevatedPrivileges stays kiro-cli's own: root is an operator choice, so
	// kiro-cli's warning about it is accurate.
	want := map[string]any{
		"telemetry.enabled": false,
	}
	if !maps.Equal(got, want) {
		t.Errorf("kiro-cli-defaults.json = %v, want %v", got, want)
	}
	for _, a := range kiroSettings() {
		if _, ok := got[a.Name]; ok {
			t.Errorf("%q is both a default and a boot-time assertion; the assertion would overwrite every user change", a.Name)
		}
	}
}

// TestCrossOriginWriteAnswersTheEnvelope pins the refusal's body: a cross-site
// write to a guarded route answers 403 with the cross_origin_refused envelope
// and a request id, never the standard library's plain-text body.
func TestCrossOriginWriteAnswersTheEnvelope(t *testing.T) {
	var hit bool
	h := buildHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }), nil, "default-src 'self'", nil)
	req := httptest.NewRequest(http.MethodPost, "http://localhost:9848/api/sessions", http.NoBody)
	req.Header.Set("Origin", "http://attacker.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body httpserver.ErrorResponse
	if rec.Code != http.StatusForbidden || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Code != "cross_origin_refused" || body.RequestID == "" {
		t.Errorf("cross-site POST = %d %q, want 403 with the cross_origin_refused envelope", rec.Code, rec.Body.String())
	}
	if hit {
		t.Error("the cross-site POST reached the handler")
	}
}
