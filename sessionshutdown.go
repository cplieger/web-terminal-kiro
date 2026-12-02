package main

import (
	"context"
	"log/slog"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// sessionShutdowner is what the session teardown needs from the session manager.
type sessionShutdowner interface {
	ShutdownCapture(context.Context, func(terminal.SessionInfo) string) (terminal.SessionSet, error)
}

var _ sessionShutdowner = (*terminal.SessionManager)(nil)

// newSessionShutdown returns the engine's blocking teardown, on whatever budget the caller
// hands it. It cancels the base context first on every path, including httpserver.Run's error
// path, which skips the pre-drain hook, so no poller save starts after it. It then saves the
// set mgr.ShutdownCapture ended (tabStore.flush): only that capture holds every report a
// PTY read had taken before the close.
//
// An expiry means a session's teardown did not finish inside the grace, which is otherwise
// silent, and this is the one place a stranded session tree is reported at shutdown.
func newSessionShutdown(cancel context.CancelFunc, store *tabStore, mgr sessionShutdowner) func(context.Context) {
	return func(ctx context.Context) {
		cancel()
		set, err := mgr.ShutdownCapture(ctx, nil)
		// The set is final before the teardown wait, so an overrun must not cost the save.
		store.flush(context.WithoutCancel(ctx), &set)
		if err != nil {
			slog.Warn("session teardown did not finish within the shutdown grace",
				"grace", shutdownGrace, "error", err)
		}
	}
}
