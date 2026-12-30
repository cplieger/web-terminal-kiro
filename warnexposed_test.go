package main

import (
	"log/slog"
	"net"
	"slices"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
)

func TestWarnIfExposed(t *testing.T) {
	const msg = "LISTEN_ADDR is a non-loopback address serving an UNAUTHENTICATED kiro-cli shell; front it with an authenticating reverse proxy"
	cases := []struct {
		name     string
		addr     string
		wantWarn bool
	}{
		{"loopback ipv4", "127.0.0.1:9848", false},
		{"loopback name", "localhost:9848", false},
		{"loopback name mixed case", "Localhost:9848", false},
		{"loopback ipv6", "[::1]:9848", false},
		{"portless loopback ipv4", "127.0.0.1", false},
		{"portless loopback name", "localhost", false},
		{"default empty host", ":9848", true},
		{"wildcard ipv4", "0.0.0.0:9848", true},
		{"wildcard ipv6", "[::]:9848", true},
		{"routable ip", "192.0.2.5:9848", true},
		{"host name", "webterm.example.com:9848", true},
		{"portless routable ip", "192.0.2.5", true},
		// An address that does not parse warns before Listen refuses it.
		{"unparseable credential-shaped value", "s3cr3t-token", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			records := capture.Default(t)

			warnIfExposed(tc.addr)

			got := records.CountLevel(slog.LevelWarn, "")
			if tc.wantWarn {
				if msgs := records.Messages(); got != 1 || len(msgs) != 1 || msgs[0] != msg {
					t.Fatalf("warnIfExposed(%q) log = %q, want the single Warn %q", tc.addr, msgs, msg)
				}
			} else if n := len(records.Records()); n != 0 {
				t.Fatalf("warnIfExposed(%q) log = %q, want nothing", tc.addr, records.Messages())
			}
			for _, part := range addrParts(tc.addr) {
				if logContains(records, part) {
					t.Errorf("warnIfExposed(%q) log carries %q from the LISTEN_ADDR value", tc.addr, part)
				}
			}
		})
	}
}

// addrParts returns the host and the port of addr, or addr whole when it has
// no port, so an absence check catches a message that logs either.
func addrParts(addr string) []string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return []string{addr}
	}
	return slices.DeleteFunc([]string{host, port}, func(s string) bool { return s == "" })
}
