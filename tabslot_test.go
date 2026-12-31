package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHoldTabs(t *testing.T) {
	const soon = 10 * time.Millisecond
	type server struct{ end func() }
	begin := func(t *testing.T, dir, workspace string, wait time.Duration, want string) server {
		t.Helper()
		name, lease := holdTabs(t.Context(), dir, workspace, wait, wait)
		if name != want {
			t.Errorf("the server on %s keeps its tabs in %q, want %q", workspace, name, want)
		}
		end := func() { _ = lease.Close() }
		t.Cleanup(end) // which also keeps the lease until then
		return server{end}
	}
	t.Run("each finds its own again in any order", func(t *testing.T) {
		dir := t.TempDir()
		a, b := begin(t, dir, "a", soon, "tabs.json"), begin(t, dir, "b", soon, "tabs-2.json")
		c := begin(t, dir, "c", soon, "tabs-3.json")
		for _, s := range []server{a, b, c} {
			s.end()
		}
		begin(t, dir, "c", soon, "tabs-3.json")
		begin(t, dir, "b", soon, "tabs-2.json")
		begin(t, dir, "a", soon, "tabs.json")
	})
	t.Run("one alone always has tabs.json", func(t *testing.T) {
		dir := t.TempDir()
		begin(t, dir, "a", soon, "tabs.json").end()
		begin(t, dir, "another disk", soon, "tabs.json").end()
		begin(t, dir, "", soon, "tabs.json").end()
	})
	t.Run("the next one waits for the one before", func(t *testing.T) {
		dir := t.TempDir()
		time.AfterFunc(100*time.Millisecond, begin(t, dir, "a", soon, "tabs.json").end)
		begin(t, dir, "a", 5*time.Second, "tabs.json")
	})
	t.Run("nobody takes the list of a stopped one while there is another", func(t *testing.T) {
		dir := t.TempDir()
		a, b := begin(t, dir, "a", soon, "tabs.json"), begin(t, dir, "b", soon, "tabs-2.json")
		a.end()
		begin(t, dir, "b", soon, "tabs-3.json") // while the old b is still ending
		b.end()
		begin(t, dir, "a", soon, "tabs.json")
	})
	t.Run("a machine that is gone keeps its lock for a while", func(t *testing.T) {
		dir := t.TempDir()
		gone := begin(t, dir, "a", soon, "tabs.json")
		time.AfterFunc(100*time.Millisecond, gone.end)
		name, lease := holdTabs(t.Context(), dir, "a", soon, 5*time.Second)
		if name != "tabs.json" {
			t.Errorf("the server in its place keeps its tabs in %q, want tabs.json", name)
		}
		_ = lease.Close()
	})
	t.Run("what an overlap has left never hides tabs.json", func(t *testing.T) {
		dir := t.TempDir()
		late, next := begin(t, dir, "a", soon, "tabs.json"), begin(t, dir, "a", soon, "tabs-2.json")
		late.end()
		next.end()
		begin(t, dir, "a", soon, "tabs.json").end()
		begin(t, dir, "b", soon, "tabs.json").end()
		begin(t, dir, "a", soon, "tabs.json")
	})
	t.Run("after one that ended late the tabs are there again", func(t *testing.T) {
		dir := t.TempDir()
		late, next := begin(t, dir, "a", soon, "tabs.json"), begin(t, dir, "a", soon, "tabs-2.json")
		late.end()
		next.end()
		begin(t, dir, "a", soon, "tabs.json")
	})
}

func TestHoldTabs_withoutALock(t *testing.T) {
	odd := t.TempDir()
	if err := os.Mkdir(filepath.Join(odd, tabsFileName+".lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{filepath.Join(odd, "none"): "", odd: tabsFileName} {
		if name, lease := holdTabs(t.Context(), dir, "a", time.Second, 0); name != want || lease != nil {
			t.Errorf("in %s the server keeps its tabs in %q under %v, want %q and no lease", dir, name, lease, want)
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
	first, second := at("90 36 8:1 /apps/one /workspace rw - ext4 /dev/sda1 rw\n"), at("90 36 8:17 /apps/one /workspace rw - ext4 /dev/sdb1 rw\n")
	if first != second {
		t.Error("the same folder has another name once the kernel counts its disks in another order")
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
