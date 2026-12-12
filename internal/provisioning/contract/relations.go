package contract

// Relation is one dependency a KB declares in its settings.yaml `depends_on`,
// as written: the mount name of the KB it needs and that KB's normalized git
// remote. It mirrors kb.Relation's JSON tags without importing the server's
// data plane into the client.
type Relation struct {
	Name   string `json:"name"`
	Remote string `json:"remote"`
}

// RelationUnresolved is a declared relation no mounted KB answers, with the
// stable reason a client prints: not_mounted, remote_mismatch, no_remote, self,
// cycle or too_deep.
type RelationUnresolved struct {
	Name   string `json:"name"`
	Remote string `json:"remote"`
	Reason string `json:"reason"`
}

// Relations is sync_pull's per-KB `relations` field. A server that supports it
// always sends it, with empty arrays (never null) when the KB declares none:
// an absent field can only mean an older server. Resolved and Closure carry the
// current mount name of each target; Declared and Unresolved carry the name as
// written. Like path_registry it is unsigned data outside `revision`.
type Relations struct {
	Declared   []Relation           `json:"declared"`
	Resolved   []string             `json:"resolved"`
	Closure    []string             `json:"closure"`
	Unresolved []RelationUnresolved `json:"unresolved"`
	// Partial names the members of Closure the caller reads only in part
	// (scoped to maps, journals or types): a leaf of the closure, which the
	// client neither binds nor pulls, since sync_pull of it answers
	// needs_whole_kb. Absent when there is none, and from an older server.
	Partial []string `json:"partial,omitempty"`
}

// Descendants is sync_pull's per-KB `descendants` field, answered only when the
// request asks for it (`descendants: true`): the KBs the pulled KB groups
// through `contains`, directly or not, that the caller reads. Names are
// current mount names, nearest first then by name; the array is empty (never
// null) when there is none, so "none" differs from an older server's absence.
// Truncated is true when the server's cap was reached. Like Relations it is
// unsigned data outside `revision`.
type Descendants struct {
	Names     []string `json:"names"`
	Truncated bool     `json:"truncated,omitempty"`
}
