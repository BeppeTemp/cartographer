package provisioning

import (
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func claim(kind, name, source string) contract.Artifact {
	return contract.Artifact{Kind: kind, Name: name, Source: source, ContentHash: source + name}
}

func sources(arts []contract.Artifact) []string {
	var out []string
	for _, a := range arts {
		out = append(out, a.Source)
	}
	return out
}

// AC-kb-inheritance-10
func TestResolveInheritance(t *testing.T) {
	t.Parallel()
	// grand -> kb-b -> kb-a: the chain of the grandchild.
	line := Precedence{{Self: "grand", Parents: map[string][]string{"kb-b": {}, "kb-a": {"kb-b"}}}}

	kept, shadowed := ResolveInheritance([]contract.Artifact{
		claim("skill", "x", "kb:kb-a"), claim("skill", "x", "kb:kb-b"),
	}, line)
	if got := sources(kept); !reflect.DeepEqual(got, []string{"kb:kb-b"}) {
		t.Fatalf("child over parent: %v", got)
	}
	if len(shadowed) != 1 || shadowed[0] != (Shadowed{Kind: "skill", Name: "x", KB: "kb-a", By: "kb-b"}) {
		t.Fatalf("shadowed: %+v", shadowed)
	}
	if _, err := MergeArtifactsStrict(kept); err != nil {
		t.Fatalf("what is left must merge: %v", err)
	}

	kept, _ = ResolveInheritance([]contract.Artifact{
		claim("skill", "x", "kb:kb-a"), claim("skill", "x", "kb:kb-b"), claim("skill", "x", "kb:grand"),
	}, line)
	if got := sources(kept); !reflect.DeepEqual(got, []string{"kb:grand"}) {
		t.Fatalf("grandchild over both: %v", got)
	}

	// A diamond: top -> x, y; x and y are siblings and still collide.
	diamond := Precedence{{Self: "top", Parents: map[string][]string{"x": {}, "y": {}, "z": {"x", "y"}}}}
	kept, shadowed = ResolveInheritance([]contract.Artifact{
		claim("skill", "s", "kb:x"), claim("skill", "s", "kb:y"),
	}, diamond)
	if len(kept) != 2 || len(shadowed) != 0 {
		t.Fatalf("siblings must stay: %v %v", sources(kept), shadowed)
	}
	if _, err := MergeArtifactsStrict(kept); err == nil {
		t.Fatal("siblings must still be a CollisionError")
	}
	// z, above both, loses to either; with both claiming only z's loses.
	kept, _ = ResolveInheritance([]contract.Artifact{
		claim("skill", "s", "kb:x"), claim("skill", "s", "kb:y"), claim("skill", "s", "kb:z"),
	}, diamond)
	if got := sources(kept); !reflect.DeepEqual(got, []string{"kb:x", "kb:y"}) {
		t.Fatalf("an ancestor loses to each sibling: %v", got)
	}

	// Bundle and plugin artifacts are never dropped here, and no chain is D171.
	mixed := []contract.Artifact{claim("skill", "x", "bundle"), claim("skill", "x", "plugin:p"), claim("skill", "x", "kb:kb-a"), claim("skill", "x", "kb:kb-b")}
	kept, _ = ResolveInheritance(mixed, line)
	if got := sources(kept); !reflect.DeepEqual(got, []string{"bundle", "plugin:p", "kb:kb-b"}) {
		t.Fatalf("bundle and plugin rules: %v", got)
	}
	// Only skills are shadowed: what runs code is never replaced silently.
	for _, kind := range []string{"agent", "hook", "mcp"} {
		arts := []contract.Artifact{claim(kind, "x", "kb:kb-a"), claim(kind, "x", "kb:kb-b")}
		kept, shadowed := ResolveInheritance(arts, line)
		if len(kept) != 2 || len(shadowed) != 0 {
			t.Fatalf("%s must stay: %v %v", kind, sources(kept), shadowed)
		}
		if _, err := MergeArtifactsStrict(kept); err == nil {
			t.Fatalf("%s along a lineage must still be a CollisionError", kind)
		}
	}
	if kept, _ := ResolveInheritance(mixed, nil); len(kept) != 4 {
		t.Fatalf("no chain keeps everything: %d", len(kept))
	}
}

func TestNearestFirstSpendsTheBudgetNearestFirst(t *testing.T) {
	t.Parallel()
	// zz-near is the direct dependency, aa-far a dependency of it: the near one
	// comes first although it sorts last by name.
	prec := Precedence{{Self: "bound", Parents: map[string][]string{"zz-near": {}, "aa-far": {"zz-near"}}}}
	if got := NearestFirst([]string{"aa-far", "zz-near"}, prec); !reflect.DeepEqual(got, []string{"zz-near", "aa-far"}) {
		t.Fatalf("order %v", got)
	}
	var arts []contract.Artifact
	for _, kb := range []string{"zz-near", "aa-far"} {
		for n := 0; n < 30; n++ {
			arts = append(arts, contract.Artifact{Kind: "skill", Name: kb + "-" + string(rune('a'+n%26)) + string(rune('a'+n/26)), Source: "kb:" + kb})
		}
		files := []contract.ArtifactFile{{Path: "instructions.md", Content: []byte("route\n\nSkills: x.\n")}}
		arts = append(arts, contract.Artifact{Kind: "instructions", Name: kb, Source: "kb:" + kb, Files: files, ContentHash: contract.HashArtifactFiles(files)})
	}
	out := WithInheritedSkillNames(contract.Manifest{Artifacts: arts}, NearestFirst([]string{"aa-far", "zz-near"}, prec), 40)
	for _, a := range out.Artifacts {
		if a.Kind == "instructions" && a.Name == "zz-near" && !strings.Contains(string(a.Files[0].Content), "Skills: zz-near-") || a.Kind == "instructions" && a.Name == "zz-near" && strings.Contains(string(a.Files[0].Content), "more (kb_guide)") {
			t.Fatalf("the nearest KB keeps all its 30 names: %q", a.Files[0].Content)
		}
		if a.Kind == "instructions" && a.Name == "aa-far" && !strings.Contains(string(a.Files[0].Content), "+20 more (kb_guide)") {
			t.Fatalf("the far one runs out: %q", a.Files[0].Content)
		}
	}
}
