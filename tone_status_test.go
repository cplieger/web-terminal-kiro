package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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

// paplayScript is the tab's shell: it waits on the barrier ($1), runs paplay by bare name
// with WORK_DIR=$2 and $3 first on PATH, stdin and stdout on /dev/null as kiro-cli's
// "ignore" leaves them and stderr to $4, writes the exit status to $5, then titles the tab
// $6, so a reader that sees that title has seen every note paplay wrote. The paths arrive as
// arguments because a TMPDIR may hold any byte a shell would reparse.
const paplayScript = `while [ ! -e "$1" ]; do sleep 0.02; done
WORK_DIR="$2" PATH="$3:$PATH" paplay /tmp/kiro-tone-ab12/chime.wav </dev/null >/dev/null 2>"$4"
echo $? >"$5.tmp" && mv "$5.tmp" "$5"
printf '\033]2;%s\007' "$6"
exec sleep 30`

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
	marker := "paplay-done-" + strconv.FormatInt(time.Now().UnixNano(), 36)

	// A missing WORK_DIR stops a binary without the paplay dispatch at run()'s work-dir
	// check, before it writes under /config (see main.go).
	noWorkDir := filepath.Join(dir, "absent")
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", paplayScript, "sh", barrier, noWorkDir, links, errLog, exitFile, marker)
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

	notes, err := soundThroughTitle(resp.Body, string(id), marker, func() { release(t, barrier) })
	stderr, _ := os.ReadFile(errLog) // #nosec G304 -- test-owned temp path
	if err != nil {
		t.Fatalf("%v (paplay stderr %q)", err, stderr)
	}
	want := []soundNote{{3, 5, 13}, {3, 5, 17}, {3, 13, 20}}
	if !slices.Equal(notes, want) {
		t.Fatalf("the status stream carried notes %v, want the chime's %v (paplay stderr %q)", notes, want, stderr)
	}
	if code := awaitExitCode(ctx, t, exitFile); code != "0" {
		t.Fatalf("paplay exited %s, want 0 (stderr %q)", code, stderr)
	}
}

// soundThroughTitle reads a status stream for session id and returns every note its events
// carry up to and including the one titled title. It calls release at the session's first
// event, which must carry no sound. Each event carrying a sound field must hold 1 to 16 notes
// and a soundSeq that is a safe integer above the last, as the browser player requires.
func soundThroughTitle(r io.Reader, id, title string, release func()) ([]soundNote, error) {
	var notes []soundNote
	var lastSeq uint64
	released := false
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev struct {
			ID       string          `json:"id"`
			Title    string          `json:"title"`
			Sound    json.RawMessage `json:"sound"`
			SoundSeq json.RawMessage `json:"soundSeq"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil, fmt.Errorf("decode status event %q: %w", data, err)
		}
		if ev.ID != id {
			continue
		}
		if !released {
			if ev.Sound != nil || ev.SoundSeq != nil {
				return nil, fmt.Errorf("the initial sync carries sound %s", data)
			}
			release()
			released = true
			continue
		}
		if ev.Sound != nil || ev.SoundSeq != nil {
			var batch []soundNote
			var seq uint64
			if err := json.Unmarshal(ev.Sound, &batch); err != nil || len(batch) == 0 || len(batch) > 16 {
				return nil, fmt.Errorf("event %s carries no 1 to 16 note sound array", data)
			}
			if err := json.Unmarshal(ev.SoundSeq, &seq); err != nil || seq <= lastSeq || seq > 1<<53-1 {
				return nil, fmt.Errorf("event %s has a soundSeq that is not a safe integer above %d", data, lastSeq)
			}
			lastSeq = seq
			notes = append(notes, batch...)
		}
		if ev.Title == title {
			return notes, nil
		}
	}
	return nil, fmt.Errorf("the stream ended before an event titled %q (notes so far %v, released %v): %v",
		title, notes, released, sc.Err())
}

func TestSoundThroughTitle(t *testing.T) {
	const sync = `data: {"id":"s","title":""}` + "\n\n"
	chime := `data: {"id":"s","title":"","sound":[{"volume":3,"duration":5,"note":13},{"volume":3,"duration":5,"note":17},{"volume":3,"duration":13,"note":20}],"soundSeq":1}` + "\n\n"
	end := `data: {"id":"s","title":"end"}` + "\n\n"
	chimeNotes := []soundNote{{3, 5, 13}, {3, 5, 17}, {3, 13, 20}}
	cases := []struct {
		name    string
		stream  string
		want    []soundNote
		wantErr bool
	}{
		{name: "the chime then the title", stream: sync + chime + end, want: chimeNotes},
		{
			name: "notes on the titled event count", stream: sync + `data: {"id":"s","title":"end","sound":[{"volume":3,"duration":5,"note":13}],"soundSeq":1}` + "\n\n",
			want: []soundNote{{3, 5, 13}},
		},
		{name: "another session's notes are ignored", stream: sync + strings.Replace(chime, `"s"`, `"t"`, 1) + chime + end, want: chimeNotes},
		{
			name: "an extra note in a later batch is read", stream: sync + chime + `data: {"id":"s","title":"","sound":[{"volume":3,"duration":5,"note":1}],"soundSeq":2}` + "\n\n" + end,
			want: append(slices.Clone(chimeNotes), soundNote{3, 5, 1}),
		},
		{name: "an object-shaped sound", stream: sync + `data: {"id":"s","title":"","sound":{"a":{"volume":3,"duration":5,"note":13}},"soundSeq":1}` + "\n\n" + end, wantErr: true},
		{name: "an empty sound", stream: sync + `data: {"id":"s","title":"","sound":[],"soundSeq":1}` + "\n\n" + end, wantErr: true},
		{
			name: "seventeen notes", wantErr: true,
			stream: sync + `data: {"id":"s","title":"","sound":[` + strings.Repeat(`{"volume":3,"duration":5,"note":1},`, 16) +
				`{"volume":3,"duration":5,"note":1}],"soundSeq":1}` + "\n\n" + end,
		},
		{name: "an unsafe soundSeq", stream: sync + strings.Replace(chime, `"soundSeq":1`, `"soundSeq":9007199254740992`, 1) + end, wantErr: true},
		{name: "a soundSeq with no sound", stream: sync + `data: {"id":"s","title":"","soundSeq":1}` + "\n\n" + end, wantErr: true},
		{name: "a repeated soundSeq", stream: sync + chime + chime + end, wantErr: true},
		{name: "a fractional soundSeq", stream: sync + strings.Replace(chime, `"soundSeq":1`, `"soundSeq":1.5`, 1) + end, wantErr: true},
		{name: "sound on the initial sync", stream: chime + end, wantErr: true},
		{name: "no titled event", stream: sync + chime, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := soundThroughTitle(strings.NewReader(c.stream), "s", "end", func() {})
			if (err != nil) != c.wantErr || !slices.Equal(got, c.want) {
				t.Errorf("soundThroughTitle = %v, %v; want %v, error %v", got, err, c.want, c.wantErr)
			}
		})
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
