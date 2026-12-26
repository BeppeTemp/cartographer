package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// noOrphanRefusal is what a caller with scaffoldOptions.noOrphan gets for a
// repository with history and a wanted branch.
const noOrphanRefusal = "the remote has commits that are not a KB: the registry does not create KBs on a branch of a repository with history"

// nothingKeptLine replaces the guidance on the kept folder for a caller with
// scaffoldOptions.nothingKept.
const nothingKeptLine = "nothing was kept: the next attempt makes it again"

// nothingKeptPublishedLine is nothingKeptLine once the default branch is on the
// remote: the scaffold is not made again.
const nothingKeptPublishedLine = "nothing was kept: the default branch %s is on the remote, and the next attempt clones it"

// scaffoldOptions is what scaffoldKBOnRemote takes from its caller.
type scaffoldOptions struct {
	// The KB is made at <dataDir>/<name>, which must not exist: a failure that
	// precedes the first push removes it.
	dataDir, name string
	// remote becomes origin; "" makes a local-only KB.
	remote string
	// readme is the --readme choice (replaceForgeReadme).
	readme string
	// branch is the branch the KB is wanted on, "" for the remote's default.
	branch string
	// noOrphan refuses the D1412 orphan branch, which writes the server config.
	noOrphan bool
	// nothingKept is a caller that removes the folder when a push fails: no
	// hint names it or a command to run in it.
	nothingKept bool
	// configFlag names the server config the orphan mode writes.
	configFlag string
	// env is the git environment of the network operations.
	env []string
	// author is asked once path is a repository: git resolves an identity only
	// inside one. fallback reports that git had none of the operator's.
	author func(path string) (name, email string, fallback bool)
	// w receives every diagnostic.
	w io.Writer
}

// scaffoldResult describes the KB scaffoldKBOnRemote made.
type scaffoldResult struct {
	path string
	// originBranch is the branch the first push landed on.
	originBranch string
	// branch is the KB's own `branch` setting, "" when it needs none.
	branch string
	// adopted, replacedReadme, orphan and configPath are originResult's.
	adopted        []string
	replacedReadme bool
	orphan         bool
	configPath     string
}

// scaffoldKBOnRemote creates the KB of `kb create` and pushes it to its remote.
// On failure it has already written the diagnostics and hints to opts.w, and
// either removed the folder (nothing was pushed) or kept the complete scaffold
// (the push failed, D156). With opts.nothingKept the folder is the caller's to
// remove.
func scaffoldKBOnRemote(opts scaffoldOptions) (scaffoldResult, error) {
	w, remote := opts.w, opts.remote
	path := filepath.Join(opts.dataDir, opts.name)
	res := scaffoldResult{path: path}

	// `branch` counts only in the settings.yaml committed on the remote's
	// default branch (D903), so the scaffold carries it and the default branch
	// is pushed first; the branch itself is created from it afterwards. A branch
	// that is the one the first push lands on needs no key at all.
	branch := opts.branch
	if branch != "" && branch == remoteTargetBranch(remote, opts.env...) {
		branch = ""
	}
	res.branch = branch
	settingsFile := newKBSettingsFile(branch)

	// The author has to be right before the initial commit exists: it is the
	// commit a forge with an author-membership push rule rejects (D156). git
	// resolves an identity only inside an existing repository (a missing
	// directory fails `git -C`, and an includeIf gitdir: matches only there),
	// so the repository is created first (#1464).
	if err := os.MkdirAll(path, 0o755); err != nil {
		fmt.Fprintln(w, "Error:", err)
		return res, err
	}
	if err := gitx.Init(path); err != nil {
		fmt.Fprintln(w, "Error:", err)
		_ = os.RemoveAll(path)
		return res, err
	}
	authorName, authorEmail, fallbackIdentity := opts.author(path)
	if fallbackIdentity && remote != "" {
		writeFallbackIdentityWarning(w, authorName, authorEmail, opts.dataDir)
	}

	// kb.Init creates <path> (and its parents, i.e. dataDir too) itself —
	// no separate MkdirAll(dataDir) needed.
	if _, err := kb.InitWithSettings(path, authorName, authorEmail, settingsFile); err != nil {
		fmt.Fprintln(w, "Error:", err)
		// A failed initial commit stops here, before the push: pushing an
		// unborn branch only yields "src refspec main does not match any",
		// which names neither the commit nor its cause (D265).
		if opts.nothingKept {
			fmt.Fprintln(w, nothingKeptLine)
		} else if _, statErr := os.Stat(path); statErr == nil {
			fmt.Fprintf(w, "Hint: git refused the KB's initial commit; the git message above names why. Fix it, then remove the partial scaffold (%s) and retry.\n", removeDirCommand(runtime.GOOS, path))
		}
		return res, err
	}
	if remote == "" {
		return res, nil
	}

	origin := attachOrigin(path, authorName, authorEmail, fallbackIdentity, opts)
	if origin.err != nil {
		if origin.discard {
			// Nothing was pushed and the next step is a rerun of this
			// command, which an existing directory would block (D710).
			_ = os.RemoveAll(path)
			return res, origin.err
		}
		// The scaffold is complete and valid; only the push failed, so
		// deleting it turns a recoverable state into no KB at all (D156).
		if opts.nothingKept {
			fmt.Fprintln(w, nothingKeptLine)
		} else {
			writeUnpushedScaffoldGuidance(w, runtime.GOOS, path, origin.branch, fallbackIdentity, origin.protected, opts.dataDir)
		}
		return res, scaffoldPushError{err: origin.err}
	}
	res.originBranch, res.adopted, res.replacedReadme = origin.branch, origin.adopted, origin.replacedReadme
	res.orphan, res.configPath = origin.orphan, origin.configPath
	if !res.orphan && branch != "" && branch != res.originBranch {
		if err := pushKBBranch(path, branch, opts.env...); err != nil {
			fmt.Fprintln(w, "Error:", err)
			if opts.nothingKept {
				writeScaffoldRefusalHints(w, gitx.RemoteText(err), remote, authorName, authorEmail, fallbackIdentity, true)
				fmt.Fprintf(w, nothingKeptPublishedLine+"\n", res.originBranch)
				return res, scaffoldPushError{err: err, published: true}
			}
			writeUnpushedScaffoldGuidance(w, runtime.GOOS, path, res.originBranch, fallbackIdentity, refusalNamesProtectedBranch(gitx.RemoteText(err), fallbackIdentity), opts.dataDir)
			if hintable(runtime.GOOS, path, branch) {
				fmt.Fprintf(w, "The default branch %s is on the remote with settings.yaml; then create and push the KB's branch:\n  git -C %s checkout -b %s && git -C %s push -u origin %s\n", res.originBranch, hintQuote(runtime.GOOS, path), hintQuote(runtime.GOOS, branch), hintQuote(runtime.GOOS, path), hintQuote(runtime.GOOS, branch))
			} else {
				fmt.Fprintf(w, "The default branch %s is on the remote with settings.yaml; then create the KB's branch in the KB folder and push it to origin (the path or the branch name holds characters a shell reads, so no command is printed).\n", res.originBranch)
			}
			return res, scaffoldPushError{err: err, published: true}
		}
	}
	return res, nil
}
