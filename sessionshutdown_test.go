package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// orderedShutdowner records whether the base context was already cancelled when the
// teardown began, and returns ended as the set it ended.
type orderedShutdowner struct {
	base             context.Context
	ended            terminal.SessionSet
	calls            int
	cancelledAtStart bool
}

func (s *orderedShutdowner) ShutdownCapture(context.Context, func(terminal.SessionInfo) string) (terminal.SessionSet, error) {
	s.calls++
	s.cancelledAtStart = s.base.Err() != nil
	return s.ended, nil
}

func TestSessionShutdown_cancelsBeforeTeardown(t *testing.T) {
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	mgr := &orderedShutdowner{base: base}

	newSessionShutdown(cancel, nil, mgr)(t.Context())

	if mgr.calls != 1 {
		t.Fatalf("ShutdownCapture calls = %d, want 1", mgr.calls)
	}
	if !mgr.cancelledAtStart {
		t.Error("the manager's teardown began with the base context live, want it cancelled first so no save captures the emptied set")
	}
}

// A PTY read that took a clear before the close applies it during the shutdown, so only
// the set the shutdown ended lacks the cleared record.
func TestSessionShutdown_savesTheSetTheShutdownEnded(t *testing.T) {
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := terminal.SessionSet{
		Version:  terminal.SessionSetVersion,
		Sessions: []terminal.SessionSetEntry{{Alias: "a"}},
	}
	mgr := &orderedShutdowner{base: base, ended: ended}
	store := newTabStore(t.TempDir())
	store.arm()

	newSessionShutdown(cancel, store, mgr)(t.Context())

	got, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatalf("tabs.json after the shutdown: %v", err)
	}
	want, err := json.Marshal(ended)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("tabs.json = %s, want the set the shutdown ended %s", got, want)
	}
}

// A teardown that overran the budget still returns its set, and the save must land.
func TestSessionShutdown_savesAfterAnOverrun(t *testing.T) {
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := terminal.SessionSet{
		Version:  terminal.SessionSetVersion,
		Sessions: []terminal.SessionSetEntry{{Alias: "a"}},
	}
	mgr := &orderedShutdowner{base: base, ended: ended}
	store := newTabStore(t.TempDir())
	store.arm()
	expired, stop := context.WithCancel(t.Context())
	stop()

	newSessionShutdown(cancel, store, mgr)(expired)

	if _, err := os.Stat(store.path); err != nil {
		t.Errorf("tabs.json after a shutdown whose budget expired: %v, want the ended set saved", err)
	}
}
