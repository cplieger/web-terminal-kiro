package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestSessionWorkDirWiredIntoSessionFactory pins terminal.WithWorkDir in the
// session factory: every chat starts in WORK_DIR, never in the server's own
// working directory; no other test sets a workDir. The child records its
// physical cwd (pwd -P) and stays alive under cat; the assertion polls under a
// deadline.
func TestSessionWorkDirWiredIntoSessionFactory(t *testing.T) {
	workDir, resolveErr := filepath.EvalSymlinks(t.TempDir())
	if resolveErr != nil {
		t.Fatalf("EvalSymlinks: %v", resolveErr)
	}
	marker := filepath.Join(t.TempDir(), "cwd")
	deps := newTestDeps(true)
	deps.workDir = workDir
	deps.cmd = staticCmd("/bin/sh", "-c", `pwd -P > "$1"; exec cat`, "sh", marker)
	mustStartSession(t, deps)

	got := strings.TrimSpace(string(readMarkerWithin(t, marker, 1, "report its working directory; the session command must run pwd -P into the marker")))
	if got != workDir {
		t.Errorf("session working directory = %q, want %q -- terminal.WithWorkDir(deps.workDir) is missing from the session factory, so every session starts in the server's cwd instead of WORK_DIR", got, workDir)
	}
}
