package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// A saved record runs only as the user who accepted it, from a file no other account
// could have written: otherwise the tab comes back with a fresh chat and keeps its name.
func TestTabRestore_recordOfAnotherUser(t *testing.T) {
	resumed := []string{"--tui", "--resume-id", resumeA}
	fresh := []string{"--tui"}
	euid := os.Geteuid()
	for _, tt := range []struct {
		name         string
		savedUID     *int
		want         []string
		mode         os.FileMode
		foreignOwner bool
	}{
		{name: "saved and restored by the same user", savedUID: new(euid), mode: 0o600, want: resumed},
		{name: "saved under another uid, then chowned to this user", savedUID: new(euid + 1), mode: 0o600, want: fresh},
		{name: "saved with no uid", mode: 0o600, want: fresh},
		{name: "a group-writable file", savedUID: new(euid), mode: 0o620, want: fresh},
		{name: "a world-writable file", savedUID: new(euid), mode: 0o602, want: fresh},
		{name: "a group-readable file", savedUID: new(euid), mode: 0o640, want: fresh},
		{name: "a world-readable file", savedUID: new(euid), mode: 0o644, want: fresh},
		{name: "a file another account owns", savedUID: new(euid), mode: 0o600, foreignOwner: true, want: fresh},
	} {
		t.Run(tt.name, func(t *testing.T) {
			configDir, home := t.TempDir(), t.TempDir()
			plantRecord(t, home, resumeA, resumeA, "a")
			set := entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa", PinnedTitle: "pin", ProgramResume: localRecord(resumeA)})
			set.UID = tt.savedUID
			path := filepath.Join(configDir, tabsFileName)
			if err := os.WriteFile(path, encodeSet(t, set), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tt.mode); err != nil {
				t.Fatal(err)
			}
			if tt.foreignOwner {
				// The server's user reads as another uid, so this user's file is another
				// account's: root-safe and unprivileged alike.
				old := processUID
				processUID = func() int { return euid + 1 }
				t.Cleanup(func() { processUID = old })
			}

			b := boot(t, configDir, home, t.TempDir())
			if !b.restore || len(b.set.Sessions) != 1 {
				t.Fatalf("boot read %+v (restore %v), want the one saved tab", b.set, b.restore)
			}
			if pin := b.set.Sessions[0].PinnedTitle; pin != "pin" {
				t.Errorf("loaded pinned title = %q, want the tab kept", pin)
			}
			if got := restoredArgv(t, configDir, home); !slices.Equal(got, tt.want) {
				t.Errorf("restored tab started with %v, want %v", got, tt.want)
			}
		})
	}
}

// A file whose records were dropped is rewritten private and without them, though the
// tabs came back unchanged, so tightening its mode later cannot resume what was dropped.
func TestTabRestore_untrustedFileIsRewritten(t *testing.T) {
	configDir, home := t.TempDir(), t.TempDir()
	plantRecord(t, home, resumeA, resumeA, "a")
	set := entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa", PinnedTitle: "pin", ProgramResume: localRecord(resumeA)})
	set.UID = new(os.Geteuid())
	path := filepath.Join(configDir, tabsFileName)
	if err := os.WriteFile(path, encodeSet(t, set), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o620); err != nil {
		t.Fatal(err)
	}

	argvDir := t.TempDir()
	b1 := boot(t, configDir, home, argvDir)
	newTabRestorer(b1.pollers.titles, &b1.set, b1.build, b1.pending).
		run(b1.ctx, b1.mgr, func() bool { return true }, b1.store)
	if got := awaitArgvs(t, argvDir, 1)[0]; !slices.Equal(got, []string{"--tui"}) {
		t.Fatalf("boot 1 started %v, want a fresh chat", got)
	}
	newSessionShutdown(b1.cancel, b1.store, b1.mgr)(context.Background())

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("tabs.json mode after boot 1 = %o, want 0600", fi.Mode().Perm())
	}
	saved := readSavedSet(t, path)
	if len(saved.Sessions) != 1 || saved.Sessions[0].ProgramResume != nil || saved.Sessions[0].PinnedTitle != "pin" {
		t.Errorf("tabs.json after boot 1 = %+v, want the pinned tab with no record", saved.Sessions)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := restoredArgv(t, configDir, home); !slices.Equal(got, []string{"--tui"}) {
		t.Errorf("boot 2 started %v, want a fresh chat", got)
	}
}
