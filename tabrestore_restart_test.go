package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// bootFixture is one server run assembled from the production units in run()'s order,
// over temp directories.
type bootFixture struct {
	pollers *sessionPollers
	deps    *routeDeps
	mgr     *terminal.SessionManager
	store   *tabStore
	srv     *httptest.Server
	build   func(*restoredTab) func(terminal.SessionID) *terminal.Handler
	pending *atomic.Bool
	set     terminal.SessionSet
	cancel  context.CancelFunc
	ctx     context.Context
	// wmu and dead let kill stop every later write to tabs.json.
	wmu     sync.Mutex
	dead    bool
	restore bool
	// lastSaveFails is set by a test whose own shutdown's last save failed,
	// which the cleanup's repeat Shutdown then reports too.
	lastSaveFails bool
}

// shutdown is the fixture's cleanup: teardown must finish, and so must the last
// save unless the test made it fail.
func (f *bootFixture) shutdown(t *testing.T) {
	t.Helper()
	if !f.lastSaveFails {
		shutdownManager(t, f.mgr)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := f.mgr.Shutdown(ctx)
	if !errors.Is(err, terminal.ErrSaveUnfinished) || errors.Is(err, terminal.ErrTeardownUnfinished) {
		t.Errorf("repeat Shutdown = %v, want the first call's ErrSaveUnfinished alone", err)
	}
}

// kill is the server dying where it stands: no write to tabs.json lands after it, and the
// pollers stop.
func (f *bootFixture) kill() {
	f.wmu.Lock()
	f.dead = true
	f.wmu.Unlock()
	f.cancel()
}

// argvRecorder is a tab command body: record the positional args into argvDir under the
// shell's pid, then wait on stdin.
func argvRecorder(argvDir string) string {
	return `printf '%s\n' "$@" >"` + argvDir + `/$$"; exec cat`
}

// boot wires one run. Each tab's command records its positional args into argvDir.
func boot(t *testing.T, configDir, home, argvDir string) *bootFixture {
	t.Helper()
	return bootWith(t, configDir, home, argvDir, nil)
}

// bootWith is boot with prepare, when set, run on the store before it loads.
func bootWith(t *testing.T, configDir, home, argvDir string, prepare func(*tabStore)) *bootFixture {
	t.Helper()
	f := &bootFixture{pending: new(atomic.Bool)}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	t.Cleanup(f.cancel)
	f.store = newTabStore(configDir, tabsFileName, nil)
	if prepare != nil {
		prepare(f.store)
	}
	f.set, f.restore = f.store.load(f.ctx)
	write := f.store.write
	f.store.write = func(ctx context.Context, path string, data []byte) error {
		f.wmu.Lock()
		defer f.wmu.Unlock()
		if f.dead {
			return nil
		}
		return write(ctx, path, data)
	}
	f.pollers = newSessionPollers(home, f.pending.Load)
	f.pending.Store(f.restore && len(f.set.Sessions) > 0)
	deps := newTestDeps(true)
	deps.restoring = f.pending.Load
	deps.cmd = staticCmd("/bin/sh", "-c", argvRecorder(argvDir), "sh", "--tui")
	var pendingSet *terminal.SessionSet
	if f.pending.Load() {
		pendingSet = &f.set
	}
	deps.managerOptions = f.store.managerOptions(pendingSet)
	f.deps = deps
	f.build = newSessionBuilder(deps)
	mux := http.NewServeMux()
	f.mgr = registerRoutes(mux, deps, f.build(nil))
	t.Cleanup(func() { f.shutdown(t) })
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *bootFixture) call(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

func (f *bootFixture) mustCall(t *testing.T, method, path, body string, want int) []byte {
	t.Helper()
	status, raw := f.call(t, method, path, body)
	if status != want {
		t.Fatalf("%s %s = %d %s, want %d", method, path, status, raw, want)
	}
	return raw
}

// awaitArgvs reads the args every tab started in argvDir recorded, once n have.
func awaitArgvs(t *testing.T, argvDir string, n int) [][]string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		matches, _ := filepath.Glob(filepath.Join(argvDir, "*"))
		var out [][]string
		for _, m := range matches {
			if raw, err := os.ReadFile(m); err == nil && strings.HasSuffix(string(raw), "\n") {
				out = append(out, strings.Fields(string(raw)))
			}
		}
		if len(out) == n && len(matches) == n {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d complete argv records of %d files, want %d", len(out), len(matches), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTabRestore_survivesARestart(t *testing.T) {
	configDir, home := t.TempDir(), t.TempDir()

	// Boot 1: three tabs, the middle one's kiro-cli reporting a conversation over OSC 7577,
	// one pinned, a reorder and a split, then one poller pass and the production shutdown.
	b1 := boot(t, configDir, home, t.TempDir())
	if b1.restore {
		t.Fatal("boot 1 found a saved set in an empty config dir")
	}
	recordDir := plantRecord(t, home, resumeA, resumeA, "restored title")
	lock := plantStaleLock(t, recordDir)
	reporting := *b1.deps
	reporting.cmd = staticCmd("/bin/sh", "-c", osc7577Report(kiroLocalArgv(resumeA)...)+"exec cat")
	post := func() terminal.SessionInfo {
		var info terminal.SessionInfo
		if err := json.Unmarshal(b1.mustCall(t, http.MethodPost, terminal.SessionsPath, "", http.StatusCreated), &info); err != nil {
			t.Fatal(err)
		}
		return info
	}
	tabs := []terminal.SessionInfo{post()}
	reported, err := b1.mgr.CreateWith(terminal.CreateSpec{Build: newSessionBuilder(&reporting)(nil)})
	if err != nil {
		t.Fatal(err)
	}
	tabs = append(tabs, reported, post())
	waitRecord(t, b1.mgr, tabs[1].ID, "tab 1's report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })
	b1.mustCall(t, http.MethodPut, terminal.SessionsSubtreePath+string(tabs[2].ID)+"/pinned-title", `{"title":"pinned two"}`, http.StatusNoContent)
	b1.mustCall(t, http.MethodPut, terminal.SessionsSubtreePath+"order",
		`{"order":["`+string(tabs[2].ID)+`","`+string(tabs[0].ID)+`","`+string(tabs[1].ID)+`"]}`, http.StatusNoContent)
	b1.mustCall(t, http.MethodPut, terminal.SessionsSubtreePath+"layout",
		`{"open":true,"left":"`+string(tabs[1].ID)+`","right":"`+string(tabs[2].ID)+`","selected":"right","handle":0.3}`, http.StatusNoContent)
	b1.pollers.pass(b1.ctx, b1.mgr)
	newSessionShutdown(b1.cancel, b1.mgr)(context.Background())

	// Boot 2: a fresh store, routes and restorer over the same config dir and home.
	argvDir := t.TempDir()
	b2 := boot(t, configDir, home, argvDir)
	if !b2.restore || !b2.pending.Load() {
		t.Fatalf("boot 2 restore = %v pending = %v, want the saved set pending", b2.restore, b2.pending.Load())
	}
	if status, _ := b2.call(t, http.MethodGet, terminal.SessionsSubtreePath+"layout", ""); status != http.StatusServiceUnavailable {
		t.Errorf("GET layout before the restore = %d, want 503", status)
	}
	sweepStaleKiroLocks(b2.ctx, b2.pollers.titles.sessionsRoot)
	newTabRestorer(b2.pollers.titles, b2.deps.workDir, &b2.set, b2.build, b2.pending).
		run(b2.ctx, b2.mgr, func() bool { return true })
	if b2.pending.Load() {
		t.Fatal("pending still set after the restore")
	}

	var list []terminal.SessionInfo
	if err := json.Unmarshal(b2.mustCall(t, http.MethodGet, terminal.SessionsPath, "", http.StatusOK), &list); err != nil {
		t.Fatal(err)
	}
	aliases := make([]string, len(list))
	for i, info := range list {
		aliases[i] = info.Alias
	}
	if want := []string{tabs[2].Alias, tabs[0].Alias, resumeA}; !slices.Equal(aliases, want) {
		t.Fatalf("restored aliases in order = %v, want %v", aliases, want)
	}
	if list[0].PinnedTitle != "pinned two" {
		t.Errorf("restored pin = %q, want %q", list[0].PinnedTitle, "pinned two")
	}
	var layout terminal.PaneLayout
	if err := json.Unmarshal(b2.mustCall(t, http.MethodGet, terminal.SessionsSubtreePath+"layout", "", http.StatusOK), &layout); err != nil {
		t.Fatal(err)
	}
	if layout.Left == nil || *layout.Left != list[2].ID || layout.Right == nil || *layout.Right != list[0].ID ||
		layout.Selected != terminal.PaneRight || layout.Handle != 0.3 || !layout.Open {
		t.Errorf("restored layout = %+v, want the split over the resumed tab and the pinned one, right selected, handle 0.3", layout)
	}

	var resumed, freshChats int
	for _, argv := range awaitArgvs(t, argvDir, 3) {
		switch {
		case slices.Equal(argv, []string{"--tui", "--agent-engine=v3", "--resume-id", resumeA}):
			resumed++
		case slices.Equal(argv, []string{"--tui"}):
			freshChats++
		default:
			t.Errorf("a restored tab started with %v", argv)
		}
	}
	if resumed != 1 || freshChats != 2 {
		t.Errorf("restored %d resumes and %d fresh chats, want 1 and 2", resumed, freshChats)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Errorf("the stale .lock survived the restore (%v)", err)
	}
	// The restored tab's kiro-cli has not reported: its saved record maps it.
	b2.pollers.pass(b2.ctx, b2.mgr)
	for _, info := range b2.mgr.List() {
		if info.Alias == resumeA && info.Title != "restored title" {
			t.Errorf("resumed tab title = %q after one pass, want the record's", info.Title)
		}
	}
	if got := b2.pollers.titles.mappedSessions()[list[2].ID]; got != resumeA {
		t.Errorf("resumed tab mapped to %q, want %q", got, resumeA)
	}
}
