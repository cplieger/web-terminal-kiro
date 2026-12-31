package sandbox

import (
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/web-terminal-kiro/internal/testchild"
)

type fakeSandboxResult struct {
	err error
	out string
}

// fakeSandboxRun answers each call with the next result and records the argv,
// whether the call carried a filter and whether it carried a deadline.
type fakeSandboxRun struct {
	calls       [][]string
	hadFilter   []bool
	hadDeadline []bool
	results     []fakeSandboxResult
}

func (f *fakeSandboxRun) run(ctx context.Context, filter []byte, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	f.hadFilter = append(f.hadFilter, filter != nil)
	_, ok := ctx.Deadline()
	f.hadDeadline = append(f.hadDeadline, ok)
	r := f.results[len(f.calls)-1]
	return []byte(r.out), r.err
}

func fakeShim(t *testing.T) string {
	t.Helper()
	shim := filepath.Join(t.TempDir(), "bwrap")
	if err := os.WriteFile(shim, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return shim
}

var errBwrap = errors.New("exit status 1")

func attrFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "current")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func missingFile(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "absent")
}

// shippedConfinement is the attr pair a container under the shipped profile
// exposes on a kernel with the AppArmor-specific file.
func shippedConfinement(t *testing.T) []string {
	t.Helper()
	return []string{attrFile(t, "web-terminal-kiro-sandbox (enforce)\n"), missingFile(t)}
}

// attrAbsent and attrDir stand for an attr path that does not exist and one
// that cannot be read as a file.
const (
	attrAbsent = "\x00absent"
	attrDir    = "\x00dir"
)

func TestCheckAppArmorConfinement(t *testing.T) {
	const shipped = "web-terminal-kiro-sandbox (enforce)\n"
	for _, tc := range []struct {
		name     string
		primary  string
		fallback string
		wantErr  string
		notExist bool
	}{
		{name: "the shipped profile in enforce mode passes", primary: shipped, fallback: attrAbsent},
		{name: "trailing whitespace is ignored", primary: "web-terminal-kiro-sandbox (enforce) \t\n\n", fallback: attrAbsent},
		{
			name: "complain mode is refused", primary: "web-terminal-kiro-sandbox (complain)\n", fallback: attrAbsent,
			wantErr: `"web-terminal-kiro-sandbox (complain)"`,
		},
		{
			name: "another profile is refused", primary: "docker-default (enforce)\n", fallback: attrAbsent,
			wantErr: `"docker-default (enforce)"`,
		},
		{
			name: "a profile whose name starts with the shipped one is refused", primary: "web-terminal-kiro-sandbox-test-1 (enforce)\n", fallback: attrAbsent,
			wantErr: `"web-terminal-kiro-sandbox-test-1 (enforce)"`,
		},
		{name: "unconfined is refused", primary: "unconfined\n", fallback: attrAbsent, wantErr: `"unconfined"`},
		{name: "an empty label is refused", primary: "", fallback: attrAbsent, wantErr: `as ""`},
		{name: "a missing AppArmor file falls back to the shared one", primary: attrAbsent, fallback: shipped},
		{name: "the shared file is not read when the AppArmor file exists", primary: "unconfined\n", fallback: shipped, wantErr: `"unconfined"`},
		{name: "both missing is refused", primary: attrAbsent, fallback: attrAbsent, wantErr: "none of", notExist: true},
		{name: "an unreadable AppArmor file is refused without falling back", primary: attrDir, fallback: shipped, wantErr: "is a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			for _, content := range []string{tc.primary, tc.fallback} {
				switch content {
				case attrAbsent:
					paths = append(paths, missingFile(t))
				case attrDir:
					paths = append(paths, t.TempDir())
				default:
					paths = append(paths, attrFile(t, content))
				}
			}
			err := checkAppArmorConfinement(paths)
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("err = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want one containing %s", err, tc.wantErr)
			}
			if got := errors.Is(err, fs.ErrNotExist); got != tc.notExist {
				t.Errorf("errors.Is(err, fs.ErrNotExist) = %v, want %v", got, tc.notExist)
			}
		})
	}
}

func TestSandboxProbe_check(t *testing.T) {
	shim, kiroDir := fakeShim(t), t.TempDir()
	probeArgv := []string{shim, "--ro-bind", "/", "/", "--proc", "/proc", "--", "/bin/true"}
	shapeArgv := func(proc ...string) []string {
		argv := []string{
			shim, "--seccomp", "9", "--ro-bind", "/", "/", "--tmpfs", "/tmp", "--bind", "/ws", "/ws",
			"--bind", kiroDir, kiroDir, "--dev", "/dev",
		}
		argv = append(argv, proc...)
		return append(argv, "--unshare-pid", "--die-with-parent", "--new-session",
			"--tmpfs", "/run", "--clearenv", "--unshare-net", "--", "/bin/true")
	}
	for _, tc := range []struct {
		name       string
		results    []fakeSandboxResult
		wantState  string
		wantProc   string
		wantOutput string
		wantShape  []string
	}{
		{
			name:      "probe and shape pass with a fresh proc",
			results:   []fakeSandboxResult{{}, {}},
			wantState: Available, wantProc: "proc",
			wantShape: shapeArgv("--proc", "/proc"),
		},
		{
			name:      "a failed probe falls back to an empty proc like kiro-cli",
			results:   []fakeSandboxResult{{err: errBwrap, out: "bwrap: Can't mount proc"}, {}},
			wantState: Available, wantProc: "tmpfs",
			wantShape: shapeArgv("--tmpfs", "/proc"),
		},
		{
			name:      "a passing probe does not make a failing shape available",
			results:   []fakeSandboxResult{{}, {err: errBwrap, out: "bwrap: Failed to make / slave: Permission denied\n"}},
			wantState: Unavailable, wantOutput: "bwrap: Failed to make / slave: Permission denied",
			wantShape: shapeArgv("--proc", "/proc"),
		},
		{
			name: "both failing is unavailable with the shape's stderr",
			results: []fakeSandboxResult{
				{err: errBwrap, out: "probe text"},
				{err: errBwrap, out: "bwrap: Creating new namespace failed: Operation not permitted"},
			},
			wantState: Unavailable, wantOutput: "bwrap: Creating new namespace failed: Operation not permitted",
			wantShape: shapeArgv("--tmpfs", "/proc"),
		},
		{
			name:      "a deadline error is an ordinary failure",
			results:   []fakeSandboxResult{{}, {err: context.DeadlineExceeded}},
			wantState: Unavailable,
			wantShape: shapeArgv("--proc", "/proc"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeSandboxRun{results: tc.results}
			p := probe{run: f.run, shim: shim, workDir: "/ws", kiroDir: kiroDir, appArmorAttrs: shippedConfinement(t)}
			v := p.check(t.Context())
			if v.state != tc.wantState {
				t.Errorf("state = %q, want %q", v.state, tc.wantState)
			}
			if v.proc != tc.wantProc {
				t.Errorf("proc = %q, want %q", v.proc, tc.wantProc)
			}
			if v.output != tc.wantOutput {
				t.Errorf("output = %q, want %q", v.output, tc.wantOutput)
			}
			if (v.err != nil) != (tc.wantState == Unavailable) {
				t.Errorf("err = %v, want an error exactly when unavailable", v.err)
			}
			if len(f.calls) != 2 {
				t.Fatalf("runner calls = %d, want 2 (kiro-cli's probe, then the command shape)", len(f.calls))
			}
			if !slices.Equal(f.calls[0], probeArgv) {
				t.Errorf("probe argv = %q, want kiro-cli's own probe %q", f.calls[0], probeArgv)
			}
			if !slices.Equal(f.calls[1], tc.wantShape) {
				t.Errorf("shape argv = %q, want %q", f.calls[1], tc.wantShape)
			}
			if f.hadFilter[0] || !f.hadFilter[1] {
				t.Errorf("filters = %v, want none for kiro-cli's probe and one for the command shape", f.hadFilter)
			}
			if !f.hadDeadline[0] || !f.hadDeadline[1] {
				t.Errorf("deadlines = %v, want every sandboxed run bounded", f.hadDeadline)
			}
		})
	}
	t.Run("a missing shim is unavailable without running anything", func(t *testing.T) {
		f := &fakeSandboxRun{}
		missing := filepath.Join(t.TempDir(), "bwrap")
		v := (&probe{run: f.run, shim: missing, workDir: "/ws"}).check(t.Context())
		if v.state != Unavailable {
			t.Errorf("state = %q, want unavailable", v.state)
		}
		if v.err == nil || !strings.Contains(v.err.Error(), missing) {
			t.Errorf("err = %v, want it to name the missing shim %s", v.err, missing)
		}
		if len(f.calls) != 0 {
			t.Errorf("runner calls = %q, want none", f.calls)
		}
	})
	t.Run("a container outside the shipped AppArmor profile is unavailable without running anything", func(t *testing.T) {
		f := &fakeSandboxRun{results: []fakeSandboxResult{{}, {}}}
		attrs := []string{attrFile(t, "unconfined\n"), missingFile(t)}
		v := (&probe{run: f.run, shim: shim, workDir: "/ws", appArmorAttrs: attrs}).check(t.Context())
		if v.state != Unavailable {
			t.Errorf("state = %q, want unavailable although bwrap would run", v.state)
		}
		if v.err == nil || !strings.Contains(v.err.Error(), `"unconfined"`) {
			t.Errorf("err = %v, want it to name the confinement it found", v.err)
		}
		if len(f.calls) != 0 {
			t.Errorf("runner calls = %q, want none", f.calls)
		}
	})
	t.Run("an interrupted check is not reported as a timeout", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		killed := errors.New("signal: killed")
		f := &fakeSandboxRun{results: []fakeSandboxResult{{err: killed}, {err: killed}}}
		v := (&probe{run: f.run, shim: shim, appArmorAttrs: shippedConfinement(t)}).check(ctx)
		if v.state != Unavailable {
			t.Errorf("state = %q, want unavailable", v.state)
		}
		if v.err == nil || !errors.Is(v.err, context.Canceled) || !strings.Contains(v.err.Error(), "interrupted") {
			t.Errorf("err = %v, want an interruption wrapping context.Canceled", v.err)
		}
		if v.err != nil && strings.Contains(v.err.Error(), "did not finish") {
			t.Errorf("err = %v, want no timeout wording for a cancelled parent", v.err)
		}
	})
	t.Run("a kiro dir that is gone means no bind for it", func(t *testing.T) {
		f := &fakeSandboxRun{results: []fakeSandboxResult{{}, {}}}
		gone := filepath.Join(t.TempDir(), ".kiro")
		(&probe{run: f.run, shim: shim, workDir: "/ws", kiroDir: gone, appArmorAttrs: shippedConfinement(t)}).check(t.Context())
		if len(f.calls) != 2 {
			t.Fatalf("runner calls = %d, want 2", len(f.calls))
		}
		if slices.Contains(f.calls[1], gone) || slices.Contains(f.calls[1], "") {
			t.Errorf("shape argv = %q, want no kiro bind and no empty argument", f.calls[1])
		}
	})
}

// Serial: it shortens the package-level probe budget.
func TestSandboxProbe_checkBoundsAHungBwrap(t *testing.T) {
	saved := probeTimeout
	probeTimeout = 20 * time.Millisecond
	t.Cleanup(func() { probeTimeout = saved })
	hang := func(ctx context.Context, _ []byte, _ string, _ ...string) ([]byte, error) {
		select {
		case <-ctx.Done():
			return nil, errors.New("signal: killed")
		case <-time.After(10 * time.Second):
			return nil, nil
		}
	}
	start := time.Now()
	v := (&probe{run: hang, shim: fakeShim(t), appArmorAttrs: shippedConfinement(t)}).check(t.Context())
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("check took %s, want it bounded by the per-run budget", elapsed)
	}
	if v.state != Unavailable {
		t.Errorf("state = %q, want unavailable", v.state)
	}
	if v.err == nil || !errors.Is(v.err, context.DeadlineExceeded) || !strings.Contains(v.err.Error(), "did not finish") {
		t.Errorf("err = %v, want a timeout wrapping context.DeadlineExceeded", v.err)
	}
}

func TestRunSandboxCommand(t *testing.T) {
	t.Run("returns stderr and the exit error", func(t *testing.T) {
		out, err := runCommand(t.Context(), nil, "/bin/sh", "-c", "echo out; echo 'bwrap: denied' >&2; exit 3")
		if got := strings.TrimSpace(string(out)); got != "bwrap: denied" {
			t.Errorf("output = %q, want stderr only", got)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 3 {
			t.Errorf("err = %v, want exit status 3", err)
		}
	})
	t.Run("a success returns no error", func(t *testing.T) {
		if _, err := runCommand(t.Context(), nil, "/bin/true"); err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	})
	t.Run("a filter is readable to EOF on descriptor 9", func(t *testing.T) {
		out, err := runCommand(t.Context(), []byte("filter bytes"), "/bin/sh", "-c", "cat <&9 >&2")
		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		if string(out) != "filter bytes" {
			t.Errorf("descriptor 9 held %q, want the filter", out)
		}
	})
}

func TestCapSandboxOutput(t *testing.T) {
	if got := capOutput([]byte("  bwrap: x\n")); got != "bwrap: x" {
		t.Errorf("short output = %q, want it trimmed", got)
	}
	long := strings.Repeat("a", outputCap-1) + "é" + "tail"
	got := capOutput([]byte(long))
	if want := strings.Repeat("a", outputCap-1) + "..."; got != want {
		t.Errorf("capped output = %q, want the cut moved back to a rune start", got)
	}
}

type fakeLookPath string

func (f fakeLookPath) look(string) (string, error) {
	if f == "" {
		return "", exec.ErrNotFound
	}
	return string(f), nil
}

// watchedSandbox is one that has started and is watched until ctx ends.
func watchedSandbox(ctx context.Context, on bool, run runner, shim, root string, attrs []string) *Sandbox {
	s := start(Choice{On: on, Folder: "/ws"}, &host{
		probe:       probe{run: run, shim: shim, appArmorAttrs: attrs},
		runUserRoot: root, refuseDir: "/refuse", lookPath: fakeLookPath("").look, uid: 4242,
	})
	go s.Watch(ctx)
	return s
}

// started is what a tab gets on deps once the first check has answered.
func started(t *testing.T, on bool, deps *host) outcome {
	t.Helper()
	s := start(Choice{On: on, Folder: "/ws"}, deps)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.Watch(ctx); close(done) }()
	for end := time.Now().Add(20 * time.Second); !s.Ready() && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	stop()
	<-done
	if !s.Ready() {
		t.Fatal("the first check has no answer after 20 seconds")
	}
	return *s.last.Load()
}

// bubblewrap stops working while the server runs, and works again.
func TestSandbox_followsWhatTheHostAllows(t *testing.T) {
	records := capture.Default(t)
	good, bad := []fakeSandboxResult{{}, {}}, []fakeSandboxResult{{err: errBwrap}, {err: errBwrap}}
	steps := []struct {
		after time.Duration
		check []fakeSandboxResult
		want  string
	}{
		{0, good, Available},
		{checkEvery, good, Available},
		{checkEvery, bad, Available}, // it may have been a busy moment
		{checkSoon, good, Available},
		{checkEvery, bad, Available},
		{checkSoon, bad, Unavailable},
		{checkSoon, bad, Unavailable},
		{checkSoon, good, Available},
		{checkEvery, good, Available},
	}
	f := &fakeSandboxRun{}
	for _, step := range steps {
		f.results = append(f.results, step.check...)
	}
	shim, root, attrs := fakeShim(t), t.TempDir(), shippedConfinement(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		s := watchedSandbox(ctx, true, f.run, shim, root, attrs)
		for i, step := range steps {
			time.Sleep(step.after)
			synctest.Wait()
			dir := filepath.Dir(shim)
			if step.want == Unavailable {
				dir = "/refuse"
			}
			if got := s.Env([]string{"PATH=/v"}); s.State() != step.want || !slices.Equal(got, []string{"PATH=" + dir + ":/v"}) {
				t.Errorf("step %d: %s, and a new tab has %q, want %s and %s first", i, s.State(), got, step.want, dir)
			}
		}
		stop()
		synctest.Wait()
	})
	if len(f.calls) != len(f.results) {
		t.Errorf("%d runs in all, want %d", len(f.calls), len(f.results))
	}
	if up, down := records.CountExact(availableMsg), records.CountExact(unavailableMsg); up != 2 || down != 1 {
		t.Errorf("the log says %d times that it is available and %d times that it is not, want each change once: %q", up, down, records.Messages())
	}
}

func TestSandbox_staysAsItIs(t *testing.T) {
	shim, root, attrs := fakeShim(t), t.TempDir(), shippedConfinement(t)
	t.Run("while it is off", func(t *testing.T) {
		f := &fakeSandboxRun{}
		synctest.Test(t, func(t *testing.T) {
			s := watchedSandbox(t.Context(), false, f.run, shim, root, attrs)
			time.Sleep(3 * checkEvery)
			synctest.Wait()
			if len(f.calls) != 0 || s.State() != Off {
				t.Errorf("%d runs and the state %q, want none and off", len(f.calls), s.State())
			}
		})
	})
	t.Run("when the server stops in the middle of a check", func(t *testing.T) {
		records := capture.Default(t)
		synctest.Test(t, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			runs := 0
			s := watchedSandbox(ctx, true, func(ctx context.Context, _ []byte, _ string, _ ...string) ([]byte, error) {
				switch runs++; {
				case runs <= 2: // the start
					return nil, nil
				case runs > 4: // the second check, whose failure would count
					stop()
				}
				return nil, errBwrap
			}, shim, root, attrs)
			time.Sleep(checkEvery + checkSoon)
			synctest.Wait()
			if runs < 5 || s.State() != Available || records.CountExact(unavailableMsg) != 0 {
				t.Errorf("the state is %q and the log %q, want no answer from half a check", s.State(), records.Messages())
			}
		})
	})
}

func TestSandbox_theFirstCheck(t *testing.T) {
	newDeps := func(t *testing.T, f *fakeSandboxRun, stray fakeLookPath) *host {
		return &host{
			probe:       probe{run: f.run, shim: fakeShim(t), appArmorAttrs: shippedConfinement(t)},
			runUserRoot: t.TempDir(),
			refuseDir:   "/refuse",
			lookPath:    stray.look,
			uid:         4242,
		}
	}
	t.Run("off runs nothing and logs nothing", func(t *testing.T) {
		records := capture.Default(t)
		f := &fakeSandboxRun{}
		if got := started(t, false, newDeps(t, f, "")); got != (outcome{state: Off}) {
			t.Errorf("runtime = %+v, want off with tabs' PATH left alone", got)
		}
		if len(f.calls) != 0 || records.Len() != 0 {
			t.Errorf("calls = %q, log = %q, want neither", f.calls, records.Messages())
		}
	})
	t.Run("off still names a bwrap kiro-cli would find", func(t *testing.T) {
		records := capture.Default(t)
		started(t, false, newDeps(t, &fakeSandboxRun{}, "/config/tools/bin/bwrap"))
		if records.CountLevel(slog.LevelWarn, strayBwrapMsg) != 1 || !records.HasAttr(strayBwrapMsg, "path", "/config/tools/bin/bwrap") {
			t.Errorf("log = %q, want one stray-bwrap Warn naming its path", records.Messages())
		}
	})
	t.Run("available logs info and creates the proxy directory", func(t *testing.T) {
		records := capture.Default(t)
		f := &fakeSandboxRun{results: []fakeSandboxResult{{err: errBwrap}, {}}}
		deps := newDeps(t, f, "")
		want := outcome{state: Available, bwrapDir: filepath.Dir(deps.probe.shim)}
		if got := started(t, true, deps); got != want {
			t.Errorf("runtime = %+v, want %+v (tabs find the checked shim)", got, want)
		}
		if records.CountLevel(slog.LevelInfo, availableMsg) != 1 || !records.HasAttr(availableMsg, "proc", "tmpfs") {
			t.Errorf("log = %q, want one Info with proc=tmpfs", records.Messages())
		}
		if records.CountLevel(slog.LevelWarn, "") != 0 {
			t.Errorf("log = %q, want no Warn", records.Messages())
		}
		fi, err := os.Stat(filepath.Join(deps.runUserRoot, strconv.Itoa(deps.uid)))
		if err != nil {
			t.Fatalf("proxy directory: %v", err)
		}
		if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("proxy directory mode = %v, want a 0700 directory", fi.Mode())
		}
	})
	t.Run("an uncreatable proxy directory warns and stays available", func(t *testing.T) {
		records := capture.Default(t)
		f := &fakeSandboxRun{results: []fakeSandboxResult{{}, {}}}
		deps := newDeps(t, f, "")
		file := filepath.Join(deps.runUserRoot, "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		deps.runUserRoot = file
		if got := started(t, true, deps).state; got != Available {
			t.Errorf("state = %q, want available", got)
		}
		if records.CountLevel(slog.LevelWarn, runUserMsg) != 1 {
			t.Errorf("log = %q, want one Warn for the proxy directory", records.Messages())
		}
	})
	t.Run("an unconfined container warns unavailable and hides bwrap from tabs", func(t *testing.T) {
		records := capture.Default(t)
		f := &fakeSandboxRun{results: []fakeSandboxResult{{}, {}}}
		deps := newDeps(t, f, "")
		deps.probe.appArmorAttrs = []string{missingFile(t), attrFile(t, "unconfined\n")}
		if got := started(t, true, deps); got != (outcome{state: Unavailable, bwrapDir: "/refuse"}) {
			t.Errorf("runtime = %+v, want unavailable with tabs finding the refusing bwrap", got)
		}
		if records.CountExact(unavailableMsg) != 1 || records.CountExact(availableMsg) != 0 {
			t.Errorf("log = %q, want one unavailable Warn and no available Info", records.Messages())
		}
		if len(f.calls) != 0 {
			t.Errorf("runner calls = %q, want none", f.calls)
		}
	})
	t.Run("unavailable warns with the error and bwrap's text", func(t *testing.T) {
		records := capture.Default(t)
		f := &fakeSandboxRun{results: []fakeSandboxResult{{err: errBwrap}, {err: errBwrap, out: "bwrap: No permissions"}}}
		deps := newDeps(t, f, "/usr/local/bin/bwrap")
		if got := started(t, true, deps); got != (outcome{state: Unavailable, bwrapDir: "/refuse"}) {
			t.Errorf("runtime = %+v, want unavailable with tabs finding the refusing bwrap", got)
		}
		if records.CountLevel(slog.LevelWarn, "") != 1 || records.CountExact(unavailableMsg) != 1 {
			t.Errorf("log = %q, want exactly the one unavailable Warn", records.Messages())
		}
		if !records.HasAttr(unavailableMsg, "output", "bwrap: No permissions") || !records.HasAttr(unavailableMsg, "error", errBwrap.Error()) {
			t.Errorf("log = %q, want the error and bwrap's stderr on the Warn", records.Messages())
		}
		if _, err := os.Stat(filepath.Join(deps.runUserRoot, strconv.Itoa(deps.uid))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("proxy directory stat = %v, want it not created", err)
		}
	})
}

func TestOutcome_env(t *testing.T) {
	available := outcome{state: Available, bwrapDir: binDir}
	t.Run("available leads the last PATH and leaves the input alone", func(t *testing.T) {
		in := []string{"PATH=/first", "FOO=1", "PATH=/v:/usr/bin"}
		got := available.env(in)
		want := []string{"PATH=/first", "FOO=1", "PATH=" + binDir + ":/v:/usr/bin"}
		if !slices.Equal(got, want) {
			t.Errorf("env = %q, want %q", got, want)
		}
		if in[2] != "PATH=/v:/usr/bin" {
			t.Errorf("input PATH = %q, want it unmodified", in[2])
		}
	})
	t.Run("no overlay builds PATH from the server's", func(t *testing.T) {
		t.Setenv("PATH", "/usr/bin:/bin")
		got := available.env(nil)
		if want := []string{"PATH=" + binDir + ":/usr/bin:/bin"}; !slices.Equal(got, want) {
			t.Errorf("env = %q, want %q", got, want)
		}
	})
	t.Run("an empty server PATH adds no separator", func(t *testing.T) {
		t.Setenv("PATH", "")
		got := available.env(nil)
		if want := []string{"PATH=" + binDir}; !slices.Equal(got, want) {
			t.Errorf("env = %q, want %q", got, want)
		}
	})
	t.Run("off returns the overlay unchanged", func(t *testing.T) {
		got := (&outcome{state: Off}).env([]string{"PATH=/v"})
		if !slices.Equal(got, []string{"PATH=/v"}) {
			t.Errorf("env = %q, want the base overlay", got)
		}
	})
	t.Run("unavailable leads PATH with the refusing bwrap", func(t *testing.T) {
		unavailable := outcome{state: Unavailable, bwrapDir: refuseDir}
		got := unavailable.env([]string{"PATH=/config/tools/bin:/usr/bin"})
		if want := []string{"PATH=" + refuseDir + ":/config/tools/bin:/usr/bin"}; !slices.Equal(got, want) {
			t.Errorf("env = %q, want %q", got, want)
		}
	})
}

func writeExecutable(t *testing.T, path string, body []byte) {
	t.Helper()
	// ETXTBSY: https://go.dev/issue/22315
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
}

// shimExecing writes sandbox/bwrap.sh into dir with its bwrap replaced by a
// script with body, and returns the shim's path.
func shimExecing(t *testing.T, dir, body string) string {
	t.Helper()
	const libexecBwrap = "/opt/web-terminal-kiro/libexec/bwrap"
	shim, err := os.ReadFile(filepath.Join("../../sandbox", "bwrap.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(shim), libexecBwrap); n != 1 {
		t.Fatalf("../../sandbox/bwrap.sh names %s %d times, want once", libexecBwrap, n)
	}
	fake := filepath.Join(dir, "bwrap-real")
	writeExecutable(t, fake, []byte(body))
	shimPath := filepath.Join(dir, "bwrap")
	writeExecutable(t, shimPath, []byte(strings.Replace(string(shim), libexecBwrap, testchild.Quote(fake), 1)))
	return shimPath
}

func TestSandboxShim_execsBwrapWithTheNamespacesKiroCLIOmits(t *testing.T) {
	shimPath := shimExecing(t, t.TempDir(), "#!/bin/sh\necho \"pid=$$\"\nfor a; do printf '[%s]\\n' \"$a\"; done\n")
	args := append(slices.Clone(kasProbeArgs), "two words", "")
	cmd := exec.CommandContext(t.Context(), shimPath, args...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("shim: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if want := "pid=" + strconv.Itoa(cmd.Process.Pid); got[0] != want {
		t.Errorf("bwrap ran as %s, want %s: the shim must exec it so kiro-cli's signals reach bwrap", got[0], want)
	}
	want := []string{"[--unshare-user]", "[--unshare-pid]"}
	for _, a := range args {
		want = append(want, "["+a+"]")
	}
	if !slices.Equal(got[1:], want) {
		t.Errorf("bwrap argv = %q, want %q", got[1:], want)
	}
}

// Serial: it sets PATH.
func TestSandboxRuntime_unavailableTabsResolveOnlyTheRefusingBwrap(t *testing.T) {
	refuser, err := os.ReadFile(filepath.Join("../../sandbox", "bwrap-unavailable.sh"))
	if err != nil {
		t.Fatal(err)
	}
	refuseDir, toolsDir, laterDir := t.TempDir(), t.TempDir(), t.TempDir()
	writeExecutable(t, filepath.Join(refuseDir, "bwrap"), refuser)
	stray := []byte("#!/bin/sh\nexit 0\n")
	writeExecutable(t, filepath.Join(toolsDir, "bwrap"), stray)
	basePath := toolsDir + string(os.PathListSeparator) + laterDir
	t.Setenv("PATH", basePath)
	if got, err := exec.LookPath("bwrap"); err != nil || got != filepath.Join(toolsDir, "bwrap") {
		t.Fatalf("LookPath on the base PATH = %q, %v; want the stray bwrap installed before start", got, err)
	}

	tab := &outcome{state: Unavailable, bwrapDir: refuseDir}
	writeExecutable(t, filepath.Join(laterDir, "bwrap"), stray)
	env := tab.env([]string{"PATH=" + basePath})
	tabPath, ok := strings.CutPrefix(env[len(env)-1], "PATH=")
	if !ok {
		t.Fatalf("tab env = %q, want PATH last", env)
	}
	t.Setenv("PATH", tabPath)
	got, err := exec.LookPath("bwrap")
	if err != nil || got != filepath.Join(refuseDir, "bwrap") {
		t.Fatalf("a tab resolves bwrap to %q, %v; want the refusing one ahead of the strays", got, err)
	}

	cmd := exec.CommandContext(t.Context(), got, kasProbeArgs...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if exitErr, ok := errors.AsType[*exec.ExitError](runErr); !ok || exitErr.ExitCode() != 127 {
		t.Errorf("kiro-cli's probe through it = %v, want exit status 127, which kiro-cli reads as unavailable", runErr)
	}
	if strings.Contains(stderr.String(), "bwrap: execvp ") {
		t.Errorf("stderr = %q carries \"bwrap: execvp \", which makes kiro-cli report its sandbox as on", stderr.String())
	}
	if !strings.Contains(stderr.String(), "server log") {
		t.Errorf("stderr = %q, want it to point at the server log", stderr.String())
	}
}

// The fake reads the descriptor each --seccomp names to EOF, as bwrap does
// (bubblewrap.c seccomp_program_new), through the shipped shim.
func TestSandboxProbe_checkHandsBwrapAnAllowAllFilterThroughTheShim(t *testing.T) {
	dir := t.TempDir()
	filter := filepath.Join(dir, "filter")
	shim := shimExecing(t, dir, "#!/bin/sh\nwhile [ $# -gt 0 ]; do\n"+
		"  if [ \"$1\" = --seccomp ]; then eval \"cat <&$2\" >"+testchild.Quote(filter)+" || exit 1; fi\n"+
		"  shift\ndone\n")
	p := probe{run: runCommand, shim: shim, workDir: dir, appArmorAttrs: shippedConfinement(t)}
	if v := p.check(t.Context()); v.state != Available {
		t.Fatalf("state = %q (err %v, output %q), want available", v.state, v.err, v.output)
	}
	got, err := os.ReadFile(filter)
	if err != nil {
		t.Fatalf("no --seccomp descriptor reached bwrap: %v", err)
	}
	// One struct sock_filter (linux/filter.h): BPF_RET|BPF_K is 0x06
	// (linux/bpf_common.h), SECCOMP_RET_ALLOW is 0x7fff0000 (linux/seccomp.h).
	if len(got) != 8 {
		t.Fatalf("filter = % x, want one 8-byte instruction", got)
	}
	if code, k := binary.NativeEndian.Uint16(got[0:2]), binary.NativeEndian.Uint32(got[4:8]); code != 0x06 || got[2] != 0 || got[3] != 0 || k != 0x7fff0000 {
		t.Errorf("filter = code %#x jt %d jf %d k %#x, want ret allow: code 0x6 jt 0 jf 0 k 0x7fff0000", code, got[2], got[3], k)
	}
}

// Serial: capture.Default swaps the process-global logger.
func TestSandbox_aBwrapThatCannotLoadASeccompFilterIsUnavailable(t *testing.T) {
	const refusal = "bwrap: prctl(PR_SET_SECCOMP): Operation not permitted"
	records := capture.Default(t)
	shim := filepath.Join(t.TempDir(), "bwrap")
	writeExecutable(t, shim, []byte("#!/bin/sh\nfor a; do\n"+
		"  if [ \"$a\" = --seccomp ]; then echo "+testchild.Quote(refusal)+" >&2; exit 1; fi\n"+
		"done\n"))
	deps := &host{
		probe:       probe{run: runCommand, shim: shim, workDir: t.TempDir(), appArmorAttrs: shippedConfinement(t)},
		runUserRoot: t.TempDir(),
		refuseDir:   "/refuse",
		lookPath:    fakeLookPath("").look,
		uid:         4242,
	}
	if got := started(t, true, deps); got != (outcome{state: Unavailable, bwrapDir: "/refuse"}) {
		t.Errorf("runtime = %+v, want unavailable with tabs finding the refusing bwrap", got)
	}
	if records.CountExact(unavailableMsg) != 1 || !records.HasAttr(unavailableMsg, "output", refusal) {
		t.Errorf("log = %q, want one unavailable Warn carrying bwrap's refusal", records.Messages())
	}
}

// A switch that is turned on holds at once: until the check has answered, no tab finds a bwrap
// that runs a command.
func TestSandbox_turnedOnWhileTheServerRuns(t *testing.T) {
	capture.Default(t)
	shim, root, attrs := fakeShim(t), t.TempDir(), shippedConfinement(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		answer := make(chan struct{})
		s := watchedSandbox(ctx, false, func(context.Context, []byte, string, ...string) ([]byte, error) {
			<-answer
			return nil, nil
		}, shim, root, attrs)
		if !s.Ready() || s.State() != Off {
			t.Errorf("off: ready %v, %s", s.Ready(), s.State())
		}
		s.Set(Choice{On: true, Folder: "/ws"})
		synctest.Wait()
		if got := s.Env([]string{"PATH=/v"}); s.Ready() || got[0] != "PATH=/refuse:/v" {
			t.Errorf("before the check has answered: ready %v, a tab has %q", s.Ready(), got)
		}
		close(answer)
		synctest.Wait()
		if got := s.Env([]string{"PATH=/v"}); !s.Ready() || got[0] != "PATH="+filepath.Dir(shim)+":/v" {
			t.Errorf("after it: ready %v, a tab has %q", s.Ready(), got)
		}
		s.Set(Choice{Folder: "/ws"})
		if got := s.Env([]string{"PATH=/v"}); !s.Ready() || s.State() != Off || got[0] != "PATH=/v" {
			t.Errorf("turned off: ready %v, %s, a tab has %q", s.Ready(), s.State(), got)
		}
		stop()
		synctest.Wait()
	})
}
