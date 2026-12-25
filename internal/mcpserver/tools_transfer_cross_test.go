package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

func (r moveRig) transfer(ctx context.Context, moves string) ToolResult {
	return r.multi.CallKB(ctx, "kb-a", "concept_transfer", json.RawMessage(`{"target_kb":"kb-b","moves":`+moves+`}`))
}

const transferOld = `[{"source_id":"ops/zzold","target_id":"ops/zznew"}]`

func transferCtx() context.Context {
	return perms(map[string]bool{"kb-a": true, "kb-b": true, "kb-c": true})
}

// AC-cross-kb-rewrite-10
func TestTransferRetargetsCrossLinks(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t, moveRigOpts{withC: true, withD: true})
	a, b, c := r.kbs["kb-a"], r.kbs["kb-b"], r.kbs["kb-c"]
	ba, bb, bc := commitCount(t, a), commitCount(t, b), commitCount(t, c)
	res := r.transfer(transferCtx(), transferOld)
	if res.IsError {
		t.Fatal(resultText(res))
	}
	if commitCount(t, a)-ba != 1 || commitCount(t, b)-bb != 2 || commitCount(t, c)-bc != 1 {
		t.Errorf("commits: kb-a +%d (want 1), kb-b +%d (want 2: the transfer and the rewrite), kb-c +%d (want 1)",
			commitCount(t, a)-ba, commitCount(t, b)-bb, commitCount(t, c)-bc)
	}
	if got := pageBody(t, c, "page"); !strings.HasSuffix(got, "---\nsee [[kb:kb-b/ops/zznew#s|l]]\n") {
		t.Errorf("kb-c page = %q", got)
	}
	if got := pageBody(t, c, "viaalias"); !strings.HasSuffix(got, "---\nsee [[kb:kb-b/ops/zznew]]\n") {
		t.Errorf("kb-c viaalias = %q", got)
	}
	if got := pageBody(t, b, "page"); !strings.HasSuffix(got, "---\nsee [[ops/zznew#s|l]]\n") {
		t.Errorf("kb-b page must hold the internal form: %q", got)
	}
	if !strings.Contains(pageBody(t, r.kbs["kb-d"], "page"), "kb:kb-a/ops/zzold") {
		t.Error("kb-d is not writable by the caller and must stay")
	}
	if strings.Contains(resultText(res), "kb-d") {
		t.Errorf("kb-d must not be named: %s", resultText(res))
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"source", "target", "moved"} {
		if out[key] == nil {
			t.Errorf("transfer result lost %q", key)
		}
	}
	ck := crossKB(t, res)
	if string(ck["rewritten"]) != `[{"kb":"kb-b","pages":2,"links":2},{"kb":"kb-c","pages":2,"links":2}]` {
		t.Errorf("rewritten = %s", ck["rewritten"])
	}
	if !strings.Contains(lastMessage(t, c), "Reason: "+crossRewriteReason) {
		t.Errorf("kb-c commit: %q", lastMessage(t, c))
	}
}

// AC-cross-kb-rewrite-11
func TestTransferPartialFailure(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t, moveRigOpts{withC: true})
	newCrossRewriteRig(t).put(t, r.kbs["kb-c"], "zbad", "---\ntype: [unclosed\n---\n[[kb:kb-a/ops/zzold]]\n")
	ba, bb := commitCount(t, r.kbs["kb-a"]), commitCount(t, r.kbs["kb-b"])
	res := r.transfer(transferCtx(), transferOld)
	if res.IsError {
		t.Fatalf("the transfer is committed, the result is not an error: %s", resultText(res))
	}
	if commitCount(t, r.kbs["kb-a"])-ba != 1 || commitCount(t, r.kbs["kb-b"])-bb < 1 {
		t.Error("both transfer commits must stay")
	}
	ck := crossKB(t, res)
	if !strings.Contains(string(ck["failed"]), `"kb":"kb-c"`) || ck["retry_retargets"] == nil {
		t.Errorf("cross_kb = %v", ck)
	}
	var out map[string]json.RawMessage
	json.Unmarshal([]byte(resultText(res)), &out)
	for _, key := range []string{"source", "target", "moved", "cross_kb"} {
		if out[key] == nil {
			t.Errorf("missing %q in %s", key, resultText(res))
		}
	}
}

// AC-cross-kb-rewrite-17
func TestTransferInternalizesSelfNamed(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t, moveRigOpts{})
	h := newCrossRewriteRig(t)
	h.put(t, r.kbs["kb-b"], "z", notePage+"z\n")
	h.put(t, r.kbs["kb-a"], "stay", notePage+"stays\n")
	h.put(t, r.kbs["kb-a"], "mv1", notePage+"[[kb:kb-b/z]] [[kb:kb-a/mv2]] [[kb:kb-a/stay]] [[kb:kb-b@host/q]]\n")
	h.put(t, r.kbs["kb-a"], "mv2", notePage+"two\n")
	res := r.transfer(transferCtx(), `[{"source_id":"mv1","target_id":"mv1"},{"source_id":"mv2","target_id":"mv2b"}]`)
	if res.IsError {
		t.Fatal(resultText(res))
	}
	got := pageBody(t, r.kbs["kb-b"], "mv1")
	if !strings.HasSuffix(got, "---\n[[z]] [[mv2b]] [[kb:kb-a/stay]] [[kb:kb-b@host/q]]\n") {
		t.Errorf("moved page = %q", got)
	}
	if strings.Contains(got, "[[kb:kb-b/") {
		t.Error("a self-named link landed in kb-b")
	}
	// Inside the transfer's own commit: the page was already right there.
	k := r.kbs["kb-b"]
	sha := gitOut(t, k, "log", "--format=%H", "--grep=^concept_transfer", "-n", "1")
	rel, err := filepath.Rel(k.Root, filepath.Join(k.DataRoot(), "mv1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if at := gitOut(t, k, "show", sha+":"+filepath.ToSlash(rel)); !strings.Contains(at, "[[z]] [[mv2b]]") {
		t.Errorf("the transfer's own commit holds %q", at)
	}
}

// keepLinksRig is kb-a and kb-b mounted, with the given pages in kb-a.
func keepLinksRig(t *testing.T, pages map[string]string) moveRig {
	t.Helper()
	r := newMoveRig(t, moveRigOpts{noLinks: true})
	for rel, content := range pages {
		xferWrite(t, r.kbs["kb-a"], rel, content)
	}
	xferCommit(t, r.kbs["kb-a"])
	return r
}

// noBrokenCross fails when a whole-KB lint of name reports a broken link, cross or internal.
func (r moveRig) noBrokenCross(t *testing.T, name string) {
	t.Helper()
	res := r.multi.CallKB(transferCtx(), name, "lint", json.RawMessage(`{}`))
	if res.IsError || strings.Contains(resultText(res), "broken_cross_kb_link") || strings.Contains(resultText(res), "broken_link") {
		t.Errorf("lint of %s: %s", name, resultText(res))
	}
}

// AC-transfer-keeps-links-3
func TestTransferKeepsLinksInSource(t *testing.T) {
	t.Parallel()
	for name, ctx := range map[string]context.Context{
		"whole KB": transferCtx(),
		"slot-scoped target writer": principal(auth.Permission{KB: "kb-a", Write: true},
			auth.Permission{KB: "kb-b", Write: true, Maps: []string{"wiki"}}),
	} {
		r := keepLinksRig(t, map[string]string{
			"notes/_map.md": "---\ntype: Map\n---\n",
			"notes/o.md":    notePage + "a second page: a lone one is no orphan\n",
			"notes/x.md":    notePage + "x\n",
			"notes/p.md":    notePage + "[[notes/x#intro|the page]] [the page](x.md#intro) [[notes/x]] `[[notes/x]]`\n",
		})
		res := r.transfer(ctx, `[{"source_id":"notes/x","target_id":"wiki/x"}]`)
		if res.IsError {
			t.Fatalf("%s: %s", name, resultText(res))
		}
		want := "[[kb:kb-b/wiki/x#intro|the page]] [[kb:kb-b/wiki/x#intro|the page]] [[kb:kb-b/wiki/x]] `[[notes/x]]`\n"
		if got := pageBody(t, r.kbs["kb-a"], "notes/p"); !strings.HasSuffix(got, "---\n"+want) {
			t.Errorf("%s: stayer = %q", name, got)
		}
		if strings.Contains(resultText(res), "broken_cross_kb_link") || !strings.Contains(resultText(res), `"unlinked_in"`) {
			t.Errorf("%s: %s", name, resultText(res))
		}
		// p's new cross link clears its orphan: only a caller who does not read
		// kb-b whole is still shown it.
		if got, want := strings.Contains(resultText(res), `"orphan"`), name != "whole KB"; got != want {
			t.Errorf("%s: orphan shown = %v, want %v: %s", name, got, want, resultText(res))
		}
		r.noBrokenCross(t, "kb-a")
	}
}

// AC-transfer-keeps-links-4
func TestTransferBackRestoresInternalLinks(t *testing.T) {
	t.Parallel()
	r := keepLinksRig(t, map[string]string{
		"notes/x.md": notePage + "x\n",
		"notes/p.md": notePage + "[[notes/x|l]]\n",
	})
	if res := r.transfer(transferCtx(), `[{"source_id":"notes/x","target_id":"wiki/x"}]`); res.IsError {
		t.Fatal(resultText(res))
	}
	res := r.multi.CallKB(transferCtx(), "kb-b", "concept_transfer",
		json.RawMessage(`{"target_kb":"kb-a","moves":[{"source_id":"wiki/x","target_id":"notes/x"}]}`))
	if res.IsError {
		t.Fatal(resultText(res))
	}
	got := pageBody(t, r.kbs["kb-a"], "notes/p")
	if !strings.HasSuffix(got, "---\n[[notes/x|l]]\n") || strings.Contains(got, "kb:kb-a/") {
		t.Errorf("stayer = %q", got)
	}
	r.noBrokenCross(t, "kb-a")
	r.noBrokenCross(t, "kb-b")
}

// AC-transfer-keeps-links-5: in two calls the ids are kept, as a's link to b
// is copied as it was (links_to_source) and resolves once b arrives.
func TestTransferKeepsLinksBetweenTwoPages(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		to    string // the target map
		calls []string
	}{
		{"wiki", []string{`[{"source_id":"notes/a","target_id":"wiki/a"},{"source_id":"notes/b","target_id":"wiki/b"}]`}},
		{"notes", []string{`[{"source_id":"notes/a","target_id":"notes/a"}]`, `[{"source_id":"notes/b","target_id":"notes/b"}]`}},
	} {
		r := keepLinksRig(t, map[string]string{
			"notes/a.md": notePage + "[[notes/b]]\n",
			"notes/b.md": notePage + "[[notes/a]]\n",
			"notes/q.md": notePage + "[[notes/a]] [[notes/b]]\n",
		})
		for i, moves := range c.calls {
			if res := r.transfer(transferCtx(), moves); res.IsError {
				t.Fatal(resultText(res))
			}
			if i == 0 && len(c.calls) == 2 {
				if got := pageBody(t, r.kbs["kb-a"], "notes/b"); !strings.HasSuffix(got, "---\n[[kb:kb-b/notes/a]]\n") {
					t.Errorf("after the first call, b = %q", got)
				}
			}
		}
		for id, link := range map[string]string{"a": "b", "b": "a"} {
			want := "---\n[[" + c.to + "/" + link + "]]\n"
			if got := pageBody(t, r.kbs["kb-b"], c.to+"/"+id); !strings.HasSuffix(got, want) {
				t.Errorf("%s/%s = %q", c.to, id, got)
			}
		}
		want := "---\n[[kb:kb-b/" + c.to + "/a]] [[kb:kb-b/" + c.to + "/b]]\n"
		if got := pageBody(t, r.kbs["kb-a"], "notes/q"); !strings.HasSuffix(got, want) {
			t.Errorf("q = %q", got)
		}
		r.noBrokenCross(t, "kb-a")
		r.noBrokenCross(t, "kb-b")
	}
}

// AC-transfer-keeps-links-7: the source step fails after a stayer was already
// rewritten (a later linker has a frontmatter that does not parse).
func TestTransferSourceFailureLeavesNoCrossLink(t *testing.T) {
	t.Parallel()
	r := keepLinksRig(t, map[string]string{
		"notes/x.md": notePage + "x\n",
		"notes/a.md": notePage + "[[notes/x]]\n",
		"notes/z.md": "---\ntype: [unclosed\n---\n[[notes/x]]\n",
	})
	a, b := r.kbs["kb-a"], r.kbs["kb-b"]
	head, before, bb := xferHead(t, a), pageBody(t, a, "notes/a"), commitCount(t, b)
	res := r.transfer(transferCtx(), `[{"source_id":"notes/x","target_id":"wiki/x"}]`)
	if !res.IsError || !strings.Contains(resultText(res), "source step failed") {
		t.Fatalf("want a source-step failure, got %s", resultText(res))
	}
	if xferHead(t, a) != head || pageBody(t, a, "notes/a") != before {
		t.Errorf("the source changed: %q", pageBody(t, a, "notes/a"))
	}
	if _, err := os.Stat(filepath.Join(b.DataRoot(), "wiki", "x.md")); !os.IsNotExist(err) || commitCount(t, b) != bb+2 {
		t.Errorf("target not reverted by a new commit: %v", err)
	}
	xferClean(t, a)
}

// AC-transfer-keeps-links-8
func TestTransferKeepsOtherTreatments(t *testing.T) {
	t.Parallel()
	r := keepLinksRig(t, map[string]string{
		"notes/x/index.md": notePage + "x\n",
		"notes/x/pic.png":  "\x89PNG\r\n\x1a\n",
		"notes/s.md":       "---\ntype: Note\nsuperseded_by: notes/x\nprovenance:\n  - notes/x\n---\ns ![img](x/pic.png)\n",
		"notes/y/index.md": notePage + "[[notes/x|x]]\n",
		"notes/_map.md":    "---\ntype: Map\n---\n",
		"notes/index.md":   "- [[notes/x]] and [[notes/s]]\n",
		"index.md":         "see [[notes/x]]\n",
	})
	a := r.kbs["kb-a"]
	res := r.transfer(transferCtx(), `[{"source_id":"notes/x","target_id":"wiki/x"}]`)
	if res.IsError {
		t.Fatal(resultText(res))
	}
	text := resultText(res)
	for _, want := range []string{`"superseded_by_cleared":["notes/s"]`, `"provenance_not_rewritten":[{"id":"notes/s","source":"notes/x"}]`,
		"links to the moved asset notes/x/pic.png", "became plain text"} {
		if !strings.Contains(text, want) {
			t.Errorf("answer lacks %s: %s", want, text)
		}
	}
	if got := pageBody(t, a, "notes/s"); strings.Contains(got, "superseded_by") || !strings.Contains(got, "![img](x/pic.png)") {
		t.Errorf("s = %q", got)
	}
	if got := pageBody(t, a, "notes/y/index"); !strings.HasSuffix(got, "---\n[[kb:kb-b/wiki/x|x]]\n") {
		t.Errorf("expanded concept's index = %q", got)
	}
	for _, id := range []string{"index", "notes/index"} {
		if got := pageBody(t, a, id); strings.Contains(got, "kb:") || strings.Contains(got, "[[notes/x") {
			t.Errorf("%s.md = %q", id, got)
		}
	}
}

// AC-transfer-keeps-links-9
func TestTransferCrossLinkVisibility(t *testing.T) {
	t.Parallel()
	r := keepLinksRig(t, map[string]string{
		"notes/x.md": notePage + "x\n",
		"notes/p.md": notePage + "[[notes/x]]\n",
	})
	if res := r.transfer(transferCtx(), `[{"source_id":"notes/x","target_id":"wiki/x"}]`); res.IsError {
		t.Fatal(resultText(res))
	}
	ask := func(ctx context.Context, kbName, args string) string {
		res := r.multi.CallKB(ctx, kbName, "graph_neighbors", json.RawMessage(args))
		if res.IsError {
			t.Fatal(resultText(res))
		}
		return resultText(res)
	}
	both := perms(map[string]bool{"kb-a": false, "kb-b": false})
	if got := ask(both, "kb-a", `{"id":"notes/p"}`); !strings.Contains(got, `"cross"`) || !strings.Contains(got, `"resolved"`) {
		t.Errorf("stayer = %s", got)
	}
	if got := ask(both, "kb-b", `{"id":"wiki/x","direction":"in"}`); !strings.Contains(got, "notes/p") {
		t.Errorf("target, reader of both = %s", got)
	}
	if got := ask(perms(map[string]bool{"kb-b": false}), "kb-b", `{"id":"wiki/x","direction":"in"}`); strings.Contains(got, "notes/p") || strings.Contains(got, "cross") {
		t.Errorf("target, no read on the source = %s", got)
	}
	if got := ask(perms(map[string]bool{"kb-a": false}), "kb-a", `{"id":"notes/p"}`); !strings.Contains(got, `"unresolved"`) || strings.Contains(got, `"resolved"`) {
		t.Errorf("stayer, no read on the target = %s", got)
	}
}

func TestTransferErrorDoesNotFollowUp(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t, moveRigOpts{})
	bb := commitCount(t, r.kbs["kb-b"])
	res := r.transfer(transferCtx(), `[{"source_id":"missing","target_id":"missing"}]`)
	if !res.IsError || commitCount(t, r.kbs["kb-b"]) != bb {
		t.Errorf("a refused transfer must write nothing: %s", resultText(res))
	}
}

// A relation of the target that pins an old name of the source to a remote the
// source does not have leaves that alias unresolved: a moved page's link by it
// is copied as written, the link by the current name becomes internal. (A
// regression to every alias of the source would rewrite both.)
func TestTransferLeavesGuardedAliasLink(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t, moveRigOpts{})
	b := r.kbs["kb-b"]
	if err := os.WriteFile(filepath.Join(b.Root, kb.SettingsFile), []byte("depends_on:\n  - {name: old-a, remote: git.example.com/org/a}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, b.Root, "add", kb.SettingsFile)
	gitIn(t, b.Root, "commit", "-q", "-m", "deps")
	h := newCrossRewriteRig(t)
	h.put(t, r.kbs["kb-a"], "mv1", notePage+"[[kb:old-a/mv2]] [[kb:kb-a/mv2]]\n")
	h.put(t, r.kbs["kb-a"], "mv2", notePage+"two\n")
	res := r.transfer(transferCtx(), `[{"source_id":"mv1","target_id":"mv1"},{"source_id":"mv2","target_id":"mv2b"}]`)
	if res.IsError {
		t.Fatal(resultText(res))
	}
	if got := pageBody(t, b, "mv1"); !strings.HasSuffix(got, "---\n[[kb:old-a/mv2]] [[mv2b]]\n") {
		t.Errorf("moved page = %q", got)
	}
}
