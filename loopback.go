package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strconv"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

const ownLoopback = "127.0.0.1"

// serveToolCommands also serves loopbackRoutes on 127.0.0.1 when ln is bound to another
// single address, which LoopbackOnly answers to nobody. Nothing else is served there: a
// program that hands connections on to 127.0.0.1 would open the terminal to whom the
// operator left out by naming that address. It ends with ctx.
func serveToolCommands(ctx context.Context, ln net.Listener, srv *http.Server) {
	bound, ok := ln.Addr().(*net.TCPAddr)
	if !ok || bound.IP.IsUnspecified() || bound.IP.Equal(net.ParseIP(ownLoopback)) {
		return
	}
	addr := net.JoinHostPort(ownLoopback, strconv.Itoa(bound.Port))
	local, err := httpserver.Listen(ctx, httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: addr})
	if err != nil {
		slog.Warn("tools: another program holds the port of LISTEN_ADDR on 127.0.0.1, so the commands for tools reach that program instead",
			"error", err, "hint", "name another port in LISTEN_ADDR")
		return
	}
	whole := srv.Handler
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := loopbackSurface(r.URL.Path); !ok {
			errorResponder(w, r, http.StatusNotFound, httpwire.CodeNotFound, "only the commands for tools are answered at this address")
			return
		}
		whole.ServeHTTP(w, r)
	})
	go func() {
		if err := httpserver.Run(ctx, srv, local); err != nil {
			slog.Warn("tools: the listener for the commands inside the container ended", "error", err)
		}
	}()
}
