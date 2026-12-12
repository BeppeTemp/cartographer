package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func gateSkill(body, script string) contract.Artifact {
	files := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: demo\ndescription: Use when testing.\n---\n" + body + "\n")},
		{Path: "run.sh", Content: []byte(script), Executable: true},
	}
	return contract.Artifact{Kind: "skill", Name: "demo", Source: "kb:kb-a", Files: files,
		ContentHash: contract.HashArtifactFiles(files), ApprovalHash: contract.ApprovalHashFiles("skill", files)}
}

// AC-approval-scope-10
func TestSnapshotArtifactsApprovalHashStandsOnBodyEdit(t *testing.T) {
	base := gateSkill("body", "echo a\n")
	cfg := clientconfig.Default()
	if err := cfg.ApproveBound("kb-a", "skill/demo", base.ContentHash, base.ApprovalHash, "", "", "", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	arts := snapshotArtifacts([]contract.Artifact{gateSkill("another body", "echo a\n"), gateSkill("body", "echo b\n")}, cfg)
	if arts[0].Trust != "approved" || arts[1].Trust != "approval_stale" {
		t.Fatalf("trust = %q, %q; want approved, approval_stale", arts[0].Trust, arts[1].Trust)
	}
	// The probe, doctor and apply read the same map: the suffix key carries it.
	opts := provisioning.ApplyOptions{ApprovedMCP: cfg.ApprovedMCPHashes()}
	if !provisioning.ApprovalStands(gateSkill("another body", "echo a\n"), opts) || provisioning.ApprovalStands(gateSkill("body", "echo b\n"), opts) {
		t.Fatal("ApprovalStands over ApprovedMCPHashes disagrees with the snapshot")
	}
}

func TestPrintApprovalDiffUnchangedWhenTheApprovalStands(t *testing.T) {
	prev := &clientconfig.MCPApproval{ContentHash: "old", ApprovedAt: time.Now(), Content: `{"url":"a"}`}
	var buf bytes.Buffer
	printApprovalDiff(&buf, prev, true, []byte(`{"url":"a","requires":"x"}`), nil)
	if !strings.Contains(buf.String(), "unchanged since approved") {
		t.Fatalf("output: %q", buf.String())
	}
	buf.Reset()
	printApprovalDiff(&buf, prev, false, []byte(`{"url":"b"}`), nil)
	if !strings.Contains(buf.String(), "changed since approved") {
		t.Fatalf("output: %q", buf.String())
	}
}
