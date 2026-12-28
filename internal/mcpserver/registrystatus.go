package mcpserver

import "context"

// The `registry` block of kb_status: what the KB registry says of this KB, or,
// on the registry KB, how the registry is doing.

// RegistryInfo is what the server knows of one KB from the registry.
type RegistryInfo struct {
	// Registry marks the registry KB itself: Entries, Mounted, LastPass and Head
	// are read, the fields of an entry are not.
	Registry bool
	Entries  int
	Mounted  int
	LastPass string
	Head     string

	// The entry of the KB. Lifecycle is "" for an entry that is ignored or
	// invalid: only its findings are reported.
	Project, Owner, Parent, Visibility, Lifecycle string
	Grants                                        []string // "<role>:<access>"

	Findings []RegistryFinding
}

// RegistryFinding is one finding of the registry. Neither text holds a server
// path or a credential.
type RegistryFinding struct {
	Entry  string `json:"entry,omitempty"` // set on the registry KB only
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
	// Other is another KB or entry that Detail names, "" for none.
	Other string `json:"-"`
}

// SetRegistryInfo attaches the source of kb_status' `registry` block. It is
// asked at every call, by the server's KB name.
func (s *Server) SetRegistryInfo(info func(name string) (RegistryInfo, bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registryInfo = info
}

// isRegistryGuide reports whether kb_guide says how an entry is written: this
// KB is the registry and the caller reads it whole, as for its kb_status block.
func (s *Server) isRegistryGuide(ctx context.Context) bool {
	s.mu.Lock()
	source, name := s.registryInfo, s.kbName
	s.mu.Unlock()
	if source == nil {
		return false
	}
	info, ok := source(name)
	return ok && info.Registry && WholeVisible(ctx, s.kbRef, false)
}

// registryStatus is the `registry` block for this caller, nil when the KB has
// none. The registry KB's block is for a caller who reads it whole, as its
// entry pages are what it sums up. Neither block shows another KB's name to a
// caller who cannot read that KB.
func (s *Server) registryStatus(ctx context.Context) map[string]any {
	s.mu.Lock()
	source, name := s.registryInfo, s.kbName
	s.mu.Unlock()
	if source == nil {
		return nil
	}
	info, ok := source(name)
	if !ok {
		return nil
	}
	findings := []RegistryFinding{}
	if info.Registry {
		if !WholeVisible(ctx, s.kbRef, false) {
			return nil
		}
		for _, f := range info.Findings {
			// An isolated session names no KB outside its set, whoever it is.
			if isolatedOutside(ctx, f.Entry) || (f.Other != "" && isolatedOutside(ctx, f.Other)) {
				continue
			}
			if f.Other != "" && !kbRosterVisible(ctx, f.Other) {
				f.Detail = ""
			}
			findings = append(findings, f)
		}
		return map[string]any{
			"role": "registry", "entries": info.Entries, "mounted": info.Mounted,
			"findings": findings, "last_pass": info.LastPass, "head": info.Head,
		}
	}
	for _, f := range info.Findings {
		f.Entry = ""
		if f.Other != "" && !kbRosterVisible(ctx, f.Other) {
			f.Detail = ""
		}
		findings = append(findings, f)
	}
	out := map[string]any{"findings": findings}
	if info.Lifecycle != "" {
		parent := info.Parent
		if parent != "" && !kbRosterVisible(ctx, parent) {
			parent = ""
		}
		out["project"], out["owner"], out["parent"] = info.Project, info.Owner, parent
		out["visibility"], out["lifecycle"] = info.Visibility, info.Lifecycle
		out["grants"] = append([]string{}, info.Grants...)
	}
	return out
}
