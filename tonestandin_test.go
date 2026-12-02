package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/cplieger/web-terminal-kiro/internal/testchild"
)

const (
	wantChime = "\x1b[3;5;13,~\x1b[3;5;17,~\x1b[3;13;20,~"
	wantPulse = "\x1b[3;5;5,~\x1b[3;5;10,~\x1b[3;5;5,~\x1b[3;5;10,~"

	// paplayLauncherName is the TestMain arm that starts a paplay child with SIGHUP and
	// SIGWINCH caught, so the child starts with both at their defaults whatever the test
	// process inherited (an ignored disposition survives execve, a caught one does not).
	paplayLauncherName = "paplay-launcher"
	// paplaySigIgnEnv makes the paplay arm check, at entry and again at its write, which
	// signals the process ignores.
	paplaySigIgnEnv = "PAPLAY_TEST_SIGIGN"

	sigIgnHUP   = 1 << (syscall.SIGHUP - 1)
	sigIgnWINCH = 1 << (syscall.SIGWINCH - 1)
)

// Linux delivers a process-group signal to the main thread first (complete_signal,
// https://github.com/torvalds/linux/blob/master/kernel/signal.c), so pinning a paplay
// child's write there makes a resize reach the writing thread.
func init() {
	if slices.Contains(toneStandinNames, filepath.Base(os.Args[0])) {
		runtime.LockOSThread()
	}
}

type ttySpy struct {
	writes   []string
	closed   bool
	writeErr error
	closeErr error
}

func (s *ttySpy) Write(p []byte) (int, error) {
	s.writes = append(s.writes, string(p))
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	return len(p), nil
}

func (s *ttySpy) Close() error {
	s.closed = true
	return s.closeErr
}

func (s *ttySpy) open() (io.WriteCloser, error) { return s, nil }

func TestToneRunWritesTheToneInOneWrite(t *testing.T) {
	cases := []struct {
		name, path, want string
	}{
		{"chime", "/tmp/kiro-tone-ab12/chime.wav", wantChime},
		{"pulse", "/tmp/kiro-tone-ab12/pulse.wav", wantPulse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spy := &ttySpy{}
			var stderr bytes.Buffer
			if code := toneRun([]string{tc.path}, spy.open, &stderr); code != 0 {
				t.Errorf("exit = %d, want 0", code)
			}
			if !slices.Equal(spy.writes, []string{tc.want}) {
				t.Errorf("writes = %q, want one write of %q", spy.writes, tc.want)
			}
			if !spy.closed {
				t.Error("the terminal was not closed")
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want nothing", stderr.String())
			}
		})
	}
}

func TestToneRunRefusesAnythingButOneToneFile(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"another name", []string{"/tmp/kiro-tone-ab12/beep.wav"}},
		{"a suffix after the name", []string{"/tmp/kiro-tone-ab12/chime.wav.bak"}},
		{"no argument", nil},
		{"two arguments", []string{"/tmp/a/chime.wav", "/tmp/a/pulse.wav"}},
		{"an option before the file", []string{"--volume=1", "chime.wav"}},
		{"an option ending in the name", []string{"--volume=/tmp/chime.wav"}},
		{"a lone dash", []string{"-"}},
		{"a control character in the directory", []string{"/tmp/a\x1b[2Jb/chime.wav"}},
		{"a DEL in the directory", []string{"/tmp/a\x7fb/chime.wav"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opened := false
			open := func() (io.WriteCloser, error) {
				opened = true
				return &ttySpy{}, nil
			}
			var stderr bytes.Buffer
			if code := toneRun(tc.args, open, &stderr); code != 2 {
				t.Errorf("exit = %d, want 2", code)
			}
			if got := stderr.String(); got != "paplay: unsupported arguments\n" {
				t.Errorf("stderr = %q, want the fixed refusal line", got)
			}
			if opened {
				t.Error("the terminal was opened for a refused argument list")
			}
		})
	}
}

func TestToneRunReportsATerminalFailure(t *testing.T) {
	failure := errors.New("input/output error")
	cases := []struct {
		name string
		open func() (io.WriteCloser, error)
	}{
		{"open", func() (io.WriteCloser, error) { return nil, failure }},
		{"write", (&ttySpy{writeErr: failure}).open},
		{"close", (&ttySpy{closeErr: failure}).open},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := toneRun([]string{"/tmp/kiro-tone-ab12/chime.wav"}, tc.open, &stderr); code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
			if want := "paplay: write to the terminal: input/output error\n"; stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}

// paplayCommand runs this test binary as argv0 in a new session, with slave as its
// controlling terminal when it is not nil, and stdin on /dev/null as kiro-cli's
// stdio:"ignore" leaves it.
func paplayCommand(t *testing.T, argv0 string, slave *os.File, extraEnv []string, args ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, args...)
	cmd.Args[0] = filepath.Join(t.TempDir(), argv0)
	cmd.Env = testchild.Env(extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if slave != nil {
		cmd.ExtraFiles = []*os.File{slave}
		cmd.SysProcAttr.Setctty = true
		cmd.SysProcAttr.Ctty = 3 // ExtraFiles[0] in the child
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	return cmd, &stderr
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	}
	t.Fatalf("run the paplay child: %v", err)
	return -1
}

// readUntil reads master until it has read want bytes or the deadline passes.
func readUntil(t *testing.T, master *os.File, want int) string {
	t.Helper()
	if err := master.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var out []byte
	buf := make([]byte, 256)
	for len(out) < want {
		n, err := master.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			t.Fatalf("read the pty master after %q: %v", out, err)
		}
	}
	return string(out)
}

func TestPaplayWritesToItsControllingTerminal(t *testing.T) {
	master, slave := openPTY(t)
	const before, after = "before\x1b[2;3H", "after\x1b[K"
	if _, err := slave.Write([]byte(before)); err != nil {
		t.Fatal(err)
	}
	cmd, stderr := paplayCommand(t, "paplay", slave, nil, "/tmp/kiro-tone-ab12/chime.wav")
	start := time.Now()
	code := exitCode(t, cmd.Run())
	elapsed := time.Since(start)
	if _, err := slave.Write([]byte(after)); err != nil {
		t.Fatal(err)
	}

	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit = %d, stderr %q; want 0 and nothing", code, stderr.String())
	}
	if elapsed > time.Second {
		t.Errorf("paplay took %v to exit, want under a second", elapsed)
	}
	want := before + wantChime + after
	if got := readUntil(t, master, len(want)); got != want {
		t.Errorf("the terminal read %q, want %q", got, want)
	}
}

func TestPaplayWithoutAControllingTerminalNamesIt(t *testing.T) {
	cmd, stderr := paplayCommand(t, "paplay", nil, nil, "/tmp/kiro-tone-ab12/chime.wav")
	if code := exitCode(t, cmd.Run()); code != 1 {
		t.Errorf("exit = %d, want 1 (stderr %q)", code, stderr.String())
	}
	if want := "paplay: write to the terminal: open /dev/tty: "; !strings.HasPrefix(stderr.String(), want) ||
		strings.Count(stderr.String(), "\n") != 1 {
		t.Errorf("stderr = %q, want one line starting %q", stderr.String(), want)
	}
}

// The paplay child exits 3 at its write unless SIGHUP and SIGWINCH are ignored by then,
// and 4 at entry if either was ignored before toneMain ran.
func TestPaplayIgnoresHangupAndResizeBeforeItsWrite(t *testing.T) {
	master, slave := openPTY(t)
	cmd, stderr := paplayCommand(t, paplayLauncherName, slave, []string{paplaySigIgnEnv + "=1"},
		"/tmp/kiro-tone-ab12/pulse.wav")
	if code := exitCode(t, cmd.Run()); code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit = %d, stderr %q; want 0 and nothing", code, stderr.String())
	}
	if got := readUntil(t, master, len(wantPulse)); got != wantPulse {
		t.Errorf("the terminal read %q, want %q", got, wantPulse)
	}
}

// A resize signals the foreground process group, and a caught signal pending during a
// write to a full terminal ends write(2) with a short count. The test fills the terminal,
// waits for the child to block in its write, resizes once while it is blocked, then drains
// while another writer competes for the room and every further resize changes the size.
func TestPaplayWritesOneUnbrokenToneThroughAResize(t *testing.T) {
	master, slave := openPTY(t)
	fillTerminal(t, slave.Name())

	cmd, stderr := paplayCommand(t, "paplay", slave, nil, "/tmp/kiro-tone-ab12/chime.wav")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	awaitBlockedWrite(t, cmd.Process.Pid)
	rows, cols := winsize(t, master)
	if err := setWinsize(master, rows+1, cols); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	resized := make(chan error, 1)
	go func() {
		for i := uint16(1); ; i++ {
			select {
			case <-stop:
				resized <- nil
				return
			default:
			}
			if err := setWinsize(master, rows+1+i%2, cols); err != nil {
				resized <- err
				return
			}
		}
	}()
	competing := make(chan struct{})
	go func() {
		defer close(competing)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := slave.Write([]byte("################")); err != nil {
				return
			}
		}
	}()
	var out bytes.Buffer
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = io.Copy(&out, master) // ends with EIO once every slave fd is closed
	}()
	code := exitCode(t, cmd.Wait())
	close(stop)
	if err := <-resized; err != nil {
		t.Error(err)
	}
	_ = slave.Close()
	<-competing
	<-readDone

	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit = %d, stderr %q; want 0 and nothing", code, stderr.String())
	}
	if !strings.Contains(out.String(), wantChime) {
		t.Errorf("the terminal did not receive the chime unbroken (first note at %d of %d bytes read)",
			strings.Index(out.String(), "\x1b[3;"), out.Len())
	}
}

// fillTerminal writes to the terminal at path until its output queue is full. It opens its own non-blocking description, so the child's /dev/tty
// stays blocking. The kernel moves queued output to the master side after a write returns,
// so a full queue can gain room a moment later: the fill ends only when three pauses in a
// row free nothing.
func fillTerminal(t *testing.T, path string) {
	t.Helper()
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NOCTTY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer syscall.Close(fd)
	chunk := bytes.Repeat([]byte("#"), 512)
	for idle := 0; idle < 3; {
		_, err := syscall.Write(fd, chunk)
		switch {
		case errors.Is(err, syscall.EAGAIN):
			idle++
			time.Sleep(20 * time.Millisecond)
		case err != nil:
			t.Fatalf("fill %s: %v", path, err)
		default:
			idle = 0
		}
	}
}

// awaitBlockedWrite waits until one of pid's threads is blocked in write(2) to a descriptor
// other than stderr, as /proc/<pid>/task/<tid>/syscall reports it.
func awaitBlockedWrite(t *testing.T, pid int) {
	t.Helper()
	want := strconv.Itoa(syscall.SYS_WRITE) + " "
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		tasks, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/syscall", pid))
		for _, f := range tasks {
			b, err := os.ReadFile(f) // #nosec G304 -- a /proc path built from the child's pid
			if err == nil && strings.HasPrefix(string(b), want) && !strings.HasPrefix(string(b), want+"0x2 ") {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the paplay child never blocked writing to its terminal")
}

func winsize(t *testing.T, master *os.File) (rows, cols uint16) {
	t.Helper()
	var ws struct{ row, col, xpixel, ypixel uint16 }
	if err := ioctlMaster(master, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)); err != nil {
		t.Fatal(err)
	}
	return ws.row, ws.col
}

// setWinsize resizes the terminal and reports an error unless the size reads back changed.
func setWinsize(master *os.File, rows, cols uint16) error {
	ws := struct{ row, col, xpixel, ypixel uint16 }{rows, cols, 0, 0}
	if err := ioctlMaster(master, syscall.TIOCSWINSZ, unsafe.Pointer(&ws)); err != nil {
		return err
	}
	var got struct{ row, col, xpixel, ypixel uint16 }
	if err := ioctlMaster(master, syscall.TIOCGWINSZ, unsafe.Pointer(&got)); err != nil {
		return err
	}
	if got.row != rows || got.col != cols {
		return fmt.Errorf("the terminal is %dx%d after a resize to %dx%d", got.row, got.col, rows, cols)
	}
	return nil
}

func ioctlMaster(master *os.File, req uintptr, arg unsafe.Pointer) error {
	conn, err := master.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := conn.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return fmt.Errorf("ioctl %#x on the pty master: %w", req, errno)
	}
	return nil
}

// paplayChildMain is TestMain's paplay arm.
func paplayChildMain() int {
	if _, ok := os.LookupEnv(paplaySigIgnEnv); !ok {
		return toneMain(os.Args[1:], openControllingTTY, os.Stderr)
	}
	if ign, err := ignoredSignals(); err != nil || ign&(sigIgnHUP|sigIgnWINCH) != 0 {
		fmt.Fprintf(os.Stderr, "paplay: SigIgn %#x at entry (%v), want SIGHUP and SIGWINCH at their defaults\n", ign, err)
		return 4
	}
	open := func() (io.WriteCloser, error) {
		tty, err := openControllingTTY()
		if err != nil {
			return nil, err
		}
		return sigIgnCheckingWriter{tty}, nil
	}
	return toneMain(os.Args[1:], open, os.Stderr)
}

type sigIgnCheckingWriter struct{ io.WriteCloser }

func (w sigIgnCheckingWriter) Write(p []byte) (int, error) {
	if ign, err := ignoredSignals(); err != nil || ign&(sigIgnHUP|sigIgnWINCH) != sigIgnHUP|sigIgnWINCH {
		fmt.Fprintf(os.Stderr, "paplay: SigIgn %#x at the write (%v), want SIGHUP and SIGWINCH ignored\n", ign, err)
		os.Exit(3)
	}
	return w.WriteCloser.Write(p)
}

// ignoredSignals reads the SigIgn mask of /proc/self/status, where signal n is bit n-1.
func ignoredSignals() (uint64, error) {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(raw)) {
		if mask, ok := strings.CutPrefix(line, "SigIgn:"); ok {
			return strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
		}
	}
	return 0, errors.New("no SigIgn line in /proc/self/status")
}

// paplayLauncherMain is TestMain's launcher arm: it runs a paplay child with its own
// arguments and environment and exits with the child's code.
func paplayLauncherMain() int {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP, syscall.SIGWINCH)
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, paplayLauncherName+":", err)
		return 125
	}
	cmd := exec.CommandContext(context.Background(), self, os.Args[1:]...)
	cmd.Args[0] = filepath.Join(filepath.Dir(os.Args[0]), "paplay")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, paplayLauncherName+":", err)
		return 125
	}
	return 0
}

// TestDockerfileLinksPaplay: kiro-cli plays a tone by running paplay, so the runtime image
// links that name to the server binary.
func TestDockerfileLinksPaplay(t *testing.T) {
	requireRuntimeLink(t, "/usr/bin/paplay")
}

// TestSpawnEnvLeavesKiroSoundOn: kiro-cli skips every tone while KIRO_DISABLE_SOUND is set
// (tui.js 3.8.0 `E3o`), so no kiro-cli process this server starts carries it. Every overlay
// contributor main.go wires is real here. Serial: noPresetKasNode sets the environment.
func TestSpawnEnvLeavesKiroSoundOn(t *testing.T) {
	noPresetKasNode(t)
	in := newKiroInstall(t)
	in.unpack(t, validatedNode, true)
	d := newTestDeps(true)
	d.sessionEnv = sandboxRuntime{state: sandboxAvailable, bwrapDir: sandboxBinDir}.
		sessionEnv(func() []string { return []string{"PATH=/config/tools/bin"} })
	d.engineEnv = in.tuning().env

	for name, env := range map[string][]string{"kiroSpawnEnv": kiroSpawnEnv(nil), "childEnv": d.childEnv()} {
		for _, kv := range env {
			if key, _, _ := strings.Cut(kv, "="); key == "KIRO_DISABLE_SOUND" {
				t.Errorf("%s sets %s, which silences kiro-cli's tones", name, kv)
			}
		}
	}
}
