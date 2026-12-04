package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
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

// writeHold holds a store's writes once armed, to cut the server before the rename.
type writeHold struct {
	held    chan struct{}
	release chan struct{}
	on      atomic.Bool
}

// holdWrites wraps store's write; call it before any tab opens.
func holdWrites(store *tabStore) *writeHold {
	h := &writeHold{held: make(chan struct{}, 1), release: make(chan struct{})}
	write := store.write
	store.write = func(ctx context.Context, path string, data []byte) error {
		if h.on.Load() {
			select {
			case h.held <- struct{}{}:
			default:
			}
			<-h.release
		}
		return write(ctx, path, data)
	}
	return h
}

// arm holds every later write until the returned release.
func (h *writeHold) arm() (release func()) {
	h.on.Store(true)
	var once sync.Once
	return func() { once.Do(func() { close(h.release) }) }
}

func (h *writeHold) awaitHeld(t *testing.T) {
	t.Helper()
	select {
	case <-h.held:
	case <-time.After(10 * time.Second):
		t.Fatal("no write reached the store")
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
		run(b2.ctx, b2.mgr, func() bool { return true })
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

	t.Run("a clear, then the server is killed before tabs.json holds it", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "a")
		b1 := boot(t, configDir, home, t.TempDir())
		hold := holdWrites(b1.store)
		step := filepath.Join(t.TempDir(), "step")
		id := reportingTab(t, b1, osc7577Report(kiroLocalArgv(resumeA)...)+
			`while [ ! -e "`+step+`" ]; do sleep 0.02; done; `+osc7577Clear())
		waitRecord(t, b1.mgr, id, "the report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
		awaitSavedRecord(t, b1.store, "the report never reached tabs.json", func(r *terminal.ProgramResume) bool { return r != nil })
		release := hold.arm()
		if err := os.WriteFile(step, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		hold.awaitHeld(t)
		time.Sleep(100 * time.Millisecond)
		if r := listedRecord(t, b1.mgr, id); r == nil {
			t.Error("the tab lists no record while the save of its clear has not reached tabs.json, want the saved one")
		}
		b1.kill()
		release()
		if got, want := restoredArgv(t, configDir, home), []string{"--tui", "--agent-engine=v3", "--resume-id", resumeA}; !slices.Equal(got, want) {
			t.Errorf("restored tab started with %v, want the conversation tabs.json still held %v", got, want)
		}
	})

	t.Run("a restored tab clears its record while the next tab is still starting", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "a")
		plantRecord(t, home, resumeB, resumeB, "b")
		set := entrySet(
			terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)},
			terminal.SessionSetEntry{Alias: resumeB, ProgramResume: localRecord(resumeB)},
		)
		if err := os.WriteFile(filepath.Join(configDir, tabsFileName), encodeSet(t, set), 0o600); err != nil {
			t.Fatal(err)
		}
		argvDir := t.TempDir()
		b := boot(t, configDir, home, argvDir)
		b.deps.cmd = staticCmd("/bin/sh", "-c", `printf '%s\n' "$@" >"`+argvDir+`/$$"; `+osc7577Clear()+"exec cat", "sh", "--tui")
		starting, release := make(chan struct{}), make(chan struct{})
		build := func(rt *restoredTab) func(terminal.SessionID) *terminal.Handler {
			if rt.conv != nil && rt.conv.id == resumeB {
				close(starting)
				<-release
			}
			return b.build(rt)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			newTabRestorer(b.pollers.titles, b.deps.workDir, &b.set, build, b.pending).
				run(b.ctx, b.mgr, func() bool { return true })
		}()
		<-starting
		deadline := time.Now().Add(10 * time.Second)
		for {
			saved := readSavedSet(t, b.store.path).Sessions
			if len(saved) == 2 && saved[0].ProgramResume == nil && saved[1].ProgramResume != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("tabs.json = %+v while the second tab starts, want the first tab's clear saved and the second record kept", saved)
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		close(release)
		<-done
	})

	t.Run("a switch to another conversation after the pollers stopped", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "a")
		plantRecord(t, home, resumeB, resumeB, "b")
		b1 := boot(t, configDir, home, t.TempDir())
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
		newSessionShutdown(b1.cancel, b1.mgr)(context.Background())
		if got, want := restoredArgv(t, configDir, home), []string{"--tui", "--agent-engine=v3", "--resume-id", resumeB}; !slices.Equal(got, want) {
			t.Errorf("restored tab started with %v, want %v", got, want)
		}
	})

	t.Run("kiro-cli crashed and its grace passed before the next poll", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "a")
		b1 := boot(t, configDir, home, t.TempDir())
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
