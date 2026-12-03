package provisioning

import (
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func refusedSkill(name string) contract.Artifact {
	return contract.Artifact{Kind: "skill", Name: name, Source: "kb:one", Files: []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("x")}, {Path: "references/aux.md", Content: []byte("y")}}}
}

func TestSetAsideRefused(t *testing.T) {
	always := func(contract.Artifact) bool { return true }
	t.Run("a non-empty Removed stays drift", func(t *testing.T) {
		d := Diff{Added: []contract.Artifact{refusedSkill("bad")}, Removed: []ManagedFile{{Kind: "skill", Name: "old"}}}
		got := SetAsideRefused(d, true, always)
		if len(got.Refused) != 1 || len(got.Added) != 0 || len(got.Removed) != 1 || got.InSync {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("nothing else: in sync", func(t *testing.T) {
		got := SetAsideRefused(Diff{Updated: []contract.Artifact{refusedSkill("bad")}}, true, always)
		if len(got.Refused) != 1 || !got.InSync {
			t.Errorf("got %+v", got)
		}
		if SetAsideRefused(Diff{Added: []contract.Artifact{refusedSkill("bad")}}, false, always).InSync {
			t.Error("a differing revision is still drift")
		}
	})
	t.Run("an unapproved artifact stays pending", func(t *testing.T) {
		held := refusedSkill("held")
		d := Diff{Added: []contract.Artifact{held, refusedSkill("bad")}}
		got := SetAsideRefused(d, true, func(a contract.Artifact) bool { return a.Name != "held" })
		if len(got.Refused) != 1 || got.Refused[0].Name != "bad" || len(got.Added) != 1 || got.Added[0].Name != "held" || got.InSync {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("an invalid name is Apply's refusal, not the path's", func(t *testing.T) {
		got := SetAsideRefused(Diff{Added: []contract.Artifact{refusedSkill("a/b")}}, true, always)
		if len(got.Refused) != 0 || len(got.Added) != 1 {
			t.Errorf("got %+v", got)
		}
	})
}
