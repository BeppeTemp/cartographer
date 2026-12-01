package kb

import (
	"fmt"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// GateResult holds the result of a commit gate check.
type GateResult struct {
	Pass     bool
	Blockers []GateBlocker
	// Warnings are the open non-gap contradictions without a resolution_status
	// the gate would block on if the status were "open": they never fail it.
	Warnings []GateWarning
}

// GateWarning names a Contradiction the gate counts as open but does not block
// on, because its resolution_status is missing or empty.
type GateWarning struct {
	ConceptPath string
	Message     string
}

// GateBlocker describes a single blocking contradiction.
type GateBlocker struct {
	ConceptPath string   // path of the Contradiction concept
	Involves    []string // concept IDs it involves
	Kind        string   // contradiction_kind value
	Reason      string   // reason field
}

// GapKinds are the reserved contradiction_kind values that record something the
// KB does not know rather than two claims that disagree (D273). A gap is a
// Contradiction concept for lifecycle and tooling, but it never blocks a write.
var GapKinds = map[string]bool{"missing_context": true, "open_question": true}

// ResolutionStatuses is the vocabulary of a Contradiction's resolution_status
// (#2187): open, or one of the two closed outcomes. A missing or empty
// value is open (IsOpenResolution), as is "open"; any other value closes the
// page, so a value outside this list closes it silently and is flagged by lint
// (contradiction_status).
var ResolutionStatuses = []string{"open", "resolved", "wontfix"}

// IsResolutionStatus reports whether s is in ResolutionStatuses.
func IsResolutionStatus(s string) bool {
	for _, v := range ResolutionStatuses {
		if s == v {
			return true
		}
	}
	return false
}

// IsOpenResolution is the one rule for "this Contradiction is open", shared by
// the gate, kb_status, work_list and contradiction_report: present says whether
// the key exists, v is its value. Missing, empty and bare (nil) are open, as is the exact
// string "open"; any other value (a non-string included) closes the page.
func IsOpenResolution(v any, present bool) bool {
	if !present || v == nil { // a bare "resolution_status:" key parses as nil
		return true
	}
	s, ok := v.(string)
	return ok && (s == "" || s == "open")
}

// IsGapKind reports whether kind is one of the reserved gap kinds.
func IsGapKind(kind string) bool { return GapKinds[kind] }

// contradictionFiles lists, in the directory walk's order, the files the gate
// must read: every .md file except the concepts the cached graph (D241) types
// as something other than a Contradiction. A file the graph does not hold (the
// reserved root and map index.md, _map.md, _archive.md) is still read, as the
// full walk read it; a concept is read only when the graph says Contradiction.
// When the graph cannot be validated it is every .md file, and the loop in
// CommitGate filters by type itself.
func (kb *KB) contradictionFiles() ([]string, error) {
	files, err := kb.listMDFiles(".")
	if err != nil {
		return nil, err
	}
	view, err := kb.graphView()
	if err != nil {
		return files, nil
	}
	typed := make(map[string]bool, len(view.entries)) // rel -> is a Contradiction
	for _, e := range view.entries {
		typed[e.rel] = e.facets.Parsed && IsContradictionType(e.facets.Type)
	}
	out := files[:0]
	for _, rel := range files {
		if isC, inGraph := typed[rel]; inGraph && !isC {
			continue
		}
		out = append(out, rel)
	}
	return out, nil
}

// CommitGate checks for open contradictions involving any of the given concept IDs.
// It walks all .md files, finds those with type=Contradiction and resolution_status=open,
// and checks if their "involves" list intersects with changedIDs. A Contradiction with a
// missing or empty resolution_status is open too, but only warns (Warnings).
// Returns Pass=true if no blocking contradictions found.
func (kb *KB) CommitGate(changedIDs []okf.ConceptID) (*GateResult, error) {
	return kb.commitGate(changedIDs, false, "")
}

// CommitGateKB is CommitGate over the whole KB (#2185): every open, non-gap
// contradiction blocks, whatever it involves, so the whole-KB gate applies the
// rule the changed_ids one does. A non-empty scope keeps the contradictions
// whose own path is under that prefix.
func (kb *KB) CommitGateKB(scope string) (*GateResult, error) {
	return kb.commitGate(nil, true, scope)
}

func (kb *KB) commitGate(changedIDs []okf.ConceptID, whole bool, scope string) (*GateResult, error) {
	changedSet := make(map[string]bool, len(changedIDs))
	for _, id := range changedIDs {
		changedSet[string(id)] = true
	}

	files, err := kb.contradictionFiles()
	if err != nil {
		return nil, fmt.Errorf("CommitGate: list files: %w", err)
	}

	result := &GateResult{Pass: true}

	for _, rel := range files {
		if whole && scope != "" && !strings.HasPrefix(rel, strings.TrimSuffix(scope, "/")) {
			continue
		}
		content, err := kb.ReadRaw(rel)
		if err != nil {
			continue
		}
		fmRaw, _, hasFM := okf.SplitFrontmatter(content)
		if !hasFM {
			continue
		}
		parsed, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			continue
		}

		if !IsContradictionType(parsed.Type()) {
			continue
		}

		statusVal, present := parsed.Get("resolution_status")
		if !IsOpenResolution(statusVal, present) {
			continue
		}
		// An unset status is open for every reader but the gate, which warns
		// instead of blocking so that a patch release fails no existing KB.
		statusStr, _ := statusVal.(string)
		unset := statusStr != "open"

		// A gap (D273) never blocks: writing is how it gets answered.
		if kVal, ok := parsed.Get("contradiction_kind"); ok {
			if s, ok := kVal.(string); ok && IsGapKind(s) {
				continue
			}
		}

		// Collect the involves list.
		invVal, ok := parsed.Get("involves")
		if !ok && !whole {
			continue
		}
		var involvesIDs []string
		switch v := invVal.(type) {
		case []string:
			involvesIDs = v
		case string:
			if v != "" {
				involvesIDs = []string{v}
			}
		default:
			if !whole {
				continue
			}
		}

		// Check intersection with changedIDs.
		intersects := whole
		for _, inv := range involvesIDs {
			if changedSet[inv] {
				intersects = true
				break
			}
		}
		if !intersects {
			continue
		}

		kind := ""
		if kVal, ok := parsed.Get("contradiction_kind"); ok {
			if s, ok := kVal.(string); ok {
				kind = s
			}
		}
		reason := ""
		if rVal, ok := parsed.Get("reason"); ok {
			if s, ok := rVal.(string); ok {
				reason = s
			}
		}

		if unset {
			result.Warnings = append(result.Warnings, GateWarning{
				ConceptPath: rel,
				Message: fmt.Sprintf("%s is a Contradiction without resolution_status: it counts as open but does not block; "+
					"set resolution_status to open, resolved or wontfix with concept_patch", rel),
			})
			continue
		}
		result.Pass = false
		result.Blockers = append(result.Blockers, GateBlocker{
			ConceptPath: rel,
			Involves:    involvesIDs,
			Kind:        kind,
			Reason:      reason,
		})
	}

	return result, nil
}
