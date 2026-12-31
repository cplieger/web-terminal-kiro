package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/kirocli"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// plantRecord writes kiro-cli's session record for id under one hash directory, its "id"
// field set to recordID, and returns the record directory.
func plantRecord(t *testing.T, home, id, recordID, title string) string {
	t.Helper()
	dir := filepath.Join(home, ".kiro", "sessions", "hash0", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("plant the record dir: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"id": recordID, "title": title})
	if err := os.WriteFile(filepath.Join(dir, "session.json"), body, 0o600); err != nil {
		t.Fatalf("plant session.json: %v", err)
	}
	return dir
}

// recordingBuilder stands in for newSessionBuilder: invoking a spec's Build reports the
// conversation it was built to resume, "" for a fresh chat, "<new tab>" for a build that
// is not a restored tab's.
func recordingBuilder() (build func(*restoredTab) func(terminal.SessionID) *terminal.Handler, built func(terminal.CreateSpec) string) {
	var last string
	build = func(r *restoredTab) func(terminal.SessionID) *terminal.Handler {
		return func(terminal.SessionID) *terminal.Handler {
			switch {
			case r == nil:
				last = "<new tab>"
			case r.conv == nil:
				last = ""
			default:
				last = r.conv.id
				if r.conv.cloud {
					last = "cloud:" + r.conv.id
				}
			}
			return nil
		}
	}
	built = func(spec terminal.CreateSpec) string {
		last = "<not built>"
		spec.Build("tab")
		return last
	}
	return build, built
}

// localRecord is the saved record of a tab kiro-cli reported the local conversation id in,
// naming no directory, so it resumes in any work directory.
func localRecord(id string) *terminal.ProgramResume {
	return &terminal.ProgramResume{Argv: kiroLocalArgv(id)}
}

func entrySet(entries ...terminal.SessionSetEntry) terminal.SessionSet {
	return terminal.SessionSet{
		UID:      new(os.Geteuid()),
		Version:  terminal.SessionSetVersion,
		Sessions: entries,
		Layout:   terminal.SessionSetLayout{Left: new(0), Selected: terminal.PaneLeft, Handle: 0.5},
	}
}

func TestTabRestorer_plan(t *testing.T) {
	newRestorer := func(t *testing.T, home string, set terminal.SessionSet) (*tabRestorer, func(terminal.CreateSpec) string) {
		t.Helper()
		build, built := recordingBuilder()
		var pending atomic.Bool
		return newTabRestorer(newSessionTitleSync(home), "/work", &set, build, &pending), built
	}
	planOne := func(t *testing.T, r *tabRestorer, i int) (terminal.CreateSpec, bool) {
		t.Helper()
		return r.plan(t.Context(), i, r.set.Sessions[i])
	}

	t.Run("an existing record resumes under its id", func(t *testing.T) {
		home := t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "fix build")
		r, built := newRestorer(t, home, entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa", PinnedTitle: "pin", ProgramResume: localRecord(resumeA)}))
		spec, ok := planOne(t, r, 0)
		if !ok || spec.Alias != resumeA || spec.PinnedTitle != "pin" || built(spec) != resumeA {
			t.Errorf("plan = %+v ok=%v built %q, want a resume of %s under its id", spec, ok, built(spec), resumeA)
		}
	})

	t.Run("a cloud conversation resumes with no local record", func(t *testing.T) {
		r, built := newRestorer(t, t.TempDir(), entrySet(terminal.SessionSetEntry{
			Alias: "k3q7m2xa", ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA)},
		}))
		spec, ok := planOne(t, r, 0)
		if !ok || spec.Alias != resumeA || built(spec) != "cloud:"+resumeA {
			t.Errorf("plan = %+v ok=%v built %q, want a cloud resume of %s", spec, ok, built(spec), resumeA)
		}
	})

	fresh := []struct {
		rec                        *terminal.ProgramResume
		name, alias, recordID, log string
		wantAlias                  string
	}{
		{name: "a missing record", rec: localRecord(resumeA), alias: resumeA, log: "kiro session record missing"},
		{name: "a record whose id differs", rec: localRecord(resumeA), alias: resumeA, recordID: resumeB, log: "kiro session record missing"},
		{
			name: "a local record with a bare id", rec: localRecord(testBareUUID), alias: testBareUUID,
			log: "stored record names no kiro-cli conversation",
		},
		{
			name: "a malformed id", rec: localRecord("sess_-"), alias: "k3q7m2xa", wantAlias: "k3q7m2xa",
			log: "stored record names no kiro-cli conversation",
		},
		{
			name: "another program's record", rec: &terminal.ProgramResume{Argv: []string{"nvim"}}, alias: "k3q7m2xa",
			wantAlias: "k3q7m2xa", log: "stored record names no kiro-cli conversation",
		},
	}
	for _, tt := range fresh {
		t.Run(tt.name+" opens a fresh chat", func(t *testing.T) {
			logs := capturedLog(t)
			home := t.TempDir()
			if tt.recordID != "" {
				plantRecord(t, home, resumeA, tt.recordID, "title")
			}
			r, built := newRestorer(t, home, entrySet(terminal.SessionSetEntry{Alias: tt.alias, ProgramResume: tt.rec}))
			spec, ok := planOne(t, r, 0)
			if !ok || spec.Alias != tt.wantAlias || built(spec) != "" {
				t.Errorf("plan = %+v ok=%v built %q, want a fresh chat with alias %q", spec, ok, built(spec), tt.wantAlias)
			}
			if n := strings.Count(logs.String(), tt.log); n != 1 {
				t.Errorf("%q records = %d, want 1", tt.log, n)
			}
		})
	}

	// kiro-cli 3.8.0 resumes a remote session under an id whose local record it cannot load
	// (tui.js Lgn), so a record whose content cannot be checked keeps its tab for a next start.
	for name, body := range map[string][]byte{
		"an oversized record": bytes.Repeat([]byte(" "), kirocli.MaxSessionRecordBytes+1),
		"a truncated record":  []byte(`{"id":"` + resumeA + `","ti`),
		"a record with no id": []byte(`{"title":"t"}`),
	} {
		t.Run(name+" defers its tab", func(t *testing.T) {
			logs := capturedLog(t)
			home := t.TempDir()
			dir := plantRecord(t, home, resumeA, resumeA, "t")
			if err := os.WriteFile(filepath.Join(dir, "session.json"), body, 0o600); err != nil {
				t.Fatal(err)
			}
			r, _ := newRestorer(t, home, entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)}))
			if spec, ok := planOne(t, r, 0); !ok || !spec.Defer || spec.Build != nil {
				t.Errorf("plan = %+v ok=%v, want the tab deferred", spec, ok)
			}
			if n := strings.Count(logs.String(), "kiro session record unreadable; its tab is kept for the next start"); n != 1 {
				t.Errorf("record-unreadable Warns = %d, want 1", n)
			}
		})
	}

	t.Run("another conversation's record in an earlier hash directory does not hide this one", func(t *testing.T) {
		home := t.TempDir()
		plantRecord(t, home, resumeA, resumeB, "other")
		later := filepath.Join(home, ".kiro", "sessions", "hash1", resumeA)
		if err := os.MkdirAll(later, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(later, "session.json"), []byte(`{"id":"`+resumeA+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		r, built := newRestorer(t, home, entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)}))
		if spec, ok := planOne(t, r, 0); !ok || built(spec) != resumeA {
			t.Errorf("plan = %+v ok=%v built %q, want a resume of %s", spec, ok, built(spec), resumeA)
		}
	})

	t.Run("a symlinked record defers its tab", func(t *testing.T) {
		home := t.TempDir()
		dir := plantRecord(t, home, resumeA, resumeA, "t")
		target := filepath.Join(t.TempDir(), "session.json")
		if err := os.Rename(filepath.Join(dir, "session.json"), target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "session.json")); err != nil {
			t.Fatal(err)
		}
		r, _ := newRestorer(t, home, entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)}))
		if spec, ok := planOne(t, r, 0); !ok || !spec.Defer || spec.Build != nil {
			t.Errorf("plan = %+v ok=%v, want the tab deferred", spec, ok)
		}
	})

	// linkHashDir moves hash0 out of the store and links it back under the name hashL.
	linkHashDir := func(t *testing.T, home string) {
		t.Helper()
		target := filepath.Join(t.TempDir(), "hash")
		if err := os.Rename(filepath.Join(home, ".kiro", "sessions", "hash0"), target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(home, ".kiro", "sessions", "hashL")); err != nil {
			t.Fatal(err)
		}
	}

	// kirocli.SessionDirs reports what it cannot confirm absent, and a linked bucket fails
	// every lookup, so each local tab is kept, a real bucket's record included.
	t.Run("a symlinked hash directory defers every local tab", func(t *testing.T) {
		logs := capturedLog(t)
		home := t.TempDir()
		plantRecord(t, home, resumeB, resumeB, "other")
		linkHashDir(t, home)
		plantRecord(t, home, resumeA, resumeA, "t")
		r, _ := newRestorer(t, home, entrySet(
			terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)},
			terminal.SessionSetEntry{Alias: resumeB, ProgramResume: localRecord(resumeB)},
		))
		for i := range 2 {
			if spec, ok := planOne(t, r, i); !ok || !spec.Defer || spec.Build != nil {
				t.Errorf("plan(%d) = %+v ok=%v, want the tab deferred", i, spec, ok)
			}
		}
		if n := strings.Count(logs.String(), "kiro session store unreadable; its tabs are kept for the next start"); n != 1 {
			t.Errorf("store-unreadable Warns = %d, want 1", n)
		}
	})

	// resumeA's record is reachable from the cwd, so its deferral is the relative root's.
	t.Run("a relative HOME defers every local tab", func(t *testing.T) {
		logs := capturedLog(t)
		cwd := t.TempDir()
		t.Chdir(cwd)
		plantRecord(t, filepath.Join(cwd, "home"), resumeA, resumeA, "t")
		r, _ := newRestorer(t, "home", entrySet(
			terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)},
			terminal.SessionSetEntry{Alias: resumeB, ProgramResume: localRecord(resumeB)},
		))
		for i := range 2 {
			if spec, ok := planOne(t, r, i); !ok || !spec.Defer || spec.Build != nil {
				t.Errorf("plan(%d) = %+v ok=%v, want the tab deferred", i, spec, ok)
			}
		}
		if n := strings.Count(logs.String(), "kiro session store unreadable; its tabs are kept for the next start"); n != 1 {
			t.Errorf("store-unreadable Warns = %d, want 1", n)
		}
	})

	sessionEntries := []struct {
		name  string
		root  bool // the case holds for root too
		spoil func(t *testing.T, dir string)
	}{
		{name: "a symlinked session directory", root: true, spoil: func(t *testing.T, dir string) {
			target := filepath.Join(t.TempDir(), "conv")
			if err := os.Rename(dir, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, dir); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a link loop at the session path", root: true, spoil: func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dir, dir); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a file at the session path", root: true, spoil: func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a bucket this user cannot search", spoil: func(t *testing.T, dir string) {
			bucket := filepath.Dir(dir)
			if err := os.Chmod(bucket, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(bucket, 0o700) })
		}},
	}
	for _, tt := range sessionEntries {
		t.Run(tt.name+" defers its tab", func(t *testing.T) {
			if !tt.root && os.Geteuid() == 0 {
				t.Skip("root searches a directory of any mode")
			}
			logs := capturedLog(t)
			home := t.TempDir()
			tt.spoil(t, plantRecord(t, home, resumeA, resumeA, "t"))
			r, _ := newRestorer(t, home, entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)}))
			if spec, ok := planOne(t, r, 0); !ok || !spec.Defer || spec.Build != nil {
				t.Errorf("plan = %+v ok=%v, want the tab deferred", spec, ok)
			}
			if n := strings.Count(logs.String(), "kiro session store unreadable; its tabs are kept for the next start"); n != 1 {
				t.Errorf("store-unreadable Warns = %d, want 1", n)
			}
		})
	}

	// kiro-cli 3.8.0 reads a record it cannot open as missing and resumes a remote session
	// with the same id (tui.js Lgn), so such a record keeps its tab for a next start.
	unreadable := []struct {
		name  string
		root  bool // the case holds for root too
		spoil func(t *testing.T, record string)
	}{
		{name: "a record that is not a regular file", root: true, spoil: func(t *testing.T, record string) {
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(record, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a dangling symlinked record", root: true, spoil: func(t *testing.T, record string) {
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), record); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a symlinked record that does not decode", root: true, spoil: func(t *testing.T, record string) {
			target := filepath.Join(t.TempDir(), "session.json")
			if err := os.WriteFile(target, []byte(`{"id":`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, record); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a record this user cannot read", spoil: func(t *testing.T, record string) {
			if err := os.Chmod(record, 0); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range unreadable {
		t.Run(tt.name+" defers its tab", func(t *testing.T) {
			if !tt.root && os.Geteuid() == 0 {
				t.Skip("root reads a file of any mode, as kiro-cli running as root does")
			}
			logs := capturedLog(t)
			home := t.TempDir()
			dir := plantRecord(t, home, resumeA, resumeA, "t")
			tt.spoil(t, filepath.Join(dir, "session.json"))
			r, _ := newRestorer(t, home, entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)}))
			if spec, ok := planOne(t, r, 0); !ok || !spec.Defer || spec.Build != nil {
				t.Errorf("plan = %+v ok=%v, want the tab deferred", spec, ok)
			}
			if n := strings.Count(logs.String(), "kiro session record unreadable; its tab is kept for the next start"); n != 1 {
				t.Errorf("record-unreadable Warns = %d, want 1", n)
			}
			if strings.Contains(logs.String(), "kiro session store unreadable") {
				t.Error("one unreadable record was reported as an unreadable store")
			}
		})
	}

	t.Run("no record keeps the stored alias", func(t *testing.T) {
		r, built := newRestorer(t, t.TempDir(), entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa", PinnedTitle: "pin"}))
		spec, ok := planOne(t, r, 0)
		if !ok || spec.Alias != "k3q7m2xa" || spec.PinnedTitle != "pin" || built(spec) != "" {
			t.Errorf("plan = %+v ok=%v, want a fresh chat under k3q7m2xa", spec, ok)
		}
	})

	// An older image saved the conversation as a resume token, which no longer names one;
	// its alias named that conversation, so the fresh chat gets a minted one.
	t.Run("an entry with only a resume token comes back fresh", func(t *testing.T) {
		home := t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "t")
		r, built := newRestorer(t, home, entrySet(terminal.SessionSetEntry{Alias: resumeA, Resume: resumeA}))
		spec, ok := planOne(t, r, 0)
		if !ok || spec.Alias != "" || built(spec) != "" {
			t.Errorf("plan = %+v ok=%v built %q, want a fresh chat with a minted alias", spec, ok, built(spec))
		}
	})

	t.Run("a duplicate is skipped and the entry named after the id owns it", func(t *testing.T) {
		home := t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "t")
		r, built := newRestorer(t, home, entrySet(
			terminal.SessionSetEntry{Alias: "k3q7m2xa", ProgramResume: localRecord(resumeA)},
			terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)},
		))
		if spec, ok := planOne(t, r, 0); ok {
			t.Errorf("plan(0) = %+v, want the earlier duplicate skipped", spec)
		}
		if spec, ok := planOne(t, r, 1); !ok || built(spec) != resumeA || spec.Alias != resumeA {
			t.Errorf("plan(1) = %+v ok=%v, want the alias owner resumed", spec, ok)
		}
	})

	t.Run("with no alias owner the earliest duplicate owns it", func(t *testing.T) {
		home := t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "t")
		r, built := newRestorer(t, home, entrySet(
			terminal.SessionSetEntry{Alias: "k3q7m2xa", ProgramResume: localRecord(resumeA)},
			terminal.SessionSetEntry{Alias: "q2w3e4r5", ProgramResume: localRecord(resumeA)},
		))
		if spec, ok := planOne(t, r, 0); !ok || built(spec) != resumeA || spec.Alias != resumeA {
			t.Errorf("plan(0) = %+v ok=%v, want the earliest resumed under the id", spec, ok)
		}
		if spec, ok := planOne(t, r, 1); ok {
			t.Errorf("plan(1) = %+v, want the later duplicate skipped", spec)
		}
	})

	// The engine hands plan a record before its Expires; the store scan in elect can outlast
	// what was left of it.
	t.Run("an owner whose record ends during the scan yields to a live duplicate", func(t *testing.T) {
		home := t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "t")
		ending := localRecord(resumeA)
		ending.Expires = time.Now().Add(50 * time.Millisecond)
		r, built := newRestorer(t, home, entrySet(
			terminal.SessionSetEntry{Alias: resumeA, ProgramResume: ending},
			terminal.SessionSetEntry{Alias: "q2w3e4r5", ProgramResume: localRecord(resumeA)},
		))
		r.elect(t.Context())
		time.Sleep(time.Until(ending.Expires) + 10*time.Millisecond)
		if spec, ok := planOne(t, r, 0); !ok || built(spec) != "" || spec.Alias != "" {
			t.Errorf("plan(0) = %+v ok=%v built %q, want a fresh chat with a minted alias", spec, ok, built(spec))
		}
		if spec, ok := planOne(t, r, 1); !ok || built(spec) != resumeA || spec.Alias != resumeA {
			t.Errorf("plan(1) = %+v ok=%v, want the live duplicate resumed under the id", spec, ok)
		}
	})

	t.Run("a local and a cloud conversation with one id both resume", func(t *testing.T) {
		home := t.TempDir()
		plantRecord(t, home, resumeA, resumeA, "t")
		r, built := newRestorer(t, home, entrySet(
			terminal.SessionSetEntry{Alias: "k3q7m2xa", ProgramResume: localRecord(resumeA)},
			terminal.SessionSetEntry{Alias: "q2w3e4r5", ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA)}},
		))
		if spec, ok := planOne(t, r, 0); !ok || built(spec) != resumeA || spec.Alias != resumeA {
			t.Errorf("plan(0) = %+v ok=%v, want the local resume under the id", spec, ok)
		}
		if spec, ok := planOne(t, r, 1); !ok || built(spec) != "cloud:"+resumeA || spec.Alias != "q2w3e4r5" {
			t.Errorf("plan(1) = %+v ok=%v, want the cloud resume under its own address", spec, ok)
		}
	})

	t.Run("an unreadable store defers with one Warn", func(t *testing.T) {
		logs := capturedLog(t)
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".kiro"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".kiro", "sessions"), []byte("not a dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		r, _ := newRestorer(t, home, entrySet(
			terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)},
			terminal.SessionSetEntry{Alias: resumeB, ProgramResume: localRecord(resumeB)},
		))
		for i := range 2 {
			if spec, ok := planOne(t, r, i); !ok || !spec.Defer || spec.Build != nil {
				t.Errorf("plan(%d) = %+v ok=%v, want the tab deferred", i, spec, ok)
			}
		}
		if n := strings.Count(logs.String(), "kiro session store unreadable; its tabs are kept for the next start"); n != 1 {
			t.Errorf("store-unreadable Warns = %d, want 1 for two entries", n)
		}
	})
}

// argvIgnoringCmd is a session command that accepts and ignores --resume-id.
func argvIgnoringCmd() func() []string {
	return staticCmd("/bin/sh", "-c", "exec cat", "sh")
}

// A restored tab holds its saved record before kiro-cli reports, so the first pass titles
// and maps it, and a save meanwhile keeps the conversation.
func TestTabRestorer_restoresTheRecord(t *testing.T) {
	home := t.TempDir()
	plantRecord(t, home, resumeA, resumeA, "fix the build")
	var pending atomic.Bool
	pending.Store(true)
	pollers := newSessionPollers(home, pending.Load)
	deps := newTestDeps(true)
	deps.cmd = argvIgnoringCmd()
	build := newSessionBuilder(deps)
	mgr := terminal.NewSessionManager(build(nil))
	t.Cleanup(func() { shutdownManager(t, mgr) })
	r := newTabRestorer(pollers.titles, "/work", new(entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)})), build, &pending)

	r.run(t.Context(), mgr, func() bool { return true })
	pollers.pass(t.Context(), mgr)

	list := mgr.List()
	if len(list) != 1 {
		t.Fatalf("restored %d tabs, want 1", len(list))
	}
	if list[0].Title != "fix the build" || list[0].Alias != resumeA {
		t.Errorf("restored tab title %q alias %q, want the record's title and its id", list[0].Title, list[0].Alias)
	}
	if got := pollers.titles.mappedSessions()[list[0].ID]; got != resumeA {
		t.Errorf("mapped kiro session = %q, want %q before any report", got, resumeA)
	}
	saved := mgr.CaptureSessionSet(nil).Sessions
	if len(saved) != 1 || saved[0].ProgramResume == nil || !slices.Equal(saved[0].ProgramResume.Argv, kiroLocalArgv(resumeA)) {
		t.Errorf("captured %+v, want the restored record saved again", saved)
	}
}

// planHook is a sessionRestorer that runs before(i) ahead of each entry's plan.
type planHook struct {
	mgr    *terminal.SessionManager
	before func(i int)
}

func (h planHook) RestoreSessionSet(ctx context.Context, set *terminal.SessionSet, plan terminal.RestorePlan) (terminal.RestoreResult, error) {
	return h.mgr.RestoreSessionSet(ctx, set, func(ctx context.Context, i int, e terminal.SessionSetEntry) (terminal.CreateSpec, bool) {
		h.before(i)
		return plan(ctx, i, e)
	})
}

// A poll between the restore's insertions leaves the bookmarked address with the tab the
// restore elected for it: the local conversation inserted first never takes the id its
// same-id cloud twin is restored under.
func TestTabRestorer_pollDuringRestoreKeepsTheElectedAlias(t *testing.T) {
	home := t.TempDir()
	plantRecord(t, home, resumeA, resumeA, "local chat")
	var pending atomic.Bool
	pending.Store(true)
	pollers := newSessionPollers(home, pending.Load)
	deps := newTestDeps(true)
	deps.cmd = argvIgnoringCmd()
	build := newSessionBuilder(deps)
	mgr := terminal.NewSessionManager(build(nil))
	t.Cleanup(func() { shutdownManager(t, mgr) })
	set := entrySet(
		terminal.SessionSetEntry{Alias: "k3q7m2xa", ProgramResume: localRecord(resumeA)},
		terminal.SessionSetEntry{Alias: resumeA, ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA)}},
	)
	r := newTabRestorer(pollers.titles, "/work", &set, build, &pending)

	r.run(t.Context(), planHook{mgr: mgr, before: func(i int) {
		if i == 1 {
			pollers.pass(t.Context(), mgr)
		}
	}}, func() bool { return true })
	pollers.pass(t.Context(), mgr)

	list := mgr.List()
	if len(list) != 2 {
		t.Fatalf("restored %d tabs, want 2", len(list))
	}
	for _, s := range list {
		conv, _ := kiroConversation(s.ProgramResume)
		if conv.cloud != (s.Alias == resumeA) {
			t.Errorf("tab holding %+v has alias %q; want %s on the cloud tab only", conv, s.Alias, resumeA)
		}
	}
}

func TestTabRestorer_keepsTheFileWhenNothingStarts(t *testing.T) {
	store := newTabStore(t.TempDir(), tabsFileName, nil)
	saved := encodeSet(t, entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa"}, terminal.SessionSetEntry{Alias: "q2w3e4r5"}))
	if err := os.WriteFile(store.path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	set, ok := store.load(t.Context())
	if !ok {
		t.Fatal("load = not ok")
	}
	deps := newTestDeps(true)
	// sessionCommand-shaped, as every factory command is, with a program that does not exist.
	deps.cmd = staticCmd("/nonexistent/kiro-cli", "-c", "", "sh")
	deps.managerOptions = store.managerOptions(&set)
	build := newSessionBuilder(deps)
	mgr := registerRoutes(http.NewServeMux(), deps, build(nil))
	t.Cleanup(func() { shutdownManager(t, mgr) })
	var pending atomic.Bool
	pending.Store(true)
	newTabRestorer(newSessionTitleSync(t.TempDir()), "/work", &set, build, &pending).
		run(t.Context(), mgr, func() bool { return true })

	if pending.Load() {
		t.Error("pending still set after the restore, want it cleared")
	}
	if _, err := mgr.CreateWith(terminal.CreateSpec{Build: newSessionBuilder(newTestDeps(true))(nil)}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := readSavedSet(t, store.path).Sessions
		if len(got) == 3 && got[0].Alias == "k3q7m2xa" && got[1].Alias == "q2w3e4r5" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tabs.json = %+v after a later tab, want both stored tabs kept before it", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A record the pre-restore save trimmed to fit tabs.json's size limit stays dropped once its
// tab is restored: the restorer built from the loaded set reports what tabs.json holds.
func TestTabRestorer_restoreKeepsAPendingTrim(t *testing.T) {
	big := func(n int) *terminal.ProgramResume {
		return &terminal.ProgramResume{Argv: []string{"prog", strings.Repeat("x", n)}}
	}
	var entries []terminal.SessionSetEntry
	for len(encodeSet(t, entrySet(entries...))) < terminal.MaxSessionSetBytes-3500 {
		entries = append(entries, terminal.SessionSetEntry{ProgramResume: big(3000)})
	}
	last := len(entries)
	entries = append(entries, terminal.SessionSetEntry{ProgramResume: big(1)})
	pad := terminal.MaxSessionSetBytes - 10 - len(encodeSet(t, entrySet(entries...)))
	entries[last].ProgramResume = big(1 + pad)

	store := newTabStore(t.TempDir(), tabsFileName, nil)
	if err := os.WriteFile(store.path, encodeSet(t, entrySet(entries...)), 0o600); err != nil {
		t.Fatal(err)
	}
	set, ok := store.load(t.Context())
	if !ok || len(set.Sessions) != len(entries) {
		t.Fatalf("load = %d entries, %v; want %d", len(set.Sessions), ok, len(entries))
	}
	gate := make(chan struct{})
	var held atomic.Bool
	write := store.write
	store.write = func(ctx context.Context, path string, data []byte) error {
		if held.Load() {
			select {
			case <-gate:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return write(ctx, path, data)
	}
	deps := newTestDeps(true)
	deps.cmd = argvIgnoringCmd()
	deps.managerOptions = store.managerOptions(&set)
	build := newSessionBuilder(deps)
	mgr := registerRoutes(http.NewServeMux(), deps, build(nil))
	t.Cleanup(func() { shutdownManager(t, mgr) })
	t.Cleanup(func() { close(gate) })
	if _, err := mgr.CreateWith(terminal.CreateSpec{Build: build(nil)}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(readSavedSetIfAny(t, store.path).Sessions) != len(entries)+1 {
		if time.Now().After(deadline) {
			t.Fatal("no pre-restore save holding the live tab")
		}
		time.Sleep(20 * time.Millisecond)
	}
	saved := readSavedSet(t, store.path).Sessions
	if saved[0].ProgramResume == nil || saved[last].ProgramResume != nil {
		t.Fatalf("pre-restore save records: first=%v last=%v; want the last one trimmed", saved[0].ProgramResume != nil, saved[last].ProgramResume != nil)
	}
	held.Store(true)
	var pending atomic.Bool
	pending.Store(true)
	newTabRestorer(newSessionTitleSync(t.TempDir()), "/work", &set, build, &pending).
		run(t.Context(), mgr, func() bool { return true })

	list := mgr.List()
	if len(list) != len(entries)+1 {
		t.Fatalf("%d tabs after the restore, want %d", len(list), len(entries)+1)
	}
	if list[0].ProgramResume == nil || list[last].ProgramResume != nil {
		t.Errorf("restored records: first=%v last=%v; want the first only, as tabs.json holds", list[0].ProgramResume != nil, list[last].ProgramResume != nil)
	}
}
