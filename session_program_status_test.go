package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// The byte shapes kiro-cli writes: OSC 7501 with BEL as captured from its TUI,
// and its OSC 9 notifier texts.
const (
	osc7501Working = `\033]7501;state=working:app=kiro-cli\a`
	osc7501Blocked = `\033]7501;state=blocked:kind=permission:app=kiro-cli\a`
	osc7501Error   = `\033]7501;state=error:app=kiro-cli\a`

	osc9ResponseComplete = `\033]9;Response complete\a`

	// A background member's records (tui.js 3.8.0 `eWo`, `Y8n`); the title is base64 of
	// "m1 task".
	osc7501ChildBlocked = `\033]7501;state=blocked:kind=permission:id=m1:title=bTEgdGFzaw==:app=kiro-cli\a`
	osc7501ChildClear   = `\033]7501;state=clear:id=m1\a`
)

// sessionStatus is one session's status as the engine's last sweep left it on
// the manager's list, the observable the UI reads.
func sessionStatus(t *testing.T, mgr *terminal.SessionManager, id terminal.SessionID) string {
	t.Helper()
	for _, s := range mgr.List() {
		if s.ID == id {
			return s.Status
		}
	}
	t.Fatalf("session %s is not listed", terminal.LogID(id))
	return ""
}

// waitStatus polls the list until the session reports want, failing at the
// deadline with the last status seen.
func waitStatus(t *testing.T, mgr *terminal.SessionManager, id terminal.SessionID, want, why string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := sessionStatus(t, mgr, id)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session status = %q, never %q: %s", got, want, why)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// awaitFile is the child's half of a step the test releases by creating a path. The
// path reaches the script as positional parameter param, never as source text, so a
// temporary directory holding a quote cannot change the script.
func awaitFile(param string) string {
	return `while [ ! -e "$` + param + `" ]; do sleep 0.02; done; `
}

// release creates the file a child's awaitFile waits on.
func release(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("release the child: %v", err)
	}
}

func TestProgramStatusWiredIntoManager(t *testing.T) {
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", `printf '`+osc7501Blocked+`'; exec cat`)
	_, mgr, _, id := mustStartSession(t, deps)

	waitStatus(t, mgr, id, terminal.StatusInput,
		"an OSC 7501 blocked report must show the tab waiting for the user")
}

func TestProgramStatusErrorSurvivesResponseComplete(t *testing.T) {
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", `printf '`+osc7501Error+osc9ResponseComplete+`'; exec cat`)
	_, mgr, _, id := mustStartSession(t, deps)

	// kiro-cli sends "Response complete" after a turn it reports as error, so
	// done here would paint a failed turn as finished. A done latch persists, so
	// watching several engine sweeps after failed shows whether one formed.
	deadline := time.Now().Add(10 * time.Second)
	var failedAt time.Time
	for failedAt.IsZero() || time.Since(failedAt) < time.Second {
		switch got := sessionStatus(t, mgr, id); {
		case got == terminal.StatusFailed:
			if failedAt.IsZero() {
				failedAt = time.Now()
			}
		case got == terminal.StatusDone || !failedAt.IsZero():
			t.Fatalf("session status = %q after OSC 7501 error then OSC 9 %q, want %q", got, "Response complete", terminal.StatusFailed)
		case time.Now().After(deadline):
			t.Fatalf("session status = %q, never %q after an OSC 7501 error report", got, terminal.StatusFailed)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProgramStatusBlockedMemberOverWorkingRoot(t *testing.T) {
	dir := t.TempDir()
	cleared := filepath.Join(dir, "cleared")
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", `printf '`+osc7501Working+osc7501ChildBlocked+`'; `+
		awaitFile("1")+`printf '`+osc7501ChildClear+`'; exec cat`, "sh", cleared)
	_, mgr, _, id := mustStartSession(t, deps)

	waitStatus(t, mgr, id, terminal.StatusInput, "a blocked member must show the tab waiting for the user over a working root")
	release(t, cleared)
	waitStatus(t, mgr, id, terminal.StatusWorking, "the member's clear must hand the status back to the working root")
}
