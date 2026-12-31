package kiro

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/kirocli/launch"
)

// reportKey names the file in which this program, started in the place of Kiro's Node.js, says
// why it runs without the flags. Its standard error belongs to kiro-cli, which shows it to nobody.
const reportKey = "WT_LAUNCH_REPORT"

// Launcher starts Kiro's engine with flags for many sessions at once: kiro-cli then runs this
// program for its Node.js, and Exec becomes that Node.js, with the flags.
type Launcher struct {
	install *Install
	seen    os.FileInfo // the kiro-cli that hash is of
	hash    string
	report  string     // the file of reportKey, "" where none can be made
	mu      sync.Mutex // guards seen, hash and off
	off     bool       // its engine does not start through this program
}

// NewLauncher is the one for the kiro-cli of i.
func NewLauncher(i *Install) *Launcher {
	l := &Launcher{install: i}
	if f, err := os.CreateTemp("", "launch-*"); err == nil {
		l.report = f.Name()
		_ = f.Close()
	}
	return l
}

// Env is what a new tab needs for it, and nothing while on is false or it cannot be done.
func (l *Launcher) Env(on bool) []string {
	if !on {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	hash, err := l.nodeHash()
	l.hear()
	if err != nil {
		slog.Warn("kiro.engine.flags_off", "detail", "This tab starts Kiro's engine without the flags for many sessions.", "error", err)
		return nil
	}
	if l.off {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	overlay, err := launch.Config{NodeHash: hash}.Overlay(os.Environ(), self)
	if err != nil {
		slog.Warn("kiro.engine.flags_off", "detail", "This tab starts Kiro's engine without the flags for many sessions.", "error", err)
		return nil
	}
	return append(overlay, reportKey+"="+l.report)
}

// nodeHash is that of the kiro-cli which is active now. It is read once for each version, since
// the program is large.
func (l *Launcher) nodeHash() (string, error) {
	path := l.install.Path()
	if path == "" {
		return "", errors.New("no kiro-cli is active")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	is, err := f.Stat()
	if err != nil {
		return "", err
	}
	if s := l.seen; s != nil && os.SameFile(s, is) && s.Size() == is.Size() && s.ModTime().Equal(is.ModTime()) {
		return l.hash, nil
	}
	hash, err := launch.NodeHash(f)
	if err != nil {
		return "", err
	}
	l.seen, l.hash, l.off = is, hash, false
	return hash, nil
}

// hear logs what the tabs before have reported, and goes without the launcher where it could
// not start the engine at all.
func (l *Launcher) hear() {
	if l.report == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	text, err := readSmallFile(ctx, l.report, 4096)
	if err != nil || len(text) == 0 {
		return
	}
	_ = os.Truncate(l.report, 0)
	if why, ok := launch.ParseFallback(string(text)); ok {
		l.off = l.off || why.Reason == launch.NotStarted
		slog.Warn("kiro.engine.flags_off", "detail", "Kiro's engine ran without the flags for many sessions.", "reason", string(why.Reason), "why", why.Detail)
	}
}

// Launching reports whether kiro-cli has started this program for its Node.js.
func Launching() bool { return launch.Requested(os.Environ()) }

// Launch becomes that Node.js. It returns only when it cannot, with the exit code.
func Launch(stderr io.Writer) int {
	report := os.Getenv(reportKey)
	// The token opens the tab's saved conversation, and neither the engine nor what it starts
	// has a use for it.
	environ := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == programResumeTokenEnv || name == reportKey
	})
	err := launch.Exec(environ, os.Args, func(f launch.Fallback) {
		_, _ = io.WriteString(stderr, f.String()+"\n")
		if report != "" {
			_ = os.WriteFile(report, []byte(f.String()), 0o600) //nolint:gosec,nolintlint // G703: the file that NewLauncher made
		}
	})
	_, _ = io.WriteString(stderr, "kiro-cli's engine did not start: "+err.Error()+"\n")
	return 127
}
