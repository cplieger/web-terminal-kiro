package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// tabRestoreReadyPoll is how often the restorer re-checks that kiro-cli is installed and
// the tools converged, the two conditions the create gate also waits on.
const tabRestoreReadyPoll = 500 * time.Millisecond

// sessionRestorer is what the restorer needs from the session manager.
type sessionRestorer interface {
	RestoreSessionSet(context.Context, *terminal.SessionSet, terminal.RestorePlan) (terminal.RestoreResult, error)
}

var _ sessionRestorer = (*terminal.SessionManager)(nil)

// tabRestorer brings back the tabs tabs.json held, each resuming the kiro-cli conversation
// its saved OSC 7577 record names when that conversation still exists.
type tabRestorer struct {
	titles  *sessionTitleSync
	workDir string // the directory every tab starts in
	build   func(*restoredTab) func(terminal.SessionID) *terminal.Handler
	pending *atomic.Bool // the create gate's verdict; cleared once the restore finished
	// owner maps a kiro session id to the one index allowed to resume it, elected at the
	// first plan that sees a record; resumable says which indexes can.
	owner     map[string]int
	resumable map[int]bool
	set       terminal.SessionSet
	warned    bool // the store-unreadable Warn was emitted; restorer goroutine only
}

func newTabRestorer(titles *sessionTitleSync, workDir string, set *terminal.SessionSet,
	build func(*restoredTab) func(terminal.SessionID) *terminal.Handler,
	pending *atomic.Bool,
) *tabRestorer {
	return &tabRestorer{titles: titles, workDir: workDir, build: build, set: *set, pending: pending}
}

// elect sets which entries can resume, then their conversations' owners.
func (r *tabRestorer) elect(ctx context.Context) {
	r.resumable = make(map[int]bool)
	local := make(map[string]bool)
	for i, e := range r.set.Sessions {
		conv, ok := kiroConversation(e.ProgramResume)
		if !ok {
			continue
		}
		if !inWorkDir(e.ProgramResume.Cwd, r.workDir) {
			slog.Info("tab restore: stored record ran outside the work directory; restored with a fresh chat", "index", i)
			continue
		}
		if _, seen := local[conv.id]; !conv.cloud && !seen {
			local[conv.id] = r.recordMayExist(ctx, conv.id)
		}
		r.resumable[i] = conv.cloud || local[conv.id]
	}
	r.owner = resumeOwners(r.set.Sessions, r.resumable)
}

// inWorkDir reports whether cwd, a record's directory, is workDir, where every tab starts:
// the record named none, or it resolves there. A conversation resumed anywhere else would
// run its tools against another tree than the one it worked on.
func inWorkDir(cwd, workDir string) bool {
	if cwd == "" || filepath.Clean(cwd) == filepath.Clean(workDir) {
		return true
	}
	got, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return false
	}
	want, err := filepath.EvalSymlinks(workDir)
	return err == nil && got == want
}

// resumeOwners maps each kiro conversation to the one resumable entry allowed to resume it:
// the entry whose address already names it, then the earliest. An old bookmark expects that
// tab, order alone would let a duplicate take it, and an entry whose local record is gone
// would hold the id while it opens fresh.
func resumeOwners(entries []terminal.SessionSetEntry, resumable map[int]bool) map[string]int {
	owner := make(map[string]int)
	for _, byAlias := range []bool{true, false} {
		for i, e := range entries {
			conv, _ := kiroConversation(e.ProgramResume)
			if _, held := owner[conv.id]; resumable[i] && !held && (!byAlias || e.Alias == conv.id) {
				owner[conv.id] = i
			}
		}
	}
	return owner
}

// run waits until ready, restores the set, then arms store and clears pending. A ctx
// cancelled or a manager shut down first leaves both alone: shutdown is under way and the
// file must keep the pre-shutdown set.
func (r *tabRestorer) run(ctx context.Context, mgr sessionRestorer, ready func() bool, store *tabStore) {
	if !waitReady(ctx, ready) {
		return
	}
	res, err := mgr.RestoreSessionSet(ctx, &r.set, r.plan)
	if ctx.Err() != nil || errors.Is(err, terminal.ErrManagerClosed) {
		return
	}
	if err != nil {
		slog.Error("tab restore: restore did not run", "error", err)
	}
	if len(res.Restored) == 0 && res.Failed > 0 {
		// Arming would overwrite the saved set with this run's empty one, losing every tab
		// to a failure that may be gone at the next boot.
		slog.Error("tab restore: no tab could be started; tabs.json kept for the next boot", "failed", res.Failed)
	} else {
		store.arm()
	}
	r.pending.Store(false)
}

// waitReady polls ready until it reports true, or ctx ends (false).
func waitReady(ctx context.Context, ready func() bool) bool {
	if ready() {
		return true
	}
	t := time.NewTicker(tabRestoreReadyPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			if ready() {
				return true
			}
		}
	}
}

// plan is the terminal.RestorePlan: what each stored tab comes back as.
func (r *tabRestorer) plan(ctx context.Context, i int, e terminal.SessionSetEntry) (terminal.CreateSpec, bool) {
	// A fresh chat keeps its address unless that named a conversation it no longer holds.
	fresh := terminal.CreateSpec{Build: r.build(&restoredTab{}), PinnedTitle: e.PinnedTitle}
	if !validKiroCloudID(e.Alias) {
		fresh.Alias = e.Alias
	}
	conv, ok := kiroConversation(e.ProgramResume)
	if !ok {
		if e.ProgramResume != nil {
			slog.Info("tab restore: stored record names no kiro-cli conversation; restored with a fresh chat", "index", i)
		}
		return fresh, true
	}
	if r.owner == nil {
		r.elect(ctx)
	}
	if !r.resumable[i] {
		return fresh, true
	}
	if r.owner[conv.id] != i {
		// kiro-cli 3.6.0+ exits a second TUI on a conversation open in another tab, so a
		// duplicate would come back crashed.
		slog.Info("tab restore: a second tab held the same kiro session; not restored", "kiro_session", conv.id)
		return terminal.CreateSpec{}, false
	}
	restored := &restoredTab{rec: *e.ProgramResume, conv: &conv}
	return terminal.CreateSpec{Build: r.build(restored), Alias: conv.id, PinnedTitle: e.PinnedTitle}, true
}

// recordMayExist reports whether kiroID's local record exists or could not be ruled out.
// A remote conversation has no local record to check.
func (r *tabRestorer) recordMayExist(ctx context.Context, kiroID string) bool {
	dir, state := r.titles.sessionRecord(ctx, kiroID)
	switch state {
	case recordMissing:
		// kiro-cli refuses an id it cannot find ("Failed to find session with id ...") and
		// exits 1: the check saves a tab that would only show that error.
		slog.Info("tab restore: kiro session record missing; restored with a fresh chat", "kiro_session", kiroID)
		return false
	case recordUnknown:
		// A transient EACCES must not turn every conversation into a fresh chat and then
		// save that over tabs.json.
		if dir != "" {
			slog.Info("tab restore: kiro session record unreadable; resuming without the record check",
				"kiro_session", kiroID)
		} else if !r.warned {
			r.warned = true
			slog.Warn("tab restore: kiro session store unreadable; resuming without the record check",
				"dir", r.titles.sessionsRoot)
		}
	case recordPresent:
	}
	return true
}
