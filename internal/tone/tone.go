// Package tone plays the tones of kiro-cli through the terminal of its tab, in place of the sound
// player that it looks for.
package tone

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// Names are those that the image links to this program as kiro-cli's tone player. kiro-cli
// plays a tone with the first of paplay, pw-play, aplay and ffplay on PATH (tui.js 3.8.0
// `y3o`), so paplay alone is enough.
func Names() []string { return []string{"paplay"} }

// kiro-cli's tones as DECPS (CSI Pvol ; Pdur ; Pnote , ~, duration in 1/32 s, notes 1 to 25
// for C5 to C7), one note per sequence so a VT520 plays every note. chime is C6 E6 G6 and
// pulse E5 A5 E5 A5, the 1047, 1319, 1568 Hz and 660, 880 Hz of tui.js 3.8.0 `A3o`.
const (
	chimeDECPS = "\x1b[3;5;13,~\x1b[3;5;17,~\x1b[3;13;20,~"
	pulseDECPS = "\x1b[3;5;5,~\x1b[3;5;10,~\x1b[3;5;5,~\x1b[3;5;10,~"
)

// Main is the entry of the paplay stand-in.
func Main(args []string, stderr io.Writer) int { return toneMain(args, openControllingTTY, stderr) }

// toneMain changes signal dispositions for the
// whole process, so only a stand-in process calls it; tests call toneRun.
func toneMain(args []string, openTTY func() (io.WriteCloser, error), stderr io.Writer) int {
	// Go catches SIGWINCH, and a caught signal pending during a write to a full terminal
	// ends write(2) with a short count (Linux n_tty_write,
	// https://github.com/torvalds/linux/blob/master/drivers/tty/n_tty.c), so another
	// writer's output lands inside the melody. Go exits on a caught SIGHUP, which would
	// kill the process mid-write. The kernel discards an ignored signal when it is sent.
	signal.Ignore(syscall.SIGWINCH, syscall.SIGHUP)
	return toneRun(args, openTTY, stderr)
}

// toneRun writes the tone named by args to the terminal openTTY returns, in one Write, and
// returns the exit code: 0 once written, 1 when the terminal cannot be opened or written,
// and 2, without opening it, for any argument list but one tone file path.
func toneRun(args []string, openTTY func() (io.WriteCloser, error), stderr io.Writer) int {
	seq, ok := toneSequence(args)
	if !ok {
		fmt.Fprintln(stderr, "paplay: unsupported arguments")
		return 2
	}
	tty, err := openTTY()
	if err != nil {
		fmt.Fprintln(stderr, "paplay: write to the terminal:", err)
		return 1
	}
	_, err = tty.Write([]byte(seq))
	if closeErr := tty.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		fmt.Fprintln(stderr, "paplay: write to the terminal:", err)
		return 1
	}
	return 0
}

// toneSequence maps kiro-cli's one argument, <tmpdir>/kiro-tone-XXXXXX/<name>.wav, to its
// DECPS. Any program in the tab can run paplay, so nothing else is accepted. The leading
// "-" check comes first because filepath.Base("--volume=/tmp/chime.wav") is chime.wav.
func toneSequence(args []string) (string, bool) {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return "", false
	}
	if strings.ContainsFunc(args[0], func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", false
	}
	switch filepath.Base(args[0]) {
	case "chime.wav":
		return chimeDECPS, true
	case "pulse.wav":
		return pulseDECPS, true
	}
	return "", false
}

// openControllingTTY opens /dev/tty write-only and keeps the fd blocking: os.OpenFile puts
// a terminal in Go's poller, which sets O_NONBLOCK, and a write to a full terminal then
// takes several write(2) calls with another writer's output between them.
func openControllingTTY() (io.WriteCloser, error) {
	const path = "/dev/tty"
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
