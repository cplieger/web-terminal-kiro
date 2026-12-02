package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// tabsFileName is the saved tab set under /config. It holds no tab id: a tab id is the
// /ws attach capability, while the kiro-cli session id it carries grants nothing.
const tabsFileName = "tabs.json"

// tabsStaleTempAge is how old a filesafe temp beside tabs.json must be before load
// reclaims it: far beyond the one small write this store ever has in flight.
const tabsStaleTempAge = time.Hour

// sessionSetCapturer is what persist needs from the session manager.
type sessionSetCapturer interface {
	CaptureSessionSet(func(terminal.SessionInfo) string) terminal.SessionSet
}

var _ sessionSetCapturer = (*terminal.SessionManager)(nil)

// tabStore saves the tab set to tabs.json and reads it back once at boot. Every method is
// safe on a nil store, which is the "no /config" verdict.
type tabStore struct {
	// wake carries kick to watch.
	wake      chan struct{}
	dir, path string
	// last is the bytes last written or read, so a save writes only on change. Guarded by
	// mu once the pollers start.
	last []byte
	// mu orders the saves of the poller, watch and flush.
	mu sync.Mutex
	// armed stays false until the restore finished: a save before that would replace the
	// stored set with a partial one.
	armed atomic.Bool
	// keepFile is set by load, before any arm, when the file could be neither read nor
	// moved aside; overwriting it would lose it, so arm is then a no-op for this run.
	keepFile bool
	// failing is whether the last write failed. Guarded by mu.
	failing bool
	// flushed is set by flush: the shutdown ended the set, so no later save may run.
	// Guarded by mu.
	flushed bool
}

// newTabStore returns the store for configDir, or nil when configDir is not a directory.
func newTabStore(configDir string) *tabStore {
	fi, err := os.Stat(configDir)
	if err != nil || !fi.IsDir() {
		return nil
	}
	return &tabStore{
		dir: configDir, path: filepath.Join(configDir, tabsFileName),
		wake: make(chan struct{}, 1),
	}
}

// load reads the saved set. ok is false when there is nothing to restore: no file, a
// cancelled ctx, or a file that is unreadable or invalid, which is moved to
// tabs.json.unreadable so the next save starts fresh and the bytes stay recoverable.
func (s *tabStore) load(ctx context.Context) (terminal.SessionSet, bool) {
	if s == nil {
		return terminal.SessionSet{}, false
	}
	// A SIGKILL between a filesafe create and its rename leaves a temp here, and the
	// next write picks a new name, so without the sweep they accumulate.
	swept, err := filesafe.CleanupStaleTemps(ctx, s.dir, tabsStaleTempAge, filesafe.WithRecursive(false))
	if (err != nil || swept.Failed > 0) && ctx.Err() == nil {
		slog.Warn("tabs.json: stale temp sweep incomplete", "dir", s.dir, "failed", swept.Failed, "error", err)
	}
	data, private, err := readPrivateFile(ctx, s.path, terminal.MaxSessionSetBytes)
	if errors.Is(err, fs.ErrNotExist) || ctx.Err() != nil {
		return terminal.SessionSet{}, false
	}
	set := terminal.SessionSet{}
	if err == nil {
		set, err = terminal.ParseSessionSet(data)
	}
	if err != nil {
		s.moveAside(err)
		return terminal.SessionSet{}, false
	}
	if !private {
		// last stays nil so the first save rewrites the file as 0600 without its records,
		// even when the tabs come back unchanged: else a later chmod would trust them again.
		dropRecords(&set, s.path)
		return set, true
	}
	if s.last, err = json.Marshal(set); err != nil {
		s.last = nil
	}
	return set, true
}

// processUID is the user a tabs.json must belong to before its records are trusted.
var processUID = os.Geteuid

// readPrivateFile reads path as readSmallFile does and reports, from the opened descriptor,
// whether this process's user owns it and no other account can read or write it: a record
// holds the argv kiro-cli reported.
func readPrivateFile(ctx context.Context, path string, limit int) (data []byte, private bool, err error) {
	f, fi, err := filesafe.OpenRegularNoFollow(path)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }() // read-only
	st, ok := fi.Sys().(*syscall.Stat_t)
	private = ok && int64(st.Uid) == int64(processUID()) && fi.Mode().Perm()&0o077 == 0
	data, err = filesafe.ReadBoundedFile(ctx, f, int64(limit))
	return data, private, err
}

// dropRecords keeps set's tabs and layout but none of its records: another account could
// have written them, and a record is a command the restore runs without asking.
func dropRecords(set *terminal.SessionSet, path string) {
	for i := range set.Sessions {
		set.Sessions[i].ProgramResume = nil
	}
	slog.Warn("tabs.json is not private to this user; tabs restored with fresh chats",
		"path", path, "uid", processUID(),
		"hint", "the file must belong to the server's user with mode 0600; the next save rewrites it so")
}

// moveAside renames an unreadable tabs.json (the link itself, for a symlink) so a save
// cannot overwrite it; when even that fails the store refuses to arm.
func (s *tabStore) moveAside(readErr error) {
	aside := s.path + ".unreadable"
	if err := os.Rename(s.path, aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.keepFile = true
		slog.Error("tabs.json unreadable and could not be moved aside; tabs are not saved this run",
			"path", s.path, "error", readErr, "rename_error", err)
		return
	}
	slog.Warn("tabs.json unreadable; no tabs restored",
		"path", s.path, "error", readErr,
		"hint", "the file was moved to "+aside+" and the next save writes a fresh "+tabsFileName)
}

// arm lets persist write, unless load found a file it could not move aside, and has watch
// save at once.
func (s *tabStore) arm() {
	if s == nil || s.keepFile {
		return
	}
	s.armed.Store(true)
	s.kick()
}

// kick has watch save the live set. It never blocks, so a tab's OSC 7577 change callback
// can call it.
func (s *tabStore) kick() {
	if s == nil {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// watch saves the live set after each kick until ctx is cancelled. A record change reaches
// the file at once instead of on the next poll, so a crash between polls cannot leave a
// cleared or replaced conversation in it.
func (s *tabStore) watch(ctx context.Context, mgr sessionSetCapturer) {
	if s == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
			s.persist(ctx, mgr)
		}
	}
}

// persist saves the live set when it changed. Each entry carries its tab's OSC 7577 record,
// which names the conversation the restorer resumes; no resume token is stored.
func (s *tabStore) persist(ctx context.Context, mgr sessionSetCapturer) {
	if s == nil || !s.armed.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flushed {
		return
	}
	set := mgr.CaptureSessionSet(nil)
	// A save after cancelBase that flush did not stop (the store armed after flush ran) must
	// not write the set mgr.ShutdownCapture is emptying.
	if ctx.Err() != nil {
		return
	}
	s.saveLocked(ctx, &set)
}

// flush saves set, the one the shutdown ended, and stops every later save, so the file
// holds the records as they stood at shutdown, not as the last poll saw them.
func (s *tabStore) flush(ctx context.Context, set *terminal.SessionSet) {
	if s == nil || !s.armed.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flushed {
		return
	}
	s.flushed = true
	s.saveLocked(ctx, set)
}

func (s *tabStore) saveLocked(ctx context.Context, set *terminal.SessionSet) {
	data, err := json.Marshal(set)
	if err == nil && bytes.Equal(data, s.last) {
		return
	}
	if err == nil {
		_, err = filesafe.WriteFile(ctx, s.path, data,
			filesafe.WithMode(0o600), filesafe.WithMaxBytes(terminal.MaxSessionSetBytes))
	}
	s.recordWrite(ctx, data, err)
}

// recordWrite logs a failed save once per failing run (Debug after that) and leaves last
// alone so the next pass retries; a save that lands after failures says so.
func (s *tabStore) recordWrite(ctx context.Context, data []byte, err error) {
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		level := slog.LevelWarn
		if s.failing {
			level = slog.LevelDebug
		}
		s.failing = true
		slog.Log(ctx, level, "tabs.json write failed; the last saved tabs stay on disk", "path", s.path, "error", err)
		return
	}
	s.last = data
	if s.failing {
		s.failing = false
		slog.Info("tabs.json written again", "path", s.path)
	}
}
