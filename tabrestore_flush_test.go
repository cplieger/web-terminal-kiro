package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// awaitSavedRecord polls tabs.json until its only entry's record satisfies ok, with no
// poller pass, failing with the last saved record at the deadline.
func awaitSavedRecord(t *testing.T, store *tabStore, why string, ok func(*terminal.ProgramResume) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var got *terminal.ProgramResume
		if raw, err := os.ReadFile(store.path); err == nil {
			if set, err := terminal.ParseSessionSet(raw); err == nil && len(set.Sessions) == 1 {
				got = set.Sessions[0].ProgramResume
				if ok(got) {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("tabs.json record = %+v at the deadline: %s", got, why)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// restoredArgv boots again over configDir and home, restores, and returns the one
// restored tab's arguments.
func restoredArgv(t *testing.T, configDir, home string) []string {
	t.Helper()
	argvDir := t.TempDir()
	b2 := boot(t, configDir, home, argvDir)
	if !b2.restore {
		t.Fatal("boot 2 found no saved set")
	}
	newTabRestorer(b2.pollers.titles, b2.deps.workDir, &b2.set, b2.build, b2.pending).
		run(b2.ctx, b2.mgr, func() bool { return true }, b2.store)
	return awaitArgvs(t, argvDir, 1)[0]
}

// A record change reaches tabs.json without waiting for the next poll, and the shutdown
// saves the records as they stand, so a restart never resumes a conversation the tab
// cleared, replaced or lost with its kiro-cli.
func TestTabStore_recordChangeIsSavedBeforeARestart(t *testing.T) {
	fresh := []string{"--tui"}

	t.Run("a clear, then the server dies before the next poll", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "a")
		b1 := boot(t, configDir, home, t.TempDir())
		b1.store.arm()
		step := filepath.Join(t.TempDir(), "step")
		id := reportingTab(t, b1, osc7577Report(kiroLocalArgv(resumeA)...)+
			`while [ ! -e "`+step+`" ]; do sleep 0.02; done; `+osc7577Clear())
		waitRecord(t, b1.mgr, id, "the report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
		b1.pollers.pass(b1.ctx, b1.mgr)
		if err := os.WriteFile(step, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		awaitSavedRecord(t, b1.store, "the clear never reached tabs.json", func(r *terminal.ProgramResume) bool { return r == nil })
		b1.cancel()
		if got := restoredArgv(t, configDir, home); !slices.Equal(got, fresh) {
			t.Errorf("restored tab started with %v, want a fresh chat %v", got, fresh)
		}
	})

	t.Run("a clear, then the server is killed as the change callback returns", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "a")
		b1 := boot(t, configDir, home, t.TempDir())
		b1.store.arm()
		var cleared atomic.Bool
		cut := make(chan []byte, 1)
		saved := b1.deps.resumeChanged
		b1.deps.resumeChanged = func() {
			saved()
			if cleared.CompareAndSwap(true, false) {
				raw, _ := os.ReadFile(b1.store.path)
				cut <- raw
			}
		}
		step := filepath.Join(t.TempDir(), "step")
		id := reportingTab(t, b1, osc7577Report(kiroLocalArgv(resumeA)...)+
			`while [ ! -e "`+step+`" ]; do sleep 0.02; done; `+osc7577Clear())
		waitRecord(t, b1.mgr, id, "the report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
		awaitSavedRecord(t, b1.store, "the report never reached tabs.json", func(r *terminal.ProgramResume) bool { return r != nil })
		cleared.Store(true)
		if err := os.WriteFile(step, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		select {
		case raw = <-cut:
		case <-time.After(10 * time.Second):
			t.Fatal("the clear made no change call")
		}
		b1.cancel()
		killed := t.TempDir()
		if err := os.WriteFile(filepath.Join(killed, tabsFileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := restoredArgv(t, killed, home); !slices.Equal(got, fresh) {
			t.Errorf("restored tab started with %v, want a fresh chat %v", got, fresh)
		}
	})

	t.Run("a switch to another conversation after the pollers stopped", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "a")
		plantRecord(t, home, resumeB, resumeB, "b")
		b1 := boot(t, configDir, home, t.TempDir())
		b1.store.arm()
		step := filepath.Join(t.TempDir(), "step")
		id := reportingTab(t, b1, osc7577Report(kiroLocalArgv(resumeA)...)+
			`while [ ! -e "`+step+`" ]; do sleep 0.02; done; `+osc7577Report(kiroLocalArgv(resumeB)...))
		waitRecord(t, b1.mgr, id, "the first report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
		b1.pollers.pass(b1.ctx, b1.mgr)
		// The pre-drain hook cancels the base context well before the teardown runs.
		b1.cancel()
		if err := os.WriteFile(step, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		waitRecord(t, b1.mgr, id, "the second report was never accepted", func(r *terminal.ProgramResume) bool {
			return r != nil && slices.Contains(r.Argv, resumeB)
		})
		newSessionShutdown(b1.cancel, b1.store, b1.mgr)(context.Background())
		if got, want := restoredArgv(t, configDir, home), []string{"--tui", "--agent-engine=v3", "--resume-id", resumeB}; !slices.Equal(got, want) {
			t.Errorf("restored tab started with %v, want %v", got, want)
		}
	})

	t.Run("kiro-cli crashed and its grace passed before the next poll", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "a")
		b1 := boot(t, configDir, home, t.TempDir())
		b1.store.arm()
		step := filepath.Join(t.TempDir(), "step")
		id := reportingTab(t, b1, osc7577Report(kiroLocalArgv(resumeA)...)+
			`while [ ! -e "`+step+`" ]; do sleep 0.02; done; exit 1; `)
		waitRecord(t, b1.mgr, id, "the report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
		b1.pollers.pass(b1.ctx, b1.mgr)
		if err := os.WriteFile(step, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		awaitSavedRecord(t, b1.store, "the ended record never left tabs.json", func(r *terminal.ProgramResume) bool { return r == nil })
		b1.cancel()
		if got := restoredArgv(t, configDir, home); !slices.Equal(got, fresh) {
			t.Errorf("restored tab started with %v, want a fresh chat %v", got, fresh)
		}
	})
}
