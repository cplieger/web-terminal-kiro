package kiro

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/go/kirocli/launch"
)

// kiroThatCarries is a kiro-cli with node in it, as launch.NodeHash reads one, and the engine
// folder that it unpacks beside that node. engine starts the engine as kiro-cli does.
func kiroThatCarries(t *testing.T, node string) (install *Install, engine func(env []string) (stdout, stderr string, err error)) {
	t.Helper()
	dir := t.TempDir()
	server := filepath.Join(dir, launch.EngineRel)
	if err := os.MkdirAll(filepath.Dir(server), 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(dir, "node"), []byte(node))
	hash := sha256.Sum256([]byte(node))
	program := filepath.Join(dir, "kiro-cli")
	writeExecutable(t, program, []byte("the program "+hex.EncodeToString(hash[:])+"KIRO_KAS_NODE_PATH and the rest of it"))
	install = &Install{path: func() string { return program }}
	return install, func(env []string) (string, string, error) {
		cmd := exec.CommandContext(t.Context(), lastOf(env, "KIRO_KAS_NODE_PATH"), server, "--transport=stdio")
		cmd.Env = append(append(os.Environ(), env...), "KIRO_KAS_SERVER_PATH="+server)
		var out, errs strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errs
		err := cmd.Run()
		return out.String(), errs.String(), err
	}
}

func lastOf(env []string, name string) string {
	for _, kv := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(kv, name+"="); ok {
			return value
		}
	}
	return ""
}

// showsHow is a node that says how it was started. Its version is one that the flags were
// measured on.
const showsHow = `#!/bin/sh
[ "$1" != --version ] || { echo v22.23.4; exit; }
echo "args[$*] token[${OSC7577_TOKEN-none}] launch[$(env | grep -c LAUNCH)]"
`

func TestLauncher_theEngineGetsTheFlagsAndNothingOfTheTab(t *testing.T) {
	log := capture.Default(t)
	install, engine := kiroThatCarries(t, showsHow)
	l := NewLauncher(install)
	if env := l.Env(false); env != nil {
		t.Errorf("turned off, a tab gets %q", env)
	}
	env := l.Env(true)
	out, errs, err := engine(append(env, "OSC7577_TOKEN=sentinel"))
	if err != nil {
		t.Fatalf("the engine ends with %v: %s", err, errs)
	}
	for _, want := range []string{"--max-semi-space-size=64", "--experimental-async-context-frame", "--transport=stdio]", "token[none]", "launch[0]"} {
		if !strings.Contains(out, want) {
			t.Errorf("the engine says %q, want %s in it", out, want)
		}
	}
	if again := l.Env(true); !slices.Equal(again, env) || log.CountLevel(slog.LevelWarn, "") != 0 {
		t.Errorf("the next tab gets %q and the log has %q, want the same as the first and no warning", again, log.Messages())
	}
}

// A node of a version that nobody has measured runs without the flags. The next tab's start
// says so in the log, once.
func TestLauncher_saysWhyTheEngineRunsWithoutTheFlags(t *testing.T) {
	log := capture.Default(t)
	install, engine := kiroThatCarries(t, strings.Replace(showsHow, "v22.23.4", "v99.0.0", 1))
	l := NewLauncher(install)
	out, errs, err := engine(l.Env(true))
	if err != nil || strings.Contains(out, "--max-semi-space-size") || !strings.Contains(out, "--transport=stdio]") {
		t.Fatalf("the engine says %q (%v, %s), want it started without the flags", out, err, errs)
	}
	for range 2 {
		if env := l.Env(true); len(env) == 0 {
			t.Error("the next tab goes without the launcher, and nothing is wrong with that")
		}
	}
	if n := log.CountLevel(slog.LevelWarn, "kiro.engine.flags_off"); n != 1 || !log.HasAttr("kiro.engine.flags_off", "reason", string(launch.NodeVersion)) {
		t.Errorf("log = %q, want one warning with the reason", log.Messages())
	}
}

// Where the launcher cannot start the engine at all, the next tab goes without it.
func TestLauncher_stepsAsideWhenTheEngineDoesNotStart(t *testing.T) {
	log := capture.Default(t)
	install, engine := kiroThatCarries(t, "not a program")
	l := NewLauncher(install)
	if _, _, err := engine(l.Env(true)); err == nil {
		t.Fatal("the engine started")
	}
	if env := l.Env(true); env != nil {
		t.Errorf("the next tab gets %q, want nothing of the launcher", env)
	}
	if !log.HasAttr("kiro.engine.flags_off", "reason", string(launch.NotStarted)) {
		t.Errorf("log = %q, want the reason", log.Messages())
	}
}

func TestLauncher_stepsAside(t *testing.T) {
	plain := filepath.Join(t.TempDir(), "kiro-cli")
	writeExecutable(t, plain, []byte("a program without a node in it"))
	carries, _ := kiroThatCarries(t, showsHow)
	for name, tc := range map[string]struct {
		install *Install
		node    string
	}{
		"no kiro-cli":                       {install: &Install{path: func() string { return "" }}},
		"a kiro-cli that carries no node":   {install: &Install{path: func() string { return plain }}},
		"somebody has named a node already": {install: carries, node: "/usr/bin/node"},
	} {
		t.Run(name, func(t *testing.T) {
			log := capture.Default(t)
			t.Setenv("KIRO_KAS_NODE_PATH", tc.node)
			if env := NewLauncher(tc.install).Env(true); env != nil || log.CountLevel(slog.LevelWarn, "kiro.engine.flags_off") != 1 {
				t.Errorf("a tab gets %q and the log has %q, want nothing and one warning", env, log.Messages())
			}
		})
	}
}
