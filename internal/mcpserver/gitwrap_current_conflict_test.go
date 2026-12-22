package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// remoteSHA is that of the page's registry entry, ok false when it has none.
func (d divergedPages) remoteSHA(t *testing.T, id string) (string, bool) {
	t.Helper()
	cs, err := d.k.ListConflicts()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.ConceptID == id {
			return c.RemoteSHA, true
		}
	}
	return "", false
}

// tip is the head of the remote's branch.
func (d divergedPages) tip(t *testing.T) string {
	t.Helper()
	sha, err := gitx.ResolveCommit(d.bare, "refs/heads/"+d.branch)
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

// #2920: a page the remote had made mergeable stayed registered on the old
// remote commit while another page still conflicted.
func TestGitWrap_APageThatStopsConflictingLeavesTheRegistry(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/beta", pageText("merged"))
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("base", "added paragraph"), "remote reverts and adds to beta")
	d.detect(t)

	if sha, ok := d.remoteSHA(t, "notes/beta"); ok {
		t.Fatalf("beta still registered at %s", sha)
	}
	if sha, _ := d.remoteSHA(t, "notes/alpha"); sha != d.tip(t) {
		t.Fatalf("alpha remote_sha = %s, tip %s", sha, d.tip(t))
	}
	if page := d.read(t, betaFile); strings.Contains(page, "degraded") {
		t.Fatalf("beta still marked: %q", page)
	}
	answer := d.resolve(t, "notes/beta", pageText("merged"))
	if !strings.Contains(answer, `"notes/beta" no longer conflicts with the remote`) {
		t.Fatalf("answer = %q", answer)
	}
	answer = d.resolve(t, "notes/alpha", pageText("merged"))
	for _, want := range []string{"Resolved and merged 1 concept(s): notes/alpha", `recorded for "notes/beta" was not applied`} {
		if !strings.Contains(answer, want) {
			t.Fatalf("answer = %q, want %q", answer, want)
		}
	}
	// Both sides of beta are in the merge.
	d.pushed(t, betaFile, "local")
	d.pushed(t, betaFile, "added paragraph")
	d.pushed(t, alphaFile, "merged")
}

// A page the rebase does not name and that still conflicts takes the new commit.
func TestRefreshConflicts_AStillConflictingPageTakesTheNewRemote(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("remote", "added paragraph"), "remote adds to beta")
	if err := gitx.Fetch(d.k.Root, "origin"); err != nil {
		t.Fatal(err)
	}
	head, _ := gitx.HeadSHA(d.k.Root)
	rce := &gitx.RebaseConflictError{Files: []string{alphaFile}, LocalSHA: head, RemoteSHA: d.tip(t), Branch: d.branch}
	handleConflictError(d.k, rce)
	for _, id := range []string{"notes/alpha", "notes/beta"} {
		if sha, _ := d.remoteSHA(t, id); sha != d.tip(t) {
			t.Fatalf("%s remote_sha = %s, tip %s", id, sha, d.tip(t))
		}
	}
}

// The last unresolved page leaving does not leave the others waiting.
func TestGitConflictResolve_TheOthersAreMergedWhenThePageLeft(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/alpha", pageText("merged"))
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("base", "added paragraph"), "remote reverts and adds to beta")
	d.detect(t)

	list, _ := toolConflictsList(d.k).Handler(authLocalContext(), nil)
	if !strings.Contains(list.Content[0].Text, "call git_conflict_resolve with concept_id") {
		t.Fatalf("conflicts_list = %s", list.Content[0].Text)
	}
	answer := d.resolve(t, "notes/beta", pageText("merged"))
	for _, want := range []string{"Resolved and merged 1 concept(s): notes/alpha", `conflict on "notes/beta" was already over`} {
		if !strings.Contains(answer, want) {
			t.Fatalf("answer = %q, want %q", answer, want)
		}
	}
	d.pushed(t, betaFile, "added paragraph")
}

// #2920: the answer said of one page that its resolution was recorded and that
// it was dropped.
func TestGitConflictResolve_ADroppedOwnResolutionIsNotCalledRecorded(t *testing.T) {
	t.Parallel()
	d := resolvedInWindow(t)
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("remote", "added paragraph"), "remote adds to beta")

	answer := d.resolve(t, "notes/beta", pageText("merged"))
	if strings.Contains(answer, "Resolution recorded") || strings.Count(answer, `"notes/beta" was dropped`) != 1 {
		t.Fatalf("answer = %q", answer)
	}
}

// #2920: the log line stayed uncommitted after the last resolution.
func TestGitConflictResolve_TheLogLineIsInTheResolutionCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"clean", "log conflicts", "uncommitted log edit", "commit fails"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			d := newDivergedPages(t)
			const logFile = "data/log.md"
			if tc == "log conflicts" {
				pushRemoteFile(t, d.bare, d.branch, logFile, "# Log\n\n## 2026-01-01T00:00:00Z\n\nremote entry\n", "remote log")
				xferWrite(t, d.k, "log.md", "# Log\n\n## 2026-01-02T00:00:00Z\n\nlocal entry\n")
				xferCommit(t, d.k)
			}
			d.detect(t)
			d.resolve(t, "notes/alpha", pageText("merged"))
			abs := filepath.Join(d.k.Root, filepath.FromSlash(logFile))
			before, _ := os.ReadFile(abs)
			if tc == "uncommitted log edit" {
				before = append(before, "hand edit\n"...)
				if err := os.WriteFile(abs, before, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "commit fails" {
				// git refuses the commit: the server's own commits skip
				// signing and hooks, not a date it cannot read.
				d.k.GitEnv = []string{"GIT_AUTHOR_DATE=not a date"}
				args := []byte(`{"concept_id":"notes/beta","strategy":"ours"}`)
				res, _ := toolGitConflictResolve(d.k).Handler(authLocalContext(), args)
				after, _ := os.ReadFile(abs)
				if !res.IsError || string(after) != string(before) {
					t.Fatalf("result = %+v, log = %q, was %q", res, after, before)
				}
				return
			}
			d.resolve(t, "notes/beta", pageText("merged"))
			d.pushed(t, logFile, "git_conflict_resolve: ")
			head, err := gitx.ShowFile(d.k.Root, "HEAD", logFile)
			if err != nil || !strings.Contains(head, "git_conflict_resolve: ") || strings.Contains(head, "hand edit") {
				t.Fatalf("HEAD log = %q, %v", head, err)
			}
			if tc == "uncommitted log edit" {
				if got := d.read(t, logFile); !strings.Contains(got, "hand edit") || !strings.Contains(got, "git_conflict_resolve: ") {
					t.Fatalf("log = %q", got)
				}
				return
			}
			d.clean(t)
		})
	}
}

// #2920: a resolution that left a page out of the index said nothing.
func TestGitConflictResolve_AnswersWithTheFindings(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	pushRemoteFile(t, d.bare, d.branch, "data/notes/_map.md", "---\ntype: Map\nkind: map\ntitle: notes\n---\n# notes\n", "remote map")
	pushRemoteFile(t, d.bare, d.branch, "data/notes/index.md", "# Notes\n\n- [B](beta.md)\n", "remote index without alpha")
	d.detect(t)
	d.resolve(t, "notes/alpha", pageText("merged"))
	answer := d.resolve(t, "notes/beta", pageText("merged"))
	if !strings.Contains(answer, "\nfindings:\n") || !strings.Contains(answer, "index_incomplete") {
		t.Fatalf("answer = %q", answer)
	}
}
