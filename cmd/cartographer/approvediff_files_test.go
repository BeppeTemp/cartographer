package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func skillWithScript(script string, extra ...contract.ArtifactFile) contract.Artifact {
	files := append([]contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: tool\ndescription: d\n---\nbody\n")},
		{Path: "scripts/run.sh", Content: []byte(script), Executable: true},
	}, extra...)
	return contract.Artifact{Kind: "skill", Name: "tool", Source: "kb:kb-a", Files: files, ContentHash: provisioning.ContentHashFiles(files)}
}

func approvalOf(a contract.Artifact) *clientconfig.MCPApproval {
	return &clientconfig.MCPApproval{ContentHash: a.ContentHash, ApprovedAt: time.Unix(100, 0), ApprovalHash: recordedApprovalHash(a), Files: approvedFilesOf(a)}
}

func filesDiff(prev *clientconfig.MCPApproval, a contract.Artifact) string {
	var b bytes.Buffer
	printApprovalFilesDiff(&b, prev, contract.ApprovalItems(a.Kind, a.Files))
	return b.String()
}

// AC-approval-scope-19
func TestPrintApprovalFilesDiff_NamesChangedAddedRemovedAndExec(t *testing.T) {
	old := skillWithScript("#!/bin/sh\necho 1\n", contract.ArtifactFile{Path: "lib/old.py", Content: []byte("x")})
	prev := approvalOf(old)

	changed := skillWithScript("#!/bin/sh\necho 2\n", contract.ArtifactFile{Path: "lib/old.py", Content: []byte("x")})
	if got := filesDiff(prev, changed); !strings.Contains(got, "changed since your approval:\n  changed  scripts/run.sh\n") || !strings.Contains(got, "unchanged: 2 file(s)") {
		t.Errorf("changed:\n%s", got)
	}
	added := skillWithScript("#!/bin/sh\necho 1\n", contract.ArtifactFile{Path: "lib/old.py", Content: []byte("x")}, contract.ArtifactFile{Path: "x.json", Content: []byte("{}")})
	if got := filesDiff(prev, added); !strings.Contains(got, "  added    x.json\n") {
		t.Errorf("added:\n%s", got)
	}
	removed := skillWithScript("#!/bin/sh\necho 1\n")
	if got := filesDiff(prev, removed); !strings.Contains(got, "  removed  lib/old.py\n") {
		t.Errorf("removed:\n%s", got)
	}
	noExec := skillWithScript("#!/bin/sh\necho 1\n", contract.ArtifactFile{Path: "lib/old.py", Content: []byte("x")})
	noExec.Files[1].Executable = false
	if got := filesDiff(prev, noExec); !strings.Contains(got, "  exec bit scripts/run.sh: yes -> no\n") {
		t.Errorf("exec:\n%s", got)
	}
	fm := skillWithScript("#!/bin/sh\necho 1\n", contract.ArtifactFile{Path: "lib/old.py", Content: []byte("x")})
	fm.Files[0].Content = []byte("---\nname: tool\ndescription: other\n---\nbody\n")
	if got := filesDiff(prev, fm); !strings.Contains(got, "  frontmatter  SKILL.md\n") {
		t.Errorf("frontmatter:\n%s", got)
	}
	if got := filesDiff(prev, old); got != "unchanged: 3 file(s)\n" {
		t.Errorf("same:\n%s", got)
	}
}

// AC-approval-scope-20
func TestPrintApprovalFilesDiff_NoUsableList(t *testing.T) {
	a := skillWithScript("#!/bin/sh\n")
	if got := filesDiff(nil, a); got != "" {
		t.Errorf("a first approval prints %q", got)
	}
	good := approvalOf(a)
	cases := map[string]func(p *clientconfig.MCPApproval){
		"no list": func(p *clientconfig.MCPApproval) { p.Files = nil },
		"too long": func(p *clientconfig.MCPApproval) {
			p.Files = make([]clientconfig.ApprovedFile, contract.ArtifactMaxFiles+1)
		},
		"bad path":     func(p *clientconfig.MCPApproval) { p.Files[1].Path = "../x" },
		"bad digest":   func(p *clientconfig.MCPApproval) { p.Files[1].SHA256 = strings.ToUpper(p.Files[1].SHA256) },
		"short":        func(p *clientconfig.MCPApproval) { p.Files[0].SHA256 = "abc" },
		"unknown part": func(p *clientconfig.MCPApproval) { p.Files[0].Part = "descriptor" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			p := *good
			p.Files = append([]clientconfig.ApprovedFile(nil), good.Files...)
			mut(&p)
			got := filesDiff(&p, a)
			if got != "previous approval has no stored file list\n" {
				t.Errorf("got %q", got)
			}
			// A bad list never changes what the approval authorizes.
			if !provisioning.StoredApprovalStands(a, p.ContentHash, p.ApprovalHash) {
				t.Error("the approval stopped standing")
			}
		})
	}
}

// AC-approval-scope-19: the preview of a re-approval carries the diff.
func TestApprovalPreview_ShowsTheFileDiff(t *testing.T) {
	old := skillWithScript("#!/bin/sh\necho 1\n")
	now := skillWithScript("#!/bin/sh\necho 2\n")
	var b bytes.Buffer
	if err := printApprovalPreview(&b, now, approvalOf(old), nil, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "  changed  scripts/run.sh\n") {
		t.Errorf("preview:\n%s", b.String())
	}
}

// AC-approval-scope-21, AC-approval-scope-22
func TestApprovedFiles_DigestsOnlyAndAnOlderClientKeepsTheApproval(t *testing.T) {
	dir := t.TempDir()
	a := skillWithScript("#!/bin/sh\necho SECRET-BODY\n")
	cfg := clientconfig.Default()
	if err := cfg.ApproveBound("kb-a", "skill/tool", a.ContentHash, recordedApprovalHash(a), "", "", "", nil, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	cfg.SetApprovalFiles("kb-a", "skill/tool", approvedFilesOf(a))
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(clientconfig.MachinePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"SECRET-BODY", "description: d", "echo"} {
		if bytes.Contains(raw, []byte(leak)) {
			t.Errorf("the machine file holds file content %q:\n%s", leak, raw)
		}
	}
	loaded, err := clientconfig.Load(dir)
	if err != nil || len(loaded.MCPApprovals["kb-a"]["skill/tool"].Files) != 2 {
		t.Fatalf("round trip: %v %+v", err, loaded.MCPApprovals)
	}

	// The previous client's shape: no approval_hash, no files.
	type oldApproval struct {
		ContentHash string    `json:"content_hash"`
		ApprovedAt  time.Time `json:"approved_at"`
	}
	var in struct {
		Approvals map[string]map[string]oldApproval `json:"approvals"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(in)
	if err := os.WriteFile(clientconfig.MachinePath(dir), out, 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !provisioning.ApprovalStands(a, provisioning.ApplyOptions{ApprovedMCP: old.ApprovedMCPHashes()}) {
		t.Error("an approval written without the new fields stopped standing")
	}
	if len(old.MCPApprovals["kb-a"]["skill/tool"].Files) != 0 {
		t.Error("files appeared from nowhere")
	}
}

// AC-approval-scope-16: the migration stores the list with the hash.
func TestFillApprovalHashes_StoresTheFileList(t *testing.T) {
	cfg, manifests, arts := previousClientApprovals(t)
	fillApprovalHashes(cfg, manifests, true)
	got := cfg.MCPApprovals["kb-a"]["skill/tool"].Files
	if len(got) == 0 || !reflectEqualFiles(got, approvedFilesOf(arts[1])) {
		t.Errorf("skill files = %+v", got)
	}
	if len(cfg.MCPApprovals["kb-a"]["srv"].Files) != 0 {
		t.Error("an MCP descriptor keeps its text diff, no file list")
	}
}

func reflectEqualFiles(a, b []clientconfig.ApprovedFile) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A SKILL.md whose coverage switches is both added and removed: each line names
// its part.
func TestPrintApprovalFilesDiff_NamesThePartWhenCoverageSwitches(t *testing.T) {
	a := skillWithScript("#!/bin/sh\necho 1\n")
	prev := approvalOf(a)
	items := contract.ApprovalItems(a.Kind, a.Files)
	var sk *contract.ApprovalItem
	for i := range items {
		if items[i].Path == "SKILL.md" {
			sk = &items[i]
		}
	}
	if sk == nil {
		t.Fatal("no SKILL.md item")
	}
	// Flip the stored side to the other coverage.
	other := contract.ApprovalPartFrontmatter
	if sk.Part == contract.ApprovalPartFrontmatter {
		other = contract.ApprovalPartFile
	}
	for i := range prev.Files {
		if prev.Files[i].Path == "SKILL.md" {
			prev.Files[i].Part = other
		}
	}
	var b bytes.Buffer
	printApprovalFilesDiff(&b, prev, items)
	got := b.String()
	names := map[string]string{contract.ApprovalPartFrontmatter: "(frontmatter)", contract.ApprovalPartFile: "(whole file)"}
	if !strings.Contains(got, "added    SKILL.md "+names[sk.Part]) || !strings.Contains(got, "removed  SKILL.md "+names[other]) {
		t.Errorf("diff does not name the parts:\n%s", got)
	}
}
