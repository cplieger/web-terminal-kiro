package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHoldConfig(t *testing.T) {
	dir := t.TempDir()
	release, err := holdConfig(t.Context(), dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = holdConfig(t.Context(), dir, 10*time.Millisecond)
	if err == nil || stageOf(err) != stageConfig || !strings.Contains(err.Error(), "another web-terminal-kiro") {
		t.Errorf("a second server on the folder = %v at stage %q, want a refusal at %q", err, stageOf(err), stageConfig)
	}
	time.AfterFunc(100*time.Millisecond, release)
	next, err := holdConfig(t.Context(), dir, 5*time.Second)
	if err != nil {
		t.Fatalf("the next server, while the one before it ends: %v", err)
	}
	next()
}

func TestHoldConfig_goesOnWithoutALock(t *testing.T) {
	odd := t.TempDir()
	if err := os.Mkdir(filepath.Join(odd, configLockName), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"no folder": filepath.Join(odd, "none"), "no lock file possible": odd} {
		release, err := holdConfig(t.Context(), dir, time.Second)
		if err != nil {
			t.Errorf("%s: %v, want a start all the same", name, err)
			continue
		}
		release()
	}
}
