package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCheckPresetCreate(t *testing.T) {
	t.Parallel()
	ok := PresetCreate{Title: "Runbooks", Kind: "map", Templates: []string{"runbook"}, DefaultTemplate: "runbook"}
	if err := CheckPresetCreate(ok, []string{"runbook"}); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*PresetCreate){
		"no title":         func(c *PresetCreate) { c.Title = " " },
		"bad kind":         func(c *PresetCreate) { c.Kind = "folder" },
		"empty field name": func(c *PresetCreate) { c.RequiredFields = map[string][]string{"*": {""}} },
		"missing template": func(c *PresetCreate) { c.Templates = []string{"other"}; c.DefaultTemplate = "" },
		"default outside":  func(c *PresetCreate) { c.DefaultTemplate = "other" },
	} {
		c := ok
		mut(&c)
		if err := CheckPresetCreate(c, []string{"runbook"}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if ValidateTemplate([]byte(testTemplate)) != nil || ValidateTemplate([]byte("---\ntype: Note\nx-template.nope: [a]\n---\n# H\n")) == nil {
		t.Error("ValidateTemplate must be artifact_write's judgement")
	}
}

// AC-map-descriptions-5
func TestPresetMapDescription(t *testing.T) {
	t.Parallel()
	c := PresetCreate{Title: "Runbooks", Kind: "map", MapDescription: strings.Repeat("a", 140)}
	if err := CheckPresetCreate(c, nil); err != nil {
		t.Fatal(err)
	}
	c.MapDescription += "a"
	if err := CheckPresetCreate(c, nil); err == nil || !strings.Contains(err.Error(), "map_description: at most 140 characters (got 141)") {
		t.Errorf("141 characters: %v", err)
	}
	if (PresetCreate{MapDescription: "x"}).IsZero() {
		t.Error("a contract with only map_description is not zero")
	}
	create := json.RawMessage(`{"title":"Runbooks","kind":"map","map_description":"How to operate"}`)
	got := presetListResult(t, Deps{Presets: []PresetEntry{{ID: "team/a", PluginVersion: "1.0.0", Kind: "map", Create: create, Templates: []PresetTemplate{}}}})
	if len(got) != 1 || !strings.Contains(string(got[0].Create), `"map_description":"How to operate"`) {
		t.Fatalf("preset_list: %+v", got)
	}
}

// AC-plugdash-1
func TestCheckPreset(t *testing.T) {
	t.Parallel()
	full := PresetCreate{Title: "Runbooks", Kind: "map", Templates: []string{"runbook"}, DefaultTemplate: "runbook"}
	for _, tc := range []struct {
		name       string
		c          PresetCreate
		slugs      []string
		dashboards int
		want       string // substring of the error, "" for accepted
	}{
		{"nothing", PresetCreate{}, nil, 0, "needs a map contract, dashboards or both"},
		{"dashboards only", PresetCreate{}, nil, 1, ""},
		{"template without contract", PresetCreate{}, []string{"runbook"}, 1, "templates need a map contract"},
		{"title without kind", PresetCreate{Title: "Runbooks"}, nil, 1, `kind must be "map" or "journal"`},
		{"full contract with dashboards", full, []string{"runbook"}, 2, ""},
	} {
		err := CheckPreset(tc.c, tc.slugs, tc.dashboards)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}
