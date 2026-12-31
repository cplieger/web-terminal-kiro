package kiro

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/toolbelt/v3/pin"
)

// This file covers the SEAM between the install manager and the server: the
// per-session argv, the per-session PATH, the session-create gate and the
// loopback repair hook. toolbelt's pin suite covers the manager;
// nothing there can see whether main.go and routes.go actually consume it.

// TestSessionEnv_reachesSpawnedPTY proves the PATH overlay survives the whole
// path from routeDeps to a live child process. The engine composes each
// child's environment itself (os.Environ plus its TERM identity, with the
// consumer's WithEnv appended LAST so it wins), so a dropped terminal.WithEnv
// option would leave every session resolving kiro-cli through whatever else
// is on PATH, with no failing test and no log line. The child reports the
// PATH it actually received.
func TestSessionEnv_reachesSpawnedPTY(t *testing.T) {
	versionDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "path")
	deps := newTestDeps(true)
	// A literal overlay, not pin.Manager.PathEnv: the subject here is
	// that whatever deps.sessionEnv returns reaches the child and wins over
	// the engine's own entries. Composing it is the library's rule, owned by
	// the library's own tests -- production reads mgr.PathEnv.
	deps.sessionEnv = func() []string { return []string{"PATH=" + versionDir} }
	deps.cmd = staticCmd("/bin/sh", "-c", `printf '%s' "$PATH" > `+shellQuote(marker)+`; exec cat`)
	mustStartSession(t, deps)

	got := strings.TrimSpace(string(readMarkerWithin(t, marker, 1,
		"report its PATH; the session command must write $PATH into the marker")))
	first, _, _ := strings.Cut(got, string(os.PathListSeparator))
	if first != versionDir {
		t.Errorf("child PATH = %q, first entry %q, want the active kiro-cli version directory %q first -- terminal.WithEnv(deps.sessionEnv()) is missing from the session factory, or the engine no longer appends it last",
			got, first, versionDir)
	}
}

// TestSessionCommand_pathReachesArgvOnlyAsDollarZero pins that the cli path
// enters the argv ONLY as $0: the guard script text is invariant across
// version switches, so a version change cannot rewrite the sign-in guard.
// That the argv is REBUILT per session (rather than snapshotted at boot) is
// pinned through the real runtime by
// TestStartKiroCLI_managedWiringActivatesAnInstalledVersion.
func TestSessionCommand_pathReachesArgvOnlyAsDollarZero(t *testing.T) {
	const activePath = "/config/tools/kiro-cli-versions/2.14.2/kiro-cli"
	// $0 is the argument after -c's script, so index 3 is the cli path.
	const cliArg = 3
	// ...and index 3 is the LAST element: an implementation that appends a
	// second copy of the path after $0 would pass every check below.
	const wantArgc = cliArg + 1
	empty := sessionCommand("")
	active := sessionCommand(activePath)

	if len(empty) != wantArgc || len(active) != wantArgc {
		t.Fatalf("argv length = %d (empty) / %d (active), want %d for both -- the cli path may appear ONLY as $0, so any further positional argument is either a second copy of it or an unreviewed argument to the guard script; argv = %q / %q",
			len(empty), len(active), wantArgc, empty, active)
	}
	if got := empty[cliArg]; got != "" {
		t.Fatalf("argv carries cli path %q for the empty path the manager reports with no active version, want %q", got, "")
	}
	if got := active[cliArg]; got != activePath {
		t.Errorf("argv cli path = %q, want %q as $0", got, activePath)
	}
	if empty[1] != active[1] || empty[2] != active[2] {
		t.Errorf("the guard script or its -c flag changed with the cli path (%q vs %q); the path may reach the argv only as $0, or a version switch would rewrite the script", empty[:3], active[:3])
	}
	if strings.Contains(active[2], activePath) {
		t.Errorf("the cli path was spliced into the guard script: %q", active[2])
	}
}

// TestKiroReasonTextIsTheClientContract pins the four 503 reason strings that
// /healthz, POST /api/sessions and the repair hook serve. They are spelled out,
// not read from the constants, so a rename fails here; ReasonReady renders
// empty, and an unknown reason falls back to the terminal wording.
func TestKiroReasonTextIsTheClientContract(t *testing.T) {
	cases := []struct {
		why  pin.Reason
		want string
	}{
		// Only ready renders empty; every withheld verdict below must carry text,
		// because /healthz and the create gate both key on a non-empty reason to
		// report the fault.
		{pin.ReasonReady, ""},
		{pin.ReasonInstalling, "kiro-cli installing"},
		{pin.ReasonRetrying, "kiro-cli install retrying"},
		{pin.ReasonUnavailable, "kiro-cli unavailable"},
		{pin.ReasonAssertion, "kiro-cli required settings not enforced"},
		// Not a reason the library defines today. A state we cannot name still
		// blocks sessions, so it must read as terminal rather than as ready.
		{pin.Reason(200), "kiro-cli unavailable"},
	}
	for _, tc := range cases {
		if got := kiroReasonText(tc.why); got != tc.want {
			t.Errorf("kiroReasonText(%v) = %q, want %q -- these literals are what an operator and the monitoring probe read",
				tc.why, got, tc.want)
		}
	}
}

// TestStartKiroCLI_shapes pins the two UNMANAGED startup shapes and, most
// importantly, which of them GATES readiness (the managed shape is
// TestStartKiroCLI_managedWiringActivatesAnInstalledVersion's). Getting this
// wrong is silent in both directions: a container that installs kiro-cli but
// reports ready before the install finishes hands every tab a dead terminal
// behind a green health check, and a bare `go run` that reports unready can never
// serve a session at all.
func TestStartKiroCLI_shapes(t *testing.T) {
	t.Run("no pins falls back to the bare name", func(t *testing.T) {
		rt := Start(t.Context(), Pins{})
		t.Cleanup(rt.stop)
		if rt.ready == nil {
			t.Fatal("a pin-less run left the readiness policy nil; the route layer's contract is total, so a nil policy panics on first call")
		}
		if ok, reason := rt.ready(); !ok || reason != "" {
			t.Errorf("pin-less readiness = (%v, %q), want (true, \"\"); a bare `go run` would otherwise never be ready", ok, reason)
		}
		if rt.rescan != nil {
			t.Error("a pin-less run wired a rescan hook; there is no managed install to rescan")
		}
		if got := rt.Command()[3]; got != "kiro-cli" {
			t.Errorf("pin-less argv cli path = %q, want the bare name for PATH resolution", got)
		}
		if got := strings.Join(rt.Command("--tui")[4:], " "); got != "--tui" {
			t.Errorf("pin-less argv chat args = %q, want --tui", got)
		}
		if rt.env == nil {
			t.Fatal("a pin-less run left the session-env policy nil; the route layer's contract is total, so a nil policy panics on first call")
		}
		if got := rt.env(); got != nil {
			t.Errorf("pin-less session env = %q, want nil; there is no version directory to lead with", got)
		}
	})

	t.Run("unusable pins report unready rather than pretending", func(t *testing.T) {
		rt := Start(t.Context(), Pins{Version: "2.14.2", Root: t.TempDir(), SHA256: "not-a-digest"})
		t.Cleanup(rt.stop)
		if rt.ready == nil {
			t.Fatal("an unusable pin left readiness ungated; no version can ever be installed, so sessions must stay gated")
		}
		ok, reason := rt.ready()
		if ok || reason != Unavailable {
			t.Errorf("unusable pin readiness = (%v, %q), want (false, %q)", ok, reason, Unavailable)
		}
	})
}

// TestStartKiroCLI_managedWiringActivatesAnInstalledVersion drives startKiroCLI
// with the pinned version already complete on the volume (the ordinary restart
// path) and pins, through the readiness poll, that the argv and the PATH overlay
// both point into the activated version directory.
func TestStartKiroCLI_managedWiringActivatesAnInstalledVersion(t *testing.T) {
	// The fixture is the namespace suite's plantOwnVersion: one definition of what a
	// version a previous boot finished looks like (both required dispatchers, the
	// sentinel written last), so the two suites cannot drift on this app's required
	// set.
	fixture := newNSEnv(t)
	versionDir := fixture.plantOwnVersion()

	rt := Start(t.Context(), Pins{
		Version:     nsVersion,
		SHA256:      strings.Repeat("a", 64),
		SHA256ARM64: strings.Repeat("b", 64),
		Root:        fixture.tools,
	})
	t.Cleanup(rt.stop)

	if rt.ready == nil || rt.rescan == nil || rt.env == nil {
		t.Fatalf("managed runtime is missing wiring: ready=%v rescan=%v env=%v",
			rt.ready != nil, rt.rescan != nil, rt.env != nil)
	}
	// The activation happens in the background, so poll rather than sleep.
	deadline := time.Now().Add(20 * time.Second)
	var reason string
	for {
		ok, r := rt.ready()
		if ok {
			break
		}
		reason = r
		if time.Now().After(deadline) {
			t.Fatalf("the background install never activated the already-complete version (last readiness reason %q)", reason)
		}
		time.Sleep(10 * time.Millisecond)
	}

	wantBin := filepath.Join(versionDir, nsTool)
	if got := rt.Command()[3]; got != wantBin {
		t.Errorf("session argv cli path = %q, want the activated version's own binary %q", got, wantBin)
	}
	env := rt.env()
	wantEnv := "PATH=" + versionDir + string(os.PathListSeparator) + os.Getenv("PATH")
	if len(env) != 1 || env[0] != wantEnv {
		t.Errorf("session env = %q, want [%q]", env, wantEnv)
	}

	// The repair hook re-derives the same answer from disk without downloading.
	if ok, done := rt.Rescan(t.Context()); !ok || !done {
		t.Errorf("Rescan on a healthy install = (%v, %v), want (true, true)", ok, done)
	}
}

// TestStartKiroCLI_readinessReasonIsThisAppsWording pins that the managed
// runtime renders the library's typed reason through kiroReasonText, not pin's
// own wording. It reaches a non-ready verdict with no download: the pinned
// version is complete, its dispatchers answer --version and fail every settings
// call.
func TestStartKiroCLI_readinessReasonIsThisAppsWording(t *testing.T) {
	// One definition of the complete-version layout and this app's required
	// set (kirocli_namespace_test.go's plantOwnVersion), then the ONE
	// deviation this test is about: dispatchers that answer --version with
	// the pin and FAIL every settings call.
	fixture := newNSEnv(t)
	dir := fixture.plantOwnVersion()
	for _, name := range []string{nsTool, nsTool + "-chat"} {
		fixture.writeScript(filepath.Join(dir, name),
			"case \"$1\" in --version) printf 'kiro-cli "+nsVersion+"\\n' ; exit 0 ;; esac\nexit 1\n")
	}

	rt := Start(t.Context(), Pins{
		Version:     nsVersion,
		SHA256:      strings.Repeat("a", 64),
		SHA256ARM64: strings.Repeat("b", 64),
		Root:        fixture.tools,
	})
	// stop() cancels further install attempts without joining the goroutine, so
	// an in-flight Ensure's tail could still write into the tools tree while
	// t.TempDir's RemoveAll walks it. Rescan waits for the manager's operation
	// slot, which that Ensure holds, for up to 30 s; cleanups run LIFO, so this
	// runs before the TempDir removal. t.Context() is already cancelled here.
	t.Cleanup(func() {
		rt.stop()
		if rt.rescan == nil {
			return
		}
		join, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// The error itself is expected and ignored: the pinned version's settings
		// assertions fail by construction, which is what this test is about.
		if _, err := rt.rescan(join); errors.Is(err, context.Canceled) {
			t.Errorf("the cleanup's join on the in-flight install returned %v instead of waiting for the install slot; t.TempDir's RemoveAll now races the install goroutine's unguarded tail", err)
		}
	})
	if rt.ready == nil {
		t.Fatal("the managed runtime wired no readiness gate, so no reason reaches any surface")
	}

	// The verdict settles in the background, so poll rather than sleep.
	deadline := time.Now().Add(5 * time.Second)
	var reason string
	for {
		ok, r := rt.ready()
		if ok {
			t.Fatal("readiness was granted while the required settings assertion fails")
		}
		reason = r
		if reason == SettingsNotEnforced {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the managed runtime reported %q, want this app's own wording %q -- the reason an operator and the monitoring probe read is no longer produced by kiroReasonText",
				reason, SettingsNotEnforced)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A look that was given up has no verdict, and one that failed keeps the path of its error in
// the log.
func TestInstall_Rescan(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		ok, done bool
	}{
		{"a version is active", nil, true, true},
		{"no version works", errors.New("/config/tools: permission denied"), false, true},
		{"no version is there", nil, false, true},
		{"the caller went away", context.Canceled, false, false},
		{"the time was over", context.DeadlineExceeded, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := &Install{
				rescan: func(context.Context) (bool, error) { return tc.ok, tc.err },
				ready:  func() (bool, string) { return tc.ok, Retrying },
			}
			if ok, done := i.Rescan(t.Context()); ok != tc.ok || done != tc.done {
				t.Errorf("Rescan = (%v, %v), want (%v, %v)", ok, done, tc.ok, tc.done)
			}
		})
	}
}
