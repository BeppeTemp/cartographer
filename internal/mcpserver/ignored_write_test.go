package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// ignoredWriteKB is a committed KB with an expanded page, a flat one, a
// template and a .gitignore holding rules.
func ignoredWriteKB(t *testing.T, rules string) (*kb.KB, *Server) {
	t.Helper()
	k, _ := setupGitKB(t)
	s := New("0.1.0-test")
	RegisterKBTools(s, k, Deps{BundleFS: skillbundle.FS})
	page := "---\ntype: Note\ntitle: Page\n---\n# Page\n\n[[anchor]]\n"
	for rel, content := range map[string]string{
		"data/test/flat.md":        page,
		"data/test/exp/index.md":   page,
		"data/test/exp/child.md":   page,
		"data/test/col/index.md":   page,
		"data/archive/_archive.md": "---\ntype: Archive\ntitle: Archive\n---\n# Archive\n",
		"templates/note.md":        "---\ntype: Note\ntitle: Templated\n---\n# Templated\n",
		".gitignore":               rules,
	} {
		path := filepath.Join(k.Root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := k.CommitOpAs("test: seed", "", ""); err != nil {
		t.Fatal(err)
	}
	return k, s
}

func treeStatus(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "--ignored", "--untracked-files=all", "--", ".", ":!.cartographer*").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// AC-ignored-path-writes-4
func TestToolsRefuseAnIgnoredPath(t *testing.T) {
	t.Parallel()
	const note = `"frontmatter":{"type":"Note","title":"Uno"},"body":"# Uno\n\n[[anchor]]\n"`
	k, s := ignoredWriteKB(t, "build/\n*.log\n/secrets/\n/data/archive/flat.md\n/data/test/col.md\n/skills/cartographer-cli/\n/data/test/new/index.md\n")
	for name, tc := range map[string]struct{ tool, args string }{
		"concept_write":       {"concept_write", `{"id":"build/uno",` + note + `}`},
		"concept_new":         {"concept_new", `{"template":"note","id":"build/uno"}`},
		"concept_batch":       {"concept_batch", `{"operations":[{"op":"write","id":"test/good",` + note + `},{"op":"write","id":"build/uno",` + note + `}]}`},
		"map_create":          {"map_create", `{"name":"build","title":"Build"}`},
		"asset_write":         {"asset_write", `{"concept_id":"test/exp","path":"server.log","content":"x"}`},
		"artifact_write":      {"artifact_write", `{"path":"skills/build/SKILL.md","content":"---\nname: build\ndescription: Builds.\n---\n# Build\n"}`},
		"skill_install":       {"skill_install", `{"name":"cartographer-cli"}`},
		"secret_set":          {"secret_set", `{"path":"secrets/app.sops.yaml","key":"/a","value":"v"}`},
		"concept_move flat":   {"concept_move", `{"source_id":"test/flat","target_id":"build/flat"}`},
		"concept_move stub":   {"concept_move", `{"source_id":"test/flat","target_id":"test/new/flat"}`},
		"concept_move folder": {"concept_move", `{"source_id":"test/exp","target_id":"build/exp"}`},
		"concept_archive":     {"concept_archive", fmt.Sprintf(`{"id":"test/flat","if_match":%q}`, pageHash(t, s, "test/flat"))},
		"concept_collapse":    {"concept_collapse", fmt.Sprintf(`{"id":"test/col","if_match":%q}`, pageHash(t, s, "test/col"))},
	} {
		// Not parallel: the cases share the tree they must leave alone.
		t.Run(name, func(t *testing.T) {
			head, err := gitx.HeadSHA(k.Root)
			if err != nil {
				t.Fatal(err)
			}
			before := treeStatus(t, k.Root)
			res := callTool(t, s, tc.tool, tc.args)
			if !res.IsError || !strings.Contains(resultText(res), "ignored_path") {
				t.Fatalf("result = %+v, want an ignored_path error", res)
			}
			if strings.Contains(resultText(res), "write target") {
				t.Errorf("refused in the apply pass, not before the first write: %s", resultText(res))
			}
			if now, _ := gitx.HeadSHA(k.Root); now != head {
				t.Error("HEAD moved")
			}
			if after := treeStatus(t, k.Root); after != before {
				t.Errorf("tree changed:\nbefore %s\nafter %s", before, after)
			}
		})
	}
}

// AC-ignored-path-writes-5
func TestMoveOfAnExpandedPageTakesItsJunkAlong(t *testing.T) {
	t.Parallel()
	k, s := ignoredWriteKB(t, ".DS_Store\n")
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "test", "exp", ".DS_Store"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := callTool(t, s, "concept_move", `{"source_id":"test/exp","target_id":"test/moved"}`)
	if res.IsError {
		t.Fatalf("concept_move: %s", resultText(res))
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "test", "moved", ".DS_Store")); err != nil {
		t.Errorf("the junk did not move along: %v", err)
	}
}

// AC-ignored-path-writes-4: a page the source already ignores, or a linker
// elsewhere, is refused before the rename when the move would rewrite it.
func TestMoveRefusesToRewriteAnIgnoredPageBeforeMoving(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		page, content, target string
	}{
		"child linking the parent":   {"test/exp/draft.md", "[[test/exp]]", "test/moved"},
		"child with a relative link": {"test/exp/draft.md", "[flat](../flat.md)", "archive/exp"},
		"child citing the parent":    {"test/exp/draft.md", "", "test/moved"},
		"page outside the folder":    {"test/draft.md", "[[test/exp]]", "test/moved"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k, s := ignoredWriteKB(t, "draft.md\n")
			fm := "type: Note\ntitle: Draft\n"
			if tc.content == "" {
				fm += "superseded_by: test/exp\n"
			}
			page := filepath.Join(k.DataRoot(), filepath.FromSlash(tc.page))
			if err := os.WriteFile(page, []byte("---\n"+fm+"---\n# Draft\n\n"+tc.content+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			before := treeStatus(t, k.Root)
			res := callTool(t, s, "concept_move", fmt.Sprintf(`{"source_id":"test/exp","target_id":%q}`, tc.target))
			if !res.IsError || !strings.Contains(resultText(res), "ignored_path") {
				t.Fatalf("result = %s, want an ignored_path error", resultText(res))
			}
			if strings.Contains(resultText(res), "applied") {
				t.Errorf("refused after the move, not before: %s", resultText(res))
			}
			if after := treeStatus(t, k.Root); after != before {
				t.Errorf("tree changed:\nbefore %s\nafter %s", before, after)
			}
		})
	}
}

// AC-ignored-path-writes-5: an ignored page with nothing to rewrite moves along.
func TestMoveOfAnExpandedPageTakesAnUntouchedIgnoredPageAlong(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"no links":                         "",
		"relative link to a co-moved page": "[i](index.md) [c](draft.md)",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k, s := ignoredWriteKB(t, "draft.md\n")
			page := filepath.Join(k.DataRoot(), "test", "exp", "draft.md")
			if err := os.WriteFile(page, []byte("---\ntype: Note\ntitle: Draft\n---\n# Draft\n\n"+content+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			res := callTool(t, s, "concept_move", `{"source_id":"test/exp","target_id":"test/moved"}`)
			if res.IsError {
				t.Fatalf("concept_move: %s", resultText(res))
			}
		})
	}
}

// AC-ignored-path-writes-4: a linker git ignores is refused before the parent is
// written and the satellite, which may never have been committed, is deleted.
func TestMergeRefusesAnIgnoredLinkerBeforeDeletingTheSatellite(t *testing.T) {
	t.Parallel()
	for name, link := range map[string]string{
		"link":     "[[test/exp/draft-a]]",
		"relation": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k, s := ignoredWriteKB(t, "draft-*\n")
			fm := "type: Note\ntitle: Draft\n"
			if link == "" {
				fm += "superseded_by: test/exp/draft-a\n"
			}
			for rel, content := range map[string]string{
				"test/exp/draft-a.md": "---\ntype: Note\ntitle: A\n---\n# A\n\nonly copy\n",
				"test/draft-b.md":     "---\n" + fm + "---\n# B\n\n" + link + "\n",
			} {
				if err := os.WriteFile(filepath.Join(k.DataRoot(), filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			before := treeStatus(t, k.Root)
			parent := pageHash(t, s, "test/exp")
			res := callTool(t, s, "concept_merge", fmt.Sprintf(`{"satellite_id":"test/exp/draft-a","if_match":%q}`, pageHash(t, s, "test/exp/draft-a")))
			if !res.IsError || !strings.Contains(resultText(res), "ignored_path") {
				t.Fatalf("result = %s, want an ignored_path error", resultText(res))
			}
			if pageHash(t, s, "test/exp") != parent {
				t.Error("parent changed")
			}
			if _, err := os.Stat(filepath.Join(k.DataRoot(), "test", "exp", "draft-a.md")); err != nil {
				t.Errorf("satellite lost: %v", err)
			}
			if after := treeStatus(t, k.Root); after != before {
				t.Errorf("tree changed:\nbefore %s\nafter %s", before, after)
			}
		})
	}
}

// AC-ignored-path-writes-4: on a tree that was not clean gitWrap restores
// nothing, so the archive is refused before the status is written.
func TestArchiveRefusesBeforeWritingTheStatus(t *testing.T) {
	t.Parallel()
	k, s := ignoredWriteKB(t, "/data/archive/flat.md\n")
	// An uncommitted edit that the "external changes" commit cannot take: the
	// tree stays dirty, and gitWrap restores nothing.
	for rel, content := range map[string]string{".gitignore": "/data/archive/flat.md\n# edited\n", ".git/index.lock": ""} {
		if err := os.WriteFile(filepath.Join(k.Root, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	page := filepath.Join(k.DataRoot(), "test", "flat.md")
	before, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	res := callTool(t, s, "concept_archive", fmt.Sprintf(`{"id":"test/flat","if_match":%q}`, pageHash(t, s, "test/flat")))
	if !res.IsError || !strings.Contains(resultText(res), "ignored_path") {
		t.Fatalf("result = %s, want an ignored_path error", resultText(res))
	}
	after, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("source page changed:\n%s", after)
	}
}

// A co-moved page that does not parse is not rebased: its relative link to a
// page the same call moves is resolved from where it is now, and refused.
func TestMoveRefusesToBreakALinkOfAnUnparsedCoMovedPage(t *testing.T) {
	t.Parallel()
	k, s := ignoredWriteKB(t, "build/\n")
	broken := filepath.Join(k.DataRoot(), "test", "exp", "broken.md")
	if err := os.WriteFile(broken, []byte("---\ntype: [\n---\n# Broken\n\n[flat](../flat.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("test: broken page", "", ""); err != nil {
		t.Fatal(err)
	}
	before := treeStatus(t, k.Root)
	res := callTool(t, s, "concept_move", `{"moves":[{"source_id":"test/exp","target_id":"archive/exp"},{"source_id":"test/flat","target_id":"test/renamed"}]}`)
	if !res.IsError || !strings.Contains(resultText(res), "frontmatter does not parse") {
		t.Fatalf("result = %s, want the unparsed linker refusal", resultText(res))
	}
	if after := treeStatus(t, k.Root); after != before {
		t.Errorf("tree changed:\nbefore %s\nafter %s", before, after)
	}
}

// git's own message can name files of the server: it stays in the log.
func TestMoveCheckKeepsGitOutputOutOfTheAnswer(t *testing.T) {
	t.Parallel()
	k, _ := ignoredWriteKB(t, "build/\n")
	source, err := k.LocateConcept("test/exp")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.Root, ".git", "index"), []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = moveTargets(k, source, source)
	if err == nil || strings.Contains(err.Error(), "fatal") || strings.Contains(err.Error(), "check-ignore") {
		t.Fatalf("err = %v, want a refusal without git's output", err)
	}
}

// One git process judges a whole batch, so the refusal can count its pages.
func TestBatchChecksIgnoredPathsWithOneProcess(t *testing.T) {
	t.Parallel()
	_, s := ignoredWriteKB(t, "build/\n")
	ops := make([]map[string]any, 50)
	for i := range ops {
		ops[i] = map[string]any{"op": "write", "id": fmt.Sprintf("build/p%02d", i),
			"frontmatter": map[string]any{"type": "Note", "title": "P"}, "body": "# P\n\n[[anchor]]\n"}
	}
	args, err := json.Marshal(map[string]any{"operations": ops})
	if err != nil {
		t.Fatal(err)
	}
	res := callTool(t, s, "concept_batch", string(args))
	if !res.IsError || !strings.Contains(resultText(res), "data/build/p00.md (and 49 more)") {
		t.Fatalf("result = %s", resultText(res))
	}
}

// AC-ignored-path-writes-4: a linker that cannot be rewritten fails the merge
// after the delete, so it is refused before the first write.
func TestMergeRefusesAnUnparsedLinkerBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	k, s := ignoredWriteKB(t, "draft-*\n")
	for rel, content := range map[string]string{
		"test/exp/sat.md": "---\ntype: Note\ntitle: Sat\n---\n# Sat\n",
		"test/broken.md":  "---\ntype: [\n---\n# B\n\n[[test/exp/sat]]\n",
	} {
		if err := os.WriteFile(filepath.Join(k.DataRoot(), filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := k.CommitOpAs("test: linker", "", ""); err != nil {
		t.Fatal(err)
	}
	before := treeStatus(t, k.Root)
	parent := pageHash(t, s, "test/exp")
	res := callTool(t, s, "concept_merge", fmt.Sprintf(`{"satellite_id":"test/exp/sat","if_match":%q}`, pageHash(t, s, "test/exp/sat")))
	if !res.IsError || !strings.Contains(resultText(res), unparsedLinkersRefusal+"test/broken (") {
		t.Fatalf("result = %s, want the unparsed linker refusal", resultText(res))
	}
	if pageHash(t, s, "test/exp") != parent {
		t.Error("parent changed")
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "test", "exp", "sat.md")); err != nil {
		t.Errorf("satellite lost: %v", err)
	}
	if after := treeStatus(t, k.Root); after != before {
		t.Errorf("tree changed:\nbefore %s\nafter %s", before, after)
	}
}

// AC-ignored-path-writes-4: the linkers a transfer rewrites in the source are
// checked before the target is written.
func TestTransferRefusesAnIgnoredLinkerBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	xferWrite(t, f.a, "notes/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n")
	if err := os.WriteFile(filepath.Join(f.a.Root, ".gitignore"), []byte("draft-*\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	xferCommit(t, f.a)
	linker := "---\ntype: Note\ntitle: D\n---\nSee [[notes/a]].\n"
	xferWrite(t, f.a, "notes/draft-one.md", linker)
	xferWrite(t, f.b, "wiki/keep.md", "---\ntype: Note\ntitle: Keep\n---\nkeep\n")
	xferCommit(t, f.b)
	headA, headB := xferHead(t, f.a), xferHead(t, f.b)

	res := f.transfer(t, flatMoves)
	if !res.IsError || !strings.Contains(xferText(res), "ignored_path: data/notes/draft-one.md") || strings.Contains(xferText(res), "target step") {
		t.Fatalf("result = %s", xferText(res))
	}
	if xferHead(t, f.a) != headA || xferHead(t, f.b) != headB {
		t.Error("a KB got a commit")
	}
	if got, err := os.ReadFile(filepath.Join(f.a.DataRoot(), "notes", "draft-one.md")); err != nil || string(got) != linker {
		t.Errorf("linker = %q, %v", got, err)
	}
}

// AC-ignored-path-writes-4: one ignored page refuses the whole rewrite.
func TestCrossLinkRewriteRefusesAnIgnoredPageBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t, moveRigOpts{})
	b := r.kbs["kb-b"]
	if err := os.WriteFile(filepath.Join(b.Root, ".gitignore"), []byte("viaalias.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, b, "rm", "-q", "--cached", "data/viaalias.md")
	gitOut(t, b, "add", ".gitignore")
	gitOut(t, b, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "untrack")
	before := pageBody(t, b, "page")
	// The handler alone: gitWrap's restore would hide a page written first.
	res, err := toolCrossLinkRewrite(b).Handler(authLocalContext(),
		json.RawMessage(`{"retargets":[{"from_kb":"kb-a","from_id":"ops/zzold","to_kb":"kb-a","to_id":"ops/zznew"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(resultText(res), "ignored_path: data/viaalias.md") {
		t.Fatalf("result = %s", resultText(res))
	}
	if got := pageBody(t, b, "page"); got != before {
		t.Errorf("page was rewritten: %q", got)
	}
}
