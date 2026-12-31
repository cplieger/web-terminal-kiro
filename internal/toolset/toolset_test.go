package toolset

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/toolbelt/v3"
	"github.com/cplieger/web-terminal-kiro/internal/testchild"
)

// writeToolsManifest plants a tools.json where Start' engine reads it: the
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
	if err := os.WriteFile(filepath.Join(root, "tools.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

// TestStart_engineStartFailure pins degraded-not-dead for a non-integrity
// engine failure (a folder where tools.json belongs): Start logs the
// Error and continues with no engine, state "degraded" ("tools":"degraded" on
// /healthz) and sessions ungated. The error is not a
// *toolbelt.RootIntegrityError, so exactly one failed-to-start Error and no
// per-root integrity line are logged. Serial: swaps the default logger.
func TestStart_engineStartFailure(t *testing.T) {
	records := capture.Default(t)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "tools", "tools.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})

	if rt.engine != nil {
		t.Fatal("engine is non-nil despite a failed toolbelt.New; want no engine (degraded-not-dead)")
	}
	if rt.Syncing() {
		t.Error("syncing reports true despite a failed toolbelt.New; sessions must remain ungated")
	}
	if got := rt.state(); got != "degraded" {
		t.Errorf("state after failed engine start = %q, want %q", got, "degraded")
	}
	rt.Stop()
	if got := records.CountLevel(slog.LevelError, "tools.engine.start_failed"); got != 1 {
		t.Errorf("log = %q, want exactly one failed-to-start Error (got %d)", records.Messages(), got)
	}
	if got := records.CountLevel(slog.LevelError, "tools.engine.folder_refused"); got != 0 {
		t.Errorf("log = %q, want no per-root integrity line for a schema failure (got %d); errors.As must find nothing outside the ErrRootIntegrity class", records.Messages(), got)
	}
}

// TestStart_invalidManifestNamesTheProblemAndKeepsInstalledTools pins what
// docs/tools.md "When tools.json is invalid" promises: toolbelt refuses the whole
// file and changes nothing until it is right again, while a tool installed before the
// edit stays linked on PATH and new tabs open. The log names the problem, since
// /healthz reports only tools=degraded: the field once its key is valid, the broken
// rule for an invalid key, the parse error for a file that is not JSON. None names the
// config dir's absolute path.
func TestStart_invalidManifestNamesTheProblemAndKeepsInstalledTools(t *testing.T) {
	prev := recountRetry
	recountRetry = 50 * time.Millisecond
	t.Cleanup(func() { recountRetry = prev })
	cases := []struct {
		name     string
		manifest string
		want     string // in the error attribute
		absent   string // never in it; empty when no value needs keeping out
		repaired bool   // the file is put right while the app runs
	}{
		{"bad source names the field", `{"version":2,"tools":{"ripgrep":{},"jq":{"source":"bogus:jq"}}}`, "tools.jq.source", "", false},
		{"invalid key names the rule, not the key", `{"version":2,"tools":{"ripgrep":{},"@acme/widget":{}}}`, "invalid tool name", "@acme/widget", false},
		{"syntax error is a parse error", `{"version":2,"tools":{`, "parse:", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			records := capture.Default(t)

			dir := t.TempDir()
			writeToolsManifest(t, dir, tc.manifest)
			// A link toolbelt wrote before the edit, standing in for an installed tool.
			binDir := filepath.Join(dir, "tools", "bin")
			if err := os.MkdirAll(binDir, 0o700); err != nil {
				t.Fatalf("create bin dir: %v", err)
			}
			installed := filepath.Join(binDir, "rg")
			if err := os.WriteFile(installed, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatalf("plant installed tool: %v", err)
			}

			rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
			t.Cleanup(rt.Stop)

			if rt.engine == nil {
				t.Fatal("no engine over an invalid tools.json; want one that waits for the repair")
			}
			if rt.engine.ManifestProblem() == nil {
				t.Error("the engine sees no problem in the file")
			}
			if rt.Syncing() {
				t.Error("syncing over an invalid tools.json; want new tabs to open")
			}
			health := func() string {
				missing, counted := rt.missing()
				return toolsHealth(rt.state(), missing, counted)
			}
			if got := health(); got != Degraded {
				t.Errorf("tools on /healthz = %q, want %q", got, Degraded)
			}
			const failedMsg = "tools.list.unusable"
			if got := records.CountLevel(slog.LevelError, failedMsg); got != 1 {
				t.Fatalf("log = %q, want exactly one Error that names the problem (got %d)", records.Messages(), got)
			}
			got, _ := records.AttrValueExact(failedMsg, "reason")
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
			if !tc.repaired {
				return
			}
			await := func(want, when string) {
				t.Helper()
				for deadline := time.Now().Add(time.Minute); health() != want; time.Sleep(20 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatalf("tools on /healthz a minute after %s = %q, want %q with no restart", when, health(), want)
					}
				}
			}
			writeToolsManifest(t, dir, `{"version":2,"tools":{}}`)
			await(toolsStateOK, "the repair")
		})
	}
}

// A list that breaks while the server runs ends no job: /healthz says so all the same, the
// log names the problem once for each break and once that it is over, with no restart.
func TestStart_manifestBrokenWhileRunning(t *testing.T) {
	prev := recountRetry
	recountRetry = 20 * time.Millisecond
	t.Cleanup(func() { recountRetry = prev })
	records := capture.Default(t)
	dir := t.TempDir()
	const good = `{"version":2,"tools":{}}`
	writeToolsManifest(t, dir, good)
	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
	t.Cleanup(rt.Stop)
	await := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("not within a minute: %s; tools on /healthz = %q, log = %q", what, rt.state(), records.Messages())
			}
		}
	}
	await("ok after the start", func() bool { return rt.state() == toolsStateOK })

	const (
		broken = "tools.list.edit_unusable"
		over   = "tools.list.usable"
	)
	for n := 1; n <= 2; n++ {
		writeToolsManifest(t, dir, `{"version":2,"tools":{`)
		await("degraded over the broken list", func() bool { return rt.state() == Degraded })
		time.Sleep(4 * recountRetry) // several more looks at the same broken file
		if got := records.CountLevel(slog.LevelError, broken); got != n {
			t.Errorf("Errors after break %d = %d, want one for each", n, got)
		}
		writeToolsManifest(t, dir, good)
		await("ok over the repaired list", func() bool { return rt.state() == toolsStateOK })
		if got := records.CountLevel(slog.LevelInfo, over); got != n {
			t.Errorf("Infos after repair %d = %d, want one for each", n, got)
		}
	}
	if got, _ := records.AttrValueExact(broken, "reason"); !strings.Contains(got, "parse:") || strings.Contains(got, dir) {
		t.Errorf("error = %q, want it to contain %q and not the path %q", got, "parse:", dir)
	}
}

// TestStart_bootConvergenceLiftsGate pins the bind-first boot contract on
// the happy path: with a real (empty) config dir the engine seeds the default
// all-disabled manifest, the boot reconcile has nothing to install, and the
// syncing gate LIFTS with verdict "ok" -- the property that keeps session
// creation from answering 503 "tools installing" forever. All seeded entries
// are disabled, so the pass is offline and fast; the poll is a bounded
// eventually-check on the atomic-backed funcs (race-free).
func TestStart_bootConvergenceLiftsGate(t *testing.T) {
	dir := t.TempDir()
	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.Stop)

	deadline := time.Now().Add(10 * time.Second)
	for rt.Syncing() {
		if time.Now().After(deadline) {
			t.Fatal("boot convergence gate never lifted; session creation would 503 forever")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := rt.state(); got != "ok" {
		t.Errorf("state after convergence = %q, want %q (all seeded templates are disabled: nothing to install)", got, "ok")
	}
}

// TestStart_unusableFolderDegrades pins the app's half of a tools folder the
// engine cannot use: the start goes on without it, so the volume can be repaired from
// a tab, and one line names the directory and why. Serial: mutates the global default
// logger.
func TestStart_unusableFolderDegrades(t *testing.T) {
	const perPathMsg = "tools.engine.folder_refused"

	for name, tc := range map[string]struct {
		// unfit makes the tools root at path, or something beneath it, unusable.
		unfit      func(t *testing.T, path string)
		wantReason string
		// rel is the refused directory, relative to the tools root.
		rel string
	}{
		"a file in a directory's place": {
			unfit: func(t *testing.T, path string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(path, "python"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "python", "tools"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: "is not a directory",
			rel:        filepath.Join("python", "tools"),
		},
		"a link that leads out of the folder": {
			unfit: func(t *testing.T, path string) {
				t.Helper()
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), filepath.Join(path, "opt")); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: "leads outside the tools folder",
			rel:        "opt",
		},
	} {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)
			configDir := t.TempDir()
			root := filepath.Join(configDir, "tools")
			tc.unfit(t, root)

			rt := Start(t.Context(), &Config{Root: filepath.Join(configDir, "tools"), Catalog: filepath.Join(configDir, "absent-catalog.json")})
			t.Cleanup(rt.Stop)

			if rt.engine != nil {
				t.Fatal("engine is non-nil over an unfit managed root; want no engine (toolbelt refuses, the app degrades)")
			}
			if rt.Syncing() {
				t.Error("syncing reports true after a refusal; sessions must remain ungated (degraded-not-dead)")
			}
			if got := rt.state(); got != Degraded {
				t.Errorf("state = %q, want %q so /healthz reports the failed subsystem instead of omitting the field", got, Degraded)
			}
			// The check runs before anything is written: no seeded manifest, no
			// bin/ inside the tree it refused.
			for _, entry := range []string{"tools.json", "bin"} {
				if _, err := os.Stat(filepath.Join(root, entry)); err == nil {
					t.Errorf("%s exists; the refusal must precede every write to the root it judged unfit", filepath.Join(root, entry))
				}
			}

			if got := records.CountLevel(slog.LevelError, "tools.engine.start_failed"); got != 1 {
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

// TestStart_openFolderStarts pins that a tools folder another account can write
// to, such as a share or a dataset with an app group, is used, with one warning for
// each folder that names who. Serial: mutates the global default logger.
func TestStart_openFolderStarts(t *testing.T) {
	records := capture.Default(t)
	configDir := t.TempDir()
	writeToolsManifest(t, configDir, `{"version": 2, "tools": {}}`)
	if err := os.Chmod(filepath.Join(configDir, "tools"), 0o777); err != nil {
		t.Fatal(err)
	}
	catalog := filepath.Join(configDir, "catalog.json")
	rt := Start(t.Context(), &Config{Root: filepath.Join(configDir, "tools"), Catalog: catalog})
	t.Cleanup(rt.Stop)
	if rt.engine == nil {
		t.Fatalf("the engine did not start over an open folder; log = %q", records.Messages())
	}
	if got := records.CountLevel(slog.LevelWarn, "tools.folder.writable_by_others"); got != 1 {
		t.Errorf("log = %q, want one warning that names who can write (got %d)", records.Messages(), got)
	}
}

// TestStart_reconcileFailureLiftsGateDegraded pins the degraded-not-dead
// contract on the FAILURE path, which the happy-path convergence test cannot
// reach: a manifest with an enabled tool the (absent) catalog cannot resolve
// makes the boot reconcile job finish failed, and the syncing gate must STILL
// lift — with verdict "degraded" — so session creation never answers 503
// "tools installing" forever after a broken install. The install failure is
// local (no catalog knowledge), so the test is offline and fast.
func TestStart_reconcileFailureLiftsGateDegraded(t *testing.T) {
	dir := t.TempDir()
	writeToolsManifest(t, dir, `{"version":2,"tools":{"no-such-tool-xyz":{}}}`)

	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.Stop)

	deadline := time.Now().Add(10 * time.Second)
	for rt.Syncing() {
		if time.Now().After(deadline) {
			t.Fatal("boot convergence gate never lifted after a failed reconcile; session creation would 503 forever")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := rt.state(); got != "degraded" {
		t.Errorf("state after failed reconcile = %q, want %q (a failed install must degrade, not stay syncing or report ok)", got, "degraded")
	}
}

// TestStart_emptyManifestSkipsGate pins the job==nil short-circuit: a
// pre-existing EMPTY manifest gives the boot reconcile nothing to converge
// (Reconcile returns a nil job), so the gate must never engage and the verdict
// is immediately "ok" — session creation is never blocked on a no-op pass.
func TestStart_emptyManifestSkipsGate(t *testing.T) {
	dir := t.TempDir()
	writeToolsManifest(t, dir, `{"version":2,"tools":{}}`)

	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.Stop)

	if rt.Syncing() {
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
	const warnMsg = "tools.language_servers.none"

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
		// The nudge tells an operator to edit a file, so its field must name the
		// file the engine reads: the resolved path, never a spelled-out one.
		// AttrValue (substring), not AttrValueExact: warnMsg is the stable prefix
		// the count assertions key on, while the emitted message carries a
		// tail.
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
		const readFailMsg = "tools.language_servers.unknown"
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
		const readFailMsg = "tools.language_servers.unknown"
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
// branch, reached here with an unknown job id (Start always passes a real one,
// and a context error takes its own branch): the verdict is recorded as "degraded"
// exactly once, so the gate lifts, and the boot-reconcile-wait Warn is logged.
// Serial: swaps the default logger.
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
	if got := records.CountLevel(slog.LevelWarn, "tools.first_install.unknown"); got != 1 {
		t.Errorf("log = %q, want exactly one wait-failed Warn (got %d)", records.Messages(), got)
	}
}

// TestStart_toolsFieldRecoversLiveWithoutTouchingGates drives the reducer
// through the real engine and the OnJobChanged wiring Start installs: a
// failed boot reconcile, a repair install, a failed install, a removal and a
// converging install, then a failed catalog refresh that must leave the verdict.
// /healthz's tools field follows the job verdict only while nothing is missing,
// so the repair alone leaves it degraded. After each install stage the
// session-create gate stays lifted (notReady over rt.Syncing, as registerRoutes
// asks it) and kiro-cli readiness keeps health at 200.
func TestStart_toolsFieldRecoversLiveWithoutTouchingGates(t *testing.T) {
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

	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.Stop)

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
		if rt.Syncing() {
			t.Fatalf("%s: the session-create gate re-closed; the reducer must not be able to reach it", stage)
		}
		if state, n, counted := rt.Health(); state != wantHealth || n != wantMissing || !counted {
			t.Fatalf("%s: /healthz has %q with %d missing (counted %v), want %q and %d", stage, state, n, counted, wantHealth, wantMissing)
		}
	}

	// Boot: the reconcile fails, the gate lifts anyway, the field degrades.
	deadline := time.Now().Add(30 * time.Second)
	for rt.Syncing() {
		if time.Now().After(deadline) {
			t.Fatal("boot convergence gate never lifted after a failed reconcile; session creation would 503 forever")
		}
		time.Sleep(10 * time.Millisecond)
	}
	assertStage("after a failed boot reconcile", Degraded, Degraded, 1)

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
	assertStage("after a successful repair install", toolsStateOK, Degraded, 1)

	runJob("failing install", func() (*toolbelt.Job, error) { return rt.engine.Install("no-such-tool-xyz") }, toolbelt.JobFailed)
	assertStage("after a failed install", Degraded, Degraded, 1)

	// A removal is not a counted job, so the failed verdict stands with nothing missing.
	runJob("remove the failing entry", func() (*toolbelt.Job, error) {
		j, _, err := rt.engine.Remove("no-such-tool-xyz")
		return j, err
	}, toolbelt.JobDone)
	assertStage("after removing the failing entry", Degraded, Degraded, 0)

	runJob("converging install", func() (*toolbelt.Job, error) { return rt.engine.Install("faketool") }, toolbelt.JobDone)
	assertStage("after a converging install", toolsStateOK, toolsStateOK, 0)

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

	if !slices.Equal(verdicts, []string{Degraded}) {
		t.Fatalf("verdicts = %v, want exactly one %q; the syncing gate must lift on a cancelled boot pass too",
			verdicts, Degraded)
	}
	if got := records.CountLevel(slog.LevelInfo, "tools.first_install.cancelled"); got != 1 {
		t.Errorf("log = %q, want exactly one cancellation Info (got %d)", records.Messages(), got)
	}
	if got := records.CountLevel(slog.LevelWarn, "tools.first_install.failed"); got != 0 {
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

	if !slices.Equal(verdicts, []string{Degraded}) {
		t.Fatalf("verdicts = %v, want exactly one %q", verdicts, Degraded)
	}
	if got := records.CountLevel(slog.LevelInfo, "tools.first_install.cancelled"); got != 1 {
		t.Errorf("log = %q, want exactly one cancellation Info (got %d)", records.Messages(), got)
	}
	// sleepytool is no language server, so a tail that ran would log the nudge.
	if got := records.CountLevel(slog.LevelWarn, "tools.language_servers.none"); got != 0 {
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
	for _, msg := range []string{"tools.first_update.not_queued", "tools.language_servers.unknown", "tools.language_servers.none"} {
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

	if !slices.Equal(verdicts, []string{Degraded}) {
		t.Fatalf("verdicts = %v, want exactly one %q; the syncing gate must lift at shutdown too", verdicts, Degraded)
	}
	if got := records.CountLevel(slog.LevelInfo, "tools.first_install.stopped"); got != 1 {
		t.Errorf("log = %q, want exactly one shutdown Info (got %d)", records.Messages(), got)
	}
	if got := records.CountLevel(slog.LevelWarn, "tools.first_install.unknown"); got != 0 {
		t.Errorf("log = %q; a shutdown cancellation must not be reported as a wait failure -- that Warn is the false broken-install alert on every deploy (got %d)",
			records.Messages(), got)
	}
	if got := records.CountLevel(slog.LevelWarn, "tools.language_servers.none"); got != 0 {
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

// TestStart_logsTheGatedWindowOpening pins the Info record that marks the
// gated window opening, with its job attribute: it tells an operator facing 503
// "tools installing" that the gate is closed, since when, and which toolbelt job
// to correlate. Serial: swaps the default logger.
func TestStart_logsTheGatedWindowOpening(t *testing.T) {
	const msg = "tools.first_install.started"
	records := capture.Default(t)
	dir := t.TempDir()

	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.Stop)

	if got := records.CountLevel(slog.LevelInfo, msg); got != 1 {
		t.Fatalf("log = %q, want exactly one %q Info (got %d); without it a 503 \"tools installing\" answer has no record of when the gate closed",
			records.Messages(), msg, got)
	}
	if got, ok := records.AttrValue(msg, "job_id"); !ok || got == "" {
		t.Errorf("gated-window record job = %q (present=%v), want the toolbelt job id the engine's own job warnings carry", got, ok)
	}

	deadline := time.Now().Add(10 * time.Second)
	for rt.Syncing() {
		if time.Now().After(deadline) {
			t.Fatal("boot convergence gate never lifted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The convergence goroutine logs the language-server nudge after lifting the gate.
	// Wait for it, or that record lands in a later test's log capture.
	for records.CountLevel(slog.LevelWarn, "tools.language_servers.none") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the post-convergence language-server nudge never logged")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestWarnIfToolsBinUnreachable pins the PATH-reachability nudge: its CONDITION
// (both arms) and its level. Nothing else asserts it, so the check
// could invert, go silent, or move to Error with the suite green -- and it fires on
// every bare `go run`, which is a supported shape, so its wording has to name an
// action that shape's reader can take.
//
// Serial: capture.Default mutates the process-global default logger, and t.Setenv
// forbids t.Parallel.
func TestWarnIfToolsBinUnreachable(t *testing.T) {
	const warnMsg = "tools.folder.not_on_path"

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

// Outside the container nothing says where the tools are: there is no engine, no tab waits, and
// /healthz has no word about them.
func TestStart_withoutAFolder(t *testing.T) {
	records := capture.Default(t)
	rt := Start(t.Context(), &Config{Catalog: filepath.Join(t.TempDir(), "absent-catalog.json")})
	state, _, counted := rt.Health()
	if rt.Engine() != nil || rt.Syncing() || state != "" || counted {
		t.Errorf("engine %v, syncing %v, state %q, counted %v; want none of it", rt.Engine(), rt.Syncing(), state, counted)
	}
	if err := rt.Set(t.Context(), Choice{Token: masked.NewSecret("sentinel"), CatalogURL: "https://example.com/catalog.json"}); err != nil {
		t.Errorf("Set = %v", err)
	}
	rt.Stop()
	if got := records.CountLevel(slog.LevelWarn, "tools.engine.off"); got != 1 {
		t.Errorf("log = %q, want one warning", records.Messages())
	}
}

// A new address is asked at once, another interval waits for its time, and an address that the
// engine never asks changes nothing.
func TestSet_theCatalog(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tools")
	rt := Start(t.Context(), &Config{Root: root, Catalog: filepath.Join(root, "absent-catalog.json")})
	t.Cleanup(rt.Stop)
	asked := func() (n int) {
		active, waiting, recent := rt.engine.Jobs()
		for _, j := range append(append(waiting, recent...), active) {
			if j != nil && j.Kind == toolbelt.JobKindCatalogRefresh {
				n++
			}
		}
		return n
	}
	was := asked()
	for _, step := range []struct {
		name   string
		choice Choice
		asks   int
		bad    bool
	}{
		{name: "nothing new", choice: Choice{}},
		{name: "another interval", choice: Choice{Refresh: 48 * time.Hour}},
		{name: "another address", choice: Choice{CatalogURL: "https://catalog.invalid/catalog.json", Refresh: 48 * time.Hour}, asks: 1},
		{name: "the same again", choice: Choice{CatalogURL: "https://catalog.invalid/catalog.json", Refresh: 48 * time.Hour}, asks: 1},
		{name: "one at home", choice: Choice{CatalogURL: "https://127.0.0.1/catalog.json", Refresh: 48 * time.Hour}, asks: 1, bad: true},
		{name: "nobody can tell", choice: Choice{Unsure: true}, asks: 1},
		{name: "the published one", choice: Choice{Refresh: 48 * time.Hour}, asks: 2},
	} {
		if err := rt.Set(t.Context(), step.choice); (err != nil) != step.bad {
			t.Errorf("%s: Set = %v, want an error: %v", step.name, err, step.bad)
		}
		if got := asked() - was; got != step.asks {
			t.Errorf("%s: the catalog was asked for %d times, want %d", step.name, got, step.asks)
		}
	}
}

// The catalog says what is downloaded and run. While nobody can tell where the owner wants it
// from, none is fetched.
func TestStart_withoutADecision(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tools")
	rt := Start(t.Context(), &Config{Root: root, Catalog: filepath.Join(root, "absent-catalog.json"), Choice: Choice{Unsure: true}})
	t.Cleanup(rt.Stop)
	asked := func() bool {
		active, waiting, recent := rt.engine.Jobs()
		return slices.ContainsFunc(append(append(waiting, recent...), active), func(j *toolbelt.Job) bool { return j != nil && j.Kind == toolbelt.JobKindCatalogRefresh })
	}
	if asked() {
		t.Error("a catalog is fetched that nobody has chosen")
	}
	if err := rt.Set(t.Context(), Choice{}); err != nil || !asked() {
		t.Errorf("after the decision: %v, asked for the catalog: %v", err, asked())
	}
}

// The settings refuse on save what the engine would refuse later.
func TestCanFetch_agreesWithTheEngine(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tools")
	rt := Start(t.Context(), &Config{Root: root, Catalog: filepath.Join(root, "absent-catalog.json")})
	t.Cleanup(rt.Stop)
	for address, want := range map[string]bool{
		"https://catalog.invalid/catalog.json":      true,
		"https://catalog.invalid:443/catalog.json":  true,
		"https://catalog.invalid:8443/catalog.json": false,
		"http://catalog.invalid/catalog.json":       false,
		"https://127.0.0.1/catalog.json":            false,
		"https://localhost/catalog.json":            false,
		"https://":                                  false,
		"catalog.json":                              false,
	} {
		if got := CanFetch(address); got != want {
			t.Errorf("CanFetch(%q) = %v, want %v", address, got, want)
		}
		if err := rt.engine.SetRefresh(address, 0); (err == nil) != want {
			t.Errorf("the engine says %v to %q, want it taken: %v", err, address, want)
		}
	}
}

// The list of tools, their state and the programs lie in one folder.
func TestStart_keepsEverythingInItsFolder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tools")
	rt := Start(t.Context(), &Config{Root: root, Catalog: filepath.Join(root, "absent-catalog.json")})
	t.Cleanup(rt.Stop)
	for _, entry := range []string{"bin", "tools.json"} {
		if _, err := os.Stat(filepath.Join(root, entry)); err != nil {
			t.Error(err)
		}
	}
}

// state is the verdict without the count of what is missing.
func (t *Tools) state() string {
	if t.engine == nil {
		return t.off
	}
	return t.status.shown()
}

func (t *Tools) missing() (int, bool) {
	_, n, counted := t.Health()
	return n, counted
}

var writeExecutable = testchild.WriteProgram
