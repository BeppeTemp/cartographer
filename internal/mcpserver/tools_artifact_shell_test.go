package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	shellDescriptor = `{"type":"stdio","command":"bash","args":["-c","srv | tee log"]}`
	plainDescriptor = `{"type":"stdio","command":"srv","args":["--log","log"]}`
)

func writeShellArtifact(t *testing.T, s *Server, path, content string, extra map[string]any) ToolResult {
	t.Helper()
	args := map[string]any{"path": path, "content": content}
	for k, v := range extra {
		args[k] = v
	}
	resps := runMCPSequence(t, s, []string{initMsg, artifactCallMsg(t, 2, "artifact_write", args)})
	return decodeToolResult(t, resps[1])
}

// AC-secrets-run-4: a new or changed descriptor that starts a shell with a
// command string is refused; identical bytes and one without a shell pass.
func TestArtifactWrite_RefusesAShellDescriptor(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	// New.
	tr := writeShellArtifact(t, s, "mcp/piped.json", shellDescriptor, nil)
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, "bash with -c runs a shell string") {
		t.Fatalf("new shell descriptor: %+v", tr)
	}
	if _, err := os.Stat(filepath.Join(k.Root, "mcp", "piped.json")); err == nil {
		t.Fatal("a refused write left the file")
	}

	// Without a shell: accepted. Then changed into one: refused, file untouched.
	if tr := writeShellArtifact(t, s, "mcp/piped.json", plainDescriptor, nil); tr.IsError {
		t.Fatalf("plain descriptor: %+v", tr.Content)
	}
	tr = writeShellArtifact(t, s, "mcp/piped.json", shellDescriptor, map[string]any{"if_match": sha256Hex([]byte(plainDescriptor))})
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, "runs a shell string") {
		t.Fatalf("changed to a shell descriptor: %+v", tr)
	}
	if got, _ := os.ReadFile(filepath.Join(k.Root, "mcp", "piped.json")); string(got) != plainDescriptor {
		t.Fatalf("file = %s", got)
	}

	// A descriptor already in the KB (written through git) keeps its bytes:
	// the same bytes again are not refused, a change that keeps the shell is.
	if err := os.WriteFile(filepath.Join(k.Root, "mcp", "git.json"), []byte(shellDescriptor), 0o644); err != nil {
		t.Fatal(err)
	}
	if tr := writeShellArtifact(t, s, "mcp/git.json", shellDescriptor, map[string]any{"if_match": sha256Hex([]byte(shellDescriptor))}); tr.IsError {
		t.Fatalf("identical bytes: %+v", tr.Content)
	}
	changed := strings.Replace(shellDescriptor, "tee log", "tee log2", 1)
	if tr := writeShellArtifact(t, s, "mcp/git.json", changed, map[string]any{"if_match": sha256Hex([]byte(shellDescriptor))}); !tr.IsError {
		t.Fatal("a changed shell descriptor was accepted")
	}
	// The same write once the shell is gone.
	if tr := writeShellArtifact(t, s, "mcp/git.json", plainDescriptor, map[string]any{"if_match": sha256Hex([]byte(shellDescriptor))}); tr.IsError {
		t.Fatalf("fix of a shell descriptor: %+v", tr.Content)
	}
}

// AC-secrets-run-5: a shell descriptor is not moved into another KB, and
// nothing moves; the repair paths share validateArtifactContent, which stays
// lenient, so kb_repair of an existing descriptor is never refused.
func TestArtifactMove_RefusesAShellDescriptor(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	amWriteBytes(t, f.a, "mcp/piped.json", []byte(shellDescriptor), 0o644)
	amWriteBytes(t, f.a, "mcp/plain.json", []byte(plainDescriptor), 0o644)
	xferCommit(t, f.a)
	headA, headB := xferHead(t, f.a), xferHead(t, f.b)

	res := f.move(t, `{"target_kb":"kb-b","paths":["mcp/plain.json","mcp/piped.json"]}`)
	if !res.IsError || !strings.Contains(xferText(res), "mcp/piped.json") || !strings.Contains(xferText(res), "runs a shell string") {
		t.Fatalf("want a refusal naming the file, got %s", xferText(res))
	}
	if !amExists(f.a, "mcp/piped.json") || !amExists(f.a, "mcp/plain.json") || xferHead(t, f.a) != headA || xferHead(t, f.b) != headB {
		t.Error("a refused move changed a KB")
	}
	if res := f.move(t, `{"target_kb":"kb-b","paths":["mcp/plain.json"]}`); res.IsError {
		t.Fatalf("a plain descriptor must move: %s", xferText(res))
	}
	xferClean(t, f.a)
	xferClean(t, f.b)
}

func TestShellGateIsNotInTheSharedValidation(t *testing.T) {
	t.Parallel()
	info := artifactPathInfo{Kind: "mcp", Name: "piped"}
	if err := validateArtifactContent(info, "mcp/piped.json", []byte(shellDescriptor)); err != nil {
		t.Fatalf("validateArtifactContent (shared with kb_repair) refused a shell descriptor: %v", err)
	}
	for _, f := range []string{"tools_repair.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "refuseNewShellDescriptor") {
			t.Errorf("%s calls the write gate: a repair of an existing descriptor must stay possible", f)
		}
	}
}

const (
	fmShellSkill = "---\nname: probe\ndescription: Probes\nmcpServers:\n  piped:\n    command: bash\n    args: [\"-c\", \"srv | tee log\"]\n---\n# Probe\n"
	fmPlainSkill = "---\nname: probe\ndescription: Probes\nmcpServers:\n  piped:\n    command: srv\n    args: [\"--log\", \"log\"]\n---\n# Probe\n"
	fmShellAgent = "---\nname: auditor\ndescription: Audits\nmcpServers:\n  piped:\n    command: sh\n    args: [\"-c\", \"srv | tee log\"]\n---\nAudit.\n"
)

// AC-secrets-run-8: a new or changed SKILL.md or agent whose frontmatter
// starts a shell with a command string is refused; identical bytes and one
// without a shell pass.
func TestArtifactWrite_RefusesAShellInFrontmatter(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	for _, c := range []struct{ path, shell string }{
		{"skills/probe/SKILL.md", fmShellSkill},
		{"agents/auditor.md", fmShellAgent},
	} {
		tr := writeShellArtifact(t, s, c.path, c.shell, nil)
		if !tr.IsError || !strings.Contains(tr.Content[0].Text, `MCP server(s) "piped" (`) || !strings.Contains(tr.Content[0].Text, "a shell string") {
			t.Fatalf("%s new: %+v", c.path, tr)
		}
		if _, err := os.Stat(filepath.Join(k.Root, filepath.FromSlash(c.path))); err == nil {
			t.Fatalf("%s: a refused write left the file", c.path)
		}
	}

	// Without a shell: accepted; changed into one: refused; fixed again: accepted.
	if tr := writeShellArtifact(t, s, "skills/probe/SKILL.md", fmPlainSkill, nil); tr.IsError {
		t.Fatalf("plain skill: %+v", tr.Content)
	}
	tr := writeShellArtifact(t, s, "skills/probe/SKILL.md", fmShellSkill, map[string]any{"if_match": sha256Hex([]byte(fmPlainSkill))})
	if !tr.IsError {
		t.Fatal("a skill changed into a shell declaration was accepted")
	}

	// Identical bytes of a file already in the KB (written through git) pass.
	amWriteBytes(t, k, "agents/auditor.md", []byte(fmShellAgent), 0o644)
	if tr := writeShellArtifact(t, s, "agents/auditor.md", fmShellAgent, map[string]any{"if_match": sha256Hex([]byte(fmShellAgent))}); tr.IsError {
		t.Fatalf("identical bytes: %+v", tr.Content)
	}
	changed := strings.Replace(fmShellAgent, "tee log", "tee log2", 1)
	if tr := writeShellArtifact(t, s, "agents/auditor.md", changed, map[string]any{"if_match": sha256Hex([]byte(fmShellAgent))}); !tr.IsError {
		t.Fatal("a changed shell agent was accepted")
	}
}

// An edit that leaves the shell servers of a file as they were passes (body,
// another key); a new server, or another command or args, is refused naming
// every one of them; a SKILL.md deeper in the skill is a resource.
func TestArtifactWrite_FrontmatterShellOnlyWhatIsNew(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	amWriteBytes(t, k, "skills/probe/SKILL.md", []byte(fmShellSkill), 0o644)
	ifm := map[string]any{"if_match": sha256Hex([]byte(fmShellSkill))}

	body := strings.Replace(fmShellSkill, "# Probe", "# Probe\nmore text", 1)
	if tr := writeShellArtifact(t, s, "skills/probe/SKILL.md", body, ifm); tr.IsError {
		t.Fatalf("a body edit was refused: %+v", tr.Content)
	}
	descr := strings.Replace(fmShellSkill, "Probes", "Probes more", 1)
	if tr := writeShellArtifact(t, s, "skills/probe/SKILL.md", descr, map[string]any{"if_match": sha256Hex([]byte(body))}); tr.IsError {
		t.Fatalf("an edit of another key was refused: %+v", tr.Content)
	}

	ifm = map[string]any{"if_match": sha256Hex([]byte(descr))}
	two := strings.Replace(fmShellSkill, "---\n# Probe", "  second:\n    command: sh\n    args: [\"-c\", \"x\"]\n  third:\n    command: zsh\n    args: [\"-c\", \"y\"]\n---\n# Probe", 1)
	tr := writeShellArtifact(t, s, "skills/probe/SKILL.md", two, ifm)
	if !tr.IsError || !strings.Contains(tr.Content[0].Text, `"second"`) || !strings.Contains(tr.Content[0].Text, `"third"`) || strings.Contains(tr.Content[0].Text, `"piped"`) {
		t.Fatalf("two new servers: %+v", tr)
	}
	other := strings.Replace(fmShellSkill, "srv | tee log", "srv | tee other", 1)
	if tr := writeShellArtifact(t, s, "skills/probe/SKILL.md", other, ifm); !tr.IsError {
		t.Fatal("a changed command string was accepted")
	}

	// Not the skill file: a SKILL.md below the top level.
	if tr := writeShellArtifact(t, s, "skills/probe/sub/SKILL.md", fmShellSkill, nil); tr.IsError {
		t.Fatalf("a nested SKILL.md is a resource: %+v", tr.Content)
	}
}
