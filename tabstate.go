package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
	"golang.org/x/sys/unix"
)

// tabsFileName is the saved tab set under /config. It holds no tab id: a tab id is the
// /ws attach capability, while the kiro-cli session id it carries grants nothing.
const tabsFileName = "tabs.json"

// tabsStaleTempAge is how old a filesafe temp beside tabs.json must be before load
// reclaims it: far beyond the one small write this store ever has in flight.
const tabsStaleTempAge = time.Hour

// tabsAsideLimit bounds the numbered names moveAside tries, tabs.json.unreadable,
// tabs.json.unreadable.1 and on: each holds an earlier bad boot's bytes.
const tabsAsideLimit = 100

// errTabsKept is the save error of a store that keeps tabs.json as load found it.
var errTabsKept = errors.New("tabs.json is kept as found this run: it could be neither rewritten nor moved aside")

// tabStore writes the tab set to tabs.json for the session manager's save worker
// (terminal.WithSessionSetSave) and reads it back once at boot. Every method is safe on a
// nil store, which is the "no /config" verdict.
type tabStore struct {
	// write is filesafe.WriteFile with the store's options, and rename renameNoReplace;
	// a test replaces them.
	write     func(ctx context.Context, path string, data []byte) error
	rename    func(from, to string) error
	dir, path string
	// last is the bytes last written or read, nil after a failed write, so a save writes
	// only on change. The engine calls save one at a time, and load runs before the
	// manager exists.
	last []byte
	// keepFile is set by load when the file could be neither read or scrubbed nor moved
	// aside; overwriting it would lose it, so no save writes this run.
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
	s := &tabStore{dir: configDir, path: filepath.Join(configDir, tabsFileName), rename: renameNoReplace}
	s.write = s.writeFile
	return s
}

// load reads the saved set. ok is false when there is nothing to restore: no file, a
// cancelled ctx, or a file that is unreadable or invalid, which is moved to a free
// tabs.json.unreadable name so the next save starts fresh and the bytes stay recoverable.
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
		if err := s.scrub(ctx, data, &set, private); err != nil {
			return terminal.SessionSet{}, false
		}
		return set, true
	}
	s.last = data
	return set, true
}

// scrub rewrites a file whose records were dropped, set being what is left, so a later
// chmod, chown or user change cannot resume them while no restore has saved yet. A scrub
// that cannot be written moves the file aside instead, and one that can do neither keeps
// it, restoring the tabs with saves refused. Its error is ctx's when ctx ended first: the
// file is then kept and nothing restored.
func (s *tabStore) scrub(ctx context.Context, data []byte, set *terminal.SessionSet, private bool) error {
	if !private {
		slog.Warn("tabs.json is not private to this user; tabs restored with fresh chats",
			"path", s.path, "uid", processUID(),
			"hint", "the file must belong to the server's user with mode 0600; it is rewritten so, without its records")
	}
	clean, err := json.Marshal(set)
	if err == nil && private && bytes.Equal(clean, data) {
		s.last = data
		return nil
	}
	if err == nil {
		err = s.save(ctx, set)
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		s.keepFile = true
		return ctx.Err()
	}
	aside, rerr := s.moveAsideName()
	if errors.Is(rerr, fs.ErrNotExist) {
		slog.Warn("tabs.json could not be rewritten without its records and is gone",
			"path", s.path, "error", err, "hint", "the tabs still come back; the next save writes a fresh "+tabsFileName)
		return nil
	}
	if rerr != nil {
		s.keepFile = true
		slog.Error("tabs.json could not be rewritten without its records nor moved aside; tabs restored, but nothing is saved this run",
			"path", s.path, "error", err, "rename_error", rerr,
			"hint", "closing a tab answers 503; a tab restored from the file returns at the next start, one opened this run does not; fix /config and restart")
		return nil
	}
	slog.Warn("tabs.json could not be rewritten without its records; moved aside",
		"path", s.path, "aside", aside, "error", err, "hint", "the tabs still come back; the next save writes a fresh "+tabsFileName)
	return nil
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
// cannot overwrite it; when even that fails nothing is saved this run. A file already
// gone leaves nothing to protect.
func (s *tabStore) moveAside(readErr error) {
	aside, err := s.moveAsideName()
	if errors.Is(err, fs.ErrNotExist) {
		slog.Warn("tabs.json unreadable and gone before it could be moved aside; no tabs restored",
			"path", s.path, "error", readErr)
		return
	}
	if err != nil {
		s.keepFile = true
		slog.Error("tabs.json unreadable and could not be moved aside; tabs are not saved this run",
			"path", s.path, "error", readErr, "rename_error", err)
		return
	}
	slog.Warn("tabs.json unreadable; no tabs restored",
		"path", s.path, "error", readErr, "aside", aside,
		"hint", "the file was moved to "+aside+" and the next save writes a fresh "+tabsFileName)
}

// moveAsideName renames tabs.json to the first free tabs.json.unreadable name, never
// over an earlier one, and returns that name.
func (s *tabStore) moveAsideName() (string, error) {
	base := s.path + ".unreadable"
	for i := range tabsAsideLimit {
		aside := base
		if i > 0 {
			aside = fmt.Sprintf("%s.%d", base, i)
		}
		err := s.rename(s.path, aside)
		if !errors.Is(err, fs.ErrExist) {
			return aside, err
		}
	}
	return "", fmt.Errorf("%s through %s.%d all exist", base, base, tabsAsideLimit-1)
}

// renameNoReplace renames from to to, failing with fs.ErrExist when to exists. A
// filesystem without RENAME_NOREPLACE (renameat2(2): EINVAL) gets a hard link and an
// unlink instead, which link(2) also never lets replace to.
func renameNoReplace(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		return linkThenRemove(os.Link, from, to)
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

// linkThenRemove is renameNoReplace's fallback: link(2) does not follow a symlink, so
// the link itself moves. A filesystem without hard links gets reserveThenRename.
func linkThenRemove(link func(oldname, newname string) error, from, to string) error {
	err := link(from, to)
	if err == nil {
		return os.Remove(from)
	}
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	return reserveThenRename(from, to)
}

// reserveThenRename creates to exclusively, then renames from over that reservation, so a
// name another process created first fails with fs.ErrExist and is never replaced. The
// reservation is a directory when from is one: rename(2) puts a directory only over an
// empty directory, and anything else only over a non-directory.
func reserveThenRename(from, to string) error {
	fi, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		err = os.Mkdir(to, 0o700)
	} else {
		var f *os.File
		if f, err = os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
			err = f.Close()
		}
	}
	if err != nil {
		return err
	}
	mine, err := os.Lstat(to)
	if err == nil {
		// os.Rename refuses any directory destination, the empty reservation included.
		if err = syscall.Rename(from, to); err == nil {
			return nil
		}
		err = &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	if cur, lerr := os.Lstat(to); lerr == nil && mine != nil && os.SameFile(mine, cur) {
		_ = os.Remove(to) // our empty reservation; the error is the rename's
	}
	return err
}

// managerOptions has the session manager keep tabs.json saved, with pending, the set load
// read, kept whole until its restore starts; nil saves nothing. A kept file restoring
// tabs gets a saver whose every save fails, so closing any tab answers 503: a tab the
// file holds returns at the next start, one opened this run does not.
func (s *tabStore) managerOptions(pending *terminal.SessionSet) []terminal.ManagerOption {
	if s == nil || s.keepFile && pending == nil {
		return nil
	}
	save := func(ctx context.Context, set terminal.SessionSet) error { return s.save(ctx, &set) }
	if s.keepFile {
		save = func(context.Context, terminal.SessionSet) error { return errTabsKept }
	}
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
		// A failed write may still have installed its bytes, so no set is known on disk.
		s.last = nil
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
