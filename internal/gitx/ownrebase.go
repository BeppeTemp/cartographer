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

// rebaseFlag is the flag the server's rebase starts with, and the rest of the
// proof of ownership: git writes it into the state folder as the file
// rebaseFlagFile, holding exactly this text, and a rebase started without the
// flag has no such file. An operator who starts the same rebase by hand meets
// the marker's two commits but not the flag, so their rebase is never undone
// (D100047, D-new-own-rebase-flag).
const rebaseFlag = "--no-rerere-autoupdate"

// rebaseFlagFile is the file in the rebase state folder where git writes
// rebaseFlag when the rebase was started with it.
const rebaseFlagFile = "allow_rerere_autoupdate"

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

// ownRebaseOpen reports whether the rebase open in dir is the server's: it
// starts from the commit from, goes onto the commit onto, and the state folder
// records the flag the server's rebase starts with (rebaseFlag). An operator's
// rebase between the same two commits, started by hand, has no such file and is
// never undone; an autostash-only state never is either.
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
	return read("orig-head") == from && read("onto") == onto && read(rebaseFlagFile) == rebaseFlag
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
		dir, aerr, BoundRemoteLines(out, 3), ShellQuote(dir))
}

// AbortOwnRebase undoes the rebase a server that did not finish left open in
// dir, proven its own by the marker and the flag git records: for the start-up,
// under the KB's exclusive lock. No marker, other commits, a rebase started
// without the flag or only an autostash: nothing is touched.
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
