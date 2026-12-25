package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// D357: the repairs of the drift audit, end to end through kb_repair.

func driftWrite(t *testing.T, k *kb.KB, rel, content string) {
	t.Helper()
	abs := filepath.Join(k.DataRoot(), rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitOpAs("test: "+rel, "", ""); err != nil {
		t.Fatal(err)
	}
}

func repairApply(t *testing.T, s *Server, check string) map[string]any {
	t.Helper()
	return repairCall(t, s, `{"check":"`+check+`","dry_run":false}`)
}

func readRaw(t *testing.T, k *kb.KB, id string) string {
	t.Helper()
	cd, err := k.ReadConcept(okf.ConceptID(id))
	if err != nil {
		t.Fatal(err)
	}
	return cd.FrontmatterRaw + "\n---\n" + cd.Body
}

// The reproduction of D357 decision 1: the decorative title no longer wins.
func TestRepairTitleH1_DecorativeTitleTakesTheHeading(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "ops/rocket.md", "---\ntype: Note\ntitle: \"🚀\"\n---\n# Server B real\n")
	out := repairApply(t, s, "title_h1_mismatch")
	if out["applied"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	got := readRaw(t, k, "ops/rocket")
	if !strings.Contains(got, "title: Server B real") || !strings.Contains(got, "# Server B real") || strings.Contains(got, "🚀") {
		t.Fatalf("page:\n%s", got)
	}
	if again := repairApply(t, s, "title_h1_mismatch"); again["applied"].(float64) != 0 {
		t.Fatalf("not idempotent: %v", again)
	}
}

func TestRepairMissingTitle(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "ops/with-heading.md", "---\ntype: Note\n---\n# The heading\n")
	driftWrite(t, k, "ops/from-stem.md", "---\ntype: Note\n---\nno heading\n")
	out := repairApply(t, s, "missing_title")
	if out["applied"].(float64) != 2 {
		t.Fatalf("out = %v", out)
	}
	if got := readRaw(t, k, "ops/with-heading"); !strings.Contains(got, "title: The heading") {
		t.Fatalf("page:\n%s", got)
	}
	if got := readRaw(t, k, "ops/from-stem"); !strings.Contains(got, "title: From stem") {
		t.Fatalf("page:\n%s", got)
	}
	if again := repairApply(t, s, "missing_title"); again["applied"].(float64) != 0 {
		t.Fatalf("not idempotent: %v", again)
	}
}

func TestRepairStringifiedList_BareScalars(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "ops/p.md", "---\ntype: Note\ntitle: P\ntags: \"x, y\"\nprovenance: \"Talk, 2024\"\nrelated: backup\n---\n# P\n")
	if out := repairApply(t, s, "stringified_list"); out["applied"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	cd, _ := k.ReadConcept("ops/p")
	fm, _ := okf.ParseFrontmatter(cd.FrontmatterRaw)
	for field, want := range map[string]string{"tags": "x|y", "provenance": "Talk, 2024", "related": "backup"} {
		v, _ := fm.Get(field)
		list, ok := v.([]string)
		if !ok || strings.Join(list, "|") != want {
			t.Errorf("%s = %#v, want [%s]", field, v, want)
		}
	}
}

func TestRepairRepeatedLink(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "ops/b.md", "---\ntype: Note\ntitle: B\n---\n# B\n")
	driftWrite(t, k, "ops/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n\nSee [b](b.md) and [the b note](b.md).\n")
	if out := repairApply(t, s, "repeated_link"); out["applied"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	if got := readRaw(t, k, "ops/a"); !strings.Contains(got, "See [b](b.md) and the b note.") {
		t.Fatalf("page:\n%s", got)
	}
	if again := repairApply(t, s, "repeated_link"); again["applied"].(float64) != 0 {
		t.Fatalf("not idempotent: %v", again)
	}
}

func TestRepairUnknownType_OnlyWhenOneKnownTypeMatches(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "../templates/service.md", "---\ntype: Service\ntitle: Service\n---\n# {{title}}\n")
	driftWrite(t, k, "ops/svc.md", "---\ntype: service\ntitle: S\n---\n# S\n")
	driftWrite(t, k, "ops/odd.md", "---\ntype: Gadget\ntitle: G\n---\n# G\n")
	out := repairApply(t, s, "unknown_type")
	if out["applied"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	if got := readRaw(t, k, "ops/svc"); !strings.Contains(got, "type: Service") {
		t.Fatalf("page:\n%s", got)
	}
	if got := readRaw(t, k, "ops/odd"); !strings.Contains(got, "type: Gadget") {
		t.Fatalf("a judgement was guessed:\n%s", got)
	}
}

func TestRepairValueCaseVariant(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	for _, id := range []string{"a", "b"} {
		driftWrite(t, k, "free/"+id+".md", "---\ntype: Note\ntitle: "+id+"\nstatus: active\n---\n# x\n")
	}
	driftWrite(t, k, "free/c.md", "---\ntype: Note\ntitle: c\nstatus: Active\n---\n# c\n")
	if out := repairApply(t, s, "value_case_variant"); out["applied"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	if got := readRaw(t, k, "free/c"); !strings.Contains(got, "status: active") {
		t.Fatalf("page:\n%s", got)
	}
}

// AC-type-spellings-6, AC-type-spellings-8
func TestRepairValueCaseVariant_Type(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	for _, id := range []string{"a", "b"} {
		driftWrite(t, k, "ops/"+id+".md", "---\ntype: Runbook\ntitle: "+id+"\n---\n# "+id+"\n")
	}
	// No write gate for this check: a minority spelling is accepted.
	res := callTool(t, s, "concept_write", `{"index_entry":true,"id":"ops/c","frontmatter":{"type":"runbook","title":"c"},"body":"# c\n\nSee [a](a.md).\n"}`)
	if res.IsError {
		t.Fatalf("write refused: %s", res.Content[0].Text)
	}
	before := commitCount(t, k)
	dry := repairCall(t, s, `{"check":"value_case_variant"}`)
	if dry["planned_total"].(float64) != 1 || commitCount(t, k) != before {
		t.Fatalf("dry run = %v", dry)
	}
	if out := repairApply(t, s, "value_case_variant"); out["applied"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	for _, id := range []string{"a", "b", "c"} {
		if got := readRaw(t, k, "ops/"+id); !strings.Contains(got, "type: Runbook") {
			t.Fatalf("%s:\n%s", id, got)
		}
	}
	if again := repairApply(t, s, "value_case_variant"); again["applied"].(float64) != 0 {
		t.Fatalf("not idempotent: %v", again)
	}
}

// Only a call that names value_case_variant, without unattended, moves a page
// into or out of a type an access rule selects by; every other repair leaves it
// and says so.
func TestRepairValueCaseVariant_TypeRoleRuleHeld(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	for _, id := range []string{"a", "b"} {
		driftWrite(t, k, "ops/"+id+".md", "---\ntype: runbook\ntitle: "+id+"\n---\n# "+id+"\n")
	}
	driftWrite(t, k, "ops/c.md", "---\ntype: Runbook\ntitle: c\n---\n# c\n")
	store := auth.NewScopedTokenStore([]auth.ScopedToken{{Token: "t", Principal: "r", Policy: auth.Policy{
		Permissions: []auth.Permission{{KB: "kb-a", Types: []string{"Runbook"}}},
	}}})
	k.RoleTypes = func() []string { return store.SelectedTypes("kb-a") }
	const note = "held back: 1, an access rule selects pages by this type and the fix changes who reaches them; name value_case_variant without unattended to apply"
	kept := func(call string) {
		t.Helper()
		if got := readRaw(t, k, "ops/c"); !strings.Contains(got, "type: Runbook") {
			t.Fatalf("%s rewrote a role-selected type:\n%s", call, got)
		}
	}
	for _, args := range []string{
		`{"check":"*"}`,
		`{"check":["*"]}`,
		`{"check":"*","dry_run":false}`,
		`{"check":"value_case_variant","unattended":true}`,
		`{"check":"value_case_variant","dry_run":false,"unattended":true}`,
		`{"check":["value_case_variant"],"unattended":true}`,
		`{"check":["value_case_variant"],"dry_run":false,"unattended":true}`,
		`{"check":"auto","dry_run":false}`,
	} {
		if out := repairCall(t, s, args); out["held_back"] != note {
			t.Errorf("%s: held_back = %v", args, out["held_back"])
		}
		kept(args)
	}
	stagedAutoRepair(context.Background(), k, []string{"value_case_variant"}, 10)
	kept("the background repair")
	findings, err := lint.Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if n := countRoleHeld(k, findings); n != 1 {
		t.Errorf("countRoleHeld = %d, want 1", n)
	}
	for _, args := range []string{`{"check":"value_case_variant"}`, `{"check":["value_case_variant","*"]}`} {
		out := repairCall(t, s, args)
		if _, held := out["held_back"]; held {
			t.Errorf("%s holds back: %v", args, out)
		}
	}
	repairCall(t, s, `{"check":["value_case_variant"],"dry_run":false}`)
	if got := readRaw(t, k, "ops/c"); !strings.Contains(got, "type: runbook") {
		t.Fatalf("a call naming the check must apply it:\n%s", got)
	}
}

func TestRepairUnmappedFolder_ScaffoldsWhatMapCreateWrites(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "loose-notes/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n")
	before := commitCount(t, k)
	dry := repairCall(t, s, `{"check":"unmapped_folder"}`)
	if dry["planned_total"].(float64) != 1 || commitCount(t, k) != before {
		t.Fatalf("dry run = %v", dry)
	}
	out := repairApply(t, s, "unmapped_folder")
	if out["applied"].(float64) != 1 || commitCount(t, k) != before+1 {
		t.Fatalf("out = %v", out)
	}
	raw, err := os.ReadFile(filepath.Join(k.DataRoot(), "loose-notes", "_map.md"))
	if err != nil {
		t.Fatal(err)
	}
	// The descriptor map_create writes for a plain map, with no contract.
	want := "---\ntype: Map\ntitle: Loose notes\nkind: map\n---\n# Loose notes\n"
	if string(raw) != want {
		t.Fatalf("_map.md:\n%s\nwant:\n%s", raw, want)
	}
	c, err := k.ReadMapContract("loose-notes")
	if err != nil || c.Kind != "map" {
		t.Fatalf("contract %+v, err %v", c, err)
	}
	if again := repairApply(t, s, "unmapped_folder"); again["applied"].(float64) != 0 || commitCount(t, k) != before+1 {
		t.Fatalf("not idempotent: %v", again)
	}
}

// repair-on-write handles concept checks only: a folder check never runs there.
func TestRepairOnWriteSkipsFolderChecks(t *testing.T) {
	t.Parallel()
	got := map[string]bool{}
	for _, c := range repairOnWriteChecks() {
		got[c] = true
	}
	if got["unmapped_folder"] || got["contract_legacy_key"] || !got["missing_title"] {
		t.Fatalf("checks = %v", got)
	}
}

// The heartbeat repairs a folder with no descriptor, and the pages in it, in
// one run: the scaffold comes first so the pages are fixed inside a map.
func TestStagedAutoRepair_ScaffoldsFoldersAndFixesTheirPages(t *testing.T) {
	t.Parallel()
	k, _ := repairKB(t, 0)
	driftWrite(t, k, "loose/untitled.md", "---\ntype: Note\n---\n# Untitled one\n")
	r := stagedAutoRepair(context.Background(), k, lint.AutoRepairChecks(), 50)
	if r.applied["unmapped_folder"] != 1 || r.applied["missing_title"] != 1 {
		t.Fatalf("applied = %v, skipped = %v, errs = %v", r.applied, r.skipped, r.errs)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "loose", "_map.md")); err != nil {
		t.Fatal(err)
	}
	if got := readRaw(t, k, "loose/untitled"); !strings.Contains(got, "title: Untitled one") {
		t.Fatalf("page:\n%s", got)
	}
}

// AC-child-under-flat-page-3
func TestRepairExpandedAmbiguous_FinishesTheExpansionOverTheStub(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "ops/other.md", "---\ntype: Note\ntitle: Other\n---\n# Other\n\nSee [page](page.md).\n")
	driftWrite(t, k, "ops/page.md", "---\ntype: Note\ntitle: Page\n---\n# Page\n\nSee [other](other.md) and [b](page/b.md).\n")
	driftWrite(t, k, "ops/page/index.md", "---\ntype: Index\ntitle: Page\n---\n# Page\n\n- [a](a.md)\n- [gone](gone.md)\n")
	driftWrite(t, k, "ops/page/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n\nPart of [page](../page.md).\n")
	driftWrite(t, k, "ops/page/b.md", "---\ntype: Note\ntitle: B\n---\n# B\n\nPart of [page](../page.md).\n")
	out := repairApply(t, s, "expanded_ambiguous")
	if out["applied"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "ops", "page.md")); err == nil {
		t.Error("the flat file is still there")
	}
	raw, err := os.ReadFile(filepath.Join(k.DataRoot(), "ops", "page", "index.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := "---\ntype: Note\ntitle: Page\n---\n# Page\n\nSee [other](../other.md) and [b](b.md).\n\n- [a](a.md)\n"
	if string(raw) != want {
		t.Errorf("index.md:\n%s\nwant:\n%s", raw, want)
	}
	fs, err := lint.Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		if strings.HasPrefix(f.Path, "ops/page") || strings.HasPrefix(f.Path, "ops/other") {
			t.Errorf("finding left: %+v", f)
		}
	}
}

// AC-child-under-flat-page-4
func TestRepairExpandedAmbiguous_LeavesAWrittenIndexAlone(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"A line somebody wrote.", "- [ask Ops before rotating](gone.md)", "- [My own note](a.md)"} {
		written := "---\ntype: Index\ntitle: Page\n---\n# Page\n\n" + line + "\n"
		k, s := repairKB(t, 0)
		driftWrite(t, k, "ops/page.md", "---\ntype: Note\ntitle: Page\n---\n# Page\n")
		driftWrite(t, k, "ops/page/index.md", written)
		read := func() string {
			flat, _ := os.ReadFile(filepath.Join(k.DataRoot(), "ops", "page.md"))
			idx, _ := os.ReadFile(filepath.Join(k.DataRoot(), "ops", "page", "index.md"))
			return string(flat) + "\x00" + string(idx)
		}
		before := read()
		fs, err := lint.Run(k, "", false)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			if f.Check == "expanded_ambiguous" && f.Fix != nil {
				t.Errorf("fix offered over a written index.md: %+v", f.Fix)
			}
		}
		if out := repairApply(t, s, "expanded_ambiguous"); out["applied"].(float64) != 0 {
			t.Fatalf("out = %v", out)
		}
		if after := read(); after != before {
			t.Errorf("files changed: %q -> %q", before, after)
		}
	}
}

func TestRepairExpandedMissingIndex_WritesTheStubOnlyWhenExplicit(t *testing.T) {
	t.Parallel()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "ops/Legacy-Dossier/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n")
	driftWrite(t, k, "ops/Legacy-Dossier/b.md", "---\ntype: Note\ntitle: B\n---\n# B\n")
	before := commitCount(t, k)
	dry := repairCall(t, s, `{"check":"expanded_missing_index"}`)
	if dry["planned_total"].(float64) != 1 || commitCount(t, k) != before {
		t.Fatalf("dry run = %v", dry)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "ops", "Legacy-Dossier", "index.md")); err == nil {
		t.Fatal("the dry run wrote the index")
	}
	out := repairApply(t, s, "expanded_missing_index")
	if out["applied"].(float64) != 1 || commitCount(t, k) != before+1 {
		t.Fatalf("out = %v", out)
	}
	raw, err := os.ReadFile(filepath.Join(k.DataRoot(), "ops", "Legacy-Dossier", "index.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := "---\ntype: Index\ntitle: Legacy Dossier\n---\n# Legacy Dossier\n\n- [a](a.md)\n- [b](b.md)\n"
	if string(raw) != want {
		t.Fatalf("index.md:\n%s\nwant:\n%s", raw, want)
	}
	findings, err := lint.Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if strings.HasPrefix(f.Path, "ops/Legacy-Dossier/") && (f.Check == "expanded_missing_index" || f.Check == "index_incomplete" || f.Check == "orphan") {
			t.Errorf("the stub left a finding: %+v", f)
		}
	}
	if again := repairApply(t, s, "expanded_missing_index"); again["applied"].(float64) != 0 {
		t.Fatalf("not idempotent: %v", again)
	}
}

// The unattended repair never writes an index: only an explicit kb_repair does.
func TestRepairExpandedMissingIndex_IsNotAutoRepairSafe(t *testing.T) {
	t.Parallel()
	s, ok := lint.Spec("expanded_missing_index")
	if !ok || s.AutoRepairSafe || len(s.FixKinds) != 1 || s.FixKinds[0] != lint.FixWriteIndexStub {
		t.Fatalf("spec = %+v", s)
	}
}
