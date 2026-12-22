package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// moved marks a rev that is in neither HEAD's history nor an open conflict.
const moved = "\x00moved"

// #2909: during a conflict, concept_read with rev set to a side of it reads the
// page in that commit (the remote one is not in HEAD's history, and answered
// with the common base); any other rev outside HEAD's history is not found, and
// a partial reader gets nothing more than before.
func TestConceptReadAtRevOfOpenConflict(t *testing.T) {
	t.Parallel()
	const file, id = "data/ops/alpha.md", "ops/alpha"
	for _, deletedIn := range []string{"", "remote", "local", "renamed"} {
		t.Run("deleted in "+cmp.Or(deletedIn, "neither"), func(t *testing.T) {
			t.Parallel()
			k, bare := setupGitKBWithRemote(t)
			k.SyncInWindow = 0
			abs := filepath.Join(k.Root, filepath.FromSlash(file))
			write := func(text, message string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					t.Fatal(err)
				}
				var err error
				if text == "" {
					err = os.Remove(abs)
				} else {
					err = os.WriteFile(abs, []byte(pageText(text)), 0o644)
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err := k.CommitOpAs(message, "", ""); err != nil {
					t.Fatal(err)
				}
			}
			write("base", "base")
			if err := k.SyncOut(); err != nil {
				t.Fatal(err)
			}
			branch, _ := gitx.Branch(k.Root)
			text := map[string]string{"local": "local", "remote": "remote"}
			text[deletedIn] = ""
			switch deletedIn {
			case "remote":
				pushRemoteDelete(t, bare, branch, file)
			case "renamed": // on the remote: the id is gone from that side
				text["remote"] = ""
				pushRemoteRename(t, bare, branch, file, "data/ops/beta.md", pageText("unrelated", "entirely", "other", "words", "here"))
			default:
				pushRemoteFile(t, bare, branch, file, pageText("remote"), "remote change")
			}
			write(text["local"], "local change")
			if res := writeWrappedTool(t, k, "test_write", nil); !res.IsError {
				t.Fatalf("write = %+v, want a conflict refusal", res)
			}
			cs, err := k.ListConflicts()
			if err != nil || len(cs) == 0 {
				t.Fatalf("conflicts = %+v, %v", cs, err)
			}
			read := func(ctx context.Context, rev string) ToolResult {
				t.Helper()
				args, _ := json.Marshal(map[string]any{"id": id, "rev": rev, "with_content": true})
				r, err := toolConceptRead(k, nil).Handler(ctx, args)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			check := func(rev, want string) {
				t.Helper()
				r := read(authLocalContext(), rev)
				got := r.Content[0].Text
				if want == moved {
					if !r.IsError || !strings.Contains(got, "nor a side of an open conflict") {
						t.Errorf("rev %s = %s, want no side", rev, got)
					}
					return
				}
				if want == "" {
					if !r.IsError || !strings.Contains(got, "not found at rev") {
						t.Errorf("rev %s = %s, want not found", rev, got)
					}
					return
				}
				var out struct{ Content, Rev string }
				if r.IsError || json.Unmarshal([]byte(got), &out) != nil || out.Content != pageText(want) || out.Rev != rev {
					t.Errorf("rev %s = %s, want %q", rev, got, want)
				}
			}
			partial := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: kbName(k), Maps: []string{"ops"}}}})
			check(cs[0].RemoteSHA, text["remote"])
			check(strings.ToUpper(cs[0].RemoteSHA[:8]), text["remote"])
			check(cs[0].LocalSHA, text["local"])
			if r := read(partial, cs[0].RemoteSHA); !r.IsError || !strings.Contains(r.Content[0].Text, "not found at rev") {
				t.Errorf("partial reader, remote side = %s", r.Content[0].Text)
			}
			if r := read(partial, cs[0].LocalSHA); r.IsError != (deletedIn == "local") {
				t.Errorf("partial reader, local side = %s", r.Content[0].Text)
			}

			// A later remote commit, fetched and in no conflict record.
			pushRemoteFile(t, bare, branch, file, pageText("later"), "later remote change")
			if out, err := exec.Command("git", "-C", k.Root, "fetch", "origin").CombinedOutput(); err != nil {
				t.Fatalf("fetch: %v\n%s", err, out)
			}
			later, err := exec.Command("git", "-C", k.Root, "rev-parse", "origin/"+branch).Output()
			if err != nil {
				t.Fatal(err)
			}
			check(strings.TrimSpace(string(later)), moved)
			check(strings.Repeat("0", 40), moved)

			// Resolved with the side that has the page: both sides are now in
			// HEAD's history, which drops the one the merge discarded from the
			// log of the path, and each still reads as its own commit.
			keep := "ours"
			if deletedIn == "local" || deletedIn == "renamed" {
				keep = "theirs"
			}
			// The last resolution syncs, sees the later change and asks for the
			// page again (#2910): a second round settles it.
			open := cs
			for round := 0; round < 2 && len(open) > 0; round++ {
				for _, c := range open {
					args, _ := json.Marshal(map[string]string{"concept_id": c.ConceptID, "strategy": keep})
					if r, err := toolGitConflictResolve(k).Handler(authLocalContext(), args); err != nil || r.IsError {
						t.Fatalf("resolve %s of %+v = %+v, %v", c.ConceptID, open, r, err)
					}
				}
				if open, err = k.ListConflicts(); err != nil {
					t.Fatal(err)
				}
			}
			if left, err := k.ListConflicts(); err != nil || len(left) != 0 {
				t.Fatalf("conflicts after resolve = %+v, %v", left, err)
			}
			check(cs[0].RemoteSHA, text["remote"])
			check(cs[0].LocalSHA, text["local"])

			// The map-limited reader goes by the history: where that names
			// another version than the commit holds, it gets nothing.
			for _, side := range []struct{ sha, want string }{{cs[0].RemoteSHA, text["remote"]}, {cs[0].LocalSHA, text["local"]}} {
				r := read(partial, side.sha)
				var out struct{ Content string }
				notFound := r.IsError && strings.Contains(r.Content[0].Text, "not found at rev")
				same := !r.IsError && side.want != "" && json.Unmarshal([]byte(r.Content[0].Text), &out) == nil && out.Content == pageText(side.want)
				if !notFound && !same {
					t.Errorf("partial reader after resolve, rev %s = %s", side.sha, r.Content[0].Text)
				}
				if deletedIn == "" && side.sha == cs[0].RemoteSHA && !notFound {
					t.Errorf("partial reader, discarded side = %s, want not found", r.Content[0].Text)
				}
			}
		})
	}
}

// pushRemoteDelete removes a file in a clone of bare and pushes.
func pushRemoteDelete(t *testing.T, bare, branch, path string) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	for _, args := range [][]string{
		{"clone", "-b", branch, bare, clone},
		{"-C", clone, "rm", path},
		{"-C", clone, "-c", "user.email=test@test", "-c", "user.name=test", "commit", "-m", "remote delete"},
		{"-C", clone, "push", "origin", branch},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

// #2909: the page read at a rev is the one that commit holds under the id, also
// when the id was moved away and reused since; a rename is still followed for a
// rev where the page had its old name, and a damaged repository is an error.
func TestConceptReadAtRevOfReusedID(t *testing.T) {
	t.Parallel()
	c := newChangesLinksKB(t)
	rev := func(ref string) string {
		t.Helper()
		out, err := exec.Command("git", "-C", c.k.Root, "rev-parse", ref).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	c.write("ops/page", "first page\n")
	c.commit(true)
	before := rev("HEAD")
	c.rename("ops/page", "ops/moved")
	c.commitMsg("concept_move: ops/page -> ops/moved")
	between := rev("HEAD")
	c.write("ops/page", "second page\n")
	c.commit(true)

	for _, tc := range []struct{ id, at, want string }{
		{"ops/page", before, "first page"},
		{"ops/moved", before, "first page"},
		{"ops/moved", between, "first page"},
		{"ops/page", between, ""},
		{"ops/page", rev("HEAD"), "second page"},
	} {
		got, res := c.read(`{"id":"` + tc.id + `","rev":"` + tc.at + `"}`)
		if tc.want == "" {
			if !res.IsError || !strings.Contains(res.Content[0].Text, "not found at rev") {
				t.Errorf("%s at %s = %+v, want not found", tc.id, tc.at, res)
			}
		} else if res.IsError || !strings.Contains(got["body"].(string), tc.want) {
			t.Errorf("%s at %s = %+v, want %q", tc.id, tc.at, res, tc.want)
		}
	}

	blob := rev(before + ":data/ops/page.md")
	if err := os.Remove(filepath.Join(c.k.Root, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if _, res := c.read(`{"id":"ops/page","rev":"` + before + `"}`); !res.IsError || strings.Contains(res.Content[0].Text, "not found") || strings.Contains(res.Content[0].Text, c.k.Root) {
		t.Errorf("missing object = %+v, want an error naming no host path", res)
	}
}

// #2909: a map-limited reader still reads the older versions the history names,
// at a commit of another page and across a rename included.
func TestConceptReadAtRevMapLimitedReader(t *testing.T) {
	t.Parallel()
	c := newChangesLinksKB(t)
	rev := func() string {
		t.Helper()
		sha, err := gitx.HeadSHA(c.k.Root)
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	c.write("ops/page", "version one\n")
	c.commit(true)
	one := rev()
	c.write("ops/page", "version two\n")
	c.commit(true)
	c.write("ops/other", "another page\n")
	c.commit(true)
	other := rev()
	c.rename("ops/page", "ops/moved")
	c.commitMsg("concept_move: ops/page -> ops/moved")

	for _, tc := range []struct{ id, at, want string }{
		{"ops/moved", one, "version one"},
		{"ops/moved", one[:8], "version one"},
		{"ops/moved", other, "version two"},
	} {
		res := c.s.callTool(opsOnlyCtx(), "concept_read", json.RawMessage(`{"id":"`+tc.id+`","rev":"`+tc.at+`"}`))
		if res.IsError || !strings.Contains(res.Content[0].Text, tc.want) {
			t.Errorf("%s at %s = %+v, want %q", tc.id, tc.at, res, tc.want)
		}
	}
}

// #2916: a side that moved before it was read was answered as a page that side
// had deleted, and the conflict resolved without its text.
func TestConceptReadAtRevOfMovedSide(t *testing.T) {
	t.Parallel()
	d := newDivergedPages(t)
	d.detect(t)
	old, err := d.k.ListConflicts()
	if err != nil || len(old) == 0 {
		t.Fatalf("conflicts = %+v, %v", old, err)
	}
	pushRemoteFile(t, d.bare, d.branch, alphaFile, pageText("remote two"), "remote moves")
	d.detect(t)
	read := func(ctx context.Context) string {
		t.Helper()
		args, _ := json.Marshal(map[string]any{"id": "notes/alpha", "rev": old[0].RemoteSHA})
		r, err := toolConceptRead(d.k, nil).Handler(ctx, args)
		if err != nil || !r.IsError {
			t.Fatalf("read = %+v, %v, want an error", r, err)
		}
		return r.Content[0].Text
	}
	if got := read(authLocalContext()); !strings.Contains(got, "nor a side of an open conflict") ||
		!strings.Contains(got, "call conflicts_list again") || strings.Contains(got, "not found") {
		t.Errorf("whole-KB reader = %q", got)
	}
	partial := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: kbName(d.k), Maps: []string{"notes"}}}})
	if got, want := read(partial), `concept_read "notes/alpha": not found at rev `+old[0].RemoteSHA; got != want {
		t.Errorf("partial reader = %q, want %q", got, want)
	}

	// A damaged commit is git's failure, not an absence. The fetched objects
	// of so small a history are loose.
	object := filepath.Join(d.k.Root, ".git", "objects", old[0].RemoteSHA[:2], old[0].RemoteSHA[2:])
	if err := os.Chmod(object, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(object, []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := read(authLocalContext()); !strings.Contains(got, "cannot read rev") || strings.Contains(got, d.k.Root) {
		t.Errorf("damaged commit = %q", got)
	}
}
