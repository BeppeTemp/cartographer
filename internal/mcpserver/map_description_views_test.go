package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// createMaps writes one Map per name through map_create; an empty description
// leaves the key out.
func createMaps(t *testing.T, s *Server, maps map[string]string) {
	t.Helper()
	for name, description := range maps {
		args, err := json.Marshal(map[string]string{"name": name, "title": name, "description": description})
		if err != nil {
			t.Fatal(err)
		}
		if res := callTool(t, s, "map_create", string(args)); res.IsError {
			t.Fatal(res.Content)
		}
	}
}

// handDescription adds a description to _map.md as a hand edit would, past the
// check of the tools.
func handDescription(t *testing.T, k *kb.KB, name, value string) {
	t.Helper()
	path := filepath.Join(k.DataRoot(), name, "_map.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(raw), "---\n", "---\ndescription: "+value+"\n", 1)
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
}

// overviewRows are the collections of GET /kbs/docs/overview for the principal
// of policy (nil: no restriction), by name.
func overviewRows(t *testing.T, k *kb.KB, policy *auth.Policy) map[string]uiCollectionRow {
	t.Helper()
	multi := NewMultiKBServer("test")
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.EnableWeb(nil)
	req := httptest.NewRequest(http.MethodGet, UIAPIPrefix+"/kbs/docs/overview", nil)
	ctx := authLocalContext()
	if policy != nil {
		ctx = restrictedContext(*policy)
	}
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	multi.Handler().ServeHTTP(rr, req)
	var body uiOverviewBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("overview %d: %v\n%s", rr.Code, err, rr.Body.String())
	}
	rows := map[string]uiCollectionRow{}
	for _, c := range body.Collections {
		rows[c.Name] = c
	}
	return rows
}

// AC-map-descriptions-8
func TestAtlasOverview_MapDescription(t *testing.T) {
	t.Parallel()
	_, s := mapDescriptionServer(t)
	createMaps(t, s, map[string]string{"notes": "Meeting notes", "misc": ""})
	text := guideText(t, callTool(t, s, "atlas_overview", `{}`))
	for _, want := range []string{"- **notes** (0 concepts): Meeting notes\n", "- **misc** (0 concepts)\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("atlas_overview lacks %q:\n%s", want, text)
		}
	}
}

// AC-map-descriptions-9
func TestMapDescription_HandWrittenLongValueIsCut(t *testing.T) {
	t.Parallel()
	s, k := guideServer(t, skillbundle.FS)
	createMaps(t, s, map[string]string{"notes": ""})
	long := strings.Repeat("é", 300)
	handDescription(t, k, "notes", long)
	cut := strings.Repeat("é", 140) + "…"

	for tool, want := range map[string]string{
		"atlas_overview": "- **notes** (0 concepts): " + cut + "\n",
		"kb_guide":       "- notes/: " + cut + "\n",
	} {
		if text := guideText(t, callTool(t, s, tool, `{}`)); !strings.Contains(text, want) {
			t.Errorf("%s lacks the cut line:\n%s", tool, text)
		}
	}
	if rows := overviewRows(t, k, nil); rows["notes"].Description != cut {
		t.Errorf("overview rows = %+v", rows)
	}
	if got := listedDescription(t, s, "notes"); got != long {
		t.Errorf("map_list must return the stored value whole, got %d bytes", len(got))
	}
	if res := callTool(t, s, "lint", `{}`); res.IsError || strings.Contains(res.Content[0].Text, "description") {
		t.Errorf("lint: %+v", res.Content)
	}
}

func TestMapDescriptionLine(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":                  "",
		"  One line  ":      "One line",
		"First\nSecond":     "First",
		"First\r\nSecond":   "First",
		"First\u2028Second": "First",
	} {
		meta, err := okf.ParseFrontmatter("kind: map\n")
		if err != nil {
			t.Fatal(err)
		}
		meta.Set("description", in)
		if got := mapDescriptionLine(meta); got != want {
			t.Errorf("mapDescriptionLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// AC-map-descriptions-10 (the managed block half is
// TestShared_MapDescriptionsStayOutOfTheBlock in internal/provisioning).
func TestKBGuide_MapDescriptionsNeverReachInitialize(t *testing.T) {
	t.Parallel()
	s, _ := guideServer(t, skillbundle.FS)
	createMaps(t, s, map[string]string{"notes": "", "misc": ""})
	before := s.connectionGuide(authLocalContext())
	for _, args := range []string{`{"map":"notes","description":"Meeting notes"}`, `{"map":"misc","description":"The rest"}`} {
		if res := callTool(t, s, "map_update", args); res.IsError {
			t.Fatal(res.Content)
		}
	}
	if after := s.connectionGuide(authLocalContext()); after != before || after == "" {
		t.Errorf("initialize changed with the descriptions:\n%s\n---\n%s", before, after)
	}
	createMaps(t, s, map[string]string{"plain": ""})
	text := guideText(t, callTool(t, s, "kb_guide", `{}`))
	want := " Maps: manutenzione/, misc/, notes/, plain/.\n\nWhat each Map is for:\n- misc/: The rest\n- notes/: Meeting notes\n\n"
	if !strings.Contains(text, want) {
		t.Errorf("kb_guide lacks %q:\n%s", want, text)
	}
}

// AC-map-descriptions-11
func TestMapDescription_HiddenMapShowsNothing(t *testing.T) {
	t.Parallel()
	s, k := guideServer(t, skillbundle.FS)
	createMaps(t, s, map[string]string{"notes": "Meeting notes", "private": "Salary reviews"})
	for _, write := range []bool{false, true} {
		policy := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: write, Maps: []string{"notes"}}}}
		for _, tool := range []string{"atlas_overview", "map_list", "kb_guide"} {
			res := s.callTool(restrictedContext(policy), tool, json.RawMessage(`{}`))
			text := guideText(t, res)
			if res.IsError || !strings.Contains(text, "Meeting notes") {
				t.Errorf("%s (write %v) lacks the visible description:\n%s", tool, write, text)
			}
			for _, leak := range []string{"private", "Salary reviews"} {
				if strings.Contains(text, leak) {
					t.Errorf("%s (write %v) shows %q:\n%s", tool, write, leak, text)
				}
			}
		}
		rows := overviewRows(t, k, &policy)
		if _, ok := rows["private"]; ok || rows["notes"].Description != "Meeting notes" {
			t.Errorf("overview rows (write %v): %+v", write, rows)
		}
	}
}

// GET /kbs/{kb}/maps passes map_list through, so it already carries the key.
func TestUIMaps_CarriesMapDescription(t *testing.T) {
	t.Parallel()
	k, s := mapDescriptionServer(t)
	createMaps(t, s, map[string]string{"notes": "Meeting notes"})
	multi := NewMultiKBServer("test")
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.EnableWeb(nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, UIAPIPrefix+"/kbs/docs/maps", nil)
	multi.Handler().ServeHTTP(rr, req.WithContext(authLocalContext()))
	if !strings.Contains(rr.Body.String(), "Meeting notes") {
		t.Errorf("maps %d: %s", rr.Code, rr.Body.String())
	}
}
