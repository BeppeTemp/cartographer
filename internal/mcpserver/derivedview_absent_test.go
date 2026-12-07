package mcpserver

// Derived views, write side: for a caller, a page, a KB or a commit it cannot
// read is indistinguishable from an absent one. The read rows are in the
// derivedview_*_test.go tables (visible/probe and the tail commit of the
// fixture); this file holds the rows that write, name a KB or move a page.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// absentExtras are the pages that exist only in the world with hidden pages,
// for the reader: a page that links the page the probe write creates, and a
// retired page the probe writes link or supersede into.
func absentExtras(reader confidentialityReader) (files map[string]string, linker, retired string) {
	page := func(typ, title, extra, body string) string {
		return "---\ntype: " + typ + "\ntitle: " + title + "\n" + extra + "---\n" + body
	}
	if reader.name == "map-narrowed" {
		return map[string]string{
			"hidden/linker.md": page("Runbook", "Linker", "", "Links [fresh](../visible/fresh.md) and [recipnew](../visible/recipnew.md).\n"),
			"hidden/old.md":    page("Note", "Old", "status: superseded\nsuperseded_by: visible/beta\n", "Old.\n"),
		}, "hidden/linker", "hidden/old"
	}
	return map[string]string{
		"visible/linker.md": page("Classified", "Linker", "", "Links [fresh](fresh.md) and [recipnew](recipnew.md).\n"),
		"visible/old.md":    page("Classified", "Old", "status: superseded\nsuperseded_by: visible/beta\n", "Old.\n"),
	}, "visible/linker", "visible/old"
}

// withExtras adds the extra pages to a world as one more commit.
func withExtras(t *testing.T, w confidentialityWorld, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(w.k.DataRoot(), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := gitx.Commit(w.k.Root, "extras", "Tester", "tester@example.test"); err != nil {
		t.Fatal(err)
	}
}

func (w confidentialityWorld) writeAs(t *testing.T, tool, args string) (string, bool) {
	t.Helper()
	perm := w.perm
	perm.Write = true
	res := w.srv.callTool(restrictedContext(auth.Policy{Permissions: []auth.Permission{perm}}), tool, json.RawMessage(args))
	if len(res.Content) == 0 {
		t.Fatalf("%s: empty result", tool)
	}
	return normaliseGolden(res.Content[0].Text, w.k.Root), res.IsError
}

// The write gate judges a write on the KB the writer can read: a link to, an
// inbound link from, or a supersession of a page it cannot read is judged as
// one to an absent page, so a refusal never tells the two apart.
func TestDerivedViews_WriteGateJudgesHiddenPagesAsAbsent(t *testing.T) {
	t.Parallel()
	for _, reader := range confidentialityReaders {
		reader := reader
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			with := buildConfidentialityWorld(t, reader, true, false)
			without := buildConfidentialityWorld(t, reader, false, false)
			extras, linker, retired := absentExtras(reader)
			withExtras(t, with, extras)
			rel := func(target string) string { // the link from visible/<x>.md to target
				if strings.HasPrefix(target, "visible/") {
					return strings.TrimPrefix(target, "visible/") + ".md"
				}
				return "../" + target + ".md"
			}
			rows := []struct{ name, want, args string }{
				{"broken_link to a hidden page", "broken_link", gateBatch(gateWrite("visible/new1", "N", "# N\n\nSee [x]("+rel(reader.hidden)+") and [a](alpha.md).\n", false, ""))},
				{"link_to_retired: a link to a hidden retired page", "broken_link", gateBatch(gateWrite("visible/new2", "N", "# N\n\nSee [x]("+rel(retired)+") and [a](alpha.md).\n", false, ""))},
				{"orphan kept by a hidden linker", "orphan", gateBatch(gateWrite("visible/fresh", "Fresh", "# Fresh\n\nText.\n", false, ""))},
				{"reciprocal_link_item: a links item the hidden page answers", "broken_link", gateBatch(gateWrite("visible/recipnew", "R", "# R\n\nText.\n\n## Links\n\n- [x]("+rel(linker)+") the linker\n", false, ""))},
				{"superseded_target_retired and broken_relation: superseded_by a hidden superseded page", "broken_relation", gateBatch(gateWrite("visible/new3", "N", "# N\n\nSee [a](alpha.md).\n", false, `,"superseded_by":"`+retired+`"`))},
			}
			for _, row := range rows {
				textA, errA := with.writeAs(t, "concept_batch", row.args)
				textB, errB := without.writeAs(t, "concept_batch", row.args)
				if !errB || !strings.Contains(textB, `"check":"`+row.want+`"`) {
					t.Fatalf("%s: the world without the hidden pages must refuse with %s, got error=%v %s", row.name, row.want, errB, textB)
				}
				if errA != errB || textA != textB {
					t.Errorf("%s: a hidden page is told from an absent one\n--- with:\n%s\n--- without:\n%s", row.name, textA, textB)
				}
			}
		})
	}
}

// A KB the token holds no grant on answers as one that is not mounted: on its
// endpoint and as the target of a transfer.
func TestDerivedViews_KBOutsideTheTokenAnswersAsUnknown(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	multi := NewMultiKBServer("test")
	deps := Deps{KBByName: func(n string) (*kb.KB, bool) { k, ok := f.byName[n]; return k, ok }}
	for name, k := range f.byName {
		name, k := name, k
		multi.MountKB(name, func(s *Server) { RegisterKBTools(s, k, deps) })
	}
	perm := auth.Permission{KB: "kb-a", Write: true}
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{{Token: worldToken, Policy: auth.Policy{Permissions: []auth.Permission{perm}}}})
	h := ts.Middleware(multi.Handler())
	post := func(kbName string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/mcp/"+kbName, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Authorization", "Bearer "+worldToken)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code, strings.ReplaceAll(rr.Body.String(), kbName, "<kb>")
	}
	codeX, bodyX := post("kb-b")
	codeG, bodyG := post("ghost")
	if codeX != http.StatusNotFound || codeX != codeG || bodyX != bodyG {
		t.Errorf("the endpoint of a KB outside the token differs from an unknown one: %d %q vs %d %q", codeX, bodyX, codeG, bodyG)
	}

	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{perm}})
	for tool, args := range map[string]string{
		"concept_transfer": `{"target_kb":"%s","moves":[{"source_id":"notes/a","target_id":"wiki/a"}]}`,
		"artifact_move":    `{"target_kb":"%s","paths":["skills/x"]}`,
	} {
		textX, errX := callJSON(t, f.srvA, ctx, tool, strings.ReplaceAll(args, "%s", "kb-b"))
		textG, errG := callJSON(t, f.srvA, ctx, tool, strings.ReplaceAll(args, "%s", "ghost"))
		textX, textG = strings.ReplaceAll(textX, "kb-b", "<kb>"), strings.ReplaceAll(textG, "ghost", "<kb>")
		if !errX || errX != errG || textX != textG || !strings.Contains(textX, "unknown target_kb") {
			t.Errorf("%s: a KB outside the token differs from an unknown one: %q vs %q", tool, textX, textG)
		}
	}
}

// A move onto a slot held by a page the caller cannot read is refused as a
// target outside what the token grants, naming neither the page nor its type.
func TestDerivedViews_MoveOntoAHiddenPageNamesNothing(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	k.AuthName = "docs"
	s := gateSeed(t, k, map[string]string{
		"ops/mine":   "---\ntype: Note\ntitle: Mine\n---\n# Mine\n",
		"ops/theirs": "---\ntype: Classified\ntitle: Theirs\n---\n# Theirs\n",
		"ops/shown":  "---\ntype: Note\ntitle: Shown\n---\n# Shown\n",
	})
	var ctx context.Context = restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Types: []string{"Note"}}}})
	text, isErr := callJSON(t, s, ctx, "concept_move", `{"source_id":"ops/mine","target_id":"ops/theirs","rewrite_links":false}`)
	if !isErr || strings.Contains(text, "ops/theirs") || strings.Contains(text, "already exists") || !strings.Contains(text, "outside_scope") {
		t.Errorf("a move onto a page the caller cannot read: %q", text)
	}
	// A directory is no page of the caller's: a slot held only by one is refused alike.
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "ops", "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "ops", "held", "pic.png"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	text, isErr = callJSON(t, s, ctx, "concept_move", `{"source_id":"ops/mine","target_id":"ops/held","rewrite_links":false}`)
	if !isErr || strings.Contains(text, "directory") || !strings.Contains(text, "outside_scope") {
		t.Errorf("a move onto a directory: %q", text)
	}
	// A page the caller can read is still named: that conflict is its to resolve.
	text, isErr = callJSON(t, s, ctx, "concept_move", `{"source_id":"ops/mine","target_id":"ops/shown","rewrite_links":false}`)
	if !isErr || !strings.Contains(text, "target already exists: ops/shown") {
		t.Errorf("a move onto a readable page: %q", text)
	}
}

// A head fed back as from is a cursor, never a window by time: with nothing the
// caller reads after it the answer gives it back, a window that holds only a
// hidden commit answers as an empty one, and both worlds answer alike.
func TestDerivedViews_ChangesFromRoundTripsThroughAHiddenWindow(t *testing.T) {
	t.Parallel()
	for _, reader := range confidentialityReaders {
		reader := reader
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			head := func(w confidentialityWorld, args string) (string, string) {
				// Not normalised: the head is a sha.
				res := w.srv.callTool(restrictedContext(auth.Policy{Permissions: []auth.Permission{w.perm}}), "changes_since", json.RawMessage(args))
				body := res.Content[0].Text
				if res.IsError {
					t.Fatalf("changes_since %s: %s", args, body)
				}
				var out struct {
					Head string `json:"head"`
				}
				if err := json.Unmarshal([]byte(body), &out); err != nil {
					t.Fatal(err)
				}
				return out.Head, body
			}
			with := buildConfidentialityWorld(t, reader, true, false)
			without := buildConfidentialityWorld(t, reader, false, false)
			for name, w := range map[string]confidentialityWorld{"with": with, "without": without} {
				h1, _ := head(w, `{"since":"30d"}`)
				if len(h1) != 40 {
					t.Fatalf("%s: head of a 30d window = %q", name, h1)
				}
				// Nothing the reader sees changed after h1, though the world with
				// hidden pages committed one: the head is the caller's own from.
				h2, body := head(w, `{"from":"`+h1+`"}`)
				if h2 != h1 || !strings.Contains(body, "no commits after the given revision") {
					t.Errorf("%s: from %s answered head %q: %s", name, h1, h2, body)
				}
				// A window holding only the hidden tail commit still names a head.
				if h3, body := head(w, `{"since":"`+tailSince()+`"}`); len(h3) != 40 {
					t.Errorf("%s: a hidden-only window answered head %q: %s", name, h3, body)
				}
			}
		})
	}
}

// A move onto a slot a caller cannot read refuses alike for concept_archive and
// concept_transfer, and for a reader narrowed by map.
func TestDerivedViews_TransferOntoAHiddenSlotNamesNothing(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	xferWrite(t, f.a, "notes/a.md", "---\ntype: Note\ntitle: A\n---\na\n")
	xferWrite(t, f.b, "wiki/occ.md", "---\ntype: Classified\ntitle: Occ\n---\no\n")
	xferCommit(t, f.a)
	xferCommit(t, f.b)
	tctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true}, {KB: "kb-b", Write: true, Types: []string{"Note"}}}})
	text, isErr := callJSON(t, f.srvA, tctx, "concept_transfer", `{"target_kb":"kb-b","moves":[{"source_id":"notes/a","target_id":"wiki/occ"}]}`)
	if !isErr || strings.Contains(text, "wiki/occ") || strings.Contains(text, "already exists") || !strings.Contains(text, "outside_scope") {
		t.Errorf("concept_transfer onto a page the caller cannot read: %q", text)
	}

	k := gateKB(t)
	k.AuthName = "docs"
	s := gateSeed(t, k, map[string]string{
		"ops/mine":  "---\ntype: Note\ntitle: Mine\n---\n# Mine\n",
		"arch/mine": "---\ntype: Classified\ntitle: Theirs\n---\n# Theirs\n",
	})
	// A reader narrowed by map: a slot in a map outside the token is refused by
	// the policy, with the same text whether or not a page is there.
	mctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"ops"}}}})
	one, e1 := callJSON(t, s, mctx, "concept_move", `{"source_id":"ops/mine","target_id":"arch/mine","rewrite_links":false}`)
	two, e2 := callJSON(t, s, mctx, "concept_move", `{"source_id":"ops/mine","target_id":"arch/nothing","rewrite_links":false}`)
	if !e1 || !e2 || strings.ReplaceAll(one, "arch/mine", "<id>") != strings.ReplaceAll(two, "arch/nothing", "<id>") {
		t.Errorf("a map outside the token tells a page from a free slot: %q vs %q", one, two)
	}
}
