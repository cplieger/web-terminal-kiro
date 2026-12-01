package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/slogx/capture"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// TestSessionFastDeathWarn pins the fast-death Warn: a session dying within seconds while
// the server is ready gets exactly one Warn, and a teardown after readiness cleared stays
// quiet, or every deploy would alert. A terminal status on GET /api/sessions is the barrier:
// the engine closes the exit channel only after the OnProcessExit callback ran. Either
// terminal status counts, since a non-zero exit reads crashed and a teardown exited.
// Serial: capture.Default swaps the process-global logger the factory binds at create.
func TestSessionFastDeathWarn(t *testing.T) {
	runFastDeathSession := func(t *testing.T, ready bool, kiroReady func() (bool, string), restored *restoredConversation) *capture.Recorder {
		t.Helper()
		records := capture.Default(t) // before registerRoutes: the factory derives its logger from slog.Default()
		deps := newTestDeps(ready)
		deps.kiroReady = kiroReady                            // the composition root's permissive default is the no-install shape
		deps.cmd = staticCmd("/bin/sh", "-c", "exit 1", "sh") // a sessionCommand-shaped argv exiting 1 at once: the broken-install signature
		mux, mgr, _ := mustRegisterRoutes(t, deps)
		if _, err := mgr.CreateWith(terminal.CreateSpec{Build: newSessionBuilder(deps)(restored)}); err != nil {
			t.Fatalf("CreateWith: %v", err)
		}

		deadline := time.Now().Add(10 * time.Second)
		for {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, terminal.SessionsPath, http.NoBody))
			body := rec.Body.String()
			if strings.Contains(body, `"status":"`+terminal.StatusExited+`"`) ||
				strings.Contains(body, `"status":"`+terminal.StatusCrashed+`"`) {
				return records
			}
			if time.Now().After(deadline) {
				t.Fatalf("session never reported a terminal status (%s or %s); body %s",
					terminal.StatusExited, terminal.StatusCrashed, body)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	const warnMsg = sessionFastDeathMsg

	// The permissive readiness policy main.go's unmanagedKiroRuntime supplies:
	// no install to gate on, so the hook's kiro-cli conjunct is satisfied.
	noInstall := func() (bool, string) { return true, "" }

	t.Run("spontaneous fast death while serving warns once", func(t *testing.T) {
		records := runFastDeathSession(t, true, noInstall, nil)
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 1 {
			t.Errorf("log = %q, want exactly one fast-death Warn (got %d); a broken kiro-cli install must be operator-visible outside the PTY", records.Messages(), got)
		}
		if v, ok := records.AttrValue(warnMsg, "resume"); ok {
			t.Errorf("fresh tab's fast-death Warn carries resume=%s, want no resume attribute", v)
		}
		if records.AttrContains(warnMsg, "hint", "resume") {
			t.Error("fresh tab's fast-death hint names a resume, want the install hint alone")
		}
	})

	// The script ignores the --resume-id among its args and exits 1, the same shape as
	// kiro-cli refusing a conversation it cannot find.
	t.Run("a resumed session's fast death names the resume cause", func(t *testing.T) {
		records := runFastDeathSession(t, true, noInstall, restoredFrom(t, terminal.ProgramResume{Argv: kiroLocalArgv(resumeA)}))
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 1 {
			t.Errorf("log = %q, want exactly one fast-death Warn (got %d)", records.Messages(), got)
		}
		if !records.HasAttr(warnMsg, "resume", "true") {
			t.Error("resumed tab's fast-death Warn lacks resume=true")
		}
		if !records.AttrContains(warnMsg, "hint", "resume") {
			hint, _ := records.AttrValue(warnMsg, "hint")
			t.Errorf("resumed tab's fast-death hint = %q, want it to name the refused resume as a cause", hint)
		}
		if !records.AttrContains(warnMsg, "hint", "/healthz") {
			t.Error("resumed tab's fast-death hint dropped the install check")
		}
	})

	t.Run("app-initiated shutdown stays quiet", func(t *testing.T) {
		records := runFastDeathSession(t, false, noInstall, nil)
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 0 {
			t.Errorf("log = %q, want no fast-death Warn when readiness is cleared (got %d); a deploy teardown must not raise false broken-install alerts", records.Messages(), got)
		}
	})

	// The kiro-cli half of the hook's guard, which the two rows above cannot
	// see: both use the permissive no-install policy, so the readiness read
	// returns true and the conjunct is never exercised. The install manager's
	// verdict changes while the server runs in both directions (a first-boot
	// download completing, a rescan, an exhausted retry budget), so a session can
	// die fast at a moment kiro-cli is NOT usable -- and that state already has
	// its own 503 and its own log line, so promoting it to a broken-install Warn
	// is a false alert on exactly the boot where the log is busiest. Deleting the
	// `&& kiroReady` conjunct from the factory's WithOnProcessExit hook, or
	// inverting it, leaves every other test in the package green.
	t.Run("fast death while kiro-cli is unready stays quiet", func(t *testing.T) {
		records := runFastDeathSession(t, true, func() (bool, string) { return false, reasonInstalling }, nil)
		if got := records.CountLevel(slog.LevelWarn, warnMsg); got != 0 {
			t.Errorf("log = %q, want no fast-death Warn while the kiro-cli install is unready (got %d); that state reports itself through /healthz's reasons, and a broken-install alert per tab during a first-boot download is the false signal the guard exists to suppress", records.Messages(), got)
		}
	})
}
