package provisioning_test

// The brief managed block (D1182): per-KB brief section, the shared
// operational section, convergence and the size measurement.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// writeSkill writes a valid skill named name into the KB at root.
func writeBriefSkill(t *testing.T, root, name string) {
	t.Helper()
	writeFile(t, filepath.Join(root, "skills", name, "SKILL.md"),
		"---\nname: "+name+"\ndescription: Use when testing "+name+".\n---\nBody.\n")
}

func briefContent(t *testing.T, root string, routed bool) contract.Artifact {
	t.Helper()
	m, err := contract.BuildManifest(nil, map[string]string{"kb-a": root}, contract.BuildOptions{RoutedMount: routed})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	return findInstructionsArtifact(t, m, "kb-a")
}

func TestBrief_SkillsLine(t *testing.T) {
	for _, n := range []int{0, 1, 41} {
		root := makeKBWithArchives(t, map[string][]string{"entities": {"a.md"}})
		for i := 0; i < n; i++ {
			writeBriefSkill(t, root, fmt.Sprintf("skill-%02d", 40-i+1))
		}
		for _, routed := range []bool{false, true} {
			c := string(briefContent(t, root, routed).Files[0].Content)
			switch n {
			case 0:
				if strings.Contains(c, "Skills:") {
					t.Errorf("no skill, no line:\n%s", c)
				}
			case 1:
				if !strings.Contains(c, "Skills: skill-41.\n") {
					t.Errorf("one skill:\n%s", c)
				}
			case 41:
				if !strings.Contains(c, "skill-01, skill-02,") || !strings.HasSuffix(strings.TrimSpace(c), ", +1 more (kb_guide).") {
					t.Errorf("41 skills must be capped at 40 with the overflow count, sorted:\n%s", c)
				}
				if strings.Contains(c, "skill-41") {
					t.Errorf("the 41st name must not be listed:\n%s", c)
				}
			}
		}
	}
}

func TestBrief_HashFollowsSkillsNotPages(t *testing.T) {
	root := makeKBWithArchives(t, map[string][]string{"entities": {"a.md"}})
	h1 := briefContent(t, root, false).ContentHash
	writeFile(t, filepath.Join(root, "data", "entities", "more.md"), "# more\n")
	if h2 := briefContent(t, root, false).ContentHash; h2 != h1 {
		t.Error("adding a page must not change the brief section hash (D65)")
	}
	writeBriefSkill(t, root, "runbook")
	h3 := briefContent(t, root, false).ContentHash
	if h3 == h1 {
		t.Error("adding a skill must change the hash")
	}
	if err := os.RemoveAll(filepath.Join(root, "skills")); err != nil {
		t.Fatal(err)
	}
	if h4 := briefContent(t, root, false).ContentHash; h4 != h1 {
		t.Error("removing the skill must restore the hash")
	}
}

func TestBrief_DirectiveRun(t *testing.T) {
	cases := []struct {
		name, file         string
		wantSkip, wantFull bool
		wantBody           string
	}{
		{"none alone", "<!-- cartographer: preamble: none -->\nBody.\n", true, false, "Body."},
		{"full alone", "<!-- cartographer: block: full -->\nBody.\n", false, true, "Body."},
		{"none then full", "<!-- cartographer: preamble: none -->\n<!-- cartographer: block: full -->\nBody.\n", true, true, "Body."},
		{"full then none", "<!-- cartographer: block: full -->\n<!-- cartographer: preamble: none -->\nBody.\n", true, true, "Body."},
		{"blank between", "<!-- cartographer: block: full -->\n\n<!-- cartographer: preamble: none -->\nBody.\n", true, true, "Body."},
		{"after prose is text", "Prose first.\n<!-- cartographer: block: full -->\n", false, false, "Prose first.\n<!-- cartographer: block: full -->"},
		{"documented in prose", "Use `<!-- cartographer: block: full -->` to opt in.\n", false, false, "Use `<!-- cartographer: block: full -->` to opt in."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "instructions.md"), c.file)
			body, d := contract.KBInstructionsFile(root)
			if d.SkipPreamble != c.wantSkip || d.Full != c.wantFull || body != c.wantBody {
				t.Errorf("body=%q skip=%v full=%v", body, d.SkipPreamble, d.Full)
			}
		})
	}
}

func TestBrief_FullKeepsTheCut(t *testing.T) {
	root := makeKBWithArchives(t, nil)
	line := strings.Repeat("x", 99) + "\n"
	writeFile(t, filepath.Join(root, "instructions.md"), "<!-- cartographer: block: full -->\n"+strings.Repeat(line, 1000))
	c := string(briefContent(t, root, false).Files[0].Content)
	if !strings.Contains(c, "[instructions.md was cut at") {
		t.Errorf("the 64 KiB cut must still apply in full mode")
	}
	root2 := makeKBWithArchives(t, nil)
	writeFile(t, filepath.Join(root2, "instructions.md"), strings.Repeat(line, 1000))
	if c := string(briefContent(t, root2, false).Files[0].Content); strings.Contains(c, "xxxx") {
		t.Errorf("brief mode must carry no curated text")
	}
}

// sharedKBs builds n KBs named kb-1..kb-n and a signed manifest.
func sharedKBs(t *testing.T, n int, curated func(i int) string) contract.Manifest {
	t.Helper()
	roots := map[string]string{}
	for i := 1; i <= n; i++ {
		r := makeKBWithArchives(t, map[string][]string{"entities": {"a.md"}})
		if curated != nil {
			if c := curated(i); c != "" {
				writeFile(t, filepath.Join(r, "instructions.md"), c)
			}
		}
		roots[fmt.Sprintf("kb-%d", i)] = r
	}
	return buildSignedManifest(t, roots)
}

func applyBlock(t *testing.T, m contract.Manifest, base string, lock provisioning.Lock) (provisioning.AppliedResult, string) {
	t.Helper()
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: lock, ExpandPlaceholders: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(base, ".claude", "CLAUDE.md"))
	return res, string(data)
}

func TestShared_OncePerBlock(t *testing.T) {
	for _, n := range []int{1, 2, 9} {
		_, content := applyBlock(t, sharedKBs(t, n, nil), t.TempDir(), provisioning.Lock{})
		if got := strings.Count(content, "Operational instructions:"); got != 1 {
			t.Errorf("%d KBs: %d operational sections, want 1", n, got)
		}
		last := strings.LastIndex(content, fmt.Sprintf("cartographer:kb:kb-%d:end", n))
		shared := strings.Index(content, "Operational instructions:")
		paths := strings.Index(content, "### Local paths")
		if !(last < shared && shared < paths) {
			t.Errorf("order must be sections, shared, paths (%d, %d, %d)", last, shared, paths)
		}
		if !strings.Contains(content, "read whole with `concept_read`") || !strings.Contains(content, "`kb_guide` returns the full operating guide") {
			t.Errorf("the new bullets are missing:\n%s", content)
		}
	}
}

func TestShared_NoneWhenEveryKBOptedOut(t *testing.T) {
	m := sharedKBs(t, 2, func(int) string { return "<!-- cartographer: preamble: none -->\nRule.\n" })
	_, content := applyBlock(t, m, t.TempDir(), provisioning.Lock{})
	if strings.Contains(content, "Operational instructions:") {
		t.Errorf("all KBs opted out, no shared section:\n%s", content)
	}
	m = sharedKBs(t, 2, func(i int) string {
		if i == 1 {
			return "<!-- cartographer: preamble: none -->\nRule.\n"
		}
		return ""
	})
	_, content = applyBlock(t, m, t.TempDir(), provisioning.Lock{})
	if strings.Count(content, "Operational instructions:") != 1 {
		t.Errorf("one KB did not opt out, the section stays:\n%s", content)
	}
}

func TestShared_SkippedAgainstOldFullSections(t *testing.T) {
	old := "The \"x\" KB is served via MCP by the \"cartographer\" server.\n\nOperational instructions:\n- old bullet.\n"
	m := contract.MergeArtifacts([]contract.Artifact{instructionsArtifact("x", old), instructionsArtifact("y", "Brief y.\n")})
	_, content := applyBlock(t, m, t.TempDir(), provisioning.Lock{})
	if strings.Count(content, "Operational instructions:") != 1 {
		t.Errorf("a second copy must not be emitted:\n%s", content)
	}
}

// A `block: full` KB whose curated body holds a line equal to the heading is
// not an old full section: the shared section stays.
func TestShared_CuratedHeadingLineDoesNotSuppressIt(t *testing.T) {
	m := sharedKBs(t, 2, func(i int) string {
		if i == 1 {
			return "<!-- cartographer: block: full -->\nOperational instructions:\n- my own rule.\n"
		}
		return ""
	})
	_, content := applyBlock(t, m, t.TempDir(), provisioning.Lock{})
	if !strings.Contains(content, "`kb_guide` returns the full operating guide") {
		t.Errorf("the shared section was dropped by a curated line:\n%s", content)
	}
}

func TestShared_Convergence(t *testing.T) {
	variants := map[string]func(i int) string{
		"brief": nil,
		"full":  func(int) string { return "<!-- cartographer: block: full -->\nRule.\n" },
		"mixed": func(i int) string {
			if i%2 == 0 {
				return "<!-- cartographer: block: full -->\nRule.\n"
			}
			return ""
		},
	}
	for name, curated := range variants {
		t.Run(name, func(t *testing.T) {
			m := sharedKBs(t, 3, curated)
			base := t.TempDir()
			r1, content1 := applyBlock(t, m, base, provisioning.Lock{})
			if len(r1.Written) == 0 {
				t.Fatal("the first apply must write")
			}
			r2, content2 := applyBlock(t, m, base, r1.NewLock)
			if len(r2.Written) != 0 || content2 != content1 {
				t.Errorf("second apply must write nothing: %+v", r2.Written)
			}
			// A release that edits the shared text changes the recorded hash:
			// simulate the lock an older release left.
			stale := r1.NewLock
			stale.PathsSectionHash = "from-an-older-release"
			r3, _ := applyBlock(t, m, base, stale)
			// The block on disk already carries the current text, so nothing is
			// written (#1326), but the lock converges on the current hash.
			if len(r3.Written) != 0 || r3.NewLock.PathsSectionHash != r1.NewLock.PathsSectionHash {
				t.Errorf("an unchanged block must not be rewritten, and the hash must converge: %+v", r3.Written)
			}
			// What an older release left on disk is rewritten.
			old := strings.Replace(content1, "kb_guide", "kb_guide_old", 1)
			if err := os.WriteFile(filepath.Join(base, ".claude", "CLAUDE.md"), []byte(old), 0o644); err != nil {
				t.Fatal(err)
			}
			stale.PathsSectionHash = "from-an-older-release"
			r3, _ = applyBlock(t, m, base, stale)
			if len(r3.Written) == 0 {
				t.Error("a changed client-owned section must rewrite the block")
			}
			r4, _ := applyBlock(t, m, base, r3.NewLock)
			if len(r4.Written) != 0 {
				t.Errorf("and then converge: %+v", r4.Written)
			}
		})
	}
}

// AC-map-descriptions-10: the block names the Maps alone, so a description in a
// _map.md moves neither its bytes nor its hash.
func TestShared_MapDescriptionsStayOutOfTheBlock(t *testing.T) {
	root := makeKBWithArchives(t, map[string][]string{"entities": {"a.md"}})
	build := func() contract.Manifest { return buildSignedManifest(t, map[string]string{"kb-1": root}) }
	base := t.TempDir()
	r1, content1 := applyBlock(t, build(), base, provisioning.Lock{})
	writeFile(t, filepath.Join(root, "data", "entities", "_map.md"), "---\nkind: map\ndescription: One page per entity\n---\n")
	r2, content2 := applyBlock(t, build(), base, r1.NewLock)
	if len(r2.Written) != 0 || content2 != content1 || !strings.Contains(content1, "Maps: entities/") {
		t.Errorf("a description changed the block: %+v\n%s", r2.Written, content2)
	}
}

// #1316: "Archives:" became "Maps:". A block an older release wrote with the
// old word is rewritten once, then stays byte-identical; and the guide-only
// texts (cold start, procedures list) never reach the block (D1182).
func TestShared_MapsWordConvergesAndGuideTextsStayOut(t *testing.T) {
	m := sharedKBs(t, 2, nil)
	base := t.TempDir()
	r1, content1 := applyBlock(t, m, base, provisioning.Lock{})
	if !strings.Contains(content1, "Maps: entities/") || strings.Contains(content1, "Archives:") {
		t.Fatalf("the block must say Maps:\n%s", content1)
	}
	for _, frag := range []string{"This KB is empty", "map_create", "procedure: <name>", "whole guide"} {
		if strings.Contains(content1, frag) {
			t.Errorf("the managed block carries guide-only text %q", frag)
		}
	}
	old := strings.ReplaceAll(content1, "Maps: entities/", "Archives: entities/")
	if err := os.WriteFile(filepath.Join(base, ".claude", "CLAUDE.md"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := r1.NewLock
	stale.PathsSectionHash = "from-an-older-release"
	r2, content2 := applyBlock(t, m, base, stale)
	if len(r2.Written) == 0 || content2 != content1 {
		t.Errorf("a block with the old word must be rewritten once to the current text: %+v", r2.Written)
	}
	if r3, content3 := applyBlock(t, m, base, r2.NewLock); len(r3.Written) != 0 || content3 != content1 {
		t.Errorf("and then stay byte-identical: %+v", r3.Written)
	}
}

func TestBrief_DirectiveCollisionScope(t *testing.T) {
	build := func(directive string, full bool) contract.Artifact {
		root := makeKBWithArchives(t, nil)
		prefix := ""
		if full {
			prefix = "<!-- cartographer: block: full -->\n"
		}
		writeFile(t, filepath.Join(root, "instructions.md"), prefix+directive+"\n")
		m, err := contract.BuildManifest(nil, map[string]string{"x": root}, contract.BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return findInstructionsArtifact(t, m, "x")
	}
	a := build("<!-- cartographer:directive:timezone:UTC+2 -->", false)
	b := build("<!-- cartographer:directive:timezone:UTC-5 -->", false)
	b.Name, b.Source = "y", "kb:y"
	if got := provisioning.DetectDirectiveCollisions([]contract.Artifact{a, b}); len(got) != 0 {
		t.Errorf("brief KBs carry no directives, no collision: %+v", got)
	}
	fa := build("<!-- cartographer:directive:timezone:UTC+2 -->", true)
	fb := build("<!-- cartographer:directive:timezone:UTC-5 -->", true)
	fb.Name, fb.Source = "y", "kb:y"
	_, err := provisioning.MergeArtifactsStrict([]contract.Artifact{fa, fb})
	var ce *provisioning.CollisionError
	if !errors.As(err, &ce) {
		t.Errorf("block: full KBs still collide, got %v", err)
	}
}

func TestMeasureInstructionsBlock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "CLAUDE.md")
	if s := provisioning.MeasureInstructionsBlock(path); s.Bytes != 0 {
		t.Errorf("missing file measures nothing: %+v", s)
	}
	m := sharedKBs(t, 3, func(i int) string {
		return "<!-- cartographer: block: full -->\n" + strings.Repeat("x", i*1000)
	})
	applyBlock(t, m, dir, provisioning.Lock{})
	s := provisioning.MeasureInstructionsBlock(filepath.Join(dir, ".claude", "CLAUDE.md"))
	if s.Bytes < 6000 || len(s.KBs) != 3 || s.KBs[0].KB != "kb-3" || s.KBs[0].Bytes < s.KBs[1].Bytes {
		t.Errorf("unexpected measure: %+v", s)
	}
	if s.ApproxTokens() != (s.Bytes+2)/4 || s.Over() {
		t.Errorf("tokens/over: %+v", s)
	}
	writeFile(t, path, "<!-- cartographer:instructions:begin — x -->\nno end\n")
	if s := provisioning.MeasureInstructionsBlock(path); s.Bytes != 0 {
		t.Errorf("unterminated block measures nothing: %+v", s)
	}
}

// The block is paid on every model call of every session (D1182): pin the
// generated parts so a growth is a decision, not an accident. Budgets are the
// measured size plus at most 10 %, with a hard cap. The whole block, for 1 and
// 9 KBs on a routed connection, is a cell of TestFixedCallCostBudget
// (internal/mcpserver, #1206), which this package cannot import.
func TestBlock_Budget(t *testing.T) {
	// One KB's brief region, from the fixture the D1182 measurement used.
	r := makeKBWithArchives(t, map[string][]string{"backlog": {"a.md"}, "clients": {"a.md"}, "incidents": {"a.md"}, "infra": {"a.md"}, "notes": {"a.md"}})
	for s := 0; s < 12; s++ {
		writeBriefSkill(t, r, fmt.Sprintf("kb-1-procedure-%02d", s))
	}
	writeFile(t, filepath.Join(r, "instructions.md"), strings.Repeat("curated text stays out. ", 500))
	m := buildSignedManifest(t, map[string]string{"kb-1": r})
	section := string(findInstructionsArtifact(t, m, "kb-1").Files[0].Content)
	budget := func(name string, got, measured, hard int) {
		t.Helper()
		if got > measured+measured/10 || got > hard {
			t.Errorf("%s is %d bytes, budget %d (+10%%, hard cap %d): the managed block is paid on every model call of every session; shrink it or raise the budget deliberately", name, got, measured, hard)
		}
	}
	// Every mode of feedback.destination is paid by some block: the cap is the
	// same for all of them (the custom bullet is the longest). The hard cap is
	// 2800, raised from 2560 by the cartographer-docs bullet (D-new-docs-kb).
	for mode, measured := range map[string]int{"": 2581, "github": 2581, "custom": 2681, "off": 2300} {
		budget("shared section (feedback "+mode+")", len(provisioning.SharedOperationalSection(mode)), measured, 2800)
	}
	budget("brief section", len(section), 357, 512)
}

// AC-kb-inheritance-19: five levels of 40 skills share one cap of
// InheritedSkillNamesMax names in a block.
func TestBlock_BudgetDepth(t *testing.T) {
	var arts []contract.Artifact
	var levels []string
	for l := 0; l < 5; l++ {
		kb := fmt.Sprintf("kb-%d", l)
		levels = append(levels, kb)
		var names []string
		for n := 0; n < 40; n++ {
			name := fmt.Sprintf("s%d-%02d", l, n)
			names = append(names, name)
			arts = append(arts, contract.Artifact{Kind: "skill", Name: name, Source: "kb:" + kb})
		}
		text := "The " + kb + " KB.\n\nSkills: " + strings.Join(names, ", ") + ".\n"
		files := []contract.ArtifactFile{{Path: "instructions.md", Content: []byte(text)}}
		arts = append(arts, contract.Artifact{Kind: "instructions", Name: kb, Source: "kb:" + kb, Files: files, ContentHash: contract.HashArtifactFiles(files)})
	}
	out := provisioning.WithInheritedSkillNames(contract.Manifest{Artifacts: arts}, levels, provisioning.InheritedSkillNamesMax)
	listed := 0
	for _, a := range out.Artifacts {
		if a.Kind != "instructions" {
			continue
		}
		for _, line := range strings.Split(string(a.Files[0].Content), "\n") {
			if rest, ok := strings.CutPrefix(line, "Skills: "); ok {
				names := strings.SplitN(rest, "+", 2)[0]
				if strings.Trim(names, ", ") != "" {
					listed += strings.Count(strings.TrimRight(strings.TrimSpace(names), ", ."), ",") + 1
				}
			}
		}
		if a.ContentHash != contract.HashArtifactFiles(a.Files) {
			t.Fatal("the content is rehashed")
		}
	}
	if listed != provisioning.InheritedSkillNamesMax {
		t.Fatalf("%d names listed across five levels, want the cap %d", listed, provisioning.InheritedSkillNamesMax)
	}
	if !strings.Contains(string(out.Artifacts[len(out.Artifacts)-1].Files[0].Content), "+40 more (kb_guide)") {
		t.Fatalf("the last level counts what it left out: %q", out.Artifacts[len(out.Artifacts)-1].Files[0].Content)
	}
}

// #1502: a server-built manifest expands nothing, so the shared operational section was never
// folded into the recorded hash there: a release that edits it left the block
// old until an instructions or agent artifact changed.
func TestShared_NonExpandingApplyRewritesWhenTheSharedTextChanges(t *testing.T) {
	m := sharedKBs(t, 2, nil)
	base := t.TempDir()
	apply := func(lock provisioning.Lock) (provisioning.AppliedResult, string) {
		t.Helper()
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: lock})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(filepath.Join(base, ".claude", "CLAUDE.md"))
		return res, string(data)
	}
	r1, content1 := apply(provisioning.Lock{})
	if r1.NewLock.PathsSectionHash == "" {
		t.Fatal("the hash of the shared section must be recorded without expansion too")
	}
	r2, content2 := apply(r1.NewLock)
	if len(r2.Written) != 0 || content2 != content1 {
		t.Fatalf("a second apply must write nothing: %v", r2.Written)
	}

	// What an older release wrote: other shared text on disk, another recorded hash.
	old := strings.Replace(content1, "kb_guide", "kb_guide_old", 1)
	if old == content1 {
		t.Fatal("test text not found in the block")
	}
	if err := os.WriteFile(filepath.Join(base, ".claude", "CLAUDE.md"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := r1.NewLock
	stale.PathsSectionHash = "from-an-older-release"
	r3, content3 := apply(stale)
	if content3 != content1 || r3.NewLock.PathsSectionHash != r1.NewLock.PathsSectionHash {
		t.Errorf("the block must be rewritten with the current text and the hash converge:\n%s", content3)
	}
}

// The client environment section (D1697) is rewritten when its text changes,
// though no artifact hash does: a skill becomes skipped, then unskipped.
func TestEnvironmentSection_ConvergesWhenSkippedChanges(t *testing.T) {
	m := sharedKBs(t, 1, nil)
	base := t.TempDir()
	apply := func(lock provisioning.Lock, skipped ...provisioning.SkippedNote) (provisioning.AppliedResult, string) {
		t.Helper()
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{
			Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: lock, ExpandPlaceholders: true, Skipped: skipped,
		})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(filepath.Join(base, ".claude", "CLAUDE.md"))
		return res, string(data)
	}
	r1, c1 := apply(provisioning.Lock{})
	if strings.Contains(c1, "Not installed on this client") {
		t.Fatalf("nothing skipped yet:\n%s", c1)
	}
	if r, _ := apply(r1.NewLock); len(r.Written) != 0 {
		t.Errorf("unchanged: nothing may be written: %+v", r.Written)
	}
	note := provisioning.SkippedNote{Artifact: "skill/x", Reason: "requires agent/y"}
	r2, c2 := apply(r1.NewLock, note)
	if len(r2.Written) == 0 || !strings.Contains(c2, `Not installed on this client: "skill/x" ("requires agent/y").`) {
		t.Fatalf("a newly skipped skill must rewrite the block: %+v\n%s", r2.Written, c2)
	}
	if r, _ := apply(r2.NewLock, note); len(r.Written) != 0 {
		t.Errorf("converged: nothing may be written: %+v", r.Written)
	}
	r3, c3 := apply(r2.NewLock)
	if len(r3.Written) == 0 || strings.Contains(c3, "Not installed on this client") {
		t.Errorf("an unskipped skill must take the line out: %+v\n%s", r3.Written, c3)
	}
}

// A KB's instructions may end with a line that looks like an environment line:
// the section is found by comparing the whole body, never by line prefix.
func TestEnvironmentSection_KBTextEndingLikeASectionIsNotMisread(t *testing.T) {
	m := sharedKBs(t, 1, func(int) string {
		return "# Rules\n\nSubagents installed by the \"kb-1\" KB: \"x\" — delegate.\nNot installed on this client: \"skill/q\" (\"r\").\n"
	})
	base := t.TempDir()
	r1, _ := applyBlock(t, m, base, provisioning.Lock{})
	dry, err := provisioning.Apply(m, provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: r1.NewLock, ExpandPlaceholders: true, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Written) != 0 {
		t.Errorf("nothing changed, yet the block is judged stale: %+v", dry.Written)
	}
	note := provisioning.SkippedNote{Artifact: "skill/x", Reason: "requires agent/y"}
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: r1.NewLock, ExpandPlaceholders: true, Skipped: []provisioning.SkippedNote{note},
	})
	if err != nil || len(res.Written) == 0 {
		t.Fatalf("a new environment line must rewrite the block: %v %+v", err, res.Written)
	}
}

// The feedback mode is in the shared operational text, so it is in the hash
// the lock records for the client-owned tail of the block (the #1502 rule):
// changing the setting rewrites the block once, then it is stable.
func TestShared_FeedbackModeRewritesTheBlockOnce(t *testing.T) {
	m := sharedKBs(t, 1, nil)
	base := t.TempDir()
	apply := func(mode string, lock provisioning.Lock) (provisioning.AppliedResult, string) {
		t.Helper()
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: lock, FeedbackMode: mode})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(filepath.Join(base, ".claude", "CLAUDE.md"))
		return res, string(data)
	}
	r1, c1 := apply("", provisioning.Lock{})
	if !strings.Contains(c1, "cartographer-feedback") {
		t.Fatalf("the default block must carry the feedback bullet:\n%s", c1)
	}
	if r, _ := apply("github", r1.NewLock); len(r.Written) != 0 {
		t.Errorf("a missing mode is github: nothing may be written, got %v", r.Written)
	}
	r2, c2 := apply("off", r1.NewLock)
	if len(r2.Written) == 0 || strings.Contains(c2, "cartographer-feedback") {
		t.Fatalf("off must rewrite the block without the bullet: %v\n%s", r2.Written, c2)
	}
	if r, c := apply("off", r2.NewLock); len(r.Written) != 0 || c != c2 {
		t.Errorf("a second apply with off must write nothing: %v", r.Written)
	}
	r3, c3 := apply("custom", r2.NewLock)
	if len(r3.Written) == 0 || !strings.Contains(c3, "operator's tracker") {
		t.Fatalf("custom must rewrite the block with the tracker variant: %v\n%s", r3.Written, c3)
	}
}

// The feedback bullet is one line in each variant (D1110/D1182 size gate) and
// absent for off.
func TestFeedbackBulletVariants(t *testing.T) {
	for _, mode := range []string{"", "github", "custom"} {
		b := contract.FeedbackBullet(mode)
		if strings.Count(b, "\n") != 1 || !strings.HasPrefix(b, "- ") || !strings.Contains(b, "`cartographer-feedback`") || !strings.Contains(b, "once per problem and per session") {
			t.Errorf("mode %q: not a one-line offer bullet: %q", mode, b)
		}
	}
	if contract.FeedbackBullet("off") != "" {
		t.Error("off must have no bullet")
	}
	if !strings.Contains(contract.FeedbackBullet("custom"), "operator's tracker") || strings.Contains(contract.FeedbackBullet("github"), "operator's tracker") {
		t.Error("only the custom variant names the operator's tracker")
	}
	for _, ro := range []bool{false, true} {
		on := contract.GuideOperational(ro, nil, "")
		off := contract.GuideOperational(ro, nil, "off")
		if !strings.Contains(on, "cartographer-feedback") || strings.Contains(off, "cartographer-feedback") {
			t.Errorf("readOnly=%v: the guide must carry the offer by default and not with off", ro)
		}
	}
}

// AC-compact-agent-start-8, AC-compact-agent-start-9: the block of 300 KBs
// lists 50 and one sentence for the rest, is at most 512 bytes larger than the
// block of 50 (the KB names differ by a digit, the sections are the same
// length), a second apply leaves the file alone, and the KBs past the cap stay
// managed (bound), only their text is left out. A block of 50 or fewer is
// untouched by the cap: the goldens of the neighbouring tests pin its bytes.
func TestBlock_CapsTheKBsAtFifty(t *testing.T) {
	_, at50 := applyBlock(t, sharedKBs(t, contract.MaxGuideKBs, nil), t.TempDir(), provisioning.Lock{})
	m := sharedKBs(t, 300, nil)
	base := t.TempDir()
	res, at300 := applyBlock(t, m, base, provisioning.Lock{})
	if got := strings.Count(at300, ":begin -->\n"); got != contract.MaxGuideKBs {
		t.Errorf("the block lists %d KB sections, want %d", got, contract.MaxGuideKBs)
	}
	if strings.Count(at300, "250 more KBs") != 1 || strings.Contains(at50, "more KBs") {
		t.Errorf("one sentence with the count, and only past the cap:\n%s", at300)
	}
	t.Logf("block at 50: %d bytes, at 300: %d bytes", len(at50), len(at300))
	if len(at300) > len(at50)+512 || len(at300) > 24*1024 {
		t.Errorf("the block at 300 KBs is %d bytes against %d at 50", len(at300), len(at50))
	}
	if n := len(res.NewLock.Managed); n < 300 {
		t.Errorf("%d managed entries: a KB past the cap must stay bound (300 expected)", n)
	}
	res2, again := applyBlock(t, m, base, res.NewLock)
	if again != at300 || len(res2.Written) != 0 {
		t.Errorf("a second apply must leave the block alone (written %d)", len(res2.Written))
	}
}

func applyBlockReach(t *testing.T, m contract.Manifest, base string, lock provisioning.Lock, reach []string) (provisioning.AppliedResult, string) {
	t.Helper()
	res, err := provisioning.Apply(m, provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: base, Lock: lock, ExpandPlaceholders: true, ReachKBs: reach,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(base, ".claude", "CLAUDE.md"))
	return res, string(data)
}

func reachNamesOf(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("reach-kb-%03d", i)
	}
	return out
}

// AC-compact-reach-8: a block with one bound KB and 12 reach names (12
// characters) is at most the size of the block of the one KB alone plus 700
// bytes and at most 5120 bytes; with no reach names it is the block it was.
func TestBlock_ReachLineIsOneBoundedLine(t *testing.T) {
	m := sharedKBs(t, 1, nil)
	_, alone := applyBlockReach(t, m, t.TempDir(), provisioning.Lock{}, nil)
	_, plain := applyBlock(t, m, t.TempDir(), provisioning.Lock{})
	if alone != plain {
		t.Error("with no ReachKBs the block must be byte for byte what it was")
	}
	reach := reachNamesOf(12)
	_, with := applyBlockReach(t, m, t.TempDir(), provisioning.Lock{}, reach)
	t.Logf("one KB: %d bytes, with 12 reach names: %d bytes", len(alone), len(with))
	if len(with) > len(alone)+contract.MaxReachSentenceBytes {
		t.Errorf("the block grew by %d bytes, over %d", len(with)-len(alone), contract.MaxReachSentenceBytes)
	}
	// The 5120 bound holds when the one-KB block is under 4400 bytes (measured on
	// the base: see the decision); past that only the delta is bound.
	if len(alone) <= 4400 && len(with) > 5120 {
		t.Errorf("the block is %d bytes, over 5120", len(with))
	}
	line := contract.ReachSentence(reach, len(reach))
	if strings.Count(with, strings.TrimRight(line, "\n")) != 1 {
		t.Fatalf("the block must carry the reach line once:\n%s", with)
	}
	last := strings.LastIndex(with, "cartographer:kb:kb-1:end")
	at, shared := strings.Index(with, "12 KBs are readable here"), strings.Index(with, "Operational instructions:")
	if !(last < at && at < shared) {
		t.Errorf("the line follows the regions and precedes the shared section (%d %d %d)", last, at, shared)
	}
	if strings.Count(with, ":begin -->\n") != 1 {
		t.Errorf("a reach KB has no region:\n%s", with)
	}
	// Restricted (a file git tracks): never the line, even if the caller sent it.
	_, tracked := applyBlockWith(t, m, provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: t.TempDir(), ExpandPlaceholders: true, ReachKBs: reach, WithholdLocalPaths: true,
	})
	if strings.Contains(tracked, "KBs are readable here") {
		t.Errorf("a restricted block names reach KBs:\n%s", tracked)
	}
}

func applyBlockWith(t *testing.T, m contract.Manifest, opts provisioning.ApplyOptions) (provisioning.AppliedResult, string) {
	t.Helper()
	res, err := provisioning.Apply(m, opts)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(opts.BaseDir, ".claude", "CLAUDE.md"))
	return res, string(data)
}

// AC-compact-reach-9: a second Apply of a block with the line writes nothing,
// and a change of the reach set rewrites it once and then writes nothing.
func TestBlock_ReachLineConverges(t *testing.T) {
	m := sharedKBs(t, 2, nil)
	base := t.TempDir()
	r1, c1 := applyBlockReach(t, m, base, provisioning.Lock{}, reachNamesOf(3))
	if len(r1.Written) == 0 || !strings.Contains(c1, "3 KBs are readable here") {
		t.Fatalf("the first apply writes the line:\n%s", c1)
	}
	r2, c2 := applyBlockReach(t, m, base, r1.NewLock, reachNamesOf(3))
	if len(r2.Written) != 0 || c2 != c1 {
		t.Errorf("a second apply must write nothing: %+v", r2.Written)
	}
	r3, c3 := applyBlockReach(t, m, base, r2.NewLock, reachNamesOf(4))
	if len(r3.Written) == 0 || !strings.Contains(c3, "4 KBs are readable here") {
		t.Fatalf("a changed reach set rewrites the block:\n%s", c3)
	}
	r4, c4 := applyBlockReach(t, m, base, r3.NewLock, reachNamesOf(4))
	if len(r4.Written) != 0 || c4 != c3 {
		t.Errorf("then it converges: %+v", r4.Written)
	}
	// The line going away rewrites once too.
	r5, c5 := applyBlockReach(t, m, base, r4.NewLock, nil)
	if len(r5.Written) == 0 || strings.Contains(c5, "KBs are readable here") {
		t.Errorf("no reach KB, no line:\n%s", c5)
	}
	if r6, _ := applyBlockReach(t, m, base, r5.NewLock, nil); len(r6.Written) != 0 {
		t.Errorf("and it converges: %+v", r6.Written)
	}
}
