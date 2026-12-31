package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// tabsLockWait is for the server before this one, which may still be ending.
const tabsLockWait = 10 * time.Second

// holdTabs answers the file of dir that this server alone keeps its tabs in, until release.
// Two servers on one file would lose each other's tabs. So one that finds another on
// tabs.json takes a file named after its own workspace, and begins with that one from then
// on: in whichever order they start, each finds its own tabs. The answer is "" when there
// is no folder, or no file left. A disk that knows no locks gives tabs.json to everybody,
// with a warning.
func holdTabs(ctx context.Context, dir, workspace string, wait time.Duration) (name string, release func()) {
	nothing := func() {}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", nothing
	}
	own := "tabs-" + workspace + ".json"
	order := []string{tabsFileName, own}
	if _, err := os.Lstat(filepath.Join(dir, own)); err == nil {
		order = []string{own, tabsFileName}
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for i, name := range order {
		lock := filepath.Join(dir, name+".lock")
		take := filesafe.TryLease
		if i == 0 {
			take = func(string) (*filesafe.Lease, error) { return filesafe.AcquireLease(ctx, lock) }
		}
		lease, err := take(lock)
		switch {
		case errors.Is(err, filesafe.ErrLeaseHeld):
			continue
		case err != nil:
			slog.Warn("the file with the tabs cannot be locked, so a second server on this folder would write over it", "file", name, "error", err)
			return name, nothing
		case name == own:
			slog.Info("this server keeps its tabs in a file of its own, since another one has run on this folder", "file", name)
		}
		return name, func() { _ = lease.Close() }
	}
	slog.Warn("two other servers with this workspace run on this folder, so this one does not keep its tabs", "dir", dir)
	return "", nothing
}

// workspaceName tells the folder that is mounted at dir from every other one, also after a
// restart: by what is mounted there, since each container has it at the same path.
func workspaceName(mountinfo, dir string) string {
	best, at := "", -1
	for line := range strings.Lines(mountinfo) {
		mount, source, ok := strings.Cut(line, " - ")
		fields, from := strings.Fields(mount), strings.Fields(source)
		if !ok || len(fields) < 5 || len(from) < 2 {
			continue
		}
		point := strings.TrimSuffix(fields[4], "/")
		if len(point) >= at && strings.HasPrefix(dir+"/", point+"/") { // a later mount covers an earlier one
			best, at = from[1]+" "+fields[3]+strings.TrimPrefix(dir, point), len(point)
		}
	}
	sum := sha256.Sum256([]byte(best))
	return hex.EncodeToString(sum[:4])
}
