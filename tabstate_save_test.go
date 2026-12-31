package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// handlerTab opens a tab on f running script, then waits on stdin, and returns its handler.
func handlerTab(t *testing.T, f *bootFixture, script string) (terminal.SessionID, *terminal.Handler) {
	t.Helper()
	deps := *f.deps
	deps.cmd = staticCmd("/bin/sh", "-c", script+"exec cat")
	var h *terminal.Handler
	build := newSessionBuilder(&deps)(nil)
	info, err := f.mgr.CreateWith(terminal.CreateSpec{Build: func(id terminal.SessionID) *terminal.Handler {
		h = build(id)
		return h
	}})
	if err != nil {
		t.Fatal(err)
	}
	return info.ID, h
}

// awaitScreen polls h's text until it contains want.
func awaitScreen(t *testing.T, h *terminal.Handler, want, why string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		snap, _ := h.Text(50)
		if strings.Contains(snap.Text, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("screen = %q at the deadline: %s", snap.Text, why)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A write to tabs.json that never returns stalls no tab's output, and the shutdown still
// returns inside its budget, naming the unfinished save.
func TestTabStore_blockedWriteThroughShutdown(t *testing.T) {
	logs := capturedLog(t)
	configDir, home := t.TempDir(), t.TempDir()
	plantRecord(t, home, resumeA, resumeA, "a")
	b := boot(t, configDir, home, t.TempDir())
	hold := holdWrites(b.store)
	step := filepath.Join(t.TempDir(), "step")
	id, h := handlerTab(t, b, osc7577Report(kiroLocalArgv(resumeA)...)+
		`while [ ! -e "`+step+`" ]; do sleep 0.02; done; `+osc7577Clear()+`sleep 0.3; printf 'TAIL-%s\n' after-clear; `)
	waitRecord(t, b.mgr, id, "the report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
	awaitSavedRecord(t, b.store, "the report never reached tabs.json", func(r *terminal.ProgramResume) bool { return r != nil })
	release := hold.arm()
	t.Cleanup(release)
	if err := os.WriteFile(step, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hold.awaitHeld(t)
	awaitScreen(t, h, "TAIL-after-clear", "the output after the clear stalled behind the held write")
	_, other := handlerTab(t, b, `printf 'OTHER-%s\n' tab; `)
	awaitScreen(t, other, "OTHER-tab", "another tab's output stalled behind the held write")

	const budget = 3 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	start := time.Now()
	b.lastSaveFails = true
	newSessionShutdown(b.cancel, b.mgr)(ctx)
	if took := time.Since(start); took > budget+time.Second {
		t.Errorf("shutdown took %v with the write held, want it inside its %v budget", took, budget)
	}
	if n := logLines(logs, "WARN", "tabs.json: the last save did not finish"); n != 1 {
		t.Errorf("unfinished-save Warns = %d, want 1", n)
	}
}

// DELETE answers only once tabs.json no longer holds the tab, so a server killed right
// after the answer does not bring it back.
func TestTabStore_deleteIsSavedBeforeItsAnswer(t *testing.T) {
	configDir := t.TempDir()
	b := boot(t, configDir, t.TempDir(), t.TempDir())
	first := reportingTab(t, b, "")
	reportingTab(t, b, "")
	deadline := time.Now().Add(10 * time.Second)
	for len(readSavedSetIfAny(t, b.store.path).Sessions) != 2 {
		if time.Now().After(deadline) {
			t.Fatal("tabs.json never held both tabs")
		}
		time.Sleep(20 * time.Millisecond)
	}
	b.mustCall(t, http.MethodDelete, terminal.SessionsSubtreePath+string(first), "", http.StatusNoContent)
	b.kill()
	if got := readSavedSet(t, b.store.path).Sessions; len(got) != 1 {
		t.Errorf("tabs.json holds %d tabs right after the 204, want 1", len(got))
	}
}

// readSavedSetIfAny is the saved set, empty while tabs.json is missing or unparsable.
func readSavedSetIfAny(t *testing.T, path string) terminal.SessionSet {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return terminal.SessionSet{}
	}
	set, err := terminal.ParseSessionSet(raw)
	if err != nil {
		return terminal.SessionSet{}
	}
	return set
}

// A write that installs its bytes and then reports an error leaves no cached set, so the
// engine's corrective save of the earlier set rewrites the file.
func TestTabStore_uncertainWriteForgetsTheCache(t *testing.T) {
	store := newTabStore(t.TempDir(), tabsFileName, nil)
	y := terminal.SessionSetEntry{Alias: "k3q7m2xa"}
	x := terminal.SessionSetEntry{Alias: "p9w4t6zc"}
	before := entrySet(y)
	if err := store.save(t.Context(), &before); err != nil {
		t.Fatal(err)
	}
	write := store.write
	store.write = func(ctx context.Context, path string, data []byte) error {
		if err := write(ctx, path, data); err != nil {
			return err
		}
		return os.ErrPermission
	}
	grown := entrySet(y, x)
	if err := store.save(t.Context(), &grown); err == nil {
		t.Fatal("save with the uncertain write = nil, want its error")
	}
	store.write = write
	if err := store.save(t.Context(), &before); err != nil {
		t.Fatal(err)
	}
	if got := mustReadFile(t, store.path); strings.Contains(string(got), x.Alias) {
		t.Errorf("save of the earlier set returned nil but tabs.json still holds %s: %s", x.Alias, got)
	}
}

// A private file naming another user drops its records on disk at load, before any
// restore saves, so handing the file back to that user cannot resume them.
func TestTabStore_foreignSavedUIDIsScrubbed(t *testing.T) {
	euid := os.Geteuid()
	plant := func(t *testing.T, store *tabStore) {
		t.Helper()
		set := entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa", PinnedTitle: "pin", ProgramResume: localRecord(resumeA)})
		set.UID = new(euid + 1)
		if err := os.WriteFile(store.path, encodeSet(t, set), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("rewritten without its records", func(t *testing.T) {
		store := newTabStore(t.TempDir(), tabsFileName, nil)
		plant(t, store)
		set, ok := store.load(t.Context())
		if !ok || len(set.Sessions) != 1 || set.Sessions[0].PinnedTitle != "pin" {
			t.Fatalf("load = %+v, %v; want the pinned tab", set, ok)
		}
		raw := string(mustReadFile(t, store.path))
		if strings.Contains(raw, "programResume") || !strings.Contains(raw, `"pin"`) {
			t.Errorf("tabs.json after load = %s, want the tab kept and no record", raw)
		}
	})

	t.Run("a rewrite that fails moves the file aside", func(t *testing.T) {
		store := newTabStore(t.TempDir(), tabsFileName, nil)
		plant(t, store)
		store.write = func(context.Context, string, []byte) error { return os.ErrPermission }
		if _, ok := store.load(t.Context()); !ok {
			t.Fatal("load = not ok, want the tabs still restored")
		}
		if _, err := os.Lstat(store.path); !os.IsNotExist(err) {
			t.Errorf("tabs.json still in place after a failed rewrite (%v), want it moved aside", err)
		}
		if _, err := os.Lstat(store.path + ".unreadable"); err != nil {
			t.Errorf("tabs.json.unreadable missing after a failed rewrite: %v", err)
		}
	})

	t.Run("a rewrite that fails and cannot move keeps the file", func(t *testing.T) {
		store := newTabStore(t.TempDir(), tabsFileName, nil)
		plant(t, store)
		planted := mustReadFile(t, store.path)
		store.write = func(context.Context, string, []byte) error { return os.ErrPermission }
		store.rename = func(string, string) error { return os.ErrPermission }
		set, ok := store.load(t.Context())
		if !ok || len(set.Sessions) != 1 {
			t.Fatalf("load = %+v, %v; want the tab restored", set, ok)
		}
		if got := mustReadFile(t, store.path); !bytes.Equal(got, planted) {
			t.Errorf("tabs.json = %s, want it kept as planted", got)
		}
	})

	t.Run("a rewrite that fails and finds the file gone saves the next set", func(t *testing.T) {
		store := newTabStore(t.TempDir(), tabsFileName, nil)
		plant(t, store)
		write := store.write
		store.write = func(context.Context, string, []byte) error { return os.ErrPermission }
		store.rename = func(from, to string) error {
			if err := os.Remove(from); err != nil {
				t.Fatalf("remove tabs.json before the rename: %v", err)
			}
			return renameNoReplace(from, to)
		}
		set, ok := store.load(t.Context())
		if !ok || len(set.Sessions) != 1 {
			t.Fatalf("load = %+v, %v; want the tab restored", set, ok)
		}
		if store.keepFile {
			t.Fatal("keepFile set for a file already gone, want saves written")
		}
		store.write = write
		if err := store.save(t.Context(), &set); err != nil {
			t.Fatalf("save after load = %v, want it written", err)
		}
		if got := readSavedSet(t, store.path); len(got.Sessions) != 1 || got.Sessions[0].PinnedTitle != "pin" {
			t.Errorf("tabs.json after a save = %+v, want the pinned tab", got)
		}
	})

	t.Run("a cancelled rewrite keeps the file and restores nothing", func(t *testing.T) {
		store := newTabStore(t.TempDir(), tabsFileName, nil)
		plant(t, store)
		planted := mustReadFile(t, store.path)
		ctx, cancel := context.WithCancel(t.Context())
		store.write = func(ctx context.Context, _ string, _ []byte) error {
			cancel()
			return ctx.Err()
		}
		if set, ok := store.load(ctx); ok {
			t.Fatalf("load = %+v, ok; want nothing restored once its scrub was cancelled", set)
		}
		if got := mustReadFile(t, store.path); !bytes.Equal(got, planted) {
			t.Errorf("tabs.json = %s, want it kept as planted", got)
		}
		if opts := store.managerOptions(nil); opts != nil {
			t.Error("managerOptions after a cancelled scrub, want none")
		}
	})
}

// A file that could be neither scrubbed nor moved aside still restores its tabs, and
// closing one answers 503 while the file, which still holds it, is left as it was.
func TestTabStore_keptFileRefusesTheClose(t *testing.T) {
	configDir := t.TempDir()
	set := entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa", ProgramResume: localRecord(resumeA)})
	set.UID = new(os.Geteuid() + 1)
	path := filepath.Join(configDir, tabsFileName)
	if err := os.WriteFile(path, encodeSet(t, set), 0o600); err != nil {
		t.Fatal(err)
	}
	planted := mustReadFile(t, path)
	logs := capturedLog(t)
	b := bootWith(t, configDir, t.TempDir(), t.TempDir(), func(s *tabStore) {
		s.write = func(context.Context, string, []byte) error { return os.ErrPermission }
		s.rename = func(string, string) error { return os.ErrPermission }
	})
	wantKeptHint(t, logs, path)
	b.lastSaveFails = true
	if !b.restore || !b.pending.Load() {
		t.Fatalf("restore = %v pending = %v, want the kept file's tab pending", b.restore, b.pending.Load())
	}
	newTabRestorer(b.pollers.titles, b.deps.workDir, &b.set, b.build, b.pending).
		run(b.ctx, b.mgr, func() bool { return true })
	list := b.mgr.List()
	if len(list) != 1 {
		t.Fatalf("restored %d tabs, want 1", len(list))
	}
	b.mustCall(t, http.MethodDelete, terminal.SessionsSubtreePath+string(list[0].ID), "", http.StatusServiceUnavailable)
	if got := mustReadFile(t, path); !bytes.Equal(got, planted) {
		t.Errorf("tabs.json = %s after the close, want it kept as planted", got)
	}
}

// A raw byte that is not UTF-8 inside a record of another user's set costs no tab.
func TestTabStore_invalidByteInAnUnreadRecord(t *testing.T) {
	store := newTabStore(t.TempDir(), tabsFileName, nil)
	raw := fmt.Sprintf(`{"version":1,"uid":%d,"sessions":[`+
		`{"alias":"k3q7m2xa","pinnedTitle":"pin a","programResume":{"argv":["kiro-cli","`+"\xff"+`"]}},`+
		`{"alias":"p9w4t6zc","pinnedTitle":"pin b"}],`+
		`"layout":{"left":1,"right":0,"selected":"right","handle":0.3,"open":true}}`, os.Geteuid()+1)
	if err := os.WriteFile(store.path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	set, ok := store.load(t.Context())
	if !ok || len(set.Sessions) != 2 || set.Sessions[0].PinnedTitle != "pin a" || set.Sessions[1].PinnedTitle != "pin b" {
		t.Fatalf("load = %+v, %v; want both pinned tabs", set, ok)
	}
	if l := set.Layout; l.Left == nil || *l.Left != 1 || l.Right == nil || *l.Right != 0 || !l.Open {
		t.Errorf("layout = %+v, want the split kept", l)
	}
	if _, err := os.Lstat(store.path + ".unreadable"); !os.IsNotExist(err) {
		t.Errorf("tabs.json was moved aside (%v), want it kept", err)
	}
}
