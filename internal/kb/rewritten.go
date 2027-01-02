package kb

// Commits removed by a force push are not replayed: what was published is a
// private ref, since the fetch of a rewrite overwrites origin/<branch>.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
)

const publishedRefs = "refs/cartographer/published/"

// RewrittenGitSaid precedes git's words, which name pages, in Error().
const RewrittenGitSaid = "Git said: "

// ErrHistoryRewritten matches every *RewrittenHistoryError.
var ErrHistoryRewritten = errors.New("the remote's history was rewritten")

// RewrittenHistoryError stops the pushes and writes of a KB.
type RewrittenHistoryError struct {
	Root, Branch string
	Record       string // the ref of the last published tip
	// Commits of the clone the remote lacks: published, and never pushed.
	Removed, Waiting int
	// Reason is git's, when it refused to realign the clone.
	Reason string
	// Gone is a published branch the remote no longer has.
	Gone bool
}

func (e *RewrittenHistoryError) Is(target error) bool { return target == ErrHistoryRewritten }

// Error is the text for the server's operator, with the commands.
func (e *RewrittenHistoryError) Error() string {
	root := gitx.ShellQuote(e.Root)
	const noCommand = " No command is printed: the branch name cannot be part of one on this system"
	if e.Gone {
		gone := fmt.Sprintf("%s: branch %q, published before, is no longer on the remote, so nothing is pushed and writes are refused. "+
			"Create it again on the remote", ErrHistoryRewritten, e.Branch)
		if !gitx.Pasteable(e.Branch) {
			return gone + "." + noCommand
		}
		return fmt.Sprintf("%s, or, to publish this clone's copy with its whole history, run `git -C %s push origin %s`",
			gone, root, gitx.ShellQuote(e.Branch))
	}
	head := fmt.Sprintf("%s: %d published commit(s) of branch %q are gone from the remote and %d local commit(s) wait to be pushed; nothing is pushed and writes are refused",
		ErrHistoryRewritten, e.Removed, e.Branch, e.Waiting)
	if e.Reason != "" {
		return fmt.Sprintf("%s. The clone could not be realigned to the remote: commit or undo the edit in %s. %s%s", head, e.Root, RewrittenGitSaid, e.Reason)
	}
	if !gitx.Pasteable(e.Branch) {
		return head + "." + noCommand
	}
	upstream, record := gitx.ShellQuote("origin/"+e.Branch), gitx.ShellQuote(e.Record)
	return fmt.Sprintf("%s. Read what waits, looking for the removed data: `git -C %s log -p %s`. "+
		"Then keep it: `git -C %s rebase --onto %s %s`. Or drop it: `git -C %s reset --hard %s`",
		head, root, gitx.ShellQuote(e.Record+"..HEAD"), root, upstream, record, root, upstream)
}

// NeutralText is Error() without command or path, for all but the operator (D1101).
func (e *RewrittenHistoryError) NeutralText() string {
	return ErrHistoryRewritten.Error() + ": writes are refused until the server's operator decides what to do; reads still work"
}

// publication is the record of one branch on the remote origin names now.
type publication struct {
	k *KB
	// prefix: of this remote's records.
	branch, ref, tracked, prefix string
}

// publication reads origin once. The key hashes the normalised address.
func (k *KB) publication(branch string) publication {
	address, _ := gitx.RemoteURL(k.Root, "origin") // "" on error
	if n, nerr := repoindex.NormalizeRemote(gitx.RedactRemoteURL(address)); nerr == nil {
		address = string(n)
	}
	sum := sha256.Sum256([]byte(address))
	prefix := publishedRefs + hex.EncodeToString(sum[:])[:12] + "/"
	return publication{k: k, branch: branch, prefix: prefix, ref: prefix + branch, tracked: "refs/remotes/origin/" + branch}
}

func (p publication) read() (map[string]string, error) {
	return gitx.RefTips(p.k.Root, publishedRefs, p.tracked)
}

// others lists former remotes' records: the tracking ref may still be theirs.
func (p publication) others(tips map[string]string) []string {
	var names []string
	for name := range tips {
		if strings.HasPrefix(name, publishedRefs) && !strings.HasPrefix(name, p.prefix) {
			names = append(names, name)
		}
	}
	return names
}

// warn logs a failure to keep the record: it stops nothing.
func (p publication) warn(err error) {
	if err != nil {
		log.Printf("KB %s: record the published tip: %v", filepath.Base(p.k.Root), err)
	}
}

// set moves the record to rev and drops the others, which keep commits on disk.
func (p publication) set(tips map[string]string, rev string) {
	if err := gitx.UpdateRef(p.k.Root, p.ref, rev); err != nil {
		p.warn(err)
		return
	}
	for _, name := range p.others(tips) {
		p.warn(gitx.UpdateRef(p.k.Root, "-d", name))
	}
}

// beforeFetch records the tracking ref before a fetch overwrites it. Every new
// caller of gitx.Fetch on a KB clone calls it first.
func (p publication) beforeFetch() {
	tips, err := p.read()
	if err != nil {
		p.warn(err)
		return
	}
	tip, rec := tips[p.tracked], tips[p.ref]
	switch {
	case tip == "" || tip == rec:
	case rec == "":
		if len(p.others(tips)) == 0 {
			p.set(tips, tip)
		}
	default:
		if ok, err := gitx.IsAncestor(p.k.Root, rec, tip); err == nil && ok {
			p.set(tips, tip)
		}
	}
}

func (p publication) pushed() {
	tips, err := p.read()
	head, herr := gitx.HeadSHA(p.k.Root)
	if err = errors.Join(err, herr); err != nil {
		p.warn(err)
	} else if head != tips[p.ref] {
		p.set(tips, head)
	}
}

func (p publication) published() (bool, error) {
	tips, err := p.read()
	return tips[p.ref] != "", err
}

// gone is the stop for a published canonical branch ls-remote no longer lists
// (a fetch does not prune: the tracking ref proves nothing).
func (p publication) gone(refs gitx.RemoteRefs, canonical string) error {
	if canonical != "" && canonical != p.branch || refs.HasBranch(p.branch) {
		return nil
	}
	published, err := p.published()
	if err != nil || !published {
		return err
	}
	return &RewrittenHistoryError{Root: p.k.Root, Branch: p.branch, Record: p.ref, Gone: true}
}

// push names the expected tip when published and a fast-forward of it.
func (p publication) push() error {
	k := p.k
	if tips, err := p.read(); err == nil && tips[p.ref] != "" && tips[p.tracked] != "" {
		// TRAP: this check is what makes PushExpecting unable to overwrite.
		if ok, aerr := gitx.IsAncestor(k.Root, tips[p.tracked], "HEAD"); aerr == nil && ok {
			return gitx.PushExpecting(k.Root, "origin", p.branch, tips[p.tracked], k.gitEnv()...)
		}
	}
	return gitx.Push(k.Root, "origin", p.branch, k.gitEnv()...)
}

// compare judges the local refs; fetched: tip, the tracking ref, is fresh. Unless
// readOnly the record follows an ordinary tip. stop: HEAD holds removed commits.
func (p publication) compare(fetched, readOnly bool) (tips map[string]string, tip string, stop *RewrittenHistoryError, err error) {
	if tips, err = p.read(); err != nil {
		return
	}
	tip, rec := tips[p.tracked], tips[p.ref]
	follow := func() {
		if !readOnly {
			p.set(tips, tip)
		}
	}
	switch {
	case tip == "" || tip == rec:
		return
	case rec == "":
		if fetched || len(p.others(tips)) == 0 {
			follow()
		}
		return
	}
	ancestor, err := gitx.IsAncestor(p.k.Root, rec, tip)
	if err != nil {
		return
	}
	if ancestor {
		follow()
		return
	}
	total, err := gitx.CountCommits(p.k.Root, "HEAD", "^"+tip)
	waiting, werr := gitx.CountCommits(p.k.Root, "HEAD", "^"+tip, "^"+rec)
	if err = errors.Join(err, werr); err != nil {
		return
	}
	if total == waiting {
		follow() // nothing removed is in HEAD: nothing can come back
		return
	}
	stop = &RewrittenHistoryError{Root: p.k.Root, Branch: p.branch, Record: p.ref, Removed: total - waiting, Waiting: waiting}
	return
}

// judge realigns the clone, or returns the stop when commits wait. An error of
// git is never read as "ordinary". Callers hold the git lock.
//
// TRAP: it must run before anything that gives commits new ids
// (realignCommitters, a rebase): a published commit would no longer be found.
func (p publication) judge(fetched bool) error {
	tips, tip, stop, err := p.compare(fetched, false)
	if err != nil {
		return fmt.Errorf("compare with the published history: %w", err)
	}
	if stop == nil {
		return nil
	}
	if stop.Waiting > 0 {
		return stop
	}
	k := p.k
	before, err := gitx.HeadSHA(k.Root)
	if err != nil {
		return err
	}
	if err := gitx.ResetKeep(k.Root, tip, k.GitCommandEnv()...); err != nil {
		stop.Reason = err.Error()
		return stop
	}
	p.set(tips, tip)
	log.Printf("KB %s: branch %s: the remote's history was rewritten, %d published commit(s) are gone; realigned %.7s -> %.7s",
		filepath.Base(k.Root), p.branch, stop.Removed, before, tip)
	k.afterPull(before)
	return nil
}

// offline is the stop that still holds after a failed fetch. A gone branch shows
// on no local ref, so the last stop answers for it. It moves nothing.
func (p publication) offline() error {
	last := p.k.stopped.Load()
	if last != nil && last.Gone {
		return last
	}
	_, _, stop, err := p.compare(false, true)
	switch {
	case err != nil:
		return fmt.Errorf("compare with the published history: %w", err)
	case stop == nil:
		return nil
	case last != nil:
		return last // it has git's reason
	}
	return stop
}

// judgeOut is judge for SyncOut, which records every failure as its status.
func (k *KB) judgeOut(p publication, fetched bool, attempts int) error {
	err := p.judge(fetched)
	if err != nil && !k.stopRewritten(err, attempts) {
		k.setGitStatus("failed", err, attempts)
	}
	return err
}

// stopRewritten records err as the sync status when it is a stop.
func (k *KB) stopRewritten(err error, attempts int) bool {
	var stop *RewrittenHistoryError
	if !errors.As(err, &stop) {
		return false
	}
	k.stopped.Store(stop)
	k.setGitStatus("degraded", err, attempts)
	return true
}

// CheckRewritten, after RecordPublished and a fetch (`kb reauthor`), returns the
// *RewrittenHistoryError of removed commits or a gone branch. It moves nothing.
func (k *KB) CheckRewritten() error {
	branch, _ := gitx.Branch(k.Root)
	p := k.publication(branch)
	if published, err := p.published(); err != nil || !published {
		return err
	}
	refs, err := gitx.LsRemote(k.Root, "origin", k.gitEnv()...)
	if err != nil {
		return err
	}
	if err := p.gone(refs, ""); err != nil {
		return err
	}
	_, _, stop, err := p.compare(true, true)
	if err != nil || stop == nil {
		return err
	}
	return stop
}

// RecordPublished is beforeFetch for a caller with a fetch of its own.
func (k *KB) RecordPublished() {
	branch, _ := gitx.Branch(k.Root)
	k.publication(branch).beforeFetch()
}
