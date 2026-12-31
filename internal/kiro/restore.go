package kiro

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/kirocli"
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

// Restorer brings back the tabs the store held, each resuming the kiro-cli conversation
// its saved OSC 7577 record names when that conversation still exists.
type Restorer struct {
	titles  *sessionTitleSync
	workDir string // the directory every tab starts in
	build   func(*Restored) func(terminal.SessionID) *terminal.Handler
	pending *atomic.Bool // the create gate's verdict; cleared once the restore finished
	// resumed maps a conversation to the index planned to resume it, and aliased an id to the
	// index planned under it as its address.
	resumed map[kiroResume]int
	aliased map[string]int
	// verdict is each index's record check, made at the first plan that sees a record;
	// record is a local resume's session.json.
	verdict map[int]resumeVerdict
	record  map[int]string
	set     terminal.SessionSet
	warned  bool // the store-unreadable Warn was emitted; restorer goroutine only
}

// NewRestorer is the Restorer of set, whose tabs start in workDir as build makes them. It clears
// pending once they are back.
func (p *Watch) NewRestorer(workDir string, set *terminal.SessionSet,
	build func(*Restored) func(terminal.SessionID) *terminal.Handler,
	pending *atomic.Bool,
) *Restorer {
	return &Restorer{titles: p.titles, workDir: workDir, build: build, set: *set, pending: pending}
}

// resumeVerdict is what the record check decided for one entry.
type resumeVerdict uint8

const (
	verdictFresh resumeVerdict = iota
	verdictResume
	// verdictDefer: the local store or record could not be read, so the entry is kept for a
	// next start.
	verdictDefer
)

// elect decides each entry's verdict.
func (r *Restorer) elect(ctx context.Context) {
	r.verdict = make(map[int]resumeVerdict)
	r.record = make(map[int]string)
	r.resumed = make(map[kiroResume]int)
	r.aliased = make(map[string]int)
	type check struct {
		rec string
		v   resumeVerdict
	}
	local := make(map[string]check)
	for i, e := range r.set.Sessions {
		conv, ok := kiroConversation(e.ProgramResume)
		if !ok {
			continue
		}
		if !inWorkDir(e.ProgramResume.Cwd, r.workDir) {
			slog.Info("tabs.restore.other_folder", "detail", "The conversation of this tab ran in another folder, so the tab begins with a new one.", "index", i)
			continue
		}
		if conv.cloud {
			r.verdict[i] = verdictResume
			continue
		}
		c, seen := local[conv.id]
		if !seen {
			c.v, c.rec = r.checkRecord(ctx, conv.id)
			local[conv.id] = c
		}
		r.verdict[i], r.record[i] = c.v, c.rec
	}
}

// inWorkDir reports whether cwd, a record's directory, is workDir, where every tab starts:
// the record named none, or both are directories and the same one. A path is never
// compared by its text: "missing/.." or "link/.." cleans to a directory it may not reach.
// A conversation resumed anywhere else would run its tools against another tree.
func inWorkDir(cwd, workDir string) bool {
	if cwd == "" {
		return true
	}
	got, err := os.Stat(cwd)
	if err != nil || !got.IsDir() {
		return false
	}
	want, err := os.Stat(workDir)
	return err == nil && want.IsDir() && os.SameFile(got, want)
}

// claim reports whether entry i, which can resume conv, is the one entry to resume it, and
// whether it takes the id as its address. An entry already planned keeps what it got. Among
// the rest, the entry whose address names the id wins, else i, the earliest: an old bookmark
// expects that tab, and order alone would let a duplicate take it. A later entry whose
// record has an end can lose it before its turn, so it never takes the conversation from i.
// A local and a cloud conversation sharing an id are two.
func (r *Restorer) claim(i int, conv kiroResume) (resume, alias bool) {
	if k, done := r.resumed[conv]; done && k != i {
		return false, false
	}
	open := func(k int) (kiroResume, bool) {
		c, _ := kiroConversation(r.set.Sessions[k].ProgramResume)
		if k < i || r.verdict[k] != verdictResume {
			return c, false
		}
		if by, done := r.resumed[c]; done && by != k {
			return c, false
		}
		return c, k == i || r.set.Sessions[k].ProgramResume.Expires.IsZero()
	}
	owner := firstByAlias(r.set.Sessions, func(k int) (kiroResume, string, bool) {
		c, ok := open(k)
		return c, c.id, ok
	})
	if owner[conv] != i {
		return false, false
	}
	r.resumed[conv] = i
	if k, done := r.aliased[conv.id]; done {
		return true, k == i
	}
	named := firstByAlias(r.set.Sessions, func(k int) (string, string, bool) {
		c, ok := open(k)
		return c.id, c.id, ok && owner[c] == k
	})
	if named[conv.id] != i {
		return true, false
	}
	r.aliased[conv.id] = i
	return true, true
}

// firstByAlias maps each key to the entry key admits whose alias is the key's id, else to
// the earliest such entry.
func firstByAlias[K comparable](entries []terminal.SessionSetEntry, key func(int) (k K, id string, ok bool)) map[K]int {
	won := make(map[K]int)
	for _, byAlias := range []bool{true, false} {
		for i, e := range entries {
			k, id, ok := key(i)
			if _, held := won[k]; ok && !held && (!byAlias || e.Alias == id) {
				won[k] = i
			}
		}
	}
	return won
}

// Run waits until ready, restores the set, then clears pending. A ctx cancelled or a
// manager shut down first leaves pending set: shutdown is under way. The manager keeps every
// entry not yet restored in the store meanwhile (terminal.WithPendingRestore).
func (r *Restorer) Run(ctx context.Context, mgr sessionRestorer, ready func() bool) {
	if !waitReady(ctx, ready) {
		return
	}
	res, err := mgr.RestoreSessionSet(ctx, &r.set, func(ctx context.Context, i int, e terminal.SessionSetEntry) (terminal.CreateSpec, bool) {
		return r.plan(ctx, i, &e)
	})
	if ctx.Err() != nil || errors.Is(err, terminal.ErrManagerClosed) {
		return
	}
	if err != nil {
		slog.Error("tabs.restore.failed", "detail", "No tab came back.", "error", err)
	}
	if len(res.Restored) == 0 && res.Failed > 0 {
		slog.Error("tabs.restore.none_started", "detail", "No tab could be started. The list keeps them for the next start.", "failed", res.Failed)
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
func (r *Restorer) plan(ctx context.Context, i int, e *terminal.SessionSetEntry) (terminal.CreateSpec, bool) {
	// A fresh chat keeps its address unless that named a conversation it no longer holds.
	fresh := terminal.CreateSpec{Build: r.build(&Restored{}), PinnedTitle: e.PinnedTitle}
	if !validKiroCloudID(e.Alias) {
		fresh.Alias = e.Alias
	}
	conv, ok := kiroConversation(e.ProgramResume)
	if !ok {
		if e.ProgramResume != nil {
			slog.Info("tabs.restore.record_foreign", "detail", "What was kept of this tab names no conversation of Kiro, so it begins with a new one.", "index", i)
		}
		return fresh, true
	}
	if r.verdict == nil {
		r.elect(ctx)
	}
	// The engine checked Expires before this call; elect's store scan can outlast what was
	// left, and a claim on an ended record would take the conversation from a live duplicate.
	// An exited entry was kept only for its record, so it goes as the engine would drop it.
	if end := e.ProgramResume.Expires; !end.IsZero() && time.Now().After(end) {
		if e.Exited {
			slog.Info("tabs.restore.record_ended", "detail", "Kiro had ended in this tab, and it was too old to go on, so the tab does not come back.", "index", i)
			return terminal.CreateSpec{}, false
		}
		slog.Info("tabs.restore.record_ended", "detail", "What was kept of this tab was too old to go on, so it begins with a new conversation.", "index", i)
		return fresh, true
	}
	switch r.verdict[i] {
	case verdictFresh:
		return fresh, true
	case verdictDefer:
		return terminal.CreateSpec{Defer: true}, true
	case verdictResume:
	}
	resume, alias := r.claim(i, conv)
	if !resume {
		// kiro-cli 3.6.0+ exits a second TUI on a local conversation another tab holds the
		// session lock of, so a local duplicate would come back crashed. A cloud conversation
		// takes no local lock (tui.js YI), so its duplicate is dropped only to keep one tab
		// per conversation.
		slog.Info("tabs.restore.conversation_taken", "detail", "Another tab has the same conversation, so this one does not come back.", "kiro_session", conv.id)
		return terminal.CreateSpec{}, false
	}
	restored := &Restored{rec: *e.ProgramResume, conv: &conv, record: r.record[i]}
	spec := terminal.CreateSpec{Build: r.build(restored), Alias: fresh.Alias, PinnedTitle: e.PinnedTitle}
	if alias {
		spec.Alias = conv.id
	}
	return spec, true
}

// checkRecord decides a local conversation's verdict from its record, and returns the
// record's session.json when it exists.
func (r *Restorer) checkRecord(ctx context.Context, kiroID string) (v resumeVerdict, record string) {
	_, dir, state, err := r.titles.sessionRecord(ctx, kiroID)
	switch state {
	case recordMissing:
		// kiro-cli refuses an id it cannot find ("Failed to find session with id ...") and
		// exits 1: the check saves a tab that would only show that error.
		slog.Info("tabs.restore.conversation_gone", "detail", "Kiro no longer has the conversation of this tab, so it begins with a new one.", "kiro_session", kiroID)
		return verdictFresh, ""
	// kiro-cli 3.8.0 resumes a remote session under an id it cannot read locally (tui.js
	// Lgn), so resuming either deferred case could open another conversation, and a fresh
	// chat saved over the store would lose this one.
	case recordUnknown:
		if !r.warned {
			r.warned = true
			slog.Warn("tabs.restore.store_unreadable", "detail", "Kiro's conversations cannot be read. Their tabs are kept for the next start.",
				"dir", r.titles.sessionsRoot, "error", err)
		}
		return verdictDefer, ""
	case recordUnreadable:
		slog.Warn("tabs.restore.conversation_unreadable", "detail", "Kiro's conversation of this tab cannot be read. The tab is kept for the next start.",
			"kiro_session", kiroID, "dir", dir, "error", err)
		return verdictDefer, ""
	case recordPresent:
	}
	return verdictResume, filepath.Join(dir, kirocli.SessionRecordName)
}
