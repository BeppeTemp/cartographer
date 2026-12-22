package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// #2936: the hint names a file that exists, for the folder and the
// extensionless form of a skill, and only to a grant of the whole KB.
func TestConceptReadNamesTheSkillFile(t *testing.T) {
	t.Parallel()
	s, k := graphToolKBWithKB(t, map[string]string{"ops/alpha.md": "x\n"})
	dir := filepath.Join(k.Root, "skills", "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	full := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}})
	for _, id := range []string{"skills/demo", "skills/demo/SKILL"} {
		args := `{"id":"` + id + `"}`
		for _, ctx := range []requestContext{adminCtx, full} {
			text, isErr := callJSON(t, s, ctx, "concept_read", args)
			if !isErr || !strings.Contains(text, `artifact_read path "skills/demo/SKILL.md"`) {
				t.Errorf("%s: %q", id, text)
			}
		}
		if text, _ := callJSON(t, s, narrowCtx, "concept_read", args); strings.Contains(text, "artifact_read") {
			t.Errorf("%s: a scoped token was told of the file: %q", id, text)
		}
	}
	for _, id := range []string{"skills/nope", "skills/nope/SKILL", "skills/nope/SKILL.md", "skills/demo/references/guide"} {
		if text, _ := callJSON(t, s, full, "concept_read", `{"id":"`+id+`"}`); strings.Contains(text, "artifact_read") {
			t.Errorf("%s: a missing file was named: %q", id, text)
		}
	}
}

// #2936: a name that differs only in case is a name that was not checked, on a
// file system that ignores case too.
func TestGateCheckWarnsOnCaseOnlyDifference(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{"ops/alpha.md": "[x](gone.md)\n"})
	for given, real := range map[string]string{
		"Ops": "ops", "ops/Alpha": "ops/alpha", "Ops/alpha": "ops/alpha",
		"ops/Alpha.md": "ops/alpha", "Ops/index": "ops/index", "ops/Index": "ops/index",
	} {
		args := `{"changed_ids":["` + given + `"]}`
		out := decodeJSON(t, mustText(t, s, "gate_check", args))
		if n := out["lint_count"].(float64); n != 0 {
			t.Errorf("%s: %v findings, want nothing checked: %v", given, n, out)
		}
		w := gateWarnings(t, s, args)
		if len(w) != 1 || !strings.Contains(w[0], `"`+real+`" differs only in case`) ||
			!strings.Contains(w[0], "nothing was checked for it") {
			t.Errorf("%s: warnings %q", given, w)
		}
	}
	for _, exact := range []string{"ops", "ops/alpha", "ops/index"} {
		if w := gateWarnings(t, s, `{"changed_ids":["`+exact+`"]}`); w != nil {
			t.Errorf("%s: warnings %q", exact, w)
		}
	}
}

// #2936: an empty operation list gets one answer whatever the scope of the
// writer; every other refusal of a scoped token stays closed.
func TestEmptyOperationsAnswerIsTheSameUnderAMapScope(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{"ops/alpha.md": "x\n"})
	full := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}})
	narrow := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"ops"}}}})
	for tool, args := range map[string]string{
		"concept_batch":  `{"operations":[]}`,
		"import_session": `{"action":"add","operations":[]}`,
	} {
		want, _ := callJSON(t, s, full, tool, args)
		got, isErr := callJSON(t, s, narrow, tool, args)
		if !isErr || got != want || !strings.Contains(got, "empty list") {
			t.Errorf("%s: scoped %q, full %q", tool, got, want)
		}
	}
	for _, args := range []string{`{}`, `{"operations":null}`, `{"operations":[{}]}`} {
		if got, _ := callJSON(t, s, narrow, "concept_batch", args); strings.Contains(got, "argument") && !strings.Contains(got, "the arguments are not valid") {
			t.Errorf("%s: scoped token told %q", args, got)
		}
	}
}

// #2936: a legal id "agents" beside AGENTS.md is no typo of it, and once
// deleted it stays silent.
func TestGateCheckAgentsIDBesideAgentsFile(t *testing.T) {
	t.Parallel()
	s, k := graphToolKBWithKB(t, map[string]string{"ops/agents.md": "x\n"})
	if _, err := k.CommitOpAs("test: seed", "", ""); err != nil {
		t.Fatal(err)
	}
	mustText(t, s, "concept_delete", `{"id":"ops/agents"}`)
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "ops", "AGENTS.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := gateWarnings(t, s, `{"changed_ids":["ops/agents"]}`); w != nil {
		t.Errorf("warnings %q", w)
	}
}

// #2936: a page written as listed is checked, NFD file names included; another
// Unicode form or folding of it is warned about on every file system.
func TestGateCheckNamesAsListed(t *testing.T) {
	t.Parallel()
	const nfd, nfc = "ops/cafe\u0301", "ops/caf\u00e9"
	s := graphToolKB(t, map[string]string{nfd + ".md": "[x](gone.md)\n", "ops/stra\u00dfe.md": "x\n"})
	out := decodeJSON(t, mustText(t, s, "gate_check", `{"changed_ids":["`+nfd+`"]}`))
	if out["lint_count"].(float64) == 0 || out["warnings"] != nil {
		t.Errorf("NFD page written as listed: %v", out)
	}
	for _, id := range []string{nfc, "ops/strasse"} {
		w := gateWarnings(t, s, `{"changed_ids":["`+id+`"]}`)
		if len(w) != 1 || !strings.Contains(w[0], `"`+id+`"`) {
			t.Errorf("%s: warnings %q", id, w)
		}
	}
}

// #2936: a scope not written as listed is unknown to gate_check, lint and
// validate; the forms that are stay accepted.
func TestScopeMustBeWrittenAsListed(t *testing.T) {
	t.Parallel()
	s := graphToolKB(t, map[string]string{"ops/alpha.md": "x\n"})
	for _, tool := range []string{"gate_check", "lint", "validate"} {
		args := func(scope string) string {
			if tool == "gate_check" {
				return `{"changed_ids":[],"scope":"` + scope + `"}`
			}
			return `{"scope":"` + scope + `"}`
		}
		for _, scope := range []string{"Ops", "OPS/", "ops/Alpha", "Ops/alpha.md", "ops/ALPHA.MD"} {
			if text, isErr := callJSON(t, s, adminCtx, tool, args(scope)); !isErr || !strings.Contains(text, "unknown scope") {
				t.Errorf("%s %s: %q", tool, scope, text)
			}
		}
		for _, scope := range []string{"ops", "ops/", "ops/alpha", "ops/alpha.md"} {
			if text, isErr := callJSON(t, s, adminCtx, tool, args(scope)); isErr {
				t.Errorf("%s %s: %q", tool, scope, text)
			}
		}
	}
}
