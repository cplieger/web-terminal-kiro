package main

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

type fakePollerSessions struct {
	sessions []terminal.SessionInfo
	lists    atomic.Int32
}

func (f *fakePollerSessions) List() []terminal.SessionInfo {
	f.lists.Add(1)
	return f.sessions
}

func (*fakePollerSessions) SetSessionTitle(terminal.SessionID, string) bool { return true }

func (*fakePollerSessions) SetSessionAlias(terminal.SessionID, string) bool { return true }

func (*fakePollerSessions) ResetSessionAlias(terminal.SessionID) bool { return true }

// Each tick runs the title and workflow sweeps; run returns with its context.
func TestSessionPollersRunEachTick(t *testing.T) {
	p := newSessionPollers(t.TempDir(), nil)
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

		cancel()
		synctest.Wait()
		select {
		case <-returned:
		default:
			t.Error("run is still running after its context was cancelled, want it returned")
		}
	})
}
