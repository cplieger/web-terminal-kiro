package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// A saved record runs only as the user who accepted it, from a file no other account
// could have written: otherwise the tab comes back with a fresh chat and keeps its name.
func TestTabRestore_recordOfAnotherUser(t *testing.T) {
	resumed := []string{"--tui", "--agent-engine=v3", "--resume-id", resumeA}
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

// A file whose records were dropped is rewritten private and without them at load, though
// the tabs come back unchanged or the restore never runs, so tightening its mode later
// cannot resume what was dropped.
func TestTabRestore_untrustedFileIsRewritten(t *testing.T) {
	for _, tt := range []struct {
		name  string
		ready bool
	}{
		{name: "the restore completes", ready: true},
		{name: "the restore never becomes ready", ready: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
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
			ran := make(chan struct{})
			go func() {
				defer close(ran)
				newTabRestorer(b1.pollers.titles, b1.deps.workDir, &b1.set, b1.build, b1.pending).
					run(b1.ctx, b1.mgr, func() bool { return tt.ready })
			}()
			if tt.ready {
				if got := awaitArgvs(t, argvDir, 1)[0]; !slices.Equal(got, []string{"--tui"}) {
					t.Fatalf("boot 1 started %v, want a fresh chat", got)
				}
			}
			newSessionShutdown(b1.cancel, b1.mgr)(context.Background())
			<-ran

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
		})
	}
}

// A record no one may resume is dropped unread, so a malformed one costs the set nothing:
// both tabs, their pins and the split come back with fresh chats.
func TestTabRestore_untrustedMalformedRecordKeepsTheTabs(t *testing.T) {
	euid := os.Geteuid()
	for _, tt := range []struct {
		name string
		uid  int
		mode os.FileMode
	}{
		{name: "saved under another uid", uid: euid + 1, mode: 0o600},
		{name: "a group-readable file", uid: euid, mode: 0o640},
	} {
		t.Run(tt.name, func(t *testing.T) {
			configDir, home := t.TempDir(), t.TempDir()
			plantRecord(t, home, resumeA, resumeA, "a")
			valid, err := json.Marshal(localRecord(resumeA))
			if err != nil {
				t.Fatal(err)
			}
			raw := fmt.Sprintf(`{"version":1,"uid":%d,"sessions":[`+
				`{"alias":"k3q7m2xa","pinnedTitle":"pin a","programResume":{"argv":["kiro-cli",null]}},`+
				`{"alias":"p9w4t6zc","pinnedTitle":"pin b","programResume":%s}],`+
				`"layout":{"left":1,"right":0,"selected":"right","handle":0.3,"open":true}}`, tt.uid, valid)
			path := filepath.Join(configDir, tabsFileName)
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tt.mode); err != nil {
				t.Fatal(err)
			}

			argvDir := t.TempDir()
			b := boot(t, configDir, home, argvDir)
			if !b.restore || len(b.set.Sessions) != 2 {
				t.Fatalf("boot read %+v (restore %v), want both saved tabs", b.set, b.restore)
			}
			for i, pin := range []string{"pin a", "pin b"} {
				if got := b.set.Sessions[i].PinnedTitle; got != pin {
					t.Errorf("tab %d pinned title = %q, want %q", i, got, pin)
				}
			}
			if l := b.set.Layout; l.Left == nil || *l.Left != 1 || l.Right == nil || *l.Right != 0 || !l.Open {
				t.Errorf("layout = %+v, want the split kept", l)
			}
			newTabRestorer(b.pollers.titles, b.deps.workDir, &b.set, b.build, b.pending).
				run(b.ctx, b.mgr, func() bool { return true })
			for _, got := range awaitArgvs(t, argvDir, 2) {
				if !slices.Equal(got, []string{"--tui"}) {
					t.Errorf("restored tab started with %v, want a fresh chat", got)
				}
			}
		})
	}
}

// reuidChildKey marks a re-run of the test binary that loads its working directory's
// tabs.json with its real uid changed, so the change never reaches the other tests.
const reuidChildKey = "WTK_TEST_REUID_CHILD"

// A server whose real and effective uids differ trusts no record, so loading a private
// file of its own user rewrites it without them: a later start with matching ids cannot
// resume what this one dropped.
func TestTabStore_mismatchedUIDsScrubTheRecords(t *testing.T) {
	if os.Getenv(reuidChildKey) == "1" {
		if err := syscall.Setreuid(65534, 0); err != nil {
			t.Fatalf("setreuid: %v", err)
		}
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := newTabStore(dir, tabsFileName, nil).load(context.Background()); !ok {
			t.Fatal("load found nothing to restore")
		}
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("only root can run with differing real and effective uids")
	}
	configDir := t.TempDir()
	path := filepath.Join(configDir, tabsFileName)
	set := entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa", PinnedTitle: "pin", ProgramResume: localRecord(resumeA)})
	if err := os.WriteFile(path, encodeSet(t, set), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTabStore_mismatchedUIDsScrubTheRecords$", "-test.count=1")
	cmd.Dir = configDir
	cmd.Env = append(os.Environ(), reuidChildKey+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("load with differing uids: %v\n%s", err, out)
	}
	saved := readSavedSet(t, path)
	if len(saved.Sessions) != 1 || saved.Sessions[0].ProgramResume != nil || saved.Sessions[0].PinnedTitle != "pin" {
		t.Errorf("tabs.json after the load = %+v, want the pinned tab with no record", saved.Sessions)
	}
}
