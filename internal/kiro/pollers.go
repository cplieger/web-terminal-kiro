package kiro

import (
	"context"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// sessionPollInterval is deliberately slow beside the engine's 250 ms status sweep: that sweep
// drives a live activity dot, while these sweeps drive a label and a secondary mark.
const sessionPollInterval = 2 * time.Second

type pollerSessions interface {
	sessionNamer
	workflowSessions
}

// Watch runs the title and workflow sweeps in that order on one ticker. The
// workflow sweep reads the mapping the title sweep published in the same tick.
type Watch struct {
	titles    *sessionTitleSync
	workflows *workflowWatch
}

// NewWatch builds the sweeps over home; restoring, when set, holds alias changes
// while it reports true.
func NewWatch(home string, restoring func() bool) *Watch {
	titles := newSessionTitleSync(home)
	titles.restoring = restoring
	return &Watch{
		titles:    titles,
		workflows: newWorkflowWatch(home, titles.mappedSessions),
	}
}

// Activity says what the workflows of the conversation in a tab do.
func (p *Watch) Activity(id terminal.SessionID) terminal.SessionActivity {
	return p.workflows.sessionActivity(id)
}

// SweepLocks takes away the locks that a Kiro has left which runs no more. It goes before the
// first tab: one that takes up its conversation would not open over such a lock.
func (p *Watch) SweepLocks(ctx context.Context) { sweepStaleKiroLocks(ctx, p.titles.sessionsRoot) }

// Run sweeps until ctx is cancelled.
func (p *Watch) Run(ctx context.Context, mgr pollerSessions) {
	t := time.NewTicker(sessionPollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.pass(ctx, mgr)
		}
	}
}

func (p *Watch) pass(ctx context.Context, mgr pollerSessions) {
	p.titles.pass(ctx, mgr)
	p.workflows.pass(ctx, mgr)
}
