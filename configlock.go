package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

const (
	// configLockName is the file whose lock says that a server runs on the folder.
	configLockName = "server.lock"
	// configLockWait is for the server before this one, which may still be ending.
	configLockWait = 10 * time.Second
)

// holdConfig makes this process the only server on dir until release. Two would write over
// each other's saved tabs, and install tools and kiro-cli into each other's way. Without
// the folder, or on a disk that knows no locks, it goes on: that is no reason to stay away.
func holdConfig(ctx context.Context, dir string, wait time.Duration) (release func(), err error) {
	nothing := func() {}
	if fi, statErr := os.Stat(dir); statErr != nil || !fi.IsDir() {
		return nothing, nil
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	lease, err := filesafe.AcquireLease(ctx, filepath.Join(dir, configLockName))
	if errors.Is(err, filesafe.ErrLeaseHeld) {
		return nil, atStage(stageConfig, errors.New("another web-terminal-kiro runs on this /config, and two of them lose each other's tabs: stop the other one, or give this one a /config of its own"))
	}
	if err != nil {
		slog.Warn("the config folder cannot be locked, so a second server on it would go unnoticed", "file", configLockName, "error", err)
		return nothing, nil
	}
	return func() { _ = lease.Close() }, nil
}
