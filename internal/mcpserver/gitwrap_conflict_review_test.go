package mcpserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// remoteDo runs edit in another clone of the remote and pushes its result.
func (d divergedPages) remoteDo(t *testing.T, edit func(clone string)) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	d.git(t, d.bare, "clone", "-q", "-b", d.branch, d.bare, clone)
	edit(clone)
	d.git(t, clone, "add", "-A")
	d.git(t, clone, "commit", "-q", "-m", "remote")
	d.git(t, clone, "push", "-q", "origin", d.branch)
}

func (d divergedPages) put(t *testing.T, root, file, content string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (d divergedPages) call(t *testing.T, args map[string]string) ToolResult {
	t.Helper()
	raw, _ := json.Marshal(args)
	r, err := toolGitConflictResolve(d.k).Handler(authLocalContext(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A page somebody chose to keep is not deleted because the remote put it back.
func TestConflictReview_AKeptPageIsNotDroppedIntoDeletion(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	// We delete beta; the remote had edited it.
	d.git(t, d.k.Root, "rm", "-q", betaFile)
	d.git(t, d.k.Root, "commit", "-q", "-m", "delete beta")
	d.detect(t)
	if r := d.call(t, map[string]string{"concept_id": "notes/beta", "strategy": "theirs"}); r.IsError {
		t.Fatalf("%+v", r)
	}
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("base"), "remote puts beta back")
	d.detect(t)
	if _, ok := d.remoteSHA(t, "notes/beta"); !ok {
		t.Fatal("beta left the registry")
	}
	d.resolve(t, "notes/alpha", pageText("merged"))
	d.resolve(t, "notes/beta", pageText("kept"))
	d.pushed(t, betaFile, "kept")
}

// A page renamed here: the remote's later edit of the old name is not lost.
func TestConflictReview_ARenamedPageSeesTheRemoteEdit(t *testing.T) {
	t.Parallel()
	const moved = "data/notes/omega.md"
	d := newDivergedPages(t)
	d.git(t, d.k.Root, "mv", betaFile, moved)
	d.git(t, d.k.Root, "commit", "-q", "--amend", "--no-edit")
	d.detect(t)
	d.resolve(t, "notes/omega", pageText("merged"))
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("remote", "added paragraph"), "remote adds to beta")
	d.detect(t)

	list, _ := toolConflictsList(d.k).Handler(authLocalContext(), nil)
	if !strings.Contains(list.Content[0].Text, `"resolution_dropped":true`) {
		t.Fatalf("conflicts_list = %s", list.Content[0].Text)
	}
}

// A commit of the operator to the page after an edit was recorded is kept.
func TestConflictReview_ALocalCommitDropsTheRecordedResolution(t *testing.T) {
	t.Parallel()
	d := resolvedInWindow(t)
	d.git(t, d.k.Root, "checkout", "-q", "--", alphaFile)
	d.put(t, d.k.Root, alphaFile, pageText("local", "operator line"))
	d.git(t, d.k.Root, "commit", "-q", "-m", "operator", alphaFile)
	if err := os.Rename(d.bare, d.bare+".away"); err != nil { // no sync sees it
		t.Fatal(err)
	}
	head, _ := gitx.HeadSHA(d.k.Root)

	d.refusedMerge(t, "notes/beta", "notes/alpha")
	if after, _ := gitx.HeadSHA(d.k.Root); after != head {
		t.Fatal("merged")
	}
	d.resolve(t, "notes/alpha", pageText("merged", "operator line"))
	if got := d.read(t, alphaFile); !strings.Contains(got, "operator line") {
		t.Fatalf("alpha = %q", got)
	}
}

// A hand edit of a conflicted file is not stashed away with the marker.
func TestConflictReview_AHandEditOfAConflictedPageRefuses(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/alpha", pageText("merged"))
	edited := d.read(t, alphaFile) + "\nby hand\n"
	d.put(t, d.k.Root, alphaFile, edited)
	head, _ := gitx.HeadSHA(d.k.Root)

	r := d.call(t, map[string]string{"concept_id": "notes/beta", "strategy": "ours"})
	if !r.IsError || !strings.Contains(r.Content[0].Text, alphaFile) || !strings.Contains(r.Content[0].Text, "uncommitted") {
		t.Fatalf("result = %+v", r)
	}
	if after, _ := gitx.HeadSHA(d.k.Root); after != head || d.read(t, alphaFile) != edited {
		t.Fatalf("something changed: %q", d.read(t, alphaFile))
	}
}

// The call the guidance names merges a recorded edit without its body.
func TestConflictReview_TheRecordedStrategyKeepsTheEdit(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/alpha", pageText("merged"))
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("base", "added paragraph"), "remote settles beta")
	d.detect(t)

	list, _ := toolConflictsList(d.k).Handler(authLocalContext(), nil)
	for _, want := range []string{`"resolution_strategy":"edit"`, `strategy \"edit\" and no body`} {
		if !strings.Contains(list.Content[0].Text, want) {
			t.Fatalf("conflicts_list = %s, want %s", list.Content[0].Text, want)
		}
	}
	if strings.Contains(list.Content[0].Text, "merged\\n") {
		t.Fatalf("conflicts_list shows the body: %s", list.Content[0].Text)
	}
	r := d.call(t, map[string]string{"concept_id": "notes/alpha", "strategy": "edit"})
	if r.IsError || !strings.Contains(r.Content[0].Text, "Resolved and merged") {
		t.Fatalf("result = %+v", r)
	}
	d.pushed(t, alphaFile, "merged")
}

// The log entry is staged without the file being touched: a hand edit of it,
// tracked or not, is on disk at all times and in no commit.
func TestConflictReview_AHandWrittenLogStaysOutOfTheCommit(t *testing.T) {
	t.Parallel()
	const logFile = "data/log.md"
	for _, tracked := range []bool{true, false} {
		name := map[bool]string{true: "tracked", false: "untracked"}[tracked]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDivergedPages(t)
			if !tracked {
				d.remoteDo(t, func(clone string) { d.git(t, clone, "rm", "-q", logFile) })
				d.git(t, d.k.Root, "rm", "-q", "--cached", logFile)
				d.git(t, d.k.Root, "commit", "-q", "-m", "untrack log")
			}
			d.detect(t)
			d.resolve(t, "notes/alpha", pageText("merged"))
			d.put(t, d.k.Root, logFile, "# Log\n\nhand written\n")
			d.resolve(t, "notes/beta", pageText("merged"))

			head, err := gitx.ShowFile(d.k.Root, "HEAD", logFile)
			if err != nil || strings.Contains(head, "hand written") || !strings.Contains(head, "git_conflict_resolve: ") {
				t.Fatalf("HEAD log = %q, %v", head, err)
			}
			if got := d.read(t, logFile); !strings.Contains(got, "hand written") || !strings.Contains(got, "git_conflict_resolve: ") {
				t.Fatalf("log = %q", got)
			}
		})
	}
}

// atCommit makes git, when it is about to commit the resolution, copy the whole
// KB to the returned folder: the disk as a kill there leaves it. It changes
// PATH: not for a parallel test.
func (d divergedPages) atCommit(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the shim is a shell script")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip(err)
	}
	dir, snap := t.TempDir(), filepath.Join(t.TempDir(), "kb")
	shim := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in 'resolve git conflict:'*) cp -R '" + d.k.Root + "' '" + snap + "';; esac; done\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return snap
}

// A server killed between the merge and the commit leaves a KB that resolves,
// with the recorded edit and the hand-written log still there.
func TestConflictReview_AKillBeforeTheCommit(t *testing.T) {
	const logFile = "data/log.md"
	for _, hand := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "hand-written log"}[hand], func(t *testing.T) {
			d := newDivergedPages(t)
			pushRemoteFile(t, d.bare, d.branch, logFile, "# Log\n\nremote entry\n", "remote log")
			d.detect(t)
			d.resolve(t, "notes/alpha", pageText("merged"))
			snap := d.atCommit(t)
			if hand {
				// The merge must not change the file the operator edited.
				pushRemoteFile(t, d.bare, d.branch, logFile, "# Log\n\n", "remote log back")
				d.put(t, d.k.Root, logFile, "# Log\n\nby hand\n")
			}
			before := d.read(t, logFile)
			// The remote as it was, without the commit the copy never made.
			bare := filepath.Join(t.TempDir(), "remote.git")
			d.git(t, d.bare, "clone", "-q", "--bare", d.bare, bare)
			d.resolve(t, "notes/beta", pageText("merged"))
			// The file is not written before the commit.
			if got, err := os.ReadFile(filepath.Join(snap, filepath.FromSlash(logFile))); err != nil || hand && string(got) != before {
				t.Fatalf("log at commit = %q, %v", got, err)
			}
			// Restart on the copy, against a remote that did not get the commit.
			k, err := kb.Open(snap)
			if err != nil {
				t.Fatal(err)
			}
			k.SyncInWindow = 0
			d.git(t, snap, "remote", "set-url", "origin", bare)
			r := divergedPages{k: k, bare: bare, branch: d.branch}
			answer := r.call(t, map[string]string{"concept_id": "notes/beta", "strategy": "edit"})
			if answer.IsError || !strings.Contains(answer.Content[0].Text, "Resolved and merged 2") {
				t.Fatalf("answer = %+v", answer)
			}
			r.pushed(t, alphaFile, "merged")
			r.pushed(t, betaFile, "merged")
			r.pushed(t, logFile, "git_conflict_resolve: ")
			if hand && !strings.Contains(r.read(t, logFile), "by hand") {
				t.Fatalf("log = %q", r.read(t, logFile))
			}
		})
	}
}

// Writes racing a resolution are refused or committed, never half in the merge.
func TestConflictReview_AWriteRacingTheResolution(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/alpha", pageText("merged"))
	done := make(chan []ToolResult)
	go func() {
		var out []ToolResult
		for range 5 {
			out = append(out, writeWrappedTool(t, d.k, "test_write", nil))
		}
		done <- out
	}()
	d.resolve(t, "notes/beta", pageText("merged"))
	for _, r := range <-done {
		if r.IsError && !strings.Contains(r.Content[0].Text, "conflict") {
			t.Fatalf("write = %+v", r)
		}
	}
	flushPendingPush(d.k, "test")
	d.pushed(t, alphaFile, "merged")
	d.pushed(t, betaFile, "merged")
	d.clean(t)
}

// A symlink put where a conflicted page or the log was is never written through.
func TestConflictReview_ASymlinkIsNotFollowed(t *testing.T) {
	t.Parallel()
	for _, file := range []string{alphaFile, "data/log.md"} {
		t.Run(filepath.Base(file), func(t *testing.T) {
			t.Parallel()
			d := newDivergedPages(t)
			d.detect(t)
			d.resolve(t, "notes/alpha", pageText("merged"))
			outside := filepath.Join(t.TempDir(), "outside")
			content := d.read(t, file)
			if err := os.WriteFile(outside, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			abs := filepath.Join(d.k.Root, filepath.FromSlash(file))
			if err := os.Remove(abs); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, abs); err != nil {
				t.Skip(err)
			}
			r := d.call(t, map[string]string{"concept_id": "notes/beta", "strategy": "ours"})
			if file == alphaFile && !r.IsError {
				t.Fatalf("result = %+v", r)
			}
			if got, _ := os.ReadFile(outside); string(got) != content {
				t.Fatalf("written through the link: %q", got)
			}
			if fi, err := os.Lstat(abs); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("the link is gone: %v", err)
			}
		})
	}
}

// killedAtCommit resolves both pages and returns a restarted copy of the KB as
// a kill during the commit left it, against a remote that lacks it.
func (d divergedPages) killedAtCommit(t *testing.T) divergedPages {
	t.Helper()
	d.resolve(t, "notes/alpha", pageText("merged"))
	bare := filepath.Join(t.TempDir(), "remote.git")
	d.git(t, d.bare, "clone", "-q", "--bare", d.bare, bare)
	snap := d.atCommit(t)
	d.resolve(t, "notes/beta", pageText("merged"))
	k, err := kb.Open(snap)
	if err != nil {
		t.Fatal(err)
	}
	k.SyncInWindow = 0
	d.git(t, snap, "remote", "set-url", "origin", bare)
	return divergedPages{k: k, bare: bare, branch: d.branch}
}

// An interrupted merge somebody worked on is not aborted.
func TestConflictReview_AChangedMergeIsNotAborted(t *testing.T) {
	d := newDivergedPages(t)
	d.detect(t)
	r := d.killedAtCommit(t)
	r.put(t, r.k.Root, alphaFile, pageText("by the operator"))

	answer := r.call(t, map[string]string{"concept_id": "notes/beta", "strategy": "edit"})
	if !answer.IsError || !strings.Contains(answer.Content[0].Text, alphaFile) || !strings.Contains(answer.Content[0].Text, "git commit") || strings.Contains(answer.Content[0].Text, "--abort") {
		t.Fatalf("answer = %+v", answer)
	}
	if res := writeWrappedTool(t, r.k, "test_write", nil); !res.IsError {
		t.Fatalf("write = %+v", res)
	}
	if got := r.read(t, alphaFile); !strings.Contains(got, "by the operator") {
		t.Fatalf("alpha = %q", got)
	}
	if _, err := gitx.ResolveCommit(r.k.Root, "MERGE_HEAD"); err != nil {
		t.Fatal(err)
	}
}

// The remote renamed the page; a later commit under the local name is seen.
func TestConflictReview_ACommitUnderTheOldNameDropsTheEdit(t *testing.T) {
	t.Parallel()
	const moved = "data/notes/gamma.md"
	d := newDivergedPages(t)
	d.remoteDo(t, func(clone string) { d.git(t, clone, "mv", alphaFile, moved) })
	d.detect(t)
	d.resolve(t, "notes/gamma", pageText("merged"))
	d.git(t, d.k.Root, "checkout", "-q", "--", ".")
	d.put(t, d.k.Root, alphaFile, pageText("local", "operator line"))
	d.git(t, d.k.Root, "commit", "-q", "-m", "operator", alphaFile)
	d.detect(t)
	list, _ := toolConflictsList(d.k).Handler(authLocalContext(), nil)
	if !strings.Contains(list.Content[0].Text, `"resolution_dropped":true`) {
		t.Fatalf("conflicts_list = %s", list.Content[0].Text)
	}
}

// A log git ignores is not forced into the repository.
func TestConflictReview_AnIgnoredLogStaysOut(t *testing.T) {
	t.Parallel()
	const logFile = "data/log.md"
	d := newDivergedPages(t)
	d.remoteDo(t, func(clone string) { d.git(t, clone, "rm", "-q", logFile) })
	d.git(t, d.k.Root, "rm", "-q", "--cached", logFile)
	d.git(t, d.k.Root, "commit", "-q", "-m", "untrack log")
	d.put(t, d.k.Root, ".git/info/exclude", logFile+"\n")
	d.detect(t)
	d.resolve(t, "notes/alpha", pageText("merged"))
	d.resolve(t, "notes/beta", pageText("merged"))
	if _, exists, err := gitx.ShowFileIfExists(d.bare, d.branch, logFile); err != nil || exists {
		t.Fatalf("log pushed: %v, %v", exists, err)
	}
}

// A kill between the commit and the write of log.md: the entry is not lost.
func TestConflictReview_AKillAfterTheCommit(t *testing.T) {
	d := newDivergedPages(t)
	d.detect(t)
	r := d.killedAtCommit(t)
	// The copy was taken as git was about to commit: commit what it staged.
	r.git(t, r.k.Root, "commit", "-q", "--no-edit")

	if res := writeWrappedTool(t, r.k, "test_write", nil); res.IsError {
		t.Fatalf("write = %+v", res)
	}
	flushPendingPush(r.k, "test")
	r.pushed(t, "data/log.md", "git_conflict_resolve: ")
}
