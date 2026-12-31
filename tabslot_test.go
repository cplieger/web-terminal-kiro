package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHoldTabs(t *testing.T) {
	dir := t.TempDir()
	begin := func(wait time.Duration, want string) (end func()) {
		t.Helper()
		name, lease := holdTabs(t.Context(), dir, wait)
		if name != want || lease == nil {
			t.Fatalf("the server keeps its tabs in %q under %v, want %q and a lease", name, lease, want)
		}
		end = func() { _ = lease.Close() }
		t.Cleanup(end) // which also keeps the lease until then
		return end
	}
	const soon = 10 * time.Millisecond
	first, second := begin(soon, "tabs.json"), begin(soon, "tabs-2.json")
	begin(soon, "tabs-3.json")
	second()
	second = begin(soon, "tabs-2.json") // the same again after its restart
	time.AfterFunc(100*time.Millisecond, first)
	first = begin(5*time.Second, "tabs.json") // once the server before it has ended
	first()
	second()
	begin(soon, "tabs.json") // alone again
}

func TestHoldTabs_withoutALock(t *testing.T) {
	odd := t.TempDir()
	if err := os.Mkdir(filepath.Join(odd, tabsFileName+".lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{filepath.Join(odd, "none"): "", odd: tabsFileName} {
		if name, lease := holdTabs(t.Context(), dir, time.Second); name != want || lease != nil {
			t.Errorf("in %s the server keeps its tabs in %q under %v, want %q and no lease", dir, name, lease, want)
		}
	}
}
