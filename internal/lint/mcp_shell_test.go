package lint

import (
	"slices"
	"strings"
	"testing"
)

// AC-secrets-run-6 (lint half): mcp_shell_command is an observation about an
// artifact file, whole-KB only; a descriptor without a shell string is quiet,
// and an invalid one is mcp_invalid's.
func TestMCPShellObservationItem(t *testing.T) {
	t.Parallel()
	k, path := obsFixtures["mcp_shell_command"](t)
	writeFile(t, k.Root, "mcp/plain.json", `{"type":"stdio","command":"srv","args":["-c","cfg"]}`)
	writeFile(t, k.Root, "mcp/http.json", `{"type":"http","url":"https://example.com/mcp"}`)
	writeFile(t, k.Root, "mcp/broken.json", `{"type":"stdio"`)
	var got []ReviewItem
	for _, it := range itemsOf(review(t, k), ReviewObservation) {
		if it.Check == "mcp_shell_command" {
			got = append(got, it)
		}
	}
	if len(got) != 1 {
		t.Fatalf("items = %+v", got)
	}
	if got[0].Artifact != path || len(got[0].Concepts) != 0 || !got[0].wholeGraph {
		t.Errorf("item = %+v", got[0])
	}
	if kept := FilterReview(got, func(string) bool { return true }, false); len(kept) != 0 {
		t.Error("a partial-scope caller received an artifact item")
	}
}

// AC-secrets-run-9 (lint half): the observation also covers the MCP servers a
// skill or an agent declares in its frontmatter, and stops once they are split.
func TestMCPShellObservationCoversFrontmatter(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	const decl = "mcpServers:\n  piped:\n    command: %s\n    args: [\"-c\", \"srv | tee log\"]\n"
	skill := func(cmd string) string {
		return "---\nname: probe\ndescription: Probes\n" + strings.Replace(decl, "%s", cmd, 1) + "---\n# Probe\n"
	}
	writeFile(t, k.Root, "skills/probe/SKILL.md", skill("bash"))
	writeFile(t, k.Root, "agents/auditor.md", "---\nname: auditor\ndescription: Audits\n"+strings.Replace(decl, "%s", "sh", 1)+"---\nAudit.\n")
	writeFile(t, k.Root, "skills/quiet/SKILL.md", skillMD("quiet", "Quiet", "# Quiet\n"))
	paths := func() []string {
		var got []string
		for _, it := range itemsOf(review(t, k), ReviewObservation) {
			if it.Check == "mcp_shell_command" {
				got = append(got, it.Artifact)
			}
		}
		slices.Sort(got)
		return got
	}
	if got := paths(); len(got) != 2 || got[0] != "agents/auditor.md" || got[1] != "skills/probe/SKILL.md" {
		t.Fatalf("items = %v", got)
	}
	writeFile(t, k.Root, "skills/probe/SKILL.md", skill("srv"))
	writeFile(t, k.Root, "agents/auditor.md", "---\nname: auditor\ndescription: Audits\n---\nAudit.\n")
	if got := paths(); len(got) != 0 {
		t.Fatalf("after the fix: %v", got)
	}
}
