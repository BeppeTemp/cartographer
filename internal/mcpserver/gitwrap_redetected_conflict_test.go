package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// divergedPages is a KB whose alpha and beta pages conflict with the remote.
type divergedPages struct {
	k            *kb.KB
	bare, branch string
}

const alphaFile, betaFile = "data/notes/alpha.md", "data/notes/beta.md"

// pageText has a first line the two sides disagree on, and lines below it where
// a later remote change does not touch it.
func pageText(first string, added ...string) string {
	return "---\ntype: Note\ntitle: P\n---\n" + strings.Join(append([]string{first, "middle", "tail"}, added...), "\n\n") + "\n"
}

// shared are more pages of the common base, the same on both sides.
func newDivergedPages(t *testing.T, shared ...string) divergedPages {
	t.Helper()
	k, bare := setupGitKBWithRemote(t)
	k.SyncInWindow = 0
	write := func(msg, first string) {
		t.Helper()
		for _, rel := range []string{alphaFile, betaFile} {
			abs := filepath.Join(k.Root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, []byte(pageText(first)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := k.CommitOpAs(msg, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range shared {
		divergedPages{}.put(t, k.Root, rel, pageText("base"))
	}
	write("base pages", "base")
	if err := k.SyncOut(); err != nil {
		t.Fatalf("seed SyncOut: %v", err)
	}
	// A successful sync, so that a freshness window set later is in effect.
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("seed SyncIn: %v", err)
	}
	branch, _ := gitx.Branch(k.Root)
	pushRemoteFile(t, bare, branch, alphaFile, pageText("remote"), "remote alpha")
	pushRemoteFile(t, bare, branch, betaFile, pageText("remote"), "remote beta")
	write("local pages", "local")
	return divergedPages{k: k, bare: bare, branch: branch}
}

// detect runs a write, which finds (or finds again) the conflict.
func (d divergedPages) detect(t *testing.T) {
	t.Helper()
	if res := writeWrappedTool(t, d.k, "test_write", nil); !res.IsError {
		t.Fatalf("write = %+v, want a conflict refusal", res)
	}
}

// resolve records an edit resolution and returns the answer.
func (d divergedPages) resolve(t *testing.T, id, content string) string {
	t.Helper()
	args, err := json.Marshal(map[string]string{"concept_id": id, "strategy": "edit", "body": content})
	if err != nil {
		t.Fatal(err)
	}
	r, err := toolGitConflictResolve(d.k).Handler(authLocalContext(), args)
	if err != nil || r.IsError {
		t.Fatalf("resolve %s: %+v, %v", id, r, err)
	}
	return r.Content[0].Text
}

// refusedMerge resolves id and requires that nothing was merged, one conflict is
// pending and its resolution is reported dropped.
func (d divergedPages) refusedMerge(t *testing.T, id, dropped string) {
	t.Helper()
	head, _ := gitx.HeadSHA(d.k.Root)
	answer := d.resolve(t, id, pageText("merged"))
	for _, want := range []string{"1 conflict(s) still pending", `recorded for "` + dropped + `" was dropped because one of its versions changed`} {
		if !strings.Contains(answer, want) {
			t.Fatalf("answer = %q, want %q", answer, want)
		}
	}
	if after, _ := gitx.HeadSHA(d.k.Root); after != head {
		t.Fatalf("HEAD moved from %s to %s: something was merged", head, after)
	}
}

// finalized requires an empty registry and the paragraph in the pushed file.
func (d divergedPages) finalized(t *testing.T, file string) {
	t.Helper()
	if cs, _ := d.k.ListConflicts(); len(cs) != 0 {
		t.Fatalf("registry = %+v", cs)
	}
	got, err := gitx.ShowFile(d.bare, d.branch, file)
	if err != nil || !strings.Contains(got, "added paragraph") {
		t.Fatalf("pushed %s = %q, %v", file, got, err)
	}
}

// #2907: a resolution recorded while another conflict was open was applied to a
// newer remote version of the page, dropping the text that version added.
func TestGitWrap_RemoteChangeDropsTheRecordedResolution(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	d.resolve(t, "notes/alpha", pageText("merged"))
	pushRemoteFile(t, d.bare, d.branch, alphaFile, pageText("remote", "added paragraph"), "remote adds to alpha")
	d.detect(t)

	list, _ := toolConflictsList(d.k).Handler(authLocalContext(), nil)
	if !strings.Contains(list.Content[0].Text, `"resolution_dropped":true`) || !strings.Contains(list.Content[0].Text, "was dropped because one of its versions changed") {
		t.Fatalf("conflicts_list = %s", list.Content[0].Text)
	}
	d.refusedMerge(t, "notes/beta", "notes/alpha")
	d.resolve(t, "notes/alpha", pageText("merged", "added paragraph"))
	d.finalized(t, alphaFile)
}

// #2957: a page in conflict carries the server's "status: degraded" on disk; sent
// back as the edit body, it was committed as degraded.
// AC-conflict-resolution-finishes-6
func TestGitConflictResolve_EditDropsTheServersMarker(t *testing.T) {
	t.Parallel()
	page := func(line string) map[string]string {
		return map[string]string{alphaFile: "---\ntype: Note\ntitle: P\nstatus: active\n---\n" + line + "\n"}
	}
	d := newOffline(t, page("base"), page("remote"), page("local"))
	d.detect(t)
	marked := d.read(t, alphaFile)
	if !strings.Contains(marked, "status: degraded") {
		t.Fatalf("working copy = %q, want the marker", marked)
	}
	d.resolve(t, "notes/alpha", strings.Replace(marked, "local", "local and remote", 1))
	got, err := gitx.ShowFile(d.bare, d.branch, alphaFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"type: Note", "title: P", "status: active", "local and remote"} {
		if !strings.Contains(got, want) {
			t.Fatalf("pushed = %q, want %q", got, want)
		}
	}
	if strings.Contains(got, "degraded") {
		t.Fatalf("pushed = %q", got)
	}
}
