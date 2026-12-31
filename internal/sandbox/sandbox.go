package sandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	// binDir holds the bwrap shim (sandbox/bwrap.sh) and nothing else, so
	// putting it first on a tab's PATH cannot shadow any other command.
	binDir = "/opt/web-terminal-kiro/sandbox/bin"
	// refuseDir holds only a bwrap that refuses every command
	// (sandbox/bwrap-unavailable.sh). Leading a tab's PATH with it hides every
	// other bwrap, one installed after startup included.
	refuseDir = "/opt/web-terminal-kiro/sandbox/unavailable"
	outputCap = 512
	// waitDelay bounds the wait for a killed bwrap's descendants to
	// release its stderr pipe.
	waitDelay = time.Second
	// runUserRoot is where kiro-cli's "common dependencies" network mode puts its
	// proxy socket; it refuses that mode when /run/user/<uid> is missing.
	runUserRoot = "/run/user"
	// appArmorLabel is the label of a process under the profile
	// sandbox/web-terminal-kiro-sandbox declares, in enforce mode.
	appArmorLabel = "web-terminal-kiro-sandbox (enforce)"
	// seccompFD is the descriptor kiro-cli hands bwrap its filter on
	// (`bwrap --seccomp 9`, KAS withSeccompFilter, kiro-cli 3.10.3).
	seccompFD = 9
)

// seccompFilter is one classic BPF instruction that allows every call
// (linux/filter.h struct sock_filter: code, jt, jf, k): the check proves bwrap
// can load a filter, not what kiro-cli's filter refuses.
var seccompFilter = binary.NativeEndian.AppendUint32(
	append(binary.NativeEndian.AppendUint16(nil, unix.BPF_RET|unix.BPF_K), 0, 0),
	unix.SECCOMP_RET_ALLOW,
)

// The AppArmor-only attr file exists from Linux 5.8
// (https://git.kernel.org/torvalds/c/6413f852ce08); older kernels expose the
// label only in the shared one.
var appArmorAttrPaths = []string{"/proc/self/attr/apparmor/current", "/proc/self/attr/current"}

// probeTimeout bounds each sandboxed /bin/true; the check runs two
// before the listener binds, well inside the healthcheck start period. A var so
// a test can prove a hung bwrap cannot hold startup.
var probeTimeout = 5 * time.Second

// The sandbox states /healthz serves; a published contract like the
// readiness reasons.
const (
	Off         = "off"
	Available   = "available"
	Unavailable = "unavailable"
)

const (
	availableMsg   = "sandbox.check.passed"
	unavailableMsg = "sandbox.check.failed"
	strayBwrapMsg  = "sandbox.bwrap.unexpected"
	runUserMsg     = "sandbox.network_folder.not_created"
)

// kasProbeArgs and shapeArgs mirror kiro-cli's own bwrap probe and the
// seccomp, namespace and mount argv of a command in its default "block all"
// network mode (KAS LocalSandbox isAvailable and buildArgs, kiro-cli 2.32.0;
// withSeccompFilter, kiro-cli 3.10.3). The app probes at all because kiro-cli
// reports its sandbox as on when bwrap cannot start one
// (https://github.com/kirodotdev/Kiro/issues/11941).
var kasProbeArgs = []string{"--ro-bind", "/", "/", "--proc", "/proc", "--", "/bin/true"}

func shapeArgs(workDir, kiroDir string, procSupported bool) []string {
	args := []string{
		"--seccomp", strconv.Itoa(seccompFD),
		"--ro-bind", "/", "/", "--tmpfs", "/tmp", "--bind", workDir, workDir,
	}
	if kiroDir != "" {
		args = append(args, "--bind", kiroDir, kiroDir)
	}
	args = append(args, "--dev", "/dev")
	if procSupported {
		args = append(args, "--proc", "/proc")
	} else {
		args = append(args, "--tmpfs", "/proc")
	}
	return append(args, "--unshare-pid", "--die-with-parent", "--new-session",
		"--tmpfs", "/run", "--clearenv", "--unshare-net", "--", "/bin/true")
}

// runner runs one command and returns its stderr. A non-nil filter is
// readable on descriptor seccompFD.
type runner func(ctx context.Context, filter []byte, name string, args ...string) ([]byte, error)

func runCommand(ctx context.Context, filter []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = waitDelay
	if filter != nil {
		r, err := filterPipe(filter)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		// A nil entry is closed in the child, so only the filter lands past stderr.
		cmd.ExtraFiles = make([]*os.File, seccompFD-2)
		cmd.ExtraFiles[seccompFD-3] = r
	}
	err := cmd.Run()
	return stderr.Bytes(), err
}

// filterPipe returns a pipe's read end holding filter and then EOF; bwrap reads
// its --seccomp descriptor to EOF. The write happens before any reader exists,
// so filter must fit a one-page pipe buffer (pipe(7)); seccompFilter is
// 8 bytes.
func filterPipe(filter []byte) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("seccomp filter pipe: %w", err)
	}
	_, werr := w.Write(filter)
	if err := errors.Join(werr, w.Close()); err != nil {
		_ = r.Close()
		return nil, fmt.Errorf("seccomp filter pipe: %w", err)
	}
	return r, nil
}

type probe struct {
	run     runner
	shim    string
	workDir string
	// kiroDir is bound like kiro-cli binds ~/.kiro, while it exists; "" for none.
	kiroDir       string
	appArmorAttrs []string
}

// checkAppArmorConfinement returns nil only when the first of paths that
// exists holds appArmorLabel. Docker ignores apparmor= on a host
// without AppArmor, which leaves the seccomp profile's mount rules unchecked.
func checkAppArmorConfinement(paths []string) error {
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read the container's AppArmor confinement: %w", err)
		}
		if strings.TrimSpace(string(raw)) != appArmorLabel {
			return fmt.Errorf("AppArmor confines the container as %q, want %q", capOutput(raw), appArmorLabel)
		}
		return nil
	}
	return fmt.Errorf("read the container's AppArmor confinement: none of %q exists: %w", paths, fs.ErrNotExist)
}

type verdict struct {
	err    error
	state  string
	proc   string
	output string
}

// check confirms the container's AppArmor confinement, then runs kiro-cli's
// probe and the command shape kiro-cli would pick from that probe's result.
// Only the second run decides: kiro-cli treats a failed probe as "no fresh
// /proc" and carries on, so the probe alone proves nothing.
func (p *probe) check(ctx context.Context) verdict {
	if _, err := os.Stat(p.shim); err != nil {
		return verdict{state: Unavailable, err: fmt.Errorf("bwrap shim %s: %w", p.shim, err)}
	}
	if err := checkAppArmorConfinement(p.appArmorAttrs); err != nil {
		return verdict{state: Unavailable, err: err}
	}
	_, probeErr := p.runOne(ctx, nil, kasProbeArgs)
	procSupported := probeErr == nil
	kiroDir := p.kiroDir
	if fi, err := os.Stat(kiroDir); err != nil || !fi.IsDir() {
		kiroDir = ""
	}
	out, err := p.runOne(ctx, seccompFilter, shapeArgs(p.workDir, kiroDir, procSupported))
	if err != nil {
		return verdict{state: Unavailable, err: err, output: capOutput(out)}
	}
	proc := "tmpfs"
	if procSupported {
		proc = "proc"
	}
	return verdict{state: Available, proc: proc}
}

func (p *probe) runOne(ctx context.Context, filter []byte, args []string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := p.run(runCtx, filter, p.shim, args...)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		err = fmt.Errorf("check interrupted: %w", errors.Join(ctx.Err(), err))
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		err = fmt.Errorf("sandboxed command did not finish within %s: %w", probeTimeout, errors.Join(runCtx.Err(), err))
	}
	return out, err
}

func capOutput(out []byte) string {
	s := strings.TrimSpace(string(out))
	if len(s) <= outputCap {
		return strings.ToValidUTF8(s, "\uFFFD")
	}
	cut := outputCap
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.ToValidUTF8(s[:cut], "\uFFFD") + "..."
}

type host struct {
	lookPath    func(string) (string, error)
	runUserRoot string
	// refuseDir leads an unavailable tab's PATH; the probe's shim directory
	// leads an available one's.
	refuseDir string
	probe     probe
	uid       int
}

// The host can take away what the sandbox needs while the server runs. While it is not
// available, or once a check has failed, the next look comes sooner.
const (
	checkEvery = time.Hour
	checkSoon  = time.Minute
)

// Choice is what the owner wants.
type Choice struct {
	// Folder is where a tab starts, which a sandboxed command may write to.
	Folder string
	On     bool
}

// Sandbox is the command sandbox of kiro-cli: what the owner wants, and what the last check on
// this machine said. Each new tab goes by both.
type Sandbox struct {
	deps   *host
	choice atomic.Pointer[Choice]
	last   atomic.Pointer[outcome]
	turned chan struct{}
	// checked is false from the moment it is turned on until a check has answered.
	checked atomic.Bool
}

// State is off, available or unavailable, for /healthz.
func (s *Sandbox) State() string { return s.last.Load().state }

// Ready reports whether a check has answered for the choice as it is now.
func (s *Sandbox) Ready() bool { return s.checked.Load() }

// Env is env as a new tab gets it.
func (s *Sandbox) Env(env []string) []string { return s.last.Load().env(env) }

// Set puts c in force for each tab that starts from now on. Until a check has answered, a tab
// finds a bwrap that refuses, so that no command runs outside a sandbox that is meant to be on.
func (s *Sandbox) Set(c Choice) {
	if old := s.choice.Swap(&c); old != nil && *old == c {
		return
	}
	s.checked.Store(!c.On)
	if c.On {
		s.last.Store(&outcome{state: Unavailable, bwrapDir: s.deps.refuseDir})
	} else {
		s.last.Store(&outcome{state: Off})
		warnStrayBwrap(s.deps.lookPath)
	}
	select {
	case s.turned <- struct{}{}:
	default:
	}
}

// Watch checks until ctx ends: at once after a new choice, and then again and again, since the
// host can take away what the sandbox needs.
func (s *Sandbox) Watch(ctx context.Context) {
	doubted := false
	for {
		select { // what turned it is in the choice that is read now
		case <-s.turned:
		default:
		}
		if c := s.choice.Load(); c.On {
			doubted = s.look(ctx, c, doubted)
		}
		if !s.wait(ctx, doubted) {
			return
		}
	}
}

// look checks once for c and reports whether the answer is in doubt: two checks in a row have to
// fail before an available sandbox counts as gone, since a busy machine can fail one.
func (s *Sandbox) look(ctx context.Context, c *Choice, doubted bool) bool {
	first := !s.checked.Load()
	from := s.deps.probe
	from.workDir = c.Folder
	v := from.check(ctx)
	if ctx.Err() != nil || s.choice.Load() != c {
		return doubted // about an older choice, whose successor has turned the wait
	}
	if !first && !doubted && v.state != Available && s.State() == Available {
		return true
	}
	if first || v.state != s.State() {
		s.last.Store(new(s.deps.follow(&v)))
		s.checked.Store(true)
	}
	return false
}

// wait is until the next check is due, and false once ctx has ended.
func (s *Sandbox) wait(ctx context.Context, doubted bool) bool {
	var due <-chan time.Time
	switch {
	case !s.choice.Load().On:
	case doubted || s.State() != Available:
		due = time.After(checkSoon)
	default:
		due = time.After(checkEvery)
	}
	select {
	case <-ctx.Done():
		return false
	case <-due:
	case <-s.turned:
	}
	return true
}

// outcome is what follows from one check.
type outcome struct {
	state string
	// bwrapDir leads every tab's PATH so kiro-cli resolves its bwrap there; ""
	// leaves PATH alone.
	bwrapDir string
}

// New is the sandbox of this machine, with c in force. home is the one that kiro-cli gets.
func New(c Choice, home string) *Sandbox {
	kiroDir := ""
	if home != "" {
		kiroDir = filepath.Join(home, ".kiro")
	}
	return start(c, &host{
		probe:       probe{run: runCommand, shim: filepath.Join(binDir, "bwrap"), kiroDir: kiroDir, appArmorAttrs: appArmorAttrPaths},
		runUserRoot: runUserRoot, refuseDir: refuseDir, lookPath: exec.LookPath, uid: os.Getuid(),
	})
}

func start(c Choice, on *host) *Sandbox {
	s := &Sandbox{deps: on, turned: make(chan struct{}, 1)}
	s.Set(c)
	return s
}

// follow logs v and answers what a tab gets by it.
func (deps *host) follow(v *verdict) outcome {
	if v.state != Available {
		slog.Warn(unavailableMsg, "detail", "The sandbox does not work on this host, so Kiro cannot run commands.",
			"error", v.err,
			"output", v.output,
			"hint", "in a new tab, every bwrap kiro-cli finds refuses to run, so it reports its sandbox as unavailable; the container usually lacks the seccomp and AppArmor profiles in the README section \"Turning on the command sandbox\"")
		return outcome{state: Unavailable, bwrapDir: deps.refuseDir}
	}
	slog.Info(availableMsg, "detail", "Kiro's commands run in the sandbox.", "proc", v.proc)
	dir := filepath.Join(deps.runUserRoot, strconv.Itoa(deps.uid))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Warn(runUserMsg, "detail", "The network mode \"common dependencies\" of the sandbox does not work. \"Block all\" and \"allow all\" do.", "path", dir, "error", err)
	}
	return outcome{state: Available, bwrapDir: filepath.Dir(deps.probe.shim)}
}

// warnStrayBwrap reports a bwrap on the server's PATH, which tabs inherit when
// the switch is off: kiro-cli would find it and could claim a sandbox it
// cannot run (#11941).
func warnStrayBwrap(lookPath func(string) (string, error)) {
	// exec.ErrDot still returns the path a shell would run, so path, not err,
	// decides.
	path, _ := lookPath("bwrap")
	if path == "" {
		return
	}
	slog.Warn(strayBwrapMsg, "detail", "The sandbox is off, and yet a bwrap is on PATH. Kiro can say that it is on, while no command runs.", "path", path,
		"hint", "remove that bwrap, or turn the command sandbox on in the settings, so that the server checks it and a tab finds only a bwrap that passed")
}

// env leads PATH in base with bwrapDir, and is base unchanged when that is "". The child keeps
// the LAST PATH= entry, so that is the one rewritten, in a fresh slice.
func (s *outcome) env(base []string) []string {
	if s.bwrapDir == "" {
		return base
	}
	env := slices.Clone(base)
	for i := len(env) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(env[i], "PATH="); ok {
			env[i] = "PATH=" + leadPath(s.bwrapDir, rest)
			return env
		}
	}
	return append(env, "PATH="+leadPath(s.bwrapDir, os.Getenv("PATH")))
}

// leadPath puts dir first; an empty rest adds no separator, because an empty
// PATH element means the current directory.
func leadPath(dir, rest string) string {
	if rest == "" {
		return dir
	}
	return dir + string(os.PathListSeparator) + rest
}
