package gitx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MaintenanceTimeout bounds one run of Maintain.
var MaintenanceTimeout = 2 * time.Minute

// maintenanceLockStale is the age past which objects/maintenance.lock is a
// leftover of a killed run.
const maintenanceLockStale = 24 * time.Hour

// Maintain runs git's automatic maintenance of the repository at dir and returns
// when it is over; git decides whether anything is due. It writes the object
// store, so the caller holds the KB's git lock: serverConfig stops every other
// git command of the server from starting it. When ctx ends, the whole process
// group is ended and Maintain returns after it: a repack left behind would run
// outside any lock.
func Maintain(ctx context.Context, dir string) error {
	clearStaleMaintenanceLock(dir)
	// gc.autoDetach is for a git that does not know maintenance.autoDetach.
	ctx, cancel := context.WithTimeout(ctx, MaintenanceTimeout)
	defer cancel()
	cmd := netCommand(ctx, gitEnv(nil), "-C", dir,
		"-c", "maintenance.autoDetach=false", "-c", "gc.autoDetach=false",
		"maintenance", "run", "--auto", "--quiet")
	terminateGroupOnCancel(cmd)
	runCount.Add(1)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		killGroupLeftover(cmd)
		err = ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("git maintenance: %w: %s", err, strings.TrimSpace(scrubRepoOutput(dir, string(out))))
	}
	return nil
}

// clearStaleMaintenanceLock removes the lock a killed maintenance left: while it
// exists git skips every later run without a word.
func clearStaleMaintenanceLock(dir string) {
	out, err := runGit(dir, "rev-parse", "--git-path", "objects/maintenance.lock")
	if err != nil {
		return
	}
	path := filepath.FromSlash(strings.TrimSpace(out))
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > maintenanceLockStale {
		_ = os.Remove(path) // best-effort: git skips the run again if it stays
	}
}
