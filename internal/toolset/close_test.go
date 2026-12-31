package toolset

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/toolbelt/v3"
)

// TestToolsRuntimeCloseJoinsTheBootWaiter: close returns only after the boot
// waiter has recorded its verdict, so nothing it does lands after close.
func TestToolsRuntimeCloseJoinsTheBootWaiter(t *testing.T) {
	dir := t.TempDir()
	manifest := `{"version":2,"tools":{"sleepytool":{"source":"manual","version":"1.0.0",` +
		`"probe":"sleepytool","install":"sleep 300"}}}`
	writeToolsManifest(t, dir, manifest)
	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir")
	}
	if !rt.Syncing() {
		t.Fatal("the boot reconcile of a 300 s install is not running; the test has no waiter to join")
	}
	rt.Stop()
	if rt.Syncing() {
		t.Error("the boot verdict is still syncing right after close: the boot waiter was still running")
	}
}

// TestToolsRuntimeCloseStopsTheEngineBeforeTheJoin: close joins the runtime's
// goroutines only once the engine is stopping, since a recount can wait on a
// probe that only Shutdown ends, and that stop logs no fault. Serial:
// capture.Default mutates the process-global default logger.
func TestToolsRuntimeCloseStopsTheEngineBeforeTheJoin(t *testing.T) {
	records := capture.Default(t)
	dir := t.TempDir()
	started := filepath.Join(t.TempDir(), "probe-started")
	writeToolsManifest(t, dir, `{"version":2,"tools":{"hangtool":{"source":"manual","version":"1.0.0",`+
		`"probe":"hangtool","install":"true"}}}`)
	bin := filepath.Join(dir, "tools", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatalf("create bin dir: %v", err)
	}
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatalf("set the bin dir mode: %v", err)
	}
	writeExecutable(t, filepath.Join(bin, "hangtool"), []byte("#!/bin/sh\n: > '"+started+"'\nexec sleep 300\n"))
	rt := Start(t.Context(), &Config{Root: filepath.Join(dir, "tools"), Catalog: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir")
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			rt.Stop()
			t.Fatal("the hanging probe never started; the test has no recount to wait on")
		}
		time.Sleep(10 * time.Millisecond)
	}

	join := rt.end
	rt.end = func() {
		if _, err := rt.engine.Update(); !errors.Is(err, toolbelt.ErrShuttingDown) {
			t.Errorf("close joined the goroutines while the engine still took jobs (Update error %v), so the join can wait out a hanging probe", err)
		}
		join()
	}
	rt.Stop()
	for _, msg := range []string{"convergence recount failed", "did not stop within its grace"} {
		if got := records.Count(msg); got != 0 {
			t.Errorf("log = %q; a stop is not a fault, but %q fired %d time(s)", records.Messages(), msg, got)
		}
	}
}
