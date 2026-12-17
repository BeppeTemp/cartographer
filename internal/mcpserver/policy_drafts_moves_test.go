package mcpserver

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// AC-draft-only-token-11: a move under a drafts-only rule needs drafts (each
// satellite of an expanded concept too) and rewrite_links: false.
func TestDraftsOnlyMovesOnlyDrafts(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	move := func(src, dst, extra string) string {
		return `{"source_id":"manutenzione/` + src + `","target_id":"manutenzione/` + dst + `","rewrite_links":false` + extra + `}`
	}
	wantDrafts(t, p, k, "concept_move", move("draft", "moved", ""), true)
	for _, id := range []string{"active", "nostatus", "upper", "unparsed"} {
		wantDrafts(t, p, k, "concept_move", move(id, "moved", ""), false)
	}
	// Link rewriting is the default and, with no linker, is admitted (D-new-drafts-move-index);
	// a page that is not a draft is still refused.
	wantDrafts(t, p, k, "concept_move", `{"source_id":"manutenzione/draft","target_id":"manutenzione/moved"}`, true)
	wantDrafts(t, p, k, "concept_move", `{"source_id":"manutenzione/active","target_id":"manutenzione/moved"}`, false)
	// An expanded draft whose satellite is not a draft is refused.
	dir := filepath.Join(k.DataRoot(), "manutenzione", "exp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"index.md": "---\ntype: Note\ntitle: E\nstatus: draft\n---\nbody\n",
		"sat.md":   "---\ntype: Note\ntitle: S\nstatus: draft\n---\nbody\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wantDrafts(t, p, k, "concept_move", move("exp", "exp2", ""), true)
	if err := os.WriteFile(filepath.Join(dir, "sat.md"), []byte("---\ntype: Note\ntitle: S\nstatus: active\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantDrafts(t, p, k, "concept_move", move("exp", "exp2", ""), false)
	// The batch form is judged pair by pair.
	wantDrafts(t, p, k, "concept_move", `{"moves":[{"source_id":"manutenzione/draft","target_id":"manutenzione/m1"},{"source_id":"manutenzione/active","target_id":"manutenzione/m2"}],"rewrite_links":false}`, false)
	// A destination outside the perimeter is not a drafts problem.
	scoped := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"manutenzione"}})
	err := authorizeTool(scoped, k, "docs", "concept_move", json.RawMessage(`{"source_id":"manutenzione/draft","target_id":"elsewhere/draft","rewrite_links":false}`))
	if err == nil || !strings.Contains(err.Error(), "outside_scope") {
		t.Errorf("destination outside = %v, want outside_scope", err)
	}
	// An active page granted by an unrestricted rule cannot slip into a
	// drafts-only destination.
	mixed := draftsPolicy(
		auth.Permission{KB: "docs", Write: true, Maps: []string{"manutenzione"}},
		auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"elsewhere"}},
	)
	wantDrafts(t, mixed, k, "concept_move", `{"source_id":"manutenzione/active","target_id":"elsewhere/active","rewrite_links":false}`, false)
	wantDrafts(t, mixed, k, "concept_move", `{"source_id":"manutenzione/draft","target_id":"elsewhere/draft","rewrite_links":false}`, true)
}

// AC-draft-only-token-12
func TestDraftsOnlyRefusesMerge(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	args := `{"satellite_id":"manutenzione/draft"}`
	wantDrafts(t, draftsPolicy(), k, "concept_merge", args, false)
	// An unrestricted rule on the KB: the old answer, not drafts_only.
	whole := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true}, auth.Permission{KB: "docs", Write: true})
	if err := authorizeTool(whole, k, "docs", "concept_merge", json.RawMessage(args)); err != nil {
		t.Errorf("unrestricted rule: %v", err)
	}
	// A scoped second rule keeps the old whole-KB answer.
	scoped := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true}, auth.Permission{KB: "docs", Write: true, Maps: []string{"x"}})
	if err := authorizeTool(scoped, k, "docs", "concept_merge", json.RawMessage(args)); err == nil || !strings.Contains(err.Error(), "needs_whole_kb") {
		t.Errorf("scoped second rule = %v, want needs_whole_kb", err)
	}
}

// AC-draft-only-token-13: every write tool outside the admitted list answers
// drafts_only under a drafts-only-only token, and a write tool of the real
// registry that is neither refused nor listed fails here.
func TestDraftsOnlyClosesEveryOtherWriteTool(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	p := draftsPolicy()
	unrestricted := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true}, auth.Permission{KB: "docs", Write: true})
	admitted := map[string]bool{"concept_new": true, "concept_write": true, "concept_patch": true, "concept_batch": true, "import_session": true, "concept_delete": true, "concept_move": true}
	if len(draftsWriteTools) != len(admitted) {
		t.Fatalf("draftsWriteTools = %v, want %v", draftsWriteTools, admitted)
	}
	checked := 0
	for name := range s.Tools() {
		shape := s.toolShape(name)
		if !shape.write {
			continue
		}
		if admitted[name] != draftsWriteTools[name] {
			t.Errorf("%s: admitted list and draftsWriteTools disagree", name)
		}
		if draftsWriteTools[name] {
			continue
		}
		checked++
		for _, args := range []string{`{}`, `{"id":"manutenzione/draft","concept_id":"manutenzione/draft"}`} {
			err := authorizeShaped(p, k, "docs", name, json.RawMessage(args), shape)
			if err == nil || !strings.Contains(err.Error(), "forbidden: drafts_only") {
				t.Errorf("%s %s = %v, want drafts_only", name, args, err)
			}
		}
		// A second, unrestricted rule on the KB: the closed-tool step stays out.
		if err := authorizeShaped(unrestricted, k, "docs", name, json.RawMessage(`{}`), shape); err != nil && strings.Contains(err.Error(), "not available under a drafts-only rule") {
			t.Errorf("%s with an unrestricted rule = %v", name, err)
		}
	}
	if checked < 10 {
		t.Fatalf("only %d closed write tools checked: the registry walk is broken", checked)
	}
	// A plugin-shaped whole-KB write tool is closed too.
	if err := authorizeShaped(p, k, "docs", "plugin_x", json.RawMessage(`{}`), toolShape{write: true, class: resourceWhole}); err == nil || !strings.Contains(err.Error(), "drafts_only") {
		t.Errorf("plugin write tool = %v", err)
	}
}

// AC-draft-only-token-14
func TestDraftsOnlyKeepsReads(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	for _, id := range []string{"draft", "active", "nostatus", "upper"} {
		if err := authorizeTool(p, k, "docs", "concept_read", json.RawMessage(`{"id":"manutenzione/`+id+`"}`)); err != nil {
			t.Errorf("read of %s: %v", id, err)
		}
	}
	if err := authorizeTool(p, k, "docs", "concept_list", json.RawMessage(`{}`)); err != nil {
		t.Errorf("list: %v", err)
	}
}

// AC-draft-only-token-18: a Surveyor writes active pages, so the three routes
// treat a token whose only write rule on the KB is drafts-only as read-only.
func TestDraftsOnlyTokenIsNoSurveyor(t *testing.T) {
	t.Parallel()
	f := newSurveyorFixture(t)
	f.multi.EnableWeb(nil)
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "surv-d", Principal: "surv-d", Kind: auth.KindSurveyor, Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true, DraftsOnly: true}}}},
		{Token: "surv-m", Principal: "surv-m", Kind: auth.KindSurveyor, Policy: auth.Policy{Permissions: []auth.Permission{
			{KB: "kb-a", Write: true}, {KB: "kb-b", Write: true, DraftsOnly: true},
		}}},
	})
	f.h = ts.Middleware(f.multi.Handler())
	if rr := f.post(t, "surv-d", beat(nil)); rr.Code != http.StatusNotFound {
		t.Errorf("heartbeat of a drafts-only token: %d, want 404", rr.Code)
	}
	if rr := f.postSettings("surv-d", report(nil)); rr.Code != http.StatusNotFound {
		t.Errorf("settings of a drafts-only token: %d, want 404", rr.Code)
	}
	if rr := f.postSettings("surv-m", report(map[string]any{"kbs": []string{"kb-b"}})); rr.Code != http.StatusNotFound {
		t.Errorf("settings naming the drafts-only KB: %d, want 404", rr.Code)
	}
	if rr := f.postSettings("surv-m", report(nil)); rr.Code != http.StatusOK {
		t.Errorf("settings of the unrestricted KB: %d, want 200 (%s)", rr.Code, rr.Body)
	}
	// Heartbeat of a token with both KBs keeps only the unrestricted one.
	if rr := f.post(t, "surv-m", beat(map[string]any{"kbs": []string{"kb-b", "kb-a"}})); rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "kb-b") {
		t.Errorf("heartbeat of the mixed token: %d %s", rr.Code, rr.Body)
	}
	rr := f.postRuns("surv-m", runsBodyOf([]map[string]any{runOf(f, 1, "kb-a"), runOf(f, 2, "kb-b")}))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"received":1`) {
		t.Errorf("runs of the mixed token: %d %s", rr.Code, rr.Body)
	}
}

// force lifts the cross-KB link refusal of a delete: a drafts-only token never
// gets it, on concept_delete or on a delete operation of a batch.
func TestDraftsOnlyRefusesForcedDelete(t *testing.T) {
	t.Parallel()
	k := draftsKB(t)
	p := draftsPolicy()
	wantDrafts(t, p, k, "concept_delete", `{"id":"manutenzione/draft","force":false}`, true)
	wantDrafts(t, p, k, "concept_delete", `{"id":"manutenzione/draft","force":true}`, false)
	wantDrafts(t, p, k, "concept_delete", `{"id":"manutenzione/draft","force":"yes"}`, false)
	wantDrafts(t, p, k, "concept_batch", `{"operations":[{"op":"delete","id":"manutenzione/draft","force":false}]}`, true)
	wantDrafts(t, p, k, "concept_batch", `{"operations":[{"op":"delete","id":"manutenzione/draft","force":true}]}`, false)
	// Outside the perimeter the answer does not depend on force: never drafts_only.
	scoped := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"elsewhere"}})
	for _, force := range []string{"false", "true"} {
		err := authorizeTool(scoped, k, "docs", "concept_delete", json.RawMessage(`{"id":"manutenzione/draft","force":`+force+`}`))
		if err == nil || err.Error() != genericNotFound {
			t.Errorf("out-of-perimeter delete, force %s = %v, want %q", force, err, genericNotFound)
		}
		err = authorizeTool(scoped, k, "docs", "concept_batch", json.RawMessage(`{"operations":[{"op":"delete","id":"manutenzione/draft","force":`+force+`}]}`))
		if err == nil || !strings.Contains(err.Error(), "outside_scope") {
			t.Errorf("out-of-perimeter batch delete, force %s = %v, want outside_scope", force, err)
		}
	}
	// An unrestricted rule on the KB keeps the forced delete.
	whole := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true}, auth.Permission{KB: "docs", Write: true})
	wantDrafts(t, whole, k, "concept_delete", `{"id":"manutenzione/draft","force":true}`, true)
}

// moveAs runs concept_move through the registered handler (the git wrapper and
// the gate under the lock) as the policy's token.
func moveAs(t *testing.T, s *Server, policy auth.Policy, args string) ToolResult {
	t.Helper()
	res, err := s.Tools()["concept_move"].Handler(restrictedContext(policy), json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func writeDraftPage(t *testing.T, k interface{ DataRoot() string }, rel, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(k.DataRoot(), filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// D-new-drafts-move-index: a drafts token moves a draft listed in a curated
// index, the server rewriting the index line; with a concept linking to the
// draft it is refused naming the linker and nothing moves; an authority
// token keeps rewriting the linker.
func TestDraftsOnlyMoveRewritesTheIndexLine(t *testing.T) {
	t.Parallel()
	k, s := deleteIndexKB(t)
	writeDraftPage(t, k, mapDocs+"/gone2.md", "---\ntype: Note\ntitle: gone2\nstatus: draft\n---\n# gone2\n")
	res := moveAs(t, s, draftsPolicy(), `{"source_id":"docs/gone2","target_id":"docs/moved2"}`)
	if res.IsError {
		t.Fatalf("%+v", res.Content)
	}
	idx := readIdx(t, k, "docs")
	if strings.Contains(idx, "docs/gone2") || !strings.Contains(idx, "docs/moved2") {
		t.Fatalf("index:\n%s", idx)
	}
}

func TestDraftsOnlyMoveRefusedWhenAConceptLinksToTheDraft(t *testing.T) {
	t.Parallel()
	k, s := deleteIndexKB(t)
	writeDraftPage(t, k, mapDocs+"/gone2.md", "---\ntype: Note\ntitle: gone2\nstatus: draft\n---\n# gone2\n")
	writeDraftPage(t, k, mapDocs+"/linker.md", "---\ntype: Note\ntitle: linker\nstatus: active\n---\nsee [[docs/gone2]]\n")
	res := moveAs(t, s, draftsPolicy(), `{"source_id":"docs/gone2","target_id":"docs/moved2"}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "drafts_only") || !strings.Contains(res.Content[0].Text, "docs/linker") {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(readIdx(t, k, "docs"), "docs/gone2") {
		t.Fatalf("the refused move changed the index:\n%s", readIdx(t, k, "docs"))
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "docs", "gone2.md")); err != nil {
		t.Fatalf("the draft moved: %v", err)
	}
	// An authority token is unchanged: it rewrites the linker and the index.
	whole := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}}
	res = moveAs(t, s, whole, `{"source_id":"docs/gone2","target_id":"docs/moved2"}`)
	if res.IsError {
		t.Fatalf("%+v", res.Content)
	}
	b, err := os.ReadFile(filepath.Join(k.DataRoot(), "docs", "linker.md"))
	if err != nil || !strings.Contains(string(b), "docs/moved2") {
		t.Fatalf("linker = %s, %v", b, err)
	}
}

// mapDocs is the map of the test KB; the path strings are built, not written
// out, so the repodocs citation scan does not read them as documentation paths.
const mapDocs = "docs"

func draftsMovePage(title string) string {
	return "---\ntype: Note\ntitle: " + title + "\nstatus: draft\n---\n# " + title + "\n"
}

// wantMoveRefused checks the draftsMoveLinkers refusal and returns its text.
func wantMoveRefused(t *testing.T, p auth.Policy, k *kb.KB, args string) string {
	t.Helper()
	err := authorizeTool(p, k, "docs", "concept_move", json.RawMessage(args))
	if err == nil || !strings.Contains(err.Error(), "forbidden: drafts_only") {
		t.Fatalf("%s = %v, want drafts_only", args, err)
	}
	return err.Error()
}

func TestDraftsOnlyMoveLinkerShapes(t *testing.T) {
	t.Parallel()
	k, _ := deleteIndexKB(t)
	writeDraftPage(t, k, mapDocs+"/gone2.md", draftsMovePage("gone2"))
	writeDraftPage(t, k, mapDocs+"/keep.md", draftsMovePage("keep"))
	p := draftsPolicy()
	one := `{"source_id":"docs/gone2","target_id":"docs/moved2"}`
	wantDrafts(t, p, k, "concept_move", one, true)

	// A batch with one linked draft is refused whole.
	batch := `{"moves":[{"source_id":"docs/gone2","target_id":"docs/moved2"},{"source_id":"docs/keep","target_id":"docs/moved3"}]}`
	wantDrafts(t, p, k, "concept_move", batch, true)
	writeDraftPage(t, k, mapDocs+"/linker.md", "---\ntype: Note\ntitle: l\nstatus: active\n---\nsee [[docs/keep]]\n")
	if msg := wantMoveRefused(t, p, k, batch); !strings.Contains(msg, "docs/linker") {
		t.Errorf("batch: %s", msg)
	}
	wantDrafts(t, p, k, "concept_move", one, true)

	// Only superseded_by, then only provenance, links the draft.
	for _, fm := range []string{"superseded_by: docs/gone2\n", "provenance:\n  - docs/gone2\n"} {
		writeDraftPage(t, k, mapDocs+"/linker.md", "---\ntype: Note\ntitle: l\nstatus: active\n"+fm+"---\nno link\n")
		if msg := wantMoveRefused(t, p, k, one); !strings.Contains(msg, "docs/linker") {
			t.Errorf("%q: %s", fm, msg)
		}
	}
	if err := os.Remove(filepath.Join(k.DataRoot(), "docs", "linker.md")); err != nil {
		t.Fatal(err)
	}

	// A moved set that links only to itself is admitted.
	writeDraftPage(t, k, mapDocs+"/gone2.md", "---\ntype: Note\ntitle: g\nstatus: draft\n---\nsee [[docs/keep]]\n")
	writeDraftPage(t, k, mapDocs+"/keep.md", "---\ntype: Note\ntitle: k\nstatus: draft\n---\nsee [[docs/gone2]]\n")
	wantDrafts(t, p, k, "concept_move", batch, true)
	writeDraftPage(t, k, mapDocs+"/gone2.md", draftsMovePage("gone2"))
	writeDraftPage(t, k, mapDocs+"/keep.md", draftsMovePage("keep"))

	// An expanded draft whose satellite has an outside linker.
	dir := filepath.Join(k.DataRoot(), "docs", "exp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeDraftPage(t, k, mapDocs+"/exp/index.md", draftsMovePage("exp"))
	writeDraftPage(t, k, mapDocs+"/exp/sat.md", draftsMovePage("sat"))
	exp := `{"source_id":"docs/exp","target_id":"docs/exp2"}`
	wantDrafts(t, p, k, "concept_move", exp, true)
	writeDraftPage(t, k, mapDocs+"/linker.md", "---\ntype: Note\ntitle: l\nstatus: active\n---\nsee [[docs/exp/sat]]\n")
	if msg := wantMoveRefused(t, p, k, exp); !strings.Contains(msg, "docs/linker") {
		t.Errorf("expanded: %s", msg)
	}
}

func TestDraftsOnlyMoveHiddenLinkerNamesNoPageAndNoCount(t *testing.T) {
	t.Parallel()
	k, _ := deleteIndexKB(t)
	writeDraftPage(t, k, mapDocs+"/gone2.md", draftsMovePage("gone2"))
	seedIndexMaps(t, k, mapFiles("other", ""))
	writeDraftPage(t, k, "other/secret.md", "---\ntype: Note\ntitle: s\nstatus: active\n---\nsee [[docs/gone2]]\n")
	writeDraftPage(t, k, "other/secret2.md", "---\ntype: Note\ntitle: s\nstatus: active\n---\nsee [[docs/gone2]]\n")
	scoped := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"docs"}})
	args := `{"source_id":"docs/gone2","target_id":"docs/moved2"}`
	msg := wantMoveRefused(t, scoped, k, args)
	if strings.Contains(msg, "other/") || strings.Contains(msg, "secret") || strings.ContainsAny(msg[strings.Index(msg, "drafts_only"):], "0123456789") || !strings.Contains(msg, "cannot read") {
		t.Errorf("hidden linker: %s", msg)
	}
}

func TestDraftsOnlyMoveRefusedForAnIndexOutsideTheGrant(t *testing.T) {
	t.Parallel()
	k, _ := deleteIndexKB(t)
	writeDraftPage(t, k, mapDocs+"/gone2.md", draftsMovePage("gone2"))
	seedIndexMaps(t, k, mapFiles("other", ""))
	writeDraftPage(t, k, "other/index.md", "---\ntype: Index\ntitle: other\n---\n# other\n\n- [[docs/gone2]]\n")
	args := `{"source_id":"docs/gone2","target_id":"docs/moved2"}`
	scoped := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"docs"}})
	if msg := wantMoveRefused(t, scoped, k, args); strings.Contains(msg, "other/index.md") || !strings.Contains(msg, "cannot read") {
		t.Errorf("unreadable index: %s", msg)
	}
	readable := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"docs"}}, auth.Permission{KB: "docs", Maps: []string{"other"}})
	if msg := wantMoveRefused(t, readable, k, args); !strings.Contains(msg, "other/index.md") {
		t.Errorf("readable index: %s", msg)
	}
	// Inside the grant the index line is the server's to rewrite.
	inside := draftsPolicy(auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"docs", "other"}})
	wantDrafts(t, inside, k, "concept_move", args, true)
}
