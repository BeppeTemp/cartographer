package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// AC-secrets-run-23: the observation names the entries and their client, and a
// list of Claude Code names produces none.
func TestAgentToolsForeignVocabulary(t *testing.T) {
	k := tempKB(t)
	writeFile(t, k.Root, "agents/runner.md", "---\nname: runner\ndescription: Runs\ntools:\n  - Read\n  - read_file\n  - execute_bash\n---\nRun.\n")
	writeFile(t, k.Root, "agents/claude.md", "---\nname: claude\ndescription: C\ntools: Read, Grep, Bash\n---\nC.\n")
	writeFile(t, k.Root, "agents/native.md", "---\nname: native\ndescription: N\nproviders:\n  antigravity:\n    tools: [run_command]\n---\nN.\n")
	var got []Finding
	for _, f := range observed(t, k) {
		if f.Check == "agent_tools_foreign_vocabulary" {
			got = append(got, f)
		}
	}
	if len(got) != 1 || got[0].Path != "agents/runner.md" || !got[0].Artifact {
		t.Fatalf("want one observation on agents/runner.md, got %+v", got)
	}
	for _, want := range []string{"read_file (antigravity, kiro)", "execute_bash (kiro)"} {
		if !strings.Contains(got[0].Message, want) {
			t.Errorf("message %q lacks %q", got[0].Message, want)
		}
	}
	if strings.Contains(got[0].Message, "Read ") {
		t.Errorf("a Claude Code name is reported: %q", got[0].Message)
	}
}

// The observation is never a lint finding, so a scoped lint does not report it.
func TestAgentToolsForeignVocabularyIsNotALintFinding(t *testing.T) {
	k := tempKB(t)
	writeFile(t, k.Root, "agents/runner.md", "---\nname: runner\ndescription: Runs\ntools: [run_command]\n---\nRun.\n")
	findings, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Check == "agent_tools_foreign_vocabulary" {
			t.Fatalf("lint returned the observation: %+v", f)
		}
	}
}

// AC-secrets-run-24: the observation is in the registry and its item is a
// whole-graph artifact item, so only a caller that sees the whole KB gets it.
func TestAgentToolsForeignVocabularyItemIsWholeKB(t *testing.T) {
	if _, ok := ObservationSpecOf("agent_tools_foreign_vocabulary"); !ok {
		t.Fatal("not in Observations()")
	}
	it, ok := observationItem(Finding{Check: "agent_tools_foreign_vocabulary", Path: "agents/runner.md", Message: "m", Artifact: true})
	if !ok || !it.wholeGraph || it.Artifact != "agents/runner.md" || len(it.Concepts) != 0 {
		t.Fatalf("item = %+v", it)
	}
}

// A symlink or an oversize file in agents/ is skipped without a finding or an
// error: kb_review must not follow a link out of the KB nor read without bound.
func TestAgentToolsSkipsSymlinkAndOversize(t *testing.T) {
	k := tempKB(t)
	outside := filepath.Join(t.TempDir(), "host.md")
	body := "---\nname: x\ndescription: X\ntools: [run_command]\n---\nX.\n"
	if err := os.WriteFile(outside, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(k.Root, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(k.Root, "agents", "link.md")); err != nil {
		t.Skipf("symlinks need privilege here: %v", err)
	}
	for _, rel := range []string{"hooks/h/hook.json", "mcp/x.json", "instructions.md"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(k.Root, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(k.Root, rel)); err != nil {
			t.Skipf("symlinks need privilege here: %v", err)
		}
	}
	writeFile(t, k.Root, "agents/big.md", body+strings.Repeat("a", contract.ArtifactMaxFileSize+1))
	for _, f := range observed(t, k) {
		if f.Check == "agent_tools_foreign_vocabulary" {
			t.Fatalf("an unreadable agent produced %+v", f)
		}
	}
	// A linked hook.json, mcp descriptor or instructions.md is never read: none
	// of the lint checks that read them reports the host file's content.
	findings, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Path == "mcp/x.json" || (strings.HasPrefix(f.Path, "hooks/h/") && f.Check == "requires_invalid") {
			t.Fatalf("a linked artifact file was read: %+v", f)
		}
	}
	if readInstructions(k).exists {
		t.Fatal("a symlinked instructions.md was read")
	}
}
