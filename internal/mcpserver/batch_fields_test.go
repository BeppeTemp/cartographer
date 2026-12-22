package mcpserver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A field an operation would ignore is refused by concept_batch and by
// import_session, and nothing is written (#2906).
func TestBatchRefusesFieldsAnOperationDoesNotTake(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := impServer(t, k)
	const page = "manutenzione/test-runbook"
	before, err := k.ReadConcept(page)
	if err != nil {
		t.Fatal(err)
	}
	const fm = `"frontmatter":{"type":"Note","title":"T"}`
	patch := fmt.Sprintf(`"op":"patch","id":%q,"if_match":%q`, page, before.ContentHash)

	cases := []struct {
		name, op string
		want     []string
	}{
		{"write with content", `{"op":"write","id":"imp/x",` + fm + `,"content":"text"}`,
			[]string{"operation 1 of 1 (imp/x)", "field(s) content;", "it takes op, id, frontmatter, body,"}},
		{"delete with if_mach", fmt.Sprintf(`{"op":"delete","id":%q,"if_mach":"stale"}`, page),
			[]string{"field(s) if_mach;", "it takes op, id, if_match, force"}},
		{"patch with body", `{` + patch + `,"frontmatter":{"title":"Changed"},"body":"ignored"}`,
			[]string{"a patch operation does not take the field(s) body"}},
		{"write with unset", `{"op":"write","id":"imp/x",` + fm + `,"unset":["title"]}`,
			[]string{"a write operation does not take the field(s) unset"}},
		{"write with frontmatter_append", `{"op":"write","id":"imp/x",` + fm + `,"frontmatter_append":{"tags":["a"]}}`,
			[]string{"a write operation does not take the field(s) frontmatter_append"}},
		{"unknown key sent empty", `{"op":"write","id":"imp/x",` + fm + `,"content":""}`,
			[]string{"field(s) content;"}},
		{"hint", `{"op":"write","id":"imp/x",` + fm + `,"indexentry":true}`,
			[]string{"field(s) indexentry;", "did you mean index_entry?"}},
		{"unknown key in an edits item", `{` + patch + `,"edits":[{"old_string":"a","new_string":"b","replaceall":true}]}`,
			[]string{"edit 1 of 1: an edits item does not take the field(s) replaceall", "did you mean replace_all?"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			check := func(tool, msg string, refused bool) {
				t.Helper()
				if !refused {
					t.Fatalf("%s accepted the operation: %s", tool, msg)
				}
				for _, w := range c.want {
					if !strings.Contains(msg, w) {
						t.Errorf("%s: %q does not contain %q", tool, msg, w)
					}
				}
			}
			r := callTool(t, s, "concept_batch", `{"operations":[`+c.op+`]}`)
			check("concept_batch", resultText(r), r.IsError)
			session := impBegin(t, s)
			r = callTool(t, s, "import_session", fmt.Sprintf(`{"action":"add","session":%q,"operations":[%s]}`, session, c.op))
			check("import_session", resultText(r), r.IsError)
			if r := callTool(t, s, "import_session", fmt.Sprintf(`{"action":"abort","session":%q}`, session)); r.IsError {
				t.Fatal(resultText(r))
			}
			after, err := k.ReadConcept(page)
			if err != nil || after.ContentHash != before.ContentHash {
				t.Fatalf("the page changed: %v", err)
			}
			if _, err := k.ReadConcept("imp/x"); err == nil {
				t.Fatal("imp/x was written")
			}
		})
	}
}

// blankFields are the fields a blank of each Go type decodes into.
var blankFields = map[string][]string{
	"string":                  {"body", "old_string", "new_string"},
	"bool":                    {"force", "index_entry", "replace_all"},
	"[]interface {}":          {"unset", "edits"},
	"map[string]interface {}": {"frontmatter", "frontmatter_append", "frontmatter_remove"},
}

// The schema declares the union of the fields: an unused one sent empty passes.
func TestBatchAcceptsUnusedFieldsSentEmpty(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	const page = "manutenzione/test-runbook"
	hash := readHash(t, k, page)
	caps := batchCaps{maxOps: conceptBatchMaxOps, maxBytes: conceptBatchMaxTotalBytes}
	for _, blank := range []any{nil, "", false, []any{}, map[string]any{}} {
		// fill sets to blank the unused fields whose JSON type decodes it.
		fill := func(set map[string]any, unused ...string) map[string]any {
			for _, f := range unused {
				if blank == nil || slices.Contains(blankFields[fmt.Sprintf("%T", blank)], f) {
					set[f] = blank
				}
			}
			return set
		}
		ops := map[string]map[string]any{
			"write": fill(map[string]any{"id": "batch/new", "frontmatter": map[string]any{"type": "Note"}, "body": "x"},
				"old_string", "new_string", "replace_all", "edits", "unset", "frontmatter_append", "frontmatter_remove"),
			"patch": fill(map[string]any{"id": page, "if_match": hash, "frontmatter": map[string]any{"title": "T"}},
				"body", "force", "index_entry"),
			"delete": fill(map[string]any{"id": page},
				"body", "old_string", "new_string", "replace_all", "edits", "unset", "index_entry",
				"frontmatter", "frontmatter_append", "frontmatter_remove"),
		}
		for op, set := range ops {
			set["op"] = op
			raw, err := json.Marshal(set)
			if err != nil {
				t.Fatal(err)
			}
			// A delete may be blocked by a link of the fixture: past the field check.
			_, err = batchPreflight(authLocalContext(), k, []json.RawMessage{raw}, caps, nil)
			if err != nil && !strings.HasPrefix(err.Error(), "inbound_links") {
				t.Errorf("%s with %#v: %v", op, blank, err)
			}
		}
	}
}
