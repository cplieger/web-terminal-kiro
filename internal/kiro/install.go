package kiro

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/toolbelt/v3/pin"
)

// The layout facts this app brings to the kiro-cli install: where the convenience
// symlink goes, and where the manager's former links sit.
const (
	// kiroLinkDir holds the convenience symlink a `docker exec` shell resolves
	// kiro-cli through. The install manager is its only writer, and the image PATH
	// lists it before toolbeltBinDir, so a toolbelt tool named kiro-cli cannot
	// take the bare name from the pinned binary.
	kiroLinkDir = "kiro-cli-bin"
	// toolbeltBinDir is the toolbelt engine's link dir. The manager's former
	// kiro-cli links can sit here, and the manager retracts them (FormerLinkDirs).
	toolbeltBinDir = "bin"
)

// Pins name the one release of kiro-cli that this image runs. entrypoint.sh exports them,
// since Renovate keeps them there. Without them nothing is installed, as outside the image.
type Pins struct {
	Version, SHA256, SHA256ARM64 string
	// Root is the folder of the tools, shared with the tools engine.
	Root string
}

// PinsFromEnv reads what entrypoint.sh has exported.
func PinsFromEnv() Pins {
	return Pins{
		Version: envx.String(envx.K("KIRO_CLI_VERSION")), Root: envx.String(envx.K("KIRO_CLI_TOOLS_DIR")),
		SHA256: envx.String(envx.K("KIRO_CLI_SHA256")), SHA256ARM64: envx.String(envx.K("KIRO_CLI_SHA256_ARM64")),
	}
}

// Install is kiro-cli on this machine. Its answers change while the server runs: it is
// installed after the ports have opened, and a repair can switch the version.
type Install struct {
	// path is what a tab starts, "" while no version is active.
	path, version func() string
	// env is added to a tab's environment, the active version's folder at the head of PATH.
	env    func() []string
	ready  func() (bool, string)
	rescan func(context.Context) (bool, error) // nil where nothing is installed by this app
	stop   func()
}

// Command is what a new tab runs, with chatArgs behind `kiro-cli chat`.
func (i *Install) Command(chatArgs ...string) []string { return sessionCommand(i.path(), chatArgs...) }

// Path is the kiro-cli that a new tab starts, "" while there is none.
func (i *Install) Path() string {
	if p := i.path(); p == "" || filepath.IsAbs(p) {
		return p
	}
	p, _ := exec.LookPath(i.path())
	return p
}

// Version is the active version, "" while there is none, or for a kiro-cli that this app has
// not installed.
func (i *Install) Version() string { return i.version() }

// Env is env with what every kiro-cli of this app gets.
func (i *Install) Env(env ...string) []string {
	return kiroSpawnEnv(slices.Concat(i.env(), env))
}

// Ready says whether a tab can start, and why not.
func (i *Install) Ready() (ok bool, reason string) { return i.ready() }

// Fault is why no tab can start, one of [Reasons], and "" while one can.
func (i *Install) Fault() string {
	ok, why := i.ready()
	switch {
	case ok:
		return ""
	case slices.Contains(Reasons(), why):
		return why
	}
	return Unavailable
}

// Rescan looks again at what is on the disk and downloads nothing. It is for a repair by hand.
// done is false where the call was given up before there was a verdict.
func (i *Install) Rescan(ctx context.Context) (ok, done bool) {
	if i.rescan == nil {
		ok, _ = i.ready()
		return ok, true
	}
	ok, err := i.rescan(ctx)
	if !ok && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return false, false
	}
	if !ok {
		_, why := i.ready()
		attrs := []any{"reason", cmp.Or(why, Unavailable)}
		if err != nil {
			attrs = append(attrs, "error", err)
		}
		slog.WarnContext(ctx, "kiro-cli rescan found no usable version", attrs...)
	}
	return ok, true
}

// Stop ends the installation and waits for that, so nothing writes to the tools' folder after it.
func (i *Install) Stop() { i.stop() }

// The readiness reasons this app puts on the wire, one per operator situation.
//
// The install manager reports a TYPED reason because the wording a consumer shows
// its users is the consumer's. These four literals ARE that wording, and they are a
// published contract: an operator reads them from `docker inspect` and a monitoring
// probe, they are what a new tab is refused with, and they are the reason text
// /healthz serves. kiroReasonText is the single place they are produced.
const (
	// reasonInstalling also covers the first activation's data dir cleanup.
	reasonInstalling = "kiro-cli installing"
	Retrying         = "kiro-cli install retrying"
	// Unavailable is also the fallback for a rescan with no verdict to read,
	// and for a reason a future library version adds: a state we cannot name still
	// blocks sessions.
	Unavailable = "kiro-cli unavailable"
	// SettingsNotEnforced is pin.ReasonAssertion in this app's terms. The only
	// REQUIRED assertion here is app.disableAutoupdates, so
	// a withheld verdict means exactly that the binary may replace itself and
	// invalidate the verified digest.
	SettingsNotEnforced = "kiro-cli required settings not enforced"
)

// Reasons are why no tab can start, in the words of /healthz.
func Reasons() []string {
	return []string{reasonInstalling, Retrying, Unavailable, SettingsNotEnforced}
}

// kiroReasonText renders the install manager's typed reason as the reason
// /healthz, the session-create gate and the repair hook serve. ReasonReady maps
// to "", which every one of those surfaces omits.
func kiroReasonText(why pin.Reason) string {
	switch why {
	case pin.ReasonReady:
		return ""
	case pin.ReasonInstalling:
		return reasonInstalling
	case pin.ReasonRetrying:
		return Retrying
	case pin.ReasonUnavailable:
		return Unavailable
	case pin.ReasonAssertion:
		return SettingsNotEnforced
	}
	return Unavailable
}

// Start begins to install the pinned kiro-cli and does not wait: the server answers meanwhile,
// and only a new tab has to wait. Without pins it takes the kiro-cli on PATH. With pins that
// cannot be used no version ever becomes active; the server then goes on, so that somebody
// sees why.
func Start(ctx context.Context, p Pins) *Install {
	none := func() []string { return nil }
	unknown := func() string { return "" }
	if p.Version == "" || p.Root == "" {
		slog.WarnContext(ctx, "no kiro-cli pins in the environment: resolving kiro-cli by bare name and installing nothing",
			"hint", "expected outside the container (bare `go run`); in the image entrypoint.sh exports KIRO_CLI_VERSION, both digests and KIRO_CLI_TOOLS_DIR")
		return &Install{
			path: func() string { return kiroName }, version: unknown, env: none,
			ready: func() (bool, string) { return true, "" }, stop: func() {},
		}
	}
	mgr, err := pin.New(kiroInstallConfig(&p))
	if err != nil {
		slog.ErrorContext(ctx, "kiro-cli install manager could not be built from the exported pins; no version can be installed, so sessions stay gated",
			"error", err,
			"hint", "this is an image defect: check the KIRO_CLI_VERSION / KIRO_CLI_SHA256 / KIRO_CLI_SHA256_ARM64 literals in entrypoint.sh")
		return &Install{
			path: unknown, version: unknown, env: none,
			ready: func() (bool, string) { return false, Unavailable }, stop: func() {},
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	cleanup := newKiroDataCleanup()
	var running sync.WaitGroup
	running.Go(func() { cleanup.watch(ctx, mgr.Version) })
	running.Go(func() {
		// EnsureWithRetry has logged its error with the way to repair it.
		_ = mgr.EnsureWithRetry(ctx)
	})
	return &Install{
		path: mgr.Path, version: mgr.Version, env: mgr.PathEnv,
		ready: managedReady(mgr.Ready, cleanup), rescan: mgr.Rescan,
		stop: func() {
			cancel()
			running.Wait()
		},
	}
}

// managedReady is the install manager's verdict, held back until the data dir
// cleanup has run for the first version it activates, so no session starts
// while that cleanup deletes another version's runtime.
func managedReady(mgr func() (bool, pin.Reason), cleanup *kiroDataCleanup) func() (bool, string) {
	return func() (bool, string) {
		ok, why := mgr()
		if ok && !cleanup.settled() {
			return false, reasonInstalling
		}
		return ok, kiroReasonText(why)
	}
}

// The kiro-cli release profile: what is true of the package whatever deploys it.
const (
	kiroName        = "kiro-cli"
	kiroURLTemplate = "https://desktop-release.q.us-east-1.amazonaws.com/{version}/kirocli-{arch}.zip"
	kiroNotice      = "kiro-cli is proprietary AWS Content; by installing it you accept the AWS Customer Agreement at https://kiro.dev/license/"
	// noAutoUpdateVar turns kiro-cli's self-updater off under any HOME. Without it, or HOME's
	// app.disableAutoupdates, the updater replaces the executable the process ran from when it
	// exits, a pinned version directory included.
	noAutoUpdateVar = "KIRO_NO_AUTO_UPDATE"
)

// kiroSpawnEnv is env with kiro-cli's self-updater turned off as its last entry, which wins over
// an earlier value because os/exec keeps a key's last one. Every kiro-cli process this server
// starts takes its environment overlay from here. env is not modified.
func kiroSpawnEnv(env []string) []string {
	return append(slices.Clip(env), noAutoUpdateVar+"=1")
}

// kiroInstallConfig is this app's install of the kiro-cli release: the profile, the
// pins, the tools tree and the local policy.
//
// A function rather than an inline literal so the namespace test can build a manager
// from the EXACT configuration production runs: the collision it guards is a property
// of these values, not of a copy of them.
func kiroInstallConfig(p *Pins) *pin.Config {
	return &pin.Config{
		Name:        kiroName,
		URLTemplate: kiroURLTemplate,
		ArchTokens: map[string]string{
			"amd64": "x86_64-linux",
			"arm64": "aarch64-linux",
		},
		ArtifactDir: "kirocli/bin",
		ProbeArgs:   []string{"--version"},
		Notice:      kiroNotice,
		Version:     p.Version,
		// Both pins travel, whatever this container runs on; the library validates
		// the digest for the resolved GOARCH and ignores the other.
		Digests: map[string]string{
			"amd64": p.SHA256,
			"arm64": p.SHA256ARM64,
		},
		Root:           p.Root,
		LinkDir:        kiroLinkDir,
		FormerLinkDirs: []string{toolbeltBinDir},
		Assertions:     kiroSettings(),
		// The probe and the assertions run before app.disableAutoupdates is set, and under any HOME.
		Env: kiroSpawnEnv(nil),
	}
}

// kiroSettings is the kiro-cli settings this app depends on, re-asserted against the
// active binary on every boot so a user override cannot outlive a restart.
// app.disableAutoupdates is the one Required entry: kiro-cli updating itself would
// replace the binary whose digest was verified, so a failure withholds readiness.
// The notification pair sends kiro-cli's alerts as OSC 9, which the page shows, and
// the server owns tab titles.
// Nothing else is set: a preference is the user's, and kiro-cli's own default stands.
func kiroSettings() []pin.Assertion {
	gate := kiroSetting("app.disableAutoupdates", "true")
	gate.Required = true
	return []pin.Assertion{
		gate,
		kiroSetting("chat.enableNotifications", "true"),
		kiroSetting("chat.notificationMethod", "osc9"),
		kiroSetting("chat.terminalTitle", "false"),
	}
}

// kiroSetting is the assertion `kiro-cli settings <key> <value>`, named after its key.
func kiroSetting(key, value string) pin.Assertion {
	return pin.Assertion{Name: key, Args: []string{"settings", key, value}}
}
