package kiro

import (
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// What a workflow does reaches the list of the tabs, with the number of all its runs.
func TestSessionActivityReachesTheList(t *testing.T) {
	deps := newTestDeps(true)
	watch := NewWatch(t.TempDir(), func() bool { return false })
	deps.sessionActivity = watch.Activity
	mgr, id := mustStartSession(t, deps)

	// Stored after the tab opened, since the engine asks: its next sweep reads it.
	watch.workflows.marks.Store(&map[terminal.SessionID]workflowMark{
		id: {State: workflowMarkInput, Tally: workflowTally{Total: 3, Working: 1, Waiting: 1, Input: 1}},
	})
	var got terminal.SessionInfo
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if got = listed(t, mgr, id); got.Activity == workflowMarkInput {
			break
		}
	}
	if got.Activity != workflowMarkInput || got.ActivityCount != 3 {
		t.Errorf("the tab says %q with %d runs, want %q with all 3", got.Activity, got.ActivityCount, workflowMarkInput)
	}
}
