package mcpbridge

import (
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

func TestReachParamMirrorsTheServer(t *testing.T) {
	if mcpserverReachParam != mcpserver.ReachParam {
		t.Fatalf("the bridge sends %q, the server reads %q", mcpserverReachParam, mcpserver.ReachParam)
	}
}

// AC-compact-reach-7: Query sends reach= after readonly=, never with
// access=read, and Reach leaves out the binding's own and lineage KBs and is
// empty when no non-reach KB remains.
func TestScopeReach(t *testing.T) {
	root := mkdir(t, t.TempDir())
	cfg := isolatedConfig(t, root, clientconfig.BindOptions{Subtree: true})
	s := Resolve(cfg, "claude", root)
	// kb-b is bound, kb-c is its lineage, kb-a is transversal, kb-d its subtree.
	if !reflect.DeepEqual(s.KBs, []string{"kb-a", "kb-b", "kb-c", "kb-d"}) {
		t.Fatalf("setup: scope = %+v", s)
	}
	if want := []string{"kb-a", "kb-d"}; !reflect.DeepEqual(s.Reach, want) {
		t.Fatalf("Reach = %v, want %v (the bound and lineage KBs are never reach)", s.Reach, want)
	}
	q := s.Query()
	if want := "kbs=kb-a,kb-b,kb-c,kb-d&readonly=kb-a,kb-d&reach=kb-a,kb-d"; q != want {
		t.Errorf("query = %q, want %q (reach= after readonly=)", q, want)
	}
	// Never with access=read.
	ro := s
	ro.ReadOnly = true
	if q := ro.Query(); strings.Contains(q, "reach=") {
		t.Errorf("an access=read scope sent %q", q)
	}
	// An All scope does not know its set: no reach.
	all := Scope{All: true, Transversal: []string{"kb-a"}, ReadOnlyKBs: []string{"kb-a"}}.withReach()
	if all.Reach != nil || strings.Contains(all.Query(), "reach=") {
		t.Errorf("an All scope carries reach: %+v", all)
	}
	// No KB of its own: only reach KBs left, so no line to anchor.
	only := Scope{KBs: []string{"kb-a", "kb-d"}, ReadOnlyKBs: []string{"kb-a", "kb-d"}, Transversal: []string{"kb-a"}, Subtree: []string{"kb-d"}}.withReach()
	if only.Reach != nil || strings.Contains(only.Query(), "reach=") {
		t.Errorf("a scope of reach KBs alone carries reach: %+v", only)
	}
	// A transversal KB the folder also binds by hand is not reach.
	bound := mkdir(t, t.TempDir())
	cfg2 := transversalConfig(t)
	bind(t, cfg2, bound, "kb-a", "kb-b")
	if s := Resolve(cfg2, "claude", bound); s.Reach != nil || strings.Contains(s.Query(), "reach=") {
		t.Errorf("a hand-bound transversal KB is reach: %+v", s)
	}
}
