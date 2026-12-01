package main

import (
	"context"
	"time"
)

// sessionPollInterval is deliberately slow beside the engine's 250 ms status sweep: that sweep
// drives a live activity dot, while these sweeps drive a label and a secondary mark.
const sessionPollInterval = 2 * time.Second

type pollerSessions interface {
	sessionNamer
	workflowSessions
	sessionSetCapturer
}

// sessionPollers runs the title and workflow sweeps in that order on one ticker, then saves
// the tab set. The workflow sweep reads the mapping the title sweep published in the same
// tick. tabs is nil when there is no /config to save to.
type sessionPollers struct {
	titles    *sessionTitleSync
	workflows *workflowWatch
	tabs      *tabStore
}

func newSessionPollers(home string, tabs *tabStore) *sessionPollers {
	titles := newSessionTitleSync(home)
	return &sessionPollers{
		titles:    titles,
		workflows: newWorkflowWatch(home, titles.mappedSessions),
		tabs:      tabs,
	}
}

// run sweeps until ctx is cancelled.
func (p *sessionPollers) run(ctx context.Context, mgr pollerSessions) {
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

func (p *sessionPollers) pass(ctx context.Context, mgr pollerSessions) {
	p.titles.pass(ctx, mgr)
	p.workflows.pass(ctx, mgr)
	p.tabs.persist(ctx, mgr)
}
