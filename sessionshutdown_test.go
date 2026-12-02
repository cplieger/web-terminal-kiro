package main

import (
	"context"
	"errors"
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

// A last save that did not finish is named as such, apart from a slow teardown, and each
// part of a joined error is reported under its own message.
func TestSessionShutdown_reportsAnUnfinishedSave(t *testing.T) {
	const unfinished, slow = "tabs.json: the last save did not finish", "session teardown did not finish"
	saveErr := fmt.Errorf("%w: %w", terminal.ErrSaveUnfinished, context.DeadlineExceeded)
	teardownErr := fmt.Errorf("%w: 1 of 2 sessions: %w", terminal.ErrTeardownUnfinished, context.DeadlineExceeded)
	for _, tt := range []struct {
		err              error
		name             string
		wantUnfinished   int
		wantSlowTeardown int
	}{
		{name: "the last save", err: saveErr, wantUnfinished: 1},
		{name: "a teardown", err: teardownErr, wantSlowTeardown: 1},
		{name: "the last save and a teardown", err: errors.Join(saveErr, teardownErr), wantUnfinished: 1, wantSlowTeardown: 1},
		{name: "a teardown joined alone", err: errors.Join(nil, teardownErr), wantSlowTeardown: 1},
		{name: "nothing", err: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := capturedLog(t)
			base, cancel := context.WithCancel(t.Context())
			defer cancel()
			newSessionShutdown(cancel, &orderedShutdowner{base: base, err: tt.err})(t.Context())
			if n := logLines(logs, "WARN", unfinished); n != tt.wantUnfinished {
				t.Errorf("%q Warns = %d, want %d; log %s", unfinished, n, tt.wantUnfinished, logs)
			}
			if n := logLines(logs, "WARN", slow); n != tt.wantSlowTeardown {
				t.Errorf("%q Warns = %d, want %d; log %s", slow, n, tt.wantSlowTeardown, logs)
			}
		})
	}
}
