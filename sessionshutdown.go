package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// sessionShutdowner is what the session teardown needs from the session manager.
type sessionShutdowner interface {
	Shutdown(context.Context) error
}

var _ sessionShutdowner = (*terminal.SessionManager)(nil)

// newSessionShutdown returns the engine's blocking teardown, on whatever budget the caller
// hands it. It cancels the base context first on every path, including httpserver.Run's error
// path, which skips the pre-drain hook. The manager makes the last save of tabs.json itself.
//
// An expiry means a session's teardown did not finish inside the grace, which is otherwise
// silent, and this is the one place a stranded session tree is reported at shutdown.
func newSessionShutdown(cancel context.CancelFunc, mgr sessionShutdowner) func(context.Context) {
	return func(ctx context.Context) {
		cancel()
		err := mgr.Shutdown(ctx)
		if errors.Is(err, terminal.ErrSaveUnfinished) {
			slog.Warn("tabs.json: the last save did not finish within the shutdown grace; the next start restores the tabs as last saved",
				"grace", shutdownGrace, "error", err)
			return
		}
		if err != nil {
			slog.Warn("session teardown did not finish within the shutdown grace",
				"grace", shutdownGrace, "error", err)
		}
	}
}
