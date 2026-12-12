package provisioning_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

func TestKBArchiveNames(t *testing.T) {
	root := makeKBWithArchives(t, map[string][]string{"journal": {"a.md"}, "entities": {"b.md"}, "skills": {"c.md"}, ".omc": {"d.md"}})
	got := strings.Join(contract.KBArchiveNames(root), ",")
	if got != "entities,journal" {
		t.Errorf("archives = %q, want entities,journal", got)
	}
	if n := contract.KBArchiveNames(t.TempDir()); len(n) != 0 {
		t.Errorf("no data/: %v", n)
	}
}

func fiveArchives() contract.GuideKB {
	return contract.GuideKB{Name: "work-kb", Archives: []string{"backlog", "clients", "incidents", "infra", "notes"}}
}

// The guide is paid by every handshake of every generic client (D1097), like
// the tool descriptions: pin the neutral part, curated bodies are outside it.
func TestRenderGuide_Budget(t *testing.T) {
	const (
		sectionBudget = 2613 // bytes: measured 2583 with the three procedures and the longest feedback bullet (github, with the route without the skill; 2547 custom, 2166 off; D1925, #1316, #2146, D285), plus 30
		routingBudget = 338  // bytes: measured 308 (five archives), plus at most 10 %
	)
	// Every mode of feedback.destination must fit: the custom bullet is the longest.
	for _, mode := range []string{"", "github", "custom", "off"} {
		n := len(contract.GuideOperational(false, guideProcs(), mode))
		t.Logf("operational section (feedback %q): %d bytes", mode, n)
		if n > sectionBudget {
			t.Errorf("the guide's operational section is %d bytes with feedback %q, over its budget of %d: it is paid by every handshake of every connection, trim it or raise the budget deliberately", n, mode, sectionBudget)
		}
	}
	section := contract.GuideOperational(false, guideProcs(), "")
	full := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{Routed: true, Procedures: guideProcs()})
	routing := strings.TrimSuffix(strings.TrimSuffix(full, section), "\n\n")
	t.Logf("routing paragraph: %d bytes", len(routing))
	if len(routing) > routingBudget || len(routing) > 512 {
		t.Errorf("a KB's routing paragraph is %d bytes, over its budget of %d: it is paid by every handshake of every connection, trim it or raise the budget deliberately", len(routing), routingBudget)
	}
}

func guideProcs() []contract.ProcedureLine {
	var out []contract.ProcedureLine
	for _, p := range skillbundle.Procedures() {
		out = append(out, contract.ProcedureLine{Short: p.Short, UseWhen: p.UseWhen})
	}
	return out
}

// #1316: the cold-start section, only for a writer on an empty KB whose maps
// are none and none hidden, and that did not opt out; D285 budget for it.
func TestRenderGuide_ColdStart(t *testing.T) {
	const marker = "This KB is empty."
	const coldBudget = 302 // bytes: measured 274, plus at most 10 % (D285)
	empty := contract.GuideKB{Name: "kb-a"}
	cases := []struct {
		name string
		kb   contract.GuideKB
		opts contract.GuideOptions
		want bool
	}{
		{"empty routed", empty, contract.GuideOptions{Routed: true}, true},
		{"empty per-KB", empty, contract.GuideOptions{}, true},
		{"read-only", empty, contract.GuideOptions{ReadOnly: true}, false},
		{"hidden maps", contract.GuideKB{Name: "kb-a", ArchivesHidden: true}, contract.GuideOptions{}, false},
		{"with maps", contract.GuideKB{Name: "kb-a", Archives: []string{"notes"}}, contract.GuideOptions{}, false},
		{"preamble none", contract.GuideKB{Name: "kb-a", SkipPreamble: true, Curated: "x"}, contract.GuideOptions{}, false},
	}
	for _, c := range cases {
		g := contract.RenderGuide([]contract.GuideKB{c.kb}, c.opts)
		if got := strings.Contains(g, marker); got != c.want {
			t.Errorf("%s: cold start present = %v, want %v:\n%s", c.name, got, c.want, g)
		}
	}
	g := contract.RenderGuide([]contract.GuideKB{empty}, contract.GuideOptions{})
	i := strings.Index(g, marker)
	section := g[i:strings.Index(g, "Operational instructions:")]
	t.Logf("cold-start section: %d bytes", len(section))
	if len(section) > coldBudget || len(section) > 450 {
		t.Errorf("the cold-start section is %d bytes, over its budget of %d (D285)", len(section), coldBudget)
	}
	for _, frag := range []string{"`map_create`", "kebab-case", "journal", "services", "`services/<id>`", "`concept_write`"} {
		if !strings.Contains(section, frag) {
			t.Errorf("the cold-start section lacks %q:\n%s", frag, section)
		}
	}
}

func TestRenderGuide_ProceduresList(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{Procedures: guideProcs()})
	for _, frag := range []string{"`ingest`", "`conflict-resolve`", "`import`", "`procedure: <name>`", "the whole guide"} {
		if !strings.Contains(g, frag) {
			t.Errorf("guide lacks %q:\n%s", frag, g)
		}
	}
	none := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{})
	if strings.Contains(none, "procedure: <name>") || !strings.Contains(none, "the whole guide") {
		t.Errorf("no procedures: no list, but still the whole-guide line:\n%s", none)
	}
	ro := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{ReadOnly: true, Procedures: guideProcs()})
	if !strings.Contains(ro, "`ingest`") {
		t.Errorf("a read-only guide keeps the list:\n%s", ro)
	}
}

func TestRenderGuide_ClientOnlyLinesAreLeftOut(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{Routed: true})
	for _, frag := range []string{"kb reauthor", "update check", "latest_version", "cartographer-ops", "never run git"} {
		if strings.Contains(g, frag) {
			t.Errorf("the guide carries %q, which needs a Cartographer client", frag)
		}
	}
	if m := regexp.MustCompile("cartographer [a-z]+").FindString(strings.ReplaceAll(g, `"cartographer" server`, "")); m != "" {
		t.Errorf("the guide names a cartographer subcommand: %q", m)
	}
}

func TestRenderGuide_TwoKBsInGivenOrder(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{
		{Name: "kb-a", Archives: []string{"x"}, Curated: "Rules of A."},
		{Name: "work-kb", Curated: "Rules of B."},
	}, contract.GuideOptions{Routed: true})
	a, b := strings.Index(g, "pass `kb: \"kb-a\"`"), strings.Index(g, "pass `kb: \"work-kb\"`")
	if a < 0 || b < a {
		t.Fatalf("routing paragraphs missing or out of order:\n%s", g)
	}
	if strings.Count(g, "Operational instructions:") != 1 {
		t.Errorf("the bullets must appear once:\n%s", g)
	}
	ops := strings.Index(g, "Operational instructions:")
	if !(ops > b && strings.Index(g, "Rules of A.") > ops && strings.Index(g, "Rules of B.") > strings.Index(g, "Rules of A.")) {
		t.Errorf("order must be routing, bullets, curated A, curated B:\n%s", g)
	}
	if !strings.Contains(g, "No maps yet.") {
		t.Errorf("a KB with no archive says so:\n%s", g)
	}
}

func TestRenderGuide_NotRoutedHasNoKBSentence(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{})
	if strings.Contains(g, "`kb` argument") {
		t.Errorf("a per-KB connection has no kb argument:\n%s", g)
	}
}

func TestRenderGuide_HiddenArchives(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{{Name: "kb-a", ArchivesHidden: true}}, contract.GuideOptions{})
	if !strings.Contains(g, "No maps are visible to this connection.") {
		t.Errorf("hidden archives:\n%s", g)
	}
}

func TestRenderGuide_PreambleNone(t *testing.T) {
	one := contract.GuideKB{Name: "kb-a", Curated: "Only A.", SkipPreamble: true}
	two := contract.GuideKB{Name: "work-kb", Curated: "B."}
	if g := contract.RenderGuide([]contract.GuideKB{one, two}, contract.GuideOptions{}); !strings.Contains(g, "Operational instructions:") {
		t.Errorf("one KB opting out must keep the bullets for the other:\n%s", g)
	}
	two.SkipPreamble = true
	g := contract.RenderGuide([]contract.GuideKB{one, two}, contract.GuideOptions{})
	if strings.Contains(g, "Operational instructions:") {
		t.Errorf("every KB opting out drops the bullets:\n%s", g)
	}
	if !strings.Contains(g, "The following directives are the \"kb-a\" KB's own") {
		t.Errorf("the scope sentence stays (D182):\n%s", g)
	}
}

func TestRenderGuide_PlaceholdersStayVerbatim(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{{Name: "kb-a", Curated: "See {{repo:kb-a}} and {{path:docs}}."}}, contract.GuideOptions{})
	if !strings.Contains(g, "See {{repo:kb-a}} and {{path:docs}}.") {
		t.Errorf("a placeholder was rewritten:\n%s", g)
	}
}

func TestRenderGuide_ReadOnlyNamesNoWriteTool(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{Routed: true, ReadOnly: true})
	for _, tool := range []string{"concept_write", "concept_batch", "concept_patch", "log_append", "git_conflict_resolve", "conflicts_list"} {
		if strings.Contains(g, tool) {
			t.Errorf("a read-only guide names %s:\n%s", tool, g)
		}
	}
	if !strings.Contains(g, "read-only") || !strings.Contains(g, "`search`") {
		t.Errorf("a read-only guide says so and keeps orientation:\n%s", g)
	}
	if strings.Contains(g, "workspace bind") {
		t.Errorf("the bridge sentence is not part of the guide:\n%s", g)
	}
}

func TestKBCuratedInstructions_PreambleNone(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "instructions.md"), []byte("<!-- cartographer: preamble: none -->\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body, skip := contract.KBCuratedInstructions(root)
	if body != "Body." || !skip {
		t.Errorf("body=%q skip=%v", body, skip)
	}
}

func writeInstr(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "instructions.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestKBCuratedInstructions_CutAtLineBoundaryWithMarker(t *testing.T) {
	line := strings.Repeat("x", 99) + "\n"
	content := strings.Repeat(line, 1000) // 100000 bytes, over the cap
	body, _ := contract.KBCuratedInstructions(writeInstr(t, content))
	kept := (contract.MaxInstructionsBytes / 100) * 100
	if !strings.HasPrefix(body, strings.TrimSpace(content[:kept])) {
		t.Fatalf("body is not the text cut at the last line boundary")
	}
	marker := body[len(strings.TrimSpace(content[:kept])):]
	want := fmt.Sprintf("%d bytes left out", len(content)-kept)
	if !strings.Contains(marker, "was cut") || !strings.Contains(marker, want) {
		t.Errorf("marker %q lacks %q", marker, want)
	}
}

func TestKBCuratedInstructions_ExactlyAtCapIsNotCut(t *testing.T) {
	line := strings.Repeat("x", 63) + "\n"
	content := strings.Repeat(line, contract.MaxInstructionsBytes/64)
	if len(content) != contract.MaxInstructionsBytes {
		t.Fatal("fixture is not at the cap")
	}
	body, _ := contract.KBCuratedInstructions(writeInstr(t, content))
	if body != strings.TrimSpace(content) {
		t.Errorf("a file exactly at the cap must be returned whole (len %d)", len(body))
	}
}

func TestKBCuratedInstructions_CutNeverSplitsARune(t *testing.T) {
	content := strings.Repeat("é", contract.MaxInstructionsBytes) // 2 bytes each, no newline
	body, _ := contract.KBCuratedInstructions(writeInstr(t, content))
	if !utf8.ValidString(body) || !strings.Contains(body, "was cut") {
		t.Errorf("cut text must stay valid UTF-8 with a marker")
	}
}

func TestKBCuratedInstructions_CutInsideFrontmatterKeepsOnlyMarker(t *testing.T) {
	content := "---\nperimeter: " + strings.Repeat("k", contract.MaxInstructionsBytes) + "\n---\nBody.\n"
	body, _ := contract.KBCuratedInstructions(writeInstr(t, content))
	if strings.Contains(body, "perimeter") || !strings.HasPrefix(body, "[instructions.md was cut") {
		t.Errorf("frontmatter must not pass as body: %.80q", body)
	}
}

func TestKBCuratedInstructions_SymlinkRefused(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("OUTSIDE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "instructions.md")); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	if body, _ := contract.KBCuratedInstructions(root); body != "" {
		t.Errorf("a symlinked instructions.md must yield nothing, got %q", body)
	}
}

// D1100: the writer's guide names kb_guide; the managed block, byte-pinned,
// does not.
func TestRenderGuide_NamesKBGuideAndTheBlockDoesNot(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{Routed: true})
	if !strings.Contains(g, "`kb_guide`") {
		t.Errorf("the guide does not name kb_guide:\n%s", g)
	}
	a := goldenBlock(t, func(string) {})
	if strings.Contains(string(a.Files[0].Content), "kb_guide") {
		t.Errorf("the managed block names kb_guide:\n%s", a.Files[0].Content)
	}
}

// D1100: kb_guide is read-only, so a read-only guide names it too.
func TestRenderGuide_ReadOnlyNamesKBGuide(t *testing.T) {
	g := contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{Routed: true, ReadOnly: true})
	if !strings.Contains(g, "`kb_guide`") {
		t.Errorf("the read-only guide does not name kb_guide:\n%s", g)
	}
	t.Logf("read-only operational section: %d bytes", len(contract.GuideOperational(true, nil, "")))
}

// What the server generates for an agent never tells it to read by sections as
// a habit, nor to follow a search hit to a section (D1185, D1354): a page is
// read whole unless it is genuinely large, and a runbook, a procedure or an
// incident always is, because ten small reads cost more than two whole ones.
// A hit names no section, so a text that says "the hit's section" is stale.
func TestGuidanceDoesNotPushSectionReads(t *testing.T) {
	texts := map[string]string{
		"guide(routed)":      contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{Routed: true}),
		"guide(read-only)":   contract.RenderGuide([]contract.GuideKB{fiveArchives()}, contract.GuideOptions{ReadOnly: true}),
		"operational":        contract.GuideOperational(false, nil, ""),
		"shared operational": provisioning.SharedOperationalSection(""),
	}
	err := fs.WalkDir(skillbundle.FS, "bundled", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") {
			return err
		}
		data, rerr := skillbundle.FS.ReadFile(path)
		texts[path] = string(data)
		return rerr
	})
	if err != nil {
		t.Fatal(err)
	}
	sectionRead := regexp.MustCompile("(?i)(`outline|`section|outline: true|section:)")
	wholeKinds := regexp.MustCompile("(?i)\\b(runbook|procedure|incident)s?\\b")
	hitSection := regexp.MustCompile("(?i)\\bhit('s)?\\b[^\\n]{0,40}\\bsection\\b")
	for name, text := range texts {
		for i, line := range strings.Split(text, "\n") {
			if hitSection.MatchString(line) {
				t.Errorf("%s:%d sends an agent from a search hit to a section, which a hit no longer names (D1354): %q", name, i+1, line)
			}
			if sectionRead.MatchString(line) && wholeKinds.MatchString(line) && !strings.Contains(strings.ToLower(line), "whole") && !strings.Contains(strings.ToLower(line), "never") {
				t.Errorf("%s:%d recommends reading by section where runbooks, procedures and incidents are read whole: %q", name, i+1, line)
			}
		}
	}
}

// #2146: a client with no provisioned skill still has a route to report.
func TestFeedbackBullet_GitHubHasARouteWithoutTheSkill(t *testing.T) {
	got := contract.FeedbackBullet(contract.FeedbackGitHub)
	if !strings.Contains(got, "github.com/"+feedback.Repo+"/issues/new") {
		t.Errorf("the github bullet gives no route without the skill: %s", got)
	}
}

// AC-compact-agent-start-4: the guide of 300 KBs, of which the caller carries
// the first 50 and counts the rest, is at most 512 bytes larger than the guide
// of 50; with 50 or fewer the text is the one without a cap.
func TestRenderGuide_CapBudget(t *testing.T) {
	kbs := func(n int) []contract.GuideKB {
		out := make([]contract.GuideKB, n)
		for i := range out {
			g := fiveArchives()
			g.Name = fmt.Sprintf("kb-%03d", i)
			out[i] = g
		}
		return out
	}
	opts := contract.GuideOptions{Routed: true, Procedures: guideProcs(), CrossLinks: true}
	at50 := contract.RenderGuide(kbs(contract.MaxGuideKBs), opts)
	opts300 := opts
	opts300.More = 300 - contract.MaxGuideKBs
	at300 := contract.RenderGuide(kbs(contract.MaxGuideKBs), opts300)
	t.Logf("guide at 50: %d bytes, at 300: %d bytes", len(at50), len(at300))
	if len(at300) > len(at50)+512 || len(at300) > 24*1024 {
		t.Errorf("the guide at 300 KBs is %d bytes against %d at 50: over +512 bytes or 24 KiB", len(at300), len(at50))
	}
	if !strings.Contains(at300, "250 more KBs") || strings.Contains(at50, "more KBs") {
		t.Error("the sentence names the count, and only when there is a rest")
	}
	// Below the cap nothing moves: More == 0 renders as before.
	if one := contract.RenderGuide(kbs(3), opts); strings.Contains(one, "more KBs") {
		t.Errorf("a guide of 3 KBs carries the sentence:\n%s", one)
	}
}

// D-new-guide-rules-first: what a KB inherits comes before the operational
// section and the KBs' own curated text, so the 4096-character cut of a host
// (Claude Code) falls inside text kb_guide returns anyway.
func TestRenderGuide_InheritedRulesFirst(t *testing.T) {
	long := strings.Repeat("Own rule of this KB, long on purpose.\n", 60)
	base := contract.InheritedGuide{Name: "base-kb", Served: true}
	org := contract.InheritedGuide{Name: "org-kb", Projected: true, Curated: "Org rule: cite the page.\n"}
	kbs := []contract.GuideKB{
		{Name: "kb-a", Archives: []string{"notes"}, Curated: long, Inherited: []contract.InheritedGuide{base, org}},
		{Name: "kb-b", Archives: []string{"notes"}, Curated: long, Inherited: []contract.InheritedGuide{base, org}},
		{Name: "kb-c", Archives: []string{"notes"}, Curated: long, Inherited: []contract.InheritedGuide{base}},
	}
	g := contract.RenderGuide(kbs, contract.GuideOptions{Routed: true, Procedures: guideProcs()})
	if n := strings.Count(g, "has rules of its own"); n != 1 {
		t.Errorf("one pointer per ancestor however many KBs depend on it, got %d:\n%s", n, g)
	}
	if !strings.Contains(g, `"kb-a", "kb-b", "kb-c" depend on, has rules of its own: read them with `+"`kb_guide` `kb: base-kb`") {
		t.Errorf("the pointer names every dependent:\n%s", g)
	}
	if strings.Count(g, "Org rule: cite the page.") != 1 {
		t.Errorf("a projected ancestor's rules appear once:\n%s", g)
	}
	head := g
	if len(head) > 4096 {
		head = head[:4096]
	}
	for _, want := range []string{"has rules of its own", "Org rule: cite the page.", "Operational instructions:"} {
		if !strings.Contains(head, want) {
			t.Errorf("%q is past the first 4096 bytes:\n%s", want, g)
		}
	}
	ptr, proj, ops, own := strings.Index(g, "has rules of its own"), strings.Index(g, "Org rule"), strings.Index(g, "Operational instructions:"), strings.Index(g, "Own rule of this KB")
	if !(ptr < proj && proj < ops && ops < own) {
		t.Errorf("order must be pointers, projected rules, operational, own bodies (%d %d %d %d)", ptr, proj, ops, own)
	}
	if !strings.HasSuffix(g, long+"\n") {
		t.Errorf("the own bodies end the guide")
	}
}

// The order holds past the cap (More) and on a connection without a `kb`
// argument (not routed, where a pointer names the ancestor without kb_guide).
func TestRenderGuide_InheritedRulesFirstVariants(t *testing.T) {
	base := contract.InheritedGuide{Name: "base-kb", Served: true}
	org := contract.InheritedGuide{Name: "org-kb", Projected: true, Curated: "Org rule: cite the page.\n"}
	kbs := []contract.GuideKB{
		{Name: "kb-a", Archives: []string{"notes"}, Curated: "Own rule of kb-a.\n", Inherited: []contract.InheritedGuide{base, org}},
	}
	index := func(t *testing.T, g, s string) int {
		t.Helper()
		i := strings.Index(g, s)
		if i < 0 {
			t.Fatalf("%q missing:\n%s", s, g)
		}
		return i
	}
	t.Run("more", func(t *testing.T) {
		g := contract.RenderGuide(kbs, contract.GuideOptions{Routed: true, More: 7, Procedures: guideProcs()})
		more, ptr, proj, ops, own := index(t, g, "7 more KBs are mounted"), index(t, g, "has rules of its own"), index(t, g, "Org rule"), index(t, g, "Operational instructions:"), index(t, g, "Own rule of kb-a")
		if !(more < ptr && ptr < proj && proj < ops && ops < own) {
			t.Errorf("order must be more-sentence, pointers, projected, operational, own (%d %d %d %d %d):\n%s", more, ptr, proj, ops, own, g)
		}
	})
	t.Run("not routed", func(t *testing.T) {
		g := contract.RenderGuide(kbs, contract.GuideOptions{Procedures: guideProcs()})
		if strings.Contains(g, "kb_guide` `kb:") {
			t.Errorf("a connection without a kb argument is not told to pass one:\n%s", g)
		}
		ptr, proj, ops, own := index(t, g, `The "base-kb" KB, which "kb-a" depends on, has rules of its own.`), index(t, g, "Org rule"), index(t, g, "Operational instructions:"), index(t, g, "Own rule of kb-a")
		if !(ptr < proj && proj < ops && ops < own) {
			t.Errorf("order must be pointers, projected, operational, own (%d %d %d %d):\n%s", ptr, proj, ops, own, g)
		}
	})
}

func reachNames(n, width int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%0*d", width, i)
	}
	return out
}

// AC-compact-reach-1: the reach line lists at most 8 names and 300 bytes of
// names, counts the rest, is at most 700 bytes for any input, is the same for
// the same set in any order, and states the cap of `wide` instead of "all".
func TestReachSentence(t *testing.T) {
	line := func(n, width int) string {
		return contract.ReachSentence(reachNames(n, width), n)
	}
	t.Run("one name", func(t *testing.T) {
		got := line(1, 6)
		if !strings.HasPrefix(got, `1 KB is readable here, read-only, with no routing paragraph: "000000". `) || !strings.HasSuffix(got, "\n\n") {
			t.Errorf("unexpected line: %q", got)
		}
		if strings.Contains(got, " more.") {
			t.Errorf("one name, nothing to count: %q", got)
		}
	})
	t.Run("eight, then counted", func(t *testing.T) {
		if got := line(8, 4); strings.Contains(got, " more.") {
			t.Errorf("8 names are all listed: %q", got)
		}
		got := line(9, 4)
		if !strings.Contains(got, `"0007" and 1 more.`) || strings.Contains(got, `"0008"`) {
			t.Errorf("the ninth is counted, not named: %q", got)
		}
		got = line(40, 4)
		if !strings.Contains(got, `"0007" and 32 more.`) || !strings.HasPrefix(got, "40 KBs are readable here") {
			t.Errorf("40 names: 8 named, 32 counted: %q", got)
		}
	})
	t.Run("long names are cut by bytes", func(t *testing.T) {
		long := strings.Repeat("x", 200)
		got := contract.ReachSentence([]string{long + "b", long + "a", "a"}, 3)
		if !strings.Contains(got, `"a", "`+long+`a" and 1 more.`) {
			t.Errorf("300 bytes of names hold two of the three, sorted: %q", got)
		}
		if len(got) > contract.MaxReachSentenceBytes {
			t.Errorf("%d bytes, over %d", len(got), contract.MaxReachSentenceBytes)
		}
		huge := contract.ReachSentence([]string{strings.Repeat("y", 400)}, 1)
		if strings.Contains(huge, "yyy") || len(huge) > contract.MaxReachSentenceBytes || !strings.HasPrefix(huge, "1 KB is readable here, read-only, with no routing paragraph. ") {
			t.Errorf("a name past the budget is counted, never cut: %q", huge)
		}
	})
	t.Run("bounded for any input", func(t *testing.T) {
		for _, c := range [][2]int{{1, 1}, {8, 40}, {9, 300}, {500, 200}, {5000, 12}} {
			if got := line(c[0], c[1]); len(got) > contract.MaxReachSentenceBytes {
				t.Errorf("%d names of %d characters: %d bytes, over %d", c[0], c[1], len(got), contract.MaxReachSentenceBytes)
			}
		}
	})
	t.Run("sorted and deduplicated", func(t *testing.T) {
		a := contract.ReachSentence([]string{"kb-c", "kb-a", "kb-b", "kb-a"}, 3)
		b := contract.ReachSentence([]string{"kb-b", "kb-a", "kb-c"}, 3)
		if a != b || !strings.Contains(a, `"kb-a", "kb-b", "kb-c".`) || !strings.HasPrefix(a, "3 KBs") {
			t.Errorf("the same set must give the same line:\n%q\n%q", a, b)
		}
		if contract.ReachSentence(nil, 0) != "" {
			t.Error("no name, no line")
		}
	})
	t.Run("the cap of wide", func(t *testing.T) {
		got := line(3, 4)
		want := fmt.Sprintf("up to %d KBs of the session, these included", contract.SearchMaxKBs)
		if !strings.Contains(got, want) || strings.Contains(got, "all of them") {
			t.Errorf("the line must state the cap of `wide` (%q): %q", want, got)
		}
	})
	t.Run("the prefix pattern", func(t *testing.T) {
		m := contract.ReachPrefixPattern.FindStringSubmatch("x\n" + line(12, 3))
		if len(m) != 2 || m[1] != "12" {
			t.Errorf("the pattern reads the count of the line: %v", m)
		}
		// Both forms of the prefix, the singular too, at the start of a line.
		for _, c := range []struct {
			text string
			n    string
		}{{line(1, 1), "1"}, {line(2, 2), "2"}} {
			m := contract.ReachPrefixPattern.FindStringSubmatchIndex(c.text)
			if m == nil || m[0] != 0 || c.text[m[2]:m[3]] != c.n {
				t.Errorf("the pattern must match %q at its start with count %s: %v", c.text[:30], c.n, m)
			}
		}
		if strings.Contains(line(1, 1), "1 KBs") {
			t.Error("one KB reads in the singular")
		}
	})
}

// AC-compact-reach-2: RenderGuide with no Reach is the guide as it was; with a
// reach set it writes the one line after the routing paragraphs and before the
// inherited-rules pointers, and no routing paragraph for a reach name.
func TestRenderGuide_ReachLine(t *testing.T) {
	base := contract.InheritedGuide{Name: "base-kb", Served: true}
	kbs := []contract.GuideKB{{Name: "kb-a", Archives: []string{"notes"}, Inherited: []contract.InheritedGuide{base}}}
	opts := contract.GuideOptions{Routed: true, Procedures: guideProcs(), More: 3}
	plain := contract.RenderGuide(kbs, opts)
	opts.Reach = []string{}
	if contract.RenderGuide(kbs, opts) != plain || strings.Contains(plain, "read-only, with no routing") {
		t.Error("an empty Reach must leave the guide byte for byte as it was")
	}
	opts.Reach = reachNames(12, 5)
	g := contract.RenderGuide(kbs, opts)
	more, line, ptr := strings.Index(g, "3 more KBs are mounted"), strings.Index(g, "12 KBs are readable here"), strings.Index(g, "has rules of its own")
	if !(more >= 0 && more < line && line < ptr) || strings.Count(g, "KBs are readable here") != 1 {
		t.Errorf("the line follows the routing paragraphs and precedes the pointers (%d %d %d):\n%s", more, line, ptr, g)
	}
	if strings.Contains(g, `The "00000" KB is served`) {
		t.Errorf("a reach KB has no routing paragraph:\n%s", g)
	}
	if strings.Replace(g, contract.ReachSentence(opts.Reach, len(opts.Reach)), "", 1) != plain {
		t.Errorf("the line is the only thing added:\n%s", g)
	}
	if contract.RenderGuide(nil, opts) != "" {
		t.Error("with no KB of its own the guide stays empty: the line needs an anchor")
	}
}
