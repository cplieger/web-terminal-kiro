package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

type soundNote struct {
	Volume   uint8 `json:"volume"`
	Duration uint8 `json:"duration"`
	Note     uint8 `json:"note"`
}

// TestPaplayToneReachesStatusStream runs the built server binary as the image's paplay link,
// by bare name from a tab, and reads the chime's notes off the status stream. It runs the
// production dispatch, never TestMain's paplay arm, so it fails when main.go does not dispatch
// paplay or the module graph resolves an engine that does not parse DECPS.
func TestPaplayToneReachesStatusStream(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "web-terminal-kiro")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	links := filepath.Join(dir, "bin")
	if err := os.Mkdir(links, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, filepath.Join(links, "paplay")); err != nil {
		t.Fatal(err)
	}
	barrier := filepath.Join(dir, "barrier")
	errLog := filepath.Join(dir, "paplay.err")
	exitFile := filepath.Join(dir, "paplay.exit")

	// A missing WORK_DIR stops a binary without the paplay dispatch at run()'s work-dir
	// check, before it writes under /config (see main.go). Stdio is /dev/null, as kiro-cli's
	// "ignore" leaves it, except stderr, kept for the failure message.
	noWorkDir := filepath.Join(dir, "absent")
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", awaitFile(barrier)+
		`WORK_DIR='`+noWorkDir+`' PATH='`+links+`':"$PATH" paplay /tmp/kiro-tone-ab12/chime.wav `+
		`</dev/null >/dev/null 2>'`+errLog+`'; echo $? >'`+exitFile+`.tmp' && mv '`+exitFile+`.tmp' '`+exitFile+`'; exec sleep 30`)
	mux, _, _, id := mustStartSession(t, deps)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+terminal.SessionEventsPath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", terminal.SessionEventsPath, err)
	}
	defer resp.Body.Close()

	var notes []soundNote
	var lastSeq uint64
	released := false
	for sc := bufio.NewScanner(resp.Body); sc.Scan() && len(notes) < 3; {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev struct {
			ID       string      `json:"id"`
			Sound    []soundNote `json:"sound"`
			SoundSeq uint64      `json:"soundSeq"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			t.Fatalf("decode status event %q: %v", data, err)
		}
		if ev.ID != string(id) {
			continue
		}
		if !released {
			if len(ev.Sound) != 0 {
				t.Fatalf("the initial sync carries sound %v", ev.Sound)
			}
			release(t, barrier)
			released = true
			continue
		}
		if len(ev.Sound) == 0 {
			continue
		}
		if ev.SoundSeq <= lastSeq {
			t.Fatalf("soundSeq %d follows %d, want it rising", ev.SoundSeq, lastSeq)
		}
		lastSeq = ev.SoundSeq
		notes = append(notes, ev.Sound...)
	}

	want := []soundNote{{3, 5, 13}, {3, 5, 17}, {3, 13, 20}}
	if !slices.Equal(notes, want) {
		stderr, _ := os.ReadFile(errLog) // #nosec G304 -- test-owned temp path
		t.Fatalf("the status stream carried notes %v, want the chime's %v (released %v; paplay stderr %q)",
			notes, want, released, stderr)
	}
	if code := awaitExitCode(ctx, t, exitFile); code != "0" {
		stderr, _ := os.ReadFile(errLog) // #nosec G304 -- test-owned temp path
		t.Fatalf("paplay exited %s, want 0 (stderr %q)", code, stderr)
	}
}

// awaitExitCode returns the exit status the child's shell wrote to path, renamed into place
// whole, or fails the test once ctx ends.
func awaitExitCode(ctx context.Context, t *testing.T, path string) string {
	t.Helper()
	for {
		if b, err := os.ReadFile(path); err == nil { // #nosec G304 -- test-owned temp path
			return strings.TrimSpace(string(b))
		}
		select {
		case <-ctx.Done():
			t.Fatalf("paplay's exit status never reached %s: %v", path, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}
