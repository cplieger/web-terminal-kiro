package app

import (
	"slices"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/web-terminal-kiro/internal/kiro"
)

// health is what /healthz has beside the server's own checks: kiro-cli, without which no tab
// starts, and members that say more and decide nothing.
func (a *App) health() (checks []health.Check, more map[string]any) {
	p := a.running.Load()
	if p == nil {
		return nil, nil
	}
	fault := ""
	if ok, why := p.kiro.Ready(); !ok {
		fault = kiro.Unavailable
		if slices.Contains(kiro.Reasons(), why) {
			fault = why
		}
	}
	for _, reason := range kiro.Reasons() {
		checks = append(checks, health.Check{Signal: health.SignalFunc(func() bool { return fault != reason }), Reason: reason})
	}
	more = map[string]any{"sandbox": p.sandbox.State()}
	if p.home != "" {
		more["home"] = p.home
	}
	state, missing, counted := p.tools.Health()
	if state != "" {
		more["tools"] = state
	}
	if counted {
		more["tools_missing"] = missing
	}
	return checks, more
}
