package main

import (
	"bytes"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

// serveOnLoopback serves h on 127.0.0.1 and returns the ":port" listen address
// the health command is given, as with the image's LISTEN_ADDR=:9848.
func serveOnLoopback(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return ":" + port
}

// TestHealthCommand_readsTheServedVerdict runs the health command against the
// app's own handler chain, with ALLOWED_HOSTS naming only an outside name: the
// probe's loopback request must still be admitted, and the exit code must follow
// the /healthz verdict.
func TestHealthCommand_readsTheServedVerdict(t *testing.T) {
	t.Setenv("ALLOWED_HOSTS", "webterm.example.com")
	for _, tc := range []struct {
		name  string
		ready bool
		want  int
		// line is the whole health-log output, which names LISTEN_ADDR and
		// never the address.
		line string
	}{
		{"ready", true, 0, ""},
		{"not ready", false, 1, "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, _, csp := mustRegisterRoutes(t, newTestDeps(tc.ready))
			addr := serveOnLoopback(t, buildHandler(mux, nil, csp, allowedHosts()))

			var out bytes.Buffer
			if got := healthCommand(&out, addr); got != tc.want {
				t.Fatalf("healthCommand(%q) = %d, want %d (output %q)", addr, got, tc.want, out.String())
			}
			if want := tc.line; out.String() != want {
				t.Errorf("output = %q, want %q", out.String(), want)
			}
		})
	}
}

// TestHealthCommand_probesTheNamedAddress serves on 127.0.0.2 only, so a health
// command that probed 127.0.0.1 for an address naming one host would be refused.
func TestHealthCommand_probesTheNamedAddress(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux routes all of 127.0.0.0/8 to loopback")
	}
	t.Setenv("ALLOWED_HOSTS", "webterm.example.com")
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Fatal(err)
	}
	mux, _, csp := mustRegisterRoutes(t, newTestDeps(true))
	srv := httptest.NewUnstartedServer(buildHandler(mux, nil, csp, allowedHosts()))
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	addr := ln.Addr().String()
	var out bytes.Buffer
	if got := healthCommand(&out, addr); got != 0 {
		t.Fatalf("healthCommand(%q) = %d, want 0 (output %q)", addr, got, out.String())
	}
}

// TestHealthMain_divertsTheDefaultLogger pins the probe's caller contract: the
// verb sends net/http's default-logger lines, which can hold peer bytes, nowhere
// while the probe runs.
func TestHealthMain_divertsTheDefaultLogger(t *testing.T) {
	prev := log.Writer()
	t.Cleanup(func() { log.SetOutput(prev) })
	duringProbe := make(chan io.Writer, 1)
	addr := serveOnLoopback(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		duringProbe <- log.Writer()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Setenv("LISTEN_ADDR", addr)

	var out bytes.Buffer
	if got := healthMain(&out); got != 1 {
		t.Fatalf("healthMain() = %d, want 1 (output %q)", got, out.String())
	}
	if out.String() != "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable\n" {
		t.Errorf("output = %q, want the one LISTEN_ADDR line", out.String())
	}
	if w := <-duringProbe; w != io.Discard {
		t.Errorf("log.Writer() = %v while the probe ran, want io.Discard", w)
	}
}

// TestListenAddr_default pins that the health command and the server read the
// same default, so an unset LISTEN_ADDR is probed where the server binds.
func TestListenAddr_default(t *testing.T) {
	t.Setenv("LISTEN_ADDR", "")
	if got := listenAddr(); got != ":9848" {
		t.Errorf("listenAddr() = %q, want :9848", got)
	}
	t.Setenv("LISTEN_ADDR", "127.0.0.1:7000")
	if got := listenAddr(); got != "127.0.0.1:7000" {
		t.Errorf("listenAddr() = %q, want 127.0.0.1:7000", got)
	}
}

// The healthcheck asks at the address LISTEN_ADDR names, so /healthz answers there without
// an entry in ALLOWED_HOSTS. Nothing else does, and no other host gets the verdict.
func TestHostGate_letsTheHealthcheckInAtItsOwnAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		listen, url string
		want        int
	}{
		"the healthcheck":                {"192.0.2.5:9848", "http://192.0.2.5:9848" + healthPath, http.StatusOK},
		"over IPv6":                      {"[2001:db8::5]:9848", "http://[2001:db8::5]:9848" + healthPath, http.StatusOK},
		"by the name it is bound to":     {"box.example:9848", "http://box.example:9848" + healthPath, http.StatusOK},
		"the page at that address":       {"192.0.2.5:9848", "http://192.0.2.5:9848/", http.StatusForbidden},
		"the tabs at that address":       {"192.0.2.5:9848", "http://192.0.2.5:9848/api/sessions", http.StatusForbidden},
		"another host":                   {"192.0.2.5:9848", "http://attacker.example" + healthPath, http.StatusForbidden},
		"another host at every address":  {":9848", "http://attacker.example" + healthPath, http.StatusForbidden},
		"no list for a bind on them all": {"0.0.0.0:9848", "http://192.0.2.5:9848" + healthPath, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ALLOWED_HOSTS", "webterm.example.com")
			t.Setenv("LISTEN_ADDR", tc.listen)
			mux, _, csp := mustRegisterRoutes(t, newTestDeps(true))
			h := buildHandler(mux, nil, csp, allowedHosts())
			req := httptest.NewRequest(http.MethodGet, tc.url, http.NoBody)
			req.RemoteAddr = "192.0.2.5:54321"
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("GET %s = %d, want %d", tc.url, rec.Code, tc.want)
			}
		})
	}
}
