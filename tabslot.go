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

// How long a start waits for the list of tabs that it had last.
const (
	// tabsLockWait is for the server before this one, which may still be ending.
	tabsLockWait = 10 * time.Second
	// tabsDeadWait is for one whose machine is gone: a network disk keeps its lock for up to
	// a minute and a half.
	tabsDeadWait = 2 * time.Minute
)

// markSuffix is the file beside a list that says which workspace it was used for last.
const markSuffix = ".workspace"

// tabsFile names the nth list of a folder: tabs.json, tabs-2.json and on.
func tabsFile(n int) string {
	if n == 1 {
		return tabsFileName
	}
	return fmt.Sprintf("tabs-%d.json", n)
}

// holdTabs answers the file of dir that this server alone keeps its tabs in, for as long as
// the lease lives. Two servers on one file would lose each other's tabs, so the second one
// takes the next file. Beside each stands which workspace it was used for, and a server
// begins with its own, so that each finds its tabs in whichever order they start. One that
// has none yet takes the first that is free, tabs.json before all others, whoever had it:
// it may be alone, with its workspace on another disk now. The name is "" where there is no
// folder. A disk that knows no locks gives the file all the same, with a warning.
func holdTabs(ctx context.Context, dir, workspace string, wait, deadWait time.Duration) (name string, lease *filesafe.Lease) {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", nil
	}
	own, others := tabsMarks(dir, workspace)
	if len(own) == 1 {
		wait = max(wait, deadWait) // nobody else has this workspace, so it is the one before this
	}
	n, lease, err := takeTabs(ctx, dir, own, others, wait)
	name = tabsFile(n)
	if err != nil {
		slog.Warn("the file with the tabs cannot be locked, so a second server on this folder would write over it", "file", name, "error", err)
		return name, nil
	}
	if name != tabsFileName {
		slog.Info("this server keeps its tabs in a file of its own, since another one has run on this folder", "file", name)
	}
	if _, err := filesafe.WriteFile(ctx, filepath.Join(dir, name+markSuffix), []byte(workspace)); err != nil {
		slog.Warn("it cannot be noted whose tabs these are, so two servers on this folder may find each other's after a restart", "file", name, "error", err)
	}
	for _, later := range own {
		if later > n { // what an overlap has left must not hide this list one day
			_ = os.Remove(filepath.Join(dir, tabsFile(later)+markSuffix))
		}
	}
	return name, lease
}

// tabsMarks answers which lists of dir were used for workspace last, and which for others.
func tabsMarks(dir, workspace string) (own, others []int) {
	marks, _ := filepath.Glob(filepath.Join(dir, "tabs*.json"+markSuffix)) // the pattern is right
	for n := 1; len(own)+len(others) < len(marks) && n <= 1000; n++ {
		was, err := os.ReadFile(filepath.Join(dir, tabsFile(n)+markSuffix))
		if err != nil {
			continue
		}
		if string(was) == workspace {
			own = append(own, n)
		} else {
			others = append(others, n)
		}
	}
	return own, others
}

// takeTabs locks the first list that is free: of own, and then of all, but of those that are
// known to be others' only for a server that has none. It waits for the first one it tries.
func takeTabs(ctx context.Context, dir string, own, others []int, wait time.Duration) (n int, lease *filesafe.Lease, err error) {
	take := func(n int) error {
		path := filepath.Join(dir, tabsFile(n)+".lock")
		if wait == 0 {
			lease, err = filesafe.TryLease(path)
			return err
		}
		patient, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		wait = 0
		lease, err = filesafe.AcquireLease(patient, path)
		return err
	}
	for _, n := range own {
		if !errors.Is(take(n), filesafe.ErrLeaseHeld) {
			return n, lease, err
		}
		slog.Warn("a list with tabs of this workspace is still in use, so they are not here", "file", tabsFile(n))
	}
	for n = 1; ; n++ {
		if slices.Contains(own, n) || len(own) > 0 && slices.Contains(others, n) {
			continue
		}
		if !errors.Is(take(n), filesafe.ErrLeaseHeld) {
			return n, lease, err
		}
	}
}

// workspaceName tells the folder that is mounted at dir from every other one, also after a
// restart: by what is mounted there, since each container has it at the same path. A name
// such as /dev/sda1 is left out, because the next start of the machine may give it to
// another disk.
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
			disk := from[1]
			if strings.HasPrefix(disk, "/dev/") {
				disk = ""
			}
			best, at = disk+" "+fields[3]+strings.TrimPrefix(dir, point), len(point)
		}
	}
	sum := sha256.Sum256([]byte(best))
	return hex.EncodeToString(sum[:4])
}
