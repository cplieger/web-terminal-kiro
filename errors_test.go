package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpserver/v3/httpservertest"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/toolbelt/v3/httpapi"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// The package writes exactly codeSpecs plus the httpserver codes it answers
// itself, and every code the listener answers, the tools API's included,
// reaches the client with a remediation.
func TestCodeSpecs_matchSource(t *testing.T) {
	written := maps.Clone(codeSpecs)
	lib := httpserver.CodeSpecs()
	written["method_not_allowed"] = lib["method_not_allowed"]
	written[terminal.ErrorCodeRestoring] = terminal.CodeSpecs()[terminal.ErrorCodeRestoring]
	httpservertest.CheckCodeSpecs(t, ".", written)
	all := maps.Clone(codeSpecs)
	maps.Copy(all, httpapi.CodeSpecs())
	for _, code := range []errcode.Code{"host_not_allowed", "rate_limited", "too_many_auth_failures", "cross_origin_refused", "loopback_only", "method_not_allowed", "internal_error"} {
		all[code] = errcode.Spec{}
	}
	for code := range all {
		if spec, ok := catalog.Lookup(code); !ok || spec.Remediation == "" {
			t.Errorf("catalog has no remediation for %q", code)
		}
	}
}

// The catalog holds every code the engine's session routes answer, at the
// engine's status, so the manager's refusals carry a remediation.
func TestCatalogOwnsEngineCodes(t *testing.T) {
	for code, want := range terminal.CodeSpecs() {
		if spec, ok := catalog.Lookup(code); !ok || spec.Status != want.Status || spec.Remediation == "" {
			t.Errorf("catalog %q = %+v (found %v), want status %d with a remediation", code, spec, ok, want.Status)
		}
	}
}

// The three httpserver codes this app rewords carry its words, so an entry keyed
// by the wrong constant, or a dropped one, cannot leave the built-in words in place.
func TestCatalogRewordsServerCodes(t *testing.T) {
	base, err := httpwire.NewCatalog()
	if err != nil {
		t.Fatalf("NewCatalog() error: %v", err)
	}
	for _, code := range []errcode.Code{"cross_origin_refused", "rate_limited", "loopback_only"} {
		t.Run(string(code), func(t *testing.T) {
			got, _ := catalog.Lookup(code)
			builtin, _ := base.Lookup(code)
			if got.Remediation == builtin.Remediation {
				t.Errorf("catalog %q remediation = %q, the built-in words, want this app's", code, got.Remediation)
			}
		})
	}
}

// host_not_allowed carries the sentence httpserver's requests-and-responses.md
// gives HostRefusalSpecs("ALLOWED_HOSTS"), so a refusal names the setting.
func TestCatalogHostRefusalNamesTheSetting(t *testing.T) {
	const want = "Add this request's host name to ALLOWED_HOSTS, or use a host name it lists."
	if got, ok := catalog.Lookup("host_not_allowed"); !ok || got.Remediation != want {
		t.Errorf("catalog host_not_allowed = %+v (found %v), want remediation %q", got, ok, want)
	}
}

// The tools API's retryable 503s reach the client with their wait in the body as
// well as the header: tool_queue_full after 10 s, tool_shutting_down after 30 s
// (toolbelt docs/http-api.md).
func TestCatalogCarriesToolRetryDelays(t *testing.T) {
	for code, want := range map[errcode.Code]time.Duration{
		"tool_queue_full":    10 * time.Second,
		"tool_shutting_down": 30 * time.Second,
	} {
		t.Run(string(code), func(t *testing.T) {
			rec := httptest.NewRecorder()
			errorResponder(rec, httptest.NewRequest(http.MethodPost, toolsPath, http.NoBody), http.StatusServiceUnavailable, code, "refused")
			var env httpwire.Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("body %q is not an envelope: %v", rec.Body.String(), err)
			}
			if rec.Code != http.StatusServiceUnavailable || env.Code != code {
				t.Errorf("%s = %d %q, want 503 with its code", code, rec.Code, env.Code)
			}
			if env.RetryAfterMS != want.Milliseconds() {
				t.Errorf("%s retry_after_ms = %d, want %d", code, env.RetryAfterMS, want.Milliseconds())
			}
			if got, wantHeader := rec.Header().Get("Retry-After"), strconv.Itoa(int(want.Seconds())); got != wantHeader {
				t.Errorf("%s Retry-After = %q, want %q", code, got, wantHeader)
			}
		})
	}
}
