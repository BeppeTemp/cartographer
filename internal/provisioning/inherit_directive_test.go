package provisioning

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func instrArt(kb, text string) contract.Artifact {
	files := []contract.ArtifactFile{{Path: "instructions.md", Content: []byte(text)}}
	return contract.Artifact{Kind: "instructions", Name: kb, Source: "kb:" + kb, Files: files, ContentHash: contract.HashArtifactFiles(files)}
}

func dir(key, value string) string {
	return "<!-- cartographer:directive:" + key + ":" + value + " -->"
}

var childOfParent = Precedence{{Self: "kb-child", Parents: map[string][]string{"kb-parent": {}}}}

// AC-kb-inheritance-13
func TestDirectivePrecedence(t *testing.T) {
	t.Parallel()
	parent := instrArt("kb-parent", "Parent rules\n"+dir("lang", "it")+"\n"+dir("tone", "dry")+"\nend")
	child := instrArt("kb-child", "Child rules\n"+dir("lang", "en")+"\nend")

	// Without lineage the old error stands.
	if _, err := MergeArtifactsStrict([]contract.Artifact{parent, child}); err == nil {
		t.Fatal("unrelated KBs must still collide")
	}
	m, err := MergeArtifactsPrecedence([]contract.Artifact{parent, child}, childOfParent)
	if err != nil {
		t.Fatalf("the descendant must win: %v", err)
	}
	if len(m.DirectiveDrops) != 1 || m.DirectiveDrops[0] != (contract.DirectiveDrop{Key: "lang", Source: "kb:kb-parent", By: "kb:kb-child"}) {
		t.Fatalf("drops: %+v", m.DirectiveDrops)
	}
	out := WithoutDirectiveLines(m, m.DirectiveDrops)
	for _, a := range out.Artifacts {
		text := string(a.Files[0].Content)
		if a.Name == "kb-parent" {
			if strings.Contains(text, "directive:lang") || !strings.Contains(text, "directive:tone:dry") || !strings.Contains(text, "Parent rules") {
				t.Fatalf("parent after drop: %q", text)
			}
			if a.ContentHash != contract.HashArtifactFiles(a.Files) {
				t.Fatal("hash must follow the content")
			}
		}
		if a.Name == "kb-child" && !strings.Contains(string(a.Files[0].Content), "directive:lang:en") {
			t.Fatal("the winner keeps its line")
		}
	}
}

// AC-kb-inheritance-14
func TestLockedDirective(t *testing.T) {
	t.Parallel()
	parent := instrArt("kb-parent", contract.RulesLockedComment+"\nrules\n"+dir("lang", "it"))
	child := instrArt("kb-child", "rules\n"+dir("lang", "en"))
	_, err := MergeArtifactsPrecedence([]contract.Artifact{parent, child}, childOfParent)
	ce, ok := err.(*CollisionError)
	if !ok || len(ce.Locked) != 1 {
		t.Fatalf("want a locked violation, got %v", err)
	}
	for _, want := range []string{"kb-parent", "kb-child", "lang"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error must name %q: %v", want, err)
		}
	}
	// The same value is no violation, nor a key the descendant does not declare.
	child = instrArt("kb-child", "rules\n"+dir("lang", "it"))
	if _, err := MergeArtifactsPrecedence([]contract.Artifact{parent, child}, childOfParent); err != nil {
		t.Fatalf("agreeing values: %v", err)
	}
}

func TestOrderSectionsLockedFirst(t *testing.T) {
	t.Parallel()
	secs := []InstructionsSection{
		{Name: "kb-a", Text: "plain"},
		{Name: "kb-child", Text: "plain"},
		{Name: "kb-grand", Text: contract.RulesLockedComment + "\nrules"},
	}
	got := OrderSections(secs, map[string][]string{"kb-child": {"kb-grand"}})
	if got[0].Name != "kb-grand" || got[1].Name != "kb-a" || got[2].Name != "kb-child" {
		t.Fatalf("a locked region goes ahead of an unrelated bound KB: %v", got)
	}
}

func TestDirectiveDropsPerWinner(t *testing.T) {
	t.Parallel()
	prec := Precedence{{Self: "s", Parents: map[string][]string{"w1": {}, "w2": {}, "l": {"w1", "w2"}}}}
	arts := []contract.Artifact{
		instrArt("w1", dir("lang", "en")), instrArt("w2", dir("lang", "en")), instrArt("l", dir("lang", "it")),
	}
	m, err := MergeArtifactsPrecedence(arts, prec)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.DirectiveDrops) != 2 {
		t.Fatalf("one drop per loser and winner: %+v", m.DirectiveDrops)
	}
}
