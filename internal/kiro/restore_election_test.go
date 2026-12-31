package kiro

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/kirocli"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// fakeKiroCLI is a kiro-cli whose chat resolves --resume-id as 3.8.0 does (tui.js Lgn): the
// local record first, when it names the id below a hash directory that is not a link, then
// the session list, switching to cloud mode when the id is a remote session there. It prints what it opened, then echoes its input.
// It is this test binary, run through TestMain.
func fakeKiroCLI(t *testing.T, home string, remote ...string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	list := filepath.Join(dir, "remote")
	if err := os.WriteFile(list, []byte(joinLines(remote)), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(dir, "kiro-cli")
	script := "#!/bin/sh\nexec env " + fakeKiroCLIHomeKey + "=" + shellQuote(home) + " " + fakeKiroCLIListKey + "=" + shellQuote(list) + " " + shellQuote(exe) + " " + fakeKiroCLIArg + " \"$@\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	return cli
}

const (
	fakeKiroCLIArg     = "fake-kiro-cli"
	fakeKiroCLIHomeKey = "WTK_TEST_FAKE_KIRO_CLI_HOME"
	fakeKiroCLIListKey = "WTK_TEST_FAKE_KIRO_CLI_LIST"
)

// runFakeKiroCLI is fakeKiroCLI's body: args are kiro-cli's, after the program name. It
// answers only the subcommands sessionCommand runs, so a stray invocation fails loudly.
func runFakeKiroCLI(home, list string, args []string) int {
	if len(args) == 0 || (args[0] != "whoami" && args[0] != "chat") {
		fmt.Fprintf(os.Stderr, "fake kiro-cli: unknown command %q\n", args)
		return 2
	}
	if args[0] == "whoami" {
		return 0
	}
	id, cloud := "", false
	for i := 1; i < len(args) && args[i] != "--"; i++ {
		switch args[i] {
		case "--resume-id":
			if i+1 < len(args) {
				i++
				id = args[i]
			}
		case "--cloud":
			cloud = true
		}
	}
	fmt.Println(fakeKiroCLIOpens(home, list, id, cloud))
	_, _ = io.Copy(os.Stdout, os.Stdin)
	return 0
}

func fakeKiroCLIOpens(home, list, id string, cloud bool) string {
	if id == "" {
		return "[fresh]"
	}
	if !cloud {
		records, _ := filepath.Glob(filepath.Join(home, ".kiro", "sessions", "*", id, "session.json"))
		for _, path := range records {
			if hd, err := os.Lstat(filepath.Dir(filepath.Dir(path))); err != nil || !hd.IsDir() {
				continue
			}
			if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			if raw, err := os.ReadFile(path); err == nil && jsRecordID(raw) == id { // #nosec G304 -- a planted test record
				return "[local:" + id + "]"
			}
		}
	}
	if raw, err := os.ReadFile(list); err == nil && slices.Contains(strings.Split(string(raw), "\n"), id) { // #nosec G304 -- the test's own list
		return "[cloud:" + id + "]"
	}
	return "[not found]"
}

// jsRecordID is JSON.parse(raw).id when that is a string, "" otherwise. It walks tokens
// rather than sharing kirocli.DecodeSessionRecord, so the two can disagree.
func jsRecordID(raw []byte) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	id := ""
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return ""
		}
		if key == "id" {
			id, _ = v.(string)
		}
	}
	if _, err := dec.Token(); err != nil {
		return ""
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ""
	}
	return id
}

func joinLines(lines []string) string {
	s := ""
	for _, l := range lines {
		s += l + "\n"
	}
	return s
}

// TestFakeKiroCLI_runsOnlyAsItsHelper: the fake's environment, inherited by a test run,
// neither diverts that run nor skips its tests.
func TestFakeKiroCLI_runsOnlyAsItsHelper(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), fakeKiroCLIHomeKey+"="+t.TempDir(), fakeKiroCLIListKey+"="+filepath.Join(t.TempDir(), "remote"))

	t.Run("an inherited environment still runs the tests", func(t *testing.T) {
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^$")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "PASS") {
			t.Fatalf("test binary run: %v, output %q; want the testing framework's PASS", err, out)
		}
	})

	t.Run("an unknown command fails", func(t *testing.T) {
		cmd := exec.CommandContext(t.Context(), exe, fakeKiroCLIArg, "version")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("fake kiro-cli version: %v, output %q; want exit 2", err, out)
		}
	})
}

// TestTabRestorer_localRecordGoneBeforeLaunch: a local conversation whose record vanishes
// between the election and kiro-cli's start opens a fresh chat, never the remote session
// kiro-cli would find under the same id.
func TestTabRestorer_localRecordGoneBeforeLaunch(t *testing.T) {
	home := t.TempDir()
	dir := plantRecord(t, home, resumeA, resumeA, "t")
	deps := newTestDeps(true)
	cli := fakeKiroCLI(t, home, resumeA)
	deps.cmd = func() []string { return sessionCommand(cli) }
	set := entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)})
	var pending atomic.Bool
	r := newTabRestorer(newSessionTitleSync(home), "/work", &set, newSessionBuilder(deps), &pending)

	t.Run("the record is still there", func(t *testing.T) {
		spec, ok := r.plan(t.Context(), 0, &set.Sessions[0])
		if !ok || spec.Defer {
			t.Fatalf("plan = %+v, %v; want a resume", spec, ok)
		}
		h := spec.Build("tab")
		t.Cleanup(func() { shutdownHandler(t, h) })
		if err := h.StartEager(); err != nil {
			t.Fatal(err)
		}
		awaitHandlerText(t, h, "[local:"+resumeA+"]")
	})

	t.Run("the record is gone", func(t *testing.T) {
		spec, ok := r.plan(t.Context(), 0, &set.Sessions[0])
		if !ok || spec.Defer {
			t.Fatalf("plan = %+v, %v; want a resume", spec, ok)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		h := spec.Build("tab")
		t.Cleanup(func() { shutdownHandler(t, h) })
		if err := h.StartEager(); err != nil {
			t.Fatal(err)
		}
		awaitHandlerText(t, h, "[fresh]")
		deadline := time.Now().Add(10 * time.Second)
		for {
			rec, ok := h.ProgramResume()
			if !ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("ProgramResume() = %+v after the fresh chat started, want the gone conversation's record ended", rec)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})

	t.Run("the record is no longer a readable file", func(t *testing.T) {
		dir := plantRecord(t, home, resumeA, resumeA, "t")
		spec, ok := r.plan(t.Context(), 0, &set.Sessions[0])
		if !ok || spec.Defer {
			t.Fatalf("plan = %+v, %v; want a resume", spec, ok)
		}
		record := filepath.Join(dir, "session.json")
		if err := os.Remove(record); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(record, 0o700); err != nil {
			t.Fatal(err)
		}
		h := spec.Build("tab")
		t.Cleanup(func() { shutdownHandler(t, h) })
		if err := h.StartEager(); err != nil {
			t.Fatal(err)
		}
		awaitHandlerText(t, h, "[fresh]")
	})

	t.Run("the hash directory becomes a link", func(t *testing.T) {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		plantRecord(t, home, resumeA, resumeA, "t")
		spec, ok := r.plan(t.Context(), 0, &set.Sessions[0])
		if !ok || spec.Defer {
			t.Fatalf("plan = %+v, %v; want a resume", spec, ok)
		}
		hash := filepath.Join(home, ".kiro", "sessions", "hash0")
		moved := filepath.Join(t.TempDir(), "hash0")
		if err := os.Rename(hash, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, hash); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(hash) })
		h := spec.Build("tab")
		t.Cleanup(func() { shutdownHandler(t, h) })
		if err := h.StartEager(); err != nil {
			t.Fatal(err)
		}
		awaitHandlerText(t, h, "[fresh]")
	})

	for _, tc := range []struct{ name, body string }{
		{"the record names another conversation", `{"id":"` + resumeB + `","title":"t"}`},
		{"the record is truncated", `{"id":"` + resumeA + `","title":"t`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			dir := plantRecord(t, home, resumeA, resumeA, "t")
			spec, ok := r.plan(t.Context(), 0, &set.Sessions[0])
			if !ok || spec.Defer {
				t.Fatalf("plan = %+v, %v; want a resume", spec, ok)
			}
			if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			h := spec.Build("tab")
			t.Cleanup(func() { shutdownHandler(t, h) })
			if err := h.StartEager(); err != nil {
				t.Fatal(err)
			}
			awaitHandlerText(t, h, "[fresh]")
		})
	}
}

// TestTabRestorer_localRecordGoneDuringSignIn: a conversation whose record vanishes while
// its tab signs in opens a fresh chat and stops being saved, so a restart before the fresh
// chat reports does not reopen it once the record is repaired.
func TestTabRestorer_localRecordGoneDuringSignIn(t *testing.T) {
	home := t.TempDir()
	dir := plantRecord(t, home, resumeA, resumeA, "t")
	cli := fakeKiroCLI(t, home, resumeA)
	signIn := filepath.Join(t.TempDir(), "kiro-cli")
	script := "#!/bin/sh\nif [ \"$1\" = whoami ]; then rm -rf " + shellQuote(dir) + "; fi\nexec " + shellQuote(cli) + " \"$@\"\n"
	if err := os.WriteFile(signIn, []byte(script), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	store := newTabStore(t.TempDir(), tabsFileName)
	if err := os.WriteFile(store.path, encodeSet(t, entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: localRecord(resumeA)})), 0o600); err != nil {
		t.Fatal(err)
	}
	set, ok := store.load(t.Context())
	if !ok {
		t.Fatal("load = not ok")
	}
	deps := newTestDeps(true)
	deps.cmd = func() []string { return sessionCommand(signIn) }
	deps.managerOptions = store.managerOptions(&set)
	build := newSessionBuilder(deps)
	mgr := newManager(deps)
	var pending atomic.Bool
	pending.Store(true)
	newTabRestorer(newSessionTitleSync(home), "/work", &set, build, &pending).
		Run(t.Context(), mgr, func() bool { return true })

	deadline := time.Now().Add(10 * time.Second)
	for {
		got := readSavedSet(t, store.path).Sessions
		if len(got) == 1 && got[0].ProgramResume == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tabs.json holds %+v after the fresh chat started, want the tab without the gone conversation's record", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	shutdownManager(t, mgr)

	plantRecord(t, home, resumeA, resumeA, "t")
	next, ok := store.load(t.Context())
	if !ok {
		t.Fatal("next load = not ok")
	}
	if len(next.Sessions) != 1 || next.Sessions[0].ProgramResume != nil {
		t.Errorf("next start loads %+v, want one tab with no record to resume", next.Sessions)
	}
}

// TestTabRestorer_localAndCloudShareAnID: a local and a cloud conversation with one id are
// two conversations, so both tabs come back, each with its own command, pin and pane; one
// takes the id as its address and the other keeps a distinct one.
func TestTabRestorer_localAndCloudShareAnID(t *testing.T) {
	home := t.TempDir()
	plantRecord(t, home, resumeA, resumeA, "t")
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", `printf '['; printf '<%s>' "$@"; printf '|\n'; exec cat`, "sh")
	set := entrySet(
		terminal.SessionSetEntry{Alias: "k3q7m2xa", PinnedTitle: "pin-local", ProgramResume: localRecord(resumeA)},
		terminal.SessionSetEntry{Alias: "q2w3e4r5", PinnedTitle: "pin-cloud", ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA)}},
	)
	set.Layout = terminal.SessionSetLayout{Left: new(1), Right: new(0), Selected: terminal.PaneLeft, Handle: 0.5, Open: true}
	build := newSessionBuilder(deps)

	t.Run("commands", func(t *testing.T) {
		var pending atomic.Bool
		r := newTabRestorer(newSessionTitleSync(home), "/work", &set, build, &pending)
		for i, want := range []string{
			"[<--agent-engine=v3><--resume-id><" + resumeA + ">|",
			"[<--agent-engine=v3><--cloud><--resume-id><" + resumeA + ">|",
		} {
			spec, ok := r.plan(t.Context(), i, &set.Sessions[i])
			if !ok || spec.Defer {
				t.Fatalf("plan(%d) = %+v, %v; want a resume", i, spec, ok)
			}
			h := spec.Build("tab")
			t.Cleanup(func() { shutdownHandler(t, h) })
			if err := h.StartEager(); err != nil {
				t.Fatal(err)
			}
			awaitHandlerText(t, h, want)
		}
	})

	t.Run("pins, panes and addresses", func(t *testing.T) {
		mgr := terminal.NewSessionManager(build(nil))
		t.Cleanup(func() { shutdownManager(t, mgr) })
		var pending atomic.Bool
		r := newTabRestorer(newSessionTitleSync(home), "/work", &set, build, &pending)
		r.Run(t.Context(), mgr, func() bool { return true })
		got := mgr.CaptureSessionSet(nil)
		if len(got.Sessions) != 2 {
			t.Fatalf("restored %d tabs, want 2: %+v", len(got.Sessions), got.Sessions)
		}
		byPin := map[string]int{}
		for i, e := range got.Sessions {
			byPin[e.PinnedTitle] = i
		}
		li, lok := byPin["pin-local"]
		ci, cok := byPin["pin-cloud"]
		if !lok || !cok {
			t.Fatalf("pins %v, want pin-local and pin-cloud", byPin)
		}
		if rec := got.Sessions[li].ProgramResume; rec == nil || !slices.Equal(rec.Argv, kiroLocalArgv(resumeA)) {
			t.Errorf("local tab holds %+v, want the local record", rec)
		}
		if rec := got.Sessions[ci].ProgramResume; rec == nil || !slices.Equal(rec.Argv, kiroCloudArgv(resumeA)) {
			t.Errorf("cloud tab holds %+v, want the cloud record", rec)
		}
		if got.Layout.Left == nil || *got.Layout.Left != ci || got.Layout.Right == nil || *got.Layout.Right != li {
			t.Errorf("layout %+v, want the cloud tab left (%d) and the local tab right (%d)", got.Layout, ci, li)
		}
		la, ca := got.Sessions[li].Alias, got.Sessions[ci].Alias
		if la == ca || (la != resumeA && ca != resumeA) || la == "" || ca == "" {
			t.Errorf("aliases local %q cloud %q, want one %s and the other distinct", la, ca, resumeA)
		}
	})
}

// TestTabRestorer_unreadableStoreDefers: a local conversation whose store cannot be read is
// neither resumed unchecked nor opened fresh: the tab is deferred and tabs.json keeps it,
// record included, for the next start.
func TestTabRestorer_unreadableStoreDefers(t *testing.T) {
	logs := capturedLog(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".kiro"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".kiro", "sessions"), []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newTabStore(t.TempDir(), tabsFileName)
	saved := encodeSet(t, entrySet(
		terminal.SessionSetEntry{Alias: resumeA, PinnedTitle: "pin", ProgramResume: localRecord(resumeA)},
		terminal.SessionSetEntry{Alias: "q2w3e4r5"},
	))
	if err := os.WriteFile(store.path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	set, ok := store.load(t.Context())
	if !ok {
		t.Fatal("load = not ok")
	}
	deps := newTestDeps(true)
	deps.cmd = argvIgnoringCmd()
	deps.managerOptions = store.managerOptions(&set)
	build := newSessionBuilder(deps)
	mgr := newManager(deps)
	t.Cleanup(func() { shutdownManager(t, mgr) })
	var pending atomic.Bool
	pending.Store(true)
	newTabRestorer(newSessionTitleSync(home), "/work", &set, build, &pending).
		Run(t.Context(), mgr, func() bool { return true })

	if n := len(mgr.List()); n != 1 {
		t.Errorf("%d tabs live, want only the one with no conversation", n)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := readSavedSetIfAny(t, store.path).Sessions
		if len(got) == 2 && got[0].Alias == resumeA && got[0].PinnedTitle == "pin" && got[0].ProgramResume != nil &&
			slices.Equal(got[0].ProgramResume.Argv, kiroLocalArgv(resumeA)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tabs.json = %+v, want the deferred tab kept with its record", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := strings.Count(logs.String(), "tab restore: kiro session store unreadable"); n != 1 {
		t.Errorf("store-unreadable Warns = %d, want 1", n)
	}
}

// TestTabRestorer_undecodableRecordKeptUntilRepaired: a local record that exists but does not
// decode keeps its tab, record included, in tabs.json, and once the record is repaired the
// next start resumes it.
func TestTabRestorer_undecodableRecordKeptUntilRepaired(t *testing.T) {
	home, stateDir := t.TempDir(), t.TempDir()
	dir := plantRecord(t, home, resumeA, resumeA, "t")
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(`{"id":"`+resumeA+`","ti`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newTabStore(stateDir, tabsFileName)
	if err := os.WriteFile(store.path, encodeSet(t, entrySet(
		terminal.SessionSetEntry{Alias: resumeA, PinnedTitle: "pin", ProgramResume: localRecord(resumeA)},
		terminal.SessionSetEntry{Alias: "q2w3e4r5"},
	)), 0o600); err != nil {
		t.Fatal(err)
	}
	boot := func(t *testing.T) *terminal.SessionManager {
		t.Helper()
		store := newTabStore(stateDir, tabsFileName)
		set, ok := store.load(t.Context())
		if !ok {
			t.Fatal("load = not ok")
		}
		deps := newTestDeps(true)
		deps.cmd = argvIgnoringCmd()
		deps.managerOptions = store.managerOptions(&set)
		build := newSessionBuilder(deps)
		mgr := newManager(deps)
		var pending atomic.Bool
		pending.Store(true)
		newTabRestorer(newSessionTitleSync(home), "/work", &set, build, &pending).
			Run(t.Context(), mgr, func() bool { return true })
		return mgr
	}

	logs := capturedLog(t)
	mgr := boot(t)
	if n := len(mgr.List()); n != 1 {
		t.Errorf("%d tabs live, want only the one with no conversation", n)
	}
	shutdownManager(t, mgr)
	got := readSavedSetIfAny(t, store.path).Sessions
	if len(got) != 2 || got[0].Alias != resumeA || got[0].PinnedTitle != "pin" || got[0].ProgramResume == nil ||
		!slices.Equal(got[0].ProgramResume.Argv, kiroLocalArgv(resumeA)) {
		t.Fatalf("tabs.json = %+v, want the deferred tab kept with its record", got)
	}
	if n := strings.Count(logs.String(), "kiro session record unreadable; its tab is kept for the next start"); n != 1 {
		t.Errorf("record-unreadable Warns = %d, want 1", n)
	}

	plantRecord(t, home, resumeA, resumeA, "t")
	mgr = boot(t)
	t.Cleanup(func() { shutdownManager(t, mgr) })
	var resumed bool
	for _, s := range mgr.List() {
		if s.Alias == resumeA && s.PinnedTitle == "pin" && s.ProgramResume != nil &&
			slices.Equal(s.ProgramResume.Argv, kiroLocalArgv(resumeA)) {
			resumed = true
		}
	}
	if n := len(mgr.List()); n != 2 || !resumed {
		t.Errorf("after the repair %d tabs live %+v, want both, the repaired one resuming %s", n, mgr.List(), resumeA)
	}
}

// TestTabRestorer_cwdResolvesToWorkDir: a record's directory counts as the work directory
// only when both exist as directories and are the same one; a path that only cleans to it
// does not.
func TestTabRestorer_cwdResolvesToWorkDir(t *testing.T) {
	workDir := t.TempDir()
	other := filepath.Join(t.TempDir(), "sub")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(workDir, "link")); err != nil {
		t.Fatal(err)
	}
	at := func(alias, cwd string) terminal.SessionSetEntry {
		return terminal.SessionSetEntry{Alias: alias, ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA), Cwd: cwd}}
	}
	cases := []struct {
		name    string
		entries []terminal.SessionSetEntry
		want    []string
	}{
		{"a missing directory's parent", []terminal.SessionSetEntry{at(resumeA, workDir+"/missing/.."), at("k3q7m2xa", workDir)}, []string{"", "cloud:" + resumeA}},
		{"a link's parent elsewhere", []terminal.SessionSetEntry{at(resumeA, workDir+"/link/.."), at("k3q7m2xa", workDir)}, []string{"", "cloud:" + resumeA}},
		{"a file, not a directory", []terminal.SessionSetEntry{at(resumeA, "/dev/null")}, []string{""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build, built := recordingBuilder()
			var pending atomic.Bool
			set := entrySet(tc.entries...)
			r := newTabRestorer(newSessionTitleSync(t.TempDir()), workDir, &set, build, &pending)
			for i, want := range tc.want {
				spec, ok := r.plan(t.Context(), i, &r.set.Sessions[i])
				got := "skip"
				if ok {
					got = built(spec)
				}
				if got != want {
					t.Errorf("plan(%d) built %q, want %q", i, got, want)
				}
			}
		})
	}
	t.Run("a missing work directory", func(t *testing.T) {
		build, built := recordingBuilder()
		var pending atomic.Bool
		gone := filepath.Join(t.TempDir(), "gone")
		set := entrySet(at(resumeA, gone))
		r := newTabRestorer(newSessionTitleSync(t.TempDir()), gone, &set, build, &pending)
		if spec, ok := r.plan(t.Context(), 0, &r.set.Sessions[0]); !ok || built(spec) != "" {
			t.Errorf("plan = %+v, %v; want a fresh chat", spec, ok)
		}
	})
}

// TestTabRestorer_managementOptions: kiro-cli 3.8.0 reads --list as --resume-picker
// (tui.js Pyn), and -l, --list-sessions, --list-models, -d and --delete-session are
// standalone actions; a restored tab drops them with their operands, a new tab keeps them.
func TestTabRestorer_managementOptions(t *testing.T) {
	fixed := []string{"/bin/sh", "-c", `printf '['; printf '<%s>' "$@"; printf '|\n'; exec cat`, "sh"}
	chat := []string{
		"--list", "-l", "--list-sessions", "--all-cwds", "--list-models", "-f", "json", "--format=json",
		"--delete-session", "sess_x", "-d", "sess_y", "--session-source", "v1", "-ad", "sess_z", "--effort", "high",
	}
	deps := newTestDeps(true)
	deps.cmd = func() []string { return slices.Concat(fixed, chat) }
	build := newSessionBuilder(deps)
	conv := kiroResume{id: resumeA, cloud: true}
	for _, tc := range []struct {
		name string
		tab  *Restored
		want string
	}{
		{"a restored fresh chat", &Restored{}, "[<-a><--effort><high>|"},
		{
			"a restored resume", &Restored{conv: &conv, rec: terminal.ProgramResume{Argv: kiroCloudArgv(resumeA)}},
			"[<-a><--effort><high><--agent-engine=v3><--cloud><--resume-id><" + resumeA + ">|",
		},
		{"a new tab", nil, "[<" + strings.Join(chat, "><") + ">|"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := build(tc.tab)("tab")
			t.Cleanup(func() { shutdownHandler(t, h) })
			if err := h.StartEager(); err != nil {
				t.Fatal(err)
			}
			awaitHandlerText(t, h, tc.want)
		})
	}
}

// TestTabRestorer_inheritedResumeRecord: a WT_RESUME_RECORD in the server's own environment
// never reaches a launch, so it cannot strip the id from a cloud resume or reach a new tab.
func TestTabRestorer_inheritedResumeRecord(t *testing.T) {
	t.Setenv(resumeRecordKey, filepath.Join(t.TempDir(), "gone", "session.json"))

	t.Run("a cloud resume keeps its id", func(t *testing.T) {
		home := t.TempDir()
		deps := newTestDeps(true)
		cli := fakeKiroCLI(t, home, resumeA)
		deps.cmd = func() []string { return sessionCommand(cli) }
		set := entrySet(terminal.SessionSetEntry{Alias: resumeA, ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA)}})
		var pending atomic.Bool
		r := newTabRestorer(newSessionTitleSync(home), "/work", &set, newSessionBuilder(deps), &pending)
		spec, ok := r.plan(t.Context(), 0, &set.Sessions[0])
		if !ok || spec.Defer {
			t.Fatalf("plan = %+v, %v; want a resume", spec, ok)
		}
		h := spec.Build("tab")
		t.Cleanup(func() { shutdownHandler(t, h) })
		if err := h.StartEager(); err != nil {
			t.Fatal(err)
		}
		awaitHandlerText(t, h, "[cloud:"+resumeA+"]")
	})

	t.Run("a new tab", func(t *testing.T) {
		deps := newTestDeps(true)
		deps.cmd = staticCmd("/bin/sh", "-c", `printf '[<%s>|\n' "${`+resumeRecordKey+`-unset}"; exec cat`)
		h := newSessionBuilder(deps)(nil)("tab")
		t.Cleanup(func() { shutdownHandler(t, h) })
		if err := h.StartEager(); err != nil {
			t.Fatal(err)
		}
		awaitHandlerText(t, h, "[<>|")
	})
}

// TestReadSessionRecord_kiroCLIProperty: the server pairs a tab with a record only when
// kiro-cli would read the same id from it, its exact top-level "id" string (JSON.parse, last
// duplicate wins), and the fake kiro-cli other tests launch agrees.
func TestReadSessionRecord_kiroCLIProperty(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"exact", `{"id":"` + resumeA + `","title":"t"}`, resumeA},
		{"formatted", "{\n  \"id\" : \"" + resumeA + "\"\n}", resumeA},
		{"last duplicate wins", `{"id":"other","id":"` + resumeA + `"}`, resumeA},
		{"uppercase", `{"ID":"` + resumeA + `"}`, ""},
		{"another case after the id", `{"id":"` + resumeB + `","Id":"` + resumeA + `"}`, resumeB},
		{"outside the id grammar", `{"id":"other"}`, ""},
		{"nested", `{"meta":{"id":"` + resumeA + `"}}`, ""},
		{"truncated", `{"id":"` + resumeA + `","title":"t`, ""},
		{"trailing data", `{"id":"` + resumeA + `"} {}`, ""},
		{"not a string", `{"id":7}`, ""},
		{"null", `{"id":null}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			dir := plantRecord(t, home, resumeA, resumeA, "t")
			path := filepath.Join(dir, "session.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			rec, err := kirocli.ReadSessionRecord(t.Context(), dir)
			if rec.ID.String() != tc.want || (tc.want == "") != (err != nil) {
				t.Errorf("ReadSessionRecord = %q, %v; want %q", rec.ID, err, tc.want)
			}
			out, err := exec.CommandContext(t.Context(), fakeKiroCLI(t, home), "chat", "--resume-id", resumeA).Output()
			want := "[not found]"
			if tc.want == resumeA {
				want = "[local:" + resumeA + "]"
			}
			if got := strings.TrimSpace(string(out)); err != nil || got != want {
				t.Errorf("fake kiro-cli printed %q (%v); want %q", got, err, want)
			}
		})
	}
}

// awaitHandlerText polls h's screen until it holds want, failing t after 20 s.
func awaitHandlerText(t *testing.T, h *terminal.Handler, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		snap, ok := h.Text(0)
		if ok && strings.Contains(snap.Text, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session screen never showed %q; it shows %q", want, snap.Text)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
