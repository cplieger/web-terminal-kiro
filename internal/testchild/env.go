// Package testchild builds the environment of a child process that runs the test binary.
package testchild

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// Env returns the process environment followed by extra, for a child that runs this test binary.
// Under -race it ends with a GORACE that keeps the inherited race options and adds
// atexit_sleep_ms=0: a race-built binary otherwise sleeps that long, 1000 ms by default, on every
// exit with status 0 (https://go.dev/doc/articles/race_detector#Options). os/exec keeps the last
// value of a repeated variable, so neither extra nor anything appended later may set GORACE.
func Env(extra ...string) []string {
	env := append(os.Environ(), extra...)
	if raceEnabled {
		env = append(env, "GORACE="+strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	}
	return env
}

// Quote is s as one word for sh.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// WriteProgram writes a program that a test runs at once: under the fork lock, so that no
// child of another test holds it open for writing (https://go.dev/issue/22315).
func WriteProgram(t testing.TB, path string, body []byte) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := errors.Join(os.WriteFile(path, body, 0o755), os.Chmod(path, 0o755)); err != nil { //nolint:gosec // G306: a program
		t.Fatal(err)
	}
}

// OpenPTY returns a pty master, read with deadlines, and its slave, opened
// blocking.
func OpenPTY(t testing.TB) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := master.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var unlock int32
	var ptn uint32
	var errno syscall.Errno
	if err := conn.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock)))
		if errno == 0 {
			_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGPTN, uintptr(unsafe.Pointer(&ptn)))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if errno != 0 {
		t.Fatalf("unlock and number the pty: %v", errno)
	}
	path := "/dev/pts/" + strconv.FormatUint(uint64(ptn), 10)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	slave = os.NewFile(uintptr(fd), path)
	// Registered first so it runs after the master closes: a write blocked on
	// the slave ends only then, and Close waits for it.
	t.Cleanup(func() { _ = slave.Close() })
	t.Cleanup(func() { _ = master.Close() })
	return master, slave
}
