package gitx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// rebaseMarker is the file in the git dir that says which rebase the server
// started: the commit it starts from and the one it goes onto, one per line.
// Those two commits are the proof of ownership: a pid or a time proves nothing
// after a restart. A rebase that does not match them is never touched (D155).
const rebaseMarker = "cartographer-rebase"

// rebaseProgressRe is git's progress line, which would crowd its own error out of
// a bounded message.
var rebaseProgressRe = regexp.MustCompile(`Rebasing \(\d+/\d+\)[\r\n]*`)

// writeRebaseMarker is best effort: the running server holds the two commits in
// memory, only the next start needs the file.
func writeRebaseMarker(dir, from, onto string) {
	if err := os.WriteFile(gitStatePath(dir, rebaseMarker), []byte(from+"\n"+onto+"\n"), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: %s: the rebase marker could not be written: %v\n", dir, err)
	}
}

// removeRebaseMarker drops the marker once no rebase state is left.
func removeRebaseMarker(dir string) {
	if _, open := RebaseInProgress(dir); open {
		return
	}
	if err := os.Remove(gitStatePath(dir, rebaseMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "cartographer: %s: the rebase marker could not be removed: %v\n", dir, err)
	}
}

// ownRebaseOpen reports whether the rebase open in dir starts from the commit
// from and goes onto the commit onto. An autostash-only state never does.
func ownRebaseOpen(dir, from, onto string) bool {
	if kind, open := RebaseInProgress(dir); !open || kind != RebaseStateNormal || from == "" || onto == "" {
		return false
	}
	state := RebaseStateDir(dir)
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(state, name))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	return read("orig-head") == from && read("onto") == onto
}

// abortOwnRebase undoes the open rebase when it is the one from `from` onto
// `onto`, however git failed: git's text must never decide whether to undo, or a
// failure it words differently leaves the clone detached. Only `rebase --abort`
// undoes it, so an autostash is never lost. When the abort fails the state stays
// and the error names the command.
func abortOwnRebase(dir, from, onto string, env []string) (aborted bool, err error) {
	if !ownRebaseOpen(dir, from, onto) {
		return false, nil
	}
	out, aerr := runGitEnv(dir, env, "rebase", "--abort")
	if _, open := RebaseInProgress(dir); !open {
		return true, nil
	}
	return false, fmt.Errorf("a rebase is also left in progress in %s and could not be aborted (%v: %s): once the cause is gone, run `git -C %s rebase --abort`",
		dir, aerr, BoundRemoteLines(out, 3), shellQuote(dir))
}

// AbortOwnRebase undoes the rebase a server that did not finish left open in
// dir, proven its own by the marker: for the start-up, under the KB's exclusive
// lock. No marker, other commits or only an autostash: nothing is touched.
func AbortOwnRebase(dir string) (aborted bool, err error) {
	defer removeRebaseMarker(dir)
	b, err := os.ReadFile(gitStatePath(dir, rebaseMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the rebase marker: %w", err)
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return false, nil
	}
	return abortOwnRebase(dir, f[0], f[1], nil)
}
