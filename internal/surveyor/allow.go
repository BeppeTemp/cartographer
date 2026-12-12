package surveyor

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
)

// denyTools are the tools the model never sees and never calls, whatever
// allowlist the caller passes (D1257): the destructive and secret-touching tools no
// planned task kind needs. Beyond the D1257 names it carries the ones that would
// let an injected prompt widen its own reach, leak secrets, delete assets or
// maps, apply syncs, snapshot or re-run ingest setup. It does NOT cover every
// risky tool: kb_repair (doctor, #1261) and conflict_resolve (synthesis, #1263)
// stay allowable, and a per-task allowlist narrows the rest. Matching is by
// exact name, plus the artifact_ prefix.
//
// "sync_apply" stays although the server no longer registers it: a Surveyor
// newer than its server must still never offer it, and a Surveyor older than
// the removal talks to servers that have it. The list is a "never" list, not a
// registry of what exists.
var denyTools = []string{
	"concept_delete", "repair_revert", "concept_transfer",
	"secret_resolve", "secret_set", "secret_list", "skill_install", "git_conflict_resolve",
	"asset_delete", "map_delete", "sync_apply", "snapshot", "ingest_setup",
}

const denyPrefix = "artifact_"

// readTools are the default allowlist's read-only tools; a made call to
// anything else counts as a write in the Outcome.
var readTools = []string{
	"atlas_overview", "search", "concept_read", "concept_list", "concept_history",
	"changes_since", "graph_context", "graph_neighbors", "graph_path", "link_suggest",
	"work_list", "kb_guide", "kb_status", "index_get", "map_list", "source_list",
	"template_list", "asset_list", "asset_read", "log_tail", "lint", "gate_check",
	"contradiction_report",
}

// writeTools are the default allowlist's content-writing tools.
var writeTools = []string{
	"concept_write", "concept_patch", "concept_new", "concept_batch", "concept_move",
	"concept_archive", "concept_merge", "index_patch", "map_create", "map_update",
	"source_register", "log_append", "asset_write", "supersede",
}

// Denied reports whether name is in the hard deny set.
func Denied(name string) bool {
	if strings.HasPrefix(name, denyPrefix) {
		return true
	}
	for _, d := range denyTools {
		if d == name {
			return true
		}
	}
	return false
}

// promptOnlyTools are what a prompt task may list beyond the default allowlist: the
// doctor's queue and repair, kept out of it so a task that lists nothing does not
// get them.
var promptOnlyTools = []string{"kb_review", "kb_repair"}

// DefaultTools returns the default allowlist (read tools and content writes).
func DefaultTools() []string { return append(append([]string{}, readTools...), writeTools...) }

// DenyTools returns the exact names of the deny set (the artifact_ prefix is
// applied on top).
func DenyTools() []string { return append([]string{}, denyTools...) }

// Allowlist decides which tools the model can see or call; this file is the
// only place that does. A tool not named is not offered, so a tool the server
// adds later stays invisible to surveyors until someone lists it.
type Allowlist struct{ names map[string]bool }

// NewAllowlist starts from names (the default list when none) and always
// subtracts the deny set.
func NewAllowlist(names ...string) *Allowlist {
	if len(names) == 0 {
		names = DefaultTools()
	}
	a := &Allowlist{names: map[string]bool{}}
	for _, n := range names {
		if !Denied(n) {
			a.names[n] = true
		}
	}
	return a
}

// Permits reports whether name may ever be offered or called.
func (a *Allowlist) Permits(name string) bool { return a.names[name] && !Denied(name) }

// Filter is the intersection of what the server lists and what is allowed,
// sorted by name. An allowed tool the server does not list (the token cannot
// see it) is simply absent.
func (a *Allowlist) Filter(listed []client.ToolInfo) []ToolSpec {
	var out []ToolSpec
	for _, t := range listed {
		if a.Permits(t.Name) {
			out = append(out, ToolSpec{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func isRead(name string) bool {
	return slices.Contains(readTools, name) || name == "kb_review"
}

// batchOpTool maps an operation of concept_batch to the tool it stands for, so a
// denied tool cannot be reached through the batch (D1257): op "delete" is
// concept_delete.
var batchOpTool = map[string]string{"delete": "concept_delete"}

// RefusesArgs reports a call that Permits lets through by name but whose
// arguments reach a denied tool: a concept_batch carrying a delete operation.
// Every task kind goes through it (Agent.execute).
func (a *Allowlist) RefusesArgs(name string, args []byte) bool {
	if name != "concept_batch" {
		return false
	}
	var p struct {
		Operations []struct {
			Op string `json:"op"`
		} `json:"operations"`
	}
	if json.Unmarshal(args, &p) != nil {
		return false
	}
	for _, o := range p.Operations {
		if t, ok := batchOpTool[o.Op]; ok && (Denied(t) || !a.names[t]) {
			return true
		}
	}
	return false
}
