package app

import (
	"log/slog"
	"slices"
	"time"

	"github.com/cplieger/web-terminal-engine/terminalapp"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
	"github.com/cplieger/web-terminal-kiro/internal/kiro"
)

const (
	// costEvery is how often a tab says in the log what memory and how many processes it has.
	costEvery = 15 * time.Minute
	// diesEarly is how soon after its start the end of a kiro-cli means that it does not work.
	diesEarly = 10 * time.Second

	earlyEnd    = "kiro.tab.ended_early"
	installHint = "check /healthz and the kiro-cli install under /config/tools/kiro-cli-versions"
)

// tab answers what opens a tab: a kiro-cli chat by the settings of that moment. restored says
// what one of before comes back as, nil for a new one.
func (a *App) tab(open *terminalapp.App, p *parts, restored *kiro.Restored) func(terminal.SessionID) *terminal.Handler {
	return func(id terminal.SessionID) *terminal.Handler {
		now := a.settings.now.Load()
		began := time.Now()
		// The id opens the terminal of the tab, so the log has the engine's short form of it.
		log := slog.Default().With("session", terminal.LogID(id))
		options := slices.Concat(open.TerminalOptions(), restored.Options(p.sandbox.Env(p.kiro.Env(p.fast.Env(now.Fast)...))), []terminal.Option{
			terminal.WithWorkDir(string(now.Folder)),
			terminal.WithLogger(log),
			// kiro-cli writes links in the palette's blue. 4.5 is what WCAG AA asks of text.
			terminal.WithMinimumContrast(4.5),
			// Kiro's agent server leaves the tab's process group, so no signal reaches it. A
			// group of the kernel does, where the container may make one.
			terminal.WithContainment(p.contain, id),
			terminal.WithContainmentSampleInterval(costEvery),
			terminal.WithOnProcessExit(func(err error) {
				if ok, _ := p.kiro.Ready(); err == nil || !ok || open.Draining() || time.Since(began) >= diesEarly {
					return
				}
				if restored.Resumes() {
					log.Warn(earlyEnd, "detail", "The program of this tab ended almost at once. Kiro can be missing or damaged.", "error", err, "resume", true, "hint", "kiro-cli also exits at once when it cannot find the conversation it was asked to resume, and the tab shows that error. Otherwise "+installHint)
					return
				}
				log.Warn(earlyEnd, "detail", "The program of this tab ended almost at once. Kiro can be missing or damaged.", "error", err, "hint", installHint)
			}),
		})
		return terminal.NewHandler(restored.Argv(p.kiro.Command(now.flags()...)), options...)
	}
}

// startContainment puts the programs of each tab into a cgroup of their own. nil, where the
// host or the container does not allow it, costs the figures alone: the engine finds what a
// closed tab has left behind by a mark in its environment.
func startContainment() *terminal.Containment {
	c, err := terminal.NewContainment("/sys/fs/cgroup", "wt-", slog.Default())
	if err != nil {
		slog.Warn("tabs.figures.not_kept", "detail", "How much memory a tab has used stands nowhere. Its programs are ended with it all the same.",
			"error", err,
			"hint", "containment needs a writable cgroup v2 root, which needs CAP_SYS_ADMIN for a one-time remount. Not granted by default: the engine's marker-based reaping closes the process leak without it.")
		return nil
	}
	return c
}
