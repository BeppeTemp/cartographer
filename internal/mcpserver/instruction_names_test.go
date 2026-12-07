package mcpserver

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// instructionSkillShaped matches a bundled skill the way the generated text
// names it (`cartographer-ops`).
var instructionSkillShaped = regexp.MustCompile(`\bcartographer-[a-z][a-z0-9]*(?:-[a-z0-9]+)*`)

// instructionPlainTools are the tools the generated text cites without a
// prefix of toolPrefixes (`search`): toolShaped cannot find them, so they are
// listed, and each must be a registered tool.
var instructionPlainTools = []string{"search"}

// generatedInstructionTexts renders every piece of generated text an agent
// follows: the shared operational bullets (each feedback mode), the per-KB
// section of a KB with skills and a map, and the handshake guide.
func generatedInstructionTexts(t *testing.T) map[string]string {
	t.Helper()
	texts := map[string]string{}
	for _, mode := range []string{"", "custom", "off"} {
		texts["shared operational section ("+mode+")"] = provisioning.SharedOperationalSection(mode)
	}
	root := t.TempDir()
	for path, body := range map[string]string{
		filepath.Join("data", "notes", "a.md"):       "# a\n",
		filepath.Join("skills", "alpha", "SKILL.md"): "---\nname: alpha\ndescription: Use when testing alpha.\n---\nBody.\n",
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, routed := range []bool{false, true} {
		m, err := contract.BuildManifest(nil, map[string]string{"kb-a": root}, contract.BuildOptions{RoutedMount: routed})
		if err != nil {
			t.Fatalf("BuildManifest: %v", err)
		}
		for _, a := range m.Artifacts {
			if a.Kind == "instructions" && len(a.Files) > 0 {
				texts["instructions block of "+a.Name] += string(a.Files[0].Content)
			}
		}
		for _, mode := range []string{"", "custom", "off"} {
			texts["handshake guide ("+mode+")"] += contract.RenderGuide(
				[]contract.GuideKB{{Name: "kb-a", Archives: []string{"notes"}}},
				contract.GuideOptions{Routed: routed, Feedback: mode})
		}
	}
	for name, text := range texts {
		if strings.TrimSpace(text) == "" {
			t.Fatalf("%s is empty: the check would pass without reading anything", name)
		}
	}
	return texts
}

// TestInstructionNamesResolve: every tool and bundled skill the generated
// instructions tell an agent to use exists. (The CLI commands they cite are
// checked against the command table in cmd/cartographer.)
func TestInstructionNamesResolve(t *testing.T) {
	t.Parallel()
	tools := fullRegistry(t)
	skills := map[string]bool{}
	entries, err := fs.ReadDir(skillbundle.FS, "bundled")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			skills[e.Name()] = true
		}
	}
	for _, name := range instructionPlainTools {
		if tools[name] == nil {
			t.Errorf("instructionPlainTools lists %q, which is not a registered tool", name)
		}
	}
	lintReg := lintNames()

	cited := map[string]bool{}
	for where, text := range generatedInstructionTexts(t) {
		for _, m := range toolShaped.FindAllStringSubmatch(text, -1) {
			name := m[1]
			if tools[name] != nil || docsNonTools[name] || lintReg[name] {
				cited[name] = true
				continue
			}
			for _, p := range toolPrefixes {
				if strings.HasPrefix(name, p) {
					t.Errorf("%s cites the tool %q, which is not registered", where, name)
					break
				}
			}
		}
		for _, name := range instructionPlainTools {
			if strings.Contains(text, "`"+name+"`") {
				cited[name] = true
			}
		}
		for _, name := range instructionSkillShaped.FindAllString(text, -1) {
			if !skills[name] {
				t.Errorf("%s cites the skill %q, which is not in the bundled skills", where, name)
			}
			cited["skill:"+name] = true
		}
	}
	// A guard against an extraction that stopped matching.
	for _, want := range []string{"concept_read", "kb_guide", "skill:cartographer-ops", "skill:cartographer-docs"} {
		if !cited[want] {
			keys := make([]string, 0, len(cited))
			for k := range cited {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			t.Errorf("the generated text no longer cites %q (cites %v): the extraction may have broken", want, keys)
		}
	}
}
