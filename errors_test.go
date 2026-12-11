package main

import (
	"maps"
	"testing"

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

// The four httpserver codes this app rewords carry its words, so a misspelt
// key in the catalog's set cannot leave the built-in words in place.
func TestCatalogRewordsServerCodes(t *testing.T) {
	base, err := httpwire.NewCatalog()
	if err != nil {
		t.Fatalf("NewCatalog() error: %v", err)
	}
	for _, code := range []errcode.Code{"cross_origin_refused", "host_not_allowed", "rate_limited", "loopback_only"} {
		t.Run(string(code), func(t *testing.T) {
			got, _ := catalog.Lookup(code)
			builtin, _ := base.Lookup(code)
			if got.Remediation == builtin.Remediation {
				t.Errorf("catalog %q remediation = %q, the built-in words, want this app's", code, got.Remediation)
			}
		})
	}
}
