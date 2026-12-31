package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHoldTabs(t *testing.T) {
	dir := t.TempDir()
	start := func(workspace string, wait time.Duration, want string) (end func()) {
		t.Helper()
		name, release := holdTabs(t.Context(), dir, workspace, wait)
		if name != want {
			t.Errorf("the server on %s keeps its tabs in %q, want %q", workspace, name, want)
		}
		if name != "" {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return release
	}
	const soon = 10 * time.Millisecond
	a := start("a", time.Second, "tabs.json")
	b := start("b", soon, "tabs-b.json")
	a()
	b()
	b = start("b", soon, "tabs-b.json") // first this time, and still its own
	a = start("a", soon, "tabs.json")
	time.AfterFunc(100*time.Millisecond, a)
	a = start("a", 5*time.Second, "tabs.json") // as the server before it ends
	twin := start("a", soon, "tabs-a.json")
	start("a", soon, "")()
	for _, end := range []func(){a, b, twin} {
		end()
	}
}

func TestHoldTabs_withoutALock(t *testing.T) {
	odd := t.TempDir()
	if err := os.Mkdir(filepath.Join(odd, tabsFileName+".lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{filepath.Join(odd, "none"): "", odd: tabsFileName} {
		name, release := holdTabs(t.Context(), dir, "a", time.Second)
		release()
		if name != want {
			t.Errorf("in %s the server keeps its tabs in %q, want %q", dir, name, want)
		}
	}
}

func TestWorkspaceName(t *testing.T) {
	t.Parallel()
	const root = "36 35 0:50 / / rw - overlay overlay rw\n"
	at := func(line string) string { return workspaceName(root+line, "/workspace") }
	bind := at("90 36 0:41 /apps/one /workspace rw,relatime - zfs tank/apps rw\n")
	if below := workspaceName(root+"90 36 0:41 /apps/one /workspace rw - zfs tank/apps rw\n", "/workspace/below"); below == bind {
		t.Error("a folder of the workspace has the name of the whole")
	}
	for name, tc := range map[string]struct {
		line string
		same bool
	}{
		"the same after a restart": {"77 21 0:99 /apps/one /workspace rw - zfs tank/apps rw\n", true},
		"another folder":           {"90 36 0:41 /apps/two /workspace rw - zfs tank/apps rw\n", false},
		"another disk":             {"90 36 0:41 /apps/one /workspace rw - zfs other/apps rw\n", false},
		"a neighbour of its name":  {"90 36 0:41 /apps/one /work rw - zfs tank/apps rw\n", false},
		"nothing mounted":          {"", false},
	} {
		if got := at(tc.line); (got == bind) != tc.same || len(got) != 8 {
			t.Errorf("%s: the name is %q beside %q, want the same: %t", name, got, bind, tc.same)
		}
	}
}
