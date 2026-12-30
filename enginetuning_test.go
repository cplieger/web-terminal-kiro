package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/go/kirocli"
	"github.com/cplieger/web-terminal-engine/v6/osc52copy"
)

// TestMain lets a test run this package's test binary as the launcher, the clipboard stand-in
// or the tone stand-in, the way the image's kas-node, xclip and paplay links run the server
// binary, as the launch's record check, as the fake kiro-cli, or as main itself.
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == mainChildArg && os.Getenv(mainChildEnv) == "1" {
		if realConfig() {
			fmt.Fprintln(os.Stderr, "refused:", configMountDir, "exists, and the server under test would use what lies there")
			os.Exit(1)
		}
		os.Args = append(os.Args[:1], os.Args[2:]...)
		main()
		return
	}
	if filepath.Base(os.Args[0]) == kasNodeLauncherName {
		err := execKasNode(os.Getenv(kasRealNodeKey), os.Args[1:])
		fmt.Fprintln(os.Stderr, kasNodeLauncherName+":", err)
		os.Exit(127)
	}
	if slices.Contains(osc52copy.Names(), filepath.Base(os.Args[0])) {
		os.Exit(clipboardCopy())
	}
	if filepath.Base(os.Args[0]) == paplayLauncherName {
		os.Exit(paplayLauncherMain())
	}
	if slices.Contains(toneStandinNames, filepath.Base(os.Args[0])) {
		os.Exit(paplayChildMain())
	}
	if len(os.Args) == 2 && os.Args[1] == resumeCheckArg {
		os.Exit(resumeCheckMain())
	}
	if len(os.Args) > 1 && os.Args[1] == fakeKiroCLIArg {
		os.Exit(runFakeKiroCLI(os.Getenv(fakeKiroCLIHomeKey), os.Getenv(fakeKiroCLIListKey), os.Args[2:]))
	}
	os.Exit(m.Run())
}

const (
	validatedNode = "22.23.4"
	activeVersion = "3.10.0"
	// activeFolder is the runtime folder kiro-cli 3.10.0 unpacks.
	activeFolder = activeVersion + "-684e1e0685aebdae"
)

// kiroInstall is a fake kiro-cli runtime dir and active kiro-cli.
type kiroInstall struct {
	runtimeDir string
	engine     string
	node       string
}

func newKiroInstall(t *testing.T) *kiroInstall {
	t.Helper()
	dir := t.TempDir()
	in := &kiroInstall{runtimeDir: filepath.Join(dir, "share", "kiro-cli", "runtime"), engine: filepath.Join(dir, "kiro-cli")}
	in.node = filepath.Join(in.runtimeDir, activeFolder, "node")
	return in
}

// unpack writes the active runtime folder with a node answering --version with
// version and, when embedded, a kiro-cli carrying that node's hash the way the
// real one does. The node is renamed into place so a replacement is a new file.
func (in *kiroInstall) unpack(t *testing.T, version string, embedded bool) {
	t.Helper()
	in.unpackFolder(t, activeFolder, version, embedded)
}

// unpackFolder is unpack into the runtime folder named folder.
func (in *kiroInstall) unpackFolder(t *testing.T, folder, version string, embedded bool) {
	t.Helper()
	dir := filepath.Join(in.runtimeDir, folder)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("#!/bin/sh\nprintf '%s\\n' '" + version + "'\n")
	sum := sha256.Sum256(body)
	hexSum := hex.EncodeToString(sum[:])
	node := filepath.Join(dir, "node")
	writeExecutable(t, node+".new", body)
	if err := os.Rename(node+".new", node); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".complete"), []byte(folder), 0o644); err != nil {
		t.Fatal(err)
	}
	engine := []byte("\x7fELF..." + strings.Repeat("x", 4096))
	if embedded {
		engine = append(engine, hexSum+"KIRO_KAS_NODE_PATHKIRO_RUNTIME_DIR"...)
	}
	if err := os.WriteFile(in.engine, engine, 0o755); err != nil {
		t.Fatal(err)
	}
}

func (in *kiroInstall) tuning() *engineTuning {
	return in.tuningFor(validatedNode, func() string { return in.engine }, func() string { return activeVersion })
}

func (in *kiroInstall) tuningFor(validated string, engine, version func() string) *engineTuning {
	return newEngineTuning(true, validated, kirocli.Env{RuntimeDir: in.runtimeDir}, engine, version)
}

// noPresetKasNode clears an inherited KIRO_KAS_NODE_PATH and points the launcher
// at a file that exists. Serial: it sets a package var.
func noPresetKasNode(t *testing.T) {
	t.Helper()
	t.Setenv(kasNodePathKey, "")
	old := kasNodeLauncher
	kasNodeLauncher = filepath.Join(t.TempDir(), kasNodeLauncherName)
	if err := os.WriteFile(kasNodeLauncher, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { kasNodeLauncher = old })
}

func TestEngineTuning_offAddsNothingAndLogsNothing(t *testing.T) {
	records := capture.Default(t)
	tuning := newEngineTuning(false, validatedNode, kirocli.Env{RuntimeDir: t.TempDir()}, func() string { return "/bin/sh" }, func() string { return activeVersion })
	if tuning != nil {
		t.Fatalf("newEngineTuning(off) = %+v, want nil", tuning)
	}
	if got := tuning.env(); got != nil {
		t.Errorf("env() with the setting off = %q, want nothing", got)
	}
	if records.Len() != 0 {
		t.Errorf("log = %q, want nothing", records.Messages())
	}
}

func TestEngineTuning_validatedNodeStartsTheEngineThroughTheLauncher(t *testing.T) {
	noPresetKasNode(t)
	records := capture.Default(t)
	in := newKiroInstall(t)
	in.unpack(t, "v"+validatedNode, true)
	tuning := in.tuning()

	want := []string{kasNodePathKey + "=" + kasNodeLauncher, kasRealNodeKey + "=" + in.node}
	for tab := range 2 {
		if got := tuning.env(); !slices.Equal(got, want) {
			t.Errorf("tab %d env() = %q, want %q", tab, got, want)
		}
	}
	if n := records.CountLevel(slog.LevelWarn, ""); n != 0 {
		t.Errorf("log = %q, want no Warn", records.Messages())
	}
}

func TestEngineTuning_eachGuardStartsStockAndWarnsOnce(t *testing.T) {
	cases := []struct {
		name       string
		arrange    func(t *testing.T, in *kiroInstall)
		wantReason string
	}{
		{
			name:       "another Node.js version",
			arrange:    func(t *testing.T, in *kiroInstall) { in.unpack(t, "v24.11.0", true) },
			wantReason: "",
		},
		{
			name: "an altered node",
			arrange: func(t *testing.T, in *kiroInstall) {
				in.unpack(t, "v"+validatedNode, true)
				writeExecutable(t, in.node, []byte("#!/bin/sh\necho v"+validatedNode+"\n# altered\n"))
			},
			wantReason: "not one the active kiro-cli embeds",
		},
		{
			name:       "a node the active kiro-cli does not embed",
			arrange:    func(t *testing.T, in *kiroInstall) { in.unpack(t, "v"+validatedNode, false) },
			wantReason: "not one the active kiro-cli embeds",
		},
		{
			name: "two runtime folders for the active version",
			arrange: func(t *testing.T, in *kiroInstall) {
				in.unpackFolder(t, activeVersion+"-0123456789abcdef", "v"+validatedNode, true)
				in.unpack(t, "v"+validatedNode, true)
			},
			wantReason: "2 runtime folders",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noPresetKasNode(t)
			records := capture.Default(t)
			in := newKiroInstall(t)
			tc.arrange(t, in)
			tuning := in.tuning()
			for range 3 {
				if got := tuning.env(); got != nil {
					t.Errorf("env() = %q, want nothing", got)
				}
			}
			if n := records.CountLevel(slog.LevelWarn, nodeNotValidatedMsg); n != 1 {
				t.Errorf("log = %q, want one Warn across three tabs, got %d", records.Messages(), n)
			}
			if tc.wantReason != "" && !logContains(records, tc.wantReason) {
				t.Errorf("log = %q, want the reason %q", records.Messages(), tc.wantReason)
			}
		})
	}
}

func TestEngineTuning_versionWarnNamesBothVersions(t *testing.T) {
	noPresetKasNode(t)
	records := capture.Default(t)
	in := newKiroInstall(t)
	in.unpack(t, "v24.11.0", true)
	in.tuning().env()
	if !records.HasAttr(nodeNotValidatedMsg, "node_version", "24.11.0") || !records.HasAttr(nodeNotValidatedMsg, "validated_version", validatedNode) {
		t.Errorf("log = %q, want the Warn to name 24.11.0 and %s", records.Messages(), validatedNode)
	}
}

func TestEngineTuning_followsTheFilesKiroCLIUnpacks(t *testing.T) {
	noPresetKasNode(t)
	records := capture.Default(t)
	in := newKiroInstall(t)
	tuning := in.tuning()

	if got := tuning.env(); got != nil {
		t.Errorf("env() before kiro-cli unpacked its Node.js = %q, want nothing so this tab unpacks it", got)
	}
	if n := records.CountLevel(slog.LevelWarn, ""); n != 0 {
		t.Errorf("log = %q, want no Warn for a first boot", records.Messages())
	}
	if !records.HasAttr(nodeMissingMsg, "version", activeVersion) {
		t.Errorf("log = %q, want the Info to name version %s", records.Messages(), activeVersion)
	}
	in.unpack(t, "v"+validatedNode, true)
	if got := tuning.env(); len(got) == 0 {
		t.Error("env() after the unpack = nothing, want the overlay")
	}
	in.unpack(t, "v22.24.0", true)
	if got := tuning.env(); got != nil {
		t.Errorf("env() after kiro-cli unpacked another Node.js = %q, want nothing", got)
	}
	if !records.HasAttr(nodeNotValidatedMsg, "node_version", "22.24.0") {
		t.Errorf("log = %q, want the new file's version in a Warn", records.Messages())
	}
}

// prefixInstall is a kiro-cli at <prefix>/bin/kiro-cli whose runtime root is runtimeDir, with
// an empty <prefix>/lib/kiro-cli beside it.
func prefixInstall(t *testing.T, runtimeDir func(prefix string) string) *kiroInstall {
	t.Helper()
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"bin", filepath.Join("lib", "kiro-cli")} {
		if err := os.MkdirAll(filepath.Join(prefix, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	in := &kiroInstall{runtimeDir: runtimeDir(prefix), engine: filepath.Join(prefix, "bin", "kiro-cli")}
	in.node = filepath.Join(in.runtimeDir, activeFolder, "node")
	return in
}

// The runtime root is the one kiro-cli picks, resolved per tab from the binary active then.
func TestEngineTuning_findsTheRuntimeRootKiroCLIPicks(t *testing.T) {
	version := func() string { return activeVersion }
	t.Run("lib/kiro-cli beside the binary before the data dir", func(t *testing.T) {
		noPresetKasNode(t)
		capture.Default(t)
		in := prefixInstall(t, func(prefix string) string { return filepath.Join(prefix, "lib", "kiro-cli") })
		in.unpack(t, "v"+validatedNode, true)
		tuning := newEngineTuning(true, validatedNode, kirocli.Env{Home: t.TempDir()}, func() string { return in.engine }, version)
		if got := tuning.env(); !slices.Contains(got, kasRealNodeKey+"="+in.node) {
			t.Errorf("env() = %q, want the node under lib/kiro-cli beside the binary", got)
		}
	})
	t.Run("an absolute KIRO_RUNTIME_DIR first, once a binary is active", func(t *testing.T) {
		noPresetKasNode(t)
		records := capture.Default(t)
		runtimeDir := filepath.Join(t.TempDir(), "runtime")
		in := prefixInstall(t, func(string) string { return runtimeDir })
		in.unpack(t, "v"+validatedNode, true)
		var engine string
		tuning := newEngineTuning(true, validatedNode, kirocli.Env{RuntimeDir: runtimeDir}, func() string { return engine }, version)
		if got := tuning.env(); got != nil || !logContains(records, "no active kiro-cli") {
			t.Fatalf("env() with no binary yet = %q, log %q; want nothing and the no-binary reason", got, records.Messages())
		}
		engine = in.engine
		if got := tuning.env(); !slices.Contains(got, kasRealNodeKey+"="+in.node) {
			t.Errorf("env() once the binary is active = %q, want the node under KIRO_RUNTIME_DIR", got)
		}
	})
	// stat needs the version to name the runtime folder, so RuntimeRoot is never reached.
	t.Run("unmanaged mode starts stock with the version-unknown reason", func(t *testing.T) {
		noPresetKasNode(t)
		records := capture.Default(t)
		in := newKiroInstall(t)
		in.unpack(t, "v"+validatedNode, true)
		t.Setenv("PATH", filepath.Dir(in.engine))
		rt := unmanagedKiroRuntime(nil)
		if got := rt.engineBinary(); got != in.engine {
			t.Fatalf("unmanaged engineBinary() = %q, want %q from PATH", got, in.engine)
		}
		tuning := newEngineTuning(true, validatedNode, kirocli.Env{RuntimeDir: in.runtimeDir}, rt.engineBinary, rt.engineVersion)
		if got := tuning.env(); got != nil {
			t.Errorf("env() = %q, want nothing", got)
		}
		if !logContains(records, "version is unknown") {
			t.Errorf("log = %q, want the version-unknown reason", records.Messages())
		}
	})
	t.Run("no root to resolve starts stock with the reason", func(t *testing.T) {
		noPresetKasNode(t)
		records := capture.Default(t)
		in := newKiroInstall(t)
		in.unpack(t, "v"+validatedNode, true)
		tuning := newEngineTuning(true, validatedNode, kirocli.Env{}, func() string { return in.engine }, version)
		if got := tuning.env(); got != nil {
			t.Errorf("env() = %q, want nothing", got)
		}
		if !logContains(records, "cannot find kiro-cli's runtime root") {
			t.Errorf("log = %q, want the unresolved-root reason", records.Messages())
		}
	})
}

func TestEngineTuning_usesOnlyTheActiveVersionsRuntimeFolder(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, in *kiroInstall)
	}{
		{"another version's folder", func(t *testing.T, in *kiroInstall) {
			in.unpackFolder(t, "3.9.0-965522ca20defcba", "v"+validatedNode, true)
		}},
		{"a version the active one prefixes", func(t *testing.T, in *kiroInstall) {
			in.unpackFolder(t, activeVersion+"1-965522ca20defcba", "v"+validatedNode, true)
		}},
		{"an unfinished unpack", func(t *testing.T, in *kiroInstall) {
			in.unpack(t, "v"+validatedNode, true)
			if err := os.Remove(filepath.Join(in.runtimeDir, activeFolder, ".complete")); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noPresetKasNode(t)
			records := capture.Default(t)
			in := newKiroInstall(t)
			tc.arrange(t, in)
			if got := in.tuning().env(); got != nil {
				t.Errorf("env() = %q, want nothing so this tab unpacks the active version's runtime", got)
			}
			if n := records.CountLevel(slog.LevelWarn, ""); n != 0 {
				t.Errorf("log = %q, want no Warn: the active version has not unpacked yet", records.Messages())
			}
		})
	}
}

func TestEngineTuning_noActiveKiroCLIStartsStock(t *testing.T) {
	noPresetKasNode(t)
	records := capture.Default(t)
	in := newKiroInstall(t)
	in.unpack(t, "v"+validatedNode, true)
	for name, tc := range map[string]struct {
		tuning     *engineTuning
		wantReason string
	}{
		"no binary":  {in.tuningFor(validatedNode, func() string { return "" }, func() string { return activeVersion }), "no active kiro-cli"},
		"no version": {in.tuningFor(validatedNode, func() string { return in.engine }, func() string { return "" }), "version is unknown"},
	} {
		if got := tc.tuning.env(); got != nil {
			t.Errorf("%s: env() with no active kiro-cli = %q, want nothing", name, got)
		}
		if !logContains(records, tc.wantReason) {
			t.Errorf("%s: log = %q, want the reason %q", name, records.Messages(), tc.wantReason)
		}
	}
}

func TestNewEngineTuning_refusesWhatItCannotApply(t *testing.T) {
	engine := func() string { return "/bin/sh" }
	version := func() string { return activeVersion }
	t.Run("an operator's own KIRO_KAS_NODE_PATH", func(t *testing.T) {
		t.Setenv(kasNodePathKey, "/usr/local/bin/node")
		records := capture.Default(t)
		if got := newEngineTuning(true, validatedNode, kirocli.Env{RuntimeDir: t.TempDir()}, engine, version); got != nil {
			t.Errorf("newEngineTuning = %+v, want nil so the operator's override stays", got)
		}
		if records.CountLevel(slog.LevelWarn, "") != 1 {
			t.Errorf("log = %q, want one Warn", records.Messages())
		}
	})
	t.Run("no validated version exported", func(t *testing.T) {
		noPresetKasNode(t)
		records := capture.Default(t)
		if got := newEngineTuning(true, " ", kirocli.Env{RuntimeDir: t.TempDir()}, engine, version); got != nil {
			t.Errorf("newEngineTuning = %+v, want nil", got)
		}
		if records.CountLevel(slog.LevelWarn, "") != 1 {
			t.Errorf("log = %q, want one Warn", records.Messages())
		}
	})
	t.Run("no launcher outside the image", func(t *testing.T) {
		noPresetKasNode(t)
		kasNodeLauncher = filepath.Join(t.TempDir(), "absent")
		records := capture.Default(t)
		if got := newEngineTuning(true, validatedNode, kirocli.Env{RuntimeDir: t.TempDir()}, engine, version); got != nil {
			t.Errorf("newEngineTuning = %+v, want nil: a KIRO_KAS_NODE_PATH naming nothing stops the agent engine", got)
		}
		if records.CountLevel(slog.LevelWarn, "") != 1 {
			t.Errorf("log = %q, want one Warn", records.Messages())
		}
	})
	t.Run("a leading v on the validated version", func(t *testing.T) {
		noPresetKasNode(t)
		capture.Default(t)
		in := newKiroInstall(t)
		in.unpack(t, "v"+validatedNode, true)
		got := in.tuningFor("v"+validatedNode, func() string { return in.engine }, func() string { return activeVersion }).env()
		if len(got) == 0 {
			t.Error("env() = nothing, want the overlay: v22.23.4 and 22.23.4 name one version")
		}
	})
}

func TestParseHighThroughput(t *testing.T) {
	cases := []struct {
		raw       string
		want      bool
		wantWarns int
	}{
		{raw: "", want: false},
		{raw: "1", want: true},
		{raw: "ON", want: true},
		{raw: "false", want: false},
		{raw: "fast", want: false, wantWarns: 1},
	}
	for _, tc := range cases {
		t.Run("value "+tc.raw, func(t *testing.T) {
			t.Setenv(highThroughputKey, tc.raw)
			records := capture.Default(t)
			if got := parseHighThroughput(); got != tc.want {
				t.Errorf("parseHighThroughput(%q) = %v, want %v", tc.raw, got, tc.want)
			}
			if n := records.CountLevel(slog.LevelWarn, ""); n != tc.wantWarns {
				t.Errorf("log = %q, want %d Warn", records.Messages(), tc.wantWarns)
			}
		})
	}
}

func TestFileContains_findsANeedleAcrossReads(t *testing.T) {
	needle := []byte("94efd062ed066c1a0b332e18249859c905e920eeada5df55d24c99b919629a90")
	for _, at := range []int{0, 1<<20 - 10, 1 << 20, 3<<20 + 7} {
		t.Run(fmt.Sprintf("at %d", at), func(t *testing.T) {
			data := bytes.Repeat([]byte{'x'}, at+len(needle)+100)
			copy(data[at:], needle)
			path := filepath.Join(t.TempDir(), "bin")
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if ok, err := fileContains(path, needle); err != nil || !ok {
				t.Errorf("fileContains = %v, %v; want true", ok, err)
			}
			copy(data[at:], bytes.Repeat([]byte{'y'}, len(needle)))
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if ok, err := fileContains(path, needle); err != nil || ok {
				t.Errorf("fileContains without the needle = %v, %v; want false", ok, err)
			}
		})
	}
}

// launcherCmd runs this test binary as the kas-node launcher.
func launcherCmd(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, args...)
	cmd.Args[0] = filepath.Join(t.TempDir(), kasNodeLauncherName)
	return cmd
}

// TestKasNodeLauncher_flagsReachTheEngineArgvButNoAgentCommand runs the launcher
// over a fake node that, like the agent engine, runs a command of its own.
func TestKasNodeLauncher_flagsReachTheEngineArgvButNoAgentCommand(t *testing.T) {
	node := filepath.Join(t.TempDir(), "node")
	writeExecutable(t, node, []byte("#!/bin/sh\necho \"pid=$$\"\nfor a; do printf 'argv=%s\\n' \"$a\"; done\nprintf 'engine NODE_OPTIONS=%s\\n' \"$NODE_OPTIONS\"\nsh -c 'env' | sed 's/^/agent /'\n"))

	const inherited = "--max-old-space-size=4096 --max-semi-space-size=64"
	cmd := launcherCmd(t, "--experimental-wasm-modules", "acp-server.js", "--transport=stdio")
	cmd.Env = append(os.Environ(), "NODE_OPTIONS="+inherited, kasRealNodeKey+"="+node)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	var argv, agent []string
	var pid, engineOpts string
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "pid="):
			pid = strings.TrimPrefix(line, "pid=")
		case strings.HasPrefix(line, "argv="):
			argv = append(argv, strings.TrimPrefix(line, "argv="))
		case strings.HasPrefix(line, "engine NODE_OPTIONS="):
			engineOpts = strings.TrimPrefix(line, "engine NODE_OPTIONS=")
		case strings.HasPrefix(line, "agent "):
			agent = append(agent, strings.TrimPrefix(line, "agent "))
		}
	}
	if want := fmt.Sprint(cmd.Process.Pid); pid != want {
		t.Errorf("node ran as pid %s, want %s: the launcher must exec it so kiro-cli's signals reach node", pid, want)
	}
	wantArgv := []string{"--max-semi-space-size=64", "--experimental-async-context-frame", "--experimental-wasm-modules", "acp-server.js", "--transport=stdio"}
	if !slices.Equal(argv, wantArgv) {
		t.Errorf("engine argv = %q, want %q", argv, wantArgv)
	}
	if engineOpts != inherited {
		t.Errorf("engine NODE_OPTIONS = %q, want the inherited %q untouched", engineOpts, inherited)
	}
	if len(agent) == 0 {
		t.Fatal("the fake engine's command printed no environment")
	}
	for _, kv := range agent {
		if strings.Contains(kv, "--experimental-async-context-frame") {
			t.Errorf("an agent command inherited %q; Node 26 and later refuse to start with that flag in NODE_OPTIONS", kv)
		}
	}
}

// The launcher runs inside the reporting kiro-cli's tab, whose environment holds the tab
// token; neither the agent engine it execs nor a command the agent runs may inherit it.
func TestKasNodeLauncher_tokenReachesNeitherTheEngineNorItsCommands(t *testing.T) {
	node := filepath.Join(t.TempDir(), "node")
	writeExecutable(t, node, []byte("#!/bin/sh\nprintf 'engine=%s\\n' \"${OSC7577_TOKEN-unset}\"\nsh -c 'printf \"agent=%s\\n\" \"${OSC7577_TOKEN-unset}\"'\n"))

	cmd := launcherCmd(t, "acp-server.js")
	cmd.Env = append(os.Environ(), programResumeTokenEnv+"=tab-token", kasRealNodeKey+"="+node)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	if got, want := string(out), "engine=unset\nagent=unset\n"; got != want {
		t.Errorf("OSC7577_TOKEN seen past the launcher:\n%s\nwant:\n%s", got, want)
	}
}

func TestKasNodeLauncher_refusesWithoutTheNodeToRun(t *testing.T) {
	cmd := launcherCmd(t, "--version")
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, kasRealNodeKey+"=") })
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("launcher with no %s exited 0 (%q), want a refusal naming it", kasRealNodeKey, out)
	}
	if !strings.Contains(string(out), kasRealNodeKey) {
		t.Errorf("refusal = %q, want it to name %s", out, kasRealNodeKey)
	}
}
