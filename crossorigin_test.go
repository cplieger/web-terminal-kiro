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
	"github.com/cplieger/go/slogx/capture"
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
// passes only when its Origin is its own origin on a Host ALLOWED_HOSTS lists; an
// unset list refuses it, and Sec-Fetch-Site: same-origin passes with no list. Each
// pass is asserted beside the refusals, since a layer that refused everything would
// satisfy them alone.
func TestCrossOriginChecksEveryWrite(t *testing.T) {
	t.Setenv("ALLOWED_HOSTS", "webterm.example.com,192.168.1.5")
	listed := parseAllowedHosts()
	t.Setenv("ALLOWED_HOSTS", "")
	unset := parseAllowedHosts()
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
		{name: "own origin with ALLOWED_HOSTS unset", policy: unset, host: "192.168.1.5:9848", origin: "http://192.168.1.5:9848", wantCode: "cross_origin_refused"},
		// The host gate admits a loopback peer naming localhost unlisted, so this
		// write reaches crossOrigin with a Host the list does not name.
		{name: "own origin on an unlisted host", policy: listed, host: "localhost:9848", remote: "127.0.0.1:50000", origin: "http://localhost:9848", wantCode: "cross_origin_refused"},
		{name: "own origin on an unlisted LAN host", policy: listed, host: "192.168.1.9:9848", origin: "http://192.168.1.9:9848", wantCode: "host_not_allowed"},
		{name: "own origin over https on a plain-HTTP request", policy: listed, host: "webterm.example.com:9848", origin: "https://webterm.example.com:9848", wantCode: "cross_origin_refused"},
		{name: "same-origin fetch metadata with ALLOWED_HOSTS unset", policy: unset, host: "192.168.1.5:9848", origin: "http://192.168.1.5:9848", site: "same-origin"},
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

// TestWarnIfNoAllowedHosts pins the startup warning for an unset ALLOWED_HOSTS: it
// names DNS rebinding and says plain-HTTP writes will be refused, and it is silent
// once the list is set. Serial: it replaces the process-global logger.
func TestWarnIfNoAllowedHosts(t *testing.T) {
	t.Run("listed", func(t *testing.T) {
		t.Setenv("ALLOWED_HOSTS", "webterm.example.com")
		policy := parseAllowedHosts()
		records := capture.Default(t)
		warnIfNoAllowedHosts(policy)
		if records.Len() != 0 {
			t.Errorf("warnIfNoAllowedHosts warned with ALLOWED_HOSTS set: %q", records.Messages())
		}
	})
	t.Run("unset", func(t *testing.T) {
		t.Setenv("ALLOWED_HOSTS", "")
		policy := parseAllowedHosts()
		records := capture.Default(t)
		warnIfNoAllowedHosts(policy)
		if records.Len() != 1 {
			t.Fatalf("log = %q, want one warning", records.Messages())
		}
		for _, want := range []string{"ALLOWED_HOSTS", "DNS rebinding open", "plain HTTP", "refused"} {
			if !records.Contains(want) {
				t.Errorf("warning = %q, want it to say %q", records.Messages(), want)
			}
		}
		if !records.AttrContains("ALLOWED_HOSTS", "hint", "HTTPS and localhost need no list") {
			t.Errorf("warning hint does not say HTTPS and localhost need no list")
		}
	})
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
// segment is refused by canonicalPathGuard, which runs first, and a percent-encoded
// letter, which decodes to the canonical path, gets the origin check and is refused
// for a curl that sends no fetch header.
func TestLoopbackExemptionNeedsTheCanonicalPath(t *testing.T) {
	_, h, rescans := loopbackChain(t)
	for _, tc := range []struct {
		target string
		want   errcode.Code
	}{
		{"//api/tools", "non_canonical_path"},
		{"/api/./tools", "non_canonical_path"},
		{"/api/%74ools", "cross_origin_refused"},
		{toolsPath + "//gopls", "non_canonical_path"},
		{toolsPath + "/./gopls", "non_canonical_path"},
		{toolsPath + "/%67opls", "cross_origin_refused"},
		{"//api/kiro-cli/rescan", "non_canonical_path"},
		{"/api/kiro-cli/./rescan", "non_canonical_path"},
		{"/api/kiro-cli/%72escan", "cross_origin_refused"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			if loopbackExempt(loopbackRequest(http.MethodPost, tc.target, "")) {
				t.Errorf("loopbackExempt(POST %s) = true, want no exemption for a non-canonical spelling", tc.target)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, loopbackRequest(http.MethodPost, tc.target, ""))
			if got := envelopeCode(rec); got != tc.want {
				t.Errorf("POST %s = %d %s, want %s", tc.target, rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
	if n := rescans.Load(); n != 0 {
		t.Errorf("kiroRescan ran %d time(s), want 0 for non-canonical spellings", n)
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
