// Package app is Web Terminal for Kiro: what web-terminal-engine/terminalapp serves, with a
// kiro-cli chat in each tab, the tools it needs, and tabs that come back after a restart.
package app

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/lifecycle"
	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/kirocli"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/web-terminal-engine/terminalapp"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
	"github.com/cplieger/web-terminal-kiro/docs"
	"github.com/cplieger/web-terminal-kiro/internal/kiro"
	"github.com/cplieger/web-terminal-kiro/internal/sandbox"
	"github.com/cplieger/web-terminal-kiro/internal/toolset"
)

const program = "web-terminal-kiro"

// App is the app before it runs.
type App struct {
	// Config is what terminalapp is told of it.
	Config   *terminalapp.Config
	settings *appSettings
	// running is nil until the parts of the app have been started.
	running atomic.Pointer[parts]
}

// What the app calls these two wherever it names them: in the settings, the API and /healthz.
const (
	nameKiro    = "kiro"
	nameSandbox = "sandbox"
)

// parts are what runs beside the server.
type parts struct {
	kiro    *kiro.Install
	tools   *toolset.Tools
	sandbox *sandbox.Sandbox
	watch   *kiro.Watch
	fast    *kiro.Launcher
	contain *terminal.Containment
	tabs    *tabs
	// trusts says that somebody has decided how Kiro starts.
	trusts  func() bool
	home    string // who else can reach the home folder, "" for nobody
	inImage bool   // it runs in its image, whose root goes with the container
}

// New is the app of this version. page is the built one, nil for none.
func New(version string, page fs.FS) *App {
	a := &App{settings: newSettings()}
	a.Config = &terminalapp.Config{
		Program: program, ID: "senechal_kiro", Title: "Web Terminal for Kiro", Version: version,
		Ports: terminalapp.Ports{Product: ":9848", Plain: ":9849", Ops: ":9850"},
		Page:  page, PageStyle: "app",
		Health: a.health, Codes: Codes, Conditions: a.conditions, Status: terminalapp.StatusAs[ConditionCode](), HasData: usedBefore,
		Schema: docs.OpenAPI, Reference: docs.Reference,
		Parts:    []sqlitestore.Part{tabsPart},
		Sections: a.settings.sections(), Rows: a.settings.rows(), Landed: a.settings.landed, Refusals: refusals(),
		Gone: []string{
			"WORK_DIR", "KIRO_CLI_CHAT_ARGS", "KIRO_CLI_HIGH_THROUGHPUT", "KIRO_CLI_SANDBOX", "MAX_SESSIONS", "SCROLLBACK",
			"TOOL_CATALOG_REFRESH", "TOOL_CATALOG_URL", "TOOL_CATALOG_PATH", "BUNDLED_TOOLS_PATH", "GH_TOKEN_FILE", "GITHUB_TOKEN_FILE",
			"ALLOWED_HOSTS", "TRUSTED_PROXIES", "LOG_LEVEL",
		},
	}
	return a
}

// Run runs the command that args name, or the server without one, and answers the exit code.
func (a *App) Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == kiro.ResumeCheckArg {
		return kiro.ResumeCheck()
	}
	if code, ok := terminalapp.Command(a.Config, args, stdout, stderr); ok {
		return code
	}
	if len(args) > 0 {
		_, _ = io.WriteString(stderr, "usage: "+program+" [health | admin | store | version]\n")
		return 2
	}
	kiro.StripInheritedToken()
	a.Config.Level = slogx.Setup(slogx.Options{Output: stderr})
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := a.serve(ctx); err != nil && !errors.Is(err, terminalapp.ErrStopped) {
		slog.Error("app.service.failed", "error", err)
		return 1
	}
	return 0
}

func (a *App) serve(ctx context.Context) error {
	open, err := terminalapp.Open(ctx, a.Config)
	if err != nil {
		return err
	}
	p, err := a.start(ctx, open)
	if err != nil {
		return errors.Join(err, open.Close(ctx))
	}
	p.trusts = func() bool { return open.Confirmed(settingsapi.Trusts) && !a.settings.now.Load().guessed }
	m := terminal.NewSessionManager(a.tab(open, p, nil), append(open.ManagerOptions(), a.managerOptions(p)...)...)
	return open.Run(ctx, &terminalapp.Serving{
		Manager: m, Rows: a.rows(p), Drain: p.tabs.drained,
		Parts: []lifecycle.Part{
			{Name: nameKiro, Run: until(p.kiro.Stop)},
			{Name: "tools", Run: until(p.tools.Stop)},
			{Name: nameSandbox, Run: func(ctx context.Context) error { p.sandbox.Watch(ctx); return nil }},
			{Name: "watch", Run: func(ctx context.Context) error { p.watch.Run(ctx, m); return nil }},
			{Name: "tabs", Run: func(ctx context.Context) error {
				p.watch.SweepLocks(ctx)
				p.tabs.restore(ctx, m, p.watch, string(a.settings.now.Load().Folder), func(r *kiro.Restored) func(terminal.SessionID) *terminal.Handler {
					return a.tab(open, p, r)
				}, func() bool { return p.waitsFor() == nil })
				<-ctx.Done()
				return nil
			}},
		},
	})
}

// until runs end once the app stops.
func until(end func()) func(context.Context) error {
	return func(ctx context.Context) error {
		<-ctx.Done()
		end()
		return nil
	}
}

// start reads the settings and begins what a tab needs. The server answers meanwhile.
func (a *App) start(ctx context.Context, open *terminalapp.App) (*parts, error) {
	now, err := a.settings.follow(ctx, open.DB())
	if err != nil {
		return nil, err
	}
	// Where the stored folder cannot be read, this one is nobody's choice: no tab starts in it,
	// and the page where somebody repairs it has to open.
	if err = now.usable(); err != nil && !now.guessed {
		return nil, err
	}
	kept, err := readTabs(ctx, open.DB())
	if err != nil {
		return nil, err
	}
	home := envx.String(envx.K("HOME"))
	pins := kiro.PinsFromEnv()
	p := &parts{
		home: kiro.HomeReach(home, filepath.Dir(pins.Root)), inImage: pins.Root != "", tabs: kept, contain: startContainment(),
		sandbox: sandbox.New(now.sandbox(), home), watch: kiro.NewWatch(home, kept.pending.Load),
		tools: toolset.Start(ctx, &toolset.Config{
			Root: pins.Root, Catalog: "/app/tool-catalog.json", Bundled: []string{"/app/bundled-tools.json"}, Choice: now.tools(),
		}),
	}
	p.kiro = kiro.Start(ctx, pins)
	p.fast = kiro.NewLauncher(p.kiro)
	a.running.Store(p)
	a.settings.changed.Store(new(func(now *current) error { return a.apply(ctx, p, now) }))
	return p, nil
}

// apply puts what the owner has saved in force. The folder and the flags hold for the next tab.
func (a *App) apply(ctx context.Context, p *parts, now *current) error {
	p.sandbox.Set(now.sandbox())
	if err := p.tools.Set(ctx, now.tools()); err != nil {
		slog.ErrorContext(ctx, "tools.settings.not_applied", "detail", "The tools go on with what was set before.", "error", err)
		return err
	}
	return nil
}

// waitsFor says why no tab can start yet, "" when one can. First comes kiro-cli, since a tab
// that starts while it is being fetched ends at once. Then the tools, since kiro-cli looks for
// language servers once, at its start.
func (p *parts) waitsFor() *terminal.NotReady {
	if !p.trusts() {
		return &terminal.NotReady{Reason: terminal.NotReadySettings, Message: "somebody has to look at the settings: nobody has since Kiro was used here before or a backup was brought back, or this version does not take what is stored"}
	}
	switch why := p.kiro.Fault(); why {
	case "":
	case kiro.Installing:
		return &terminal.NotReady{Reason: terminal.NotReadyInstalling, Message: why}
	case kiro.Retrying:
		return &terminal.NotReady{Reason: terminal.NotReadyRetrying, Message: why}
	default:
		return &terminal.NotReady{Reason: terminal.NotReadyFailed, Message: why}
	}
	if p.tools.Syncing() {
		return &terminal.NotReady{Reason: terminal.NotReadyInstalling, Message: "tools installing"}
	}
	if !p.sandbox.Ready() {
		return &terminal.NotReady{Message: "checking the command sandbox"}
	}
	return nil
}

// usedBefore says whether Kiro was used here before this app had settings: then somebody may
// have had it in a sandbox that the new settings do not know of.
func usedBefore() bool {
	_, err := os.Stat(filepath.Join(envx.String(envx.K("HOME")), ".kiro", kirocli.SessionsDirName))
	return err == nil
}

func (a *App) managerOptions(p *parts) []terminal.ManagerOption {
	return append(p.tabs.options(),
		terminal.WithSessionActivity(p.watch.Activity),
		terminal.WithReady(func() *terminal.NotReady {
			pending := p.tabs.pending.Load()
			why := p.waitsFor()
			if why == nil && pending {
				why = &terminal.NotReady{}
			}
			if why != nil {
				why.Restoring = pending
			}
			return why
		}))
}
