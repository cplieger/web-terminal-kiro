package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// envelopeCode is the code of rec's httpserver error envelope, "" when the body is
// not one.
func envelopeCode(rec *httptest.ResponseRecorder) errcode.Code {
	var env httpserver.ErrorResponse
	if json.Unmarshal(rec.Body.Bytes(), &env) != nil {
		return ""
	}
	return env.Code
}

// TestCrossOriginChecksEveryWrite pins the write gate through the real chain. A
// browser sends no Sec-Fetch-Site over plain HTTP to a LAN address, so such a write
// passes only when its Origin is its own origin on a Host ALLOWED_HOSTS lists. An
// unset list refuses every non-loopback Host at the host gate, Sec-Fetch-Site:
// same-origin writes included, and Sec-Fetch-Site: same-origin passes on a loopback
// Host the list leaves out. Each pass is asserted beside the refusals, since a layer
// that refused everything would satisfy them alone.
func TestCrossOriginChecksEveryWrite(t *testing.T) {
	t.Setenv("ALLOWED_HOSTS", "webterm.example.com,192.168.1.5")
	listed := allowedHosts()
	t.Setenv("ALLOWED_HOSTS", "")
	unset := allowedHosts()
	for _, tc := range []struct {
		name     string
		policy   *httpserver.HostPolicy
		host     string
		remote   string
		origin   string
		site     string
		wantCode errcode.Code // "" means the write reaches the session route
	}{
		{name: "own origin on a listed name", policy: listed, host: "webterm.example.com:9848", origin: "http://webterm.example.com:9848"},
		{name: "own origin on a listed IP", policy: listed, host: "192.168.1.5:9848", origin: "http://192.168.1.5:9848"},
		{name: "own origin with ALLOWED_HOSTS unset", policy: unset, host: "192.168.1.5:9848", origin: "http://192.168.1.5:9848", wantCode: "host_not_allowed"},
		// The host gate admits a loopback peer naming localhost unlisted, so this
		// write reaches crossOrigin with a Host the list does not name.
		{name: "own origin on an unlisted host", policy: listed, host: "localhost:9848", remote: "127.0.0.1:50000", origin: "http://localhost:9848", wantCode: "cross_origin_refused"},
		{name: "own origin on an unlisted LAN host", policy: listed, host: "192.168.1.9:9848", origin: "http://192.168.1.9:9848", wantCode: "host_not_allowed"},
		{name: "own origin over https on a plain-HTTP request", policy: listed, host: "webterm.example.com:9848", origin: "https://webterm.example.com:9848", wantCode: "cross_origin_refused"},
		{name: "same-origin fetch metadata with ALLOWED_HOSTS unset", policy: unset, host: "192.168.1.5:9848", origin: "http://192.168.1.5:9848", site: "same-origin", wantCode: "host_not_allowed"},
		{name: "same-origin fetch metadata on an unlisted loopback host", policy: listed, host: "localhost:9848", remote: "127.0.0.1:50000", origin: "http://localhost:9848", site: "same-origin"},
		{name: "cross-site fetch metadata", policy: listed, host: "webterm.example.com:9848", origin: "https://attacker.example.net", site: "cross-site", wantCode: "cross_origin_refused"},
		{name: "cross-site origin without fetch metadata", policy: listed, host: "webterm.example.com:9848", origin: "http://attacker.example.net", wantCode: "cross_origin_refused"},
		{name: "no origin and no fetch metadata", policy: listed, host: "webterm.example.com:9848", wantCode: "cross_origin_refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hit atomic.Bool
			mux := http.NewServeMux()
			mux.HandleFunc("POST "+terminal.SessionsPath, func(w http.ResponseWriter, _ *http.Request) {
				hit.Store(true)
				w.WriteHeader(http.StatusCreated)
			})
			req := httptest.NewRequest(http.MethodPost, "http://"+tc.host+terminal.SessionsPath, http.NoBody)
			if tc.remote != "" {
				req.RemoteAddr = tc.remote
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.site != "" {
				req.Header.Set("Sec-Fetch-Site", tc.site)
			}
			rec := httptest.NewRecorder()
			buildHandler(mux, nil, "default-src 'self'", tc.policy).ServeHTTP(rec, req)

			if tc.wantCode == "" {
				if !hit.Load() {
					t.Errorf("POST %s = %d (body %q), want it to reach the session route", terminal.SessionsPath, rec.Code, rec.Body.String())
				}
				return
			}
			if hit.Load() {
				t.Errorf("POST %s reached the session route, want it refused with %s", terminal.SessionsPath, tc.wantCode)
			}
			var env httpserver.ErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || rec.Code != http.StatusForbidden || env.Code != tc.wantCode || env.RequestID == "" {
				t.Errorf("POST %s = %d %q, want 403 with the %s envelope and a request id", terminal.SessionsPath, rec.Code, rec.Body.String(), tc.wantCode)
			}
			if !strings.Contains(env.Remediation, "ALLOWED_HOSTS") {
				t.Errorf("refusal remediation = %q, want it to name ALLOWED_HOSTS", env.Remediation)
			}
		})
	}
}

// A page of another site opens no WebSocket to a terminal here: the server refuses it
// before the engine sees it. The page the server sent does.
func TestCrossOriginChecksWebSockets(t *testing.T) {
	t.Setenv("ALLOWED_HOSTS", "webterm.example.com")
	listed := allowedHosts()
	for _, tc := range []struct {
		name, origin, site string
		refused            bool
	}{
		{name: "own page over plain HTTP", origin: "http://webterm.example.com:9848"},
		{name: "own page behind a proxy with TLS", origin: "https://webterm.example.com:9848", site: "same-origin"},
		{name: "another site", origin: "https://attacker.example.net", site: "cross-site", refused: true},
		{name: "another site over plain HTTP", origin: "http://attacker.example.net", refused: true},
		{name: "a script that names nothing", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hit atomic.Bool
			mux := http.NewServeMux()
			mux.HandleFunc("GET "+terminal.WSPath, func(http.ResponseWriter, *http.Request) { hit.Store(true) })
			h := buildHandler(mux, nil, "default-src 'self'", listed)
			req := httptest.NewRequest(http.MethodGet, "http://webterm.example.com:9848"+terminal.WSPath, http.NoBody)
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.site != "" {
				req.Header.Set("Sec-Fetch-Site", tc.site)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var env httpserver.ErrorResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			if hit.Load() == tc.refused || tc.refused && (rec.Code != http.StatusForbidden || env.Code != "cross_origin_refused") {
				t.Errorf("answered %d %q, reached the terminal %t, want refused %t", rec.Code, rec.Body.String(), hit.Load(), tc.refused)
			}
		})
	}
}

// loopbackChain is the production chain over routes with the tools API and a
// counting kiro-cli rescan hook mounted, so a test can tell a rescan that ran from
// one that was refused.
func loopbackChain(t *testing.T) (*http.ServeMux, http.Handler, *atomic.Int64) {
	t.Helper()
	deps := newToolsDeps(t)
	var rescans atomic.Int64
	deps.kiroRescan = func(context.Context) (bool, error) {
		rescans.Add(1)
		return true, nil
	}
	mux, _, csp := mustRegisterRoutes(t, deps)
	return mux, buildHandler(mux, nil, csp, nil), &rescans
}

// loopbackProbes are a path under each of loopbackRoutes, its subtree included.
func loopbackProbes() []string {
	var probes []string
	for _, route := range loopbackRoutes {
		probes = append(probes, route.path)
		if route.subtree {
			probes = append(probes, route.path+"/gopls")
		}
	}
	return probes
}

// TestLoopbackRoutesAreTheLoopbackGate pins that the routes crossOrigin exempts and
// the routes httpserver.LoopbackOnly guards are one set. The exemption reads
// loopbackRoutes, and mountLoopback refuses a path it does not list; so each listed
// path must answer loopback_only to a browser-shaped request at the mux, and no
// other route this app mounts may.
func TestLoopbackRoutesAreTheLoopbackGate(t *testing.T) {
	mux, _, rescans := loopbackChain(t)
	browser := func(method, target string) *httptest.ResponseRecorder {
		req := loopbackRequest(method, target, "")
		req.Header.Set("Origin", "http://localhost:9848")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	for _, p := range loopbackProbes() {
		if !loopbackExempt(loopbackRequest(http.MethodPost, p, "")) {
			t.Errorf("loopbackExempt(POST %s) = false, want the exemption for a listed loopback route", p)
		}
		if rec := browser(http.MethodPost, p); rec.Code != http.StatusForbidden || envelopeCode(rec) != "loopback_only" {
			t.Errorf("POST %s with Origin at the mux = %d %s, want 403 loopback_only: loopbackRoutes lists a route LoopbackOnly does not guard", p, rec.Code, rec.Body.String())
		}
	}
	for _, p := range []string{"/", "/index.html", terminal.WSPath, terminal.SessionsPath, terminal.SessionsPath + "/deadbeef", uploadsPath, healthPath, apiPrefix + "kiro-cli"} {
		if loopbackExempt(loopbackRequest(http.MethodPost, p, "")) {
			t.Errorf("loopbackExempt(POST %s) = true, want no exemption off loopbackRoutes", p)
		}
		if rec := browser(http.MethodGet, p); envelopeCode(rec) == "loopback_only" {
			t.Errorf("GET %s at the mux = %d loopback_only, want no loopback gate on a route loopbackRoutes does not list", p, rec.Code)
		}
	}
	if n := rescans.Load(); n != 0 {
		t.Errorf("kiroRescan ran %d time(s), want 0 for browser-shaped requests", n)
	}
	defer func() {
		if recover() == nil {
			t.Error("mountLoopback on a path loopbackRoutes does not list did not panic")
		}
	}()
	mountLoopback(http.NewServeMux(), "POST "+uploadsPath, http.NotFoundHandler())
}

// TestLoopbackExemptionNeedsTheCanonicalPath pins that only the escaped canonical
// spelling of a loopback route skips crossOrigin. Through the chain, an empty or dot
// segment, written or percent-encoded, and an encoded "/" or "\" inside a segment
// are refused by CanonicalPaths, which runs first; a percent-escape that
// CanonicalPaths passes (an escaped letter) loses the exemption, so a curl that
// sends no fetch header is refused.
func TestLoopbackExemptionNeedsTheCanonicalPath(t *testing.T) {
	_, h, rescans := loopbackChain(t)
	post := func(target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, loopbackRequest(http.MethodPost, target, ""))
		return rec
	}
	for _, target := range []string{
		"//api/tools",
		"/api/./tools",
		toolsPath + "//gopls",
		toolsPath + "/./gopls",
		toolsPath + "/%2e%2e",
		toolsPath + "/%2E/gopls",
		toolsPath + "/x%2F..%2F..%2Ftools",
		toolsPath + "/x%5Cgopls",
		"//api/kiro-cli/rescan",
		"/api/kiro-cli/./rescan",
	} {
		t.Run(strings.ReplaceAll(target, "/", "_"), func(t *testing.T) {
			if rec := post(target); rec.Code != http.StatusBadRequest || envelopeCode(rec) != "non_canonical_path" {
				t.Errorf("POST %s = %d %s, want 400 non_canonical_path", target, rec.Code, rec.Body.String())
			}
		})
	}
	for _, target := range []string{
		"/api/%74ools",
		toolsPath + "/%67opls",
		"/api/kiro-cli/%72escan",
	} {
		t.Run(strings.ReplaceAll(target, "/", "_"), func(t *testing.T) {
			if loopbackExempt(loopbackRequest(http.MethodPost, target, "")) {
				t.Errorf("loopbackExempt(POST %s) = true, want no exemption for an escaped spelling", target)
			}
			if rec := post(target); rec.Code != http.StatusForbidden || envelopeCode(rec) != "cross_origin_refused" {
				t.Errorf("POST %s = %d %s, want 403 cross_origin_refused", target, rec.Code, rec.Body.String())
			}
		})
	}
	if n := rescans.Load(); n != 0 {
		t.Errorf("kiroRescan ran %d time(s), want 0 for non-canonical spellings", n)
	}
}

// TestLoopbackToolInstallReachesTheToolsAPI pins that the in-container curl's
// POST toolsPath/{name}/install, two segments under toolsPath, passes crossOrigin
// and reaches toolbelt's install handler: toolsPath is exempt as a subtree, not
// as one path. A disabled entry makes the handler's own answer, 409 tool_disabled,
// the proof it ran.
func TestLoopbackToolInstallReachesTheToolsAPI(t *testing.T) {
	_, h, _ := loopbackChain(t)
	add := httptest.NewRecorder()
	h.ServeHTTP(add, loopbackRequest(http.MethodPost, toolsPath, `{"name":"gopls","source":"go:golang.org/x/tools/gopls","version":"v0.20.0","disabled":true}`))
	if add.Code != http.StatusAccepted {
		t.Fatalf("POST %s adding a disabled gopls = %d %s, want 202", toolsPath, add.Code, add.Body.String())
	}
	target := toolsPath + "/gopls/install"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, loopbackRequest(http.MethodPost, target, ""))
	if rec.Code != http.StatusConflict || envelopeCode(rec) != "tool_disabled" {
		t.Errorf("POST %s = %d %s, want the install handler's 409 tool_disabled", target, rec.Code, rec.Body.String())
	}
}

// TestLoopbackRoutesRefuseBrowserWrites pins the exemption's safety through the
// chain: a write a browser sends to a loopback route carries Origin, and Sec-Fetch-
// Site where the browser sends it, so LoopbackOnly refuses it with loopback_only;
// the in-container curl, which sends neither from a loopback peer, reaches the
// handler with no header to add.
func TestLoopbackRoutesRefuseBrowserWrites(t *testing.T) {
	_, h, rescans := loopbackChain(t)
	writes := []struct{ method, target, body string }{
		{http.MethodPost, toolsPath, "not json"},
		{http.MethodPatch, toolsPath + "/gopls", "not json"},
		{http.MethodPost, kiroRescanPath, ""},
	}
	for _, w := range writes {
		for _, site := range []string{"cross-site", "same-origin", ""} {
			req := loopbackRequest(w.method, w.target, w.body)
			req.Header.Set("Origin", "http://localhost:9848")
			if site != "" {
				req.Header.Set("Sec-Fetch-Site", site)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || envelopeCode(rec) != "loopback_only" {
				t.Errorf("%s %s with Origin and Sec-Fetch-Site %q = %d %s, want 403 loopback_only", w.method, w.target, site, rec.Code, rec.Body.String())
			}
		}
	}
	if n := rescans.Load(); n != 0 {
		t.Fatalf("kiroRescan ran %d time(s) for browser-shaped writes, want 0", n)
	}
	for _, w := range writes {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, loopbackRequest(w.method, w.target, w.body))
		switch code := envelopeCode(rec); {
		case code == "loopback_only" || code == "cross_origin_refused":
			t.Errorf("%s %s as the in-container curl sends it = %d %s, want it to reach the handler", w.method, w.target, rec.Code, code)
		case w.target != kiroRescanPath && rec.Code != http.StatusBadRequest:
			t.Errorf("%s %s with an undecodable body = %d %s, want the tools API's 400", w.method, w.target, rec.Code, rec.Body.String())
		}
	}
	if n := rescans.Load(); n != 1 {
		t.Errorf("kiroRescan ran %d time(s), want 1 from the in-container curl shape", n)
	}
}
