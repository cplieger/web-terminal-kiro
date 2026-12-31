package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// tabsLockWait is for the server before this one, which may still be ending.
const tabsLockWait = 10 * time.Second

// holdTabs answers the file of dir that this server alone keeps its tabs in, for as long as
// the lease lives: tabs.json, or tabs-2.json and on while other servers run on the folder.
// Two on one file would lose each other's tabs. A server alone always gets tabs.json. Which
// of two gets it follows from their start alone: a mark of whose it was would have to tell
// one workspace from another across restarts, and no name that a container sees does. The
// name is "" where there is no folder. A disk that knows no locks gives tabs.json all the
// same, with a warning.
func holdTabs(ctx context.Context, dir string, wait time.Duration) (name string, lease *filesafe.Lease) {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", nil
	}
	name = tabsFileName
	patient, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	lease, err := filesafe.AcquireLease(patient, filepath.Join(dir, name+".lock"))
	for n := 2; errors.Is(err, filesafe.ErrLeaseHeld); n++ {
		name = fmt.Sprintf("tabs-%d.json", n)
		lease, err = filesafe.TryLease(filepath.Join(dir, name+".lock"))
	}
	if err != nil {
		slog.Warn("the file with the tabs cannot be locked, so a second server on this folder would write over it", "file", name, "error", err)
		return name, nil
	}
	if name != tabsFileName {
		slog.Warn("tabs.json is in use by another server on this folder, so this one keeps its tabs in a file of its own", "file", name)
	}
	return name, lease
}
