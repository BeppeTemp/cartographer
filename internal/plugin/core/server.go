package core

import "encoding/json"

// The server side of a plugin is data only: a role template and a preset. The
// loaders live in internal/pluginserver, which may reach the data plane to
// validate what they read; this package keeps the client import firewall.

// Role is the contribution of roles/<name>.yaml: allow rules with no KB, which
// the operator maps onto KBs of the deployment (auth.roles[].from, kbs).
type Role struct {
	Description string
	Rules       []RoleRule
}

// RoleRule is one allow rule of a role template; the fields are those of
// config.RuleSpec minus KB (a plugin does not know the deployment's KB names).
type RoleRule struct {
	Access             string
	Maps, Journals     []string
	Types              []string
	Artifacts, Secrets string
	// Declared records the selector keys the file wrote ("maps", "journals",
	// "types"), so a key present but empty is judged as the operator's is.
	Declared map[string]bool
}

// Preset is the contribution of presets/<name>/: the arguments of map_create
// (minus name) and the templates its contract names, handed to an authorised
// writer by preset_list. It carries no KB data.
type Preset struct {
	Description string
	Kind        string          // empty for a dashboard-only preset
	Create      json.RawMessage // the map_create arguments, minus name; nil for a dashboard-only preset
	Templates   []PresetTemplate
	Dashboards  []PresetDashboard
}

// PresetDashboard is a dashboard of a preset: its name and its validated file.
type PresetDashboard struct {
	Name    string
	Content []byte
}

// PresetTemplate is a template of a preset: a plugin-local slug and its file.
type PresetTemplate struct {
	Slug    string
	Content []byte
}

// PersonalDataPattern is the contribution of personal_data/<name>.yaml: one
// extra kind of personal data the personal_data lint check looks for. Pattern
// is an RE2 expression already judged by the loader (compiled, at most 300
// characters, never empty-matching, no named group); it is data, not code.
type PersonalDataPattern struct {
	Kind        string
	Description string
	Pattern     string
	IgnoreCase  bool
}
