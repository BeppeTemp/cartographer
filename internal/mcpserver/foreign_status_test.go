package mcpserver

import (
	"encoding/json"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

func statusKeys(t *testing.T, k *kb.KB) map[string]json.RawMessage {
	t.Helper()
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	res, err := s.Tools()["kb_status"].Handler(authLocalContext(), json.RawMessage(`{}`))
	if err != nil || res.IsError {
		t.Fatalf("kb_status = %+v, %v", res, err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// AC-foreign-tree-8: the kb_status of a mounted code repository with real pages
// carries foreign_tree with scaffold_only false; an ordinary KB has no such key.
func TestKBStatusFlagsAForeignTree(t *testing.T) {
	t.Parallel()
	if _, ok := statusKeys(t, setupTestKB(t))["foreign_tree"]; ok {
		t.Error("an ordinary KB carries foreign_tree")
	}
	k := setupTestKB(t)
	k.SetForeignTree(kb.ForeignVerdict{Foreign: true, Manifests: []string{"go.mod"}}, true)
	raw, ok := statusKeys(t, k)["foreign_tree"]
	if !ok {
		t.Fatal("foreign_tree missing")
	}
	var ft struct {
		Manifests    []string `json:"manifests"`
		ScaffoldOnly *bool    `json:"scaffold_only"`
		Allowed      *bool    `json:"allowed"`
	}
	if err := json.Unmarshal(raw, &ft); err != nil {
		t.Fatal(err)
	}
	if len(ft.Manifests) != 1 || ft.Manifests[0] != "go.mod" || ft.ScaffoldOnly == nil || *ft.ScaffoldOnly || ft.Allowed == nil || !*ft.Allowed {
		t.Errorf("foreign_tree = %s", raw)
	}
}
