package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func withStdin(t *testing.T, input string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(input); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; f.Close() })
}

func mcpDescriptorAt(kb, name, url string) contract.Artifact {
	files := []contract.ArtifactFile{{Path: name + ".json", Content: []byte(`{"type":"http","url":"` + url + `"}`)}}
	return contract.Artifact{Kind: "mcp", Name: name, Source: "kb:" + kb, ContentHash: provisioning.ContentHashFiles(files), Files: files}
}

// twoKBFixture serves a pending hook and two MCP descriptors from two KBs.
func twoKBFixture(t *testing.T, interactive bool) (string, []contract.Artifact) {
	t.Helper()
	home := pendingFixture(t, interactive)
	arts := []contract.Artifact{
		migrationHook("h-guard"),
		mcpDescriptorAt("kb-a", "alpha", "https://a.example.com/mcp"),
		mcpDescriptorAt("kb-b", "beta", "https://b.example.com/mcp"),
	}
	arts[0].Source = "kb:kb-a"
	approveManifest = func(_ *clientconfig.Config, kb string) (contract.Manifest, error) {
		var out []contract.Artifact
		for _, a := range arts {
			if kb == "" || a.Source == "kb:"+kb {
				out = append(out, a)
			}
		}
		return contract.Manifest{Artifacts: out}, nil
	}
	old := approvalSecretTargets
	approvalSecretTargets = func(contract.Artifact) (map[string]string, error) { return nil, nil }
	t.Cleanup(func() { approvalSecretTargets = old })
	return home, arts
}

// AC-approval-scope-23
func TestCmdApprovePending_AsksPerMCPDescriptorAcrossKBs(t *testing.T) {
	home, _ := twoKBFixture(t, true)
	withStdin(t, "n\ny\nn\n") // the batch declined, alpha approved, beta declined
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if strings.Count(out, "[y/N]") != 3 || !strings.Contains(out, "Approve MCP alpha from KB kb-a? [y/N]") || !strings.Contains(out, "Approve MCP beta from KB kb-b? [y/N]") {
		t.Errorf("prompts:\n%s", out)
	}
	cfg, _ := clientconfig.Load(home)
	if _, ok := cfg.MCPApprovals["kb-a"]["alpha"]; !ok || len(cfg.MCPApprovals) != 1 || len(cfg.MCPApprovals["kb-a"]) != 1 {
		t.Errorf("approvals = %+v", cfg.MCPApprovals)
	}
	if cfg.MCPApprovals["kb-a"]["alpha"].Content == "" {
		t.Error("the descriptor text was not stored for the next diff")
	}
}

// AC-approval-scope-24
func TestCmdApprovePending_YesNeverApprovesAnMCPDescriptor(t *testing.T) {
	home, _ := twoKBFixture(t, false)
	approvalSecretTargets = func(contract.Artifact) (map[string]string, error) { return nil, errors.New("no server") }
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending", "--yes"}) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"cartographer approve mcp alpha --kb kb-a", "cartographer approve mcp beta --kb kb-b"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals["kb-a"]) != 1 || cfg.MCPApprovals["kb-a"]["hook/guard"].ContentHash == "" || len(cfg.MCPApprovals["kb-b"]) != 0 {
		t.Errorf("approvals = %+v", cfg.MCPApprovals)
	}
}

func TestCmdApprovePending_NonInteractiveRefusesEvenForOnlyMCP(t *testing.T) {
	home, arts := twoKBFixture(t, false)
	arts[0].Kind = "skill" // no longer pending: only the descriptors wait
	arts[0].Name = "plain"
	arts[0].Files = nil
	withStdin(t, "y\ny\n") // piped answers are not a terminal
	var code int
	withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals) != 0 {
		t.Errorf("approved without a terminal: %+v", cfg.MCPApprovals)
	}
}

// AC-approval-scope-25
func TestCmdApprovePending_UnreadableTargetsRefuseThatDescriptorOnly(t *testing.T) {
	home, _ := twoKBFixture(t, true)
	approvalSecretTargets = func(a contract.Artifact) (map[string]string, error) {
		if a.Name == "alpha" {
			return nil, errors.New("cannot bind")
		}
		return nil, nil
	}
	withStdin(t, "y\ny\n") // batch, then beta (alpha never asks)
	var code int
	withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	cfg, _ := clientconfig.Load(home)
	if _, ok := cfg.MCPApprovals["kb-a"]["alpha"]; ok {
		t.Error("alpha was approved without its targets")
	}
	if _, ok := cfg.MCPApprovals["kb-b"]["beta"]; !ok {
		t.Errorf("beta was blocked: %+v", cfg.MCPApprovals)
	}
	if _, ok := cfg.MCPApprovals["kb-a"]["hook/guard"]; !ok {
		t.Errorf("the batch was blocked: %+v", cfg.MCPApprovals)
	}
}

// AC-approval-scope-25: EOF after the first answer writes nothing further.
func TestCmdApprovePending_EOFStopsTheLoop(t *testing.T) {
	home, _ := twoKBFixture(t, true)
	withStdin(t, "y\n") // the batch, then end of input
	var code int
	withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals["kb-a"]) != 1 || len(cfg.MCPApprovals["kb-b"]) != 0 {
		t.Errorf("approvals = %+v", cfg.MCPApprovals)
	}
}

func TestCmdApprovePending_DeclineWritesNothingAndKBNarrows(t *testing.T) {
	home, _ := twoKBFixture(t, true)
	withStdin(t, "n\nn\n")
	var code int
	withStdout(t, func() { code = cmdApprove([]string{"--pending", "--kb", "kb-b"}) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals) != 0 {
		t.Errorf("a decline wrote %+v", cfg.MCPApprovals)
	}
	withStdin(t, "y\n")
	out := withStdout(t, func() { cmdApprove([]string{"--pending", "--kb", "kb-b"}) })
	if strings.Contains(out, "alpha") {
		t.Errorf("--kb kb-b showed kb-a:\n%s", out)
	}
	cfg, _ = clientconfig.Load(home)
	if _, ok := cfg.MCPApprovals["kb-b"]["beta"]; !ok || len(cfg.MCPApprovals) != 1 {
		t.Errorf("approvals = %+v", cfg.MCPApprovals)
	}
}

func TestCmdApprovePending_InputEndedAtBatchNamesTheUnreviewedDescriptors(t *testing.T) {
	home, _ := twoKBFixture(t, true)
	withStdin(t, "") // end of input at the batch prompt
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if want := "2 MCP descriptor(s) left unreviewed; run `cartographer approve --pending` to resume"; !strings.Contains(out, want) {
		t.Errorf("missing %q:\n%s", want, out)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals) != 0 {
		t.Errorf("approvals = %+v", cfg.MCPApprovals)
	}
}

func TestCmdApprovePending_EveryDescriptorFailingExitsOne(t *testing.T) {
	home, _ := twoKBFixture(t, true)
	approvalSecretTargets = func(contract.Artifact) (map[string]string, error) { return nil, errors.New("cannot bind") }
	withStdin(t, "n\n") // decline the batch; both descriptors are refused unread
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, "approved 0, declined 1, 2 MCP descriptor(s) could not be reviewed") {
		t.Errorf("no closing line:\n%s", out)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals) != 0 {
		t.Errorf("approvals = %+v", cfg.MCPApprovals)
	}
}

func TestCmdApprovePending_SummaryCountsDeclinedAndFailed(t *testing.T) {
	twoKBFixture(t, true)
	calls := 0
	approvalSecretTargets = func(contract.Artifact) (map[string]string, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("cannot bind")
		}
		return map[string]string{}, nil
	}
	withStdin(t, "n\nn\n") // decline the batch, then the second descriptor
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	if strings.Contains(out, "nothing approved") || !strings.Contains(out, "approved 0, declined 2, 1 MCP descriptor(s) could not be reviewed") {
		t.Errorf("summary must count the decline apart from the failure:\n%s", out)
	}
}

func TestCmdApprovePending_NonInteractiveRefusesBeforeAnyPreview(t *testing.T) {
	twoKBFixture(t, false)
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if strings.Contains(out, "waiting for approval") {
		t.Errorf("a preview was printed before the refusal:\n%s", out)
	}
}

func TestCmdApprovePending_SummaryIsDisjointWhenSomethingWasApproved(t *testing.T) {
	twoKBFixture(t, true)
	calls := 0
	approvalSecretTargets = func(contract.Artifact) (map[string]string, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("cannot bind")
		}
		return nil, nil
	}
	withStdin(t, "y\nn\n") // approve the batch, fail the first descriptor, decline the second
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if strings.Contains(out, "skipped") || !strings.Contains(out, "approved 1 artifact(s), declined 1, 1 MCP descriptor(s) could not be reviewed") {
		t.Errorf("counts must be disjoint:\n%s", out)
	}
}

func TestCmdApprovePending_SummaryWithoutApprovalsCountsDeclinesAndUnreached(t *testing.T) {
	twoKBFixture(t, true)
	withStdin(t, "n\nn\n") // decline the batch and the first descriptor, input ends at the second
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if want := "approved 0, declined 2, 1 MCP descriptor(s) not reached (input ended)"; !strings.Contains(out, want) {
		t.Errorf("missing %q:\n%s", want, out)
	}
}

func TestCmdApproveSingle_NonInteractiveRefusesBeforeThePreview(t *testing.T) {
	approveFixture(t, false)
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"hook", "guard", "--kb", "kb-a"}) })
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if strings.Contains(out, "SCRIPT-BODY") || strings.Contains(out, "Approve hook guard") {
		t.Errorf("a preview was printed before the refusal:\n%s", out)
	}
}
