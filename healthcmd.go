package main

import (
	"io"
	"log"
	"time"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/health/v2/probe"
	"github.com/cplieger/go/httpserver/v3"
)

// healthProbeTimeout stays under the image's HEALTHCHECK --timeout=5s, so a hung
// endpoint fails with a written reason instead of being killed.
const healthProbeTimeout = 4 * time.Second

// listenAddr is the server's bind address, which the health command also probes.
func listenAddr() string {
	return httpserver.ListenAddr(envx.String(envx.K("LISTEN_ADDR")), ":9848")
}

// healthCommand is the image's healthcheck: it asks /healthz on the address
// listenAddr binds and returns the exit code, writing each failure to w.
func healthCommand(w io.Writer, addr string) int {
	return probe.CheckSetting(w, healthProbeTimeout, "LISTEN_ADDR", probeAddr(addr), healthPath)
}

// healthMain is the `health` verb. net/http logs peer bytes through the default
// logger, and Docker collects this stderr (probe's package doc), so the default
// logger is diverted before the probe runs.
func healthMain(stderr io.Writer) int {
	log.SetOutput(io.Discard)
	return healthCommand(stderr, listenAddr())
}
