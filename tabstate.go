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

// tabStore writes the tab set to tabs.json for the session manager's save worker
// (terminal.WithSessionSetSave) and reads it back once at boot. Every method is safe on a
// nil store, which is the "no /config" verdict.
type tabStore struct {
	// write is filesafe.WriteFile with the store's options; a test replaces it.
	write     func(ctx context.Context, path string, data []byte) error
	dir, path string
	// last is the bytes last written or read, so a save writes only on change. The engine
	// calls save one at a time, and load runs before the manager exists.
	last []byte
	// keepFile is set by load when the file could be neither read, scrubbed nor moved
	// aside; overwriting it would lose it, so nothing is saved this run.
	keepFile bool
	// nonDurable is set once a write reported Durable=false, so that is logged once.
	nonDurable bool
}

// newTabStore returns the store for configDir, or nil when configDir is not a directory.
func newTabStore(configDir string) *tabStore {
	fi, err := os.Stat(configDir)
	if err != nil || !fi.IsDir() {
		return nil
	}
	s := &tabStore{dir: configDir, path: filepath.Join(configDir, tabsFileName)}
	s.write = s.writeFile
	return s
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
		parse := terminal.ParseSessionSet
		if !private {
			// Unread records cannot fail the parse, so the tabs and layout survive them.
			parse = terminal.ParseUntrustedSessionSet
		}
		set, err = parse(data)
	}
	if err != nil {
		s.moveAside(err)
		return terminal.SessionSet{}, false
	}
	if !private || set.UID == nil || *set.UID != processUID() {
		s.scrub(ctx, data, &set, private)
		return set, true
	}
	s.last = data
	return set, true
}

// scrub rewrites a file whose records were dropped, set being what is left, so a later
// chmod, chown or user change cannot resume them while no restore has saved yet. A scrub
// that cannot be written moves the file aside instead.
func (s *tabStore) scrub(ctx context.Context, data []byte, set *terminal.SessionSet, private bool) {
	if !private {
		slog.Warn("tabs.json is not private to this user; tabs restored with fresh chats",
			"path", s.path, "uid", processUID(),
			"hint", "the file must belong to the server's user with mode 0600; it is rewritten so, without its records")
	}
	clean, err := json.Marshal(set)
	if err == nil && private && bytes.Equal(clean, data) {
		s.last = data
		return
	}
	if err == nil {
		err = s.save(ctx, set)
	}
	if err == nil || ctx.Err() != nil {
		return
	}
	aside := s.path + ".unreadable"
	if rerr := os.Rename(s.path, aside); rerr != nil {
		s.keepFile = true
		slog.Error("tabs.json could not be rewritten without its records nor moved aside; tabs are not saved this run",
			"path", s.path, "error", err, "rename_error", rerr)
		return
	}
	slog.Warn("tabs.json could not be rewritten without its records; moved aside",
		"path", s.path, "error", err, "hint", "the tabs still come back; the next save writes a fresh "+tabsFileName)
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

// moveAside renames an unreadable tabs.json (the link itself, for a symlink) so a save
// cannot overwrite it; when even that fails nothing is saved this run.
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

// managerOptions has the session manager keep tabs.json saved, with pending, the set load
// read, kept whole until its restore starts; nil saves nothing.
func (s *tabStore) managerOptions(pending *terminal.SessionSet) []terminal.ManagerOption {
	if s == nil || s.keepFile {
		return nil
	}
	save := func(ctx context.Context, set terminal.SessionSet) error { return s.save(ctx, &set) }
	opts := []terminal.ManagerOption{terminal.WithSessionSetSave(save, nil)}
	if pending != nil {
		opts = append(opts, terminal.WithPendingRestore(pending))
	}
	return opts
}

// save writes set unless it equals what tabs.json holds. Each entry carries its tab's OSC
// 7577 record, which names the conversation the restorer resumes; no resume token is
// stored. An error leaves the change unpublished, and the engine retries it.
func (s *tabStore) save(ctx context.Context, set *terminal.SessionSet) error {
	data, err := json.Marshal(set)
	if err != nil {
		return err
	}
	if bytes.Equal(data, s.last) {
		return nil
	}
	if err := s.write(ctx, s.path, data); err != nil {
		return err
	}
	s.last = data
	return nil
}

// writeFile is the store's write: atomic, owner-only and bounded.
func (s *tabStore) writeFile(ctx context.Context, path string, data []byte) error {
	res, err := filesafe.WriteFile(ctx, path, data,
		filesafe.WithMode(0o600), filesafe.WithMaxBytes(terminal.MaxSessionSetBytes))
	if err == nil && !res.Durable && !s.nonDurable {
		// The rename landed, so a killed server keeps it; only a power cut can lose it.
		s.nonDurable = true
		slog.Warn("tabs.json: this volume cannot sync the directory; a power cut may lose the last save", "path", path)
	}
	return err
}
