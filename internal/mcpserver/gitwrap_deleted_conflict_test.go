package mcpserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// #2900: a file one side deleted and the other changed is resolved with either
// side, for a page and for an artifact; conflicts_list says which side deletes
// and the answer names what was deleted.
// AC-conflict-deleted-side-5
func TestGitWrap_DeleteModifyConflictTakesTheSideThatDeleted(t *testing.T) {
	t.Parallel()
	const pageFile, skill = "data/notes/alpha.md", "skills/x/SKILL.md"
	for _, tc := range []struct{ file, id string }{{pageFile, "notes/alpha"}, {skill, skill}} {
		for _, strategy := range []string{"ours", "theirs"} {
			t.Run(tc.id+"/"+strategy, func(t *testing.T) {
				t.Parallel()
				k, bare := setupGitKBWithRemote(t)
				k.SyncInWindow = 0
				abs := filepath.Join(k.Root, filepath.FromSlash(tc.file))
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(abs, []byte(pageText("base")), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := k.CommitOpAs("base", "", ""); err != nil {
					t.Fatal(err)
				}
				if err := k.SyncOut(); err != nil {
					t.Fatal(err)
				}
				branch, _ := gitx.Branch(k.Root)
				pushRemoteFile(t, bare, branch, tc.file, pageText("remote"), "remote change")
				if err := os.Remove(abs); err != nil {
					t.Fatal(err)
				}
				if _, err := k.CommitOpAs("local delete", "", ""); err != nil {
					t.Fatal(err)
				}
				if res := writeWrappedTool(t, k, "test_write", nil); !res.IsError {
					t.Fatalf("write = %+v, want a conflict refusal", res)
				}
				list, _ := toolConflictsList(k).Handler(authLocalContext(), nil)
				if text := list.Content[0].Text; !strings.Contains(text, `"deleted_in":"local"`) || !strings.Contains(text, "ours deletes it") {
					t.Fatalf("conflicts_list = %s", text)
				}
				args, _ := json.Marshal(map[string]string{"concept_id": tc.id, "strategy": strategy})
				r, err := toolGitConflictResolve(k).Handler(authLocalContext(), args)
				if err != nil || r.IsError {
					t.Fatalf("resolve = %+v, %v", r, err)
				}
				deleted := strategy == "ours"
				if got := strings.Contains(r.Content[0].Text, `"`+tc.id+`" was deleted`); got != deleted {
					t.Errorf("answer = %q", r.Content[0].Text)
				}
				_, onRemote, err := gitx.ShowFileIfExists(bare, branch, tc.file)
				if err != nil || onRemote == deleted {
					t.Errorf("pushed file present = %v, %v; want %v", onRemote, err, !deleted)
				}
				if res := writeWrappedTool(t, k, "test_write_again", nil); res.IsError {
					t.Fatalf("write after resolve: %+v", res)
				}
			})
		}
	}
}

// A page renamed on one side and edited on both is registered under the new
// path: the other side never had it, which is no deletion, and its strategy is
// refused instead of losing both pages.
func TestGitWrap_RenamedPageIsNotReadAsDeleted(t *testing.T) {
	t.Parallel()
	const from, to = "data/notes/alpha.md", "data/notes/beta.md"
	text := func(first string) string { return pageText(first, "one", "two", "three", "four", "five", "six") }
	for _, tc := range []struct{ renamer, refused, other string }{
		{"local", "theirs", "ours"},
		{"remote", "ours", "theirs"},
	} {
		t.Run(tc.renamer+" renames", func(t *testing.T) {
			t.Parallel()
			k, bare := setupGitKBWithRemote(t)
			k.SyncInWindow = 0
			abs := func(rel string) string { return filepath.Join(k.Root, filepath.FromSlash(rel)) }
			commit := func(rel, content, message string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(abs(rel)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(abs(rel), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := k.CommitOpAs(message, "", ""); err != nil {
					t.Fatal(err)
				}
			}
			commit(from, text("base"), "base")
			if err := k.SyncOut(); err != nil {
				t.Fatal(err)
			}
			branch, _ := gitx.Branch(k.Root)
			if tc.renamer == "local" {
				pushRemoteFile(t, bare, branch, from, text("remote"), "remote edit")
				if err := os.Remove(abs(from)); err != nil {
					t.Fatal(err)
				}
				commit(to, text("local"), "local rename")
			} else {
				pushRemoteRename(t, bare, branch, from, to, text("remote"))
				commit(from, text("local"), "local edit")
			}
			if res := writeWrappedTool(t, k, "test_write", nil); !res.IsError {
				t.Fatalf("write = %+v, want a conflict refusal", res)
			}
			list, _ := toolConflictsList(k).Handler(authLocalContext(), nil)
			if got := list.Content[0].Text; !strings.Contains(got, `"notes/beta"`) || strings.Contains(got, "deleted_in") {
				t.Fatalf("conflicts_list = %s", got)
			}
			resolve := func(strategy string) ToolResult {
				args, _ := json.Marshal(map[string]string{"concept_id": "notes/beta", "strategy": strategy})
				r, err := toolGitConflictResolve(k).Handler(authLocalContext(), args)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			before := remoteCommitCount(t, bare, branch)
			r := resolve(tc.refused)
			if !r.IsError || !strings.Contains(r.Content[0].Text, to) || !strings.Contains(r.Content[0].Text, "strategy "+tc.other+", or edit") {
				t.Fatalf("resolve %s = %+v, want a refusal", tc.refused, r)
			}
			if got := remoteCommitCount(t, bare, branch); got != before {
				t.Errorf("remote commits = %s, want %s", got, before)
			}
			if cs, _ := k.ListConflicts(); len(cs) != 1 || cs[0].ResolutionStrategy != "" {
				t.Fatalf("registry = %+v, want the conflict open", cs)
			}
			if r := resolve(tc.other); r.IsError {
				t.Fatalf("resolve %s = %+v", tc.other, r)
			}
			if _, ok, err := gitx.ShowFileIfExists(bare, branch, to); err != nil || !ok {
				t.Errorf("%s on the remote = %v, %v", to, ok, err)
			}
		})
	}
}

// pushRemoteRename renames a file in a clone of bare, rewrites it and pushes.
func pushRemoteRename(t *testing.T, bare, branch, from, to, content string) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("clone", "-b", branch, bare, clone)
	run("-C", clone, "mv", from, to)
	if content != "" { // "" renames only, as for a folder
		if err := os.WriteFile(filepath.Join(clone, filepath.FromSlash(to)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("-C", clone, "add", to)
	run("-C", clone, "-c", "user.email=test@test", "-c", "user.name=test", "commit", "-m", "remote rename")
	run("-C", clone, "push", "origin", branch)
}

// A file added in a folder the other side renamed is registered at a path that
// neither side nor the merge base has: nothing was deleted, and either strategy
// keeps its one version.
func TestGitWrap_FileMovedByAFolderRenameIsKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ from, to, added, id string }{
		{"data/old", "data/new", "fresh.md", "new/fresh"},
		{"skills/old", "skills/new", "extra.md", "skills/new/extra.md"},
	} {
		for _, renamer := range []string{"local", "remote"} {
			for _, strategy := range []string{"ours", "theirs"} {
				t.Run(tc.id+"/"+renamer+" renames/"+strategy, func(t *testing.T) {
					t.Parallel()
					k, bare := setupGitKBWithRemote(t)
					k.SyncInWindow = 0
					abs := func(rel string) string { return filepath.Join(k.Root, filepath.FromSlash(rel)) }
					commit := func(message string) {
						t.Helper()
						if _, err := k.CommitOpAs(message, "", ""); err != nil {
							t.Fatal(err)
						}
					}
					write := func(rel, content string) {
						t.Helper()
						if err := os.MkdirAll(filepath.Dir(abs(rel)), 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(abs(rel), []byte(content), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					write(tc.from+"/keep.md", pageText("keep"))
					commit("base")
					if err := k.SyncOut(); err != nil {
						t.Fatal(err)
					}
					branch, _ := gitx.Branch(k.Root)
					added, want := tc.from+"/"+tc.added, pageText("added")
					if renamer == "local" {
						pushRemoteFile(t, bare, branch, added, want, "remote add")
						if err := os.Rename(abs(tc.from), abs(tc.to)); err != nil {
							t.Fatal(err)
						}
						commit("local rename")
					} else {
						pushRemoteRename(t, bare, branch, tc.from, tc.to, "")
						write(added, want)
						commit("local add")
					}
					if res := writeWrappedTool(t, k, "test_write", nil); !res.IsError {
						t.Fatalf("write = %+v, want a conflict refusal", res)
					}
					list, _ := toolConflictsList(k).Handler(authLocalContext(), nil)
					if got := list.Content[0].Text; !strings.Contains(got, `"`+tc.id+`"`) || strings.Contains(got, "deleted_in") {
						t.Fatalf("conflicts_list = %s", got)
					}
					args, _ := json.Marshal(map[string]string{"concept_id": tc.id, "strategy": strategy})
					r, err := toolGitConflictResolve(k).Handler(authLocalContext(), args)
					if err != nil || r.IsError || strings.Contains(r.Content[0].Text, "was deleted") {
						t.Fatalf("resolve = %+v, %v", r, err)
					}
					moved := tc.to + "/" + tc.added
					if got, ok, err := gitx.ShowFileIfExists(bare, branch, moved); err != nil || !ok || got != want {
						t.Errorf("%s on the remote = %q, %v, %v", moved, got, ok, err)
					}
					if _, ok, err := gitx.ShowFileIfExists(bare, branch, added); err != nil || ok {
						t.Errorf("%s still on the remote: %v, %v", added, ok, err)
					}
					if res := writeWrappedTool(t, k, "test_write_again", nil); res.IsError {
						t.Fatalf("write after resolve: %+v", res)
					}
				})
			}
		}
	}
}

// A file added in a folder the other side renamed, then moved elsewhere by a
// later commit: the rebase registers a path the final merge does not have, so
// there is nothing to choose and nothing was deleted.
func TestGitWrap_RegisteredPathTheMergeNoLongerHas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ from, to, added, moved, id string }{
		{"data/old", "data/new", "fresh.md", "data/else.md", "new/fresh"},
		{"skills/old", "skills/new", "extra.md", "skills/else.md", "skills/new/extra.md"},
	} {
		for _, strategy := range []string{"ours", "theirs"} {
			t.Run(tc.id+"/"+strategy, func(t *testing.T) {
				t.Parallel()
				k, bare := setupGitKBWithRemote(t)
				k.SyncInWindow = 0
				abs := func(rel string) string { return filepath.Join(k.Root, filepath.FromSlash(rel)) }
				commit := func(message string) {
					t.Helper()
					if _, err := k.CommitOpAs(message, "", ""); err != nil {
						t.Fatal(err)
					}
				}
				write := func(rel, content string) {
					t.Helper()
					if err := os.MkdirAll(filepath.Dir(abs(rel)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(abs(rel), []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				write(tc.from+"/keep.md", pageText("keep"))
				commit("base")
				if err := k.SyncOut(); err != nil {
					t.Fatal(err)
				}
				branch, _ := gitx.Branch(k.Root)
				pushRemoteRename(t, bare, branch, tc.from, tc.to, "")
				added, want := tc.from+"/"+tc.added, pageText("added")
				write(added, want)
				commit("local add")
				if err := os.Rename(abs(added), abs(tc.moved)); err != nil {
					t.Fatal(err)
				}
				commit("local move")
				if res := writeWrappedTool(t, k, "test_write", nil); !res.IsError {
					t.Fatalf("write = %+v, want a conflict refusal", res)
				}
				args, _ := json.Marshal(map[string]string{"concept_id": tc.id, "strategy": strategy})
				r, err := toolGitConflictResolve(k).Handler(authLocalContext(), args)
				if err != nil || r.IsError || strings.Contains(r.Content[0].Text, "was deleted") {
					t.Fatalf("resolve = %+v, %v", r, err)
				}
				if cs, _ := k.ListConflicts(); len(cs) != 0 {
					t.Errorf("registry = %+v", cs)
				}
				if got, ok, err := gitx.ShowFileIfExists(bare, branch, tc.moved); err != nil || !ok || got != want {
					t.Errorf("%s on the remote = %q, %v, %v", tc.moved, got, ok, err)
				}
				for _, gone := range []string{added, tc.to + "/" + tc.added} {
					if _, ok, err := gitx.ShowFileIfExists(bare, branch, gone); err != nil || ok {
						t.Errorf("%s on the remote: %v, %v", gone, ok, err)
					}
				}
				if res := writeWrappedTool(t, k, "test_write_again", nil); res.IsError {
					t.Fatalf("write after resolve: %+v", res)
				}
			})
		}
	}
}
