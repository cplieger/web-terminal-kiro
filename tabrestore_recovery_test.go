package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// A kiro-cli that crashed is saved with the end of its grace, so a server killed before
// the save that drops the record still brings the tab back fresh once the grace passed.
func TestTabStore_crashExpiryRecoveredFromDisk(t *testing.T) {
	configDir, home := t.TempDir(), t.TempDir()
	plantRecord(t, home, resumeA, resumeA, "a")
	b1 := boot(t, configDir, home, t.TempDir())
	dir := t.TempDir()
	step, crashed := filepath.Join(dir, "step"), filepath.Join(dir, "crashed")
	id := reportingTab(t, b1, osc7577Report(kiroLocalArgv(resumeA)...)+
		`while [ ! -e "`+step+`" ]; do sleep 0.02; done; : >"`+crashed+`"; exit 1; `)
	waitRecord(t, b1.mgr, id, "the report was never saved", func(r *terminal.ProgramResume) bool { return r != nil })
	awaitSavedRecord(t, b1.store, "the report never reached tabs.json", func(r *terminal.ProgramResume) bool { return r != nil })
	if err := os.WriteFile(step, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	awaitPath(t, crashed, "kiro-cli never crashed")
	exited := time.Now()
	// The disk as a kill inside the grace (1 s) leaves it: the save dropping the record is
	// still to come.
	time.Sleep(300 * time.Millisecond)
	cut := t.TempDir()
	if err := os.WriteFile(filepath.Join(cut, tabsFileName), mustReadFile(t, b1.store.path), 0o600); err != nil {
		t.Fatal(err)
	}
	b1.kill()
	time.Sleep(time.Until(exited.Add(1500 * time.Millisecond)))
	if got := restoredArgv(t, cut, home); !slices.Equal(got, []string{"--tui"}) {
		t.Errorf("restored tab started with %v past the crash's grace, want a fresh chat", got)
	}
}

// awaitPath polls until path exists.
func awaitPath(t *testing.T, path, why string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(why)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
