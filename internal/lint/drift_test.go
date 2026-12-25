package lint

import (
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// D357: the drift audit's checks and fixes.

func driftRun(t *testing.T, files map[string]string) []Finding {
	t.Helper()
	k := tempKB(t)
	for rel, content := range files {
		writeFile(t, k.DataRoot(), rel, content)
	}
	findings, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	return findings
}

func TestTitleH1Mismatch_PicksTheGoodSide(t *testing.T) {
	t.Parallel()
	// The reproduction: a decorative title over a real heading.
	f := findingsOf(driftRun(t, map[string]string{
		"arch/a.md": "---\ntype: Note\ntitle: \"🚀\"\n---\n# Server B real\n",
	}), "title_h1_mismatch")
	if len(f) != 1 || f[0].Fix == nil || f[0].Fix.Kind != FixSetValue || f[0].Fix.Field != "title" || f[0].Fix.To != "Server B real" {
		t.Fatalf("decorative title: %+v", f)
	}
	// Both fail: judgement, no fix.
	f = findingsOf(driftRun(t, map[string]string{
		"arch/a.md": "---\ntype: Note\ntitle: \"🚀\"\n---\n# Deploy 🚀 now\n",
	}), "title_h1_mismatch")
	if len(f) != 1 || f[0].Fix != nil {
		t.Fatalf("both bad: %+v", f)
	}
	// A good title keeps winning.
	f = findingsOf(driftRun(t, map[string]string{
		"arch/a.md": "---\ntype: Note\ntitle: Server B\n---\n# Something else\n",
	}), "title_h1_mismatch")
	if len(f) != 1 || f[0].Fix == nil || f[0].Fix.Kind != FixSyncH1 || f[0].Fix.To != "Server B" {
		t.Fatalf("good title: %+v", f)
	}
}

func TestMissingTitle_Fix(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, page, want string }{
		{"h1", "---\ntype: Note\n---\n# Real heading\n", "Real heading"},
		{"decorative h1 falls to the stem", "---\ntype: Note\n---\n# 🚀\n", "My page"},
		{"stem", "---\ntype: Note\n---\nno heading\n", "My page"},
	}
	for _, c := range cases {
		f := findingsOf(driftRun(t, map[string]string{"arch/my-page.md": c.page}), "missing_title")
		if len(f) != 1 || f[0].Fix == nil || f[0].Fix.Kind != FixSetValue || f[0].Fix.Field != "title" || f[0].Fix.To != c.want {
			t.Errorf("%s: %+v", c.name, f)
		}
	}
	// A non-slug stem and no usable heading: nothing to derive.
	f := findingsOf(driftRun(t, map[string]string{"arch/My Page.md": "---\ntype: Note\n---\nno heading\n"}), "missing_title")
	if len(f) != 1 || f[0].Fix != nil {
		t.Errorf("non-slug stem: %+v", f)
	}
}

func TestRepeatedLink(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"arch/a.md": "---\ntype: Note\ntitle: A\n---\n# A\n\nSee [b](b.md) and again [the b page](b.md) here; also `[b](b.md)` in code.\n\nA new paragraph may link [b](b.md) once.\n\n```\n[b](b.md) [b](b.md)\n```\n",
		"arch/b.md": "---\ntype: Note\ntitle: B\n---\n# B\n",
	}
	f := findingsOf(driftRun(t, files), "repeated_link")
	if len(f) != 1 || f[0].Path != "arch/a.md" || f[0].Fix == nil || f[0].Fix.Kind != FixUnlinkRepeat || f[0].Fix.Field != "b.md" {
		t.Fatalf("findings: %+v", f)
	}
	// Different targets, or one per paragraph or list item: silent.
	for _, body := range []string{"[b](b.md) and [c](c.md)\n", "- [b](b.md)\n- [b](b.md)\n", "[b](b.md)\n\n[b](b.md)\n", "![x](i.png) ![x](i.png)\n"} {
		files["arch/a.md"] = "---\ntype: Note\ntitle: A\n---\n# A\n\n" + body
		if f := findingsOf(driftRun(t, files), "repeated_link"); len(f) != 0 {
			t.Errorf("%q flagged: %+v", body, f)
		}
	}
}

func TestUnlinkRepeats(t *testing.T) {
	t.Parallel()
	body := "x [b](b.md) y [the b page](b.md) z [c](c.md) [c](c.md)\n\n[b](b.md) [b](b.md)\n"
	got, ok := UnlinkRepeats(body, "b.md")
	want := "x [b](b.md) y the b page z [c](c.md) [c](c.md)\n\n[b](b.md) b\n"
	if !ok || got != want {
		t.Fatalf("got %q ok=%v, want %q", got, ok, want)
	}
	if again, ok := UnlinkRepeats(got, "b.md"); ok || again != got {
		t.Errorf("not idempotent: %q", again)
	}
}

func TestUnknownType(t *testing.T) {
	t.Parallel()
	tmpl := "---\ntype: Service\ntitle: Service\n---\n# {{title}}\n"
	page := func(typ string) string { return "---\ntype: " + typ + "\ntitle: P\n---\n# P\n" }
	// No templates and no strict map: no palette, silent.
	if f := findingsOf(driftRun(t, map[string]string{"arch/p.md": page("WhateverIWant")}), "unknown_type"); len(f) != 0 {
		t.Fatalf("no palette: %+v", f)
	}
	k := tempKB(t)
	writeFile(t, k.Root, "templates/service.md", tmpl)
	writeFile(t, k.DataRoot(), "arch/_map.md", "---\ntype: Map\nkind: map\ntitle: Arch\ntemplates: [service]\n---\n# Arch\n")
	writeFile(t, k.DataRoot(), "arch/a.md", page("service"))
	writeFile(t, k.DataRoot(), "arch/b.md", page("Gizmo"))
	writeFile(t, k.DataRoot(), "arch/c.md", page("Service"))
	// A map that has not adopted types: its undeclared type is the KB's to
	// declare, and kb_review's template_proposal proposes it (D947).
	writeFile(t, k.DataRoot(), "free/_map.md", "---\ntype: Map\nkind: map\ntitle: Free\n---\n# Free\n")
	writeFile(t, k.DataRoot(), "free/d.md", page("Gizmo"))
	f, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	got := findingsOf(f, "unknown_type")
	if len(got) != 2 {
		t.Fatalf("findings: %+v", got)
	}
	if got[0].Path != "arch/a.md" || got[0].Fix == nil || got[0].Fix.Field != "type" || got[0].Fix.To != "Service" {
		t.Errorf("case variant: %+v", got[0])
	}
	// An undeclared type in a map that adopted types: the message names the
	// fix (#688).
	if got[1].Path != "arch/b.md" || got[1].Fix != nil || !strings.Contains(got[1].Message, "template_proposal") {
		t.Errorf("unknown: %+v", got[1])
	}
}

func TestUnknownType_StrictMapPalette(t *testing.T) {
	t.Parallel()
	f := findingsOf(driftRun(t, map[string]string{
		"strict/_map.md": "---\ntype: Map\nkind: map\ntitle: S\nconcept_types: [Alpha, Beta]\n---\n# S\n",
		"strict/y.md":    "---\ntype: Gamma\ntitle: Y\n---\n# Y\n",
		"other/x.md":     "---\ntype: Gamma\ntitle: X\n---\n# X\n",
	}), "unknown_type")
	// other/x.md sits in a folder that adopted no types: not a finding (D947).
	if len(f) != 1 || f[0].Path != "strict/y.md" {
		t.Fatalf("findings: %+v", f)
	}
}

// A type another strict map declares is still refused by this one (#896).
func TestUnknownType_OtherStrictMapsType(t *testing.T) {
	t.Parallel()
	f := findingsOf(driftRun(t, map[string]string{
		"a/_map.md": "---\ntype: Map\nkind: map\ntitle: A\nconcept_types: [Source]\n---\n# A\n",
		"b/_map.md": "---\ntype: Map\nkind: map\ntitle: B\nconcept_types: [Note]\n---\n# B\n",
		"a/ok.md":   "---\ntype: Source\ntitle: OK\n---\n# OK\n",
		"b/x.md":    "---\ntype: Source\ntitle: X\n---\n# X\n",
	}), "unknown_type")
	if len(f) != 1 || f[0].Path != "b/x.md" || !strings.Contains(f[0].Message, "map's concept_types") {
		t.Fatalf("findings: %+v", f)
	}
}

// AC-type-spellings-5
func TestValueCaseVariant(t *testing.T) {
	t.Parallel()
	page := func(status string) string {
		return "---\ntype: Note\ntitle: P\nstatus: " + status + "\n---\n# P\n"
	}
	files := map[string]string{
		"arch/a.md": page("active"), "arch/b.md": page("active"), "arch/c.md": page("Active"),
		"arch/d.md": page("done"),
	}
	f := findingsOf(driftRun(t, files), "value_case_variant")
	if len(f) != 1 || f[0].Path != "arch/c.md" || f[0].Fix == nil || f[0].Fix.To != "active" || f[0].Fix.Field != "status" {
		t.Fatalf("majority: %+v", f)
	}
	// A tie: both sides reported, none fixed.
	delete(files, "arch/b.md")
	f = findingsOf(driftRun(t, files), "value_case_variant")
	if len(f) != 2 || f[0].Fix != nil || f[1].Fix != nil {
		t.Fatalf("tie: %+v", f)
	}
	// A map whose contract constrains status owns it (invalid_field_value).
	files["arch/_map.md"] = "---\ntype: Map\nkind: map\ntitle: A\nfield_values.status: [active, done]\n---\n# A\n"
	if f = findingsOf(driftRun(t, files), "value_case_variant"); len(f) != 0 {
		t.Fatalf("constrained: %+v", f)
	}
}

// typedPages adds n pages of type typ under arch/, named after prefix.
func typedPages(files map[string]string, prefix, typ string, n int) {
	for i := range n {
		files[fmt.Sprintf("arch/%s%d.md", prefix, i)] = "---\ntype: " + typ + "\ntitle: P\n---\n# P\n"
	}
}

// wantTypeFix asserts that value_case_variant reports exactly n pages named
// after prefix, each with a fix of type to "to".
func wantTypeFix(t *testing.T, findings []Finding, prefix, to string, n int) {
	t.Helper()
	got := findingsOf(findings, "value_case_variant")
	if len(got) != n {
		t.Fatalf("want %d findings on %s pages: %+v", n, prefix, got)
	}
	for _, f := range got {
		if !strings.HasPrefix(f.Path, "arch/"+prefix) || f.Fix == nil || f.Fix.Kind != FixSetValue || f.Fix.Field != "type" || f.Fix.To != to {
			t.Fatalf("want type -> %q on %s pages: %+v", to, prefix, f)
		}
	}
}

func TestValueCaseVariant_Type(t *testing.T) {
	t.Parallel()
	// AC-type-spellings-1
	files := map[string]string{}
	typedPages(files, "upper", "Runbook", 2)
	typedPages(files, "lower", "runbook", 1)
	wantTypeFix(t, driftRun(t, files), "lower", "Runbook", 1)
	// AC-type-spellings-2
	typedPages(files, "lower", "runbook", 2)
	f := findingsOf(driftRun(t, files), "value_case_variant")
	if len(f) != 4 {
		t.Fatalf("tie: %+v", f)
	}
	for _, x := range f {
		if x.Fix != nil || !strings.Contains(x.Message, "pick one spelling") || !strings.HasPrefix(x.Message, "type ") {
			t.Fatalf("tie: %+v", x)
		}
	}
}

// AC-type-spellings-4
func TestValueCaseVariant_TypeKeyedWins(t *testing.T) {
	t.Parallel()
	for _, keyed := range []string{"Source", "IngestUnit"} {
		files := map[string]string{}
		typedPages(files, "lower", strings.ToLower(keyed), 4)
		typedPages(files, "keyed", keyed, 1)
		wantTypeFix(t, driftRun(t, files), "lower", keyed, 4)
	}
	// Service is recognised in any case: the majority decides.
	files := map[string]string{}
	typedPages(files, "lower", "service", 4)
	typedPages(files, "upper", "Service", 1)
	wantTypeFix(t, driftRun(t, files), "upper", "service", 1)
}

// AC-type-spellings-4
func TestValueCaseVariant_TypeContractKeyWins(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"required_fields.Runbook: [title]", "field_values.Runbook.severity: [low]"} {
		files := map[string]string{"arch/_map.md": "---\ntype: Map\nkind: map\ntitle: A\n" + key + "\n---\n# A\n"}
		typedPages(files, "lower", "runbook", 3)
		typedPages(files, "upper", "Runbook", 1)
		wantTypeFix(t, driftRun(t, files), "lower", "Runbook", 3)
	}
}

// AC-type-spellings-3
func TestValueCaseVariant_TypeSilentWhenUnknownTypeReports(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.Root, "templates/runbook.md", "---\ntype: Runbook\ntitle: Runbook\n---\n# {{title}}\n")
	writeFile(t, k.DataRoot(), "arch/_map.md", "---\ntype: Map\nkind: map\ntitle: A\ntemplates: [runbook]\n---\n# A\n")
	files := map[string]string{}
	typedPages(files, "lower", "runbook", 2)
	typedPages(files, "upper", "Runbook", 1)
	for rel, content := range files {
		writeFile(t, k.DataRoot(), rel, content)
	}
	f, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := findingsOf(f, "unknown_type"); len(got) != 2 {
		t.Fatalf("unknown_type: %+v", got)
	}
	// The palette spelling wins over the majority: a fix to "runbook" would be
	// undone by unknown_type.
	if got := findingsOf(f, "value_case_variant"); len(got) != 0 {
		t.Fatalf("value_case_variant: %+v", got)
	}
}

// Two maps whose per-type keys name one type in two cases: no page is moved off
// the spelling its own map's rules are looked up by.
func TestValueCaseVariant_TypeOwnMapKeyKeeps(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"required_fields.%s: [title]", "field_values.%s.severity: [low]"} {
		f := driftRun(t, map[string]string{
			"a/_map.md": "---\ntype: Map\nkind: map\ntitle: A\n" + fmt.Sprintf(key, "Runbook") + "\n---\n# A\n",
			"b/_map.md": "---\ntype: Map\nkind: map\ntitle: B\n" + fmt.Sprintf(key, "runbook") + "\n---\n# B\n",
			"a/x.md":    "---\ntype: Runbook\ntitle: X\n---\n# X\n",
			"a/y.md":    "---\ntype: Runbook\ntitle: Y\n---\n# Y\n",
			"b/z.md":    "---\ntype: runbook\ntitle: Z\n---\n# Z\n",
		})
		if got := findingsOf(f, "value_case_variant"); len(got) != 0 {
			t.Fatalf("%s: findings: %+v", key, got)
		}
	}
}

// Two strict maps that list one type in two cases each keep their own spelling.
func TestValueCaseVariant_TypeOwnStrictMapKeeps(t *testing.T) {
	t.Parallel()
	f := driftRun(t, map[string]string{
		"a/_map.md": "---\ntype: Map\nkind: map\ntitle: A\nconcept_types: [Runbook]\n---\n# A\n",
		"b/_map.md": "---\ntype: Map\nkind: map\ntitle: B\nconcept_types: [runbook]\n---\n# B\n",
		"a/x.md":    "---\ntype: Runbook\ntitle: X\n---\n# X\n",
		"a/y.md":    "---\ntype: Runbook\ntitle: Y\n---\n# Y\n",
		"b/z.md":    "---\ntype: runbook\ntitle: Z\n---\n# Z\n",
	})
	if got := findingsOf(f, "value_case_variant"); len(got) != 0 {
		t.Fatalf("findings: %+v", got)
	}
}

// The spelling a page's own map names wins over the KB-wide count, and a tie
// lists only the spellings that tie.
func TestValueCaseVariant_TypeOwnMapSpellingWins(t *testing.T) {
	t.Parallel()
	mapOf := func(typ string) string {
		return "---\ntype: Map\nkind: map\ntitle: M\nrequired_fields." + typ + ": [title]\n---\n# M\n"
	}
	files := map[string]string{"a/_map.md": mapOf("Runbook"), "b/_map.md": mapOf("runbook")}
	for rel, typ := range map[string]string{
		"a/own": "Runbook", "a/other": "runbook",
		"b/own": "runbook", "b/own2": "runbook", "b/other": "Runbook",
		"c/upper": "Runbook", "c/lower": "runbook", "c/lower2": "RUNBOOK",
	} {
		files[rel+".md"] = "---\ntype: " + typ + "\ntitle: T\n---\n# T\n"
	}
	// Runbook 3, runbook 4: a/other leaves the majority for its map's spelling.
	got := map[string]string{}
	for _, f := range findingsOf(driftRun(t, files), "value_case_variant") {
		if f.Fix != nil {
			got[f.Path] = f.Fix.To
		}
	}
	want := map[string]string{"a/other.md": "Runbook", "b/other.md": "runbook", "c/upper.md": "runbook", "c/lower2.md": "runbook"}
	if !maps.Equal(got, want) {
		t.Fatalf("fixes: %v", got)
	}
	// Runbook 4, runbook 4, RUNBOOK 1: a tie for c, still a fix in a and b.
	files["c/upper2.md"] = files["c/upper.md"]
	for _, f := range findingsOf(driftRun(t, files), "value_case_variant") {
		switch {
		case !strings.HasPrefix(f.Path, "c/"):
			if f.Fix == nil {
				t.Fatalf("tie, named by its map: %+v", f)
			}
		case f.Fix != nil || strings.Contains(f.Message, `also spelled "RUNBOOK"`) || strings.Contains(f.Message, `, "RUNBOOK"`):
			t.Fatalf("tie: %+v", f)
		}
	}
}

// A map's per-type key in another case never outranks a type the server matches
// exactly: no fix moves a page off the keyed spelling.
func TestValueCaseVariant_TypeKeyedBeatsOwnMapKey(t *testing.T) {
	t.Parallel()
	for _, keyed := range []string{"Source", "IngestPlan", "IngestUnit", "Contradiction"} {
		lower := strings.ToLower(keyed)
		files := map[string]string{"a/_map.md": "---\ntype: Map\nkind: map\ntitle: A\nrequired_fields." + lower + ": [title]\n---\n# A\n"}
		for rel, typ := range map[string]string{
			"a/keyed": keyed, "a/named": lower, "a/named2": lower, "a/named3": lower,
			"a/shout": strings.ToUpper(keyed), "b/other": lower,
		} {
			files[rel+".md"] = "---\ntype: " + typ + "\ntitle: T\n---\n# T\n"
		}
		got := map[string]string{}
		for _, f := range findingsOf(driftRun(t, files), "value_case_variant") {
			if f.Fix == nil {
				t.Fatalf("%s: %+v", keyed, f)
			}
			got[f.Path] = f.Fix.To
		}
		if want := map[string]string{"a/shout.md": keyed, "b/other.md": keyed}; !maps.Equal(got, want) {
			t.Fatalf("%s: fixes: %v", keyed, got)
		}
	}
}

func TestUnmappedFolder(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"loose/a.md":          "---\ntype: Note\ntitle: A\n---\n# A\n",
		"mapped/_map.md":      "---\ntype: Map\nkind: map\ntitle: M\n---\n# M\n",
		"mapped/b.md":         "---\ntype: Note\ntitle: B\n---\n# B\n",
		"mapped/dossier/x.md": "---\ntype: Note\ntitle: X\n---\n# X\n",
		"empty-dir/.keep":     "",
	}
	f := findingsOf(driftRun(t, files), "unmapped_folder")
	if len(f) != 1 || f[0].Path != "loose" || f[0].Fix == nil || f[0].Fix.Kind != FixScaffoldMap || f[0].Fix.Field != "loose" || f[0].Fix.To != "Loose" {
		t.Fatalf("findings: %+v", f)
	}
}

// A folder whose name no map can bear gets a finding with no fix: the dry run
// of kb_repair must not plan what the apply refuses.
func TestUnmappedFolderWithAnInvalidNameOffersNoFix(t *testing.T) {
	t.Parallel()
	files := map[string]string{"sp ace/a.md": "---\ntype: Note\ntitle: A\n---\n# A\n"}
	f := findingsOf(driftRun(t, files), "unmapped_folder")
	if len(f) != 1 || f[0].Fix != nil || !strings.Contains(f[0].Message, "not a valid map name") {
		t.Fatalf("findings: %+v", f)
	}
}

func TestStrayFile(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"arch/a.md":                "---\ntype: Note\ntitle: A\n---\n# A\n",
		"arch/notes.txt":           "stray",
		"arch/dossier/index.md":    "---\ntype: Note\ntitle: D\n---\n# D\n",
		"arch/dossier/diagram.png": "asset",
		"arch/.DS_Store":           "junk",
		"arch/cache.pyc":           "junk",
		"top.txt":                  "stray",
	}
	f := findingsOf(driftRun(t, files), "stray_file")
	var paths []string
	for _, x := range f {
		paths = append(paths, x.Path)
		if x.Fix != nil {
			t.Errorf("%+v", x)
		}
	}
	if strings.Join(paths, ",") != "arch/notes.txt,top.txt" {
		t.Fatalf("paths: %v", paths)
	}
}

// A page in a map that has not adopted types is no unknown_type finding (D947),
// and that silence must not skip the checks that come after it on the same
// page: value_case_variant still reports its status.
func TestUnknownTypeSkipsNothingElse(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.Root, "templates/service.md", "---\ntype: Service\ntitle: Service\n---\n# {{title}}\n")
	writeFile(t, k.DataRoot(), "free/_map.md", "---\ntype: Map\nkind: map\ntitle: Free\n---\n# Free\n")
	writeFile(t, k.DataRoot(), "free/a.md", "---\ntype: Gizmo\ntitle: A\nstatus: Active\n---\n# A\n")
	writeFile(t, k.DataRoot(), "free/b.md", "---\ntype: Note\ntitle: B\nstatus: active\n---\n# B\n")
	writeFile(t, k.DataRoot(), "free/c.md", "---\ntype: Note\ntitle: C\nstatus: active\n---\n# C\n")
	f, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := findingsOf(f, "unknown_type"); len(got) != 0 {
		t.Fatalf("an undeclared type in a map that adopted none is no finding: %+v", got)
	}
	if got := findingsOf(f, "value_case_variant"); len(got) != 1 || got[0].Path != "free/a.md" {
		t.Fatalf("value_case_variant must still run on the page: %+v", got)
	}
}

// #2185: a page written into a folder that is not a declared Map is an
// unmapped_folder at write time, naming the closest declared Maps, only when
// the KB declares at least one Map.
func TestScopedCheck_UnmappedFolderOnWrite(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "ops/_map.md", "---\ntype: Map\nkind: map\ntitle: Ops\n---\n# Ops\n")
	writeFile(t, k.DataRoot(), "ops/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n")
	writeFile(t, k.DataRoot(), "opz/b.md", "---\ntype: Note\ntitle: B\n---\n# B\n")
	f := findingsOf(ScopedCheck(k, []okf.ConceptID{"opz/b", "ops/a"}), "unmapped_folder")
	if len(f) != 1 || f[0].Path != "opz" || !strings.Contains(f[0].Message, "closest declared maps: ops") || !strings.Contains(f[0].Message, "map_create") {
		t.Fatalf("findings: %+v", f)
	}

	legacy := tempKB(t)
	writeFile(t, legacy.DataRoot(), "opz/b.md", "---\ntype: Note\ntitle: B\n---\n# B\n")
	if f := findingsOf(ScopedCheck(legacy, []okf.ConceptID{"opz/b"}), "unmapped_folder"); len(f) != 0 {
		t.Fatalf("a KB with no declared Map is unjudged: %+v", f)
	}
}

// CheckType is the write path's unknown_type: it reports what Run reports on
// the same page, and only that (#2220).
func TestCheckTypeAgreesWithRun(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.Root, "templates/note.md", "---\ntype: Note\ntitle: Note\n---\n# {{title}}\n")
	writeFile(t, k.DataRoot(), "arch/_map.md", "---\ntype: Map\nkind: map\ntitle: Arch\ntemplates: [note]\n---\n# Arch\n")
	pages := map[string]string{
		"arch/a": "---\ntype: note\ntitle: A\n---\n# A\n",
		"arch/b": "---\ntype: Gizmo\ntitle: B\n---\n# B\n",
		"arch/c": "---\ntype: Note\ntitle: C\n---\n# C\n",
	}
	for id, c := range pages {
		writeFile(t, k.DataRoot(), id+".md", c)
	}
	all, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for id, c := range pages {
		var want, got []string
		for _, f := range findingsOf(all, "unknown_type") {
			if f.Path == okf.IDToPath(okf.ConceptID(id)) {
				want = append(want, f.Message)
			}
		}
		for _, f := range CheckType(k, okf.ConceptID(id), c) {
			got = append(got, f.Message)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: CheckType %q, Run %q", id, got, want)
		}
	}
	if len(CheckType(k, "arch/a", pages["arch/a"])) != 1 {
		t.Fatal("fixture: the case variant is not reported")
	}
}

// #2710: a hand-made folder with a reserved Map name is invisible to every
// read, so lint names it once, with the reason and no fix.
func TestReservedNameFolderIsReported(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"services/web.md": "---\ntype: Service\ntitle: Web\n---\n# Web\n",
		"arch/a.md":       "---\ntype: Note\ntitle: A\n---\n# A\n",
	}
	f := findingsOf(driftRun(t, files), "unmapped_folder")
	var got []Finding
	for _, x := range f {
		if x.Path == "services" {
			got = append(got, x)
		}
	}
	if len(got) != 1 || got[0].Fix != nil || !strings.Contains(got[0].Message, "reserved name: rename the folder") {
		t.Fatalf("findings: %+v", f)
	}
}

// #2710: the finding follows the scope, and a _map.md does not make the
// folder a Map.
func TestReservedNameFolderScopeAndDescriptor(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "services/_map.md", "---\ntype: Map\nkind: map\ntitle: S\n---\n# S\n")
	writeFile(t, k.DataRoot(), "arch/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n")
	count := func(scope string) int {
		t.Helper()
		fs, err := Run(k, scope, false)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range findingsOf(fs, "unmapped_folder") {
			if f.Path == "services" {
				n++
			}
		}
		return n
	}
	if n := count(""); n != 1 {
		t.Fatalf("whole run with a _map.md: %d findings, want 1", n)
	}
	if n := count("services"); n != 1 {
		t.Fatalf("scope services: %d findings, want 1", n)
	}
	if n := count("arch"); n != 0 {
		t.Fatalf("scope arch: %d findings, want 0", n)
	}
}

// A finding on a type an access rule selects by, in any case, says so; it names
// no rule, and a status finding says nothing.
func TestValueCaseVariant_TypeSaysAnAccessRuleSelects(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	for i, typ := range []string{"Runbook", "Runbook", "runbook", "Note", "note"} {
		writeFile(t, k.DataRoot(), fmt.Sprintf("p%d.md", i), "---\ntype: "+typ+"\nstatus: active\ntitle: p\n---\n# p\n")
	}
	writeFile(t, k.DataRoot(), "s.md", "---\ntype: Other\nstatus: Active\ntitle: s\n---\n# s\n")
	run := func() map[string]string {
		findings, err := Run(k, "", false)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, f := range findings {
			if f.Check == "value_case_variant" {
				out[f.Path] = f.Message
			}
		}
		return out
	}
	for path, msg := range run() {
		if strings.Contains(msg, AccessRuleNote) {
			t.Errorf("%s: no rules, yet %q", path, msg)
		}
	}
	k.RoleTypes = func() []string { return []string{"RUNBOOK", "Note"} }
	got := run()
	if msg := got["p2.md"]; !strings.HasSuffix(msg, "; "+AccessRuleFixNote) {
		t.Errorf("fix: %q", msg)
	}
	if msg := got["p3.md"]; !strings.HasSuffix(msg, "pick one spelling; "+AccessRuleNote) {
		t.Errorf("tie: %q", msg)
	}
	if msg := got["s.md"]; msg == "" || strings.Contains(msg, AccessRuleNote) {
		t.Errorf("status: %q", msg)
	}
}
