package provisioning

import (
	"reflect"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
)

// AC-kb-inheritance-28
func TestMergeKeepsInheritedOrder(t *testing.T) {
	t.Parallel()
	anc := map[string][]string{"kb-child": {"kb-parent"}}
	sentence := "shared " + inheritedRegionSentence
	mk := func(p configurator.Provider, names ...string) InstructionsParts {
		var secs []InstructionsSection
		for _, n := range names {
			secs = append(secs, InstructionsSection{Name: n, Text: n})
		}
		return InstructionsParts{Provider: p, Sections: OrderSections(secs, anc), Shared: sentence, Ancestors: anc}
	}
	// Each sharer has the lineage; a sharer that lists the child first does not
	// decide the order, and neither does the order the sharers are given in.
	a := mk("codex", "kb-child", "kb-parent")
	b := mk("opencode", "kb-other", "kb-child", "kb-parent")
	one := MergeInstructionsParts([]InstructionsParts{a, b})
	two := MergeInstructionsParts([]InstructionsParts{b, a})
	if !reflect.DeepEqual(one, two) {
		t.Fatalf("the order of the sharers decided:\n%+v\n%+v", one, two)
	}
	var names []string
	for _, s := range one.Sections {
		names = append(names, s.Name)
	}
	if !reflect.DeepEqual(names, []string{"kb-parent", "kb-child", "kb-other"}) {
		t.Fatalf("order %v", names)
	}
	if one.Shared != sentence {
		t.Fatalf("the shared section is kept once: %q", one.Shared)
	}
}

func TestMergeUnionsAncestors(t *testing.T) {
	t.Parallel()
	a := InstructionsParts{Provider: "codex", Ancestors: map[string][]string{"kb-c": {"kb-x"}}}
	b := InstructionsParts{Provider: "opencode", Ancestors: map[string][]string{"kb-c": {"kb-y"}}}
	if got := MergeInstructionsParts([]InstructionsParts{a, b}).Ancestors["kb-c"]; !reflect.DeepEqual(got, []string{"kb-x", "kb-y"}) {
		t.Fatalf("ancestors: %v", got)
	}
}
