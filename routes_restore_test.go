package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// awaitHandlerText polls h's screen until it holds want, failing t after 20 s.
func awaitHandlerText(t *testing.T, h *terminal.Handler, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		snap, ok := h.Text(0)
		if ok && strings.Contains(snap.Text, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session screen never showed %q; it shows %q", want, snap.Text)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestValidKiroResumeID(t *testing.T) {
	const good = "sess_47400f57-1c2d-4e5f-8a9b-0123456789ab"
	tests := []struct {
		id   string
		want bool
	}{
		{good, true},
		{"sess_47400F57-1C2D-4E5F-8A9B-0123456789AB", true},
		{strings.TrimPrefix(good, "sess_"), false},
		{"SESS_47400f57-1c2d-4e5f-8a9b-0123456789ab", false},
		{"sess_47400f57-1c2d-4e5f-8a9b-0123456789a", false},
		{"sess_47400f57-1c2d-4e5f-8a9b-0123456789abc", false},
		{"sess_47400f5701c2d-4e5f-8a9b-0123456789ab", false},
		{"sess_47400f57-1c2d04e5f-8a9b-0123456789ab", false},
		{"sess_47400f57-1c2d-4e5f08a9b-0123456789ab", false},
		{"sess_47400f57-1c2d-4e5f-8a9b00123456789ab", false},
		{"sess_47400f57-1c2d-4e5f-8a9b-0123456789ag", false},
		{"sess_-", false},
		{"sess_", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := validKiroResumeID(tt.id); got != tt.want {
			t.Errorf("validKiroResumeID(%q) = %v, want %v", tt.id, got, tt.want)
		}
	}
}

// restoredFrom is the restorer's decision for rec, which must name a conversation.
func restoredFrom(t *testing.T, rec terminal.ProgramResume) *restoredTab {
	t.Helper()
	conv, ok := kiroConversation(&rec)
	if !ok {
		t.Fatalf("record %q names no kiro-cli conversation", rec.Argv)
	}
	return &restoredTab{rec: rec, conv: &conv}
}

// TestSessionBuilder_savedSourceDecides pins that the saved record picks the conversation
// source and id: a configured flag that picks another is dropped, the rest kept.
func TestSessionBuilder_savedSourceDecides(t *testing.T) {
	const id = "sess_47400f57-1c2d-4e5f-8a9b-00000000000a"
	fixed := []string{"/bin/sh", "-c", `printf '['; printf '<%s>' "$@"; printf '|\n'; exec cat`, "sh"}
	cases := []struct {
		name string
		chat []string
		rec  []string
		want string
	}{
		{"local record, configured cloud", []string{"--cloud", "--effort", "high"}, kiroLocalArgv(id), "[<--effort><high><--agent-engine=v3><--resume-id><" + id + ">|"},
		{"cloud record, configured cloud", []string{"--tui", "--cloud"}, kiroCloudArgv(id), "[<--tui><--agent-engine=v3><--cloud><--resume-id><" + id + ">|"},
		{
			"configured conversation pickers",
			[]string{"--resume", "-r", "--resume-picker", "--sessions", "--resume-id", "sess_other", "--resume-id=sess_other", "--tui"},
			kiroLocalArgv(id),
			"[<--tui><--agent-engine=v3><--resume-id><" + id + ">|",
		},
		{"input after the end of options", []string{"--tui", "--", "--cloud"}, kiroLocalArgv(id), "[<--tui><--agent-engine=v3><--resume-id><" + id + "><--><--cloud>|"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := newTestDeps(true)
			deps.cmd = func() []string { return slices.Concat(fixed, tc.chat) }
			h := newSessionBuilder(deps)(restoredFrom(t, terminal.ProgramResume{Argv: tc.rec}))("tab")
			t.Cleanup(func() { shutdownHandler(t, h) })
			if err := h.StartEager(); err != nil {
				t.Fatalf("StartEager: %v", err)
			}
			awaitHandlerText(t, h, tc.want)
		})
	}
}

func TestSessionBuilder_resumeArgv(t *testing.T) {
	// The shape sessionCommand returns: four fixed items plus one chat arg, so len 5
	// and cap 8, with spare capacity an append would write into across tabs.
	argv := append([]string{"/bin/sh", "-c", `printf '<%s>' "$@"; printf '|\n'; exec cat`, "sh"}, "--tui")
	if len(argv) != 5 || cap(argv) != 8 {
		t.Fatalf("fixture argv len %d cap %d, want 5 and 8", len(argv), cap(argv))
	}
	deps := newTestDeps(true)
	deps.cmd = func() []string { return argv }
	build := newSessionBuilder(deps)

	const idA = "sess_47400f57-1c2d-4e5f-8a9b-00000000000a"
	const idB = "sess_47400F57-1C2D-4E5F-8A9B-00000000000B"
	hA := build(restoredFrom(t, terminal.ProgramResume{Argv: kiroLocalArgv(idA), Cwd: "/work"}))("tab-a")
	hB := build(restoredFrom(t, terminal.ProgramResume{Argv: kiroCloudArgv(idB)}))("tab-b")
	for _, h := range []*terminal.Handler{hA, hB} {
		t.Cleanup(func() { shutdownHandler(t, h) })
		if err := h.StartEager(); err != nil {
			t.Fatalf("StartEager: %v", err)
		}
	}
	awaitHandlerText(t, hA, "<--tui><--agent-engine=v3><--resume-id><"+idA+">|")
	awaitHandlerText(t, hB, "<--tui><--agent-engine=v3><--cloud><--resume-id><"+idB+">|")
	if rec, ok := hA.ProgramResume(); !ok || !slices.Equal(rec.Argv, kiroLocalArgv(idA)) {
		t.Errorf("restored handler holds %+v ok=%v, want the record it was built from", rec, ok)
	}
}

func TestCreateGate_restoringLayer(t *testing.T) {
	var pending, kiroUnready, toolsSyncing atomic.Bool
	deps := newTestDeps(true)
	deps.restoring = pending.Load
	deps.toolsSyncing = toolsSyncing.Load
	deps.kiroReady = func() (bool, string) {
		if kiroUnready.Load() {
			return false, "kiro-cli installing"
		}
		return true, ""
	}
	mux := http.NewServeMux()
	mgr := registerRoutes(mux, deps, newSessionBuilder(deps)(nil))
	t.Cleanup(func() { shutdownManager(t, mgr) })

	serve := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, http.NoBody))
		return rec
	}
	layout := terminal.SessionsSubtreePath + "layout"
	expect503 := func(t *testing.T, rec *httptest.ResponseRecorder, what, reason, retry string) {
		t.Helper()
		code := `"code":"session_not_ready"`
		if reason == terminal.RestoringMessage {
			code = `"code":"` + string(terminal.ErrorCodeRestoring) + `"`
		}
		if body := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"message":"`+reason+`"`) || !strings.Contains(body, code) {
			t.Errorf("%s = %d %s, want 503 %s %q", what, rec.Code, body, code, reason)
		}
		if got := rec.Header().Get("Retry-After"); got != retry {
			t.Errorf("%s Retry-After = %q, want %q", what, got, retry)
		}
	}

	t.Run("pending holds create and the layout read, not the list", func(t *testing.T) {
		pending.Store(true)
		expect503(t, serve(http.MethodPost, terminal.SessionsPath), "POST", terminal.RestoringMessage, "1")
		expect503(t, serve(http.MethodGet, layout), "GET layout", terminal.RestoringMessage, "1")
		if rec := serve(http.MethodGet, terminal.SessionsPath); rec.Code != http.StatusOK {
			t.Errorf("GET list while pending = %d, want 200", rec.Code)
		}
	})

	t.Run("an unready kiro-cli outranks the restore on create and the layout read", func(t *testing.T) {
		pending.Store(true)
		kiroUnready.Store(true)
		defer kiroUnready.Store(false)
		expect503(t, serve(http.MethodPost, terminal.SessionsPath), "POST", "kiro-cli installing", "5")
		expect503(t, serve(http.MethodGet, layout), "GET layout", "kiro-cli installing", "5")
		if rec := serve(http.MethodGet, terminal.SessionsPath); rec.Code != http.StatusOK {
			t.Errorf("GET list while kiro-cli installs = %d, want 200", rec.Code)
		}
	})

	t.Run("converging tools outrank the restore on the layout read", func(t *testing.T) {
		pending.Store(true)
		toolsSyncing.Store(true)
		defer toolsSyncing.Store(false)
		expect503(t, serve(http.MethodGet, layout), "GET layout", "tools installing", "5")
	})

	t.Run("an unready kiro-cli does not hold the layout read once the restore is done", func(t *testing.T) {
		pending.Store(false)
		kiroUnready.Store(true)
		defer kiroUnready.Store(false)
		if rec := serve(http.MethodGet, layout); rec.Code != http.StatusOK {
			t.Errorf("GET layout with no restore pending = %d %s, want 200", rec.Code, rec.Body.String())
		}
	})

	t.Run("cleared, both pass through", func(t *testing.T) {
		pending.Store(false)
		if rec := serve(http.MethodGet, layout); rec.Code != http.StatusOK {
			t.Errorf("GET layout after the restore = %d, want 200", rec.Code)
		}
		// The created /bin/cat session is torn down by the manager's cleanup.
		if rec := serve(http.MethodPost, terminal.SessionsPath); rec.Code != http.StatusCreated {
			t.Errorf("POST after the restore = %d %s, want 201", rec.Code, rec.Body.String())
		}
	})
}

// TestTabRestorer_launchCommand pins that the restore, not the configured chat flags,
// decides what a restored tab's kiro-cli opens: a fresh chat drops every configured
// conversation, and a resume also takes the saved source and agent engine. Options are
// read by arity, so a short group loses only its -r and a value is never read as a flag.
func TestTabRestorer_launchCommand(t *testing.T) {
	const id = "sess_47400f57-1c2d-4e5f-8a9b-00000000000c"
	fixed := []string{"/bin/sh", "-c", `printf '['; printf '<%s>' "$@"; printf '|\n'; exec cat`, "sh"}
	workDir := t.TempDir()
	local := func(t *testing.T, home string) *terminal.ProgramResume {
		plantRecord(t, home, id, id, "t")
		return &terminal.ProgramResume{Argv: kiroLocalArgv(id), Cwd: workDir}
	}
	cloud := func(*testing.T, string) *terminal.ProgramResume {
		return &terminal.ProgramResume{Argv: kiroCloudArgv(id)}
	}
	cleared := func(*testing.T, string) *terminal.ProgramResume { return nil }
	cases := []struct {
		rec  func(*testing.T, string) *terminal.ProgramResume
		name string
		chat []string
		want string
	}{
		{
			cleared, "a cleared tab drops a configured conversation",
			[]string{"--resume-id", "sess_other", "--resume-id=sess_other", "--effort", "high"},
			"[<--effort><high>|",
		},
		{
			cleared, "a cleared tab keeps a configured source and engine",
			[]string{"-ra", "--resume", "--resume-picker", "--sessions", "--cloud", "--repo", "r", "--v2"},
			"[<-a><--cloud><--repo><r><--v2>|",
		},
		{
			cloud, "a resume keeps the saved engine",
			[]string{"--v2", "--v3", "--legacy-ui", "--classic", "--agent-engine", "v2", "--agent-engine=v2", "--effort", "high"},
			"[<--effort><high><--agent-engine=v3><--cloud><--resume-id><" + id + ">|",
		},
		{
			local, "a local resume drops a configured cloud repository",
			[]string{"--cloud", "--repo", "r", "--repo=r", "--tui"},
			"[<--tui><--agent-engine=v3><--resume-id><" + id + ">|",
		},
		{
			cloud, "short options are read by arity",
			[]string{"-ra", "-vrv", "-fr", "-w", "never", "-r", "-d", "-r", "--", "-r", "--cloud"},
			"[<-a><-vv><-w><never><--agent-engine=v3><--cloud><--resume-id><" + id + "><--><-r><--cloud>|",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			deps := newTestDeps(true)
			deps.cmd = func() []string { return slices.Concat(fixed, tc.chat) }
			set := entrySet(terminal.SessionSetEntry{Alias: "k3q7m2xa", ProgramResume: tc.rec(t, home)})
			var pending atomic.Bool
			r := newTabRestorer(newSessionTitleSync(home), workDir, &set, newSessionBuilder(deps), &pending)
			spec, ok := r.plan(t.Context(), 0, set.Sessions[0])
			if !ok {
				t.Fatal("plan restored no tab")
			}
			h := spec.Build("tab")
			t.Cleanup(func() { shutdownHandler(t, h) })
			if err := h.StartEager(); err != nil {
				t.Fatalf("StartEager: %v", err)
			}
			awaitHandlerText(t, h, tc.want)
		})
	}
}
