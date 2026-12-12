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
