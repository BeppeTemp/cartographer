package mcpserver

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// AC-import-session-1: the existing concept_batch tests (tools_batch_test.go,
// policy_write_test.go, dryrun_test.go) pass unchanged beside this file.
//
// AC-import-session-2: batchPreflight refuses every invalid operation shape
// with the text the concept_batch handler answers, and writes nothing.
func TestBatchPreflightRefusalsEqualTheHandler(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	if err := k.CreateMapWithContract("strictmap", "Strict Map", "map",
		[]string{"Runbook"}, kb.MapContract{}); err != nil {
		t.Fatalf("CreateMapWithContract: %v", err)
	}
	hash := readHash(t, k, "manutenzione/test-runbook")
	note := map[string]any{"type": "Note"}

	tooMany := make([]map[string]any, conceptBatchMaxOps+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"op": "write", "id": "batch/many-" + strconv.Itoa(i), "frontmatter": note, "body": "x"}
	}
	bigBody := strings.Repeat("a", conceptBatchMaxTotalBytes/2+100)

	cases := []struct {
		name string
		ops  []map[string]any
	}{
		{"empty", []map[string]any{}},
		{"too many", tooMany},
		{"duplicate id", []map[string]any{
			{"op": "write", "id": "batch/dup", "frontmatter": note, "body": "x"},
			{"op": "write", "id": "batch/dup", "frontmatter": note, "body": "y"},
		}},
		{"invalid id", []map[string]any{{"op": "write", "id": "../escape", "frontmatter": note}}},
		{"missing op", []map[string]any{{"id": "batch/no-op", "frontmatter": note}}},
		{"invalid op", []map[string]any{{"op": "move", "id": "batch/mv", "frontmatter": note}}},
		{"write without frontmatter", []map[string]any{{"op": "write", "id": "batch/no-fm", "body": "x"}}},
		{"update without if_match", []map[string]any{{"op": "write", "id": "manutenzione/test-runbook", "frontmatter": map[string]any{"type": "Runbook"}}}},
		{"wrong if_match", []map[string]any{{"op": "patch", "id": "manutenzione/test-runbook", "if_match": "wrong", "old_string": "x", "new_string": "y"}}},
		{"patch without edits", []map[string]any{{"op": "patch", "id": "manutenzione/test-runbook", "if_match": hash}}},
		{"delete not found", []map[string]any{{"op": "delete", "id": "batch/ghost"}}},
		{"delete with a body", []map[string]any{{"op": "delete", "id": "manutenzione/test-runbook", "body": "x"}}},
		{"strict ontology", []map[string]any{{"op": "write", "id": "strictmap/bad", "frontmatter": note, "body": "x"}}},
		{"aggregate bytes", []map[string]any{
			{"op": "write", "id": "batch/big-one", "frontmatter": note, "body": bigBody},
			{"op": "write", "id": "batch/big-two", "frontmatter": note, "body": bigBody},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args, err := json.Marshal(map[string]any{"operations": c.ops})
			if err != nil {
				t.Fatal(err)
			}
			res, err := toolConceptBatch(k, nil).Handler(authLocalContext(), args)
			if err != nil || !res.IsError || len(res.Content) == 0 {
				t.Fatalf("handler: want an application error, got %+v, %v", res, err)
			}
			var raws []json.RawMessage
			for _, op := range c.ops {
				b, _ := json.Marshal(op)
				raws = append(raws, b)
			}
			caps := batchCaps{maxOps: conceptBatchMaxOps, maxBytes: conceptBatchMaxTotalBytes, overHint: importSessionHint}
			prep, err := batchPreflight(authLocalContext(), k, raws, caps, nil)
			var ref *batchRefusal
			if prep != nil || !errors.As(err, &ref) {
				t.Fatalf("batchPreflight = %v, %v; want a *batchRefusal", prep, err)
			}
			if ref.Error() != res.Content[0].Text {
				t.Fatalf("preflight text = %q, handler text = %q", ref.Error(), res.Content[0].Text)
			}
		})
	}
}
