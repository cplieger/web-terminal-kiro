package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// orderedShutdowner records whether the base context was already cancelled when the
// teardown began, and returns err.
type orderedShutdowner struct {
	base             context.Context
	err              error
	calls            int
	cancelledAtStart bool
}

func (s *orderedShutdowner) Shutdown(context.Context) error {
	s.calls++
	s.cancelledAtStart = s.base.Err() != nil
	return s.err
}

func TestSessionShutdown_cancelsBeforeTeardown(t *testing.T) {
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	mgr := &orderedShutdowner{base: base}

	newSessionShutdown(cancel, mgr)(t.Context())

	if mgr.calls != 1 {
		t.Fatalf("Shutdown calls = %d, want 1", mgr.calls)
	}
	if !mgr.cancelledAtStart {
		t.Error("the manager's teardown began with the base context live, want it cancelled first")
	}
}

// A last save that did not finish is named as such, apart from a slow teardown.
func TestSessionShutdown_reportsAnUnfinishedSave(t *testing.T) {
	const unfinished, slow = "tabs.json: the last save did not finish", "session teardown did not finish"
	for _, tt := range []struct {
		err        error
		name, want string
	}{
		{name: "the last save", err: fmt.Errorf("%w: %w", terminal.ErrSaveUnfinished, context.DeadlineExceeded), want: unfinished},
		{name: "a teardown", err: context.DeadlineExceeded, want: slow},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := capturedLog(t)
			base, cancel := context.WithCancel(t.Context())
			defer cancel()
			newSessionShutdown(cancel, &orderedShutdowner{base: base, err: tt.err})(t.Context())
			if n := logLines(logs, "WARN", tt.want); n != 1 {
				t.Errorf("%q Warns = %d, want 1; log %s", tt.want, n, logs)
			}
		})
	}
}
