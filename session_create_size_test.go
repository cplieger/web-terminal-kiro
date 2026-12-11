package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// A session the browser creates through the production handler starts its
// process at the first client's first resize, so a program that reads its
// width once at start (kiro-cli's login menu) is laid out at the phone's
// width. With no client it starts at 80x24, as the image smoke test's bare
// creates and a restored tab do.
func TestCreatedSessionSpawnsAtItsFirstClientsSize(t *testing.T) {
	cases := []struct {
		name   string
		resize bool
		want   string // stty size: rows, then columns
	}{
		{name: "a client resizes first", resize: true, want: "20 50"},
		{name: "no client", resize: false, want: "24 80"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "size")
			deps := newTestDeps(true)
			deps.cmd = staticCmd("/bin/sh", "-c", `stty size > `+shellQuote(marker)+`; exec cat`)
			mux := http.NewServeMux()
			_, csp := testStaticSurface()
			build := newSessionBuilder(deps)(nil)
			var built atomic.Pointer[terminal.Handler]
			mgr := registerRoutes(mux, deps, func(id terminal.SessionID) *terminal.Handler {
				h := build(id)
				built.Store(h)
				return h
			})
			t.Cleanup(func() { shutdownManager(t, mgr) })
			quietTeardown(t, deps)
			srv := httptest.NewServer(buildHandler(mux, nil, csp, nil))
			t.Cleanup(srv.Close)

			// After an early start the resize can reach the PTY before the
			// child's stty runs, so only this check reliably catches one.
			assertNotStarted := func() {
				t.Helper()
				h := built.Load()
				if h == nil {
					t.Fatal("the create built no session handler")
				}
				if _, started := h.Text(1); started {
					t.Fatal("session process started before its first client's resize")
				}
			}

			id := createSession(t, srv)
			assertNotStarted()
			if tc.resize {
				ws := dialSession(t, srv, id)
				assertNotStarted()
				sendFirstResize(t, ws, 50, 20)
			}

			got := strings.TrimSpace(string(readMarkerWithin(t, marker, len(tc.want)+1, "record its spawn size")))
			if got != tc.want {
				t.Errorf("session process started at stty size %q, want %q", got, tc.want)
			}
		})
	}
}

// createSession POSTs the bodiless create web-terminal-ui sends and returns
// the new session's id.
func createSession(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/sessions", http.NoBody)
	if err != nil {
		t.Fatalf("new create request: %v", err)
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /api/sessions: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d, want %d", resp.StatusCode, http.StatusCreated)
	}
	var info terminal.SessionInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	return string(info.ID)
}

// dialSession opens a same-origin socket on session id, closed at cleanup.
func dialSession(t *testing.T, srv *httptest.Server, id string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	//nolint:bodyclose // coder/websocket Dial nils resp.Body on success
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws?session="+id, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {srv.URL}},
	})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	return ws
}

// sendFirstResize sends the resize a client sends before its resume: a binary
// frame of a 0x00 byte and the control's JSON (docs/wire-protocol.md in
// web-terminal-engine), since a text frame before the resume closes the socket.
func sendFirstResize(t *testing.T, ws *websocket.Conn, cols, rows int) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"type": "resize", "cols": cols, "rows": rows})
	if err != nil {
		t.Fatalf("marshal resize: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageBinary, append([]byte{0}, body...)); err != nil {
		t.Fatalf("resize write: %v", err)
	}
}
