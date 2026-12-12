package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

const (
	wgEmail = "jane.doe@acme-sample.it"
	wgSeed  = "---\ntype: Note\ntitle: C\n---\n# C\n\nline\n"
)

// AC-pii-net-3: a concept_write, a concept_patch and a concept_batch op that
// introduce an address succeed, and the result's findings hold one
// personal_data finding that names the kind and the body, not the address.
func TestWriteGate_PersonalDataIsReportedNotRefused(t *testing.T) {
	t.Parallel()
	k := gateKB(t)
	s := gateSeed(t, k, map[string]string{"ops/clean": wgSeed})
	head := gitOut(t, k, "rev-parse", "HEAD")

	check := func(name, text string, isErr bool) {
		t.Helper()
		if isErr {
			t.Fatalf("%s refused: %s", name, text)
		}
		if n := strings.Count(text, `"check":"personal_data"`); n != 1 {
			t.Fatalf("%s: %d personal_data findings, want 1: %s", name, n, text)
		}
		if !strings.Contains(text, "personal data: Email in body") {
			t.Fatalf("%s: finding does not name kind and body: %s", name, text)
		}
		if strings.Contains(text, wgEmail) || strings.Contains(text, "jane.doe") {
			t.Fatalf("%s: result echoes the address: %s", name, text)
		}
	}

	args, _ := json.Marshal(map[string]any{"id": "ops/w", "frontmatter": map[string]string{"type": "Note", "title": "W"}, "body": "# W\n\nSee [C](clean.md). Mail " + wgEmail + "\n", "index_entry": true})
	text, isErr := callJSON(t, s, adminCtx, "concept_write", string(args))
	check("concept_write", text, isErr)

	cd, _ := k.ReadConcept("ops/clean")
	pargs, _ := json.Marshal(map[string]string{"id": "ops/clean", "old_string": "line", "new_string": "line " + wgEmail, "if_match": cd.ContentHash})
	text, isErr = callJSON(t, s, adminCtx, "concept_patch", string(pargs))
	check("concept_patch", text, isErr)

	text, isErr = callJSON(t, s, adminCtx, "concept_batch", gateBatch(gateWrite("ops/b", "B", "# B\n\nSee [C](clean.md). Mail "+wgEmail+"\n", true, "")))
	check("concept_batch", text, isErr)

	if gitOut(t, k, "rev-parse", "HEAD") == head {
		t.Fatal("no commit was made")
	}
	for _, id := range []string{"ops/w", "ops/b"} {
		if _, err := k.ReadConcept(okf.ConceptID(id)); err != nil {
			t.Errorf("%s not written: %v", id, err)
		}
	}
}
