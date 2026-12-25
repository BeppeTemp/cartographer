package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

func mapDescriptionServer(t *testing.T) (*kb.KB, *Server) {
	t.Helper()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	return k, s
}

func listedDescription(t *testing.T, s *Server, name string) string {
	t.Helper()
	res := callTool(t, s, "map_list", `{}`)
	var entries []struct{ Name, Description string }
	if err := json.Unmarshal([]byte(res.Content[0].Text), &entries); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name == name {
			return e.Description
		}
	}
	t.Fatalf("map %q not listed", name)
	return ""
}

// AC-map-descriptions-1
func TestMapCreate_MapDescription(t *testing.T) {
	t.Parallel()
	k, s := mapDescriptionServer(t)
	max := strings.Repeat("a", 140)
	res := callTool(t, s, "map_create", `{"name":"notes","title":"Notes","description":"`+max+`"}`)
	if res.IsError || !strings.Contains(res.Content[0].Text, `"description":"`+max+`"`) {
		t.Fatalf("map_create: %+v", res.Content)
	}
	raw, err := os.ReadFile(filepath.Join(k.DataRoot(), "notes", "_map.md"))
	if err != nil || !strings.Contains(string(raw), "description: "+max) {
		t.Fatalf("_map.md: %v\n%s", err, raw)
	}
	if got := listedDescription(t, s, "notes"); got != max {
		t.Fatalf("map_list description = %q", got)
	}

	res = callTool(t, s, "map_create", `{"name":"notes2","title":"Notes","description":"`+max+`a"}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, `map_create "notes2": description: at most 140 characters (got 141)`) {
		t.Fatalf("141: %+v", res.Content)
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "notes2")); !os.IsNotExist(err) {
		t.Fatalf("a refused create left a folder: %v", err)
	}
}

// AC-map-descriptions-2
func TestMapDescription_OneLine(t *testing.T) {
	t.Parallel()
	k, s := mapDescriptionServer(t)
	if res := callTool(t, s, "map_create", `{"name":"notes","title":"Notes","description":"Kept"}`); res.IsError {
		t.Fatal(res.Content)
	}
	path := filepath.Join(k.DataRoot(), "notes", "_map.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`a\nb`, `a\tb`, `a\u0007b`, `a\u2028b`} {
		for tool, args := range map[string]string{
			"map_create": `{"name":"other","title":"Other","description":"` + bad + `"}`,
			"map_update": `{"map":"notes","title":"Renamed","description":"` + bad + `"}`,
		} {
			if res := callTool(t, s, tool, args); !res.IsError || !strings.Contains(res.Content[0].Text, "one line") {
				t.Errorf("%s %s: %+v", tool, bad, res.Content)
			}
		}
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatalf("_map.md changed: %v\n%s", err, after)
	}
}

// AC-map-descriptions-3
func TestMapUpdate_MapDescription(t *testing.T) {
	t.Parallel()
	_, s := mapDescriptionServer(t)
	if res := callTool(t, s, "map_create", `{"name":"notes","title":"Notes"}`); res.IsError {
		t.Fatal(res.Content)
	}
	for _, step := range []struct{ args, want string }{
		{`{"map":"notes","description":"First"}`, "First"},
		{`{"map":"notes","title":"Notes 2"}`, "First"},
		{`{"map":"notes","description":"Second"}`, "Second"},
		{`{"map":"notes","description":""}`, ""},
		{`{"map":"notes","title":"Notes 3"}`, ""},
	} {
		res := callTool(t, s, "map_update", step.args)
		if res.IsError {
			t.Fatalf("%s: %+v", step.args, res.Content)
		}
		if got := listedDescription(t, s, "notes"); got != step.want {
			t.Fatalf("%s: description = %q, want %q", step.args, got, step.want)
		}
		if step.want != "" && !strings.Contains(res.Content[0].Text, `"description":"`+step.want+`"`) {
			t.Errorf("%s: not echoed: %s", step.args, res.Content[0].Text)
		}
	}
	res := callTool(t, s, "map_update", `{"map":"notes","description":"`+strings.Repeat("a", 141)+`"}`)
	if !res.IsError || res.Content[0].Text != `map_update "notes": description: at most 140 characters (got 141)` {
		t.Fatalf("141: %+v", res.Content)
	}
}

// The existing authorizer decides who writes it, with no rule of its own:
// map_update changes a Map's contract, so a maps: rule is refused on every Map.
func TestMapUpdate_DescriptionMapScopedWriter(t *testing.T) {
	t.Parallel()
	k, s := mapDescriptionServer(t)
	k.AuthName = "docs"
	if res := callTool(t, s, "map_create", `{"name":"notes","title":"T"}`); res.IsError {
		t.Fatal(res.Content)
	}
	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"notes"}}}})
	res := s.callTool(ctx, "map_update", json.RawMessage(`{"map":"notes","description":"Mine"}`))
	if !res.IsError || !strings.Contains(res.Content[0].Text, "needs_whole_kb") {
		t.Fatalf("map-scoped token: %+v", res.Content)
	}
	if c, err := k.ReadMapContract("notes"); err != nil || c.Description != "" {
		t.Fatalf("notes = %q, %v", c.Description, err)
	}
}

// AC-map-descriptions-4
func TestMapWithoutDescriptionRaisesNothing(t *testing.T) {
	t.Parallel()
	_, s := mapDescriptionServer(t)
	if res := callTool(t, s, "map_create", `{"name":"notes","title":"Notes"}`); res.IsError {
		t.Fatal(res.Content)
	}
	for _, tool := range []string{"lint", "kb_review"} {
		res := callTool(t, s, tool, `{}`)
		if res.IsError || strings.Contains(res.Content[0].Text, "description") {
			t.Errorf("%s: %+v", tool, res.Content)
		}
	}
}
