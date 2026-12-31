package app

import (
	"context"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/web-terminal-engine/terminalapp"
	"github.com/cplieger/web-terminal-kiro/internal/kiro"
	"github.com/cplieger/web-terminal-kiro/internal/sandbox"
	"github.com/cplieger/web-terminal-kiro/internal/toolset"
	"golang.org/x/sys/unix"
)

// health is what /healthz has beside the server's own checks: kiro-cli, without which no tab
// starts, and members that say more and decide nothing.
func (a *App) health() (checks []health.Check, more map[string]any) {
	p := a.running.Load()
	if p == nil {
		return nil, nil
	}
	fault := p.kiro.Fault()
	for _, reason := range kiro.Reasons() {
		checks = append(checks, health.Check{Signal: health.SignalFunc(func() bool { return fault != reason }), Reason: reason})
	}
	more = map[string]any{nameSandbox: p.sandbox.State()}
	if p.home != "" {
		more["home"] = "shared"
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

const (
	codeKiroUnavailable    = "kiro_unavailable"
	codeSandboxUnavailable = "sandbox_unavailable"
	codeToolsMissing       = "tools_missing"
	codeFolderNotKept      = "folder_not_kept"
	factMissing            = "missing_count"
	factReason             = "reason"
)

// kiroFaults are why no tab can start, by the words of /healthz. An installation under way is
// no fault.
var kiroFaults = map[string]string{
	kiro.Retrying: "retrying", kiro.Unavailable: "unavailable", kiro.SettingsNotEnforced: "settings_not_enforced",
}

// ConditionCode is all that can be wrong with this app.
type ConditionCode string

// Values lists it.
func (ConditionCode) Values() []string { return terminalapp.Codes(Codes).Names() }

// Open says that the list grows.
func (ConditionCode) Open() bool { return true }

// Bytes bounds a code.
func (ConditionCode) Bytes() (lo, hi int) { return 1, 64 }

// Codes are what can be wrong with this app alone.
var Codes = health.Codes{
	{
		Name: codeKiroUnavailable, Level: health.LevelProblem, Urgent: true,
		Facts:   []health.FactSpec{{Name: factReason, Kind: health.FactText, Values: []string{"retrying", "unavailable", "settings_not_enforced"}, Meaning: "Why: its installation failed and is tried again, there is none that can run, or the setting that stops it from replacing itself does not hold."}},
		Meaning: "No tab can start, because kiro-cli cannot run.",
	},
	{
		Name: codeSandboxUnavailable, Level: health.LevelProblem,
		Meaning: "The sandbox for Kiro's commands is turned on and does not work on this host, so Kiro cannot run commands. The log says why.",
	},
	{
		Name: codeToolsMissing, Level: health.LevelWarning,
		Facts:   []health.FactSpec{{Name: factMissing, Kind: health.FactNumber, Optional: true, Reading: true, Meaning: "How many, absent while nobody knows."}},
		Meaning: "Tools that are turned on are not installed.",
	},
	{
		Name: codeFolderNotKept, Level: health.LevelWarning,
		Meaning: "The folder where each new tab starts lies in the container itself, so what is written there is gone when the container is made anew.",
	},
	health.DataReachWide(),
}

// conditions are what of Codes is wrong now.
func (a *App) conditions(context.Context) (all []health.Condition) {
	p := a.running.Load()
	if p == nil {
		return nil
	}
	if reason := kiroFaults[p.kiro.Fault()]; reason != "" {
		c := health.Condition{Code: codeKiroUnavailable, Level: health.LevelProblem}
		c.Facts.SetText(factReason, health.Text(reason))
		all = append(all, c)
	}
	if p.sandbox.Ready() && p.sandbox.State() == sandbox.Unavailable {
		all = append(all, health.Condition{Code: codeSandboxUnavailable, Level: health.LevelProblem})
	}
	if state, missing, counted := p.tools.Health(); state == toolset.Degraded {
		c := health.Condition{Code: codeToolsMissing, Level: health.LevelWarning}
		if counted {
			c.Facts.SetNumber(factMissing, float64(missing))
		}
		all = append(all, c)
	}
	if p.inImage && !kept(string(a.settings.now.Load().Folder)) {
		all = append(all, health.Condition{Code: codeFolderNotKept, Level: health.LevelWarning})
	}
	if p.home != "" {
		c := health.Condition{Code: "data_reach_wide", ID: "home:folder", Level: health.LevelWarning}
		c.Facts.SetText("path_kind", "folder")
		c.Facts.SetText("grant", health.Text(p.home))
		all = append(all, c)
	}
	return all
}

// kept says whether folder outlives the container: it lies on another disk than the
// container's own root. A folder that nobody can look at counts as kept.
func kept(folder string) bool {
	root, err1 := device("/")
	at, err2 := device(folder)
	return err1 != nil || err2 != nil || root != at
}

func device(path string) (uint64, error) {
	var at unix.Stat_t
	err := unix.Stat(path, &at)
	return at.Dev, err
}
