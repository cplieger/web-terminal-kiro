package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// This app sets no retained-history depth: the session factory omits
// terminal.WithScrollbackCapacity, so the engine default applies and the operator
// overrides it through the env var the engine names. Each case emits past the
// capacity it expects and asserts committed-oldest exactly, so eviction is
// observable.

// retainedLines drives the production session factory with the given deps,
// emits `emitted` lines, and returns the retention the ring settled on
// (committed - oldest) once enough lines have been committed to make eviction
// observable.
func retainedLines(t *testing.T, scrollback *int, emitted, awaitCommitted int) uint64 {
	t.Helper()
	deps := newTestDeps(true)
	deps.scrollback = scrollback
	deps.cmd = staticCmd("/bin/sh", "-c", fmt.Sprintf(
		`i=1; while [ $i -le %d ]; do echo "line $i"; i=$((i+1)); done; exec cat`, emitted,
	))

	h := newSessionBuilder(deps)(nil)("scrollback-probe")
	if err := h.StartEager(); err != nil {
		t.Fatalf("StartEager: %v", err)
	}
	t.Cleanup(func() { shutdownHandler(t, h) })

	deadline := time.Now().Add(60 * time.Second)
	for {
		committed, oldest := h.ScrollbackBounds()
		if committed >= uint64(awaitCommitted) { // #nosec G115 -- test-controlled line counts
			return committed - oldest
		}
		if time.Now().After(deadline) {
			t.Fatalf("scrollback never committed %d lines (committed=%d oldest=%d); the child must emit %d",
				awaitCommitted, committed, oldest, emitted)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSessionScrollbackUsesTheEngineDefault pins that this app adds no depth of
// its own: with no operator override the ring retains exactly what the engine
// documents. A reintroduced local WithScrollbackCapacity fails here, in either
// direction, without this test naming the number.
func TestSessionScrollbackUsesTheEngineDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("emits >100k lines through a PTY")
	}
	want := uint64(terminal.DefaultScrollbackCapacity) // #nosec G115 -- a positive constant
	// Emit past the ceiling so eviction is observable, and wait until enough
	// lines are evicted that committed-oldest IS the capacity.
	got := retainedLines(t, nil,
		terminal.DefaultScrollbackCapacity+1000,
		terminal.DefaultScrollbackCapacity+400)
	if got != want {
		t.Errorf("retained %d lines with no override, want exactly %d (the engine default must reach the ring untouched)",
			got, want)
	}
}

// TestSessionScrollbackHonoursTheSharedEnvVar pins the override end to end: the
// variable the ENGINE names, read by this app's composition root, reaching the
// ring the session factory builds. The value is small enough to keep the test
// quick and still above the paging floor so the clamp does not rewrite it.
func TestSessionScrollbackHonoursTheSharedEnvVar(t *testing.T) {
	const capacity = 6000
	if capacity <= terminal.MinPagingCapacity {
		t.Fatalf("fixture must stay above the paging floor (%d) or the clamp rewrites it", terminal.MinPagingCapacity)
	}
	t.Setenv(terminal.ScrollbackEnvVar, strconv.Itoa(capacity))
	scrollback := resolveScrollback()
	if scrollback == nil || *scrollback != capacity {
		t.Fatalf("resolveScrollback() = %v, want %d", scrollback, capacity)
	}
	if got := retainedLines(t, scrollback, capacity+500, capacity+200); got != capacity {
		t.Errorf("retained %d lines, want exactly %d from %s", got, capacity, terminal.ScrollbackEnvVar)
	}
}

// TestResolveScrollback pins the depth resolveScrollback returns and its log:
// absent or blank falls through to the engine default silently, a malformed
// value logs one Warn naming the key and never the value (a compose expansion
// mistake can put a credential on any key, CWE-532), an engine-clamped value
// gets the engine's warning, and the depth is the engine's verdict. Serial:
// capture.Default swaps the process-global default logger.
func TestResolveScrollback(t *testing.T) {
	const token = "s3cr3t-token-abc123"
	tests := []struct {
		name      string
		raw       string
		absent    bool // the variable is not in the environment at all
		want      *int // nil = the option is omitted and the engine default applies
		wantWarns int
		// rawMustStayOut asks for the confidentiality assertion. It is set only
		// for values whose text cannot occur in the warning's fixed wording, so
		// finding one in the log proves a leak.
		rawMustStayOut bool
	}{
		{name: "absent falls through to the engine default in silence", absent: true, want: nil},
		{name: "blank is not a number and must not disable history", raw: "   ", want: nil},
		{name: "malformed warns by name and falls through", raw: "lots", want: nil, wantWarns: 1, rawMustStayOut: true},
		// The shape that motivates the rule: a compose interpolation that lands a
		// credential on this key must not put it in the log store.
		{name: "a token-shaped value cannot reach the log", raw: token, want: nil, wantWarns: 1, rawMustStayOut: true},
		{name: "a plain depth is honoured", raw: "40000", want: new(40000)},
		// 0 is the operator saying "retain nothing beyond the live screen", and it
		// is the one shallow value the clamp leaves alone: a client cannot page
		// against a server holding no history, so the inverted outcome the clamp
		// exists to prevent cannot arise.
		{name: "zero disables history and is passed through", raw: "0", want: new(0)},
		// The awkward middle: honoured by the ring, too shallow for the engine to
		// offer paging, and the browser's fallback then retains MORE than the
		// operator asked to save. Clamped up by the ENGINE, which says so.
		{name: "below the paging floor clamps up and the engine says so", raw: "7", want: new(terminal.MinPagingCapacity), wantWarns: 1, rawMustStayOut: true},
		{name: "beyond the engine's largest depth clamps down and the engine says so", raw: "50000000", want: new(1_000_000), wantWarns: 1, rawMustStayOut: true},
		{name: "negative is not reachable via the ring and reads as disabled", raw: "-7039187", want: new(0), wantWarns: 1, rawMustStayOut: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			records := capture.Default(t)
			// t.Setenv first either way: it records the pre-test value and
			// restores it at cleanup, so the Unsetenv below is safe.
			t.Setenv(terminal.ScrollbackEnvVar, tc.raw)
			if tc.absent {
				if err := os.Unsetenv(terminal.ScrollbackEnvVar); err != nil {
					t.Fatalf("Unsetenv(%s): %v", terminal.ScrollbackEnvVar, err)
				}
			}

			got := resolveScrollback()
			switch {
			case tc.want == nil && got != nil:
				t.Errorf("resolveScrollback() = %d, want unset (the engine default)", *got)
			case tc.want != nil && got == nil:
				t.Errorf("resolveScrollback() = unset, want %d", *tc.want)
			case tc.want != nil && got != nil && *got != *tc.want:
				t.Errorf("resolveScrollback() = %d, want %d", *got, *tc.want)
			}
			if n := records.CountLevel(slog.LevelWarn, ""); n != tc.wantWarns {
				t.Errorf("log = %q, want exactly %d Warn (got %d)", records.Messages(), tc.wantWarns, n)
			}
			if tc.rawMustStayOut && logContains(records, tc.raw) {
				t.Errorf("log = %q carries the raw %s value; a compose expansion mistake can put a credential on this key, so a rejected value must be warned about by NAME only",
					records.Messages(), terminal.ScrollbackEnvVar)
			}
		})
	}
}

// TestResolveMaxSessions pins MAX_SESSIONS as docs/configuration.md states it: 50 when
// unset, a number as given, 0 for no limit, and the default with one warning, which
// never carries the value, for anything else. Serial: swaps the default logger.
func TestResolveMaxSessions(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		want  int
		warns int
	}{
		{"", 50, 0},
		{"3", 3, 0},
		{"0", 0, 0},
		{"-7039187", 50, 1},
		{"s3cr3t-token-abc123", 50, 1},
		{"1.5", 50, 1},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			records := capture.Default(t)
			t.Setenv(terminal.MaxSessionsEnvVar, tc.raw)
			if got := resolveMaxSessions(); got != tc.want {
				t.Errorf("resolveMaxSessions() with %q = %d, want %d", tc.raw, got, tc.want)
			}
			if got := records.CountLevel(slog.LevelWarn, ""); got != tc.warns {
				t.Errorf("log = %q, want %d warnings (got %d)", records.Messages(), tc.warns, got)
			}
			if tc.warns > 0 && logContains(records, tc.raw) {
				t.Errorf("log = %q carries the value", records.Messages())
			}
		})
	}
}

// TestMaxSessions_refusesTheNextTab pins the limit's wiring through the mounted create
// route: with one tab allowed the second is refused by code, and closing the first
// makes room again.
func TestMaxSessions_refusesTheNextTab(t *testing.T) {
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", "exec cat")
	deps.maxSessions = 1
	mux := http.NewServeMux()
	_, csp := testStaticSurface()
	mgr := registerRoutes(mux, deps, newSessionBuilder(deps)(nil))
	t.Cleanup(func() { shutdownManager(t, mgr) })
	quietTeardown(t, deps)
	srv := httptest.NewServer(buildHandler(mux, nil, csp, nil))
	t.Cleanup(srv.Close)

	id := createSession(t, srv)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, terminal.SessionsPath, http.NoBody)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"session_limit"`) {
		t.Fatalf("second tab = %d %s, want 409 session_limit", rec.Code, rec.Body)
	}
	if !mgr.Close(terminal.SessionID(id)) {
		t.Fatal("the first tab could not be closed")
	}
	// The place is free once the closed tab's processes are gone.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, terminal.SessionsPath, http.NoBody))
		if rec.Code == http.StatusCreated {
			return
		}
		if rec.Code != http.StatusConflict || time.Now().After(deadline) {
			t.Fatalf("a tab after the close = %d %s, want 201", rec.Code, rec.Body)
		}
	}
}
