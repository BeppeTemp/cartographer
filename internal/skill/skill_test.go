package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// writeSkillMD creates a SKILL.md file in the given directory with the provided content.
func writeSkillMD(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

const validSkillContent = `---
name: my-skill
description: Activates when doing something useful
license: MIT
version: 1.2.3
service_ref: services/my-service
---
# My Skill

This is the skill body.
`

func TestLoadSkill(t *testing.T) {
	dir := t.TempDir()
	writeSkillMD(t, dir, validSkillContent)

	s, err := LoadSkill(dir)
	if err != nil {
		t.Fatalf("LoadSkill: %v", err)
	}

	if s.Name != "my-skill" {
		t.Errorf("Name = %q; want %q", s.Name, "my-skill")
	}
	if s.Description != "Activates when doing something useful" {
		t.Errorf("Description = %q; want %q", s.Description, "Activates when doing something useful")
	}
	if s.License != "MIT" {
		t.Errorf("License = %q; want %q", s.License, "MIT")
	}
	if s.Version != "1.2.3" {
		t.Errorf("Version = %q; want %q", s.Version, "1.2.3")
	}
	if s.ServiceRef != "services/my-service" {
		t.Errorf("ServiceRef = %q; want %q", s.ServiceRef, "services/my-service")
	}
	if !strings.Contains(s.Body, "# My Skill") {
		t.Errorf("Body does not contain heading; got %q", s.Body)
	}
	if s.DirPath != dir {
		t.Errorf("DirPath = %q; want %q", s.DirPath, dir)
	}
}

func TestLoadSkillMissingVersion(t *testing.T) {
	// Test that metadata.version nested field is handled via flat key.
	content := `---
name: nested-skill
description: Uses metadata.version
metadata.version: 2.0.0
---
Body here.
`
	dir := t.TempDir()
	writeSkillMD(t, dir, content)

	s, err := LoadSkill(dir)
	if err != nil {
		t.Fatalf("LoadSkill: %v", err)
	}
	if s.Version != "2.0.0" {
		t.Errorf("Version = %q; want %q", s.Version, "2.0.0")
	}
}

func TestLoadSkillMissing(t *testing.T) {
	dir := t.TempDir()
	// No SKILL.md written.

	_, err := LoadSkill(dir)
	if err == nil {
		t.Fatal("expected error for missing SKILL.md, got nil")
	}
}

func TestLoadAllSkills(t *testing.T) {
	kbRoot := t.TempDir()
	skillsDir := filepath.Join(kbRoot, "skills")
	if err := os.MkdirAll(skillsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Create two skill directories.
	for _, name := range []string{"skill-one", "skill-two"} {
		d := filepath.Join(skillsDir, name)
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
		content := "---\nname: " + name + "\ndescription: Test skill\n---\nBody.\n"
		writeSkillMD(t, d, content)
	}

	skills, errs := LoadAllSkills(kbRoot)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(skills) != 2 {
		t.Fatalf("len(skills) = %d; want 2", len(skills))
	}

	// Verify DirPaths are relative to kbRoot.
	for _, s := range skills {
		if !strings.HasPrefix(s.DirPath, "skills/") {
			t.Errorf("DirPath %q does not start with skills/", s.DirPath)
		}
	}
}

func TestLoadAllSkillsWithoutSkillsDir(t *testing.T) {
	skills, errs := LoadAllSkills(t.TempDir())
	if len(skills) != 0 || len(errs) != 0 {
		t.Fatalf("a KB without skills/ has no skills and no error, got %d skills, errors %v", len(skills), errs)
	}
}

func TestLoadAllSkillsPartialError(t *testing.T) {
	kbRoot := t.TempDir()
	skillsDir := filepath.Join(kbRoot, "skills")
	if err := os.MkdirAll(skillsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// One valid skill, one directory without SKILL.md.
	good := filepath.Join(skillsDir, "good")
	if err := os.MkdirAll(good, 0755); err != nil {
		t.Fatal(err)
	}
	writeSkillMD(t, good, "---\nname: good\ndescription: Good skill\n---\nBody.\n")

	bad := filepath.Join(skillsDir, "bad")
	if err := os.MkdirAll(bad, 0755); err != nil {
		t.Fatal(err)
	}
	// No SKILL.md in bad.

	skills, errs := LoadAllSkills(kbRoot)
	if len(skills) != 1 {
		t.Errorf("len(skills) = %d; want 1", len(skills))
	}
	if len(errs) != 1 {
		t.Errorf("len(errs) = %d; want 1", len(errs))
	}
}

func TestCatalog(t *testing.T) {
	skills := []Skill{
		{Name: "alpha", Description: "First skill", Version: "1.0.0", DirPath: "skills/alpha"},
		{Name: "beta", Description: "Second skill", DirPath: "skills/beta"},
	}

	entries := Catalog(skills)
	if len(entries) != 2 {
		t.Fatalf("len(entries) = %d; want 2", len(entries))
	}
	if entries[0].Name != "alpha" {
		t.Errorf("entries[0].Name = %q; want %q", entries[0].Name, "alpha")
	}
	if entries[0].Version != "1.0.0" {
		t.Errorf("entries[0].Version = %q; want %q", entries[0].Version, "1.0.0")
	}
	if entries[1].Version != "" {
		t.Errorf("entries[1].Version = %q; want empty", entries[1].Version)
	}
	if entries[0].Path != "skills/alpha" {
		t.Errorf("entries[0].Path = %q; want %q", entries[0].Path, "skills/alpha")
	}
}

func TestValidate(t *testing.T) {
	t.Run("valid skill", func(t *testing.T) {
		s := &Skill{Name: "ok", Description: "Good desc", DirPath: "skills/ok"}
		issues := Validate(s)
		if len(issues) != 0 {
			t.Errorf("expected no issues, got %v", issues)
		}
	})

	t.Run("missing name", func(t *testing.T) {
		s := &Skill{Name: "", Description: "desc", DirPath: "skills/x"}
		issues := Validate(s)
		if len(issues) != 1 {
			t.Fatalf("expected 1 issue, got %d", len(issues))
		}
		if issues[0].Warning {
			t.Error("missing name should be an error, not a warning")
		}
	})

	t.Run("missing description", func(t *testing.T) {
		s := &Skill{Name: "x", Description: "", DirPath: "skills/x"}
		issues := Validate(s)
		if len(issues) != 1 {
			t.Fatalf("expected 1 issue, got %d", len(issues))
		}
		if issues[0].Warning {
			t.Error("missing description should be an error, not a warning")
		}
	})

	t.Run("body too long", func(t *testing.T) {
		lines := make([]string, 501)
		for i := range lines {
			lines[i] = "line"
		}
		s := &Skill{Name: "x", Description: "desc", Body: strings.Join(lines, "\n"), DirPath: "skills/x"}
		issues := Validate(s)
		if len(issues) != 1 {
			t.Fatalf("expected 1 issue, got %d", len(issues))
		}
		if !issues[0].Warning {
			t.Error("long body should be a warning, not an error")
		}
	})

	t.Run("missing name and description", func(t *testing.T) {
		s := &Skill{DirPath: "skills/x"}
		issues := Validate(s)
		if len(issues) != 2 {
			t.Fatalf("expected 2 issues, got %d", len(issues))
		}
	})
}

func TestLoadAllFromFS(t *testing.T) {
	fsys := fstest.MapFS{
		"bundled/kb-create/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: kb-create\ndescription: Guide KB creation\nversion: \"1.0\"\n---\nBody here.\n"),
		},
		"bundled/other-skill/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: other-skill\ndescription: Another skill\n---\nBody.\n"),
		},
	}

	skills, errs := LoadAllFromFS(fsys, "bundled")
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(skills) != 2 {
		t.Fatalf("len(skills) = %d; want 2", len(skills))
	}

	found := map[string]bool{}
	for _, s := range skills {
		found[s.Name] = true
	}
	if !found["kb-create"] {
		t.Error("kb-create skill not found")
	}
	if !found["other-skill"] {
		t.Error("other-skill not found")
	}
}

func TestBundledSkillsValidate(t *testing.T) {
	skills, errs := LoadAllFromFS(skillbundle.FS, "bundled")
	if len(errs) != 0 {
		t.Fatalf("load bundled skills: %v", errs)
	}

	found := make(map[string]bool, len(skills))
	for i := range skills {
		found[skills[i].Name] = true
		if issues := Validate(&skills[i]); len(issues) != 0 {
			t.Errorf("bundled skill %q failed validation: %v", skills[i].Name, issues)
		}
	}

	for _, name := range []string{"cartographer-ops", "cartographer-docs", "cartographer-kb-answer", "cartographer-kb-conflict-resolve", "cartographer-kb-correct", "cartographer-kb-create", "cartographer-kb-doctor", "cartographer-kb-import", "cartographer-kb-ingest", "cartographer-kb-ingest-plan", "cartographer-kb-source-author", "cartographer-feedback"} {
		if !found[name] {
			t.Errorf("bundled skill %q not found", name)
		}
	}
}

func TestLoadAllFromFSPartialError(t *testing.T) {
	fsys := fstest.MapFS{
		"bundled/good/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: good\ndescription: Good skill\n---\nBody.\n"),
		},
		// bad/ has no SKILL.md — simulate by not adding one
		"bundled/bad/other.txt": &fstest.MapFile{
			Data: []byte("not a skill"),
		},
	}

	skills, errs := LoadAllFromFS(fsys, "bundled")
	if len(skills) != 1 {
		t.Errorf("len(skills) = %d; want 1", len(skills))
	}
	if len(errs) != 1 {
		t.Errorf("len(errs) = %d; want 1", len(errs))
	}
}

// --- one rule set, the intersection of what the clients accept (D191) ---

func TestValidate_NameRules(t *testing.T) {
	for _, tc := range []struct {
		name     string
		skill    string
		wantRule string
	}{
		{"lowercase kebab is valid", "query-rete", ""},
		{"digits are valid", "kb2-sync", ""},
		{"single segment is valid", "runbooks", ""},
		{"uppercase", "Query-Rete", "name_invalid"},
		{"underscore", "query_rete", "name_invalid"},
		{"leading dash", "-query", "name_invalid"},
		{"trailing dash", "query-", "name_invalid"},
		{"double dash is the retired namespace convention", "kbinfra--query-rete", "name_invalid"},
		{"space", "query rete", "name_invalid"},
		{"65 characters", strings.Repeat("a", 65), "name_too_long"},
		{"64 characters is the limit, not over it", strings.Repeat("a", 64), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Skill{Name: tc.skill, Description: "desc", DirPath: "skills/" + tc.skill}
			bad := FirstError(Validate(s))
			if tc.wantRule == "" {
				if bad != nil {
					t.Fatalf("%q should be valid, got %s: %s", tc.skill, bad.Rule, bad.Message)
				}
				return
			}
			if bad == nil {
				t.Fatalf("%q should be refused with %s", tc.skill, tc.wantRule)
			}
			if bad.Rule != tc.wantRule {
				t.Errorf("%q: rule = %q; want %q (%s)", tc.skill, bad.Rule, tc.wantRule, bad.Message)
			}
		})
	}
}

// The failure this rule exists for: the manifest registers the artifact under
// the frontmatter name but hashes and reads the directory, so a mismatch sends
// ReadArtifactFiles to a path that does not exist.
func TestValidate_NameMustMatchDirectory(t *testing.T) {
	s := &Skill{Name: "bar", Description: "desc", DirPath: "skills/foo"}
	bad := FirstError(Validate(s))
	if bad == nil {
		t.Fatal("skills/foo with name: bar must be refused")
	}
	if bad.Rule != "name_directory_mismatch" {
		t.Errorf("rule = %q; want name_directory_mismatch", bad.Rule)
	}
	if !strings.Contains(bad.Message, "foo") || !strings.Contains(bad.Message, "bar") {
		t.Errorf("message must name both: %s", bad.Message)
	}
}

func TestValidate_SeveritySplit(t *testing.T) {
	// Warnings degrade quality; they must never exclude a skill, or an
	// existing KB's long descriptions would start blocking syncs that work.
	long := &Skill{Name: "ok", Description: strings.Repeat("d", maxSkillDescriptionLen+1), DirPath: "skills/ok"}
	issues := Validate(long)
	if len(issues) != 1 || !issues[0].Warning {
		t.Fatalf("a long description must be exactly one warning, got %+v", issues)
	}
	if FirstError(issues) != nil {
		t.Error("a warning-only skill must not be excluded")
	}
}

// --- the frontmatter a client cannot parse (D212) ---

// The defect this rule exists for, verbatim: a description containing ": " is
// not valid YAML, every reader in this repository accepted it, and the client
// dropped the skill from its catalogue with no message anywhere.
func TestValidate_FrontmatterInvalidYAML(t *testing.T) {
	tests := []struct {
		name        string
		frontmatter string
		wantRule    string // "" = accepted
	}{
		{
			"colon-space in an unquoted scalar",
			"name: my-skill\ndescription: Sibling of the cartographer-propose-plan skill: it writes issues\n",
			"frontmatter_invalid_yaml",
		},
		{
			"the same value, quoted",
			"name: my-skill\ndescription: \"Sibling of the cartographer-propose-plan skill: it writes issues\"\n",
			"",
		},
		{
			"the same value, colon replaced",
			"name: my-skill\ndescription: Sibling of the cartographer-propose-plan skill — it writes issues\n",
			"",
		},
		{
			"a colon with no space is legal in a plain scalar",
			"name: my-skill\ndescription: see http://example.test/x and a:b\n",
			"",
		},
		{
			"tab indentation, which YAML forbids",
			"name: my-skill\ndescription: ok\nmetadata:\n\tversion: 1\n",
			"frontmatter_invalid_yaml",
		},
		{
			"a list where a mapping is required",
			"- name: my-skill\n- description: ok\n",
			"frontmatter_invalid_yaml",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &Skill{
				Name:        "my-skill",
				Description: "desc",
				DirPath:     "skills/my-skill",
				Frontmatter: tc.frontmatter,
			}
			var got string
			for _, iss := range Validate(s) {
				if iss.Rule == "frontmatter_invalid_yaml" {
					if iss.Warning {
						t.Error("an unloadable skill is an error, not a warning")
					}
					got = iss.Rule
				}
			}
			if got != tc.wantRule {
				t.Errorf("rule = %q; want %q", got, tc.wantRule)
			}
		})
	}
}

// The message has to be actionable: it names the consequence (the client says
// nothing) and the usual cause, because the author's file looks fine to them.
func TestValidate_FrontmatterInvalidYAMLMessageIsActionable(t *testing.T) {
	s := &Skill{
		Name: "my-skill", Description: "desc", DirPath: "skills/my-skill",
		Frontmatter: "name: my-skill\ndescription: a: b\n",
	}
	bad := FirstError(Validate(s))
	if bad == nil {
		t.Fatal("invalid YAML frontmatter must be refused")
	}
	if bad.Rule != "frontmatter_invalid_yaml" {
		t.Fatalf("rule = %q; want frontmatter_invalid_yaml", bad.Rule)
	}
	for _, want := range []string{"without reporting anything", `": "`, "quote the value"} {
		if !strings.Contains(bad.Message, want) {
			t.Errorf("message must contain %q: %s", want, bad.Message)
		}
	}
}

// A Skill assembled in memory carries no frontmatter, and must not be judged on
// one it does not have.
func TestValidate_NoFrontmatterMeansNoFrontmatterCheck(t *testing.T) {
	s := &Skill{Name: "my-skill", Description: "desc", DirPath: "skills/my-skill"}
	for _, iss := range Validate(s) {
		if strings.HasPrefix(iss.Rule, "frontmatter_") {
			t.Errorf("unexpected %s: %s", iss.Rule, iss.Message)
		}
	}
}

// An unreadable frontmatter used to yield a nameless Skill and no error, so the
// reason surfaced as "name is required" — true, and about the wrong thing.
func TestValidate_FrontmatterUnparseableIsReportedAsItself(t *testing.T) {
	s := &Skill{DirPath: "skills/my-skill", FrontmatterErr: "line 2: could not read"}
	bad := FirstError(Validate(s))
	if bad == nil {
		t.Fatal("an unreadable frontmatter must be refused")
	}
	if bad.Rule != "frontmatter_unparseable" {
		t.Errorf("rule = %q; want frontmatter_unparseable (got %s)", bad.Rule, bad.Message)
	}
	if !strings.Contains(bad.Message, "could not read") {
		t.Errorf("message must carry the parser's reason: %s", bad.Message)
	}
}

// LoadSkill and LoadAllFromFS have to carry the raw block through, or Validate
// has nothing to check.
func TestLoadSkill_CarriesTheRawFrontmatter(t *testing.T) {
	dir := t.TempDir()
	writeSkillMD(t, dir, "---\nname: my-skill\ndescription: A skill: with a colon\n---\nBody.\n")

	s, err := LoadSkill(dir)
	if err != nil {
		t.Fatalf("LoadSkill: %v", err)
	}
	if !strings.Contains(s.Frontmatter, "description:") {
		t.Errorf("Frontmatter was not carried through: %q", s.Frontmatter)
	}
	if bad := FirstError(Validate(s)); bad == nil || bad.Rule != "frontmatter_invalid_yaml" {
		t.Errorf("a loaded skill with invalid YAML must be refused, got %+v", bad)
	}
}

func TestLoadAllFromFS_CarriesTheRawFrontmatter(t *testing.T) {
	fsys := fstest.MapFS{
		"skills/my-skill/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: my-skill\ndescription: A skill: with a colon\n---\nBody.\n"),
		},
	}
	skills, errs := LoadAllFromFS(fsys, "skills")
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(skills) != 1 {
		t.Fatalf("skills = %d; want 1", len(skills))
	}
	if bad := FirstError(Validate(&skills[0])); bad == nil || bad.Rule != "frontmatter_invalid_yaml" {
		t.Errorf("a skill loaded from an FS with invalid YAML must be refused, got %+v", bad)
	}
}

// The whole point of the strict check: every skill this binary ships has to pass
// it, since they are the ones handed to a client on a fresh install.
func TestBundledSkillsHaveClientParseableFrontmatter(t *testing.T) {
	skills, errs := LoadAllFromFS(skillbundle.FS, "bundled")
	if len(errs) != 0 {
		t.Fatalf("loading the bundled skills: %v", errs)
	}
	if len(skills) == 0 {
		t.Fatal("no bundled skill found: the check is not doing anything")
	}
	for _, s := range skills {
		if s.Frontmatter == "" {
			t.Errorf("%s: no frontmatter carried, so it was not checked", s.DirPath)
			continue
		}
		if err := strictFrontmatterYAML(s.Frontmatter); err != nil {
			t.Errorf("%s: a client will drop this skill — %v", s.DirPath, err)
		}
	}
}

// A description in a block scalar is valid YAML, so the clients load it: the
// fields come from the strict map, not from the lenient reader's view of ">-".
func TestLoadSkillBlockScalarDescription(t *testing.T) {
	for header, want := range map[string]string{
		">-": "Use when folding text.",
		"|":  "Use when\nfolding text.",
	} {
		dir := filepath.Join(t.TempDir(), "my-skill")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeSkillMD(t, dir, "---\nname: my-skill\ndescription: "+header+"\n  Use when\n  folding text.\nmetadata:\n  version: 2.0.1\n---\nbody\n")
		s, err := LoadSkill(dir)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(header, ">") && s.Description != want {
			t.Errorf("%s: Description = %q, want %q", header, s.Description, want)
		}
		if strings.HasPrefix(header, "|") && s.Description != want {
			t.Errorf("%s: Description = %q, want %q", header, s.Description, want)
		}
		if s.Version != "2.0.1" {
			t.Errorf("%s: Version = %q", header, s.Version)
		}
		for _, is := range Validate(s) {
			if is.Rule == "description_required" || is.Rule == "description_too_long" {
				t.Errorf("%s: unexpected %s", header, is.Rule)
			}
		}
	}
}

// Broken strict YAML still falls back to the lenient reader.
func TestLoadSkillStrictFailureFallsBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-skill")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSkillMD(t, dir, "---\nname: my-skill\ndescription: Use when: a colon\n---\nbody\n")
	s, err := LoadSkill(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "my-skill" || s.Description != "Use when: a colon" {
		t.Errorf("fallback lost fields: %q %q", s.Name, s.Description)
	}
}
