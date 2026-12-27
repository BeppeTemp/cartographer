package provisioning

import (
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// AC-skill-commands-ask-3
// AC-approval-scope-6: every reason filesGated or AgentFrontmatterGated gates an
// artifact for yields a non-empty approval item list and a hash that moves when
// the gating content moves.
func TestApprovalHashCoversEveryGateReason(t *testing.T) {
	type tc struct {
		name, kind string
		a, b       []contract.ArtifactFile
	}
	fm := func(extra string) []byte {
		return []byte("---\nname: x\ndescription: d\n" + extra + "---\nbody\n")
	}
	skill := func(extra string) []contract.ArtifactFile {
		return []contract.ArtifactFile{{Path: "SKILL.md", Content: fm(extra)}}
	}
	agent := func(extra string) []contract.ArtifactFile {
		return []contract.ArtifactFile{{Path: "x.md", Content: fm(extra)}}
	}
	cases := []tc{
		{"exec script", "skill",
			append(skill(""), contract.ArtifactFile{Path: "run.sh", Content: []byte("a"), Executable: true}),
			append(skill(""), contract.ArtifactFile{Path: "run.sh", Content: []byte("b"), Executable: true})},
		{"skill hooks", "skill", skill("hooks:\n  a: b\n"), skill("hooks:\n  a: c\n")},
		{"skill mcpServers", "skill", skill("mcpServers:\n  a: b\n"), skill("mcpServers:\n  a: c\n")},
		{"skill bad yaml", "skill", skill("a: b: c\n"), skill("a: b: d\n")},
		{"agent hooks", "agent", agent("hooks:\n  a: b\n"), agent("hooks:\n  a: c\n")},
		{"agent mcp_servers", "agent", agent("mcp_servers:\n  a: b\n"), agent("mcp_servers:\n  a: c\n")},
		{"agent providers", "agent", agent("providers:\n  claude:\n    model: a\n"), agent("providers:\n  claude:\n    model: b\n")},
		{"skill command", "skill",
			[]contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("!`a`")}},
			[]contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("!`b`")}}},
		{"skill nested command", "skill",
			append(skill(""), contract.ArtifactFile{Path: "sub/SKILL.md", Content: []byte("!`a`")}),
			append(skill(""), contract.ArtifactFile{Path: "sub/SKILL.md", Content: []byte("!`b`")})},
		{"agent permissionMode", "agent", agent("permissionMode: auto\n"), agent("permissionMode: acceptEdits\n")},
		{"agent exec", "agent",
			[]contract.ArtifactFile{{Path: "x.md", Content: []byte("a"), Executable: true}},
			[]contract.ArtifactFile{{Path: "x.md", Content: []byte("b"), Executable: true}}},
	}
	for _, c := range cases {
		a := contract.Artifact{Kind: c.kind}
		if !filesGated(a, c.a) && !filesGated(a, c.b) {
			t.Errorf("%s: fixture is not gated", c.name)
		}
		if len(contract.ApprovalItems(c.kind, c.a)) == 0 {
			t.Errorf("%s: empty item list", c.name)
		}
		ha, hb := contract.ApprovalHashFiles(c.kind, c.a), contract.ApprovalHashFiles(c.kind, c.b)
		if ha == "" || ha == hb {
			t.Errorf("%s: hash %q / %q does not follow the gating content", c.name, ha, hb)
		}
	}
}
