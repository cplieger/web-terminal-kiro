package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// TestStaticCachePolicyServedOnResponses pins the wiring of kiroCacheControl into
// httpserver.StaticHandler on served responses; TestKiroCacheControl owns the
// policy itself.
func TestStaticCachePolicyServedOnResponses(t *testing.T) {
	deps := newTestDeps(true)
	// The font entry is what this test adds to the shared default tree, under the
	// content-addressed name the build stamps. Built through buildStaticSurface, the
	// same call the composition root makes, so the option under test is wired
	// exactly as production wires it.
	staticSrv, _, err := buildStaticSurface(fstest.MapFS{
		"static/index.html":                       &fstest.MapFile{Data: []byte(testIndexHTML)},
		"static/vendor/fonts/mono.a1b2c3d4.woff2": &fstest.MapFile{Data: []byte("font-bytes")},
	})
	if err != nil {
		t.Fatalf("buildStaticSurface: %v", err)
	}
	deps.static = staticSrv
	mux, _, _ := mustRegisterRoutes(t, deps)

	for _, tc := range []struct{ path, wantCache string }{
		{path: "/vendor/fonts/mono.a1b2c3d4.woff2", wantCache: "public, max-age=31536000, immutable"},
		{path: "/", wantCache: "no-cache, must-revalidate"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, http.NoBody))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status = %d, want %d", tc.path, rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
				t.Errorf("GET %s: Cache-Control = %q, want %q (kiroCacheControl must be wired into httpserver.StaticHandler)", tc.path, got, tc.wantCache)
			}
		})
	}
}
