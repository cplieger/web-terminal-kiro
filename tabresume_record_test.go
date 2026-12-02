package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/slogx/capture"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// reportingTab opens a tab on f whose command runs script, a shell snippet, then waits on stdin.
func reportingTab(t *testing.T, f *bootFixture, script string) terminal.SessionID {
	t.Helper()
	deps := *f.deps
	deps.cmd = staticCmd("/bin/sh", "-c", script+"exec cat")
	info, err := f.mgr.CreateWith(terminal.CreateSpec{Build: newSessionBuilder(&deps)(nil)})
	if err != nil {
		t.Fatal(err)
	}
	return info.ID
}

// listedInfo is one listed session.
func listedInfo(t *testing.T, mgr *terminal.SessionManager, id terminal.SessionID) terminal.SessionInfo {
	t.Helper()
	for _, s := range mgr.List() {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("session %s is not listed", terminal.LogID(id))
	return terminal.SessionInfo{}
}

func TestTabResumeRecord(t *testing.T) {
	t.Run("a valid report maps the tab and a clear unmaps it", func(t *testing.T) {
		home := t.TempDir()
		f := boot(t, t.TempDir(), home, t.TempDir())
		plantRecord(t, home, resumeA, resumeA, "first question")
		step := filepath.Join(t.TempDir(), "clear")
		id := reportingTab(t, f, osc7577Report(kiroLocalArgv(resumeA)...)+
			`while [ ! -e "`+step+`" ]; do sleep 0.02; done; `+osc7577Clear())

		waitRecord(t, f.mgr, id, "the report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
		f.pollers.pass(f.ctx, f.mgr)
		if got := f.pollers.titles.mappedSessions()[id]; got != resumeA {
			t.Fatalf("tab mapped to %q, want %q", got, resumeA)
		}
		info := listedInfo(t, f.mgr, id)
		if info.Alias != resumeA || info.Title != "first question" {
			t.Errorf("tab alias %q title %q, want %q and the record's title", info.Alias, info.Title, resumeA)
		}

		if err := os.WriteFile(step, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		waitRecord(t, f.mgr, id, "the clear was never applied", func(r *terminal.ProgramResume) bool { return r == nil })
		f.pollers.pass(f.ctx, f.mgr)
		if got, ok := f.pollers.titles.mappedSessions()[id]; ok {
			t.Errorf("tab still mapped to %q after its clear", got)
		}
		cleared := listedInfo(t, f.mgr, id)
		if cleared.Title == "first question" {
			t.Errorf("tab kept the cleared conversation's title %q", cleared.Title)
		}
		if cleared.Alias == resumeA {
			t.Errorf("tab kept alias %q after its clear, want a fresh one", cleared.Alias)
		}
	})

	t.Run("a report with a wrong mac maps nothing", func(t *testing.T) {
		records := capture.Default(t)
		home := t.TempDir()
		f := boot(t, t.TempDir(), home, t.TempDir())
		plantRecord(t, home, resumeA, resumeA, "first question")
		id := reportingTab(t, f, osc7577WrongMac(kiroLocalArgv(resumeA)...))

		deadline := time.Now().Add(10 * time.Second)
		for !records.HasAttr("program resume report not accepted", "reason", "mac mismatch") {
			if time.Now().After(deadline) {
				t.Fatalf("no mac mismatch logged; messages %v", records.Messages())
			}
			time.Sleep(10 * time.Millisecond)
		}
		if r := listedRecord(t, f.mgr, id); r != nil {
			t.Fatalf("record = %+v after a wrong mac, want none", r)
		}
		f.pollers.pass(f.ctx, f.mgr)
		if got, ok := f.pollers.titles.mappedSessions()[id]; ok {
			t.Errorf("tab mapped to %q by a report with a wrong mac", got)
		}
		if alias := listedInfo(t, f.mgr, id).Alias; alias == resumeA {
			t.Errorf("tab took alias %q from a report with a wrong mac", alias)
		}
	})

	t.Run("another command shape maps nothing", func(t *testing.T) {
		f := boot(t, t.TempDir(), t.TempDir(), t.TempDir())
		kmux := []string{"kiro-cli", "kmux", "--resume-id", resumeB}
		id := reportingTab(t, f, osc7577Report(kmux...))

		waitRecord(t, f.mgr, id, "the kmux report was never accepted", func(r *terminal.ProgramResume) bool {
			return r != nil && slices.Equal(r.Argv, kmux)
		})
		f.pollers.pass(f.ctx, f.mgr)
		if got, ok := f.pollers.titles.mappedSessions()[id]; ok {
			t.Errorf("tab mapped to %q by a kmux record", got)
		}
		if alias := listedInfo(t, f.mgr, id).Alias; alias == resumeB {
			t.Errorf("tab took alias %q from a kmux record", alias)
		}
	})

	t.Run("a cloud conversation comes back after a restart", func(t *testing.T) {
		configDir, home := t.TempDir(), t.TempDir()
		b1 := boot(t, configDir, home, t.TempDir())
		b1.store.arm()
		id := reportingTab(t, b1, osc7577Report(kiroCloudArgv(resumeB)...))
		waitRecord(t, b1.mgr, id, "the cloud report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
		b1.pollers.pass(b1.ctx, b1.mgr)
		newSessionShutdown(b1.cancel, b1.store, b1.mgr)(context.Background())

		argvDir := t.TempDir()
		b2 := boot(t, configDir, home, argvDir)
		if !b2.restore {
			t.Fatal("boot 2 found no saved set")
		}
		newTabRestorer(b2.pollers.titles, b2.deps.workDir, &b2.set, b2.build, b2.pending).
			run(b2.ctx, b2.mgr, func() bool { return true }, b2.store)

		argvs := awaitArgvs(t, argvDir, 1)
		if want := []string{"--tui", "--agent-engine=v3", "--cloud", "--resume-id", resumeB}; !slices.Equal(argvs[0], want) {
			t.Errorf("restored tab started with %v, want %v", argvs[0], want)
		}
		// The restored tab's command never reports: its saved record names its alias.
		b2.pollers.pass(b2.ctx, b2.mgr)
		list := b2.mgr.List()
		if len(list) != 1 {
			t.Fatalf("%d tabs after the restore, want 1", len(list))
		}
		if got, ok := b2.pollers.titles.mappedSessions()[list[0].ID]; ok {
			t.Errorf("restored cloud tab joined to local session %q", got)
		}
		if list[0].Alias != resumeB {
			t.Errorf("restored tab alias = %q, want %q", list[0].Alias, resumeB)
		}
	})
}
