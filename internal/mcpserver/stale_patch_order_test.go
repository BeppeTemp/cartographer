package mcpserver

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// #2532: the hash is compared before the edits are matched, and the id is
// validated before the index_entry creation check.
func TestConceptPatch_StaleIfMatchWinsOverMissingOldString(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	if text, isErr := callJSON(t, s, adminCtx, "concept_write", cwArgs("pages/stale", "Stale", "# Stale\n\nalpha\n", nil)); isErr {
		t.Fatal(text)
	}
	d, err := k.ReadConcept(okf.ConceptID("pages/stale"))
	if err != nil {
		t.Fatal(err)
	}
	first := `{"id":"pages/stale","if_match":"` + d.ContentHash + `","edits":[{"old_string":"alpha","new_string":"beta"}]}`
	if text, isErr := callJSON(t, s, adminCtx, "concept_patch", first); isErr {
		t.Fatal(text)
	}
	cur, _ := k.ReadConcept(okf.ConceptID("pages/stale"))
	for _, a := range []string{first, `{"id":"pages/stale","if_match":"` + d.ContentHash + `","old_string":"alpha","new_string":"gamma"}`} {
		text, isErr := callJSON(t, s, adminCtx, "concept_patch", a)
		if !isErr || !strings.Contains(text, "stale_write") || strings.Contains(text, "old_string_not_found") || !strings.Contains(text, cur.ContentHash) {
			t.Fatalf("want stale_write with the current hash, got %v %s", isErr, text)
		}
	}
	// A current hash with a missing old_string still reports the edit.
	text, isErr := callJSON(t, s, adminCtx, "concept_patch", `{"id":"pages/stale","if_match":"`+cur.ContentHash+`","old_string":"nope","new_string":"x"}`)
	if !isErr || !strings.Contains(text, "old_string_not_found") {
		t.Fatalf("got %s", text)
	}
	// Through concept_batch.
	text, isErr = callJSON(t, s, adminCtx, "concept_batch", `{"operations":[{"op":"patch","id":"pages/stale","if_match":"`+d.ContentHash+`","old_string":"alpha","new_string":"z"}]}`)
	if !isErr || !strings.Contains(text, "stale_write") {
		t.Fatalf("batch: %s", text)
	}
}

func TestConceptWrite_IndexEntryWithBadIDAnswersInvalidID(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	plain, isErr := callJSON(t, s, adminCtx, "concept_write", cwArgs("infra/../x", "X", "# X\n", nil))
	if !isErr {
		t.Fatal("want an error")
	}
	with, isErr := callJSON(t, s, adminCtx, "concept_write", cwArgs("infra/../x", "X", "# X\n", map[string]any{"index_entry": true}))
	if !isErr || strings.Contains(with, "applies only to a creation") || with != plain {
		t.Fatalf("plain %q, with %q", plain, with)
	}
}

func TestConceptPatch_FrontmatterOnlyAndUnsetStale(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	if text, isErr := callJSON(t, s, adminCtx, "concept_write", cwArgs("pages/fm", "Fm", "# Fm\n", map[string]any{})); isErr {
		t.Fatal(text)
	}
	d, _ := k.ReadConcept(okf.ConceptID("pages/fm"))
	if text, isErr := callJSON(t, s, adminCtx, "concept_patch", `{"id":"pages/fm","if_match":"`+d.ContentHash+`","frontmatter":{"title":"Fm2"}}`); isErr {
		t.Fatal(text)
	}
	for _, a := range []string{
		`{"id":"pages/fm","if_match":"` + d.ContentHash + `","frontmatter":{"title":"Fm3"}}`,
		`{"id":"pages/fm","if_match":"` + d.ContentHash + `","unset":["title"]}`,
	} {
		text, isErr := callJSON(t, s, adminCtx, "concept_patch", a)
		if !isErr || !strings.Contains(text, "stale_write") {
			t.Fatalf("got %v %s", isErr, text)
		}
	}
}

func TestIndexPatch_StaleIfMatchWinsOverMissingOldString(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	seedIndexMaps(t, k, mapFiles("pages", ""))
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	_, h, err := k.IndexHash("pages")
	if err != nil {
		t.Fatal(err)
	}
	if text, isErr := callJSON(t, s, adminCtx, "index_patch", `{"path":"pages","if_match":"`+h+`","old_string":"[Old]","new_string":"[Older]"}`); isErr {
		t.Fatal(text)
	}
	_, cur, _ := k.IndexHash("pages")
	text, isErr := callJSON(t, s, adminCtx, "index_patch", `{"path":"pages","if_match":"`+h+`","edits":[{"old_string":"[Old]","new_string":"x"}]}`)
	if !isErr || !strings.HasPrefix(text, "stale_write: "+okf.ErrStaleWrite.Error()) || strings.Contains(text, "old_string_not_found") || !strings.Contains(text, cur) {
		t.Fatalf("got %v %s", isErr, text)
	}
}
