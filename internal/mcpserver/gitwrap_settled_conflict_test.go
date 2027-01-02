package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// read returns a page of the clone's working tree.
func (d divergedPages) read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(d.k.Root, filepath.FromSlash(file)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// settle makes the remote give up the lines that clashed and add to beta.
func (d divergedPages) settle(t *testing.T) {
	t.Helper()
	pushRemoteFile(t, d.bare, d.branch, alphaFile, pageText("base"), "remote reverts alpha")
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("base", "added paragraph"), "remote reverts and adds to beta")
}

// joinByHand rebases the clone onto the remote outside SyncIn, as an operator
// would.
func (d divergedPages) joinByHand(t *testing.T) {
	t.Helper()
	if err := gitx.Fetch(d.k.Root, "origin"); err != nil {
		t.Fatal(err)
	}
	if err := gitx.RebaseOntoAutostash(d.k.Root, "origin", d.branch, "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"); err != nil {
		t.Fatal(err)
	}
}

// AC-settled-conflicts-1. #2910: a clean rebase left the conflicts registered, so every write was still
// refused and a resolution was written over what the remote had added since.
func TestGitWrap_ACleanRebaseSettlesTheConflicts(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/beta", pageText("merged"))
	d.settle(t)

	if res := writeWrappedTool(t, d.k, "test_write", nil); res.IsError {
		t.Fatalf("write = %+v, want it to pass", res)
	}
	if cs, _ := d.k.ListConflicts(); len(cs) != 0 {
		t.Fatalf("registry = %+v", cs)
	}
	got, err := gitx.ShowFile(d.k.Root, "HEAD", betaFile)
	if err != nil || !strings.Contains(got, "local") || !strings.Contains(got, "added paragraph") {
		t.Fatalf("HEAD beta = %q, %v", got, err)
	}
	for _, f := range []string{alphaFile, betaFile} {
		if page := d.read(t, f); strings.Contains(page, "degraded") {
			t.Fatalf("%s still marked: %q", f, page)
		}
	}
	if dirty, err := gitx.DirtyTracked(d.k.Root); err != nil || len(dirty) != 0 {
		t.Fatalf("dirty = %v, %v", dirty, err)
	}
}

// AC-settled-conflicts-2. #2910: a resolution is not written over a HEAD that holds the remote commit.
func TestGitConflictResolve_ASettledConflictIsNotResolvedAgain(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/beta", pageText("merged"))
	d.settle(t)
	d.joinByHand(t)
	head, _ := gitx.HeadSHA(d.k.Root)

	answer := d.resolve(t, "notes/alpha", pageText("merged"))
	if !strings.Contains(answer, `The conflict on "notes/alpha" is over`) || !strings.Contains(answer, "nothing was merged") {
		t.Fatalf("answer = %q", answer)
	}
	if !strings.Contains(answer, "not pushed yet") { // the join left commits to push
		t.Fatalf("answer = %q", answer)
	}
	if after, _ := gitx.HeadSHA(d.k.Root); after != head {
		t.Fatalf("HEAD moved from %s to %s", head, after)
	}
	if page := d.read(t, betaFile); !strings.Contains(page, "added paragraph") {
		t.Fatalf("beta = %q", page)
	}
}

// AC-settled-conflicts-3: only the marker leaves a settled page.
func TestDropSettledConflicts_KeepsAnotherEditOfThePage(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.settle(t)
	d.joinByHand(t)
	abs := filepath.Join(d.k.Root, filepath.FromSlash(betaFile))
	if err := os.WriteFile(abs, []byte(d.read(t, betaFile)+"\nuncommitted line\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ids, err := d.k.DropSettledConflicts()
	if err != nil || len(ids) != 2 {
		t.Fatalf("settled = %v, %v", ids, err)
	}
	if page := d.read(t, betaFile); strings.Contains(page, "degraded") || !strings.Contains(page, "uncommitted line") {
		t.Fatalf("beta = %q", page)
	}
}

// resolvedInWindow finds the conflicts, resolves alpha and stops any further
// sync from running on its own.
func resolvedInWindow(t *testing.T) divergedPages {
	t.Helper()
	d := newDivergedPages(t)
	d.detect(t)
	d.k.SyncInWindow = time.Hour
	d.resolve(t, "notes/alpha", pageText("merged"))
	if d.k.SyncInDue() {
		t.Fatal("the freshness window is not in effect")
	}
	return d
}

// pushed requires the text in the file on the remote.
func (d divergedPages) pushed(t *testing.T, file, want string) {
	t.Helper()
	if got, err := gitx.ShowFile(d.bare, d.branch, file); err != nil || !strings.Contains(got, want) {
		t.Fatalf("pushed %s = %q, %v, want %q", file, got, err, want)
	}
}

// AC-settled-conflicts-4. #2910: the last resolution merged the remote commit of the last sync, so the
// push was refused while the answer said merged.
func TestGitConflictResolve_TheRemoteMovedOnAnotherPage(t *testing.T) {
	t.Parallel()
	d := resolvedInWindow(t)
	pushRemoteFile(t, d.bare, d.branch, "data/notes/gamma.md", pageText("new"), "remote adds gamma")

	answer := d.resolve(t, "notes/beta", pageText("merged"))
	if !strings.Contains(answer, "Resolved and merged 2 concept(s)") || strings.Contains(answer, "not pushed") {
		t.Fatalf("answer = %q", answer)
	}
	d.pushed(t, alphaFile, "merged")
	d.pushed(t, betaFile, "merged")
	d.pushed(t, "data/notes/gamma.md", "new")
}

// AC-settled-conflicts-4: the changed page is asked again.
func TestGitConflictResolve_TheRemoteMovedOnAResolvedPage(t *testing.T) {
	t.Parallel()
	d := resolvedInWindow(t)
	pushRemoteFile(t, d.bare, d.branch, alphaFile, pageText("remote", "added paragraph"), "remote adds to alpha")

	d.refusedMerge(t, "notes/beta", "notes/alpha")
	d.resolve(t, "notes/alpha", pageText("merged", "added paragraph"))
	d.finalized(t, alphaFile)
}

// AC-settled-conflicts-5
func TestGitConflictResolve_OfflineSaysNotPushed(t *testing.T) {
	t.Parallel()
	d := resolvedInWindow(t)
	if err := os.Rename(d.bare, d.bare+".away"); err != nil {
		t.Fatal(err)
	}

	answer := d.resolve(t, "notes/beta", pageText("merged"))
	if !strings.Contains(answer, "Resolved and merged 2 concept(s)") || !strings.Contains(answer, "committed here but not pushed yet") {
		t.Fatalf("answer = %q", answer)
	}
	// #2930: the push error names no directory of the server.
	if !strings.Contains(answer, "Last sync error: ") || !strings.Contains(answer, "<remote>") ||
		strings.Contains(answer, filepath.Base(filepath.Dir(d.bare))) {
		t.Fatalf("answer = %q", answer)
	}
}

// #2930: with no conflict left, its error is gone and only the push is owed.
func TestGitConflictResolve_ASettledConflictLeavesNoSyncError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		kept bool
	}{
		"rebase conflict": {&gitx.RebaseConflictError{Remote: "origin", Branch: "main"}, false},
		"another error":   {errors.New("SyncOut: push failed after 5 attempts"), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDivergedPages(t)
			d.detect(t)
			d.resolve(t, "notes/beta", pageText("merged"))
			d.settle(t)
			d.joinByHand(t)
			d.k.SetGitStatus("failed", tc.err)

			answer := d.resolve(t, "notes/alpha", pageText("merged"))
			if !strings.Contains(answer, "not pushed yet") || strings.Contains(answer, "Last sync error") != tc.kept {
				t.Fatalf("answer = %q", answer)
			}
			if s := d.k.GitStatusSnapshot(); (s.LastError != "") != tc.kept {
				t.Fatalf("status = %+v", s)
			}
		})
	}
}

// #2930: a remote's credentials never reach a caller.
func TestStatusError_RedactsTheRemote(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.git(t, d.k.Root, "remote", "set-url", "origin", "https://user:s3cretpw@example.invalid/kb.git")
	got := statusError(t.Context(), d.k, kb.GitStatus{LastError: "fatal: unable to access 'https://user:s3cretpw@example.invalid/kb.git' from " + d.k.Root})
	if strings.Contains(got, "s3cretpw") || strings.Contains(got, d.k.Root) {
		t.Fatalf("statusError = %q", got)
	}
}

// git runs git in the clone, as the operator or the remote would.
func (d divergedPages) git(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=user", "-c", "user.email=user@example.com"}, args...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// clean requires a clone with no uncommitted change.
func (d divergedPages) clean(t *testing.T) {
	t.Helper()
	if dirty, err := gitx.DirtyTracked(d.k.Root); err != nil || len(dirty) != 0 {
		t.Fatalf("dirty = %v, %v", dirty, err)
	}
}

// sync runs the pull a read starts in the background.
func (d divergedPages) sync(t *testing.T) {
	t.Helper()
	if err := d.k.WithGitLock(func() error { _, err := d.k.SyncIn(); return err }); err != nil {
		t.Fatal(err)
	}
}

// refuseHook makes the remote refuse pushes: the first only when once.
func (d divergedPages) refuseHook(t *testing.T, once bool) {
	t.Helper()
	script := "#!/bin/sh\n"
	if once {
		script += "test -f refused && exit 0\ntouch refused\n"
	}
	script += "echo 'You are not allowed to push code to protected branches on this project.' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(d.bare, "hooks", "pre-receive"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// An unpushed merge already holds the remote's commit: the next sync rebased
// it away and met the same conflicts, for ever.
func TestGitWrap_AnUnpushedMergeIsNotRebased(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"offline", "push refused once", "merged by hand"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			d := resolvedInWindow(t)
			away := d.bare + ".away"
			switch how {
			case "offline":
				if err := os.Rename(d.bare, away); err != nil {
					t.Fatal(err)
				}
				d.resolve(t, "notes/beta", pageText("merged"))
				if err := os.Rename(away, d.bare); err != nil {
					t.Fatal(err)
				}
			case "push refused once":
				d.refuseHook(t, true)
				d.resolve(t, "notes/beta", pageText("merged"))
			default:
				d.git(t, d.k.Root, "checkout", "-q", "--", ".")
				d.git(t, d.k.Root, "merge", "-q", "-X", "ours", "origin/"+d.branch)
			}
			d.k.SyncInWindow = 0
			if res := writeWrappedTool(t, d.k, "test_write", nil); res.IsError {
				t.Fatalf("write = %+v, want it to pass", res)
			}
			if cs, _ := d.k.ListConflicts(); len(cs) != 0 {
				t.Fatalf("registry = %+v", cs)
			}
			want := "merged"
			if how == "merged by hand" {
				want = "local"
			}
			flushPendingPush(d.k, "test")
			d.pushed(t, alphaFile, want)
			d.pushed(t, "data/data/wrapped.md", "wrapped")
		})
	}
}

// The sync that settles a conflict may move the page, marker included.
func TestGitWrap_AMovedPageLosesTheMarker(t *testing.T) {
	t.Parallel()
	for name, to := range map[string]string{"renamed": "data/notes/omega.md", "expanded": "data/notes/alpha/index.md"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDivergedPages(t)
			d.detect(t)
			pushRemoteFile(t, d.bare, d.branch, alphaFile, pageText("base"), "remote reverts alpha")
			pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("base"), "remote reverts beta")
			clone := filepath.Join(t.TempDir(), "clone")
			d.git(t, d.bare, "clone", "-q", "-b", d.branch, d.bare, clone)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(clone, filepath.FromSlash(to))), 0o755); err != nil {
				t.Fatal(err)
			}
			d.git(t, clone, "mv", alphaFile, to)
			d.git(t, clone, "commit", "-q", "-m", "remote move")
			d.git(t, clone, "push", "-q", "origin", d.branch)

			if res := writeWrappedTool(t, d.k, "test_write", nil); res.IsError {
				t.Fatalf("write = %+v, want it to pass", res)
			}
			if got, err := gitx.ShowFile(d.bare, d.branch, to); err != nil || strings.Contains(got, "degraded") {
				t.Fatalf("pushed %s = %q, %v", to, got, err)
			}
			d.clean(t)
		})
	}
}

// Frontmatter the serializer would rewrite stays as HEAD has it.
func TestGitWrap_ASettledPageKeepsItsBytes(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	odd := func(first string) string {
		return strings.Replace(pageText(first), "type: Note\ntitle: P\n", "type:   Note\ntitle: 'P'   # the title\nstatus: 'active'\ntags: [ a,b ]\n", 1)
	}
	// Both sides take the odd frontmatter before the conflict is found.
	pushRemoteFile(t, d.bare, d.branch, alphaFile, odd("remote"), "remote odd alpha")
	if err := os.WriteFile(filepath.Join(d.k.Root, filepath.FromSlash(alphaFile)), []byte(odd("local")), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.k.CommitOpAs("local odd alpha", "", ""); err != nil {
		t.Fatal(err)
	}
	d.detect(t)
	pushRemoteFile(t, d.bare, d.branch, alphaFile, odd("base"), "remote reverts alpha")
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("base"), "remote reverts beta")
	d.sync(t)

	head, err := gitx.ShowFile(d.k.Root, "HEAD", alphaFile)
	if err != nil || !strings.Contains(head, "type:   Note") || d.read(t, alphaFile) != head {
		t.Fatalf("alpha = %q, HEAD = %q, %v", d.read(t, alphaFile), head, err)
	}
	d.clean(t)
}

// A conflict a background sync settled is still told about.
func TestGitConflictResolve_ASettledResolutionIsNamed(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/beta", pageText("merged"))
	d.settle(t)
	d.sync(t)

	list, _ := toolConflictsList(d.k).Handler(authLocalContext(), nil)
	note := `The resolution recorded for "notes/beta" was not applied`
	if got := list.Content[0].Text; !strings.Contains(got, "notes/alpha") || !strings.Contains(got, note) || strings.Contains(got, "merged") {
		t.Fatalf("conflicts_list = %q", got)
	}
	answer := d.resolve(t, "notes/alpha", pageText("merged"))
	if !strings.Contains(answer, `The conflict on "notes/alpha" is over`) || !strings.Contains(answer, note) {
		t.Fatalf("answer = %q", answer)
	}
}

// The forced sync may settle every conflict: the answer names the other
// resolution too, and the rebased commits are pushed.
func TestGitConflictResolve_TheForcedSyncSettlesEverything(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		d := resolvedInWindow(t)
		d.settle(t)
		if refused {
			d.refuseHook(t, false)
		}
		answer := d.resolve(t, "notes/beta", pageText("merged"))
		for _, want := range []string{`The conflict on "notes/beta" is over`, `recorded for "notes/alpha" was not applied`} {
			if !strings.Contains(answer, want) {
				t.Fatalf("answer = %q, want %q", answer, want)
			}
		}
		said := strings.Contains(answer, "not pushed yet. Last sync error: ") && strings.Contains(answer, "protected")
		if said != refused {
			t.Fatalf("refused = %v, answer = %q", refused, answer)
		}
		if !refused && d.k.NotPushed() {
			t.Fatal("the local commits were not pushed")
		}
	}
}

// A remote commit force-pushed away never reaches HEAD: the branch as it is now
// settles the conflict.
func TestGitWrap_ARewrittenRemoteSettlesTheConflicts(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	clone := filepath.Join(t.TempDir(), "clone")
	d.git(t, d.bare, "clone", "-q", "-b", d.branch, d.bare, clone)
	d.git(t, clone, "reset", "-q", "--hard", "HEAD~2")
	d.git(t, clone, "push", "-q", "--force", "origin", d.branch)

	if res := writeWrappedTool(t, d.k, "test_write", nil); res.IsError {
		t.Fatalf("write = %+v, want it to pass", res)
	}
	if cs, _ := d.k.ListConflicts(); len(cs) != 0 {
		t.Fatalf("registry = %+v", cs)
	}
}

// A sync that cannot rebase an unmerged clone is what stops concept_transfer
// from committing its conflict markers, also when HEAD holds the remote.
func TestConceptTransfer_UnmergedPathsStillRefused(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	const q = "data/notes/q.md"
	xferWrite(t, f.a, "notes/p.md", pageText("p"))
	xferWrite(t, f.a, "notes/q.md", pageText("q"))
	xferCommit(t, f.a)
	bare := filepath.Join(t.TempDir(), "remote.git")
	d := divergedPages{k: f.a}
	d.git(t, f.a.Root, "init", "-q", "--bare", bare)
	d.git(t, f.a.Root, "remote", "add", "origin", bare)
	if err := f.a.SyncOut(); err != nil {
		t.Fatal(err)
	}
	f.a.SyncInWindow = 0
	write := func(first string) {
		t.Helper()
		xferWrite(t, f.a, "notes/q.md", pageText(first))
	}
	write("hand")
	d.git(t, f.a.Root, "stash")
	write("other")
	d.git(t, f.a.Root, "commit", "-q", "-a", "-m", "other")
	_ = exec.Command("git", "-C", f.a.Root, "stash", "pop").Run() // conflicts: q is unmerged
	if files, _ := gitx.UnmergedFiles(f.a.Root); len(files) != 1 {
		t.Fatalf("setup: unmerged = %v", files)
	}
	head := xferHead(t, f.a)

	res := f.transfer(t, `{"target_kb":"kb-b","reason":"r","moves":[{"source_id":"notes/p","target_id":"notes/p2"}]}`)
	if !res.IsError || !strings.Contains(xferText(res), "nothing was written") {
		t.Fatalf("transfer = %+v, want the sync's refusal", res)
	}
	if got, _ := gitx.ShowFile(f.a.Root, "HEAD", q); xferHead(t, f.a) != head || strings.Contains(got, "<<<<<<<") {
		t.Fatalf("HEAD moved, or markers in it: %q", got)
	}
}

// The Atlas route reads an empty registry as no conflict, note or not.
func TestUIAPI_ConflictsAfterASettledOne(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.settle(t)
	d.sync(t)
	srv := New("test")
	RegisterKBTools(srv, d.k, Deps{})
	srv.kbRef = d.k
	rr := httptest.NewRecorder()
	uiConflicts(rr, httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(authLocalContext()), srv)
	waitReadRefresh(d.k)
	if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != "[]" {
		t.Fatalf("conflicts = %d %q", rr.Code, rr.Body.String())
	}
}

// A status a person wrote on a page in no conflict, not committed, stays.
func TestGitWrap_AHandMarkedPageKeepsItsStatus(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	xferWrite(t, d.k, "notes/gamma.md", pageText("gamma"))
	xferCommit(t, d.k)
	d.detect(t)
	marked := strings.Replace(pageText("gamma"), "title: P\n", "title: P\nstatus: degraded\n", 1)
	xferWrite(t, d.k, "notes/gamma.md", marked)
	d.settle(t)
	d.sync(t)
	// The stash of the sync may bring the page back with the platform's line ends.
	if got := strings.ReplaceAll(d.read(t, "data/notes/gamma.md"), "\r\n", "\n"); got != marked {
		t.Fatalf("gamma = %q", got)
	}
}

// A tag named like the tracking branch is not the remote.
func TestGitWrap_ATagNamedLikeTheRemoteSettlesNothing(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.git(t, d.k.Root, "tag", "origin/"+d.branch, "HEAD")
	if ids, err := d.k.DropSettledConflicts(); err != nil || len(ids) != 0 {
		t.Fatalf("settled = %v, %v", ids, err)
	}
}

// A new conflict forgets only its own page's settled note.
func TestGitConflictResolve_ANewConflictKeepsTheOtherNotes(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/beta", pageText("merged"))
	d.settle(t)
	d.sync(t)
	pushRemoteFile(t, d.bare, d.branch, alphaFile, pageText("remote two"), "remote alpha again")
	xferWrite(t, d.k, "notes/alpha.md", pageText("local two"))
	xferCommit(t, d.k)
	d.detect(t)
	answer := d.resolve(t, "notes/alpha", pageText("merged two"))
	if !strings.Contains(answer, `recorded for "notes/beta" was not applied`) {
		t.Fatalf("answer = %q", answer)
	}
}

// #2930: the refusal of a write names no directory of the server.
func TestSyncFailureMessage_HidesTheRemote(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	got := syncFailureMessage(t.Context(), d.k, fmt.Errorf("SyncIn fetch: fatal: '%s' does not appear to be a git repository", d.bare))
	if !strings.Contains(got, "'<remote>'") || strings.Contains(got, d.bare) {
		t.Fatalf("syncFailureMessage = %q", got)
	}
}

// AC-refusals-name-their-cause-3
// Not parallel: it reads the process log.
func TestKBStatus_ARebaseLeftOpen(t *testing.T) {
	d := newDivergedPages(t)
	state := filepath.Join(d.k.Root, ".git", "rebase-merge")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "head-name"), []byte("refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.k.SyncIn(); err == nil {
		t.Fatal("SyncIn over an open rebase succeeded")
	}
	s := New("test")
	RegisterKBTools(s, d.k, Deps{})
	status := func(p auth.Principal) string {
		return resultText(s.callTool(ptCtx(p), "kb_status", json.RawMessage(`{}`)))
	}
	name := kbName(d.k)
	whole := status(readerOf(name))
	// The answer is JSON: a Windows path is escaped in it.
	quoted, _ := json.Marshal(gitx.ShellQuote(d.k.Root))
	if want := "git -C " + string(quoted[1:len(quoted)-1]) + " rebase --abort"; !strings.Contains(whole, want) {
		t.Errorf("a whole-KB reader lacks %q: %s", want, whole)
	}
	// A map-limited token reads no push state in kb_status; it meets the
	// rebase in the refusal of a write.
	limited := auth.Principal{ID: "n", Policy: auth.Policy{Permissions: []auth.Permission{{KB: name, Write: true, Maps: []string{"notes"}}}}}
	_, syncErr := d.k.SyncIn()
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)
	narrow := status(limited) + syncFailureMessage(ptCtx(limited), d.k, syncErr)
	if strings.Contains(narrow, "git -C") || strings.Contains(narrow, d.k.Root) || !strings.Contains(narrow, "the server's operator has the command in the server log") || !strings.Contains(narrow, fmt.Sprintf("KB %q", name)) {
		t.Errorf("a map-limited token: %s", narrow)
	}
	if want := "git -C " + gitx.ShellQuote(d.k.Root) + " rebase --abort"; !strings.Contains(logged.String(), want) {
		t.Errorf("the log lacks %q: %s", want, logged.String())
	}
	for _, got := range []string{whole, narrow} {
		if strings.Contains(got, "<kb>") || strings.Contains(got, `\u003ckb\u003e`) {
			t.Errorf("unfilled placeholder: %s", got)
		}
	}
}

// An index lock names the folder to a whole-KB token and the KB to any other,
// with no command in the text.
func TestSyncFailureMessage_AnIndexLock(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	name := kbName(d.k)
	lock := filepath.Join(d.k.Root, ".git", "index.lock")
	err := fmt.Errorf("cartographer: %s is a lock left by a git that did not finish: if no git process runs in %s, remove that file", lock, d.k.Root)
	limited := auth.Principal{ID: "n", Policy: auth.Policy{Permissions: []auth.Permission{{KB: name, Write: true, Maps: []string{"notes"}}}}}

	if whole := syncFailureMessage(ptCtx(readerOf(name)), d.k, err); !strings.Contains(whole, lock) || strings.Contains(whole, "<kb>") {
		t.Errorf("a whole-KB reader lacks %q: %s", lock, whole)
	}
	narrow := syncFailureMessage(ptCtx(limited), d.k, err)
	if !strings.Contains(narrow, fmt.Sprintf("runs in the clone of KB %q, remove", name)) || strings.Contains(narrow, d.k.Root) || strings.Contains(narrow, "<kb>") {
		t.Errorf("a map-limited token: %s", narrow)
	}
}

// A failed commit words the index lock like every other git error.
func TestCommitFailureResult_AnIndexLock(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	name := kbName(d.k)
	lock := filepath.Join(d.k.Root, ".git", "index.lock")
	err := fmt.Errorf("git commit: cartographer: %s is a lock left by a git that did not finish", lock)
	limited := auth.Principal{ID: "n", Policy: auth.Policy{Permissions: []auth.Permission{{KB: name, Write: true, Maps: []string{"notes"}}}}}
	answer := func(p auth.Principal) string {
		return resultText(commitFailureResult(ptCtx(p), d.k, "concept_write", err, true))
	}

	if whole := answer(readerOf(name)); !strings.Contains(whole, lock) || strings.Contains(whole, "<kb>") {
		t.Errorf("a whole-KB reader lacks %q: %s", lock, whole)
	}
	narrow := answer(limited)
	if !strings.Contains(narrow, fmt.Sprintf("the clone of KB %q", name)) || strings.Contains(narrow, d.k.Root) || strings.Contains(narrow, "<kb>") {
		t.Errorf("a map-limited token: %s", narrow)
	}
}

// A command that is not about a rebase keeps its cause, and no root, quoted or
// not, is left as a placeholder.
func TestSyncFailureMessage_ADivergedBranch(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"plain", "with space"} {
		d := newDivergedPages(t)
		k := d.k // its root is moved: nothing here touches the clone
		k.Root = filepath.Join(t.TempDir(), dir)
		name := kbName(k)
		err := &kb.BranchDivergedError{Root: k.Root, Branch: "side", Default: "main", Source: kb.BranchSourceServer}
		limited := auth.Principal{ID: "n", Policy: auth.Policy{Permissions: []auth.Permission{{KB: name, Write: true, Maps: []string{"notes"}}}}}

		whole := syncFailureMessage(ptCtx(readerOf(name)), k, err)
		if want := "git -C " + gitx.ShellQuote(k.Root) + " checkout main"; !strings.Contains(whole, want) || strings.Contains(whole, "<kb>") {
			t.Errorf("a whole-KB reader lacks %q: %s", want, whole)
		}
		narrow := syncFailureMessage(ptCtx(limited), k, err)
		if !strings.Contains(narrow, `branch "side"`) || !strings.Contains(narrow, fmt.Sprintf("the clone of KB %q", name)) || !strings.Contains(narrow, "`git checkout main`") ||
			strings.Contains(narrow, "rebase") || strings.Contains(narrow, k.Root) || strings.Contains(narrow, "<kb>") {
			t.Errorf("a map-limited token: %s", narrow)
		}
	}
}

// #2930: a push URL other than the fetch URL is hidden too.
func TestStatusError_HidesThePushURL(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	push := filepath.Join(t.TempDir(), "push.git")
	d.git(t, d.k.Root, "remote", "set-url", "--push", "origin", push)
	got := statusError(t.Context(), d.k, kb.GitStatus{LastError: "fatal: '" + push + "' does not appear to be a git repository"})
	if !strings.Contains(got, "'<remote>'") || strings.Contains(got, push) {
		t.Fatalf("statusError = %q", got)
	}
}

// A KB stopped by a rewritten remote takes no merge commit either.
func TestGitConflictResolve_ARewrittenRemoteStopsTheMerge(t *testing.T) {
	t.Parallel()
	d := resolvedInWindow(t)
	// The same tree with none of the history: what was published is gone.
	out, err := exec.Command("git", "-C", d.bare, "-c", "user.name=t", "-c", "user.email=t@example.test", "commit-tree", "-m", "clean", d.branch+"^{tree}").Output()
	if err != nil {
		t.Fatal(err)
	}
	d.git(t, d.bare, "update-ref", "refs/heads/"+d.branch, strings.TrimSpace(string(out)))
	head := xferHead(t, d.k)

	args, err := json.Marshal(map[string]string{"concept_id": "notes/beta", "strategy": "edit", "body": pageText("merged")})
	if err != nil {
		t.Fatal(err)
	}
	res, err := toolGitConflictResolve(d.k).Handler(authLocalContext(), args)
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "nothing was merged") || !strings.Contains(res.Content[0].Text, "rewritten") {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	if got := xferHead(t, d.k); got != head {
		t.Fatalf("HEAD moved on a stopped KB: %s", got)
	}
}

// Git's words name pages: only a token on the whole KB reads them.
func TestCallerGitText_RewrittenReasonNamesNoPage(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKBWithRemote(t)
	stop := &kb.RewrittenHistoryError{Root: k.Root, Branch: "main", Removed: 1, Reason: "Entry 'data/hidden/page.md' not uptodate"}
	if got := callerGitText(context.Background(), k, stop.Error()); strings.Contains(got, "hidden") || !strings.Contains(got, "commit or undo") {
		t.Errorf("narrowed caller reads %q", got)
	}
	if got := callerGitText(authLocalContext(), k, stop.Error()); !strings.Contains(got, "hidden/page.md") {
		t.Errorf("whole KB reads %q", got)
	}
}
