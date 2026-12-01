package main

import (
	"context"
	"errors"
	"log/slog"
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
	build   func(*restoredConversation) func(terminal.SessionID) *terminal.Handler
	pending *atomic.Bool   // the create gate's verdict; cleared once the restore finished
	owner   map[string]int // kiro session id -> the one index allowed to resume it
	set     terminal.SessionSet
	warned  bool // the store-unreadable Warn was emitted; restorer goroutine only
}

func newTabRestorer(titles *sessionTitleSync, set *terminal.SessionSet,
	build func(*restoredConversation) func(terminal.SessionID) *terminal.Handler,
	pending *atomic.Bool,
) *tabRestorer {
	return &tabRestorer{
		titles: titles, build: build, set: *set, pending: pending,
		owner: resumeOwners(set.Sessions),
	}
}

// resumeOwners maps each kiro conversation to the one entry allowed to resume it. The entry
// whose address already names the conversation owns it, then the earliest: an old
// bookmark expects that tab, and order alone would let a duplicate take it.
func resumeOwners(entries []terminal.SessionSetEntry) map[string]int {
	owner := make(map[string]int)
	for i, e := range entries {
		if conv, ok := kiroConversation(e.ProgramResume); ok && e.Alias == conv.id {
			owner[conv.id] = i
		}
	}
	for i, e := range entries {
		if conv, ok := kiroConversation(e.ProgramResume); ok {
			if _, held := owner[conv.id]; !held {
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
	fresh := terminal.CreateSpec{Build: r.build(nil), PinnedTitle: e.PinnedTitle}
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
	if r.owner[conv.id] != i {
		// kiro-cli 3.6.0+ exits a second TUI on a conversation open in another tab, so a
		// duplicate would come back crashed.
		slog.Info("tab restore: a second tab held the same kiro session; not restored", "kiro_session", conv.id)
		return terminal.CreateSpec{}, false
	}
	if !conv.cloud && !r.recordMayExist(ctx, conv.id) {
		return fresh, true
	}
	restored := &restoredConversation{rec: *e.ProgramResume, conv: conv}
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
