package toolset

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/ssrf/v2"
	"github.com/cplieger/toolbelt/v3"
)

// Config says where the tools lie.
type Config struct {
	// Root is their folder, "" for none, as outside the container. The list of tools, their
	// state and the catalog lie there too, since they describe it.
	Root string
	// Catalog is the one of the image, and Bundled this app's own tools over every catalog. A
	// missing file of these ends the engine: the language servers of the first list are in no
	// other, and without it nobody would hear why they cannot be turned on.
	Catalog string
	Bundled []string
	Choice
}

// Choice is what the owner decides about them.
type Choice struct {
	// Token is sent with the reads of GitHub's API, never with a download.
	Token masked.Secret
	// CatalogURL is where a newer catalog comes from, "" for the published one, and Refresh how
	// often it is looked for, 0 for never by itself.
	CatalogURL string
	Refresh    time.Duration
	// Unsure says that nobody can tell what the owner has decided. No catalog is fetched then,
	// since it says what is downloaded and run; the one that is there stays.
	Unsure bool
}

// source is where the catalog comes from, and how often.
type source struct {
	url   string // as CatalogURL
	every time.Duration
}

func (c *Choice) source(before string) source {
	if c.Unsure {
		return source{url: before}
	}
	return source{url: c.CatalogURL, every: c.Refresh}
}

// requiredToolsList is the same required-tools.txt the image build verifies the
// baked catalog against, embedded so the RUNTIME refresh applies the identical gate
// to every fetched catalog: one source of truth, two enforcement points.
//
//go:embed required-tools.txt
var requiredToolsList string

// Tools is the running tools engine with what is known of it. Without an engine, as outside the
// container or after a failed start, everything still answers.
type Tools struct {
	engine *toolbelt.Engine
	github *github
	status *toolsStatus
	// end stops the goroutines that Start has begun, and waits for them.
	end func()
	// off is the state without an engine: "" where there is meant to be none.
	off string
	// source is the one in force, and asked says that a first fetch from it is on its way.
	source source
	asked  bool
	mu     sync.Mutex // guards both
}

// Engine is nil where there is none.
func (t *Tools) Engine() *toolbelt.Engine { return t.engine }

// Syncing reports whether the first pass still runs. A new tab waits for it, since kiro-cli
// looks for language servers once, at its start.
func (t *Tools) Syncing() bool { return t.engine != nil && t.status.get() == toolsStateSyncing }

// Health is the value for /healthz, and how many tools that are turned on are not installed;
// counted is false while nobody knows.
func (t *Tools) Health() (state string, missing int, counted bool) {
	if t.engine == nil {
		return t.off, 0, false
	}
	missing, counted = t.status.missingCount()
	return toolsHealth(t.status.shown(), missing, counted), missing, counted
}

// Set puts c in force: its token with the next read of GitHub, and its catalog at once where it
// comes from another place. What cannot be put in force stays as it was, and the error says what.
func (t *Tools) Set(ctx context.Context, c Choice) error {
	if t.engine == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var token error
	if err := t.github.set(ctx, c.Token); err != nil {
		token = fmt.Errorf("the GitHub token: %w", err)
	}
	return errors.Join(token, t.setCatalog(&c))
}

func (t *Tools) setCatalog(c *Choice) error {
	next := c.source(t.source.url)
	if next != t.source {
		if err := t.engine.SetRefresh(catalogFrom(next.url), next.every); err != nil {
			return err
		}
		t.asked = t.asked && next.url == t.source.url
		t.source = next
	}
	if t.asked || c.Unsure {
		return nil
	}
	_, err := t.engine.RefreshCatalog()
	t.asked = err == nil // else the same choice once more tries it again
	return err
}

func catalogFrom(own string) string { return cmp.Or(own, toolbelt.DefaultCatalogURL) }

// CanFetch reports whether the engine would ask address for a catalog: HTTPS, on its usual port,
// at a host of the internet.
func CanFetch(address string) bool {
	u, err := url.Parse(address)
	return err == nil && (u.Port() == "" || u.Port() == "443") && ssrf.ValidateURL(address) == nil
}

// toolsShutdownGrace bounds the tools engine's stop, which runs after the
// session teardown's shutdownGrace: the two together stay under Docker's default
// 10 s stop timeout. An install still running then has its commands killed, and
// an apt install it interrupted reports dpkg as interrupted on the next attempt.
const toolsShutdownGrace = 3 * time.Second

// Stop ends the engine, for at most toolsShutdownGrace, and then the goroutines around it, so
// that none of them logs or asks the engine after it. The engine goes first, because its end
// ends what a count may be waiting for.
func (t *Tools) Stop() {
	if t.engine == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolsShutdownGrace)
	defer cancel()
	err := t.engine.Shutdown(ctx)
	t.end()
	if err != nil {
		// The engine may still be ending its work, so its GitHub client stays open.
		slog.Warn("tools.engine.killed", "detail", "The tools engine did not end in time, so the commands it still ran were ended.",
			"grace", toolsShutdownGrace, "error", err)
		return
	}
	t.github.close()
}

// warnIfToolsBinUnreachable warns when the engine's single PATH directory
// (<toolsDir>/bin) is absent from this process's PATH. Every tool then provisions
// successfully and /healthz reports tools=ok while no session, and therefore no
// kiro-cli PATH scan, can see any of it. Sessions inherit this process's environment,
// so this process's PATH is the right thing to test. Warn, never fatal: in the
// container the cause is a compose PATH override or an image whose ENV PATH dropped
// the segment, and outside it a bare `go run` is expected to lack the derived tree.
func warnIfToolsBinUnreachable(toolsDir string) {
	binDir := filepath.Clean(filepath.Join(toolsDir, "bin"))
	for entry := range strings.SplitSeq(os.Getenv("PATH"), string(os.PathListSeparator)) {
		// No empty-entry carve-out: binDir is the Clean of a Join ending in "bin",
		// so it can never be ".", the value Clean returns for both an empty element
		// and ".".
		if filepath.Clean(entry) == binDir {
			return
		}
	}
	slog.Warn("tools.folder.not_on_path", "detail", "Neither Kiro nor a tab finds the tools that are installed, although /healthz says ok.",
		"tools_bin", binDir,
		"hint", "add "+binDir+" to this process's PATH. In the container that means the image's ENV PATH (or a compose override of it) no longer leads with the tools tree entrypoint.sh exported; outside it, a bare `go run` inherits the developer's PATH, so the derived tree is expected to be absent from it.")
}

// logRootIntegrityFindings turns a toolbelt root-integrity refusal into one
// operator-queryable line per offending root. toolbelt logs the refusal too, but as
// a single joined string, so without this the degraded /healthz verdict is backed
// only by a message nothing can be filtered on.
func logRootIntegrityFindings(err error, toolsRoot string) {
	var unfit *toolbelt.RootIntegrityError
	if !errors.As(err, &unfit) {
		return
	}
	for _, f := range unfit.Findings {
		slog.Error("tools.engine.folder_refused", "detail", "A folder of the tools cannot be used, so the app goes on without its tools.",
			"root", findingDir(toolsRoot, f.Path), "reason", f.Reason,
			"hint", "put a real directory there, or a link to a place inside the tools folder, then restart the container")
	}
}

// findingDir is the directory a root-integrity finding names. toolbelt names
// the roots by their settings, ConfigDir and ToolsDir, both toolsRoot here, and
// a directory beneath ToolsDir by its path relative to it.
func findingDir(toolsRoot, path string) string {
	if path == "ConfigDir" || path == "ToolsDir" {
		return toolsRoot
	}
	return filepath.Join(toolsRoot, path)
}

// toolsConfig builds the engine configuration for cfg. github is the
// reader of the engine's GitHub API reads.
// onJob is the engine's OnJobChanged callback: the engine calls it one change
// at a time, so a slow one delays every later change.
func toolsConfig(cfg *Config, github toolbelt.ForgeReader, onJob func(*toolbelt.Job)) *toolbelt.Config {
	from := cfg.source("")
	return &toolbelt.Config{
		ConfigDir:   cfg.Root,
		ToolsDir:    cfg.Root,
		CatalogPath: cfg.Catalog,
		// The published catalog carries none of the language servers DefaultSeed names,
		// so without this overlay the seeded templates resolve to nothing.
		CatalogOverlays: cfg.Bundled,
		Refresh: &toolbelt.CatalogRefresh{
			URL:      catalogFrom(from.url),
			Require:  toolbelt.ParseRequireList(requiredToolsList),
			Interval: from.every,
		},
		Seed:         toolbelt.DefaultSeed(),
		System:       []string{"git", "jq", "curl", "unzip", "xz", "ssh", "tar", "bash", "socat"},
		Logger:       slog.Default(),
		OnJobChanged: onJob,
		GitHub:       github,
	}
}

// Start opens the engine and lets it install in the background what is missing; only a new tab
// waits for that (Syncing). The wait ends whatever became of each tool, and Health then keeps
// up with what the engine does. After it come newer versions of the tools without a fixed one.
func Start(ctx context.Context, cfg *Config) *Tools {
	if cfg.Root == "" {
		slog.Warn("tools.engine.off", "detail", "No folder is named for the tools, so there are none.", "hint", "expected outside the container; in the image entrypoint.sh exports KIRO_CLI_TOOLS_DIR")
		return &Tools{}
	}
	manifestPath := manifestPathFor(cfg.Root)
	warnIfToolsBinUnreachable(cfg.Root)
	status := newToolsStatus()
	limits := newForgeLimitReporter()
	reader := &github{}
	if err := reader.set(ctx, cfg.Token); err != nil {
		slog.Error("tools.engine.github_failed", "detail", "The client for GitHub could not be opened. The app goes on without its tools.", "error", err)
		return &Tools{off: Degraded}
	}
	eng, err := toolbelt.New(toolsConfig(cfg, reader, func(j *toolbelt.Job) {
		status.observeJob(j)
		limits.observe(j)
	}))
	if err != nil {
		reader.close()
		slog.Error("tools.engine.start_failed", "detail", "The tools engine did not start. The app goes on without its tools.", "error", err)
		logRootIntegrityFindings(err, cfg.Root)
		return &Tools{off: Degraded}
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup

	// recordBoot arms the reducer and lifts the session-create gate, derived from
	// the one-way "syncing" state, so tools=ok and "tools installing" never coexist.
	// A boot failure lifts the gate too (degraded, not dead).
	job, enqueued, rerr := eng.Reconcile(toolbelt.ReconcileMissing)
	switch {
	case rerr != nil:
		slog.Warn("tools.first_install.not_queued", "detail", "Missing tools are not installed at this start.", "error", rerr)
		verdict := Degraded
		if eng.ManifestProblem() != nil {
			// No job failed. The count does until the list is right again, and
			// toolsHealth reports degraded for as long.
			verdict = toolsStateOK
		}
		status.recordBoot(verdict)
		warnIfNoLSPEnabled(eng, manifestPath)
	case !enqueued: // empty manifest: nothing to converge (v3 reports this directly)
		status.recordBoot(toolsStateOK)
		warnIfNoLSPEnabled(eng, manifestPath)
	default:
		// Mark the gated window OPENING. Without this the only boot-convergence
		// records are the terminal ones, so an operator looking at 503 "tools
		// installing" answers has no line saying the gate is closed, since when, or
		// which job to correlate with toolbelt's own job warnings.
		slog.Info("tools.first_install.started", "detail", "Missing tools are being installed. No tab opens until that has ended.",
			"job_id", job.ID,
			"hint", "a new tab waits until this has converged, and /healthz reports tools=syncing meanwhile")
		wg.Go(func() { awaitBootConvergence(ctx, eng, job.ID, status.recordBoot, manifestPath) })
	}
	// After the reconcile enqueue, so the single-flight queue runs the boot-critical
	// reconcile first. A failure is routine before the publisher is reachable.
	asked := cfg.Unsure
	if !asked {
		_, err := eng.RefreshCatalog()
		if asked = err == nil; !asked {
			slog.Warn("tools.first_refresh.not_queued", "detail", "The list of what can be installed stays as it is until the next look.", "error", err)
		}
	}
	// Started only for a runtime that has an engine to count.
	wg.Go(func() { status.watchConvergence(ctx, countMissingTools(eng)) })
	wg.Go(func() { status.watchManifest(ctx, eng.ManifestProblem) })

	return &Tools{
		engine: eng, github: reader, status: status, end: func() { cancel(); wg.Wait() },
		source: cfg.source(""), asked: asked && !cfg.Unsure,
	}
}

// awaitBootConvergence blocks on the boot reconcile job, records the verdict
// (lifting the session-create gate via finish), then runs the freshness pass for
// unpinned entries off the boot path and the language-server nudge, whose
// `manifest` field is manifestPath. ctx is the process shutdown context, so a
// Wait on a job budgeted at up to 30 minutes ends with the process; a cancelled
// Wait is recorded like JobCancelled, as not a tool failure.
func awaitBootConvergence(ctx context.Context, eng *toolbelt.Engine, jobID string, finish func(string), manifestPath string) {
	final, werr := eng.Wait(ctx, jobID)
	switch {
	case errors.Is(werr, context.Canceled), errors.Is(werr, context.DeadlineExceeded):
		// Keyed on Wait's error, not ctx.Err(): a job finished as SIGTERM arrived returns
		// (job, nil). No post-convergence tail: Update() would start a network pass while
		// the process drains.
		slog.Info("tools.first_install.stopped", "detail", "The app ended before the missing tools were installed. No tool is at fault.",
			"cause", context.Cause(ctx))
		finish(Degraded)
		return
	case werr != nil:
		slog.Warn("tools.first_install.unknown", "detail", "Nobody can tell how the installation of missing tools ended. Tabs open all the same.", "error", werr)
		finish(Degraded)
	case final.State == toolbelt.JobCancelled:
		// Cancellation comes from Engine.Shutdown or an operator CancelJob, not a fault, so
		// Info. The verdict still degrades, and the tail is skipped: a cancel stops the boot
		// work, the update pass included.
		slog.Info("tools.first_install.cancelled", "detail", "The installation of missing tools was called off. No tool is at fault, and tabs open all the same.",
			"cause", final.CancelCause.String(),
			"hint", "expected during shutdown (the engine cancels the running job when it stops) or after an explicit tools-API job cancel")
		finish(Degraded)
		return
	case final.State != toolbelt.JobDone:
		slog.Warn("tools.first_install.failed", "detail", "A missing tool could not be installed. Tabs open all the same, without it.",
			"state", final.State, "error", final.Error)
		finish(Degraded)
	default:
		slog.Info("tools.first_install.done", "detail", "Every tool that is turned on is there.")
		finish(toolsStateOK)
	}
	if _, uerr := eng.Update(); uerr != nil && !errors.Is(uerr, toolbelt.ErrShuttingDown) {
		slog.Warn("tools.first_update.not_queued", "detail", "Newer versions of the tools wait for the next look.", "error", uerr)
	}
	warnIfNoLSPEnabled(eng, manifestPath)
}

// manifestPathFor names toolbelt's manifest inside a tools root, by toolbelt's
// <ConfigDir>/tools.json convention, for this app's operator messages.
func manifestPathFor(toolsRoot string) string {
	return filepath.Join(toolsRoot, "tools.json")
}

// warnIfNoLSPEnabled logs the code-intelligence nudge when no language-server entry
// is enabled: kiro-cli scans PATH for language servers at session start, so a box
// without one silently lacks code intelligence. The manifest path is its own attribute
// and the hint text stays fixed, so the hint cannot grow an input-derived tail
// (CWE-532).
func warnIfNoLSPEnabled(e *toolbelt.Engine, manifestPath string) {
	inv, err := e.Inventory()
	if errors.Is(err, toolbelt.ErrShuttingDown) {
		return
	}
	if err != nil {
		// Warn: toolbelt returns this error without logging it. Not the "no language
		// servers enabled" wording, a different event a test counts.
		slog.Warn("tools.language_servers.unknown", "detail", "The list of tools cannot be read, so nobody can tell whether a language server is turned on.",
			"error", err,
			"manifest", manifestPath,
			"hint", inventoryFailureHint)
		return
	}
	for i := range inv.Tools {
		if inv.Tools[i].Lsp && !inv.Tools[i].Disabled {
			return
		}
	}
	slog.Warn("tools.language_servers.none", "detail", "No language server is turned on, so Kiro knows less of your code.",
		"manifest", manifestPath,
		"hint", `enable gopls (Go), typescript-language-server (TypeScript), or pyright (Python): set "disabled": false in the manifest and restart, or use the tools API`)
}
