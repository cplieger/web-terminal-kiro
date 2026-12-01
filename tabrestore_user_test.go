package main

import (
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
