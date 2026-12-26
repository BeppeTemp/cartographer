package mcpserver

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// AC-kb-registry-37, AC-kb-registry-38
func TestKBStatusRegistryBlock(t *testing.T) {
	k := setupTestKB(t)
	k.AuthName = "kb-p1"
	entry := RegistryInfo{
		Project: "proj-1", Owner: "user", Parent: "kb-p2", Visibility: "internal", Lifecycle: "active",
		Grants:   []string{"app:rw"},
		Findings: []RegistryFinding{{Entry: "kb-p1", Code: "unknown_parent", Detail: `no entry "kb-p2"`, Other: "kb-p2"}},
	}
	reg := RegistryInfo{
		Registry: true, Entries: 2, Mounted: 1, LastPass: "2026-01-01T00:00:00Z", Head: "abc",
		Findings: []RegistryFinding{{Entry: "kb-p2", Code: "not_registry_kb", Detail: `differs from "kb-p3"`, Other: "kb-p3"}},
	}
	status := func(t *testing.T, ctx context.Context, name string) (map[string]any, bool) {
		t.Helper()
		s := New("test")
		RegisterKBTools(s, k, Deps{})
		s.SetKBName(name)
		s.SetRegistryInfo(func(n string) (RegistryInfo, bool) {
			switch n {
			case "kb-p1":
				return entry, true
			case "kb-a":
				return reg, true
			}
			return RegistryInfo{}, false
		})
		res, err := s.Tools()["kb_status"].Handler(ctx, json.RawMessage(`{}`))
		if err != nil || res.IsError {
			t.Fatalf("kb_status: %v %+v", err, res)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
			t.Fatal(err)
		}
		block, ok := out["registry"].(map[string]any)
		return block, ok
	}
	as := func(p auth.Principal) context.Context { return auth.ContextWithPrincipal(context.Background(), p) }
	admin := as(auth.Principal{ID: "adm", Policy: auth.Policy{Admin: true}})
	// Reads kb-p1 (the test KB) and nothing else.
	reader := as(auth.Principal{ID: "u", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-p1"}}}})

	got, _ := status(t, admin, "kb-p1")
	want := map[string]any{
		"project": "proj-1", "owner": "user", "parent": "kb-p2", "visibility": "internal", "lifecycle": "active",
		"grants":   []any{"app:rw"},
		"findings": []any{map[string]any{"code": "unknown_parent", "detail": `no entry "kb-p2"`}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("admin: %v", got)
	}
	got, _ = status(t, reader, "kb-p1")
	want["parent"] = ""
	want["findings"] = []any{map[string]any{"code": "unknown_parent"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reader of one KB: %v", got)
	}
	if block, ok := status(t, admin, "kb-x"); ok {
		t.Errorf("a KB with no entry has %v", block)
	}
	if got, _ := status(t, admin, "kb-a"); got["role"] != "registry" || got["entries"] != 2.0 || len(got["findings"].([]any)) != 1 {
		t.Errorf("registry KB: %v", got)
	}
	// The KB is now the registry: a caller with a partial grant gets no block.
	k.AuthName = "kb-a"
	whole := as(auth.Principal{ID: "w", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-a"}}}})
	got, _ = status(t, whole, "kb-a")
	if want := []any{map[string]any{"entry": "kb-p2", "code": "not_registry_kb"}}; !reflect.DeepEqual(got["findings"], want) {
		t.Errorf("reader of the registry KB only: %v", got["findings"])
	}
	partial := as(auth.Principal{ID: "p", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Maps: []string{"m"}}}}})
	if block, ok := status(t, partial, "kb-a"); ok {
		t.Errorf("partial reader of the registry KB: %v", block)
	}
}
