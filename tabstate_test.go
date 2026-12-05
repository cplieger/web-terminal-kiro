package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

const (
	tabsUnreadableMsg = "tabs.json unreadable; no tabs restored"
	tabsKeptMsg       = "tabs.json unreadable and could not be moved aside; tabs are not saved this run"
	resumeA           = "sess_47400f57-1c2d-4e5f-8a9b-00000000000a"
	resumeB           = "sess_47400f57-1c2d-4e5f-8a9b-00000000000b"
)

// catManager is a real session manager whose tabs run /bin/cat, torn down with t.
func catManager(t *testing.T) *terminal.SessionManager {
	t.Helper()
	mgr := terminal.NewSessionManager(func(terminal.SessionID) *terminal.Handler {
		return terminal.NewHandler([]string{"/bin/cat"}, terminal.WithLogger(nil))
	})
	t.Cleanup(func() { shutdownManager(t, mgr) })
	return mgr
}

func createTab(t *testing.T, mgr *terminal.SessionManager) terminal.SessionID {
	t.Helper()
	id, err := mgr.Create()
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return id
}

// fixedCapturer captures one set whatever the live state.
type fixedCapturer terminal.SessionSet

func (f fixedCapturer) CaptureSessionSet(func(terminal.SessionInfo) string) terminal.SessionSet {
	return terminal.SessionSet(f)
}

var liveSet = fixedCapturer{
	Version:  terminal.SessionSetVersion,
	Sessions: []terminal.SessionSetEntry{{Alias: "k3q7m2xa"}},
	Layout:   terminal.SessionSetLayout{Left: new(0), Selected: terminal.PaneLeft, Handle: 0.5},
}

func readSavedSet(t *testing.T, path string) terminal.SessionSet {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	set, err := terminal.ParseSessionSet(raw)
	if err != nil {
		t.Fatalf("ParseSessionSet(%s) = %v", raw, err)
	}
	return set
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func TestTabStore_roundTrip(t *testing.T) {
	mgr := catManager(t)
	a, b := createTab(t, mgr), createTab(t, mgr)
	if !mgr.SetSessionAlias(a, resumeA) || !mgr.SetSessionPinnedTitle(b, "fix build") {
		t.Fatal("seed the tabs' alias and pin")
	}
	dir := t.TempDir()
	store := newTabStore(dir)
	mustPersist(t, store, mgr)

	fi, err := os.Stat(store.path)
	if err != nil {
		t.Fatalf("stat tabs.json: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("tabs.json mode = %#o, want 0600", fi.Mode().Perm())
	}
	got, ok := newTabStore(dir).load(t.Context())
	if !ok {
		t.Fatal("load after persist = not ok, want the saved set")
	}
	want := terminal.SessionSet{
		Version: terminal.SessionSetVersion,
		Sessions: []terminal.SessionSetEntry{
			{Alias: resumeA},
			{Alias: listedAlias(t, mgr, b), PinnedTitle: "fix build"},
		},
	}
	if len(got.Sessions) != 2 || got.Sessions[0] != want.Sessions[0] || got.Sessions[1] != want.Sessions[1] {
		t.Errorf("loaded sessions = %+v, want %+v", got.Sessions, want.Sessions)
	}

	ino := fi.Sys().(*syscall.Stat_t).Ino
	mustPersist(t, store, mgr)
	again, err := os.Stat(store.path)
	if err != nil {
		t.Fatalf("stat tabs.json: %v", err)
	}
	if again.Sys().(*syscall.Stat_t).Ino != ino || !again.ModTime().Equal(fi.ModTime()) {
		t.Error("an unchanged set was written again, want the file untouched")
	}
}

func listedAlias(t *testing.T, mgr *terminal.SessionManager, id terminal.SessionID) string {
	t.Helper()
	for _, info := range mgr.List() {
		if info.ID == id {
			return info.Alias
		}
	}
	t.Fatalf("tab %s is not listed", terminal.LogID(id))
	return ""
}

func TestTabStore_refusesHostileFiles(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(outside, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write the link target: %v", err)
	}
	regular := func(body []byte) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatalf("plant tabs.json: %v", err)
			}
		}
	}
	tests := []struct {
		plant func(t *testing.T, path string)
		check func(t *testing.T, aside string)
		name  string
	}{
		{name: "corrupt", plant: regular([]byte("{not json"))},
		{name: "oversize", plant: regular(bytes.Repeat([]byte(" "), terminal.MaxSessionSetBytes+1))},
		{name: "a future version", plant: regular([]byte(`{"version":2,"sessions":[],"layout":{"selected":"left","handle":0.5}}`))},
		{
			name: "a symlink",
			plant: func(t *testing.T, path string) {
				if err := os.Symlink(outside, path); err != nil {
					t.Fatalf("plant the link: %v", err)
				}
			},
			check: func(t *testing.T, aside string) {
				if fi, err := os.Lstat(aside); err != nil || fi.Mode()&os.ModeSymlink == 0 {
					t.Errorf("tabs.json.unreadable is not the moved link (%v)", err)
				}
				if got := mustReadFile(t, outside); string(got) != `{"version":1}` {
					t.Errorf("the link's target changed to %q", got)
				}
			},
		},
		{
			name: "a FIFO",
			plant: func(t *testing.T, path string) {
				if err := syscall.Mkfifo(path, 0o600); err != nil {
					t.Fatalf("plant the FIFO: %v", err)
				}
			},
			check: func(t *testing.T, aside string) {
				if fi, err := os.Lstat(aside); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
					t.Errorf("tabs.json.unreadable is not the moved FIFO (%v)", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := capturedLog(t)
			store := newTabStore(t.TempDir())
			tt.plant(t, store.path)
			var planted []byte
			if tt.check == nil {
				planted = mustReadFile(t, store.path)
			}

			if _, ok := store.load(t.Context()); ok {
				t.Fatal("load = ok, want nothing restored")
			}
			if n := strings.Count(logs.String(), tabsUnreadableMsg); n != 1 {
				t.Errorf("unreadable Warns = %d, want 1", n)
			}
			aside := store.path + ".unreadable"
			if tt.check != nil {
				tt.check(t, aside)
			} else if got := mustReadFile(t, aside); !bytes.Equal(got, planted) {
				t.Error("tabs.json.unreadable does not hold the planted bytes")
			}
			moved, _ := os.Lstat(aside)

			mustPersist(t, store, liveSet)
			// Lstat first: reading a FIFO left in place would block the test.
			if fi, err := os.Lstat(store.path); err != nil || !fi.Mode().IsRegular() {
				t.Fatalf("tabs.json after a save is not a regular file (%v)", err)
			}
			if got := readSavedSet(t, store.path); len(got.Sessions) != 1 || got.Sessions[0].Alias != "k3q7m2xa" {
				t.Errorf("tabs.json after a save = %+v, want the live set", got)
			}
			if after, err := os.Lstat(aside); err != nil || !os.SameFile(moved, after) {
				t.Errorf("tabs.json.unreadable changed after a save (%v)", err)
			}
		})
	}

	t.Run("the unreadable file cannot be moved aside", func(t *testing.T) {
		logs := capturedLog(t)
		store := newTabStore(t.TempDir())
		corrupt := []byte(`{"version":2}`)
		if err := os.WriteFile(store.path, corrupt, 0o600); err != nil {
			t.Fatalf("plant tabs.json: %v", err)
		}
		store.rename = func(string, string) (string, error) { return "", os.ErrPermission }
		if _, ok := store.load(t.Context()); ok {
			t.Fatal("load = ok, want nothing restored")
		}
		if n := strings.Count(logs.String(), tabsKeptMsg); n != 1 {
			t.Errorf("could-not-move Errors = %d, want 1", n)
		}
		if opts := store.managerOptions(nil); opts != nil {
			t.Errorf("managerOptions = %d options, want none so the unmovable file is never saved over", len(opts))
		}
	})

	t.Run("the unreadable file is gone before it is moved", func(t *testing.T) {
		logs := capturedLog(t)
		store := newTabStore(t.TempDir())
		if err := os.WriteFile(store.path, []byte("{not json"), 0o600); err != nil {
			t.Fatalf("plant tabs.json: %v", err)
		}
		store.rename = func(from, to string) (string, error) {
			if err := os.Remove(from); err != nil {
				t.Fatalf("remove tabs.json before the rename: %v", err)
			}
			return renameNoReplace(from, to)
		}
		if _, ok := store.load(t.Context()); ok {
			t.Fatal("load = ok, want nothing restored")
		}
		if n := strings.Count(logs.String(), tabsKeptMsg); n != 0 {
			t.Errorf("could-not-move Errors = %d, want 0 for a file already gone", n)
		}
		if opts := store.managerOptions(nil); len(opts) != 1 {
			t.Fatalf("managerOptions = %d options, want the saver", len(opts))
		}
		mustPersist(t, store, liveSet)
		if got := readSavedSet(t, store.path); len(got.Sessions) != 1 {
			t.Errorf("tabs.json after a save = %+v, want the live set", got)
		}
	})
}

// A second bad boot moves its file to the next free name, so the first one's copy stays.
func TestTabStore_moveAsideKeepsEarlierCopies(t *testing.T) {
	logs := capturedLog(t)
	store := newTabStore(t.TempDir())
	first, second := []byte("first boot"), []byte("{second boot")
	if err := os.WriteFile(store.path+".unreadable", first, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path, second, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.load(t.Context()); ok {
		t.Fatal("load = ok, want nothing restored")
	}
	if got := mustReadFile(t, store.path+".unreadable"); !bytes.Equal(got, first) {
		t.Errorf("tabs.json.unreadable = %q, want the first boot's copy kept", got)
	}
	if got := mustReadFile(t, store.path+".unreadable.1"); !bytes.Equal(got, second) {
		t.Errorf("tabs.json.unreadable.1 = %q, want the second boot's bytes", got)
	}
	if !strings.Contains(logs.String(), "tabs.json.unreadable.1") {
		t.Errorf("log does not name tabs.json.unreadable.1:\n%s", logs)
	}
}

// Without hard links, the file moved aside sits inside the new directory, and the log
// names that path.
func TestTabStore_moveAsideWithoutHardLinks(t *testing.T) {
	logs := capturedLog(t)
	store := newTabStore(t.TempDir())
	planted := []byte("{bad boot")
	if err := os.WriteFile(store.path, planted, 0o600); err != nil {
		t.Fatal(err)
	}
	noLinks := func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EPERM}
	}
	store.rename = func(from, to string) (string, error) { return linkThenRemove(noLinks, from, to) }
	if _, ok := store.load(t.Context()); ok {
		t.Fatal("load = ok, want nothing restored")
	}
	landed := filepath.Join(store.path+".unreadable", tabsFileName)
	if got := mustReadFile(t, landed); !bytes.Equal(got, planted) {
		t.Errorf("%s = %q, want the bad boot's bytes", landed, got)
	}
	if !strings.Contains(logs.String(), "aside="+landed) {
		t.Errorf("log does not name %s:\n%s", landed, logs)
	}
}

// The no-replace rename's fallback, with or without hard links, refuses an existing name
// and moves a symlink itself.
func TestLinkThenRemove(t *testing.T) {
	dir := t.TempDir()
	target, link, taken := filepath.Join(dir, "target"), filepath.Join(dir, "link"), filepath.Join(dir, "taken")
	for _, p := range []string{target, taken} {
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	noLinks := func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EPERM}
	}
	for _, tc := range []struct {
		name string
		link func(oldname, newname string) error
		// inside is whether a move to to lands at to/<base of from>.
		inside bool
	}{
		{"hard links", os.Link, false},
		{"no hard links", noLinks, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := linkThenRemove(tc.link, link, taken); !errors.Is(err, fs.ErrExist) {
				t.Errorf("onto an existing name = %v, want fs.ErrExist", err)
			}
			if got := mustReadFile(t, taken); string(got) != taken {
				t.Errorf("the existing name now holds %q", got)
			}
			moved := filepath.Join(t.TempDir(), "moved")
			landed, err := linkThenRemove(tc.link, link, moved)
			if err != nil {
				t.Fatal(err)
			}
			want := moved
			if tc.inside {
				want = filepath.Join(moved, "link")
			}
			if landed != want {
				t.Errorf("landed at %s, want %s", landed, want)
			}
			if fi, err := os.Lstat(landed); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("%s is not the link (%v)", landed, err)
			}
			if _, err := os.Lstat(link); !os.IsNotExist(err) {
				t.Errorf("the old name is still there (%v)", err)
			}
			if err := os.Rename(landed, link); err != nil {
				t.Fatal(err)
			}
			dirFrom, dirTo := filepath.Join(t.TempDir(), "d"), filepath.Join(t.TempDir(), "d")
			if err := os.MkdirAll(filepath.Join(dirFrom, "kept"), 0o700); err != nil {
				t.Fatal(err)
			}
			landed, err = linkThenRemove(tc.link, dirFrom, dirTo)
			if err != nil {
				t.Fatalf("move a directory = %v", err)
			}
			// link(2) never takes a directory, so it always lands inside the reservation.
			if want := filepath.Join(dirTo, "d"); landed != want {
				t.Errorf("the directory landed at %s, want %s", landed, want)
			}
			if _, err := os.Lstat(filepath.Join(landed, "kept")); err != nil {
				t.Errorf("the moved directory lost its entry (%v)", err)
			}
		})
	}
}

// Without hard links, a name another process creates while the fallback runs keeps that
// process's bytes: the move fails rather than replace them, whether the creator opens the
// name exclusively or writes it the ordinary way (cp, a shell redirect).
func TestLinkThenRemove_competingCreator(t *testing.T) {
	noLinks := func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EPERM}
	}
	for _, tc := range []struct {
		name  string
		write func(path string) error
	}{
		{"exclusive create", func(path string) error {
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err == nil {
				_, err = f.WriteString("repair")
				err = errors.Join(err, f.Close())
			}
			return err
		}},
		{"ordinary write", func(path string) error { return os.WriteFile(path, []byte("repair"), 0o600) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			from, to := filepath.Join(dir, "tabs.json"), filepath.Join(dir, "tabs.json.unreadable")
			for i := range 1000 {
				if err := os.WriteFile(from, []byte("bad boot"), 0o600); err != nil {
					t.Fatal(err)
				}
				created := make(chan bool)
				go func() { created <- tc.write(to) == nil }()
				_, moveErr := linkThenRemove(noLinks, from, to)
				if <-created {
					if got := mustReadFile(t, to); string(got) != "repair" {
						t.Fatalf("round %d: the creator's copy holds %q after the move (%v)", i, got, moveErr)
					}
					if !errors.Is(moveErr, fs.ErrExist) {
						t.Fatalf("round %d: move = %v, want fs.ErrExist", i, moveErr)
					}
				}
				if err := os.RemoveAll(to); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(from); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTabStore_sweepsStaleTemps(t *testing.T) {
	dir := t.TempDir()
	stale, fresh := filepath.Join(dir, ".atomicfile-1.tmp"), filepath.Join(dir, ".atomicfile-2.tmp")
	for _, p := range []string{stale, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatalf("plant %s: %v", p, err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	newTabStore(dir).load(t.Context())
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Errorf("a two-hour-old temp survived load (%v), want it reclaimed", err)
	}
	if _, err := os.Lstat(fresh); err != nil {
		t.Errorf("a fresh temp was reclaimed (%v), want it kept", err)
	}
}

// logLines counts the captured records at level whose message contains msg.
func logLines(logs *strings.Builder, level, msg string) int {
	n := 0
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "level="+level+" ") && strings.Contains(line, msg) {
			n++
		}
	}
	return n
}

func TestTabStore_aFailedWriteIsReturned(t *testing.T) {
	store := newTabStore(t.TempDir())
	// A non-empty directory where tabs.json belongs makes the rename fail, as root too.
	if err := os.MkdirAll(filepath.Join(store.path, "keep"), 0o700); err != nil {
		t.Fatalf("plant the blocking directory: %v", err)
	}
	if err := store.save(t.Context(), new(terminal.SessionSet(liveSet))); err == nil {
		t.Fatal("save over a blocking directory = nil, want its error so the engine keeps the change unpublished")
	}
	if err := os.RemoveAll(store.path); err != nil {
		t.Fatalf("remove the blocking directory: %v", err)
	}
	mustPersist(t, store, liveSet)
	if got := readSavedSet(t, store.path); len(got.Sessions) != 1 || got.Sessions[0].Alias != "k3q7m2xa" {
		t.Errorf("tabs.json after the condition cleared = %+v, want the unchanged set written on the retry", got)
	}
}

func TestTabStore_userCloseRemovesTheEntry(t *testing.T) {
	mgr := catManager(t)
	a := createTab(t, mgr)
	b := createTab(t, mgr)
	store := newTabStore(t.TempDir())
	mustPersist(t, store, mgr)
	if !mgr.Close(a) {
		t.Fatal("Close = false")
	}
	mustPersist(t, store, mgr)
	got := readSavedSet(t, store.path)
	if len(got.Sessions) != 1 || got.Sessions[0].Alias != listedAlias(t, mgr, b) {
		t.Errorf("saved %+v after a close, want only the remaining tab", got.Sessions)
	}
}

// The saved entry carries the tab's OSC 7577 record and no resume token: an alias naming a
// conversation is not evidence the tab still holds it.
func TestTabStore_persistSavesTheRecord(t *testing.T) {
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", osc7577Report(kiroLocalArgv(resumeA)...)+"exec cat")
	build := newSessionBuilder(deps)
	mgr := terminal.NewSessionManager(build(nil))
	t.Cleanup(func() { shutdownManager(t, mgr) })
	reported := createTab(t, mgr)
	waitRecord(t, mgr, reported, "the tab never accepted its report", func(r *terminal.ProgramResume) bool { return r != nil })
	deps.cmd = staticCmd("/bin/sh", "-c", "exec cat")
	silent, err := mgr.CreateWith(terminal.CreateSpec{Build: build(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if !mgr.SetSessionAlias(silent.ID, resumeB) {
		t.Fatal("alias the silent tab")
	}

	store := newTabStore(t.TempDir())
	mustPersist(t, store, mgr)

	got := readSavedSet(t, store.path).Sessions
	if len(got) != 2 {
		t.Fatalf("saved %d entries, want 2", len(got))
	}
	if got[0].Resume != "" || got[0].ProgramResume == nil || !slices.Equal(got[0].ProgramResume.Argv, kiroLocalArgv(resumeA)) {
		t.Errorf("reported tab saved as %+v (record %+v), want its record and no resume token", got[0], got[0].ProgramResume)
	}
	if got[1].Resume != "" || got[1].ProgramResume != nil {
		t.Errorf("silent tab aliased after a conversation saved as %+v, want no record and no resume token", got[1])
	}
}

// sessionSetCapturer is a source of the set the manager's worker would save.
type sessionSetCapturer interface {
	CaptureSessionSet(func(terminal.SessionInfo) string) terminal.SessionSet
}

// mustPersist is one save of c's set, as the manager's worker makes it.
func mustPersist(t *testing.T, store *tabStore, c sessionSetCapturer) {
	t.Helper()
	if err := store.save(t.Context(), new(c.CaptureSessionSet(nil))); err != nil {
		t.Fatalf("save: %v", err)
	}
}

// encodeSet is the bytes a save writes for set.
func encodeSet(t *testing.T, set terminal.SessionSet) []byte {
	t.Helper()
	raw, err := json.Marshal(set)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return raw
}
