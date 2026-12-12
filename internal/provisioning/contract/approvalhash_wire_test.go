package contract

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/artifactsig"
)

func writeWireKB(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"skills/s/SKILL.md": "---\nname: s\ndescription: A skill.\n---\nBody.\n",
		"skills/s/run.sh":   "#!/bin/sh\necho hi\n",
		"agents/a.md":       "---\nname: a\ndescription: An agent.\n---\nPrompt.\n",
		"hooks/h/hook.json": `{"event":"session_start","command":"sh ./check.sh"}`,
		"hooks/h/check.sh":  "echo ok\n",
		"mcp/m.json":        `{"type":"http","url":"https://example.com/mcp"}`,
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestBuildManifestSetsApprovalHash(t *testing.T) {
	root := writeWireKB(t)
	m, err := BuildManifest(nil, map[string]string{"kb-a": root}, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range m.Artifacts {
		switch a.Kind {
		case "skill", "agent", "hook", "mcp":
			seen[a.Kind] = true
			if !strings.HasPrefix(a.ApprovalHash, "v1:") {
				t.Errorf("%s/%s: approval hash %q", a.Kind, a.Name, a.ApprovalHash)
			}
		default:
			if a.ApprovalHash != "" {
				t.Errorf("%s/%s must carry none, got %q", a.Kind, a.Name, a.ApprovalHash)
			}
		}
	}
	for _, k := range []string{"skill", "agent", "hook", "mcp"} {
		if !seen[k] {
			t.Errorf("no %s artifact in the manifest", k)
		}
	}
	// The server's value equals what a client recomputes from the files it reads.
	for _, a := range m.Artifacts {
		if a.Kind == "instructions" || a.ApprovalHash == "" {
			continue
		}
		files, err := ReadArtifactFiles(a, nil, map[string]string{"kb-a": root})
		if err != nil {
			t.Fatal(err)
		}
		if got := ApprovalHashFiles(a.Kind, files); got != a.ApprovalHash {
			t.Errorf("%s/%s: server %q, recomputed %q", a.Kind, a.Name, a.ApprovalHash, got)
		}
	}
}

// AC-approval-scope-8: the field is outside the revision and the signature envelope.
func TestApprovalHashIsOutsideRevisionAndEnvelope(t *testing.T) {
	a := Artifact{Kind: "skill", Name: "s", Source: "kb:kb-a", ContentHash: strings.Repeat("a", 64)}
	b := a
	b.ApprovalHash = "v1:" + strings.Repeat("b", 64)
	if ComputeRevision([]Artifact{a}) != ComputeRevision([]Artifact{b}) {
		t.Error("the revision must not depend on the approval hash")
	}
	id := func(x Artifact) artifactsig.Identity {
		return artifactsig.Identity{Source: x.Source, Kind: x.Kind, Name: x.Name, Version: x.Version, ContentHash: x.ContentHash}
	}
	ea, err := artifactsig.CanonicalEnvelope(id(a))
	if err != nil {
		t.Fatal(err)
	}
	eb, err := artifactsig.CanonicalEnvelope(id(b))
	if err != nil {
		t.Fatal(err)
	}
	if string(ea) != string(eb) {
		t.Error("the envelope bytes must be identical with and without approval_hash")
	}
	if _, ok := reflect.TypeOf(artifactsig.Identity{}).FieldByName("ApprovalHash"); ok {
		t.Error("the signed identity must not carry the approval hash")
	}
}

func TestOriginCarriesApprovalHash(t *testing.T) {
	a := Artifact{Kind: "skill", Name: "x", DerivedFrom: &DerivedFrom{Kind: "agent", Name: "x", ContentHash: "c", ApprovalHash: "v1:o"}, ApprovalHash: "v1:d"}
	o, ok := a.Origin()
	if !ok || o.ApprovalHash != "v1:o" || o.Kind != "agent" {
		t.Errorf("origin = %+v", o)
	}
}
