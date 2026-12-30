package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// loopbackRequest returns a request shaped like the in-container client the
// loopback routes are documented for (kiro-cli's `!` escape running `curl
// localhost:9848`): loopback socket peer and loopback Host, so LoopbackOnly
// admits it.
func loopbackRequest(method, target, body string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "localhost:9848"
	return req
}

// pageRequest is loopbackRequest as the page's own fetch sends it to a loopback
// address, with Sec-Fetch-Site: same-origin, which crossOrigin admits on any host.
// The loopback-only routes refuse it, since a browser never calls them.
func pageRequest(method, target, body string) *http.Request {
	req := loopbackRequest(method, target, body)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

// TestCanonicalPaths_refusesEveryRoute pins the refusal as httpserver's
// requests-and-responses.md "CanonicalPaths" states it: on every route, a path
// ServeMux would clean, or one with a segment that percent-decodes to "." or
// "..", or to a string holding "/" or "\", answers 400 non_canonical_path with
// the fixed message "request path is not canonical", never a redirect and never
// the path echoed, and the handler does not run.
func TestCanonicalPaths_refusesEveryRoute(t *testing.T) {
	_, h, rescans := loopbackChain(t)
	wantRemediation := httpserver.CodeSpecs()["non_canonical_path"].Remediation

	for _, tc := range []struct{ method, target string }{
		{http.MethodGet, "//healthz"},
		{http.MethodGet, "/./healthz"},
		{http.MethodGet, "/healthz/%2e%2e"},
		{http.MethodGet, "/api//tools"},
		{http.MethodGet, toolsPath + "/."},
		{http.MethodGet, "/api/x/../tools"},
		{http.MethodPatch, toolsPath + "//gopls"},
		{http.MethodGet, toolsPath + "/%2e%2e"},
		{http.MethodGet, toolsPath + "/sub/%2E%2e"},
		{http.MethodPatch, toolsPath + "/%2e/gopls"},
		{http.MethodPost, "//api/kiro-cli/rescan"},
		{http.MethodPost, "/api/kiro-cli/./rescan"},
		{http.MethodPost, kiroRescanPath + "/.%2e"},
		{http.MethodGet, toolsPath + "/a%2Fb"},
		{http.MethodPatch, toolsPath + "/a%2fb"},
		{http.MethodGet, toolsPath + "/a%5Cb"},
		{http.MethodPost, kiroRescanPath + "%5c"},
		{http.MethodGet, "//"},
		{http.MethodGet, "//index.html"},
		{http.MethodGet, "/./index.html"},
		{http.MethodGet, "/x/../app.js"},
		{http.MethodGet, "/%2e/index.html"},
		{http.MethodGet, "/" + terminal.WSPath},
		{http.MethodGet, "/api//sessions"},
		{http.MethodGet, "/api//sessions/events"},
		{http.MethodGet, terminal.SessionsPath + "/%2e%2e"},
		{http.MethodGet, terminal.SessionsPath + "/x/%2e."},
		{http.MethodGet, terminal.SessionsPath + "/x%2F..%2Fy"},
		{http.MethodGet, "/a%2Fapp.js"},
		{http.MethodPost, "/api//uploads"},
	} {
		t.Run(tc.method+" "+strings.ReplaceAll(tc.target, "/", "_"), func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, loopbackRequest(tc.method, tc.target, ""))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s %s = %d (Location %q), want 400; body %s",
					tc.method, tc.target, rec.Code, rec.Header().Get("Location"), rec.Body.String())
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Errorf("%s %s set Location %q, want a refusal, not a redirect", tc.method, tc.target, loc)
			}
			var got httpwire.Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("%s %s: body %q is not the error envelope: %v", tc.method, tc.target, rec.Body.String(), err)
			}
			if got.Code != "non_canonical_path" || got.Message != "request path is not canonical" {
				t.Errorf("%s %s: envelope = %q %q, want non_canonical_path with the fixed message", tc.method, tc.target, got.Code, got.Message)
			}
			if got.Remediation != wantRemediation || got.RequestID == "" {
				t.Errorf("%s %s: remediation %q, request_id %q, want httpserver's remediation and a request id",
					tc.method, tc.target, got.Remediation, got.RequestID)
			}
			if strings.Contains(rec.Body.String(), tc.target) {
				t.Errorf("%s %s: body echoes the request path: %s", tc.method, tc.target, rec.Body.String())
			}
		})
	}
	if n := rescans.Load(); n != 0 {
		t.Errorf("kiroRescan ran %d time(s), want 0: a refused request has no side effect", n)
	}
}

// TestCanonicalPaths_passesCanonicalPaths pins the other half of the same
// section: a canonical path, and an escaped alias of one such as /heal%74hz
// (RFC 3986 section 6.2.2.2), reaches its own handler, which answers as it
// always does.
func TestCanonicalPaths_passesCanonicalPaths(t *testing.T) {
	deps := newToolsDeps(t)
	var rescans atomic.Int64
	deps.kiroRescan = func(context.Context) (bool, error) {
		rescans.Add(1)
		return true, nil
	}
	mux, _, csp := mustRegisterRoutes(t, deps)
	h := buildHandler(mux, nil, csp, nil)

	for _, tc := range []struct {
		method, target string
		want           int
		bodyHas        string
	}{
		{http.MethodGet, healthPath, http.StatusOK, `"status"`},
		{http.MethodGet, "/heal%74hz", http.StatusOK, `"status"`},
		{http.MethodGet, toolsPath, http.StatusOK, `"tools"`},
		{http.MethodGet, toolsPath + "/search", http.StatusOK, ""},
		{http.MethodGet, toolsPath + "/", http.StatusNotFound, ""},
		{http.MethodPost, kiroRescanPath, http.StatusOK, `"ok"`},
		{http.MethodGet, "/", http.StatusOK, "importmap"},
		{http.MethodGet, "/index.html", http.StatusMovedPermanently, ""},
		{http.MethodGet, terminal.WSPath, http.StatusUpgradeRequired, ""},
	} {
		t.Run(tc.method+" "+strings.ReplaceAll(tc.target, "/", "_"), func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, loopbackRequest(tc.method, tc.target, ""))
			if rec.Code != tc.want {
				t.Fatalf("%s %s = %d, want %d; body %s", tc.method, tc.target, rec.Code, tc.want, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.bodyHas) {
				t.Errorf("%s %s: body %q does not contain %q, so its own handler did not answer", tc.method, tc.target, rec.Body.String(), tc.bodyHas)
			}
		})
	}
	if n := rescans.Load(); n != 1 {
		t.Errorf("kiroRescan ran %d time(s), want 1 for the canonical repair POST", n)
	}
}

// TestCanonicalPaths_order pins the mount the docs give it: directly below the
// Host check, so an unlisted Host is refused first, and above everything that
// matches on the path, LoopbackOnly included, so a remote peer's non-canonical
// spelling of a loopback route gets the 400 while the canonical spelling keeps
// the loopback gate's 403.
func TestCanonicalPaths_order(t *testing.T) {
	capture.Default(t)
	mux, _, csp := mustRegisterRoutes(t, newToolsDeps(t))
	remote := func(h http.Handler, host, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, http.NoBody)
		req.RemoteAddr = "203.0.113.9:44321"
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	t.Setenv("ALLOWED_HOSTS", "terminal.example")
	listed := buildHandler(mux, nil, csp, allowedHosts())
	if rec := remote(listed, "attacker.example:9848", "//healthz"); rec.Code != http.StatusForbidden || envelopeCode(rec) != "host_not_allowed" {
		t.Errorf("GET //healthz on an unlisted Host = %d %s, want 403 host_not_allowed", rec.Code, rec.Body.String())
	}
	if rec := remote(listed, "terminal.example:9848", "/api//tools"); rec.Code != http.StatusBadRequest || envelopeCode(rec) != "non_canonical_path" {
		t.Errorf("remote GET /api//tools = %d %s, want 400 non_canonical_path", rec.Code, rec.Body.String())
	}
	if rec := remote(listed, "terminal.example:9848", toolsPath); rec.Code != http.StatusForbidden || envelopeCode(rec) != "loopback_only" {
		t.Errorf("remote GET %s = %d %s, want 403 loopback_only", toolsPath, rec.Code, rec.Body.String())
	}
}
