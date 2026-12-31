package toolset

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/cplieger/toolbelt/v3"
)

// The three documented values of /healthz's informational tools field. Each is
// named rather than inlined because every one is written from more than one site
// and a health consumer keys on the literal.
const (
	// toolsStateSyncing is the verdict while the boot convergence pass runs (the
	// window in which POST /api/sessions answers 503 "tools installing").
	toolsStateSyncing = "syncing"
	toolsStateOK      = "ok"
	// toolsStateDegraded is the verdict for a tools subsystem or job that FAILED,
	// or a tree with tools missing, as opposed to one deliberately absent (which
	// omits the field entirely).
	toolsStateDegraded = "degraded"
)

// toolsHealth is /healthz's tools value for one read of the reducer's state and
// the convergence count: "ok" stands only when a count says nothing is missing,
// so the field never contradicts the tools_missing written beside it.
func toolsHealth(state string, missing int, counted bool) string {
	if state == toolsStateOK && (!counted || missing > 0) {
		return toolsStateDegraded
	}
	return state
}

// toolsStatus is the reducer behind /healthz's informational tools field: the boot
// verdict once, then OnJobChanged, so a repair through the loopback API heals it live.
//
// `syncing` is the initial state and the only one never re-entered, which is what makes
// it safe for the session-create gate to be derived from this same cell. `booted`
// orders the two phases: toolbelt does not order the boot reconcile's own terminal
// callback against Wait's return, so it can run before recordBoot and would otherwise
// lift the gate early.
type toolsStatus struct {
	// state is the current value, and — through the syncing state — the
	// session-create gate's only predicate. atomic rather than a mutex because
	// the job callback writes it while request handlers read it.
	state atomic.Value // string: syncing | ok | degraded
	// poke asks the convergence watcher for a recount. Buffered depth 1 and
	// written with a NON-BLOCKING send, so the job callback never waits on a
	// count. Coalescing is the intent: several job transitions in a burst need
	// one recount, not one each.
	poke chan struct{}
	// missing is the whole-tree convergence count: enabled manifest entries not
	// installed. Negative means "not counted yet", a THIRD state a plain count
	// cannot carry — a premature 0 would read as convergence.
	missing atomic.Int64
	// booted reports whether the boot verdict has been recorded. Set last by
	// recordBoot so a job transition can never overtake the verdict.
	booted atomic.Bool
	// broken says that tools.json cannot be used, as watchManifest last read it.
	broken atomic.Bool
}

// newToolsStatus returns a reducer parked in the pre-verdict boot state.
func newToolsStatus() *toolsStatus {
	s := &toolsStatus{poke: make(chan struct{}, 1)}
	s.state.Store(toolsStateSyncing)
	s.missing.Store(-1) // not counted yet, which is not the same as "none"
	return s
}

// get reads the current value for /healthz.
func (s *toolsStatus) get() string {
	v, _ := s.state.Load().(string)
	return v
}

// missingCount reports the whole-tree convergence count, and whether one has
// been taken at all.
func (s *toolsStatus) missingCount() (int, bool) {
	n := s.missing.Load()
	if n < 0 {
		return 0, false
	}
	return int(n), true
}

// requestRecount asks the watcher for a fresh convergence count without ever
// blocking the caller.
//
// The natural place to recount is OnJobChanged, but the engine delivers every
// later job change only after that callback returns, and Engine.Inventory()
// probes the whole tree. The callback pokes; the watcher goroutine counts, once
// for a burst of changes.
func (s *toolsStatus) requestRecount() {
	select {
	case s.poke <- struct{}{}:
	default: // a recount is already pending, and it will see the newer state
	}
}

// watchConvergence owns every convergence recount for the process, which is what
// makes them serialized: one goroutine, so two counts can never interleave and
// store each other's answer out of order.
//
// count returns the number of enabled manifest entries that are not installed. A count
// that failed is taken again every recountRetry, since a repair by hand of the file it
// needs can end with no job that would ask for one.
func (s *toolsStatus) watchConvergence(ctx context.Context, count func() (int, error)) {
	failed := false
	recount := func() {
		n, err := count()
		if errors.Is(err, toolbelt.ErrShuttingDown) {
			return
		}
		again := failed
		failed = err != nil
		if err != nil {
			// Back to unknown: tools_missing is absent when the count is not known. Warn,
			// since an operator fixes the file the error names.
			s.missing.Store(-1)
			if again {
				return // said once
			}
			slog.Warn("tools: convergence recount failed; /healthz omits tools_missing until a recount succeeds and reports tools=degraded once the start pass ends",
				"error", err,
				"hint", inventoryFailureHint)
			return
		}
		s.missing.Store(int64(n))
	}
	recount() // answer the question before the first job transition arrives
	for {
		var retry <-chan time.Time
		if failed {
			retry = time.After(recountRetry)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.poke:
			recount()
		case <-retry:
			recount()
		}
	}
}

// watchManifest asks problem every recountRetry whether tools.json can be used, for shown:
// a list that breaks while the server runs ends no job and no count, and /healthz reads no
// file. The engine logs what a look finds.
func (s *toolsStatus) watchManifest(ctx context.Context, problem func() error) {
	tick := time.NewTicker(recountRetry)
	defer tick.Stop()
	for {
		s.broken.Store(problem() != nil)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// shown is the state for /healthz: get's, or degraded while tools.json cannot be used.
func (s *toolsStatus) shown() string {
	if state := s.get(); state != toolsStateOK || !s.broken.Load() {
		return state
	}
	return toolsStateDegraded
}

// recountRetry is a variable so that a test can shorten it.
var recountRetry = 10 * time.Second

// countMissingTools reports how many ENABLED manifest entries are not installed.
func countMissingTools(eng *toolbelt.Engine) func() (int, error) {
	return func() (int, error) {
		inv, err := eng.Inventory()
		if err != nil {
			return 0, err
		}
		return countMissingFromInventory(inv.Tools), nil
	}
}

// countMissingFromInventory is the counting RULE, split from the engine call so the
// policy is testable without standing up a toolbelt tree.
//
// Disabled entries are excluded because in toolbelt v2 a disabled entry is a
// TEMPLATE — recorded intent that is deliberately not installed — so counting one
// as outstanding would make a freshly seeded volume report its templates as
// missing forever. An entry still installing DOES count: it is not on PATH yet.
func countMissingFromInventory(tools []toolbelt.ToolInfo) int {
	n := 0
	// Indexed rather than a value range: ToolInfo is 160 bytes, so copying one per
	// entry is pure waste on a tree that can hold hundreds.
	for i := range tools {
		if !tools[i].Disabled && !tools[i].Installed {
			n++
		}
	}
	return n
}

// recordBoot stores the boot convergence pass's verdict and arms the live half.
// Called once; storing a terminal verdict is also what lifts the session-create
// gate. The store order is load-bearing: state first, then booted, so no job
// transition can land between them and be mistaken for the boot outcome.
func (s *toolsStatus) recordBoot(v string) {
	s.state.Store(v)
	s.booted.Store(true)
	// The boot pass is the largest single change to the tree, so recount as soon as
	// its verdict is in rather than waiting for the next job transition.
	s.requestRecount()
}

// observeJob is the Config.OnJobChanged reducer: it folds one job state transition
// into the field. The engine calls it one change at a time and delivers the
// next change only after it returns, so it never blocks: counting the tree is
// the watcher's.
func (s *toolsStatus) observeJob(j *toolbelt.Job) {
	// Every settled job changes the tree, so each asks for a recount, cancelled ones
	// included; toolsStatusCounts is the state verdict's policy, not this.
	switch j.State {
	case toolbelt.JobDone, toolbelt.JobFailed, toolbelt.JobCancelled:
		s.requestRecount()
	}
	if !toolsStatusCounts(j.Kind) || !s.booted.Load() {
		return
	}
	switch j.State {
	case toolbelt.JobDone:
		s.state.Store(toolsStateOK)
	case toolbelt.JobFailed:
		s.state.Store(toolsStateDegraded)
	}
	// JobQueued/JobRunning are in-flight, and JobCancelled is not a fault
	// (Engine.Shutdown cancels the active job on every shutdown); both leave the last
	// settled value in place.
}

// toolsStatusCounts is the job-kind policy for the informational tools field,
// enumerated rather than defaulted to "anything that failed", so a kind toolbelt adds
// later counts only once someone decides it should. It governs the state VERDICT only,
// never the convergence recount. Counted: install (also the REPAIR path, which is what
// makes recovery observable) and reconcile. Excluded: catalog-refresh and update, whose
// common failures change nothing on disk; check-servers, which installs nothing; uninstall and disable, which are removal —
// disable also on SUCCESS, since a clean removal storing "ok" whitewashes an unrelated
// install failure.
func toolsStatusCounts(kind string) bool {
	switch kind {
	case toolbelt.JobKindInstall, toolbelt.JobKindReconcile:
		return true
	default:
		return false
	}
}

// inventoryFailureHint is the repair hint of every failed inventory read. The
// error names the file toolbelt refused: the manifest or its install record.
const inventoryFailureHint = "fix tools.json, or repair or delete tools-state.json (deleting it forgets every install)"
