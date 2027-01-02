package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/sops"
)

// toolReindex reconciles the derived search indexes with out-of-band KB
// changes, or rebuilds them from scratch with full=true (D136: the former
// index_rebuild tool). It is deliberately a write-scoped administrative
// action: although it never changes KB content, it writes the server-owned
// SQLite database — a read-only client has no business rewriting it.
func toolReindex(k *kb.KB, rec *searchReconciler, deps Deps) Tool {
	return Tool{
		Name: "reindex",
		Description: "Reconciles the derived search index with KB files changed outside MCP, including imports, manual edits, and git pulls. Returns indexed, updated, and removed counts. " +
			"Search already reconciles before every query, so this is an explicit check. Set full=true to rebuild the whole index from every concept instead.",
		InputSchema: json.RawMessage(`{
	"type": "object",
	"properties": {
		"full": {
			"type": "boolean",
			"description": "Rebuild the whole index from every concept instead of reconciling only what changed (default false)"
		}
	}
}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Full bool `json:"full"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}

			if params.Full {
				indexed, sqlUpserted, err := rec.rebuild()
				if err != nil {
					return errorResult("reindex: " + err.Error()), nil
				}
				result := map[string]interface{}{
					"status":           "rebuilt",
					"concepts_indexed": indexed,
				}
				if deps.SQLIndex != nil {
					result["sql_upserted"] = sqlUpserted
				}
				return jsonResult(result), nil
			}

			// Incremental: the same reconciliation every search runs (D245),
			// with or without SQLite.
			stats, err := rec.reconcile()
			if err != nil {
				return errorResult("reindex: " + err.Error()), nil
			}
			out, _ := json.Marshal(map[string]int{
				"indexed": stats.Indexed,
				"updated": stats.Updated,
				"removed": stats.Removed,
			})
			return textResult(string(out)), nil
		},
	}
}

// --- validate ---

func toolValidate(k *kb.KB) Tool {
	return Tool{
		Name:        "validate",
		ReadOnly:    true,
		Description: "Validates frontmatter, reserved files and strict ontology; returns the errors.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"scope": {
					"type": "string"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Scope string `json:"scope"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}

			errs, err := k.Validate(params.Scope)
			if errors.Is(err, kb.ErrUnknownScope) {
				return errorResult(err.Error()), nil
			}
			if err != nil {
				return errorResult(fmt.Sprintf("validate: %v", err)), nil
			}

			if len(errs) == 0 {
				return textResult("Validation OK: no errors found."), nil
			}

			// Validation errors are application results: use textResult, not errorResult.
			var sb strings.Builder
			for _, e := range errs {
				sb.WriteString(e.Path + ": " + e.Message + "\n")
			}
			return textResult(strings.TrimRight(sb.String(), "\n")), nil
		},
	}
}

// --- lint ---

// lintMaxPage caps the findings of one lint page (D324). It is a judgment about
// the caller's context window (~150 bytes a finding), not a protocol limit.
const lintMaxPage = 200

// lintRunFn is lint.Run for the whole-KB tools; a test swaps it to feed them a
// finding no check produces yet (a cross-KB one).
var lintRunFn = lint.Run

func toolLint(k *kb.KB) Tool {
	return Tool{
		Name:        "lint",
		ReadOnly:    true,
		Description: "Deterministic checks; every finding is a problem to fix. check, limit (max 200), offset filter and page; digest folds: compact groups findings by path ({path, checks:{check:n}}); paths lists the distinct paths of one check, the shortest answer on a large KB. Counts ignore them.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"scope": {
					"type": "string"
				},
				"scope_neighbors": {
					"type": "boolean",
					"description": "Also lint 1-hop neighbors"
				},
				"check": {
					"oneOf": [
						{"type": "string"},
						{"type": "array", "items": {"type": "string"}}
					]
				},
				"limit": {"type": "integer"},
				"offset": {"type": "integer"},
				"digest": {"type": "string", "enum": ["by_map", "paths", "compact"]}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Scope          string          `json:"scope"`
				ScopeNeighbors bool            `json:"scope_neighbors"`
				Check          json.RawMessage `json:"check"`
				Limit          int             `json:"limit"`
				Offset         int             `json:"offset"`
				Digest         string          `json:"digest"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}

			switch params.Digest {
			case "", "by_map", "paths", "compact":
			default:
				return errorResult("lint: 'digest' must be one of by_map, paths, compact"), nil
			}

			// A name no check carries is an error naming the valid ones: an empty
			// result would read as "that check found nothing".
			var checks []string
			if len(params.Check) > 0 && string(params.Check) != "null" {
				var one string
				if json.Unmarshal(params.Check, &one) == nil {
					checks = []string{one}
				} else if err := json.Unmarshal(params.Check, &checks); err != nil {
					return errorResult("lint: 'check' must be a string or an array of strings"), nil
				}
			}

			for _, c := range checks {
				if _, ok := lint.Spec(c); !ok {
					var names []string
					for _, sp := range lint.Checks() {
						if sp.Category != "" {
							names = append(names, sp.Name)
						}
					}
					sort.Strings(names)
					return errorResult(fmt.Sprintf("lint: unknown check %q: valid checks are %s", c, strings.Join(names, ", "))), nil
				}
			}

			if err := k.CheckScope(params.Scope); err != nil {
				return errorResult(err.Error()), nil
			}
			findings, err := lintRunFn(k, params.Scope, params.ScopeNeighbors)
			if err != nil {
				return errorResult(fmt.Sprintf("lint: %v", err)), nil
			}
			if params.Scope == "" {
				findings = appendRelationFindings(ctx, k, findings)
			}
			// Before any count: a finding about a KB the caller cannot read is
			// not part of what it is told, total included.
			findings = lintFilteredFor(ctx, k, findings)

			// No early return for a clean KB: the empty result keeps the shape
			// of a non-empty one, so a caller that parses JSON never meets a
			// bare string (D318).
			total := len(findings)
			countsByCheck := lint.CountsByCheck(findings)
			findings = lint.Order(findings)
			all := findings

			if len(checks) > 0 {
				want := make(map[string]bool, len(checks))
				for _, c := range checks {
					want[c] = true
				}
				kept := findings[:0:0]
				for _, f := range findings {
					if want[f.Check] {
						kept = append(kept, f)
					}
				}
				findings = kept
			}

			afterFilter := len(findings)

			offset := max(params.Offset, 0)
			limit := params.Limit
			// The clamp to lintMaxPage used to be silent (D324): a caller asking
			// for 500 got 200 with no word. limit_clamped says so below.
			limitClamped := params.Limit > lintMaxPage

			// digest=paths collapses a check's findings to its unique paths,
			// sorted: "which pages", not "how many findings". It needs exactly one
			// check to be unambiguous, and pages like the findings do (count is the
			// total of distinct paths, so the caller knows to page).
			if params.Digest == "paths" {
				if len(checks) != 1 {
					return errorResult("lint: 'digest=paths' needs exactly one 'check'"), nil
				}
				seen := map[string]bool{}
				paths := []string{}
				for _, f := range findings {
					if !seen[f.Path] {
						seen[f.Path] = true
						paths = append(paths, f.Path)
					}
				}
				sort.Strings(paths)
				n := len(paths)
				pl := params.Limit
				if pl <= 0 {
					pl = n
				}
				pl = min(pl, lintMaxPage)
				page := []string{}
				if offset < n {
					page = paths[offset:min(offset+pl, n)]
				}
				result := map[string]interface{}{
					"check":          checks[0],
					"distinct_paths": page,
					"count":          n,
					"offset":         offset,
				}
				if limitClamped {
					result["limit_clamped"] = true
				}
				if next := offset + len(page); next < n {
					result["next_offset"] = next
					result["truncated"] = true
				}
				return jsonResult(result), nil
			}

			if limit <= 0 {
				limit = afterFilter
			}
			limit = min(limit, lintMaxPage)
			var page []lint.Finding
			if offset < afterFilter {
				page = findings[offset:min(offset+limit, afterFilter)]
			}

			// 'count' is the unfiltered total: the view (check, paging) never
			// changes it, so a caller knows the shape of what it is not shown.
			result := map[string]interface{}{
				"count":                 total,
				"findings":              findingsOutMode(page, params.Digest == "compact"),
				"findings_in_page":      len(page),
				"findings_after_filter": afterFilter,
				"offset":                offset,
				"counts_by_check":       countsByCheck,
			}
			if limitClamped {
				result["limit_clamped"] = true
			}
			// digest=by_map breaks the KB-wide counts_by_check down per map, so
			// "where is the debt" is one call. Built on the whole unfiltered set,
			// like counts_by_check (check never changes it), so the rows add up to it. The map is a path's first
			// segment; an artifact finding (skills/…, agents/…) has no concept
			// map and is grouped under "(root)".
			if params.Digest == "by_map" {
				byMap := map[string]map[string]int{}
				for _, f := range all {
					m := findingMap(f)
					if byMap[m] == nil {
						byMap[m] = map[string]int{}
					}
					byMap[m][f.Check]++
				}
				result["counts_by_check_and_map"] = byMap
			}
			if next := offset + len(page); next < afterFilter {
				result["next_offset"] = next
				result["truncated"] = true
			}
			return jsonResult(result), nil
		},
	}
}

// --- commit_gate ---

func toolCommitGate(k *kb.KB) Tool {
	return Tool{
		Name: "commit_gate",
		Description: "Checks for open contradictions blocking a commit. Pass the list of changed concept IDs; " +
			"returns pass/fail and any blocking Contradiction concepts with resolution_status=open. A Contradiction " +
			"without resolution_status counts as open but only warns (warnings), it does not block.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["changed_ids"],
			"properties": {
				"changed_ids": {
					"type": "array",
					"items": {"type": "string"},
					"description": "List of concept IDs that were modified"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ChangedIDs []string `json:"changed_ids"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if len(params.ChangedIDs) == 0 {
				return errorResult("'changed_ids' is required and must not be empty"), nil
			}

			ids := make([]okf.ConceptID, len(params.ChangedIDs))
			for i, s := range params.ChangedIDs {
				ids[i] = okf.ConceptID(s)
			}

			gate, err := k.CommitGate(ids)
			if err != nil {
				return errorResult(fmt.Sprintf("commit_gate: %v", err)), nil
			}

			type blockerJSON struct {
				Path     string   `json:"path"`
				Involves []string `json:"involves"`
				Kind     string   `json:"kind"`
				Reason   string   `json:"reason"`
			}

			blockers := []blockerJSON{}
			for _, b := range gate.Blockers {
				blockers = append(blockers, blockerJSON{
					Path:     b.ConceptPath,
					Involves: b.Involves,
					Kind:     b.Kind,
					Reason:   b.Reason,
				})
			}

			result := map[string]interface{}{
				"pass":     gate.Pass,
				"blockers": blockers,
			}
			if w := gateWarningMessages(gate); len(w) > 0 {
				result["warnings"] = w
			}
			return jsonResult(result), nil
		},
	}
}

// --- gate_check ---

// mirroredValidationChecks are the lint checks that restate an error of
// KB.Validate (D356).
var mirroredValidationChecks = map[string]bool{
	"missing_frontmatter": true, "unparseable_frontmatter": true, "missing_type": true,
}

// dropMirroredValidation removes the lint findings that repeat a validation
// error already reported for the same path.
func dropMirroredValidation(findings []lint.Finding, valErrs []kb.ValidationError) []lint.Finding {
	if len(valErrs) == 0 {
		return findings
	}
	reported := map[string]bool{}
	for _, e := range valErrs {
		reported[e.Path] = true
	}
	kept := findings[:0:0]
	for _, f := range findings {
		if mirroredValidationChecks[f.Check] && reported[f.Path] {
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

// gateBlockedByPerSource caps the entries gate_check names per source: enough
// to act on, and no source hides another (a long lint list must not push the
// open contradiction out).
const gateBlockedByPerSource = 2

// gateBlockedBy names the findings that make gate_check fail (#2185), in the
// order the gate checks them: validation errors, lint findings, contradictions.
func gateBlockedBy(valErrs []kb.ValidationError, lintFindings []lint.Finding, blockers []kb.GateBlocker) []map[string]string {
	out := []map[string]string{}
	n := map[string]int{}
	add := func(e map[string]string) {
		if n[e["source"]] < gateBlockedByPerSource {
			n[e["source"]]++
			out = append(out, e)
		}
	}
	for _, e := range valErrs {
		add(map[string]string{"source": "validation_errors", "path": e.Path, "message": e.Message})
	}
	for _, f := range lintFindings {
		add(map[string]string{"source": "lint_findings", "check": f.Check, "path": f.Path, "message": f.Message})
	}
	for _, b := range blockers {
		add(map[string]string{"source": "gate_blockers", "path": b.ConceptPath, "message": "open contradiction (" + b.Kind + "): close it with `concept_patch` setting `resolution_status` to `resolved` or `wontfix`"})
	}
	return out
}

func toolGateCheck(k *kb.KB) Tool {
	return Tool{
		Name:        "gate_check",
		ReadOnly:    true,
		Description: "Local gate: validate + lint + commit_gate. Use at session end over the IDs you wrote, or before fast-forwarding to main. changed_ids alone lints just those (no whole-KB structure checks); empty changed_ids: whole KB; scope: a path prefix. pass needs zero lint findings in the scope, no validation error and a passing commit gate: a finding is a problem to fix. Unknown changed_ids go to warnings.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["changed_ids"],
			"properties": {
				"changed_ids": {
					"type": "array",
					"items": {"type": "string"}
				},
				"scope": {
					"type": "string"
				},
				"scope_neighbors": {
					"type": "boolean",
					"description": "Also lint 1-hop neighbors"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ChangedIDs     []string `json:"changed_ids"`
				Scope          string   `json:"scope"`
				ScopeNeighbors bool     `json:"scope_neighbors"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			changed := splitChangedIDs(k, params.ChangedIDs)
			ids := changed.ids

			pass := true

			// changed_ids with no scope is the cheap session-end gate (D312):
			// validate, the frontmatter checks and the write-time structural
			// checks over exactly the concepts the session touched, not a
			// whole-KB lint. With a scope the gate is the scope's lint as
			// before, and with no changed_ids it is the whole-KB gate (D318).
			scopedToIDs := len(ids) > 0 && params.Scope == ""
			lintScope := "kb"
			switch {
			case scopedToIDs:
				lintScope = "changed_ids"
			case params.Scope != "":
				lintScope = "scope"
			}

			if err := k.CheckScope(params.Scope); err != nil {
				return errorResult(err.Error()), nil
			}

			// 1. Validate
			var valErrs []kb.ValidationError
			if scopedToIDs {
				for _, id := range ids {
					if _, ok := changed.misnamed[id]; ok {
						// A file system that ignores case would read it anyway.
						continue
					}
					rel, _ := k.ConceptRelPath(id)
					errs, err := k.Validate(rel)
					if err != nil {
						// A changed id that no longer exists has no file to
						// validate: lint's gone-id check covers it.
						continue
					}
					valErrs = append(valErrs, errs...)
				}
			} else {
				var err error
				valErrs, err = k.Validate(params.Scope)
				if err != nil {
					return errorResult(fmt.Sprintf("gate_check: validate: %v", err)), nil
				}
			}
			if len(valErrs) > 0 {
				pass = false
			}

			// 2. Lint
			var lintFindings []lint.Finding
			if scopedToIDs {
				lintFindings = writeLintFindings(k, changed.concepts, nil, nil)
				for _, m := range changed.maps {
					// CheckMapIndex is all lint has on the index: what the page
					// checks say of the same file would come twice.
					lintFindings = slices.DeleteFunc(lintFindings, func(f lint.Finding) bool { return f.Path == m+"/index.md" })
					lintFindings = append(lintFindings, lint.CheckMapIndex(k, m)...)
				}
			} else {
				var err error
				lintFindings, err = lintRunFn(k, params.Scope, params.ScopeNeighbors)
				if err != nil {
					return errorResult(fmt.Sprintf("gate_check: lint: %v", err)), nil
				}
			}
			lintFindings = lintFilteredFor(ctx, k, lintFindings)
			// validate and lint report the same invalid pages (D356): a lint
			// finding that mirrors a validation error on the same path is the
			// same fact, listed once, under validation_errors.
			lintFindings = dropMirroredValidation(lintFindings, valErrs)
			// A finding is a problem (D947): the gate passes only with none in the
			// scope it checks, so a KB with old debt fails the whole-KB gate until
			// it is repaired.
			if len(lintFindings) > 0 {
				pass = false
			}
			lintTotal := len(lintFindings)
			countsByCheck := lint.CountsByCheck(lintFindings)
			lintFindings = lint.Order(lintFindings)

			// 3. Commit gate. It checks the contradictions that involve the
			// changed concepts, so with none there is nothing to check: an empty
			// changed_ids is the whole-KB session-end gate (D318).
			// With none (the whole-KB or scope gate) every open contradiction
			// in the scope blocks, the same rule (#2185).
			var gate *kb.GateResult
			var gateErr error
			if len(ids) > 0 {
				gate, gateErr = k.CommitGate(ids)
			} else {
				gate, gateErr = k.CommitGateKB(params.Scope)
			}
			if gateErr != nil {
				return errorResult(fmt.Sprintf("gate_check: commit_gate: %v", gateErr)), nil
			}
			if !gate.Pass {
				pass = false
			}

			type valErrJSON struct {
				Path    string `json:"path"`
				Message string `json:"message"`
			}
			type blockerJSON struct {
				Path     string   `json:"path"`
				Involves []string `json:"involves"`
				Kind     string   `json:"kind"`
				Reason   string   `json:"reason"`
			}

			valErrsJSON := []valErrJSON{}
			for _, e := range valErrs {
				valErrsJSON = append(valErrsJSON, valErrJSON{Path: e.Path, Message: e.Message})
			}
			lintJSON2 := findingsOut(lintFindings)
			blockers := []blockerJSON{}
			for _, b := range gate.Blockers {
				blockers = append(blockers, blockerJSON{
					Path: b.ConceptPath, Involves: b.Involves, Kind: b.Kind, Reason: b.Reason,
				})
			}

			result := map[string]interface{}{
				"pass":              pass,
				"lint_scope":        lintScope,
				"validation_errors": valErrsJSON,
				"lint_findings":     lintJSON2,
				"gate_blockers":     blockers,
				"lint_count":        lintTotal,
				"counts_by_check":   countsByCheck,
			}
			if !pass {
				result["blocked_by"] = gateBlockedBy(valErrs, lintFindings, gate.Blockers)
			}
			warns := gateWarningMessages(gate)
			if scopedToIDs {
				warns = append(warns, changed.warnings...)
			}
			warns = append(warns, misnamedChangedIDs(changed, scopedToIDs)...)
			warns = append(warns, unknownChangedIDs(k, changed.concepts, scopedToIDs)...)
			if len(warns) > 0 {
				result["warnings"] = warns
			}
			return jsonResult(result), nil
		},
	}
}

// changedIDs is gate_check's changed_ids sorted by what each one names.
type changedIDs struct {
	ids      []okf.ConceptID // all of them, for validate and the commit gate
	concepts []string        // judged by the page rules, unknown ids included
	maps     []string        // Maps whose index is named
	warnings []string        // reserved files no lint check runs on
	// misnamed holds the ids not written as listed that would still be taken
	// for a page or folder, each with the name differing only in case, or "":
	// nothing is checked for them (#2936).
	misnamed map[okf.ConceptID]string
}

// splitChangedIDs keeps a reserved file from being judged as a page (#2898): a
// Map's index is judged by the index rules, named as "<map>/index" or by the
// bare name of the Map or Journal (#2929), "<map>/<concept>/index" is the
// expanded concept (D310), any other reserved file that exists gets a warning.
// A trailing ".md" is accepted on an existing reserved file only; every other
// id, a reserved one with no file included, passes through as written.
func splitChangedIDs(k *kb.KB, changed []string) changedIDs {
	out := changedIDs{misnamed: map[okf.ConceptID]string{}}
	names := k.Names()
	archives, _ := k.ListArchives()
	seen := map[string]bool{}
	add := func(list *[]string, key, value string) {
		if !seen[key+"\x00"+value] {
			seen[key+"\x00"+value] = true
			*list = append(*list, value)
		}
	}
	for _, raw := range changed {
		id := strings.TrimSuffix(raw, ".md")
		if exact, real := names.Listed(id); !exact && (real != "" || opensUnlisted(k, id)) {
			if cid := okf.ConceptID(id); !slices.Contains(out.ids, cid) {
				out.ids = append(out.ids, cid)
				out.misnamed[cid] = real
			}
			continue
		}
		file, reserved := okf.ReservedIDFile(id)
		dir, _ := path.Split(id)
		if reserved {
			_, err := k.ReadRaw(dir + file)
			reserved = !errors.Is(err, okf.ErrNotFound) && !errors.Is(err, okf.ErrInvalidPath)
		}
		dir = strings.TrimSuffix(dir, "/")
		switch {
		// A bare Map name stands for its index, unless a concept has that id.
		case !reserved && slices.Contains(archives, raw) && hasDescriptor(k, raw) && !hasConceptFile(k, raw):
			id = raw + "/index"
			add(&out.maps, "map", raw)
		case !reserved:
			id = raw
			out.concepts = append(out.concepts, id)
		case file == "index.md" && strings.Contains(dir, "/"):
			id = dir
			out.concepts = append(out.concepts, id)
		case file == "index.md" && slices.Contains(archives, dir):
			add(&out.maps, "map", dir)
		default:
			add(&out.warnings, "warning", fmt.Sprintf("changed_ids %q names %s, which is not a concept: no lint check ran on it", raw, path.Join(dir, file)))
		}
		if !slices.Contains(out.ids, okf.ConceptID(id)) {
			out.ids = append(out.ids, okf.ConceptID(id))
		}
	}
	return out
}

// opensUnlisted reports a page the file system opens although its id is not
// written as listed: another Unicode form, or a folding EqualFold does not know.
// "agents" is left out, a legal id the disk may answer with AGENTS.md.
func opensUnlisted(k *kb.KB, id string) bool {
	return path.Base(id) != "agents" && opensAsPage(k, id)
}

// opensAsPage reports whether the file system opens a page for the id.
func opensAsPage(k *kb.KB, id string) bool {
	loc, err := k.LocateConcept(okf.ConceptID(id))
	if err != nil {
		return false
	}
	if _, err := os.Stat(loc.File); err == nil {
		return true
	}
	_, err = os.Stat(filepath.Join(loc.Dir, "index.md"))
	return err == nil
}

// misnamedChangedIDs warns about the changed ids not written as the name they
// would open, as unknownChangedIDs does about an unknown one.
func misnamedChangedIDs(changed changedIDs, onlyIDs bool) []string {
	tail := ""
	if onlyIDs {
		tail = ": nothing was checked for it"
	}
	var out []string
	for _, id := range changed.ids {
		if real, ok := changed.misnamed[id]; ok && len(out) < gateUnknownIDCap {
			why := "it is not written as the file's name is"
			if real != "" {
				why = fmt.Sprintf("%q differs only in case", real)
			}
			out = append(out, fmt.Sprintf("changed_ids %q is not a concept of this KB (a typo? %s)%s", id, why, tail))
		}
	}
	return out
}

// hasDescriptor reports whether the folder is a Map or a Journal: it has a
// descriptor, readable or not.
func hasDescriptor(k *kb.KB, folder string) bool {
	meta, err := k.ReadArchiveMetaStrict(folder)
	return meta != nil || err != nil
}

// hasConceptFile reports whether the Map's name is also a flat concept file.
// Not conceptExists: ReadConcept takes the Map's index for an expanded concept.
func hasConceptFile(k *kb.KB, mapName string) bool {
	_, err := os.Lstat(filepath.Join(k.DataRoot(), mapName+".md"))
	return err == nil
}

// gateWarningMessages lists the messages of the contradictions the gate counts as open
// but does not block on (no resolution_status).
func gateWarningMessages(g *kb.GateResult) []string {
	var out []string
	for _, w := range g.Warnings {
		out = append(out, w.Message)
	}
	return out
}

// gateUnknownIDCap bounds how many absent changed_ids unknownChangedIDs
// examines (one git log each); the rest are silent.
const gateUnknownIDCap = 50

// unknownChangedIDs returns one warning per changed id that is not a concept
// of the KB and was never one in its git history: a typo, which the gate
// otherwise passes having checked nothing for it. An absent id with history
// is a legitimate deletion or move and says nothing. Without git history the
// two cannot be told apart, and the warning says so. pass is never touched
// (a warning is not a refusal, #2278); gate_check is resourceWhole, so the
// warning is no existence oracle for a scoped token.
func unknownChangedIDs(k *kb.KB, ids []string, onlyIDs bool) []string {
	// With a scope the ids are not what is linted, so "nothing was checked for
	// it" would be false: the wording claims only what holds (#2278).
	tail := ""
	if onlyIDs {
		tail = ": nothing was checked for it"
	}
	var out []string
	examined := 0
	names := k.Names()
	for _, id := range ids {
		if exact, _ := names.Listed(id); exact && opensAsPage(k, id) {
			continue
		}
		_, err := k.LocateConcept(okf.ConceptID(id))
		if examined >= gateUnknownIDCap {
			break
		}
		examined++
		if err != nil {
			out = append(out, fmt.Sprintf("changed_ids %q is not a valid concept id%s", id, tail))
			continue
		}
		rel, relErr := conceptGitPath(k, id)
		if relErr != nil {
			continue
		}
		hasHistory := false
		inRepo := gitx.IsRepo(k.Root)
		if inRepo {
			if revs, hErr := gitx.FileHistory(k.Root, rel, 1); hErr == nil && len(revs) > 0 {
				hasHistory = true
			} else if hErr == nil {
				// also the expanded form, "<id>/index.md"
				if revs, hErr = gitx.FileHistory(k.Root, strings.TrimSuffix(rel, ".md")+"/index.md", 1); hErr == nil && len(revs) > 0 {
					hasHistory = true
				}
			}
		}
		if hasHistory {
			continue
		}
		if _, headErr := gitx.HeadSHA(k.Root); !inRepo || headErr != nil {
			out = append(out, fmt.Sprintf("changed_ids %q is not a concept of this KB: cannot tell a deletion from a typo without git history%s", id, tail))
			continue
		}
		out = append(out, fmt.Sprintf("changed_ids %q is not a concept of this KB and never was in its history (a typo?)%s", id, tail))
	}
	return out
}

// --- conflict_resolve ---

func toolConflictResolve(k *kb.KB) Tool {
	return Tool{
		Name:        "conflict_resolve",
		Description: "Resolves an open contradiction (type:Contradiction, resolution_status:open). Sets resolution_status=resolved and records the resolution.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["contradiction_id", "resolution"],
			"properties": {
				"contradiction_id": {
					"type": "string",
					"description": "Concept ID of the Contradiction concept"
				},
				"resolution": {
					"type": "string",
					"description": "The resolution decision text"
				},
				"reason": {
					"type": "string",
					"description": "Optional rationale for the resolution"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ContradictionID string `json:"contradiction_id"`
				Resolution      string `json:"resolution"`
				Reason          string `json:"reason"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ContradictionID == "" {
				return errorResult("'contradiction_id' is required"), nil
			}
			if params.Resolution == "" {
				return errorResult("'resolution' is required"), nil
			}

			data, err := k.ReadConcept(okf.ConceptID(params.ContradictionID))
			if err != nil {
				return errorResult(fmt.Sprintf("conflict_resolve: read %q: %v", params.ContradictionID, relPathErr(err, k.Root))), nil
			}

			fm, err := okf.ParseFrontmatter(data.FrontmatterRaw)
			if err != nil {
				return errorResult(fmt.Sprintf("conflict_resolve: parse frontmatter: %v", relPathErr(err, k.Root))), nil
			}

			if !kb.IsContradictionType(fm.Type()) {
				return errorResult(fmt.Sprintf("conflict_resolve: %q has type %q, expected Contradiction", params.ContradictionID, fm.Type())), nil
			}

			// A decision already recorded is not overwritten in silence: the
			// previous resolution would survive only in git history (#1510).
			if v, _ := fm.Get("resolution_status"); v != nil {
				if st, _ := v.(string); st != "" && st != "open" {
					return errorResult(fmt.Sprintf("conflict_resolve: %q is already %s (resolution_date %s); its resolution is kept. To decide again, set resolution_status back to open with concept_patch first",
						params.ContradictionID, st, frontmatterString(fm, "resolution_date"))), nil
				}
			}

			fm.Set("resolution_status", "resolved")
			fm.Set("resolution", params.Resolution)
			fm.Set("resolution_date", time.Now().UTC().Format("2006-01-02"))
			if params.Reason != "" {
				fm.Set("resolution_reason", params.Reason)
			}

			if _, err := k.WriteConcept(okf.ConceptID(params.ContradictionID), fm, data.Body, data.ContentHash); err != nil {
				return errorResult(fmt.Sprintf("conflict_resolve: write: %v", relPathErr(err, k.Root))), nil
			}

			_ = k.AppendLog("conflict_resolve: "+params.ContradictionID, time.Now())
			return textResult("resolved contradiction " + params.ContradictionID), nil
		},
	}
}

// --- kb_status ---

// KBCapabilitiesFor is kbCapabilities for the tests of other packages: the
// server derives the map itself, on read, for kb_status, /health and the Atlas
// list (D151, #2150).
func KBCapabilitiesFor(k *kb.KB) map[string]KBCapability {
	return kbCapabilities(k)
}

// kbCapabilities reports what this KB is allowed to do, from in-process state
// only — kb_status promises never to hit the network and that must keep holding
// (D151). No path and no secret material appears: the SOPS key is reported as
// configured or not, plus the name of the key, so the host's layout does not leak
// into an agent transcript.
func kbCapabilities(k *kb.KB) map[string]KBCapability {
	onOff := func(enabled bool) string {
		if enabled {
			return "enabled"
		}
		return "disabled"
	}
	mount := "configured"
	if k.Discovered {
		mount = "discovered"
	}
	hasKey := k.SopsAgeKey() != "" // read once: the key loads on read, no restart
	secretsState := onOff(hasKey)
	secretsSetting := "credentials_dir"
	// A KB declares secrets when a sops file sits under secrets/ (D906).
	secretsHint := ""
	if sops.Declared(k.Root) {
		if !hasKey {
			secretsState = "missing key"
			secretsHint = missingKeyHint(k)
		}
	}
	return map[string]KBCapability{
		"secrets": {State: secretsState, Setting: secretsSetting, Hint: secretsHint},
		// A discovered KB has no kbs[] entry: its policy comes from its own
		// settings.yaml, which is the one place left that can carry it (D746).
		"mount": {State: mount, Setting: "kbs[]"},
	}
}

// missingKeyHint says what a KB with sops files and no age key is waiting for
// (D1191): the recipient the KB's sops files name and whether another key file
// of credentials_dir holds it. The key is resolved on every read, so a file
// added there loads on the next call, with no restart. Public keys only; no
// path and no other KB's name is returned.
func missingKeyHint(k *kb.KB) string {
	name := k.AuthName
	if name == "" {
		name = config.DefaultCredentialName
	}
	recipients := sops.ExpectedRecipients(k.Root)
	if len(recipients) == 0 {
		return "no age key for this KB: add " + name + ".age (or default.age) to credentials_dir with an identity that is a recipient of its sops files; it loads on the next call"
	}
	msg := "the KB's sops files name the age recipient " + strings.Join(recipients, ", ") + "; "
	if k.CredentialsDir != "" {
		files, _ := filepath.Glob(filepath.Join(k.CredentialsDir, "*."+config.CredentialAge))
		for _, f := range files {
			if sops.HoldsRecipient(f, recipients) {
				return msg + "a key file already in credentials_dir holds it: copy it to " + name + ".age (it loads on the next call)"
			}
		}
	}
	return msg + "no key in credentials_dir holds it: add " + name + ".age with that identity (it loads on the next call)"
}

func toolKBStatus(k *kb.KB, misses *searchMissLog, reads *readAccessLog, serverVersion string, latestVersion func() string, fb func() feedback.Destination, atlasURL func(requestContext) string, registry func(context.Context) map[string]any, cc *conformanceCache, plugins []PluginInfo) Tool {
	return Tool{
		Name:        "kb_status",
		Description: "KB health in one call: concept counts, stale concepts, contradictions and gaps, git replication, capabilities (gate, state, key), source and search-miss counts, versions, conformance {findings, fixable, last_doctor, doctor_suggested} (doctor_suggested true: maintenance is due, see kb_review; skill cartographer-kb-doctor if the client has it), usage of skills and agents, foreign_tree (a mounted code repository). How to work in this KB: kb_guide. Read-only.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			// A caller who reads only part of the KB is told its own rights and
			// nothing else: every count below is of the whole KB.
			if !WholeVisible(ctx, k, false) {
				reduced := map[string]any{"kb": filepath.Base(k.Root)}
				if a := accessFor(ctx, k); a != nil {
					reduced["access"] = a
				}
				return jsonResult(reduced), nil
			}
			// One lint-inputs stamp for the review, work and lint getters below.
			ctx = withLintStamp(ctx, k)
			typeCounts := map[string]int{}
			statusCounts := map[string]int{}
			total := 0
			staleCount := 0
			openContradictions := 0
			type gapEntry struct {
				ID       string   `json:"id"`
				Title    string   `json:"title,omitempty"`
				Kind     string   `json:"kind"`
				Involves []string `json:"involves,omitempty"`
				ts       string
			}
			var gaps []gapEntry
			gapsByKind := map[string]int{}

			var sources sourceTally
			err := k.WalkConcepts(func(id okf.ConceptID, content string) error {
				total++
				fmRaw, _, _ := okf.SplitFrontmatter(content)
				fm, err := okf.ParseFrontmatter(fmRaw)
				if err != nil {
					return nil
				}
				sources.add(fm)

				t := fm.Type()
				typeCounts[t]++

				if s, ok := fm.Get("status"); ok {
					if sStr, ok := s.(string); ok && sStr != "" {
						statusCounts[sStr]++
					}
				}

				// stale_count counts review_after in the past, not stale_after /
				// stale_open (D346): a Task without review_after stays 0.
				if ra, ok := fm.Get("review_after"); ok {
					if raStr, ok := ra.(string); ok && lint.ReviewAfterPast(raStr) {
						staleCount++
					}
				}

				if kb.IsContradictionType(t) {
					rs, rsPresent := fm.Get("resolution_status")
					isOpen := kb.IsOpenResolution(rs, rsPresent)
					if isOpen {
						kind := ""
						if v, ok := fm.Get("contradiction_kind"); ok {
							kind, _ = v.(string)
						}
						if kb.IsGapKind(kind) {
							// D273: a gap is not a disagreement; counted apart.
							g := gapEntry{ID: string(id), Kind: kind}
							if v, ok := fm.Get("title"); ok {
								g.Title, _ = v.(string)
							}
							if v, ok := fm.Get("involves"); ok {
								g.Involves, _ = v.([]string)
							}
							if v, ok := fm.Get("timestamp"); ok {
								g.ts, _ = v.(string)
							}
							gaps = append(gaps, g)
							gapsByKind[kind]++
						} else {
							openContradictions++
						}
					}
				}
				return nil
			})
			if err != nil {
				return errorResult(fmt.Sprintf("kb_status: walk: %v", err)), nil
			}

			// Replication facts (D145): kb_status is the agent-visible tool, so it
			// must answer "does this KB have a remote, and is it pushing" without
			// the agent reaching for the advanced sync_status. Local state plus one
			// git remote get-url — no fetch, no network.
			remoteURL, hasRemote := k.RemoteInfo()
			git := k.GitStatusSnapshot()
			result := map[string]interface{}{
				// The KB that served this call (D144): on a client with a flat MCP
				// tool namespace it is the only protocol-level way to tell which KB
				// answered. Same derivation the provisioning manifest uses.
				"kb":                  filepath.Base(k.Root),
				"total":               total,
				"by_type":             typeCounts,
				"by_status":           statusCounts,
				"stale_count":         staleCount,
				"open_contradictions": openContradictions,
				// A KB with a remote syncs and a KB without one never contacts
				// anything (D903), so has_remote is also the answer to "does it sync".
				"has_remote":       hasRemote,
				"remote_url":       remoteURL,
				"push_state":       git.State,
				"push_last_error":  statusError(ctx, k, git),
				"unpushed_commits": git.UnpushedCommits,
				"behind_commits":   git.BehindCommits,
				"last_push_at":     git.LastPushAt,
				"last_sync_in_at":  git.LastSyncInAt,
				// capabilities (D151): what this KB is allowed to do, and the
				// YAML key that controls each gate. kb_status is where an agent
				// already looks to learn the state of a KB, and it was
				// exhaustive about git and silent about permissions — so a
				// documented capability could stay unfound for a whole
				// migration. A state without the name of the switch is only half
				// an answer, hence the setting alongside it.
				"capabilities": kbCapabilities(k),
				// The effective `language` of settings.yaml, the default included.
				"language": k.Language(),
			}
			if a := accessFor(ctx, k); a != nil {
				result["access"] = a
			}
			// A mounted code repository (a foreign tree with real pages, or one the
			// operator allowed): manifest names only, never a path. Absent for an
			// ordinary KB, so its answer is unchanged.
			if ft, ok := k.ForeignTree(); ok {
				result["foreign_tree"] = map[string]interface{}{
					"manifests":     ft.Manifests,
					"scaffold_only": ft.ScaffoldOnly,
					"allowed":       ft.Allowed,
				}
			}
			// A local server with no real git identity for a KB that has a remote
			// refuses its writes (kb.IdentityRefusal): the agent can relay what to set.
			if msg := k.IdentityRefusal(); msg != "" {
				result["identity_missing"] = msg
			}
			// The branch the KB commits to and why, from the same snapshot as
			// sync_status (#1092). A KB that is not a repository has neither;
			// branch is "" on a detached HEAD, and branch_source is an opaque
			// string the reader prints as received.
			if git.State != "disabled" {
				result["branch"] = git.Branch
				if git.BranchSource != "" {
					result["branch_source"] = git.BranchSource
				}
			}
			// D746: an entry of the KB's settings.yaml that was left out is
			// something its owner needs to be told. depends_on's findings come
			// from the same read of the default branch as the relations (#2465).
			if findings := k.SettingsFindings(); len(findings) > 0 {
				result["settings_findings"] = findings
			}
			// The KBs this one depends on and those that depend on it, for a caller
			// who reads it whole. Built per call, outside every cache above.
			if WholeVisible(ctx, k, false) {
				if rel, rerr := relationsStatusFor(ctx, k); rerr != nil {
					result["relations_unavailable"] = true
					result["relations_unavailable_reason"] = relationsReasonFor(rerr)
				} else {
					result["relations"] = rel
					// A sibling that could not be inspected leaves the lists possibly
					// short: say so with a count, never a name (D2743).
					if rel.Skipped > 0 {
						result["relations_partial"] = true
						result["relations_skipped"] = rel.Skipped
					}
				}
			}
			// What the KB registry says of this KB; absent without an entry.
			if block := registry(ctx); block != nil {
				result["registry"] = block
			}
			if len(gaps) > 0 {
				// Newest first by frontmatter timestamp, then ID descending.
				sort.Slice(gaps, func(i, j int) bool {
					if gaps[i].ts != gaps[j].ts {
						return gaps[i].ts > gaps[j].ts
					}
					return gaps[i].ID > gaps[j].ID
				})
				recent := gaps
				if len(recent) > 10 {
					recent = recent[:10]
				}
				result["open_gaps"] = map[string]interface{}{
					"total":   len(gaps),
					"by_kind": gapsByKind,
					"recent":  recent,
				}
			}
			// D298: the size of the doctor's work list this caller may see.
			// The summary lists every kind; the debt that suggests a session
			// leaves out the observations (D947).
			reviewTotal := 0
			if items, rerr := visibleReview(ctx, k, cc); rerr == nil {
				result["review"] = reviewSummary(items)
				reviewTotal = reviewDebt(items)
			}
			// D302: the open work this caller can see.
			if work, werr := visibleWork(ctx, k, cc); werr == nil {
				result["work"] = workSummary(work)
			}
			// D301: what reading this KB costs, over what this caller sees.
			if rc, rerr := cc.readCostFor(k, func(id string) bool { return Visible(ctx, k, id) }, WholeVisible(ctx, k, false)); rerr == nil {
				result["read_cost"] = rc
			}
			// D290: conformance debt, from the findings this caller may see.
			// D294: lint.Run is cached on the graph generation; the visibility
			// filter stays outside the cache so a restricted caller never sees
			// a hidden concept's findings from a warm cache.
			if allFindings, lerr := cc.lintFindingsCtx(ctx, k); lerr == nil {
				allFindings = appendRelationFindings(ctx, k, allFindings)
				vis, _ := uiVisibleFindingsFrom(ctx, k, "", allFindings)
				result["conformance"] = summarizeConformance(vis, countRoleHeld(k, vis), reviewTotal, cc.cachedDoctorDate(k), kb.DoctorSuggestionDays, time.Now().UTC())
				// D370: the trend of the whole-KB totals, whole-KB callers only.
				if WholeVisible(ctx, k, false) {
					if tr := lintTrend(readLintHistory(k), time.Now().UTC()); tr != nil {
						result["lint_trend"] = tr
					}
				}
				// D297: open questions the KB marks in its own words.
				concepts, markers := 0, 0
				for _, f := range vis {
					if f.Check == "open_marker" {
						concepts++
						markers += f.Count
					}
				}
				if concepts > 0 {
					result["open_markers"] = map[string]int{"concepts": concepts, "markers": markers}
				}
			}
			// D326: which skills and agents the clients actually load. Only
			// whole-KB callers see it: artifacts are whole-KB resources.
			if WholeVisible(ctx, k, false) {
				result["usage"] = usageSummary(k, time.Now())
			}
			if src := sources.result(); src != nil {
				result["sources"] = src
			}
			if read, surfaced, since := reads.summary(); read.TrackedConcepts+surfaced.TrackedConcepts > 0 {
				// D322, D778: the last-read telemetry the doctor and the operator can
				// see is being collected (not retroactive): reads at the top
				// level, search hits apart, never mixed.
				ra := map[string]interface{}{"tracked_concepts": read.TrackedConcepts, "since": since, "surfaced": surfaced}
				if read.TrackedConcepts > 0 {
					ra["oldest"], ra["newest"] = read.Oldest, read.Newest
				}
				result["read_access"] = ra
			}
			if top := misses.top(); len(top) > 0 {
				result["search_misses"] = top
			}
			// #1945: where the user can browse this KB, only when this server
			// serves the Atlas (HTTP with web.enabled) and the caller is on the
			// server's own machine; omitted otherwise.
			if atlasURL != nil {
				if u := atlasURL(ctx); u != "" {
					result["ui_url"] = u
				}
			}
			// The plugins whose tools are served on this KB (a client's
			// server_depends is checked against it); omitted when none.
			if len(plugins) > 0 {
				result["plugins"] = plugins
			}
			// D254: what the server knows about its own staleness, from the
			// serve-owned check — reading it is not a network call.
			result["server_version"] = serverVersion
			if latestVersion != nil {
				if latest := latestVersion(); latest != "" {
					result["latest_version"] = latest
				}
			}
			// The operator's feedback destination (authenticated on purpose:
			// a custom template is an internal URL, so /health never has it).
			if fb != nil {
				d := fb()
				fj := map[string]interface{}{"destination": string(d.Mode())}
				if t := d.Template(); t != "" {
					fj["url_template"] = t
				}
				result["feedback"] = fj
			}
			return jsonResult(result), nil
		},
	}
}

// --- contradiction_report ---

func toolContradictionReport(k *kb.KB) Tool {
	return Tool{
		Name:        "contradiction_report",
		Description: "Lists contradiction concepts, optionally filtered by scope prefix, resolution status (default: open) and kind. Knowledge gaps (contradiction_kind missing_context or open_question, D273) are listed here too; they never block commit_gate.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"scope": {
					"type": "string",
					"description": "Concept ID prefix filter (e.g. 'arch/'). Empty = all."
				},
				"status": {
					"type": "string",
					"description": "Filter by resolution_status (default 'open'). Use '*' for all."
				},
				"kind": {
					"type": "string",
					"description": "Filter by contradiction_kind: an exact kind, 'gap' (missing_context and open_question), 'contradiction' (every non-gap kind, including none). Empty = all."
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Scope  string `json:"scope"`
				Status string `json:"status"`
				Kind   string `json:"kind"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}

			matches, err := listContradictions(ctx, k, params.Scope, params.Status, params.Kind)
			if err != nil {
				return errorResult(fmt.Sprintf("contradiction_report: walk: %v", err)), nil
			}

			if len(matches) == 0 {
				return textResult("No contradictions found."), nil
			}

			var sb strings.Builder
			for _, e := range matches {
				sb.WriteString(fmt.Sprintf("- %s [%s]", e.ID, e.ResolutionStatus))
				if e.Title != "" {
					sb.WriteString(": " + e.Title)
				}
				if e.ContradictionKind != "" {
					sb.WriteString(" (" + e.ContradictionKind + ")")
				}
				if len(e.Involves) > 0 {
					sb.WriteString(" involves: " + strings.Join(e.Involves, ", "))
				}
				sb.WriteByte('\n')
			}
			return textResult(strings.TrimRight(sb.String(), "\n")), nil
		},
	}
}

// contradictionEntry is one Contradiction concept as contradiction_report and
// the Atlas's maintenance questions list it.
type contradictionEntry struct {
	ID                string   `json:"id"`
	Title             string   `json:"title,omitempty"`
	Involves          []string `json:"involves,omitempty"`
	ContradictionKind string   `json:"contradiction_kind,omitempty"`
	ResolutionStatus  string   `json:"resolution_status"`
}

// listContradictions walks the KB for Contradiction concepts the caller can
// see, filtered by ID prefix, resolution status ("" = open, "*" = all) and
// kind (see the tool's schema). One implementation for the tool and the UI
// route, so the two cannot disagree about what is open.
func listContradictions(ctx requestContext, k *kb.KB, scope, status, kind string) ([]contradictionEntry, error) {
	statusFilter := status
	if statusFilter == "" {
		statusFilter = "open"
	}
	var matches []contradictionEntry
	err := k.WalkConcepts(func(id okf.ConceptID, content string) error {
		fmRaw, _, _ := okf.SplitFrontmatter(content)
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			return nil
		}
		if !kb.IsContradictionType(fm.Type()) {
			return nil
		}

		sid := string(id)
		if scope != "" && !strings.HasPrefix(sid, scope) {
			return nil
		}
		if !Visible(ctx, k, sid) {
			return nil
		}

		rs := "open"
		if rv, rp := fm.Get("resolution_status"); !kb.IsOpenResolution(rv, rp) {
			// closed: its own value, or a sentinel for a non-string one
			if s, ok := rv.(string); ok {
				rs = s
			} else {
				rs = "invalid"
			}
		}

		if statusFilter != "*" && rs != statusFilter {
			return nil
		}

		kindVal := ""
		if v, ok := fm.Get("contradiction_kind"); ok {
			kindVal, _ = v.(string)
		}
		switch kind {
		case "":
		case "gap":
			if !kb.IsGapKind(kindVal) {
				return nil
			}
		case "contradiction":
			if kb.IsGapKind(kindVal) {
				return nil
			}
		default:
			if kindVal != kind {
				return nil
			}
		}

		e := contradictionEntry{ID: sid, ResolutionStatus: rs}
		if v, ok := fm.Get("title"); ok {
			e.Title, _ = v.(string)
		}
		if v, ok := fm.Get("involves"); ok {
			e.Involves, _ = v.([]string)
		}
		e.ContradictionKind = kindVal
		matches = append(matches, e)
		return nil
	})
	return matches, err
}

// --- conflicts_list ---

// toolConflictsList is read-only: it exposes the KB conflict registry so the
// agent can see which concepts are degraded and need manual reconciliation.
// NOT wrapped with gitWrap (no write, no sync).
func toolConflictsList(k *kb.KB) Tool {
	return Tool{
		Name:        "conflicts_list",
		ReadOnly:    true,
		Description: "Lists open git rebase conflicts: concept, local/remote SHAs, branch, files. Resolve with git_conflict_resolve (steps: kb_guide, procedure conflict-resolve).",
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			conflicts, err := k.ListConflicts()
			if err != nil {
				return errorResult(fmt.Sprintf("conflicts_list: %v", err)), nil
			}
			if len(conflicts) == 0 {
				msg := "No open conflicts."
				var ids []string
				for _, c := range k.SettledConflicts() {
					ids = append(ids, c.ConceptID)
				}
				if len(ids) > 0 {
					msg += " Settled by a later sync: " + strings.Join(ids, ", ") + "." + droppedNotes(k, "")
				}
				return textResult(msg), nil
			}

			type conflictJSON struct {
				ConceptID  string   `json:"concept_id"`
				Path       string   `json:"path"`
				LocalSHA   string   `json:"local_sha"`
				RemoteSHA  string   `json:"remote_sha"`
				Branch     string   `json:"branch"`
				Files      []string `json:"files"`
				DetectedAt string   `json:"detected_at"`
				Kind       string   `json:"kind,omitempty"`
				Dropped    bool     `json:"resolution_dropped,omitempty"`
				Recorded   string   `json:"resolution_strategy,omitempty"`
				DeletedIn  string   `json:"deleted_in,omitempty"`
				Guidance   string   `json:"guidance"`
			}
			results := make([]conflictJSON, len(conflicts))
			allRecorded := !slices.ContainsFunc(conflicts, func(c kb.Conflict) bool { return c.ResolutionStrategy == "" })
			for i, c := range conflicts {
				results[i] = conflictJSON{
					ConceptID:  c.ConceptID,
					Path:       c.Path,
					LocalSHA:   c.LocalSHA,
					RemoteSHA:  c.RemoteSHA,
					Branch:     c.Branch,
					Files:      c.Files,
					DetectedAt: c.DetectedAt,
					Kind:       c.Kind,
					Dropped:    c.ResolutionDropped,
					Recorded:   c.ResolutionStrategy,
					DeletedIn:  k.ConflictDeletedIn(c),
					// concept_write does not clear the registry: only git_conflict_resolve does.
					Guidance: "Read both sides with concept_read (rev: local_sha, then remote_sha), decide the reconciled content, " +
						"then record it with git_conflict_resolve (its concept_id, and strategy ours, theirs, or edit with the full file in body). " +
						"See kb_guide, procedure conflict-resolve, for the full procedure.",
				}
				if c.IsPathConflict() {
					results[i].Guidance = reservedConflictGuidance(c)
				}
				if side := results[i].DeletedIn; side != "" {
					results[i].Guidance = deletedSideNote(side) + " " + results[i].Guidance
				}
				if c.ResolutionDropped {
					results[i].Guidance = droppedResolutionNote(c.ConceptID) + " " + results[i].Guidance
				}
				if allRecorded {
					results[i].Guidance = fmt.Sprintf("Every open conflict has a recorded resolution and nothing is merged yet: "+
						"to merge them as recorded call git_conflict_resolve with concept_id %q, strategy %q and no body. ", c.ConceptID, c.ResolutionStrategy) + results[i].Guidance
				}
			}
			return jsonResult(results), nil
		},
	}
}

// --- git_conflict_resolve (Step 4) ---

// toolGitConflictResolve closes the conflict-resolution loop: the agent picks a
// strategy per concept ("ours" = local, "theirs" = remote, "edit" = supplied body).
// The decision is recorded in the registry; once every open conflict has a recorded
// resolution, FinalizeConflicts performs a single git merge, commits, pushes, and
// clears the degraded markers. NOT wrapped with gitWrap, which refuses a write while
// conflicts are open: it takes the git lock itself, and syncs only before the last
// resolution is merged.
func toolGitConflictResolve(k *kb.KB) Tool {
	return Tool{
		OwnsCommit:  true, // commits through kb.FinalizeConflicts: the write veto judges it
		Name:        "git_conflict_resolve",
		Description: "Resolves a git conflict. strategy: ours (local), theirs (remote), edit (reconciled body), union (log.md, index.md). When every open conflict (conflicts_list) is resolved, merges and pushes. Repeat the recorded strategy without body to keep it.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["concept_id", "strategy"],
			"properties": {
				"concept_id": {"type": "string"},
				"strategy": {"type": "string", "enum": ["ours", "theirs", "edit", "union"]},
				"body": {"type": "string", "description": "Full file content; for edit"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			// D76/WP4: flush any pending async push before touching the
			// conflict registry/git state directly, so this handler does
			// not race a push scheduled by a preceding write.
			flushPendingPush(k, "git_conflict_resolve")

			var p struct {
				ConceptID string `json:"concept_id"`
				Strategy  string `json:"strategy"`
				Body      string `json:"body"`
			}
			if err := json.Unmarshal(args, &p); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if p.ConceptID == "" || p.Strategy == "" {
				return errorResult("'concept_id' and 'strategy' are required"), nil
			}
			// The recorded strategy with no body keeps what was recorded.
			asRecorded := false
			if p.Body == "" {
				open, _ := k.ListConflicts()
				asRecorded = slices.ContainsFunc(open, func(c kb.Conflict) bool {
					return c.ConceptID == p.ConceptID && c.ResolutionStrategy == p.Strategy
				})
			}
			switch p.Strategy {
			case "ours", "theirs", "union":
			case "edit":
				if !asRecorded && strings.TrimSpace(p.Body) == "" {
					return errorResult("strategy 'edit' requires a non-empty 'body'"), nil
				}
			default:
				return errorResult("unknown strategy: " + p.Strategy + " (use ours|theirs|edit|union)"), nil
			}
			if msg := reservedStrategyError(k, p.ConceptID, p.Strategy); msg != "" {
				return errorResult(msg), nil
			}

			var result ToolResult
			_ = k.WithGitLock(func() error {
				// Histories joined by hand, or inside the freshness window:
				// no sync has dropped a conflict that is already over.
				if err := k.AbortInterruptedResolution(); err != nil {
					result = errorResult("git_conflict_resolve: " + err.Error())
					return nil
				}
				if _, err := k.DropSettledConflicts(); err != nil {
					result = errorResult("git_conflict_resolve: " + err.Error())
					return nil
				}
				// The entry this call names may have been registered since
				// dispatch: the decision is taken again on the registry the
				// resolution is recorded in.
				if err := reauthorizeUnderLock(ctx, k, "git_conflict_resolve", args); err != nil {
					result = errorResult(err.Error())
					return nil
				}
				over := slices.ContainsFunc(k.SettledConflicts(), func(c kb.SettledConflict) bool { return c.ConceptID == p.ConceptID })
				if over {
					// A page that left while the others are all resolved must
					// not leave them waiting for another call.
					open, err := k.ListConflicts()
					if err != nil || len(open) == 0 || slices.ContainsFunc(open, func(c kb.Conflict) bool { return c.ResolutionStrategy == "" }) {
						result = settledConflictResult(k, p.ConceptID)
						result.Content[0].Text += notPushedNote(ctx, k)
						return nil
					}
				} else if !asRecorded {
					if err := k.RecordResolution(p.ConceptID, p.Strategy, p.Body); err != nil {
						result = errorResult("git_conflict_resolve: " + err.Error())
						return nil
					}
				}
				pending, err := k.PendingConflictCount()
				if err != nil {
					result = errorResult("git_conflict_resolve: " + err.Error())
					return nil
				}
				if pending > 0 {
					result = pendingConflictsResult(k, p.ConceptID, p.Strategy)
					return nil
				}
				// The last resolution is judged against the remote as it is
				// now. A new conflict is registered again; any other failure
				// (no network) leaves the merge on the last commit seen.
				var rce *gitx.RebaseConflictError
				if _, serr := k.SyncInNow(); errors.As(serr, &rce) {
					handleConflictError(k, rce)
				} else if errors.Is(serr, kb.ErrHistoryRewritten) {
					// A stopped KB takes no write: no merge, no commit.
					result = errorResult("git_conflict_resolve: nothing was merged and the recorded resolutions are kept: " + syncFailureMessage(ctx, k, serr))
					result.gitWorded = true
					return nil
				} else if serr != nil {
					fmt.Fprintf(os.Stderr, "cartographer: git_conflict_resolve: sync: %v\n", serr)
				}
				conflicts, err := k.ListConflicts()
				if err != nil {
					result = errorResult("git_conflict_resolve: " + err.Error())
					return nil
				}
				if len(conflicts) == 0 {
					// The rebase left the local commits to push.
					if perr := k.SyncOut(); perr != nil {
						fmt.Fprintf(os.Stderr, "cartographer: git_conflict_resolve: push: %v\n", perr)
					}
					result = settledConflictResult(k, p.ConceptID)
					result.Content[0].Text += notPushedNote(ctx, k)
					return nil
				}
				if pending, err = k.PendingConflictCount(); err != nil {
					result = errorResult("git_conflict_resolve: " + err.Error())
					return nil
				}
				if pending > 0 {
					result = pendingConflictsResult(k, p.ConceptID, p.Strategy)
					return nil
				}
				var indexNotes []string
				ids, kept, ferr := k.FinalizeConflictsKeeping(func(resolved []kb.Conflict, kept []string, write func(rel, content string) error) {
					indexNotes = unlistDeleted(ctx, k, resolved, kept, write)
				})
				var uncovered *kb.ErrUncoveredConflicts
				if errors.As(ferr, &uncovered) {
					result = uncoveredConflictsResult(ctx, k, p.ConceptID, p.Strategy, uncovered)
					return nil
				}
				if errors.Is(ferr, kb.ErrResolutionDropped) {
					result = pendingConflictsResult(k, p.ConceptID, p.Strategy)
					return nil
				}
				var edited *kb.ErrEditedOutside
				if errors.As(ferr, &edited) {
					files := "files"
					if len(edited.Files) > 0 {
						files = visibleList(ctx, k, edited.Files)
					}
					result = errorResult(fmt.Sprintf("git_conflict_resolve: nothing was merged and the recorded resolutions are kept: "+
						"%s: edited outside the server, not committed, and in the way of the merge. The operator commits or removes "+
						"the edit in the server's clone, then call git_conflict_resolve again.", files))
					return nil
				}
				if ferr != nil {
					result = errorResult("git_conflict_resolve: finalize: " + ferr.Error())
					return nil
				}
				msg := fmt.Sprintf(
					"Resolved and merged %d concept(s): %s. Registry cleared, degraded markers removed.",
					len(ids), strings.Join(ids, ", "))
				for _, c := range conflicts {
					// Only a file the merge base has can have been deleted.
					had, _ := k.InMergeBase(c)
					if _, err := os.Lstat(filepath.Join(k.Root, filepath.FromSlash(c.Path))); had && errors.Is(err, os.ErrNotExist) {
						msg += fmt.Sprintf(" %q was deleted, as in the chosen version.", c.ConceptID)
					}
				}
				for _, note := range indexNotes {
					msg += " " + note + "."
				}
				if len(kept) > 0 {
					// Paths the caller cannot see are counted, not named.
					guard := newHistoryGuard(ctx, k)
					var shown []string
					for _, f := range kept {
						if guard == nil || guard.pathVisible("HEAD", f, "M") {
							shown = append(shown, f)
						}
					}
					msg += fmt.Sprintf(" %d other uncommitted change(s) were kept in the tree, not part of the resolution", len(kept))
					if len(shown) > 0 {
						msg += ": " + strings.Join(shown, ", ")
					}
					if hidden := len(kept) - len(shown); hidden > 0 {
						msg += fmt.Sprintf(" (%d outside what this caller can see)", hidden)
					}
					msg += "."
				}
				if over {
					msg += fmt.Sprintf(" The conflict on %q was already over: your resolution for it was not applied.", p.ConceptID)
				}
				msg += notPushedNote(ctx, k) + droppedNotes(k, "")
				result = textResult(msg + resolvedFindings(ctx, k, conflicts))
				return nil
			})
			return result, nil
		},
	}
}

// unlistDeleted takes the line of each page the resolution deletes off its
// curated index, as concept_delete does, and returns what it did. An index with an uncommitted edit of its own is left alone.
func unlistDeleted(ctx requestContext, k *kb.KB, resolved []kb.Conflict, kept []string, write func(rel, content string) error) (notes []string) {
	for _, c := range resolved {
		// The page, not the entry's path: an expanded one lives elsewhere.
		if _, err := k.ReadConcept(okf.ConceptID(c.ConceptID)); c.Kind != "" || err == nil {
			continue
		}
		mapName, ok := conceptMapName(c.ConceptID)
		if !ok {
			continue
		}
		rel, err := filepath.Rel(k.Root, filepath.Join(k.DataRoot(), filepath.FromSlash(mapName), "index.md"))
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		tracked, err := gitx.TrackedPaths(k.Root, rel)
		if _, serr := os.Lstat(filepath.Join(k.Root, filepath.FromSlash(rel))); serr == nil && (err != nil || !tracked[rel]) {
			notes = append(notes, fmt.Sprintf("curated index %s/index.md is not tracked by git and was not touched", mapName))
			continue
		}
		if slices.Contains(kept, rel) {
			notes = append(notes, fmt.Sprintf("curated index %s/index.md has an uncommitted edit and was not touched", mapName))
			continue
		}
		if note := dropDeletedEntry(ctx, k, c.ConceptID, func(content string) error { return write(rel, content) }); note != "" {
			notes = append(notes, note)
		}
	}
	return notes
}

// uncoveredConflictsResult registers what the merge conflicted on beyond the
// registry (a git too old to tell at sync time) and says what is still open.
// What no entry can express is the operator's to merge.
func uncoveredConflictsResult(ctx requestContext, k *kb.KB, conceptID, strategy string, u *kb.ErrUncoveredConflicts) ToolResult {
	before, err := k.ListConflicts()
	if err != nil {
		return errorResult("git_conflict_resolve: " + err.Error())
	}
	known := map[string]bool{}
	for _, c := range before {
		known[c.ConceptID] = true
	}
	var files []string
	for _, f := range u.Files {
		id, ok := kb.GitPathToConceptID(f)
		if !ok {
			id = expandedID(f)
		}
		// A second path of a registered page would replace its entry.
		if !known[id] && k.CanRegisterConflict(f, u.LocalSHA, u.RemoteSHA) {
			files = append(files, f)
		}
	}
	registerConflicts(k, &gitx.RebaseConflictError{LocalSHA: u.LocalSHA, RemoteSHA: u.RemoteSHA, Branch: u.Branch}, files)
	after, err := k.ListConflicts()
	if err != nil {
		return errorResult("git_conflict_resolve: " + err.Error())
	}
	if len(after) == len(before) {
		// The operator's merge must not be refused over the server's marker.
		if err := k.DropDegradedMarkers(); err != nil {
			return errorResult("git_conflict_resolve: " + err.Error())
		}
		return errorResult(fmt.Sprintf("git_conflict_resolve: nothing was merged: the merge also conflicts on %s, "+
			"which no conflict entry can express (a rename or a file/directory conflict). The operator, in the server's clone: "+
			"`git merge %s` (should git refuse over local changes to a conflicted page, they are the server's degraded marker: "+
			"`git checkout -- <file>` first), resolve, `git commit`; the next write then drops these conflicts.",
			visibleList(ctx, k, u.Files), u.RemoteSHA))
	}
	var added []string
	for _, c := range after[len(before):] {
		added = append(added, c.Path)
	}
	res := pendingConflictsResult(k, conceptID, strategy)
	res.Content[0].Text = fmt.Sprintf("Nothing is merged yet: the merge also conflicts on %d more file(s), now registered: %s. ",
		len(added), visibleList(ctx, k, added)) + res.Content[0].Text
	return res
}

// visibleList names the paths the caller can see and counts the others.
func visibleList(ctx requestContext, k *kb.KB, paths []string) string {
	guard := newHistoryGuard(ctx, k)
	var shown []string
	for _, f := range paths {
		if guard == nil || guard.pathVisible("HEAD", f, "M") {
			shown = append(shown, f)
		}
	}
	hidden := len(paths) - len(shown)
	if hidden == 0 {
		return strings.Join(shown, ", ")
	}
	return strings.TrimSpace(fmt.Sprintf("%s (%d file(s) outside what this caller can see)", strings.Join(shown, ", "), hidden))
}

// resolvedFindings is the findings block of a finished resolution, on the pages
// it resolved; "" when there is none. Nothing is repaired: the merge is
// committed already.
func resolvedFindings(ctx requestContext, k *kb.KB, conflicts []kb.Conflict) string {
	var written, gone []string
	for _, c := range conflicts {
		if c.Kind != "" {
			continue
		}
		if _, err := k.ReadConcept(okf.ConceptID(c.ConceptID)); err != nil {
			gone = append(gone, c.ConceptID)
		} else {
			written = append(written, c.ConceptID)
		}
	}
	view := newCallerView(ctx, k)
	f := findingsOrNil(view.filter(writeLintFindings(k, written, gone, view)))
	if f == nil {
		return ""
	}
	enc, _ := json.Marshal(f)
	return "\nfindings:\n" + string(enc)
}

// settledConflictResult is the git_conflict_resolve answer for a conflict that
// a later sync ended: nothing is written.
func settledConflictResult(k *kb.KB, conceptID string) ToolResult {
	open, _ := k.ListConflicts()
	if len(open) > 0 && slices.ContainsFunc(k.SettledConflicts(), func(c kb.SettledConflict) bool { return c.ConceptID == conceptID && c.Unmerged }) {
		return textResult(fmt.Sprintf("%q no longer conflicts with the remote, so your resolution was not applied: "+
			"git merges its two sides when the other conflicts are resolved.", conceptID) + droppedNotes(k, conceptID))
	}
	return textResult(fmt.Sprintf("The conflict on %q is over: a later sync joined the two versions, "+
		"so nothing was merged and your resolution was not applied. Read it as it is now; change it with a normal write.", conceptID) +
		droppedNotes(k, conceptID))
}

// droppedNotes names every recorded resolution that was not applied, except the
// one of the page the answer already speaks of: those still in the registry and
// those whose conflict a sync settled. Never the resolution's text.
func droppedNotes(k *kb.KB, except string) string {
	notes := ""
	conflicts, _ := k.ListConflicts()
	for _, c := range conflicts {
		if c.ResolutionDropped && c.ConceptID != except {
			notes += " " + droppedResolutionNote(c.ConceptID)
		}
	}
	for _, c := range k.SettledConflicts() {
		if c.NotApplied && c.ConceptID != except {
			why := "a later sync settled its conflict"
			if c.Unmerged {
				why = "it no longer conflicts with the remote"
			}
			notes += fmt.Sprintf(" The resolution recorded for %q was not applied: %s.", c.ConceptID, why)
		}
	}
	return notes
}

// notPushedNote says that commits are waiting for a push, with the sync
// status's reason when it has one (a protected branch is not cured by retrying).
func notPushedNote(ctx requestContext, k *kb.KB) string {
	if !k.NotPushed() {
		return ""
	}
	note := " It is committed here but not pushed yet."
	if s := k.GitStatusSnapshot(); (s.State == "failed" || s.State == "degraded") && s.LastError != "" {
		note += " Last sync error: " + statusError(ctx, k, s)
	}
	return note
}

// pendingConflictsResult is the git_conflict_resolve answer that merged
// nothing: how many conflicts are pending, and which lost their resolution.
func pendingConflictsResult(k *kb.KB, conceptID, strategy string) ToolResult {
	conflicts, err := k.ListConflicts()
	if err != nil {
		return errorResult("git_conflict_resolve: " + err.Error())
	}
	pending := 0
	// What became of this call's own resolution: the sync before the merge may
	// have dropped it, or the whole entry.
	own := fmt.Sprintf("%q no longer conflicts with the remote, so your resolution was not applied.", conceptID)
	for _, c := range conflicts {
		if c.ResolutionStrategy == "" {
			pending++
		}
		if c.ConceptID != conceptID {
			continue
		}
		if c.ResolutionStrategy != "" {
			own = fmt.Sprintf("Resolution recorded for %q (strategy=%s).", conceptID, strategy)
		} else {
			own = droppedResolutionNote(conceptID)
		}
	}
	return textResult(fmt.Sprintf("%s %d conflict(s) still pending; resolve them to finalize.%s",
		own, pending, droppedNotes(k, conceptID)))
}

// droppedResolutionNote tells the caller why an already resolved page is
// pending again.
func droppedResolutionNote(conceptID string) string {
	return fmt.Sprintf("The resolution recorded for %q was dropped because one of its versions changed: read it and resolve it again.", conceptID)
}

// deletedSideNote says what each strategy does when one side deleted the file.
func deletedSideNote(side string) string {
	if side == "local" {
		return "Deleted in the local version, changed in the remote one: ours deletes it, theirs keeps the remote version."
	}
	return "Deleted in the remote version, changed in the local one: theirs deletes it, ours keeps the local version."
}

// reservedConflictGuidance is the conflicts_list guidance for a reserved file
// the server could not reconcile by itself (D311).
func reservedConflictGuidance(c kb.Conflict) string {
	strategies := "theirs (remote) or ours (local)"
	what := "Reserved file"
	if c.Kind == kb.ConflictKindArtifact {
		what = "Artifact or asset file"
	} else if b := filepath.Base(c.Path); b == "log.md" || b == "index.md" {
		strategies = "union (keeps both sides' entries), theirs (remote) or ours (local)"
	}
	return what + ", not a concept: resolve it with git_conflict_resolve, concept_id " + c.Path +
		", strategy " + strategies + "."
}

// reservedStrategyError rejects a strategy that does not fit the registered
// conflict: union is only for a reserved log.md or index.md, and a reserved file takes no
// edit (it is generated or append-only). Empty when the strategy fits, or when
// no conflict is registered (RecordResolution reports that).
func reservedStrategyError(k *kb.KB, conceptID, strategy string) string {
	conflicts, err := k.ListConflicts()
	if err != nil {
		return ""
	}
	for _, c := range conflicts {
		if c.ConceptID != conceptID {
			continue
		}
		reserved := c.Kind == kb.ConflictKindReserved
		switch {
		case strategy == "union" && (!reserved || (filepath.Base(c.Path) != "log.md" && filepath.Base(c.Path) != "index.md")):
			if c.IsPathConflict() {
				return "strategy 'union' applies only to a reserved log.md or index.md conflict (use ours|theirs)"
			}
			return "strategy 'union' applies only to a reserved log.md or index.md conflict (use ours|theirs|edit)"
		case strategy == "edit" && c.IsPathConflict():
			return "strategy 'edit' does not apply to a reserved or artifact file (use union|ours|theirs for log.md and index.md, ours|theirs otherwise)"
		}
		return ""
	}
	return ""
}

// usageSummary is kb_status's `usage` section (D326). scanner_enabled is true
// once any client has reported: the scan is client-side and the server cannot
// see whether one is switched off, only that nothing has arrived — in which
// case no_data is true and every count would be a guess, so none is given.
// no_report_since is the process start (D333): the store is local state, and
// on an ephemeral data dir a restart empties it, so "nothing since the server
// started a minute ago" must not read as "no client ever reported".
func usageSummary(k *kb.KB, now time.Time) map[string]interface{} {
	entries, err := k.LoadUsage()
	if err != nil || len(entries) == 0 {
		return map[string]interface{}{"scanner_enabled": false, "no_data": true, "no_report_since": processStartedAt}
	}
	supported, partial, unsupported := contract.UsageProviders()
	usage := kb.SummarizeUsage(entries)
	counts := map[string]int{}
	pol := k.Policy()
	staleDays := pol.UsageStale()
	for _, a := range lint.UsageArtifacts(k) {
		u, seen := usage[kb.UsageKey(a.Kind, a.Name)]
		counts[lint.UsageState(u, seen, staleDays, now)]++
	}
	return map[string]interface{}{
		"scanner_enabled":       true,
		"supported_providers":   supported,
		"partial_providers":     partial,
		"unsupported_providers": unsupported,
		// catalogue-only artifacts count as never used: a Codex load proves
		// availability, not use.
		"artifacts_never_used": counts[lint.UsageNever] + counts[lint.UsageCatalog],
		"artifacts_stale":      counts[lint.UsageStale],
		"artifacts_active":     counts[lint.UsageActive],
		"stale_threshold_days": staleDays,
	}
}
