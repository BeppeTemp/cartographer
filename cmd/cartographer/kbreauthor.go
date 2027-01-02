package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// reauthorLockTimeout bounds the wait for the KB's advisory lock: an operator
// command that finds the server in the middle of a git section tries again
// shortly, it does not queue behind a long one.
var reauthorLockTimeout = 15 * time.Second

type reauthorCommit struct {
	SHA       string `json:"sha"`
	Author    string `json:"author"`
	Committer string `json:"committer"`
	Subject   string `json:"subject"`
	Rewrite   bool   `json:"rewrite"`
}

type reauthorReport struct {
	KB       string `json:"kb"`
	Branch   string `json:"branch"`
	Upstream string `json:"upstream"`
	// NoUpstream is set when the branch was never pushed: Upstream is empty and
	// every local commit is listed, from the root; --apply pushes it as a first push.
	NoUpstream bool   `json:"no_upstream,omitempty"`
	Identity   string `json:"identity"`
	// IdentityMissing is set on a preview run with no identity to re-author as:
	// the key to set before --apply can rewrite anything.
	IdentityMissing string           `json:"identity_missing,omitempty"`
	Commits         []reauthorCommit `json:"commits"`
	// Behind is how many commits the upstream has that the clone lacks: --apply
	// rebases the commits ahead onto them before it re-authors (#2841).
	Behind int `json:"behind"`
	// Rebased is how many upstream commits --apply rebased the commits ahead
	// onto (Behind is then 0).
	Rebased int  `json:"rebased,omitempty"`
	Applied bool `json:"apply"`
	// Rewritten is how many commits --apply replaced; Pushed says whether the
	// push that followed succeeded, and Error is why not (both explicit, so
	// stdout alone tells a rewrite that worked from a push that did not).
	Rewritten int    `json:"rewritten"`
	Pushed    bool   `json:"pushed"`
	Error     string `json:"error,omitempty"`
}

// cmdKBReauthor implements `cartographer kb reauthor <kb> [--apply] [--json]
// [--data <dir>] [--config <path>] [--local]` (D1063): it re-authors, under the
// identity the server file configures for the KB, the commits that exist only
// in the local clone, then pushes. Like kb unmount it is offline and local
// (D177): it needs this machine's server config, the clone and operator
// authority, none of which an MCP token has. Exit codes: 0 done or nothing to
// do, 2 refusal or error.
func cmdKBReauthor(args []string) int {
	var name string
	fs := flag.NewFlagSet("kb reauthor", flag.ExitOnError)
	dataFlag := fs.String("data", "", "KB data directory (default: the server config's data:, or "+defaultDataDir()+")")
	configFlag := fs.String("config", "", "Server config YAML (default: the standard path)")
	localFlag := fs.Bool("local", false, "Act on the local data dir even though the client points at a remote server")
	applyFlag := fs.Bool("apply", false, "Rewrite the commits and push (default: preview only)")
	jsonFlag := fs.Bool("json", false, "Print the report as JSON")
	if code := bindPositionals("kb reauthor", parseFlagsAnywhere(fs, args), &name); code != 0 {
		return code
	}
	if name == "" {
		fmt.Fprintln(os.Stderr, "Usage: cartographer kb reauthor <kb> [--apply] [--json] [--data <dir>] [--config <path>]")
		return 2
	}
	if code := checkLocalTarget("kb reauthor", *dataFlag, *localFlag, name); code != 0 {
		return code
	}
	dataDir := *dataFlag
	if dataDir == "" {
		dataDir = resolveServerDataDir(*configFlag)
	}
	return runKBReauthor(name, dataDir, *configFlag, *applyFlag, *jsonFlag, os.Stdout, os.Stderr)
}

func runKBReauthor(name, dataDir, configPath string, apply, asJSON bool, out, errOut io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(errOut, "Error: "+format+"\n", a...)
		return 2
	}
	if err := validateKBName(name); err != nil {
		return fail("%v", err)
	}
	// An unknown name is the wording of kb secrets init and kb unmount (#2846),
	// before the config is read: the identity refusal must not hide it.
	if !isLocalKB(dataDir, name) {
		return fail("%v", noLocalKBError(name, dataDir))
	}
	cfg, err := loadReauthorConfig(configPath)
	if err != nil {
		return fail("%v", err)
	}
	idName, idEmail, ok := cfg.IdentityFor(name)
	if !ok && apply {
		return fail("no git identity is configured for %q: set `git.identities.default` (or a `git.identities` entry per KB) in the server file, "+
			"then run this again. Re-authoring with the fallback identity would reproduce the problem", name)
	}
	root := filepath.Join(dataDir, name)
	k, err := kb.Open(root)
	if err != nil {
		return fail("%s is not an OKF KB: %v", root, err)
	}
	k.GitEnv = gitEnvForKB(name, cfg.CredentialsPath())
	if ok {
		k.SetDefaultIdentity(idName, idEmail)
	}

	release, err := k.AcquireProcessLock(reauthorLockTimeout, "cartographer kb reauthor")
	if err != nil {
		return fail("%v", err)
	}
	defer release()

	rep, code := planKBReauthor(k, name, idName, idEmail, errOut)
	if code != 0 {
		return code
	}
	rep.Applied = apply
	if !ok {
		rep.IdentityMissing = reauthorIdentityHint
	}
	rewrites := 0
	for _, c := range rep.Commits {
		if c.Rewrite {
			rewrites++
		}
	}

	if apply && len(rep.Commits) > 0 {
		if rep.Behind > 0 {
			// Only behind: the commits ahead are linear and unpublished (the plan
			// proved it), so the rebase the next sync would do is done here, under
			// the same lock; the rewrite below then moves the branch by
			// compare-and-swap as before. A conflict aborts the rebase and
			// changes nothing. The rebase commits as the configured identity (a
			// rebase needs a committer, and a machine without one is this
			// command's case). It does not share the server's reserved-file
			// auto-resolution (internal/kb pullRebase): that one settles a conflict
			// with a merge commit, and a range holding a merge cannot be
			// re-authored, so a conflict in a reserved file is refused too.
			if err := gitx.RebaseOntoAutostash(root, "origin", rep.Branch, k.GitCommandEnv()...); err != nil {
				if errors.Is(err, gitx.ErrRebaseConflict) {
					files := ""
					var rce *gitx.RebaseConflictError
					if errors.As(err, &rce) && len(rce.Files) > 0 {
						files = " (" + strings.Join(rce.Files, ", ") + ")"
					}
					return fail("refusing to re-author %q: a conflict%s with the %d commit(s) %s gained stops the rebase of its %s ahead; nothing was changed. "+
						"Run any write through the server (or restart the service) so its sync records the conflict, settle it with the conflicts_list and git_conflict_resolve tools, "+
						"then run `cartographer kb reauthor %s --apply` again", name, files, rep.Behind, rep.Upstream, plural(len(rep.Commits), "commit"), name)
				}
				return fail("refusing to re-author %q: the commits ahead could not be rebased onto %s (%v); nothing was changed. Run `cartographer kb reauthor %s --apply` again once that is fixed", name, rep.Upstream, err, name)
			}
			rep.Rebased, rep.Behind = rep.Behind, 0
			fmt.Fprintf(errOut, "rebased %s onto %s (%d commit(s) behind) before re-authoring\n", plural(len(rep.Commits), "commit"), rep.Upstream, rep.Rebased)
		}
		if rewrites > 0 {
			done, err := gitx.ReauthorCommits(root, rep.Upstream, idName, idEmail, k.GitEnv...)
			if err != nil {
				return fail("the rewrite changed nothing: %v", err)
			}
			rep.Rewritten = len(done)
			fmt.Fprintf(errOut, "re-authored %d commit(s) as %s (recorded in the branch reflog)\n", len(done), rep.Identity)
		}
		if rep.Behind > 0 || rewrites > 0 {
			// The report describes what is pushed: the commits as they are now
			// (new SHAs, the ones the rebase dropped as already upstream gone),
			// read before the push empties the range.
			if cs, err := reauthorCommitsOf(root, rep.Upstream, idName, idEmail); err == nil {
				// Rewrite says what the run did: a commit now carrying the
				// identity was rewritten when its subject was marked before.
				marked := map[string]int{}
				for _, c := range rep.Commits {
					if c.Rewrite {
						marked[c.Subject]++
					}
				}
				for i := range cs {
					if marked[cs[i].Subject] > 0 {
						marked[cs[i].Subject]--
						cs[i].Rewrite = true
					}
				}
				rep.Commits = cs
			}
		}
		// Commits that already carry the identity are pushed too: the push
		// may be what still fails, and the next write would not retry it
		// before this command's answer is read.
		if err := k.SyncOut(); err != nil {
			rep.Error = err.Error()
			printReauthorReport(out, rep, asJSON)
			if rewrites > 0 {
				return fail("the commits were re-authored but the push failed: %v", err)
			}
			return fail("the push failed: %v", err)
		}
		rep.Pushed = true
	}
	printReauthorReport(out, rep, asJSON)
	if asJSON {
		return 0
	}
	switch {
	case len(rep.Commits) == 0:
		fmt.Fprintln(out, "nothing to re-author: no commit is ahead of the upstream")
	case !ok:
		fmt.Fprintf(out, "%s would be re-authored once an identity is set: %s\n", plural(len(rep.Commits), "commit"), reauthorIdentityHint)
	case !apply && rewrites == 0:
		fmt.Fprintf(out, "%s ahead already carry the configured identity: --apply will push them without rewriting anything\n", plural(len(rep.Commits), "commit"))
	case !apply:
		fmt.Fprintf(out, "%d commit(s) would be re-authored: run again with --apply to rewrite them and push\n", rewrites)
	default:
		fmt.Fprintln(out, "pushed. A running service recomputes its sync status at its next sync or write: no restart is needed")
	}
	return 0
}

// loadReauthorConfig reads the server file; a missing one is an empty config,
// which has no identity and so makes the command refuse with the instruction.
func loadReauthorConfig(configPath string) (*config.Config, error) {
	if configPath == "" {
		if resolved, err := service.ConfigPath(); err == nil {
			configPath = resolved
		}
	}
	if configPath == "" {
		return &config.Config{}, nil
	}
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		return &config.Config{}, nil
	} else if err != nil {
		return nil, err
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, fmt.Errorf("server config %s cannot be read: %w", configPath, err)
	}
	return cfg, nil
}

// planKBReauthor proves the commits ahead exist nowhere else and lists them. A
// refusal is printed and returned as exit code 2. It fetches first: the "ahead"
// set is proven against the remote, never against a stale ref.
func planKBReauthor(k *kb.KB, name, idName, idEmail string, errOut io.Writer) (*reauthorReport, int) {
	refuse := func(format string, a ...any) (*reauthorReport, int) {
		fmt.Fprintf(errOut, "Error: refusing to re-author %q: %s\n", name, fmt.Sprintf(format, a...))
		return nil, 2
	}
	root := k.Root
	if !gitx.IsRepo(root) {
		return refuse("%s is not a git repository", root)
	}
	if origin, err := gitx.RemoteURL(root, "origin"); err != nil || strings.TrimSpace(origin) == "" {
		return refuse("the clone has no origin remote")
	}
	if kind, present := gitx.RebaseInProgress(root); present {
		return refuse("a git %s state is in progress in the clone: finish or abort it first", kind)
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "MERGE_HEAD")); err == nil {
		return refuse("a merge is in progress in the clone: finish or abort it first")
	}
	branch, _ := gitx.Branch(root)
	if branch == "" {
		return refuse("HEAD is detached")
	}
	k.RecordPublished()
	if err := gitx.Fetch(root, "origin", k.GitEnv...); err != nil {
		return refuse("git fetch origin failed, so what is only local cannot be proven: %v", err)
	}
	// Removed commits must not get new ids, nor be rebased onto the rewrite.
	if err := k.CheckRewritten(); err != nil {
		var rewritten *kb.RewrittenHistoryError
		if errors.As(err, &rewritten) && !rewritten.Gone && rewritten.Waiting == 0 {
			return refuse("%v, and the clone still has the removed commits: let the server sync first (any read or write), then run this again", kb.ErrHistoryRewritten)
		}
		return refuse("%v", err)
	}
	// A branch never pushed has no upstream: every local commit is unpublished
	// and the range is the whole history, from the root (upstream "").
	upstream, behind := "", 0
	noUpstream := !gitx.RemoteBranchExists(root, "origin", branch)
	if !noUpstream {
		upstream = "origin/" + branch
		var err error
		_, behind, _, err = gitx.AheadBehind(root, "origin", branch)
		if err != nil {
			return refuse("%v", err)
		}
	}
	label := upstream
	if noUpstream {
		label = "origin/" + branch + " (never pushed)"
	}
	// Behind is not a refusal (#2841): the checks below read the range
	// upstream..HEAD, which holds only the commits ahead, and --apply rebases
	// them onto the upstream first.
	if err := gitx.CheckLinear(root, upstream); err != nil {
		if errors.Is(err, gitx.ErrNotLinear) {
			if noUpstream {
				return refuse("the history of %s holds a merge, which cannot be rewritten", branch)
			}
			return refuse("the commits ahead of %s hold a merge or a root commit, which cannot be rewritten", upstream)
		}
		return refuse("%v", err)
	}
	inRange, unpublished, err := gitx.UnpublishedCommitCount(root, upstream)
	if err != nil {
		return refuse("%v", err)
	}
	if inRange != unpublished {
		return refuse("%d of the commits ahead of %s already exist on another remote ref: published history is never rewritten", inRange-unpublished, label)
	}
	commits, err := gitx.LocalCommits(root, upstream)
	if err != nil {
		return refuse("%v", err)
	}
	rep := &reauthorReport{KB: name, Branch: branch, Upstream: upstream, NoUpstream: noUpstream, Behind: behind, Commits: []reauthorCommit{}}
	if idName != "" {
		rep.Identity = idName + " <" + idEmail + ">"
	}
	rep.Commits = reauthorCommitList(commits, idName, idEmail)
	return rep, 0
}

// reauthorCommitsOf lists the commits ahead of upstream as they are now.
func reauthorCommitsOf(root, upstream, idName, idEmail string) ([]reauthorCommit, error) {
	commits, err := gitx.LocalCommits(root, upstream)
	if err != nil {
		return nil, err
	}
	return reauthorCommitList(commits, idName, idEmail), nil
}

func reauthorCommitList(commits []gitx.LocalCommit, idName, idEmail string) []reauthorCommit {
	out := []reauthorCommit{}
	for _, c := range commits {
		out = append(out, reauthorCommit{
			SHA:       shortSHA(c.SHA),
			Author:    c.Author + " <" + c.AuthorEmail + ">",
			Committer: c.Committer + " <" + c.CommitterEmail + ">",
			Subject:   c.Subject,
			Rewrite:   c.Author != idName || c.AuthorEmail != idEmail || c.Committer != idName || c.CommitterEmail != idEmail,
		})
	}
	return out
}

// reauthorIdentityHint is what a preview without an identity says: only the
// rewrite needs one.
const reauthorIdentityHint = "no git identity is configured: set `git.identities.default` (or a `git.identities` entry per KB) in the server file, then run this again with --apply"

func shortSHA(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

func printReauthorReport(w io.Writer, rep *reauthorReport, asJSON bool) {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return
	}
	ident := rep.Identity
	if ident == "" {
		ident = "(none)"
	}
	if rep.NoUpstream {
		fmt.Fprintf(w, "%s: no upstream yet (origin/%s does not exist, the branch was never pushed): %s to re-author from the root and push as a first push, identity %s\n", rep.KB, rep.Branch, plural(len(rep.Commits), "commit"), ident)
	} else {
		fmt.Fprintf(w, "%s: %s ahead of %s, identity %s\n", rep.KB, plural(len(rep.Commits), "commit"), rep.Upstream, ident)
	}
	for _, c := range rep.Commits {
		mark := " "
		if c.Rewrite {
			mark = "*"
		}
		fmt.Fprintf(w, "  %s %s  author %s  committer %s  %s\n", mark, c.SHA, c.Author, c.Committer, c.Subject)
	}
	fmt.Fprintln(w, "(* = the author or the committer changes)")
	if rep.Rebased > 0 {
		fmt.Fprintf(w, "rebased onto %s first (%s of the remote's)\n", rep.Upstream, plural(rep.Rebased, "commit"))
	}
	if rep.Behind > 0 && len(rep.Commits) > 0 {
		fmt.Fprintf(w, "%s behind: --apply rebases the commits ahead onto %s first, and refuses only on a conflict\n", plural(rep.Behind, "commit"), rep.Upstream)
	}
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
