package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

func degWrite(t *testing.T, s *Server, id, body, extra string) ToolResult {
	t.Helper()
	return callTool(t, s, "concept_write", `{"id":"`+id+`","frontmatter":{"type":"Note","title":"T"},"body":`+jsonString(body)+extra+`}`)
}

func degBody(t *testing.T, k *kb.KB, id string) (string, string) {
	t.Helper()
	cd, err := k.ReadConcept(okf.ConceptID(id))
	if err != nil {
		t.Fatal(err)
	}
	return cd.Body, cd.ContentHash
}

func degServer(t *testing.T) (*Server, *kb.KB) {
	t.Helper()
	k := setupTestKB(t)
	// Every page the tests write is linked from here: a new page with no link
	// would be refused by the write gate as an orphan.
	forwardLinks(t, k, "manutenzione/p", "manutenzione/q", "manutenzione/r", "manutenzione/a", "manutenzione/b")
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	return s, k
}

const degOld = "# T\n\n## Setup\n\nsome setup text that is long enough to matter here\n\n## Usage\n\nusage text that is also long enough to matter\n"

func TestDegradedRewrite_Unit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, old, new string
		bad            bool
		lost           []string
	}{
		{"exactly half", "aaaaaaaaaa", "aaaaa", true, nil},
		{"just over half", "aaaaaaaaaa", "aaaaaa", false, nil},
		{"forty percent", "aaaaaaaaaa", "aaaa", true, nil},
		{"empty old", "", "x", false, nil},
		{"lost heading", "## A\nx\n## B\ny\n", "## A\nx and more text\n", true, []string{"B"}},
		{"renamed heading", "## Setup\nxxxx\n", "## Installation\nxxxx\n", true, []string{"Setup"}},
		{"case and accents only", "## Caffè\nxxxx\n", "## CAFFE\nxxxx\n", false, nil},
		{"duplicate heading", "## A\nx\n## A\ny\n", "## A\nx and y and more\n", true, []string{"A"}},
		{"heading in a fence", "## A\n```\n## B\n```\n", "## A\n```\nother\n```\n", false, nil},
		{"reorder", "## A\nxx\n## B\nyy\n", "## B\nyy\n## A\nxx\n", false, nil},
		{"h3 ignored", "## A\n### Sub\nxxxxxxxx\n", "## A\n### Other\nxxxxxxxx\n", false, nil},
	} {
		d, bad := degradedRewrite(tc.old, tc.new, nil)
		if bad != tc.bad || strings.Join(d.Sections, "|") != strings.Join(tc.lost, "|") {
			t.Errorf("%s: bad=%v sections=%v", tc.name, bad, d.Sections)
		}
	}
	// A scaffold skips the section rule, never the size rule.
	if _, bad := degradedRewrite("## A\nxxxx\n", "## Z\nxxxx\n", []string{"a"}); bad {
		t.Error("scaffold: a renamed heading must pass")
	}
	if _, bad := degradedRewrite("## A\nxxxxxxxxxxxxxxxx\n", "# E\n", []string{"a"}); !bad {
		t.Error("scaffold: the size rule must still refuse")
	}
}

// AC-write-guards-9, AC-write-guards-10, AC-write-guards-11, AC-write-guards-12.
// (AC-write-guards-15, the docs and the decision file, is internal/repodocs's.)
func TestConceptWrite_DegradedRewrite(t *testing.T) {
	t.Parallel()
	s, k := degServer(t)
	if res := degWrite(t, s, "manutenzione/p", degOld, ""); res.IsError {
		t.Fatalf("create: %s", resultText(res))
	}
	_, hash := degBody(t, k, "manutenzione/p")

	res := degWrite(t, s, "manutenzione/p", "# T\n", "")
	if !res.IsError || !strings.HasPrefix(resultText(res), "degraded_rewrite: ") || !strings.Contains(resultText(res), "bytes against") {
		t.Fatalf("size: %s", resultText(res))
	}
	if b, _ := degBody(t, k, "manutenzione/p"); b != degOld {
		t.Fatal("the page changed on a refusal")
	}
	// A renamed heading, even with a bigger body, names the old one.
	res = degWrite(t, s, "manutenzione/p", strings.Replace(degOld, "## Setup", "## Installation", 1), "")
	if !res.IsError || !strings.Contains(resultText(res), `"Setup"`) {
		t.Fatalf("rename: %s", resultText(res))
	}
	// A reorder and an h3 change pass.
	reordered := "# T\n\n## Usage\n\nusage text that is also long enough to matter\n\n## Setup\n\nsome setup text that is long enough to matter here\n"
	if res := degWrite(t, s, "manutenzione/p", reordered, ""); res.IsError {
		t.Fatalf("reorder: %s", resultText(res))
	}
	// A stale if_match is still stale_write.
	res = degWrite(t, s, "manutenzione/p", "# T\n", `,"if_match":"`+hash+`"`)
	if !res.IsError || !strings.HasPrefix(resultText(res), "stale_write") {
		t.Fatalf("stale: %s", resultText(res))
	}
	// force lets it through.
	if res := degWrite(t, s, "manutenzione/p", "# T\n", `,"force":true`); res.IsError {
		t.Fatalf("force: %s", resultText(res))
	}
	// A creating write and a patch are never judged.
	if res := degWrite(t, s, "manutenzione/q", "# Q\n", ""); res.IsError {
		t.Fatalf("create: %s", resultText(res))
	}
	if res := degWrite(t, s, "manutenzione/r", degOld, ""); res.IsError {
		t.Fatal(resultText(res))
	}
	_, h := degBody(t, k, "manutenzione/r")
	res = callTool(t, s, "concept_patch", `{"id":"manutenzione/r","if_match":"`+h+`","edits":[{"old_string":"some setup text that is long enough to matter here","new_string":"s"},{"old_string":"usage text that is also long enough to matter","new_string":"u"}]}`)
	if res.IsError {
		t.Fatalf("patch: %s", resultText(res))
	}
}

// AC-write-guards-12, AC-write-guards-13, AC-write-guards-11 on the batch.
func TestConceptBatch_DegradedRewrite(t *testing.T) {
	t.Parallel()
	s, k := degServer(t)
	for _, id := range []string{"manutenzione/a", "manutenzione/b"} {
		if res := degWrite(t, s, id, degOld, ""); res.IsError {
			t.Fatal(resultText(res))
		}
	}
	_, ha := degBody(t, k, "manutenzione/a")
	_, hb := degBody(t, k, "manutenzione/b")
	op := func(id, h, body, force string) string {
		return `{"op":"write","id":"` + id + `","if_match":"` + h + `","frontmatter":{"type":"Note","title":"T"},"body":` + jsonString(body) + force + `}`
	}
	ok := op("manutenzione/a", ha, degOld+"more\n", "")
	res := callTool(t, s, "concept_batch", `{"operations":[`+ok+`,`+op("manutenzione/b", hb, "# T\n", "")+`]}`)
	if !res.IsError || !strings.HasPrefix(resultText(res), "degraded_rewrite: operation 2 of 2 (manutenzione/b)") {
		t.Fatalf("batch: %s", resultText(res))
	}
	if b, _ := degBody(t, k, "manutenzione/a"); b != degOld {
		t.Fatal("operation 1 was applied")
	}
	res = callTool(t, s, "concept_batch", `{"operations":[`+op("manutenzione/b", hb, "# T\n", `,"force":true`)+`]}`)
	if res.IsError {
		t.Fatalf("forced: %s", resultText(res))
	}
	// A stale if_match is stale_write; a patch with force is refused.
	res = callTool(t, s, "concept_batch", `{"operations":[`+op("manutenzione/a", "stale", "# T\n", "")+`]}`)
	if !res.IsError || !strings.Contains(resultText(res), "stale_write") {
		t.Fatalf("stale: %s", resultText(res))
	}
	res = callTool(t, s, "concept_batch", `{"operations":[{"op":"patch","id":"manutenzione/a","if_match":"`+ha+`","old_string":"x","new_string":"y","force":true}]}`)
	if !res.IsError || !strings.Contains(resultText(res), "force applies to delete and write operations only") {
		t.Fatalf("patch force: %s", resultText(res))
	}
}

// AC-write-guards-18: a page still holding its template's headings may rename
// them; an untemplated one may not; the size rule still applies.
func TestConceptWrite_TemplateScaffoldExemption(t *testing.T) {
	t.Parallel()
	tpl := strings.Replace(fencedSampleTemplate, "title: \"{{title}}\"\n", "title: \"{{title}}\"\nx-template.optional_sections: [Decisions]\n", 1)
	s, k := conceptNewTemplateKB(t, map[string]string{"topic": tpl})
	if res := callTool(t, s, "concept_new", `{"template":"topic","id":"notes/x","vars":{"title":"Q3 plan"}}`); res.IsError {
		t.Fatalf("concept_new: %s", resultText(res))
	}
	// Decisions is optional in the template, so dropping it passes the template
	// checks; only the scaffold exemption keeps degraded_rewrite from refusing it.
	renamed := "# Q3 plan\n\n## Context\n\nwhy we are doing this and what we know so far\n"
	fm := `{"type":"Topic","title":"Q3 plan","shape":"topic"}`
	write := func(id, body, fm string) ToolResult {
		return callTool(t, s, "concept_write", `{"id":"`+id+`","frontmatter":`+fm+`,"body":`+jsonString(body)+`}`)
	}
	if res := write("notes/x", renamed, fm); res.IsError {
		t.Fatalf("scaffold rename refused: %s", resultText(res))
	}
	// Now it no longer holds the template's headings: dropping Context is refused.
	if res := write("notes/x", "# Q3 plan\n\n## Decisions\n\nwhy we are doing this and what we know so far\n", fm); !res.IsError || !strings.HasPrefix(resultText(res), "degraded_rewrite") {
		t.Fatalf("a page that left its scaffold must keep the guard: %s", resultText(res))
	}
	// The same rename on an untemplated page is refused in TestConceptWrite_DegradedRewrite.
	// An emptied templated page still fails the size rule.
	if res := callTool(t, s, "concept_new", `{"template":"topic","id":"notes/a","vars":{"title":"A"}}`); res.IsError {
		t.Fatal(resultText(res))
	}
	if b, _ := degBody(t, k, "notes/a"); len(b) < 4 {
		t.Fatal("fixture body too small")
	}
	res := write("notes/a", "", `{"type":"Topic","title":"A","shape":"topic"}`)
	if !res.IsError || !strings.Contains(resultText(res), "bytes against") {
		t.Fatalf("emptied: %s", resultText(res))
	}
}

// AC-write-guards-19.
func TestAuditRecordsForceOfConceptWrite(t *testing.T) {
	t.Parallel()
	found := false
	for _, f := range auditResourceFields["concept_write"] {
		found = found || f == "force"
	}
	if !found {
		t.Fatal("concept_write does not audit force")
	}
}

// AC-write-guards-14: a dry run reports both guards like a real call.
func TestConceptBatch_DryRunReportsTheWriteGuards(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	page := "---\ntype: Note\ntitle: P\n---\n" + degOld
	s := gateSeed(t, k, map[string]string{"ops/p": page})
	head := gitOut(t, k, "rev-parse", "HEAD")
	_, hash := degBody(t, k, "ops/p")
	rewrite := `{"op":"write","id":"ops/p","if_match":"` + hash + `","frontmatter":{"type":"Note","title":"P"},"body":"# P\n"}`
	res := s.callTool(adminCtx, "concept_batch", json.RawMessage(`{"dry_run":true,"operations":[`+rewrite+`]}`))
	if !res.IsError || !strings.HasPrefix(resultText(res), "degraded_rewrite: operation 1 of 1 (ops/p)") {
		t.Fatalf("dry run: %s", resultText(res))
	}
	res = s.callTool(adminCtx, "concept_batch", json.RawMessage(`{"dry_run":true,"operations":[`+gateWrite("ops/e", "E", escBody(3), true, "")+`]}`))
	refusedCleanly(t, k, head, resultText(res), res.IsError, "escaped_newlines")
}

// The one-line double-encoded body over an existing page is a rewrite that
// drops its sections: degraded_rewrite refuses it before anything is repaired.
func TestDegradedRewrite_OneLineEscapedBodyOverExistingPage(t *testing.T) {
	t.Parallel()
	s, k := degServer(t)
	if res := degWrite(t, s, "manutenzione/p", degOld, ""); res.IsError {
		t.Fatal(resultText(res))
	}
	before, _ := degBody(t, k, "manutenzione/p")
	res := degWrite(t, s, "manutenzione/p", `# T\n\n## Setup\n\nsome setup text that is long enough to matter here\n\n## Usage\n\nusage text that is also long enough to matter\n`, "")
	if !res.IsError || !strings.HasPrefix(resultText(res), "degraded_rewrite:") {
		t.Fatalf("not refused: %s", resultText(res))
	}
	if after, _ := degBody(t, k, "manutenzione/p"); after != before {
		t.Fatalf("page changed: %q", after)
	}
}
