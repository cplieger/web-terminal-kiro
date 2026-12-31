package kiro

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
	"github.com/cplieger/web-terminal-kiro/internal/testchild"
)

const (
	resumeA = "sess_47400f57-1c2d-4e5f-8a9b-00000000000a"
	resumeB = "sess_47400f57-1c2d-4e5f-8a9b-00000000000b"

	tabsFileName = "tabs"
)

var (
	shellQuote      = testchild.Quote
	writeExecutable = testchild.WriteProgram
)

// routeDeps is what the app around this package decides about a tab. The app's own way to
// build one is tested from outside, in the root of the repository.
type routeDeps struct {
	cmd             func() []string
	sessionEnv      func() []string
	restoring       func() bool
	sessionActivity func(terminal.SessionID) terminal.SessionActivity
	managerOptions  []terminal.ManagerOption
	workDir         string
}

func newTestDeps(bool) *routeDeps {
	return &routeDeps{
		cmd: staticCmd("/bin/cat"), restoring: func() bool { return false }, sessionEnv: func() []string { return nil },
		sessionActivity: func(terminal.SessionID) terminal.SessionActivity { return terminal.SessionActivity{} },
	}
}

func staticCmd(argv ...string) func() []string { return func() []string { return argv } }

func newSessionBuilder(d *routeDeps) func(*Restored) func(terminal.SessionID) *terminal.Handler {
	return func(r *Restored) func(terminal.SessionID) *terminal.Handler {
		return func(terminal.SessionID) *terminal.Handler {
			env := (&Install{env: d.sessionEnv}).Env()
			return terminal.NewHandler(r.Argv(d.cmd()), append(r.Options(env), terminal.WithWorkDir(d.workDir))...)
		}
	}
}

func newManager(d *routeDeps) *terminal.SessionManager {
	return terminal.NewSessionManager(newSessionBuilder(d)(nil), append([]terminal.ManagerOption{
		terminal.WithSessionActivity(d.sessionActivity),
		terminal.WithReady(func() *terminal.NotReady {
			if d.restoring() {
				return &terminal.NotReady{Restoring: true}
			}
			return nil
		}),
	}, d.managerOptions...)...)
}

// mustStartSession opens one tab by d.
func mustStartSession(t *testing.T, d *routeDeps) (*terminal.SessionManager, terminal.SessionID) {
	t.Helper()
	mgr := newManager(d)
	t.Cleanup(func() { shutdownManager(t, mgr) })
	id, err := mgr.Create()
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return mgr, id
}

func newTabRestorer(titles *sessionTitleSync, workDir string, set *terminal.SessionSet,
	build func(*Restored) func(terminal.SessionID) *terminal.Handler, pending *atomic.Bool,
) *Restorer {
	return (&Watch{titles: titles}).NewRestorer(workDir, set, build, pending)
}

// tabStore keeps the tabs in a file, as the app keeps them in its store.
type tabStore struct {
	write func(ctx context.Context, path string, data []byte) error
	path  string
}

func newTabStore(dir, name string) *tabStore {
	return &tabStore{path: filepath.Join(dir, name), write: func(_ context.Context, path string, data []byte) error {
		if err := os.WriteFile(path+".new", data, 0o600); err != nil {
			return err
		}
		return os.Rename(path+".new", path)
	}}
}

func (s *tabStore) load(context.Context) (terminal.SessionSet, bool) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return terminal.SessionSet{}, false
	}
	set, err := terminal.ParseSessionSet(raw)
	return set, err == nil
}

func (s *tabStore) managerOptions(pending *terminal.SessionSet) []terminal.ManagerOption {
	o := []terminal.ManagerOption{terminal.WithSessionSetSave(func(ctx context.Context, set terminal.SessionSet) error {
		raw, err := json.Marshal(set)
		if err != nil {
			return err
		}
		return s.write(ctx, s.path, raw)
	}, nil)}
	if pending != nil {
		o = append(o, terminal.WithPendingRestore(pending))
	}
	return o
}

func readSavedSet(t *testing.T, path string) terminal.SessionSet {
	t.Helper()
	set, err := terminal.ParseSessionSet(mustReadFile(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func encodeSet(t *testing.T, set terminal.SessionSet) []byte {
	t.Helper()
	raw, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// bootFixture is one run of a server over the folders of a test.
type bootFixture struct {
	pollers *Watch
	deps    *routeDeps
	mgr     *terminal.SessionManager
	store   *tabStore
	build   func(*Restored) func(terminal.SessionID) *terminal.Handler
	pending *atomic.Bool
	set     terminal.SessionSet
	cancel  context.CancelFunc
	ctx     context.Context
	wmu     sync.Mutex // with dead, it lets kill stop every later write
	dead    bool
	restore bool
}

// kill is the server dying where it stands: no save lands after it, and the sweeps stop.
func (f *bootFixture) kill() {
	f.wmu.Lock()
	f.dead = true
	f.wmu.Unlock()
	f.cancel()
}

// boot wires one run. The command of each tab writes its arguments into argvDir.
func boot(t *testing.T, stateDir, home, argvDir string) *bootFixture {
	t.Helper()
	f := &bootFixture{pending: new(atomic.Bool), store: newTabStore(stateDir, tabsFileName), deps: newTestDeps(true)}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	t.Cleanup(f.cancel)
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
	f.pollers = NewWatch(home, f.pending.Load)
	f.pending.Store(f.restore && len(f.set.Sessions) > 0)
	f.deps.restoring = f.pending.Load
	f.deps.cmd = staticCmd("/bin/sh", "-c", `printf '%s\n' "$@" >"`+argvDir+`/$$"; exec cat`, "sh", "--tui")
	var pending *terminal.SessionSet
	if f.pending.Load() {
		pending = &f.set
	}
	f.deps.managerOptions = f.store.managerOptions(pending)
	f.build = newSessionBuilder(f.deps)
	f.mgr = newManager(f.deps)
	t.Cleanup(func() { shutdownManager(t, f.mgr) })
	return f
}

// awaitArgvs reads the arguments that every tab started in argvDir has written, once n have.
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

// shutdownManager ends every tab. Its budget is far above the engine's own, so that a failure
// means a real hang.
func shutdownManager(t *testing.T, mgr *terminal.SessionManager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := mgr.Shutdown(ctx); err != nil {
		t.Errorf("SessionManager.Shutdown = %v", err)
	}
}

func shutdownHandler(t *testing.T, h *terminal.Handler) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.Shutdown(ctx); err != nil {
		t.Errorf("Handler.Shutdown = %v", err)
	}
}

// catManager is a manager whose tabs run /bin/cat.
func catManager(t *testing.T) *terminal.SessionManager {
	t.Helper()
	mgr := newManager(newTestDeps(true))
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

func listed(t *testing.T, mgr *terminal.SessionManager, id terminal.SessionID) terminal.SessionInfo {
	t.Helper()
	all := mgr.List()
	i := slices.IndexFunc(all, func(s terminal.SessionInfo) bool { return s.ID == id })
	if i < 0 {
		t.Fatalf("tab %s is not listed", terminal.LogID(id))
	}
	return all[i]
}

// readMarkerWithin waits until the file at path, which a tab's program writes, has minBytes.
func readMarkerWithin(t *testing.T, path string, minBytes int, what string) []byte {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(path)
		if err == nil && len(b) >= minBytes {
			return b
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child did not %s (%q holds %d bytes, %v)", what, path, len(b), err)
		}
	}
}

func readSavedSetIfAny(t *testing.T, path string) terminal.SessionSet {
	t.Helper()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return terminal.SessionSet{}
	}
	return readSavedSet(t, path)
}

// TestMain lets this test binary be the program that a tab's start calls to look at the saved
// conversation, the one that kiro-cli starts for its Node.js, and the kiro-cli of fakeKiroCLI.
func TestMain(m *testing.M) {
	switch {
	case Launching():
		os.Exit(Launch(os.Stderr))
	case len(os.Args) == 2 && os.Args[1] == ResumeCheckArg:
		os.Exit(ResumeCheck())
	case len(os.Args) > 1 && os.Args[1] == fakeKiroCLIArg:
		os.Exit(runFakeKiroCLI(os.Getenv(fakeKiroCLIHomeKey), os.Getenv(fakeKiroCLIListKey), os.Args[2:]))
	}
	os.Exit(m.Run())
}
