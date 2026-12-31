package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

const (
	// tabsLockWait is for the server before this one, which may still be ending.
	tabsLockWait = 10 * time.Second
	// maxTabsFiles is how many servers on one folder keep their tabs.
	maxTabsFiles = 20
)

// tabsFile names the nth list of a folder: tabs.json, tabs-2.json and on.
func tabsFile(n int) string {
	if n == 1 {
		return tabsFileName
	}
	return fmt.Sprintf("tabs-%d.json", n)
}

// holdTabs answers the file of dir that this server alone keeps its tabs in, for as long as
// the lease is held. Two servers on one file would lose each other's tabs, so the second one
// takes the next file. Which workspace a file was used for last stands beside it, and a server
// begins with that one: in whichever order they start, each finds its own tabs. Without
// one it takes the first that is free, so a server alone always has tabs.json. The name is ""
// when there is no folder, or no file left. A disk that knows no locks gives tabs.json
// to everybody, with a warning and no lease.
func holdTabs(ctx context.Context, dir, workspace string, wait time.Duration) (name string, lease *filesafe.Lease) {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", nil
	}
	mark := func(name string) string { return filepath.Join(dir, name+".workspace") }
	order := make([]string, 0, maxTabsFiles)
	for n := 1; n <= maxTabsFiles; n++ {
		order = append(order, tabsFile(n))
	}
	if i := slices.IndexFunc(order, func(name string) bool {
		was, err := os.ReadFile(mark(name))
		return err == nil && string(was) == workspace
	}); i > 0 {
		order = slices.Concat(order[i:i+1], order[:i], order[i+1:])
	}
	patient, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	lease, err := filesafe.AcquireLease(patient, filepath.Join(dir, order[0]+".lock"))
	for ; errors.Is(err, filesafe.ErrLeaseHeld) && len(order) > 1; order = order[1:] {
		lease, err = filesafe.TryLease(filepath.Join(dir, order[1]+".lock"))
	}
	name = order[0]
	switch {
	case errors.Is(err, filesafe.ErrLeaseHeld):
		slog.Warn("too many servers run on this folder, so this one does not keep its tabs", "dir", dir)
		return "", nil
	case err != nil:
		slog.Warn("the file with the tabs cannot be locked, so a second server on this folder would write over it", "file", name, "error", err)
		return name, nil
	case name != tabsFileName:
		slog.Info("another server uses this folder too, so this one keeps its tabs in a file of its own", "file", name)
	}
	if _, err := filesafe.WriteFile(ctx, mark(name), []byte(workspace)); err != nil {
		slog.Warn("it cannot be noted whose tabs these are, so two servers on this folder may find each other's after a restart", "file", name, "error", err)
	}
	return name, lease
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
