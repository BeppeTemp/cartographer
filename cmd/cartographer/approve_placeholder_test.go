package main

import (
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func TestApprovalPreviewShowsResolvedPlaceholders(t *testing.T) {
	a := contract.Artifact{Kind: "hook", Name: "greet", Source: "kb:kb-a", ContentHash: "h1", Files: []contract.ArtifactFile{
		{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}`)},
		{Path: "run.sh", Content: []byte("exec {{path:tools}}/run {{repo:r}}\n"), Executable: true},
	}}
	entries := map[string]string{"path:tools": "/p1", "repo:r": contract.UnresolvedPlaceholder}
	var b strings.Builder
	if err := printApprovalPreview(&b, a, nil, nil, entries); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, "placeholder: {{path:tools}} -> /p1") || !strings.Contains(out, "placeholder: {{repo:r}} -> (unresolved here") {
		t.Errorf("preview must name each placeholder and its path:\n%s", out)
	}
}

func TestApprovalDiffNamesMovedPlaceholders(t *testing.T) {
	prev := &clientconfig.MCPApproval{ApprovedAt: time.Now(), PathBinding: contract.PlaceholderBinding(map[string]string{"path:tools": "/p1"}),
		PathTargets: map[string]string{"path:tools": "/p1"}}
	var b strings.Builder
	printPlaceholderDiff(&b, prev, map[string]string{"path:tools": "/p2"})
	if !strings.Contains(b.String(), "path:tools: /p1 -> /p2") {
		t.Errorf("diff: %q", b.String())
	}
	b.Reset()
	printPlaceholderDiff(&b, &clientconfig.MCPApproval{ApprovedAt: time.Now()}, map[string]string{"path:tools": "/p2"})
	if !strings.Contains(b.String(), "recorded no resolved paths") {
		t.Errorf("legacy diff: %q", b.String())
	}
}
