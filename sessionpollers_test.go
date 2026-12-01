package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

type fakePollerSessions struct {
	sessions []terminal.SessionInfo
	lists    atomic.Int32
	captures atomic.Int32
}

// fakeCapturedSet is what fakePollerSessions captures: a fixed one-entry set, built
// without calling List so a capture never counts as a sweep.
var fakeCapturedSet = terminal.SessionSet{
	Version:  terminal.SessionSetVersion,
	Sessions: []terminal.SessionSetEntry{{Alias: "k3q7m2xa"}},
	Layout:   terminal.SessionSetLayout{Left: new(0), Selected: terminal.PaneLeft, Handle: 0.5},
}

func (f *fakePollerSessions) CaptureSessionSet(func(terminal.SessionInfo) string) terminal.SessionSet {
	f.captures.Add(1)
	return fakeCapturedSet
}

func (f *fakePollerSessions) List() []terminal.SessionInfo {
	f.lists.Add(1)
	return f.sessions
}

func (*fakePollerSessions) SetSessionTitle(terminal.SessionID, string) bool { return true }

func (*fakePollerSessions) SetSessionAlias(terminal.SessionID, string) bool { return true }

func (*fakePollerSessions) ResetSessionAlias(terminal.SessionID) bool { return true }

// Each tick runs the title and workflow sweeps, then saves the tab set; run returns with its
// context.
func TestSessionPollersRunEachTick(t *testing.T) {
	config := t.TempDir()
	store := newTabStore(config)
	store.arm()
	p := newSessionPollers(t.TempDir(), store)
	synctest.Test(t, func(t *testing.T) {
		mgr := &fakePollerSessions{sessions: []terminal.SessionInfo{{ID: "tab1"}}}
		ctx, cancel := context.WithCancel(t.Context())
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			p.run(ctx, mgr)
		}()

		time.Sleep(sessionPollInterval + sessionPollInterval/2)
		synctest.Wait()

		if got := mgr.lists.Load(); got != 2 {
			t.Errorf("List calls after one interval = %d, want 2: one sweep each from the title and workflow pollers", got)
		}
		if got := mgr.captures.Load(); got != 1 {
			t.Errorf("CaptureSessionSet calls after one interval = %d, want 1", got)
		}
		raw, err := os.ReadFile(filepath.Join(config, tabsFileName))
		if err != nil {
			t.Fatalf("read the saved tab set: %v", err)
		}
		if want, _ := json.Marshal(fakeCapturedSet); string(raw) != string(want) {
			t.Errorf("tabs.json = %s, want %s", raw, want)
		}

		cancel()
		synctest.Wait()
		select {
		case <-returned:
		default:
			t.Error("run is still running after its context was cancelled, want it returned")
		}
	})
}
