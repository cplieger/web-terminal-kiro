package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/slogx/capture"
	"golang.org/x/sys/unix"
)

// realConfig reports whether this machine has the folder the server keeps its data in.
// The server under test takes it for its own: it moves a file it cannot read aside and
// makes folders, also in a container that runs another app.
func realConfig() bool {
	_, err := os.Lstat(configMountDir)
	return !errors.Is(err, fs.ErrNotExist)
}

// skipBesideRealConfig belongs in front of every start of the real server. TestMain
// refuses one that comes without it.
func skipBesideRealConfig(t *testing.T) {
	t.Helper()
	if realConfig() {
		t.Skipf("%s exists: the server under test would use what lies there", configMountDir)
	}
}

// mainChildEnv and mainChildArg together make the test binary run main instead
// of the tests (TestMain), so a subprocess test exercises the real exit path and
// the handler setupLogging installs. Both are required, so an exported marker
// alone never turns a plain go test run into a server.
const (
	mainChildEnv = "WTK_TEST_RUN_MAIN"
	mainChildArg = "-wtk-test-run-main"
)

const failedStartMsg = "web-terminal-kiro exited with error"

// runMainChild runs main in a fresh process under the current environment and
// returns its stderr, its records and its exit code. The bound fails a child
// that never exits instead of hanging the run until go test's own timeout.
func runMainChild(t *testing.T) (stderr string, records []map[string]string, code int) {
	t.Helper()
	skipBesideRealConfig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], mainChildArg) // #nosec G204 -- the test binary itself
	cmd.Env = append(os.Environ(), mainChildEnv+"=1")
	var out bytes.Buffer
	cmd.Stderr = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("child did not exit: %v (stderr %q)", ctx.Err(), out.String())
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("run child: %v", err)
	}
	lines := bufio.NewScanner(bytes.NewReader(out.Bytes()))
	for lines.Scan() {
		records = append(records, logfmtFields(t, lines.Text()))
	}
	return out.String(), records, code
}

// logfmtFields parses one slog text record into its fields, so an assertion
// compares a whole value: a substring check would let level=ERROR+1 pass for
// level=ERROR.
func logfmtFields(t *testing.T, line string) map[string]string {
	t.Helper()
	fields := map[string]string{}
	for line != "" {
		key, rest, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("record %q has a field with no value", line)
		}
		var val string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				t.Fatalf("record field %s: %v", key, err)
			}
			val, _ = strconv.Unquote(quoted)
			rest = rest[len(quoted):]
		} else {
			val, rest, _ = strings.Cut(rest, " ")
			rest = " " + rest
		}
		fields[key] = val
		line = strings.TrimPrefix(rest, " ")
	}
	return fields
}

// TestFailedStartLogsAboveTheErrorLevel pins, through main, that a failed start
// is never silent: LOG_LEVEL accepts levels above error, and the one failure
// record must still reach stderr, alone, as a text record without the WORK_DIR
// value. The tools tree and HOME point at temp dirs, so a child that got past
// the work-dir check would still never write the host's.
func TestFailedStartLogsAboveTheErrorLevel(t *testing.T) {
	const credential = "hunter2-cred-7f3a91"
	t.Setenv("LOG_LEVEL", "error+1")
	t.Setenv("LISTEN_ADDR", "127.0.0.1:0")
	t.Setenv("WORK_DIR", filepath.Join(t.TempDir(), credential))
	t.Setenv("KIRO_CLI_TOOLS_DIR", filepath.Join(t.TempDir(), "tools"))
	t.Setenv("HOME", t.TempDir())

	stderr, records, code := runMainChild(t)

	if code != 1 {
		t.Errorf("exit status = %d, want 1", code)
	}
	if strings.Contains(stderr, credential) {
		t.Errorf("stderr carries the WORK_DIR value: %q", stderr)
	}
	if len(records) != 1 {
		t.Fatalf("stderr = %q, want exactly one record", stderr)
	}
	rec := records[0]
	for key, want := range map[string]string{
		"level": "ERROR",
		"msg":   failedStartMsg,
		"stage": stageWorkDir,
		"error": "WORK_DIR does not exist: bind-mount a host directory to /workspace in compose.yaml",
	} {
		if rec[key] != want {
			t.Errorf("record %s = %q, want %q", key, rec[key], want)
		}
	}
}

// enabledSampler is an error whose Error, called while the failure record is
// formatted, samples the shared logger: a level lowered for the record and
// restored before reportStartupFailure returns shows up only here.
type enabledSampler struct {
	logger            *slog.Logger
	sampled, enabled  bool
	replacedMidRecord bool
}

func (e *enabledSampler) Error() string {
	e.sampled = true
	e.enabled = e.enabled || slog.Default().Enabled(context.Background(), slog.LevelError)
	e.replacedMidRecord = e.replacedMidRecord || slog.Default() != e.logger
	return "sampled"
}

// TestStartupFailureLeavesTheSharedLoggerAlone pins that the failure record
// never lowers or replaces the logger setupLogging installed, which would let
// an unrelated ERROR past an operator's level above error.
func TestStartupFailureLeavesTheSharedLoggerAlone(t *testing.T) {
	capture.SwapDefault(t, slog.Default()) // restores the test's logger after setupLogging's
	t.Setenv("LOG_LEVEL", "error+1")
	setupLogging()
	installed := slog.Default()
	if installed.Enabled(t.Context(), slog.LevelError) {
		t.Fatal("setupLogging at error+1 enables ERROR")
	}
	sampler := &enabledSampler{logger: installed}
	var out bytes.Buffer

	reportStartupFailure(&out, atStage(stageListen, sampler))

	if !sampler.sampled {
		t.Fatalf("the record never formatted its error (wrote %q)", out.String())
	}
	if sampler.enabled || sampler.replacedMidRecord {
		t.Errorf("while the record was written: shared ERROR enabled = %v, logger replaced = %v; want neither",
			sampler.enabled, sampler.replacedMidRecord)
	}
	if slog.Default() != installed {
		t.Error("reportStartupFailure replaced the shared logger")
	}
	if slog.Default().Enabled(t.Context(), slog.LevelError) {
		t.Error("the shared logger now enables ERROR")
	}
	rec := logfmtFields(t, strings.TrimSpace(out.String()))
	if rec["level"] != "ERROR" || rec["msg"] != failedStartMsg || rec["stage"] != stageListen {
		t.Errorf("record = %q, want one ERROR %q at stage %s", out.String(), failedStartMsg, stageListen)
	}
}

// TestCheckWorkDirNamesTheShapeItRejected pins that the work-dir failures keep
// distinct remedies, each at the work_dir stage, and never carry the path: one
// message for all of them would tell an operator whose mount is present but
// cannot be entered to add a mount that is already there.
//
// The cannot-be-entered cases are skipped as root, which traverses a 0000
// directory; TestCheckWorkDirRefusesADeniedSearch drives that refusal as root.
func TestCheckWorkDirNamesTheShapeItRejected(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "no-such-dir")
	regular := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	asRoot := os.Geteuid() == 0
	for name, tc := range map[string]struct {
		path string
		want string
		skip bool
	}{
		"absent":                   {path: absent, want: "WORK_DIR does not exist"},
		"regular file":             {path: regular, want: "WORK_DIR is not a directory"},
		"parent cannot be entered": {path: unreadableChildPath(t), want: workDirNotEnterablePrefix, skip: asRoot},
		// Stat succeeds through a searchable parent, so only the search check sees it.
		"mode 000 under a searchable parent": {path: lockedDir(t, 0o000), want: workDirNotEnterablePrefix, skip: asRoot},
		"listable but not enterable":         {path: lockedDir(t, 0o400), want: workDirNotEnterablePrefix, skip: asRoot},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.skip {
				t.Skip("running as root: a 0000 directory is readable and traversable, so this case cannot fail closed")
			}
			err := checkWorkDir(tc.path)
			if err == nil {
				t.Fatalf("checkWorkDir(%q) = nil, want an error", tc.path)
			}
			if !strings.HasPrefix(err.Error(), tc.want) {
				t.Errorf("checkWorkDir(%q) = %q, want it to start with %q", tc.path, err, tc.want)
			}
			if strings.Contains(err.Error(), tc.path) {
				t.Errorf("checkWorkDir error = %q carries the path", err)
			}
			if got := stageOf(err); got != stageWorkDir {
				t.Errorf("stage = %q, want %q", got, stageWorkDir)
			}
		})
	}
}

const workDirNotEnterablePrefix = "WORK_DIR cannot be entered: "

// TestCheckWorkDirRefusesADeniedSearch pins, under any euid, that a directory
// the process may not search is refused at the work_dir stage with the
// cannot-be-entered remedy, the errno kept and the path left out.
func TestCheckWorkDirRefusesADeniedSearch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hunter2-cred-7f3a91")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	saved := workDirSearch
	t.Cleanup(func() { workDirSearch = saved })
	workDirSearch = func(string) error { return unix.EACCES }

	err := checkWorkDir(dir)

	if err == nil {
		t.Fatal("checkWorkDir() with search denied = nil, want an error")
	}
	if !strings.HasPrefix(err.Error(), workDirNotEnterablePrefix) {
		t.Errorf("checkWorkDir() = %q, want it to start with %q", err, workDirNotEnterablePrefix)
	}
	if !errors.Is(err, unix.EACCES) {
		t.Errorf("checkWorkDir() = %q, want it to wrap EACCES", err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("checkWorkDir() = %q carries the path", err)
	}
	if got := stageOf(err); got != stageWorkDir {
		t.Errorf("stage = %q, want %q", got, stageWorkDir)
	}
}

// A terminal only needs to enter WORK_DIR, so a search-only directory starts.
func TestCheckWorkDirAcceptsASearchOnlyDir(t *testing.T) {
	if err := checkWorkDir(lockedDir(t, 0o100)); err != nil {
		t.Fatalf("checkWorkDir() with a mode-0100 directory = %v, want nil", err)
	}
}

// A WORK_DIR one byte short of PATH_MAX passes Stat and chdir, so the search
// check must not lengthen it.
func TestCheckWorkDirAcceptsADirNearPathMax(t *testing.T) {
	const pathMax = 4096 // Linux PATH_MAX, the terminating NUL included
	dir := t.TempDir()
	for len(dir) < pathMax-2 {
		name := strings.Repeat("d", min(200, pathMax-2-len(dir)-1))
		dir = filepath.Join(dir, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("Mkdir at %d bytes: %v", len(dir), err)
		}
	}
	if err := checkWorkDir(dir); err != nil {
		t.Fatalf("checkWorkDir() with a %d-byte path = %v, want nil", len(dir), err)
	}
}

// unreadableChildPath returns a path whose PARENT denies traversal, so os.Stat
// fails with a permission error rather than fs.ErrNotExist.
func unreadableChildPath(t *testing.T) string {
	t.Helper()
	parent := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	child := filepath.Join(parent, "workdir")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatalf("Mkdir child: %v", err)
	}
	if err := os.Chmod(parent, 0o000); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	return child
}

// lockedDir returns a directory with mode perm inside a searchable parent.
func lockedDir(t *testing.T, perm os.FileMode) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "workdir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.Chmod(dir, perm); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return dir
}
