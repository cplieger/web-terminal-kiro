package toolset

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/toolbelt/v3"
)

// jobEvent builds one OnJobChanged callback argument for the reducer table
// below, in the shape toolbelt's jobQueue hands out (a *Job view).
func jobEvent(kind, state string) *toolbelt.Job {
	return &toolbelt.Job{Kind: kind, State: state}
}

// TestToolsStatus_reducerTransitions pins the /healthz tools field's state
// machine, one row per transition the reducer must or must NOT make: degraded ->
// ok is reachable, so a repair heals the field live; catalog-refresh, update,
// uninstall and disable never move it, since a refresh fails routinely before the
// publisher is reachable; and before the boot verdict no job moves it, since the
// boot reconcile's own terminal callback can run before Start records the
// verdict, and moving the field out of syncing then would open the session gate
// early.
func TestToolsStatus_reducerTransitions(t *testing.T) {
	t.Parallel()

	// noBoot means the boot verdict has not been recorded yet: the reducer's
	// live half must still be disarmed.
	const noBoot = ""

	for name, tc := range map[string]struct {
		boot string          // boot verdict, or noBoot
		jobs []*toolbelt.Job // OnJobChanged transitions, in order
		want string
	}{
		"initial state is syncing": {boot: noBoot, want: toolsStateSyncing},
		"pre-verdict success is ignored": {
			boot: noBoot,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindReconcile, toolbelt.JobDone)},
			want: toolsStateSyncing,
		},
		"pre-verdict failure is ignored": {
			boot: noBoot,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobFailed)},
			want: toolsStateSyncing,
		},
		"boot failure then a successful install heals": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobDone)},
			want: toolsStateOK,
		},
		"boot failure then a successful reconcile heals": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindReconcile, toolbelt.JobDone)},
			want: toolsStateOK,
		},
		"failed install degrades": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobFailed)},
			want: toolsStateDegraded,
		},
		"failed reconcile degrades": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindReconcile, toolbelt.JobFailed)},
			want: toolsStateDegraded,
		},
		"failed catalog refresh does not degrade": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindCatalogRefresh, toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"successful catalog refresh does not heal": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindCatalogRefresh, toolbelt.JobDone)},
			want: toolsStateDegraded,
		},
		"failed update does not degrade": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindUpdate, toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"successful update does not heal": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindUpdate, toolbelt.JobDone)},
			want: toolsStateDegraded,
		},
		"failed uninstall does not degrade": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindUninstall, toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"successful uninstall does not whitewash": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindUninstall, toolbelt.JobDone)},
			want: toolsStateDegraded,
		},
		"failed disable does not degrade": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindDisable, toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"successful disable does not whitewash": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindDisable, toolbelt.JobDone)},
			want: toolsStateDegraded,
		},
		"an unrecognized future job kind is ignored": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent("some-kind-toolbelt-adds-later", toolbelt.JobFailed)},
			want: toolsStateOK,
		},
		"queued and running are in flight, not verdicts": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobQueued),
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobRunning),
			},
			want: toolsStateOK,
		},
		"cancellation is not a fault": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobCancelled)},
			want: toolsStateOK,
		},
		"cancellation does not heal either": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{jobEvent(toolbelt.JobKindInstall, toolbelt.JobCancelled)},
			want: toolsStateDegraded,
		},
		"the last counted job wins": {
			boot: toolsStateOK,
			jobs: []*toolbelt.Job{
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobFailed),
				jobEvent(toolbelt.JobKindCatalogRefresh, toolbelt.JobFailed),
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobDone),
			},
			want: toolsStateOK,
		},
		"a repair followed by a regression degrades again": {
			boot: toolsStateDegraded,
			jobs: []*toolbelt.Job{
				jobEvent(toolbelt.JobKindInstall, toolbelt.JobDone),
				jobEvent(toolbelt.JobKindReconcile, toolbelt.JobFailed),
			},
			want: toolsStateDegraded,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newToolsStatus()
			if got := s.get(); got != toolsStateSyncing {
				t.Fatalf("initial state = %q, want %q", got, toolsStateSyncing)
			}
			if tc.boot != noBoot {
				s.recordBoot(tc.boot)
			}
			for _, j := range tc.jobs {
				s.observeJob(j)
			}
			if got := s.get(); got != tc.want {
				t.Errorf("state = %q, want %q", got, tc.want)
			}
			// syncing is entered once and never re-entered: a health consumer
			// reads it as the gated boot window, so a post-verdict job must
			// never put the field back there.
			if tc.boot != noBoot && s.get() == toolsStateSyncing {
				t.Errorf("state fell back to %q after the boot verdict; that value means the session-create gate is closed", toolsStateSyncing)
			}
		})
	}
}

// TestToolsStatus_callbackAndHealthReadAreRaceClean pins the concurrency
// contract the reducer was written for: OnJobChanged runs one call at a time,
// on whichever goroutine delivers the change, while /healthz reads the field on
// request goroutines. Meaningful under -race, which CI runs; without it the
// assertions still catch a torn or unexpected value.
func TestToolsStatus_callbackAndHealthReadAreRaceClean(t *testing.T) {
	t.Parallel()

	s := newToolsStatus()
	s.recordBoot(toolsStateDegraded)

	const rounds = 200
	var wg sync.WaitGroup
	// The one writer: the callback path, alternating a failing and a
	// succeeding counted job plus an excluded one.
	wg.Go(func() {
		for i := range rounds {
			state := toolbelt.JobDone
			if i%2 == 1 {
				state = toolbelt.JobFailed
			}
			for _, kind := range []string{toolbelt.JobKindInstall, toolbelt.JobKindReconcile, toolbelt.JobKindCatalogRefresh} {
				s.observeJob(jobEvent(kind, state))
			}
		}
	})
	// Readers: the health handler, plus the raw getter registerRoutes wires.
	for range 3 {
		wg.Go(func() {
			for range rounds {
				s.missingCount()
				switch got := s.get(); got {
				case toolsStateOK, toolsStateDegraded:
				default:
					t.Errorf("state read = %q, want ok or degraded (syncing is never re-entered after the boot verdict)", got)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestCountMissingFromInventory(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tools []toolbelt.ToolInfo
		want  int
	}{
		"no entries": {want: 0},
		"all installed": {
			tools: []toolbelt.ToolInfo{{Name: "gh", Installed: true}, {Name: "jq", Installed: true}},
			want:  0,
		},
		"one enabled entry missing": {
			tools: []toolbelt.ToolInfo{{Name: "gh", Installed: true}, {Name: "jq"}},
			want:  1,
		},
		// A disabled entry is a TEMPLATE: recorded intent that is deliberately
		// not installed. Counting one would make a freshly seeded volume report
		// its seeded templates as missing forever.
		"disabled entries are not outstanding": {
			tools: []toolbelt.ToolInfo{{Name: "gopls", Disabled: true}, {Name: "pyright", Disabled: true}},
			want:  0,
		},
		"disabled and installed is still not outstanding": {
			tools: []toolbelt.ToolInfo{{Name: "gopls", Disabled: true, Installed: true}},
			want:  0,
		},
		// Not on PATH yet is exactly what the number is about, so an in-flight
		// install counts rather than being excused.
		"an installing entry still counts": {
			tools: []toolbelt.ToolInfo{{Name: "jq", Installing: true}},
			want:  1,
		},
		"mixed tree": {
			tools: []toolbelt.ToolInfo{
				{Name: "gh", Installed: true},
				{Name: "jq"},
				{Name: "rust-analyzer", Disabled: true},
				{Name: "pyright", Installing: true},
			},
			want: 2,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := countMissingFromInventory(tc.tools); got != tc.want {
				t.Errorf("countMissingFromInventory() = %d, want %d", got, tc.want)
			}
		})
	}
}

// "Not counted yet" is a third state a bare integer cannot carry, and conflating
// it with zero would publish convergence for a tree nobody has looked at.
func TestToolsStatus_missingCountIsUnknownBeforeTheFirstRecount(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	if n, ok := s.missingCount(); ok {
		t.Errorf("missingCount() = (%d, true) before any recount, want ok=false", n)
	}
	s.missing.Store(0)
	if n, ok := s.missingCount(); !ok || n != 0 {
		t.Errorf("missingCount() = (%d, %v) after a zero recount, want (0, true)", n, ok)
	}
}

func TestToolsStatus_watchConvergenceRecountsOnPoke(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	counts := make(chan int, 8)
	next := 3
	go s.watchConvergence(t.Context(), func() (int, error) {
		n := next
		next--
		counts <- n
		return n, nil
	})

	// The watcher counts once at startup, without being asked: the question has
	// an answer before the first job transition arrives.
	select {
	case <-counts:
	case <-time.After(5 * time.Second):
		t.Fatal("watchConvergence never took an initial count")
	}
	waitForMissing(t, s, 3)

	s.requestRecount()
	waitForMissing(t, s, 2)
}

// A failed count must return the field to UNKNOWN rather than freeze the last
// answer: tools_missing is absent when the count is not known, so a stale number
// would assert a convergence the engine can no longer confirm.
func TestToolsStatus_watchConvergenceReturnsToUnknownOnAFailedRecount(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	var fail atomic.Bool
	// Unbuffered: each FAILING recount blocks inside the fake counter until the
	// test acknowledges it, and that ordering is what the test relies on. A
	// sleep cannot do this job: under load the watcher may
	// not process the poke in time, and the assertion then reads the
	// pre-failure (7, true) state and fails spuriously.
	entered := make(chan struct{})
	go s.watchConvergence(t.Context(), func() (int, error) {
		if fail.Load() {
			entered <- struct{}{}
			return 99, errors.New("inventory unavailable")
		}
		return 7, nil
	})
	waitForMissing(t, s, 7)

	// watchConvergence is ONE sequential goroutine, so observing it enter the
	// SECOND failing recount proves it already finished the first — including
	// the unknown store this test is about, which happens after count() returns.
	awaitFailingRecount := func() {
		t.Helper()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the convergence watcher never ran the failing recount, so the unknown branch was never exercised")
		}
	}
	fail.Store(true)
	s.requestRecount()
	awaitFailingRecount()
	s.requestRecount()
	awaitFailingRecount()
	if n, ok := s.missingCount(); ok {
		t.Errorf("missingCount() = (%d, %v) after a failed recount, want unknown (0, false)", n, ok)
	}
}

// TestToolsStatus_watchConvergenceKeepsTheCountAtAStop: a recount refused because
// the engine is stopping says nothing about the tree.
func TestToolsStatus_watchConvergenceKeepsTheCountAtAStop(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	var stopping atomic.Bool
	entered := make(chan struct{})
	go s.watchConvergence(t.Context(), func() (int, error) {
		if stopping.Load() {
			entered <- struct{}{}
			return 0, fmt.Errorf("inventory: %w", toolbelt.ErrShuttingDown)
		}
		return 7, nil
	})
	waitForMissing(t, s, 7)
	stopping.Store(true)
	// The watcher is one goroutine, so entering the second refused recount
	// proves the first one returned.
	for range 2 {
		s.requestRecount()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the convergence watcher never ran the refused recount")
		}
	}
	if n, ok := s.missingCount(); !ok || n != 7 {
		t.Errorf("missingCount() = (%d, %v) after a recount refused at a stop, want the last count (7, true)", n, ok)
	}
}

// requestRecount is called from OnJobChanged, and the engine delivers no later
// job change, nor returns from the call delivering this one, until the callback
// returns. So it must never block, even with no watcher draining its channel.
func TestToolsStatus_requestRecountNeverBlocks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newToolsStatus() // no watcher: nothing drains the one-slot channel
		var returned atomic.Int32
		go func() {
			for range 2 {
				s.requestRecount()
				returned.Add(1)
			}
		}()
		synctest.Wait()
		if got := returned.Load(); got != 2 {
			<-s.poke // let the blocked send finish so the bubble can end
			t.Fatalf("requestRecount blocked with no watcher draining (%d of 2 calls returned); inside OnJobChanged that stalls every later job change", got)
		}
	})
}

// The count is a fact about the tree, not a verdict about this boot, so it is
// requested even before the boot verdict is recorded — unlike the tools field,
// whose live half stays disarmed until then.
func TestToolsStatus_observeJobRequestsARecountBeforeBootWithoutChangingTheField(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	s.observeJob(jobEvent(toolbelt.JobKindInstall, toolbelt.JobDone))

	if got := s.get(); got != toolsStateSyncing {
		t.Errorf("tools field = %q after a pre-verdict job, want %q (the live half must stay disarmed)", got, toolsStateSyncing)
	}
	select {
	case <-s.poke:
	default:
		t.Error("no recount was requested for a settled pre-verdict job; the count would stay unknown until the next transition")
	}
}

// An excluded job kind must not move the tools FIELD — the kind policy is the
// state verdict's alone. It must still provoke a recount: the count is a fact
// about the tree, and a disable, an uninstall or a half-finished update all
// change which enabled entries are installed without meaning the boot failed.
func TestToolsStatus_observeJobIgnoresUncountedKindsForTheVerdictOnly(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	s.recordBoot(toolsStateOK)
	drainPoke(s)

	s.observeJob(jobEvent(toolbelt.JobKindCatalogRefresh, toolbelt.JobFailed))
	if got := s.get(); got != toolsStateOK {
		t.Errorf("tools field = %q after an uncounted job, want %q", got, toolsStateOK)
	}
	select {
	case <-s.poke:
	default:
		t.Error("an uncounted but settled job did not request a convergence recount; the published count would assert a convergence the engine has not confirmed")
	}
}

// A CANCELLED job is settled: toolbelt cancels RUNNING jobs, so one that already
// changed the tree must provoke a recount even though cancellation is not a fault
// and so must not move the verdict field.
func TestToolsStatus_observeJobRecountsOnCancellation(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	s.recordBoot(toolsStateOK)
	drainPoke(s)

	s.observeJob(jobEvent(toolbelt.JobKindInstall, toolbelt.JobCancelled))
	if got := s.get(); got != toolsStateOK {
		t.Errorf("tools field = %q after a cancelled job, want %q (cancellation is not a fault)", got, toolsStateOK)
	}
	select {
	case <-s.poke:
	default:
		t.Error("a cancelled job did not request a convergence recount; a job cancelled after it changed the tree would leave the published count asserting the pre-job state")
	}
}

// recordBoot recounts because the boot pass is the largest single change to the
// tree; waiting for the next job transition would leave the count unknown on
// every healthy boot, which is most of them.
func TestToolsStatus_recordBootRequestsARecount(t *testing.T) {
	t.Parallel()
	s := newToolsStatus()
	drainPoke(s)
	s.recordBoot(toolsStateOK)
	select {
	case <-s.poke:
	default:
		t.Error("recordBoot did not request a convergence recount")
	}
}

func waitForMissing(t *testing.T, s *toolsStatus, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if n, ok := s.missingCount(); ok && n == want {
			return
		}
		if time.Now().After(deadline) {
			n, ok := s.missingCount()
			t.Fatalf("missingCount() = (%d, %v), want (%d, true)", n, ok, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func drainPoke(s *toolsStatus) {
	select {
	case <-s.poke:
	default:
	}
}
