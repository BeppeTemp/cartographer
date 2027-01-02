package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	gopath "path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// --- concept_write ---

func toolConceptWrite(k *kb.KB, sim *similarFinder, facts *factFinder) Tool {
	return Tool{
		Name:        "concept_write",
		Description: "Creates or updates a concept from frontmatter (YAML map, type required) and a markdown body. if_match (content hash) gives optimistic concurrency: stale_write if changed. index_entry (creation only) adds it to the map's curated index. Returns content_hash and structural findings too (links, orphan, index): fix them. Over an existing page, a body losing half its bytes or a ## section is refused (degraded_rewrite); force: true lets it through.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id", "frontmatter", "body"],
			"properties": {
				"id": {
					"type": "string"
				},
				"frontmatter": {
					"type": "object",
					"description": "Map; type required"
				},
				"body": {
					"type": "string"
				},
				"if_match": {
					"type": "string",
					"description": "Optional content hash"
				},
				"index_entry": {
					"type": "boolean"
				},
				"force": {
					"type": "boolean",
					"description": "Waives degraded_rewrite only"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID          string                 `json:"id"`
				Frontmatter map[string]interface{} `json:"frontmatter"`
				Body        string                 `json:"body"`
				IfMatch     string                 `json:"if_match"`
				IndexEntry  bool                   `json:"index_entry"`
				Force       bool                   `json:"force"`
			}
			if err := unmarshalKeepNumbers(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}
			if params.Frontmatter == nil {
				return errorResult("'frontmatter' is required"), nil
			}
			if res, bad := reservedIDRefusal(k, "concept_write", params.ID); bad {
				return res, nil
			}
			if err := rejectToolParamKeys(params.Frontmatter, false); err != nil {
				return errorResult("concept_write: " + relPathErr(err, k.Root)), nil
			}

			// Build a structured Frontmatter from a JSON map.
			fm, err := okf.ParseFrontmatter("")
			if err != nil {
				return errorResult("internal frontmatter error: " + err.Error()), nil
			}
			if err := applyFrontmatterMap(fm, params.Frontmatter); err != nil {
				return errorResult("concept_write: " + relPathErr(err, k.Root)), nil
			}

			isNew := conceptIsNew(k, params.ID)
			// index_entry is creation only, as in concept_new (D714, D1099):
			// refused before anything is written. An id that cannot be read
			// (non-canonical) is not "an existing concept": the write below
			// answers with its invalid-id error, as it does without index_entry.
			var indexPlan pendingIndexEntry
			if params.IndexEntry {
				if cerr := k.CheckNewConceptID(okf.ConceptID(params.ID)); cerr != nil {
					return errorResult(fmt.Sprintf("concept_write %q: %v", params.ID, relPathErr(cerr, k.Root))), nil
				}
				if _, rerr := k.ReadConcept(okf.ConceptID(params.ID)); rerr != nil && !errors.Is(rerr, okf.ErrNotFound) {
					return errorResult(fmt.Sprintf("concept_write %q: %v", params.ID, relPathErr(rerr, k.Root))), nil
				}
				if !isNew || params.IfMatch != "" {
					return errorResult(fmt.Sprintf("concept_write %q: 'index_entry' applies only to a creation", params.ID)), nil
				}
				var planErr error
				if indexPlan, planErr = planIndexEntry(k, params.ID); planErr != nil {
					return errorResult(fmt.Sprintf("concept_write %q: %v", params.ID, planErr)), nil
				}
			}
			prev := ""
			if !isNew {
				if existing, rerr := k.ReadConcept(okf.ConceptID(params.ID)); rerr == nil {
					prev = existing.Body
					// Take from the existing page, key by key, how each value
					// was written, so a page read and written back whole keeps
					// "priority: 3" unquoted (AC-no-lost-data-17).
					if oldFm, perr := okf.ParseFrontmatter(existing.FrontmatterRaw); perr == nil {
						fm.CarryWritingFormFrom(oldFm)
					}
					// A stale if_match is left to stale_write below, which must stay the answer.
					if !params.Force && (params.IfMatch == "" || params.IfMatch == existing.ContentHash) {
						if d, bad := checkDegradedRewrite(k, existing, params.Body); bad {
							return errorResult(degradedRewriteError(fmt.Sprintf("concept_write %q", params.ID), d)), nil
						}
					}
				}
			}
			newHash, err := writeConceptAndLog(k, "concept_write", params.ID, fm, params.Body, params.IfMatch)
			if err != nil {
				if errors.Is(err, okf.ErrStaleWrite) {
					return errorResult("stale_write: " + err.Error() + staleConceptSuffix(ctx, k, params.ID)), nil
				}
				return errorResult(flatParentRefusal(ctx, k, err, fmt.Sprintf("concept_write %q: %v", params.ID, relPathErr(err, k.Root)))), nil
			}

			result := map[string]interface{}{
				"id":           params.ID,
				"content_hash": newHash,
			}
			if params.IndexEntry {
				// Before repairWritten and the write gate, which judge the index
				// as edited. A failure after the write is a note, as in
				// concept_new.
				if err := applyIndexEntries(k, []pendingIndexEntry{indexPlan}); err != nil {
					indexPlan.note = fmt.Sprintf("curated index %s/index.md: %v", indexPlan.mapName, err)
				}
				result["curated_indexes"] = indexEntryNotes([]pendingIndexEntry{indexPlan})
			}
			view := newCallerView(ctx, k)
			findings, repaired, hashes := repairWritten(k, []string{params.ID}, nil, view)
			findings = withFacts(findings, facts, ctx, params.ID, prev, newFactBudget())
			result["findings"] = findingsOrEmpty(findings)
			applyRepairResult(result, params.ID, repaired, hashes)
			if isNew {
				if similar := sim.find(ctx, params.ID, frontmatterTitle(k, params.ID)); len(similar) > 0 {
					result["similar"] = similar
				}
			}
			return jsonResult(result), nil
		},
	}
}

// --- concept_new ---

// toolConceptNew creates a concept from a KB-owned template. Unlike
// concept_write it is deliberately create-only: rendering is a one-shot,
// literal substitution and never carries if_match overwrite semantics.
func toolConceptNew(k *kb.KB, sim *similarFinder, facts *factFinder) Tool {
	return Tool{
		Name:        "concept_new",
		Description: "Creates a concept from a KB template (template_list) and records it as its shape. Refuses an existing id. index_entry adds it to the map's curated index. Returns findings.",
		InputSchema: json.RawMessage(`{
			"type":"object", "required":["template", "id"],
			"properties": {
				"template":{"type":"string"},
				"id":{"type":"string"},
				"index_entry":{"type":"boolean"},
				"vars":{"type":"object","additionalProperties":{"type":["string","array"],"items":{"type":"string"}}}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Template   string                     `json:"template"`
				ID         string                     `json:"id"`
				IndexEntry bool                       `json:"index_entry"`
				Vars       map[string]json.RawMessage `json:"vars"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			scalars, lists, err := splitTemplateVars(params.Vars)
			if err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.Template == "" {
				return errorResult("'template' is required"), nil
			}
			if res, bad := reservedIDRefusal(k, "concept_new", params.ID); bad {
				return res, nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}
			id, err := okf.PathToID(params.ID + ".md")
			if err != nil || string(id) != params.ID {
				return errorResult(fmt.Sprintf("concept_new %q: invalid ConceptID (use kebab-case path segments)", params.ID)), nil
			}
			segments := strings.Split(params.ID, "/")
			if !strings.HasPrefix(params.ID, "services/") && len(segments) > 3 {
				return errorResult(fmt.Sprintf("concept_new %q: invalid ConceptID: concept depth exceeds the max of 3 segments", params.ID)), nil
			}
			var indexPlan pendingIndexEntry
			if params.IndexEntry {
				if cerr := k.CheckNewConceptID(id); cerr != nil {
					return errorResult(fmt.Sprintf("concept_new %q: %v", params.ID, relPathErr(cerr, k.Root))), nil
				}
				var planErr error
				if indexPlan, planErr = planIndexEntry(k, params.ID); planErr != nil {
					return errorResult(fmt.Sprintf("concept_new %q: %v", params.ID, planErr)), nil
				}
			}
			if _, err := k.ReadConcept(id); err == nil {
				return errorResult(fmt.Sprintf("concept_new %q: already exists — use concept_write or concept_patch to update it", params.ID)), nil
			} else if !errors.Is(err, okf.ErrNotFound) {
				return errorResult(fmt.Sprintf("concept_new %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}

			info, err := classifyArtifactPath("templates/" + params.Template + ".md")
			if err != nil || info.Kind != "template" {
				return errorResult(fmt.Sprintf("concept_new: invalid template %q", params.Template)), nil
			}
			if err := rejectArtifactSymlinks(k.Root, "templates/"+params.Template+".md"); err != nil {
				return errorResult("concept_new: " + relPathErr(err, k.Root)), nil
			}
			path, err := k.ResolveRootPath("templates/" + params.Template + ".md")
			if err != nil {
				return errorResult("concept_new: " + relPathErr(err, k.Root)), nil
			}
			content, err := os.ReadFile(path)
			if os.IsNotExist(err) {
				available, listErr := listTemplateSlugs(k)
				if listErr != nil {
					return errorResult("concept_new: " + listErr.Error()), nil
				}
				slugs := available
				if len(slugs) == 0 {
					return errorResult(fmt.Sprintf("concept_new: template %q not found: this KB has no template yet; write the page with concept_write, or add a template with artifact_write under templates/", params.Template)), nil
				}
				truncated := len(slugs) > 20
				if truncated {
					slugs = slugs[:20]
				}
				return errorResult(fmt.Sprintf("concept_new: template %q not found; available templates: %s; truncated:%t", params.Template, strings.Join(slugs, ", "), truncated)), nil
			}
			if err != nil {
				return errorResult(fmt.Sprintf("concept_new: read template %q: %v", params.Template, relPathErr(err, k.Root))), nil
			}
			fm, body, wanted, err := validateTemplateArtifact(content)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_new: template %q is invalid: %v", params.Template, err)), nil
			}
			// The template's schema describes the template, not the page (D352);
			// the page records which template it follows instead.
			for _, key := range fm.Keys() {
				if strings.HasPrefix(key, kb.TemplateMetaPrefix) {
					fm.Delete(key)
				}
			}
			provided := make([]string, 0, len(params.Vars)+1)
			for name := range params.Vars {
				provided = append(provided, name)
			}
			// The one variable with a default: the day of the creation, UTC.
			// An explicit value, string or list, always wins.
			if _, given := params.Vars["timestamp"]; !given && slices.Contains(wanted, "timestamp") {
				scalars["timestamp"] = lint.Now().UTC().Format("2006-01-02")
				provided = append(provided, "timestamp")
			}
			sort.Strings(provided)
			missing, extra := templateVariableDiff(wanted, provided)
			if len(missing) > 0 {
				return errorResult("concept_new: missing template vars: " + strings.Join(missing, ", ")), nil
			}
			if len(extra) > 0 {
				return errorResult("concept_new: unexpected template vars: " + strings.Join(extra, ", ")), nil
			}
			for _, key := range fm.Keys() {
				value, _ := fm.Get(key)
				where := fmt.Sprintf("frontmatter %q", key)
				switch v := value.(type) {
				case string:
					if items, ok := wholeListVar(v, lists); ok {
						fm.Set(key, append([]string{}, items...))
						continue
					}
					if err := refuseListVar(v, lists, where); err != nil {
						return errorResult(err.Error()), nil
					}
					fm.Set(key, renderTemplateText(v, scalars))
				case []string:
					rendered := make([]string, 0, len(v))
					for _, item := range v {
						if items, ok := wholeListVar(item, lists); ok {
							rendered = append(rendered, items...)
							continue
						}
						if err := refuseListVar(item, lists, where); err != nil {
							return errorResult(err.Error()), nil
						}
						rendered = append(rendered, renderTemplateText(item, scalars))
					}
					fm.Set(key, rendered)
				}
			}
			// A template whose sections come from a fenced sample renders that
			// sample (the prose around it is guidance); any other keeps its body.
			body = kb.TemplatePageBody(body)
			if err := refuseListVar(body, lists, "body"); err != nil {
				return errorResult(err.Error()), nil
			}
			body = renderTemplateText(body, scalars)
			for _, key := range fm.Keys() {
				if lint.IsToolParamField(key) {
					return errorResult(fmt.Sprintf("concept_new: template %q: tool_param_field: frontmatter key %q is a tool parameter, not a field — pass it as a top-level argument", params.Template, key)), nil
				}
			}
			// Stamped after rendering, over any shape the template carries: the
			// slug is the one the caller chose. A template outside the map's
			// templates is not refused; the write response carries
			// template_not_allowed (D352).
			fm.Set(kb.ShapeField, params.Template)
			newHash, err := writeConceptAndLog(k, "concept_new", params.ID, fm, body, "")
			if err != nil {
				return errorResult(flatParentRefusal(ctx, k, err, fmt.Sprintf("concept_new %q: %v", params.ID, relPathErr(err, k.Root)))), nil
			}
			result := map[string]interface{}{"id": params.ID, "template": params.Template, "content_hash": newHash}
			if params.IndexEntry {
				// The concept is written: a failure here is a note, not an error
				// (same contract as concept_move's curated_indexes, D714).
				if err := applyIndexEntries(k, []pendingIndexEntry{indexPlan}); err != nil {
					indexPlan.note = fmt.Sprintf("curated index %s/index.md: %v", indexPlan.mapName, err)
				}
				result["curated_indexes"] = indexEntryNotes([]pendingIndexEntry{indexPlan})
			}
			view := newCallerView(ctx, k)
			findings, repaired, hashes := repairWritten(k, []string{params.ID}, nil, view)
			findings = withFacts(findings, facts, ctx, params.ID, "", newFactBudget())
			result["findings"] = findingsOrEmpty(findings)
			applyRepairResult(result, params.ID, repaired, hashes)
			if similar := sim.find(ctx, params.ID, frontmatterTitle(k, params.ID)); len(similar) > 0 {
				result["similar"] = similar
			}
			return jsonResult(result), nil
		},
	}
}

// splitTemplateVars sorts the raw vars into string and list-of-strings values;
// anything else (number, null, object, a non-string list item) is an error.
func splitTemplateVars(raw map[string]json.RawMessage) (map[string]string, map[string][]string, error) {
	scalars := map[string]string{}
	lists := map[string][]string{}
	for name, msg := range raw {
		bad := fmt.Errorf("vars[%q] must be a string or a list of strings", name)
		trimmed := bytes.TrimSpace(msg)
		if len(trimmed) == 0 {
			return nil, nil, bad
		}
		switch trimmed[0] {
		case '"':
			var v string
			if err := json.Unmarshal(trimmed, &v); err != nil {
				return nil, nil, bad
			}
			scalars[name] = v
		case '[':
			var v []*string
			if err := json.Unmarshal(trimmed, &v); err != nil {
				return nil, nil, bad
			}
			items := make([]string, len(v))
			for i, item := range v {
				if item == nil {
					return nil, nil, bad
				}
				items[i] = *item
			}
			lists[name] = items
		default:
			return nil, nil, bad
		}
	}
	return scalars, lists, nil
}

// wholeListVar reports the items of a list var when text is exactly its
// placeholder: the only position with one unambiguous YAML rendering (D715).
func wholeListVar(text string, lists map[string][]string) (items []string, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "{{") || !strings.HasSuffix(text, "}}") {
		return nil, false
	}
	items, ok = lists[text[2:len(text)-2]]
	return items, ok
}

// refuseListVar errors when text references a list var anywhere but as a
// whole value; no separator is invented. Names come from validateTemplateText
// (the template is already validated, so it cannot fail).
func refuseListVar(text string, lists map[string][]string, where string) error {
	if len(lists) == 0 {
		return nil
	}
	names, _ := validateTemplateText(text)
	for _, name := range names {
		if _, isList := lists[name]; isList {
			return fmt.Errorf("concept_new: template var %q is a list but the template uses it outside a whole frontmatter value (%s)", name, where)
		}
	}
	return nil
}

func templateVariableDiff(wanted, provided []string) (missing, extra []string) {
	wantedSet := make(map[string]bool, len(wanted))
	providedSet := make(map[string]bool, len(provided))
	for _, name := range wanted {
		wantedSet[name] = true
	}
	for _, name := range provided {
		providedSet[name] = true
	}
	for _, name := range wanted {
		if !providedSet[name] {
			missing = append(missing, name)
		}
	}
	for _, name := range provided {
		if !wantedSet[name] {
			extra = append(extra, name)
		}
	}
	return missing, extra
}

// renderTemplateText scans only the source template, so values containing $,
// {{other}}, colons or newlines are inserted literally and never reinterpreted.
func renderTemplateText(source string, vars map[string]string) string {
	var rendered strings.Builder
	for pos := 0; pos < len(source); {
		open := strings.Index(source[pos:], "{{")
		if open < 0 {
			rendered.WriteString(source[pos:])
			break
		}
		open += pos
		rendered.WriteString(source[pos:open])
		start := open + 2
		end := strings.Index(source[start:], "}}")
		// The template was validated before this call, so an absent close is
		// unreachable; retaining the source is a defensive fail-closed fallback.
		if end < 0 {
			rendered.WriteString(source[open:])
			break
		}
		end += start
		rendered.WriteString(vars[source[start:end]])
		pos = end + 2
	}
	return rendered.String()
}

// applyFrontmatterMap shallow-applies a JSON-decoded frontmatter map onto fm,
// converting each value to the string/[]string forms okf.Frontmatter expects.
// A JSON null value unsets the key (D88): fm.Delete(key), rather than setting
// it to a literal nil value. Reserved/managed keys (e.g. "type") keep their
// existing protection downstream in kb.WriteConcept, which still fails the
// write if the required field ends up missing.
// Shared by concept_write (full frontmatter) and concept_patch (optional
// partial frontmatter merge, D70).
//
// A value that came from JSON as a number or boolean is marked so it is written
// unquoted, preserving the original type information; list items follow the same
// rule, per item.
func applyFrontmatterMap(fm *okf.Frontmatter, m map[string]interface{}) error {
	// Refuse and format everything before touching fm (D1313).
	set := map[string]interface{}{}
	unquoted := map[string]bool{}    // keys that came as JSON numbers/booleans
	listMarks := map[string][]bool{} // per-item marks of list keys
	var unset []string
	for _, key := range sortedKeys(m) {
		switch v := m[key].(type) {
		case nil:
			unset = append(unset, key)
		case string:
			set[key] = v
		case []interface{}:
			ss := make([]string, len(v))
			marks := make([]bool, len(v))
			anyMark := false
			for i, item := range v {
				str, err := frontmatterScalar(key, item)
				if err != nil {
					return err
				}
				ss[i] = str
				switch item.(type) {
				case bool, float64, json.Number:
					// An item the JSON sent as a number or boolean: keep it bare.
					marks[i] = true
					anyMark = true
				}
			}
			set[key] = ss
			if anyMark {
				listMarks[key] = marks
			}
		case bool, float64, json.Number:
			// A JSON number or boolean: mark it for unquoted writing.
			str, err := frontmatterScalar(key, v)
			if err != nil {
				return err
			}
			set[key] = str
			unquoted[key] = true
		default:
			str, err := frontmatterScalar(key, v)
			if err != nil {
				return err
			}
			set[key] = str
		}
	}
	for _, key := range unset {
		fm.Delete(key)
	}
	for key, v := range set {
		fm.Set(key, v)
		if unquoted[key] {
			fm.MarkUnquoted(key)
		}
		if marks, ok := listMarks[key]; ok {
			fm.MarkListUnquoted(key, marks)
		}
	}
	return nil
}

// unmarshalKeepNumbers is json.Unmarshal with UseNumber: a number inside an
// interface{} value (the frontmatter maps) arrives as the json.Number holding
// the text as sent, not as a float64 that rounds 9007199254740993 and rewrites
// 1.10 as 1.1. Typed fields of the same struct decode as before.
func unmarshalKeepNumbers(data []byte, v interface{}) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	// Like json.Unmarshal: anything but whitespace after the value is an error.
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("invalid character after top-level value")
	}
	return nil
}

// frontmatterScalar renders one JSON scalar (a value or a list item) as the
// string okf stores. null, maps and lists are refused; no %v (D1313).
func frontmatterScalar(key string, v interface{}) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case bool:
		return strconv.FormatBool(x), nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case json.Number:
		return x.String(), nil
	case nil:
		return "", fmt.Errorf("%w: key %q: a null list item is not supported; remove it or use a string", okf.ErrNestedFrontmatter, key)
	default:
		return "", nestedFrontmatterError(key)
	}
}

func nestedFrontmatterError(key string) error {
	return fmt.Errorf("%w: key %q: nested values (a map, or a list holding a map or a list) are not supported; flatten the keys or put the structure in the body", okf.ErrNestedFrontmatter, key)
}

// writeConceptAndLog writes a concept via k.WriteConcept and appends its
// log.md line. Shared write-path for concept_write, concept_new and
// concept_patch (D70). It does no index work: the next search reconciles the
// indexes with the files (D245). logPrefix labels the log.md entry.
func writeConceptAndLog(k *kb.KB, logPrefix string, id string, fm *okf.Frontmatter, body string, ifMatch string) (string, error) {
	if err := introducedTypeViolation(k, id, fm); err != nil {
		return "", err
	}
	newHash, err := k.WriteConcept(okf.ConceptID(id), fm, body, ifMatch)
	if err != nil {
		return "", err
	}

	_ = k.AppendLog(logPrefix+": "+id, time.Now())
	return newHash, nil
}

// --- concept_patch ---

// patchEditItem is a single old_string/new_string replacement, used both for
// the batch "edits" array and (conceptually) for the single top-level
// old_string/new_string/replace_all form (WP1, D76).
type patchEditItem struct {
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
}

// applyPatchEdit applies a single old_string/new_string replacement to body
// with Edit-tool semantics: old_string must match exactly once unless
// replaceAll is set, in which case every occurrence is replaced. Returns the
// resulting body and the number of replacements performed. Shared by the
// single-edit and batch ("edits") forms of concept_patch (D76 WP1) so the
// old_string_not_found/old_string_ambiguous logic is not duplicated.
func applyPatchEdit(body, oldString, newString string, replaceAll bool) (newBody string, replacements int, err error) {
	count := strings.Count(body, oldString)
	if count == 0 {
		return "", 0, errors.New("old_string_not_found: no match for old_string" + closestLineHint(body, oldString))
	}
	if count > 1 && !replaceAll {
		return "", 0, errors.New(ambiguousHint(body, oldString, count))
	}
	if replaceAll {
		return strings.ReplaceAll(body, oldString, newString), count, nil
	}
	return strings.Replace(body, oldString, newString, 1), 1, nil
}

func toolConceptPatch(k *kb.KB, facts *factFinder) Tool {
	return Tool{
		Name: "concept_patch",
		Description: "Edit-style patch of a concept body: old_string/new_string/replace_all, or an edits array applied atomically in order. if_match required (stale_write). frontmatter is shallow-merged and may be the only change; frontmatter_append/frontmatter_remove add or drop list items (idempotent). Returns content_hash, findings. " +
			fmt.Sprintf("Many concepts: concept_batch, up to %d operations in one commit.", conceptBatchMaxOps),
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id", "if_match"],
			"properties": {
				"id": {
					"type": "string"
				},
				"old_string": {
					"type": "string",
					"description": "Exact text to find (single form)"
				},
				"new_string": {
					"type": "string"
				},
				"replace_all": {
					"type": "boolean",
					"description": "Replace every match; default: must match once"
				},
				"edits": {
					"type": "array",
					"description": "Batch form; exclusive with the single form",
					"items": {
						"type": "object",
						"required": ["old_string", "new_string"],
						"properties": {
							"old_string": {"type": "string"},
							"new_string": {"type": "string"},
							"replace_all": {"type": "boolean"}
						}
					}
				},
				"if_match": {
					"type": "string"
				},
				"frontmatter": {
					"type": "object",
					"description": "Keys to shallow-merge; null removes a key"
				},
				"frontmatter_append": {
					"type": "object"
				},
				"frontmatter_remove": {
					"type": "object"
				},
				"unset": {
					"type": "array",
					"items": {"type": "string"},
					"description": "Frontmatter keys to remove (same as a null value)"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID          string                 `json:"id"`
				OldString   string                 `json:"old_string"`
				NewString   string                 `json:"new_string"`
				ReplaceAll  bool                   `json:"replace_all"`
				Edits       []patchEditItem        `json:"edits"`
				IfMatch     string                 `json:"if_match"`
				Frontmatter map[string]interface{} `json:"frontmatter"`
				FMAppend    map[string]interface{} `json:"frontmatter_append"`
				FMRemove    map[string]interface{} `json:"frontmatter_remove"`
				Unset       []string               `json:"unset"`
			}
			if err := unmarshalKeepNumbers(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}
			if params.IfMatch == "" {
				return errorResult(ifMatchRequiredMsg), nil
			}

			// 'edits' presence is checked on the raw JSON (not len(params.Edits))
			// so that an explicit "edits": [] is distinguished from an absent
			// 'edits' key and reported as "cannot be empty" rather than silently
			// falling back to the single-edit form.
			var rawKeys map[string]json.RawMessage
			_ = json.Unmarshal(args, &rawKeys)
			_, hasEdits := rawKeys["edits"]
			hasSingle := params.OldString != "" || params.NewString != "" || params.ReplaceAll
			if err := checkEditFields(fmt.Sprintf("concept_patch %q", params.ID), rawKeys["edits"]); err != nil {
				return errorResult(err.Error()), nil
			}

			if hasEdits && hasSingle {
				return errorResult("'edits' is mutually exclusive with top-level 'old_string'/'new_string'/'replace_all'"), nil
			}
			// A frontmatter-only patch (no body edit) is legitimate: setting a
			// missing title or fixing a type should not need a fake no-op edit
			// or a full concept_write of a body the caller did not touch (#321).
			pfm := patchFrontmatter{Merge: params.Frontmatter, Append: params.FMAppend, Remove: params.FMRemove, Unset: params.Unset}
			hasFM := pfm.any()
			if !hasEdits && !hasSingle && !hasFM {
				return errorResult("'old_string' is required (or provide 'edits' for a batch of edits, or 'frontmatter'/'frontmatter_append'/'frontmatter_remove'/'unset' alone)"), nil
			}
			if hasEdits && len(params.Edits) == 0 && !hasFM {
				return errorResult("'edits' cannot be empty"), nil
			}
			if hasSingle && params.OldString == "" {
				return errorResult("'old_string' is required"), nil
			}

			if res, bad := reservedIDRefusal(k, "concept_patch", params.ID); bad {
				return res, nil
			}
			data, err := k.ReadConcept(okf.ConceptID(params.ID))
			if err != nil {
				if errors.Is(err, okf.ErrNotFound) {
					return errorResult(fmt.Sprintf("concept_patch %q: not found", params.ID)), nil
				}
				return errorResult(fmt.Sprintf("concept_patch %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}

			// The hash is compared before any edit is matched: a concept that
			// changed since if_match is a stale_write (re-read it), not an
			// old_string_not_found against content the caller never saw.
			if data.ContentHash != params.IfMatch {
				return errorResult("stale_write: " + okf.ErrStaleWrite.Error() + staleConceptSuffix(ctx, k, params.ID)), nil
			}

			// Apply every edit in memory first (sequentially, each seeing the
			// previous edit's result): nothing is written until all edits
			// succeed, so a failure mid-batch leaves the concept untouched.
			body := data.Body
			replacements := 0
			var editMatches []int
			if hasEdits {
				for i, e := range params.Edits {
					if e.OldString == "" {
						return errorResult(fmt.Sprintf("edit %d of %d: 'old_string' is required", i+1, len(params.Edits))), nil
					}
					newBody, n, err := applyPatchEdit(body, e.OldString, e.NewString, e.ReplaceAll)
					if err != nil {
						// applyPatchEdit does not know its index: the chain clause is added here.
						return errorResult(fmt.Sprintf("edit %d of %d: %v%s", i+1, len(params.Edits), err, editChainNote(i+1))), nil
					}
					body = newBody
					replacements += n
					editMatches = append(editMatches, n)
				}
			} else if hasSingle {
				newBody, n, err := applyPatchEdit(body, params.OldString, params.NewString, params.ReplaceAll)
				if err != nil {
					return errorResult(fmt.Sprintf("%v in %s", err, params.ID)), nil
				}
				body = newBody
				replacements = n
			}

			fm, err := okf.ParseFrontmatter(data.FrontmatterRaw)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_patch: parse frontmatter: %v", err)), nil
			}
			// Merge, append, remove, then unset (which wins) — one helper shared
			// with concept_batch (D342).
			dropped, err := applyPatchFrontmatter(fm, pfm)
			if err != nil {
				return errorResult("concept_patch: " + relPathErr(err, k.Root)), nil
			}

			newHash, err := writeConceptAndLog(k, "concept_patch", params.ID, fm, body, params.IfMatch)
			if err != nil {
				if errors.Is(err, okf.ErrStaleWrite) {
					return errorResult("stale_write: " + err.Error() + staleConceptSuffix(ctx, k, params.ID)), nil
				}
				return errorResult(fmt.Sprintf("concept_patch %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}

			result := map[string]interface{}{
				"id":           params.ID,
				"content_hash": newHash,
				"replacements": replacements,
			}
			if hasEdits && len(editMatches) > 0 {
				result["edit_matches"] = editMatches
			}
			findings, repaired, hashes := repairWritten(k, []string{params.ID}, nil, newCallerView(ctx, k))
			findings = append(findings, droppedFinding(params.ID, dropped)...)
			findings = withFacts(findings, facts, ctx, params.ID, data.Body, newFactBudget())
			result["findings"] = findingsOrEmpty(findings)
			applyRepairResult(result, params.ID, repaired, hashes)
			if hint := gapOutcomeHint(data.FrontmatterRaw, fm); hint != "" {
				result["hints"] = []string{hint}
			}
			return jsonResult(result), nil
		},
	}
}

// gapOutcomeHint is the advice on a synthesis gap that a patch closes without
// saying what the check found; the write is accepted as it is.
func gapOutcomeHint(before string, after *okf.Frontmatter) string {
	old, err := okf.ParseFrontmatter(before)
	if err != nil || !kb.IsContradictionType(after.Type()) {
		return ""
	}
	if origin, _ := after.Get("origin"); origin != "synthesis" {
		return ""
	}
	was, had := old.Get("resolution_status")
	now, has := after.Get("resolution_status")
	if _, done := after.Get("resolution_outcome"); done || !kb.IsOpenResolution(was, had) || kb.IsOpenResolution(now, has) {
		return ""
	}
	return "this synthesis gap is closed with no `resolution_outcome`: set it to `confirmed`, `rejected` or `partial`"
}

// --- index_patch ---

// normalizeIndexPath mirrors kb.curatedIndexRelPath's path normalization
// (trim slashes, "." collapses to root) so index_patch's response reports
// the same canonical path kb.IndexHash/PatchIndex resolved against,
// regardless of how the caller wrote it ("", ".", "entities/").
func normalizeIndexPath(path string) string {
	clean := strings.Trim(filepath.ToSlash(filepath.Clean(strings.ReplaceAll(path, "\\", "/"))), "/")
	if clean == "." {
		clean = ""
	}
	return clean
}

// toolIndexPatch patches the root or a Map/Journal's curated index.md
// (D122 WP2) — the bounded write half of the data plane added in kb.IndexHash/
// kb.PatchIndex (D122 WP1). It reuses applyPatchEdit's Edit-tool semantics
// (single or batch 'edits') verbatim from concept_patch, applied to the raw
// index content instead of a concept body, and never touches the live/SQLite
// concept search indexes: root/Map indexes are curated prose, not indexed
// concepts.
func toolIndexPatch(k *kb.KB) Tool {
	return Tool{
		Name:        "index_patch",
		Description: "Like concept_patch, for the root or a Map/Journal curated index.md (same edit forms; if_match required, from index_get with_hash). An expanded concept's own index.md is refused (expanded_index): use concept_patch. Returns path, content_hash, replacements, findings.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["if_match"],
			"properties": {
				"path": {
					"type": "string",
					"description": "Empty (root) or a Map/Journal name"
				},
				"old_string": {
					"type": "string"
				},
				"new_string": {
					"type": "string"
				},
				"replace_all": {
					"type": "boolean"
				},
				"edits": {
					"type": "array",
					"items": {
						"type": "object",
						"required": ["old_string", "new_string"],
						"properties": {
							"old_string": {"type": "string"},
							"new_string": {"type": "string"},
							"replace_all": {"type": "boolean"}
						}
					}
				},
				"if_match": {
					"type": "string"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Path       string          `json:"path"`
				OldString  string          `json:"old_string"`
				NewString  string          `json:"new_string"`
				ReplaceAll bool            `json:"replace_all"`
				Edits      []patchEditItem `json:"edits"`
				IfMatch    string          `json:"if_match"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.IfMatch == "" {
				return errorResult(ifMatchRequiredMsg), nil
			}

			// Same 'edits' vs top-level mutual-exclusion handling as
			// concept_patch (D76 WP1), applied on the raw JSON so an explicit
			// "edits": [] is distinguished from an absent 'edits' key.
			var rawKeys map[string]json.RawMessage
			_ = json.Unmarshal(args, &rawKeys)
			_, hasEdits := rawKeys["edits"]
			hasSingle := params.OldString != "" || params.NewString != "" || params.ReplaceAll
			if err := checkEditFields(fmt.Sprintf("index_patch %q", params.Path), rawKeys["edits"]); err != nil {
				return errorResult(err.Error()), nil
			}

			if hasEdits && hasSingle {
				return errorResult("'edits' is mutually exclusive with top-level 'old_string'/'new_string'/'replace_all'"), nil
			}
			if !hasEdits && !hasSingle {
				return errorResult("'old_string' is required (or provide 'edits' for a batch of edits)"), nil
			}
			if hasEdits && len(params.Edits) == 0 {
				return errorResult("'edits' cannot be empty"), nil
			}
			if !hasEdits && params.OldString == "" {
				return errorResult("'old_string' is required"), nil
			}

			content, curHash, err := k.IndexHash(params.Path)
			if err != nil {
				return errorResult(fmt.Sprintf("index_patch %q: %v", params.Path, relPathErr(err, k.Root))), nil
			}
			// Compared before any edit is matched, as in concept_patch (#2532);
			// PatchIndex still checks it under the lock.
			if curHash != params.IfMatch {
				return errorResult("stale_write: " + okf.ErrStaleWrite.Error() + staleIndexSuffix(k, params.Path)), nil
			}
			original := content

			// Apply every edit in memory first (sequentially, each seeing the
			// previous edit's result): nothing is written until all edits
			// succeed, so a failure mid-batch leaves the index untouched.
			replacements := 0
			if hasEdits {
				for i, e := range params.Edits {
					if e.OldString == "" {
						return errorResult(fmt.Sprintf("edit %d of %d: 'old_string' is required", i+1, len(params.Edits))), nil
					}
					newContent, n, err := applyPatchEdit(content, e.OldString, e.NewString, e.ReplaceAll)
					if err != nil {
						return errorResult(fmt.Sprintf("edit %d of %d: %v%s", i+1, len(params.Edits), err, editChainNote(i+1))), nil
					}
					content = newContent
					replacements += n
				}
			} else {
				newContent, n, err := applyPatchEdit(content, params.OldString, params.NewString, params.ReplaceAll)
				if err != nil {
					return errorResult(fmt.Sprintf("%v in index %q", err, params.Path)), nil
				}
				content = newContent
				replacements = n
			}

			if msg := generatedBlockEdited(k, normalizeIndexPath(params.Path), original, content); msg != "" {
				return errorResult(msg), nil
			}

			newHash, err := k.PatchIndex(params.Path, params.IfMatch, content)
			if err != nil {
				if errors.Is(err, okf.ErrStaleWrite) {
					return errorResult("stale_write: " + err.Error() + staleIndexSuffix(k, params.Path)), nil
				}
				return errorResult(fmt.Sprintf("index_patch %q: %v", params.Path, relPathErr(err, k.Root))), nil
			}

			normalizedPath := normalizeIndexPath(params.Path)
			logPath := normalizedPath
			if logPath == "" {
				logPath = "(root)"
			}
			_ = k.AppendLog("index_patch: "+logPath, time.Now())

			result := map[string]interface{}{
				"path":         normalizedPath,
				"content_hash": newHash,
				"replacements": replacements,
			}
			// D312: the concepts this patch took out of the index may now be
			// missing from it (index_incomplete).
			if dropped := indexEntriesDropped(k, normalizedPath, original, content); len(dropped) > 0 {
				if f := scopedFindings(k, dropped, "index_incomplete", newCallerView(ctx, k)); f != nil {
					result["findings"] = f
				}
			}
			return jsonResult(result), nil
		},
	}
}

// indexEntriesDropped lists the existing concepts a curated index linked
// before an index_patch and no longer links after it (D312). The root index
// and an index whose map keeps it generated have no entries to lose.
func indexEntriesDropped(k *kb.KB, indexPath, before, after string) []string {
	if indexPath == "" {
		return nil
	}
	linked := func(content string) map[okf.ConceptID]bool {
		_, body, _ := okf.SplitFrontmatter(content)
		set := map[okf.ConceptID]bool{}
		for _, id := range kb.ExtractLinks(body, indexPath+"/index.md", k.AssetExists) {
			set[id] = true
		}
		return set
	}
	now := linked(after)
	var dropped []string
	for id := range linked(before) {
		if now[id] || !conceptExists(k, string(id)) {
			continue
		}
		dropped = append(dropped, string(id))
	}
	sort.Strings(dropped)
	return dropped
}

// moveTargets lists the files a move creates: a flat page's target (and a new
// folder's index.md stub), or every file of an expanded folder at its new
// place but those the source already ignores (a .DS_Store moves along).
// An ignored page the move rewrites is still checked (moveRewrites).
func moveTargets(k *kb.KB, source, target kb.ConceptLocation) ([]string, error) {
	if !source.Expanded {
		files := []string{target.File}
		// map/concept/child in a new folder: WriteConcept stubs its index.md.
		rel, err := filepath.Rel(k.DataRoot(), target.File)
		if err == nil && !strings.HasPrefix(rel, "..") && strings.Count(filepath.ToSlash(rel), "/") == 2 {
			if _, err := os.Stat(filepath.Dir(target.File)); os.IsNotExist(err) {
				files = append(files, filepath.Join(filepath.Dir(target.File), "index.md"))
			}
		}
		return files, nil
	}
	var rels, within []string
	if err := filepath.WalkDir(source.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(k.Root, p)
		if err != nil {
			return err
		}
		inside, err := filepath.Rel(source.Dir, p)
		rels, within = append(rels, filepath.ToSlash(rel)), append(within, inside)
		return err
	}); err != nil {
		return nil, err
	}
	ignored, err := gitx.Uncommittable(k.Root, rels)
	if err != nil && !errors.Is(err, exec.ErrNotFound) {
		// git's output can carry server paths: it stays in the log.
		fmt.Fprintf(os.Stderr, "cartographer: cannot check the ignore rules of the KB: %v\n", err)
		return nil, errors.New("cannot check the git ignore rules (details in the server log); nothing was written")
	}
	skip := make(map[string]bool, len(ignored))
	for _, p := range ignored {
		skip[p.Path] = true
	}
	var files []string
	for i, rel := range rels {
		if !skip[rel] {
			files = append(files, filepath.Join(target.Dir, within[i]))
		}
	}
	return files, nil
}

// conceptMoveRemove and conceptMoveRename are the two filesystem calls that
// complete a move after its target exists. They are variables only so a test
// can make them fail deterministically (a read-only directory does not stop
// root, nor Windows): production never reassigns them.
var (
	conceptMoveRemove = os.Remove
	conceptMoveRename = os.Rename
)

// --- map_create ---

func toolMapCreate(k *kb.KB) Tool {
	return Tool{
		Name:            "map_create",
		HiddenArguments: []string{"map"},
		Description:     "Creates a Map or Journal (kind: journal) with _map.md, index.md, log.md. name: kebab-case, not `services` (reserved). concept_types (non-empty) makes the map strict. templates (slugs) make every page follow one. required_fields and field_values are keyed by concept type, \"*\" for every type. No contract key switches a check off. description: one line, 140 characters at most.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["name", "title"],
			"properties": {
				"name": {
					"type": "string"
				},
				"title": {
					"type": "string"
				},
				"kind": {
					"type": "string"
				},
				"concept_types": {
					"type": "array",
					"items": {"type": "string"}
				},
				"required_fields": {
					"type": "object",
					"additionalProperties": {"type": "array", "items": {"type": "string"}}
				},
				"field_values": {
					"type": "object",
					"additionalProperties": {"type": "object", "additionalProperties": {"type": "array", "items": {"type": "string"}}}
				},
				"forbidden_fields": {
					"type": "array",
					"items": {"type": "string"}
				},
				"templates": {"type": "array", "items": {"type": "string"}},
				"default_template": {"type": "string"},
				"read_whole": {"type": "array", "items": {"type": "string"}},
				"description": {"type": "string"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Name            string                         `json:"name"`
				Map             string                         `json:"map"` // hidden alias of name (#836): not in InputSchema, the tools/list budget (D285)
				Title           string                         `json:"title"`
				Kind            string                         `json:"kind"`
				ConceptTypes    []string                       `json:"concept_types"`
				RequiredFields  map[string][]string            `json:"required_fields"`
				FieldValues     map[string]map[string][]string `json:"field_values"`
				ForbiddenFields []string                       `json:"forbidden_fields"`
				Templates       []string                       `json:"templates"`
				DefaultTemplate string                         `json:"default_template"`
				ReadWhole       []string                       `json:"read_whole"`
				Description     string                         `json:"description"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.Name != "" && params.Map != "" && params.Name != params.Map {
				return errorResult(fmt.Sprintf("map_create: 'name' (%q) and 'map' (%q) differ; pass one", params.Name, params.Map)), nil
			}
			if params.Name == "" {
				params.Name = params.Map
			}
			if params.Name == "" {
				return errorResult("'name' is required"), nil
			}
			if params.Title == "" {
				return errorResult("'title' is required"), nil
			}
			if msg := validateContractParams(params.RequiredFields); msg != "" {
				return errorResult(msg), nil
			}
			if msg := validateFieldValueParams(params.FieldValues, params.ForbiddenFields); msg != "" {
				return errorResult(msg), nil
			}

			if msg := validateTemplateParams(params.Templates, params.DefaultTemplate); msg != "" {
				return errorResult(msg), nil
			}
			contract := kb.MapContract{
				Templates:       params.Templates,
				DefaultTemplate: params.DefaultTemplate,
				ForbiddenFields: params.ForbiddenFields,
				ReadWhole:       params.ReadWhole,
				Description:     params.Description,
			}
			contract.RequiredFields, contract.RequiredFieldsByType = splitRequiredFields(params.RequiredFields)
			contract.FieldValues, contract.FieldValuesByType = splitFieldValues(params.FieldValues)
			if err := k.CreateMapWithContract(params.Name, params.Title, params.Kind, params.ConceptTypes, contract); err != nil {
				return errorResult(fmt.Sprintf("map_create %q: %v", params.Name, relPathErr(err, k.Root))), nil
			}

			_ = k.AppendLog("map_create: "+params.Name, time.Now())
			result := map[string]interface{}{
				"map":    params.Name,
				"status": "created",
				"title":  params.Title,
				"kind":   "map",
			}
			if created, err := k.ReadMapContract(params.Name); err == nil {
				if created.Kind != "" {
					result["kind"] = created.Kind
				}
				result["ontology_mode"] = created.OntologyMode
				if created.Description != "" {
					result["description"] = created.Description
				}
			}
			var warnings []string
			if w := mapTitleWarning(params.Name, params.Title); w != "" {
				warnings = append(warnings, w)
			}
			warnings = append(warnings, unknownTemplateWarnings(k, params.Templates, params.DefaultTemplate)...)
			if len(warnings) > 0 {
				result["warnings"] = warnings
			}
			return jsonResult(result), nil
		},
	}
}

// mapTitleWarning explains, without refusing, why a map title is off: "" when
// it is fine. kb_review flags the shape reasons (map_naming); a title its
// folder does not echo is heard only here (D907: no page state could close it).
func mapTitleWarning(name, title string) string {
	title = strings.TrimSpace(title)
	reasons := lint.MapTitleIssues(name, title)
	if len(reasons) == 0 {
		return ""
	}
	return fmt.Sprintf("map title %q is off (%s); a map title is a short name recognisable from the folder %q, the explanation goes in the description. Rename with map_update title", title, strings.Join(reasons, "; "), name)
}

// fieldValuesShadowWarnings explains, without refusing, each per-type
// field_values list that replaces a map-wide one for the same field (D275): the
// per-type list wins, so the map-wide values it leaves out are now rejected for
// that type. Sorted by type then field, so the output is stable.
func fieldValuesShadowWarnings(mapName string, contract kb.MapContract) []string {
	var types []string
	for t := range contract.FieldValuesByType {
		types = append(types, t)
	}
	sort.Strings(types)
	var out []string
	for _, t := range types {
		byField := contract.FieldValuesByType[t]
		var fields []string
		for f := range byField {
			if _, wide := contract.FieldValues[f]; wide {
				fields = append(fields, f)
			}
		}
		sort.Strings(fields)
		for _, f := range fields {
			allowed := map[string]bool{}
			for _, v := range byField[f] {
				allowed[v] = true
			}
			var hidden []string
			for _, v := range contract.FieldValues[f] {
				if !allowed[v] {
					hidden = append(hidden, v)
				}
			}
			if len(hidden) > 0 {
				out = append(out, fmt.Sprintf("map %q: the list for type %q field %q replaces the map-wide one, it does not extend it; the map-wide values it leaves out are now rejected for that type: %s", mapName, t, f, strings.Join(hidden, ", ")))
			} else {
				out = append(out, fmt.Sprintf("map %q: the list for type %q field %q replaces the map-wide one, it does not extend it", mapName, t, f))
			}
		}
	}
	return out
}

// validateTemplateParams rejects a templates / default_template pair a map
// contract cannot hold (D352): slugs only, and the default one of the list.
// Shared by map_create and map_update.
func validateTemplateParams(templates []string, def string) string {
	for _, slug := range templates {
		if !kb.ValidTemplateSlug(slug) {
			return fmt.Sprintf("'templates': %q is not a template slug (lowercase words and hyphens)", slug)
		}
	}
	if def == "" {
		return ""
	}
	if !kb.ValidTemplateSlug(def) {
		return fmt.Sprintf("'default_template': %q is not a template slug (lowercase words and hyphens)", def)
	}
	for _, slug := range templates {
		if slug == def {
			return ""
		}
	}
	return fmt.Sprintf("'default_template' %q is not in 'templates': add it to 'templates' in the same call", def)
}

// unknownTemplateWarnings explains, without refusing, each template slug a
// map contract names that is no parseable templates/<slug>.md yet (#2278): the
// catalog is the only definition of a known template, and writing the template
// after the map stays legal, so the call succeeds and says what will happen to
// the pages meanwhile (template_missing). Only the parameters given are
// examined; shared by map_create and map_update.
func unknownTemplateWarnings(k *kb.KB, templates []string, def string) []string {
	var named []string
	seen := map[string]bool{}
	for _, slug := range append(append([]string{}, templates...), def) {
		if slug != "" && !seen[slug] {
			seen[slug] = true
			named = append(named, slug)
		}
	}
	if len(named) == 0 {
		return nil
	}
	catalog := k.TemplateCatalog()
	known := make([]string, 0, len(catalog))
	for slug := range catalog {
		known = append(known, slug)
	}
	sort.Strings(known)
	list := "none"
	if len(known) > 0 {
		list = strings.Join(known, ", ")
	}
	var out []string
	for _, slug := range named {
		if _, ok := catalog[slug]; ok {
			continue
		}
		param := "templates"
		if slug == def && !containsString(templates, slug) {
			param = "default_template"
		}
		out = append(out, fmt.Sprintf("%s: %q names no template in templates/ yet (known: %s): write templates/%s.md with artifact_write, or pages of this map will report template_missing", param, slug, list, slug))
	}
	return out
}

// validateContractParams rejects the empty entries a map contract must not
// carry. required is keyed by concept type, "*" for every type (D907). Shared
// by map_create and map_update so the two cannot drift; returns "" when the
// input is acceptable.
func validateContractParams(required map[string][]string) string {
	for typ, fields := range required {
		if strings.TrimSpace(typ) == "" || strings.Contains(typ, ".") {
			return "'required_fields' keys must be a concept type or \"*\", non-empty and with no '.'"
		}
		for _, field := range fields {
			if strings.TrimSpace(field) == "" {
				return "'required_fields' must not contain empty field names"
			}
		}
	}
	return ""
}

// validateFieldValueParams rejects the malformed entries of the D275 contract
// keys (empty field or type names, empty or blank allowed values, empty
// forbidden names). values is keyed by concept type, "*" for every type
// (D907). An empty list inside an update is a removal only at the whole-key
// level, so a per-field empty list is refused here as it is when read.
func validateFieldValueParams(values map[string]map[string][]string, forbidden []string) string {
	for typ, fields := range values {
		if strings.TrimSpace(typ) == "" || strings.Contains(typ, ".") {
			return "'field_values' keys must be a concept type or \"*\", non-empty and with no '.'"
		}
		for field, vals := range fields {
			if strings.TrimSpace(field) == "" || strings.Contains(field, ".") {
				return "'field_values' field names must be non-empty and contain no '.'"
			}
			if len(vals) == 0 {
				return "'field_values' needs at least one allowed value for " + fmt.Sprintf("%q", field)
			}
			for _, v := range vals {
				if strings.TrimSpace(v) == "" {
					return "'field_values' must not contain empty values"
				}
			}
		}
	}
	for _, f := range forbidden {
		if strings.TrimSpace(f) == "" {
			return "'forbidden_fields' must not contain empty field names"
		}
	}
	return ""
}

// splitRequiredFields turns the tool's one shape (keyed by concept type, "*"
// for every type) into the contract's two views.
func splitRequiredFields(in map[string][]string) (wide []string, byType map[string][]string) {
	for typ, fields := range in {
		if typ == kb.AllTypes {
			wide = fields
			continue
		}
		if byType == nil {
			byType = map[string][]string{}
		}
		byType[typ] = fields
	}
	return wide, byType
}

// splitFieldValues is splitRequiredFields for field_values.
func splitFieldValues(in map[string]map[string][]string) (wide map[string][]string, byType map[string]map[string][]string) {
	for typ, fields := range in {
		if typ == kb.AllTypes {
			wide = fields
			continue
		}
		if byType == nil {
			byType = map[string]map[string][]string{}
		}
		byType[typ] = fields
	}
	return wide, byType
}

// generatedBlockEdited refuses an index_patch that changes the block the
// server maintains in an `index: generated` map (D301): the edit would be
// overwritten by the next write anyway. Text outside the block is free.
func generatedBlockEdited(k *kb.KB, mapName, before, after string) string {
	if mapName == "" {
		return ""
	}
	contract, err := k.ReadMapContract(mapName)
	if err != nil || contract.Index != kb.IndexGenerated {
		return ""
	}
	was, ok := kb.IndexBlock(before)
	if !ok {
		return ""
	}
	if now, ok := kb.IndexBlock(after); ok && now == was {
		return ""
	}
	return fmt.Sprintf("generated_index: map %q has index: generated; its concept list between the cartographer:index markers is maintained by the server, edit only outside the block", mapName)
}

// --- map_update ---

func toolMapUpdate(k *kb.KB) Tool {
	return Tool{
		Name:        "map_update",
		Description: "Changes a map's title or lint contract: given keys are replaced whole, an empty list, \"\" or {} removes one. required_fields and field_values are keyed by concept type, \"*\" for every type. stale_after and harvest_after: N days, -1 = the default (they cannot be switched off). A change that loosens a rule (drops a required field, a forbidden field, a field's allowed values or the type list or templates, or widens one) needs a reason. description: one line, 140 characters at most.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["map"],
			"properties": {
				"map": {
					"type": "string"
				},
				"required_fields": {
					"type": "object",
					"additionalProperties": {"type": "array", "items": {"type": "string"}}
				},
				"field_values": {
					"type": "object",
					"additionalProperties": {"type": "object", "additionalProperties": {"type": "array", "items": {"type": "string"}}}
				},
				"forbidden_fields": {
					"type": "array",
					"items": {"type": "string"}
				},
				"value_synonyms": {
					"type": "object",
					"additionalProperties": {"type": "array", "items": {"type": "string"}}
				},
				"open_statuses": {"type": "array", "items": {"type": "string"}},
				"open_field": {"type": "string"},
				"open_markers": {"type": "array", "items": {"type": "string"}},
				"stale_after": {"type": "integer"},
				"harvest_after": {"type": "integer"},
				"concept_types": {"type": "array", "items": {"type": "string"}},
				"templates": {"type": "array", "items": {"type": "string"}},
				"default_template": {"type": "string"},
				"promote_to": {"type": "string"},
				"procedure_headings": {"type": "array", "items": {"type": "string"}},
				"glossary": {"type": "boolean"},
				"index": {"type": "string"},
				"work_map": {"type": "string"},
				"forbidden_title_terms": {"type": "array", "items": {"type": "string"}},
				"read_whole": {"type": "array", "items": {"type": "string"}},
				"title": {"type": "string"},
				"description": {"type": "string"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			// Pointers distinguish "not given" (leave it) from an empty value
			// (remove it): the two must never collapse into one.
			var params struct {
				Map                 string                         `json:"map"`
				RequiredFields      map[string][]string            `json:"required_fields"`
				FieldValues         map[string]map[string][]string `json:"field_values"`
				ForbiddenFields     *[]string                      `json:"forbidden_fields"`
				ValueSynonyms       map[string][]string            `json:"value_synonyms"`
				OpenStatuses        *[]string                      `json:"open_statuses"`
				OpenField           *string                        `json:"open_field"`
				OpenMarkers         *[]string                      `json:"open_markers"`
				StaleAfter          *int                           `json:"stale_after"`
				HarvestAfter        *int                           `json:"harvest_after"`
				ConceptTypes        *[]string                      `json:"concept_types"`
				Templates           *[]string                      `json:"templates"`
				DefaultTemplate     *string                        `json:"default_template"`
				PromoteTo           *string                        `json:"promote_to"`
				ProcedureHeadings   *[]string                      `json:"procedure_headings"`
				Glossary            *bool                          `json:"glossary"`
				Index               *string                        `json:"index"`
				WorkMap             *string                        `json:"work_map"`
				ForbiddenTitleTerms *[]string                      `json:"forbidden_title_terms"`
				ReadWhole           *[]string                      `json:"read_whole"`
				Title               *string                        `json:"title"`
				Description         *string                        `json:"description"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				msg := err.Error()
				var given map[string]any
				_ = json.Unmarshal(args, &given)
				// field_values nests one object deeper than the other two.
				for _, f := range []struct {
					name  string
					depth int
				}{{"required_fields", 1}, {"value_synonyms", 1}, {"field_values", 2}} {
					if fault := listMapFault(f.name, given[f.name], f.depth); fault != "" {
						msg = fault
						break
					}
				}
				return errorResult("invalid params: " + msg), nil
			}
			if params.Map == "" {
				return errorResult("'map' is required"), nil
			}
			if params.RequiredFields == nil && params.FieldValues == nil && params.ForbiddenFields == nil && params.ValueSynonyms == nil &&
				params.OpenStatuses == nil && params.OpenField == nil && params.OpenMarkers == nil && params.StaleAfter == nil && params.HarvestAfter == nil && params.ConceptTypes == nil && params.Templates == nil && params.DefaultTemplate == nil &&
				params.PromoteTo == nil && params.ProcedureHeadings == nil && params.Glossary == nil &&
				params.Index == nil && params.WorkMap == nil && params.ForbiddenTitleTerms == nil && params.ReadWhole == nil && params.Title == nil && params.Description == nil {
				return errorResult("nothing to change: pass at least one of title, required_fields, field_values, forbidden_fields, value_synonyms, open_statuses, open_field, open_markers, stale_after, harvest_after, concept_types, templates, default_template, promote_to, procedure_headings, glossary, index, work_map, forbidden_title_terms, read_whole, description"), nil
			}
			var forbidden []string
			if params.ForbiddenFields != nil {
				forbidden = *params.ForbiddenFields
			}
			if msg := validateContractParams(params.RequiredFields); msg != "" {
				return errorResult(msg), nil
			}
			if msg := validateFieldValueParams(params.FieldValues, forbidden); msg != "" {
				return errorResult(msg), nil
			}
			if _, err := k.ReadArchiveMeta(params.Map); err != nil {
				// Only a missing descriptor is "not found": an unparsable one
				// is a Map that exists, and saying otherwise sends the agent
				// to create a duplicate.
				if errors.Is(err, okf.ErrNotFound) {
					return errorResult(fmt.Sprintf("map_update %q: not found", params.Map)), nil
				}
				return errorResult(fmt.Sprintf("map_update %q: %v", params.Map, err)), nil
			}
			if params.Templates != nil {
				def := ""
				if params.DefaultTemplate != nil {
					def = *params.DefaultTemplate
				}
				if msg := validateTemplateParams(*params.Templates, def); msg != "" {
					return errorResult(msg), nil
				}
			}

			// A change that loosens a rule is allowed but says why (D907): the
			// guard runs before anything is written, and the reason is the
			// write's own (the Reason trailer every write carries).
			reason := commitReason(args)
			var loosened []string
			contract, err := k.UpdateMapContract(params.Map, kb.MapContractUpdate{
				RequiredFields:      params.RequiredFields,
				FieldValues:         params.FieldValues,
				ForbiddenFields:     params.ForbiddenFields,
				ValueSynonyms:       params.ValueSynonyms,
				OpenStatuses:        params.OpenStatuses,
				OpenField:           params.OpenField,
				OpenMarkers:         params.OpenMarkers,
				StaleAfterDays:      params.StaleAfter,
				HarvestAfterDays:    params.HarvestAfter,
				ConceptTypes:        params.ConceptTypes,
				Templates:           params.Templates,
				DefaultTemplate:     params.DefaultTemplate,
				PromoteTo:           params.PromoteTo,
				ProcedureHeadings:   params.ProcedureHeadings,
				Glossary:            params.Glossary,
				Index:               params.Index,
				WorkMap:             params.WorkMap,
				ForbiddenTitleTerms: params.ForbiddenTitleTerms,
				ReadWhole:           params.ReadWhole,
				Title:               params.Title,
				Description:         params.Description,
				Guard: func(before, after kb.MapContract) error {
					loosened = kb.ContractLoosening(before, after)
					if len(loosened) > 0 && reason == "" {
						return fmt.Errorf("this change loosens the contract (%s) and needs a reason: pass reason with the why, or fix the pages instead of the rule", strings.Join(loosened, "; "))
					}
					return nil
				},
			})
			if err != nil {
				return errorResult(fmt.Sprintf("map_update %q: %v", params.Map, relPathErr(err, k.Root))), nil
			}

			logLine := "map_update: " + params.Map
			if len(loosened) > 0 {
				// The journal is what the Atlas Activity page shows: a loosened
				// contract is visible there with its reason (D907).
				logLine += " — loosened: " + strings.Join(loosened, "; ") + " (reason: " + reason + ")"
			}
			_ = k.AppendLog(logLine, time.Now())
			title := ""
			if meta, err := k.ReadArchiveMeta(params.Map); err == nil {
				if v, ok := meta.Get("title"); ok {
					title, _ = v.(string)
				}
			}
			result := map[string]interface{}{
				"map":    params.Map,
				"title":  title,
				"status": "updated",
				"contract": map[string]interface{}{
					"required_fields":  nonNilFields(contractRequiredFieldsOut(contract)),
					"field_values":     nonNilValues(contractFieldValuesOut(contract)),
					"forbidden_fields": nonNilStrings(contract.ForbiddenFields),
				},
			}
			if len(loosened) > 0 {
				result["loosened"] = loosened
			}
			if params.Templates != nil || params.DefaultTemplate != nil {
				if hints := templateNarrowingHints(contract, k.TemplateCatalog()); len(hints) > 0 {
					result["hints"] = hints
				}
			}
			var warnings []string
			if params.Title != nil {
				if w := mapTitleWarning(params.Map, title); w != "" {
					warnings = append(warnings, w)
				}
			}
			if params.FieldValues != nil {
				warnings = append(warnings, fieldValuesShadowWarnings(params.Map, contract)...)
			}
			if params.Templates != nil || params.DefaultTemplate != nil {
				var given []string
				if params.Templates != nil {
					given = *params.Templates
				}
				def := ""
				if params.DefaultTemplate != nil {
					def = *params.DefaultTemplate
				}
				warnings = append(warnings, unknownTemplateWarnings(k, given, def)...)
			}
			if len(warnings) > 0 {
				result["warnings"] = warnings
			}
			echo := result["contract"].(map[string]interface{})
			if contract.Index != "" {
				echo["index"] = contract.Index
			}
			// D346: the same view as map_list, so a caller sees from the
			// response that a key was written. Lists as [] when empty,
			// scalars omitted when unset.
			echo["open_statuses"] = nonNilStrings(contract.OpenStatuses)
			echo["open_markers"] = nonNilStrings(contract.OpenMarkers)
			echo["forbidden_title_terms"] = nonNilStrings(contract.ForbiddenTitleTerms)
			echo["concept_types"] = nonNilStrings(contract.ConceptTypes)
			echo["procedure_headings"] = nonNilStrings(contract.ProcedureHeadings)
			echo["read_whole"] = nonNilStrings(contract.ReadWhole)
			valueSyn := contract.ValueSynonyms
			if valueSyn == nil {
				valueSyn = map[string][]string{}
			}
			echo["value_synonyms"] = valueSyn
			echo["templates"] = nonNilStrings(contract.Templates)
			if contract.DefaultTemplate != "" {
				echo["default_template"] = contract.DefaultTemplate
			}
			echo["glossary"] = contract.Glossary
			if contract.Description != "" {
				echo["description"] = contract.Description
			}
			// Top-level copies of the common keys (#836); they stay in contract too.
			for key, v := range map[string]string{"kind": contract.Kind, "ontology_mode": contract.OntologyMode} {
				if v != "" {
					result[key] = v
				}
			}
			for k, v := range map[string]string{"kind": contract.Kind, "ontology_mode": contract.OntologyMode, "promote_to": contract.PromoteTo, "open_field": contract.OpenField, "work_map": contract.WorkMap} {
				if v != "" {
					echo[k] = v
				}
			}
			if contract.HarvestAfterDays > 0 {
				echo["harvest_after"] = contract.HarvestAfterDays
			}
			if days, defaulted := lint.EffectiveStaleAfter(&contract); days > 0 {
				echo["stale_after"] = days
				if defaulted {
					echo["stale_after_defaulted"] = true
				}
			}
			return jsonResult(result), nil
		},
	}
}

// nonNilFields renders a nil required_fields shape as {} rather than null.
func nonNilFields(v map[string][]string) map[string][]string {
	if v == nil {
		return map[string][]string{}
	}
	return v
}

// nonNilValues renders a nil field_values shape as {} rather than null.
func nonNilValues(v map[string]map[string][]string) map[string]map[string][]string {
	if v == nil {
		return map[string]map[string][]string{}
	}
	return v
}

// nonNilStrings renders a nil slice as [] rather than null in JSON output.
func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// --- map_delete ---

func toolMapDelete(k *kb.KB) Tool {
	return Tool{
		Name:        "map_delete",
		Description: "Deletes a Map or Journal only if empty (just the scaffold _map.md, index.md, log.md). Otherwise nothing changes and the error lists the concepts: concept_move them first. force also deletes loose non-Markdown files.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["map"],
			"properties": {
				"map": {
					"type": "string"
				},
				"force": {
					"type": "boolean",
					"default": false,
					"description": "Also delete regular non-Markdown files directly under the map; concepts and subdirectories still refuse."
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Map   string `json:"map"`
				Force bool   `json:"force"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.Map == "" {
				return errorResult("'map' is required"), nil
			}

			// Read before the delete removes _map.md (#836); unreadable is not an error.
			delTitle, delKind := "", ""
			if meta, err := k.ReadArchiveMeta(params.Map); err == nil {
				if v, ok := meta.Get("title"); ok {
					delTitle, _ = v.(string)
				}
				if v, ok := meta.Get("kind"); ok {
					delKind, _ = v.(string)
				}
			}
			removed, err := k.DeleteMap(params.Map, params.Force)
			if err != nil {
				return errorResult(fmt.Sprintf("map_delete %q: %v", params.Map, relPathErr(err, k.Root))), nil
			}

			_ = k.AppendLog("map_delete: "+params.Map, time.Now())
			result := map[string]interface{}{
				"map":    params.Map,
				"status": "deleted",
			}
			if delTitle != "" {
				result["title"] = delTitle
			}
			if delKind != "" {
				result["kind"] = delKind
			}
			if len(removed) > 0 {
				result["removed_files"] = removed
			}
			out, _ := json.Marshal(result)
			res := textResult(string(out))
			if len(removed) > 0 {
				names := make([]string, len(removed))
				for i, r := range removed {
					names[i] = strings.TrimPrefix(r, params.Map+"/")
				}
				res.CommitSubject = fmt.Sprintf("map_delete: %s (removed: %s)", params.Map, strings.Join(kb.CapList(names, 10), ", "))
			}
			return res, nil
		},
	}
}

// --- concept_expand ---

func toolConceptExpand(k *kb.KB) Tool {
	return Tool{
		Name:        "concept_expand",
		Description: "Turns <id>.md into a directory <id>/ whose index.md keeps the same ID, so the concept can hold satellites <id>/<child>; links keep working. id needs exactly two segments (map/concept). No inverse.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id"],
			"properties": {
				"id": {
					"type": "string"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}

			if res, bad := reservedIDRefusal(k, "concept_expand", params.ID); bad {
				return res, nil
			}
			if err := k.ExpandConcept(okf.ConceptID(params.ID)); err != nil {
				return errorResult(fmt.Sprintf("concept_expand %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}

			_ = k.AppendLog("concept_expand: "+params.ID, time.Now())
			result := map[string]interface{}{
				"id":     params.ID,
				"status": "expanded",
			}
			return jsonResult(result), nil
		},
	}
}

// --- log_append ---

// reservedLogPrefixes start the log entries kb.Retirements reads as
// retirements: only concept_archive and supersede write them.
var reservedLogPrefixes = []string{"concept_archive:", "supersede:"}

func toolLogAppend(k *kb.KB) Tool {
	return Tool{
		Name:        "log_append",
		Description: "Appends an entry to the root log.md (newest first). With path, the entry is prefixed '[<path>] ' in the root log (no per-directory log); read back with log_tail(path).",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["entry"],
			"properties": {
				"entry": {
					"type": "string"
				},
				"path": {
					"type": "string",
					"description": "Optional folder prefix"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Entry string `json:"entry"`
				Path  string `json:"path"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.Entry == "" {
				return errorResult("'entry' is required"), nil
			}

			// One line: a log_append note cannot open an entry of its own or
			// continue as the body of a tool-written one.
			entry := strings.Join(strings.Fields(params.Entry), " ")
			if entry == "" {
				return errorResult("'entry' is required"), nil
			}
			// The prefixes of the entries concept_archive and supersede write
			// are what the retirement readers (lint, Atlas) trust: a note
			// cannot start with them.
			for _, reserved := range reservedLogPrefixes {
				if strings.HasPrefix(entry, reserved) {
					return errorResult(fmt.Sprintf("log_append: an entry cannot start with %q, which is reserved for the entries written by the tools; word the note differently", reserved)), nil
				}
			}
			if params.Path != "" {
				// Root-log-with-prefix convention (D78): no per-directory log.md,
				// log_tail(path) recovers these by filtering on the prefix.
				entry = "[" + params.Path + "] " + entry
			}

			if err := k.AppendLog(entry, time.Now()); err != nil {
				return errorResult(fmt.Sprintf("log_append: %v", relPathErr(err, k.Root))), nil
			}
			return jsonResult(map[string]string{"status": "appended"}), nil
		},
	}
}

// --- snapshot ---

func toolSnapshot(k *kb.KB) Tool {
	return Tool{
		Name:        "snapshot",
		Description: "Logs a KB snapshot entry and, on a git KB, a git commit.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"message": {
					"type": "string"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Message string `json:"message"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}

			msg := params.Message
			if msg == "" {
				msg = "snapshot"
			}

			if err := k.AppendLog("snapshot: "+msg, time.Now()); err != nil {
				return errorResult(fmt.Sprintf("snapshot: %v", relPathErr(err, k.Root))), nil
			}

			result := map[string]interface{}{
				"message": msg,
				"status":  "logged",
			}
			return jsonResult(result), nil
		},
	}
}

// --- supersede ---

func toolSupersede(k *kb.KB) Tool {
	return Tool{
		Name:        "supersede",
		Description: "Retires or replaces a page: status, successor, drops its index line (a status edit alone keeps it). Returns findings.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["source_id", "target_id"],
			"properties": {
				"source_id": {
					"type": "string",
					"description": "Concept to supersede"
				},
				"target_id": {
					"type": "string",
					"description": "Replacement concept"
				},
				"reason": {
					"type": "string",
					"description": "Why"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				SourceID string `json:"source_id"`
				TargetID string `json:"target_id"`
				Reason   string `json:"reason"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.SourceID == "" {
				return errorResult("'source_id' is required"), nil
			}
			if params.TargetID == "" {
				return errorResult("'target_id' is required"), nil
			}
			if params.TargetID == params.SourceID {
				return errorResult("supersede: a concept cannot supersede itself"), nil
			}
			if res, bad := reservedIDRefusal(k, "supersede", params.SourceID); bad {
				return res, nil
			}
			if res, bad := reservedIDRefusal(k, "supersede", params.TargetID); bad {
				return res, nil
			}
			// One text for a missing and a hidden successor: no existence
			// oracle (D243).
			if !conceptExists(k, params.TargetID) || !Visible(ctx, k, params.TargetID) {
				return errorResult("supersede: target not found: " + params.TargetID), nil
			}

			data, err := k.ReadConcept(okf.ConceptID(params.SourceID))
			if err != nil {
				return errorResult(fmt.Sprintf("supersede: read source %q: %v", params.SourceID, relPathErr(err, k.Root))), nil
			}

			fm, err := okf.ParseFrontmatter(data.FrontmatterRaw)
			if err != nil {
				return errorResult(fmt.Sprintf("supersede: parse frontmatter: %v", err)), nil
			}

			fm.Set("status", "superseded")
			fm.Set("superseded_by", params.TargetID)
			if params.Reason != "" {
				fm.Set("supersede_reason", params.Reason)
			}

			if _, err := k.WriteConcept(okf.ConceptID(params.SourceID), fm, data.Body, data.ContentHash); err != nil {
				return errorResult(fmt.Sprintf("supersede: write: %v", relPathErr(err, k.Root))), nil
			}

			// The retired page's line leaves its map's curated index in the same
			// commit, as concept_archive and concept_delete do (D344, D1768): the
			// index_lists_retired finding would otherwise wait for the timer. A
			// failed edit is a note, the supersede stands.
			var indexNotes []string
			if note := dropDeletedEntry(ctx, k, params.SourceID); note != "" {
				indexNotes = append(indexNotes, note)
			}

			_ = k.AppendLog(fmt.Sprintf("supersede: %s → %s", params.SourceID, params.TargetID), time.Now())
			text := fmt.Sprintf("superseded %s → %s", params.SourceID, params.TargetID)
			if len(indexNotes) > 0 {
				enc, _ := json.Marshal(indexNotes)
				text += "\ncurated_indexes:\n" + string(enc)
			}
			f, repaired, _ := repairWritten(k, []string{params.SourceID}, nil, newCallerView(ctx, k))
			if f != nil {
				enc, _ := json.Marshal(f)
				text += "\nfindings:\n" + string(enc)
			}
			if len(repaired) > 0 {
				enc, _ := json.Marshal(repaired)
				text += "\nrepaired:\n" + string(enc)
			}
			return textResult(text), nil
		},
	}
}

// --- concept_move ---

// conceptMoveEntry is a single source→target pair, used both for the batch
// "moves" array and (as a slice of one) for the single-move top-level form.
type conceptMoveEntry struct {
	SourceID string `json:"source_id"`
	TargetID string `json:"target_id"`
}

// rewrittenConcept reports one concept whose links were rewritten by a
// concept_move backlink-rewrite pass (D72 WP1).
type rewrittenConcept struct {
	ID           string `json:"id"`
	Replacements int    `json:"replacements"`
}

func toolConceptMove(k *kb.KB, rec *searchReconciler) Tool {
	return Tool{
		Name:        "concept_move",
		Description: "Moves concepts to new IDs in one commit: one source_id/target_id pair or a moves array (exclusive). All entries are validated first (source exists, target free, no traversal or duplicate source); an invalid one aborts the batch. Unless rewrite_links=false, inbound links KB-wide are rewritten; in a git KB rewrite_links=false is refused by the write gate when the page has linkers. Works across maps and services/. An expanded concept moves with assets and satellites. A mid-batch failure names both IDs. Returns findings on moved concepts and their linkers.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"source_id": {
					"type": "string"
				},
				"target_id": {
					"type": "string"
				},
				"moves": {
					"type": "array",
					"description": "Batch of {source_id, target_id} pairs; exclusive with the single pair",
					"items": {
						"type": "object",
						"required": ["source_id", "target_id"],
						"properties": {
							"source_id": {"type": "string"},
							"target_id": {"type": "string"}
						}
					}
				},
				"rewrite_links": {
					"type": "boolean",
					"description": "Default true. false leaves linkers untouched; in a git KB a move with any linker is then refused by the write gate"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				SourceID     string             `json:"source_id"`
				TargetID     string             `json:"target_id"`
				Moves        []conceptMoveEntry `json:"moves"`
				RewriteLinks *bool              `json:"rewrite_links"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}

			hasSingle := params.SourceID != "" || params.TargetID != ""
			hasBatch := len(params.Moves) > 0
			if hasSingle && hasBatch {
				return errorResult("cannot mix 'moves' batch with top-level source_id/target_id"), nil
			}

			var moves []conceptMoveEntry
			switch {
			case hasBatch:
				moves = params.Moves
			case hasSingle:
				if params.SourceID == "" {
					return errorResult("'source_id' is required"), nil
				}
				if params.TargetID == "" {
					return errorResult("'target_id' is required"), nil
				}
				moves = []conceptMoveEntry{{SourceID: params.SourceID, TargetID: params.TargetID}}
			}
			if len(moves) == 0 {
				return errorResult("'moves' (batch) or 'source_id'+'target_id' (single) is required, and 'moves' cannot be empty"), nil
			}

			rewriteLinks := true
			if params.RewriteLinks != nil {
				rewriteLinks = *params.RewriteLinks
			}

			var moveMap map[string]string
			result, errRes := applyConceptMoves(k, moves, rewriteLinks, moveOptions{View: newCallerView(ctx, k), RefuseStrictType: true, ReportMentions: true, MentionCandidates: rec.mentionCandidates, MoveMapOut: &moveMap})
			if errRes != nil {
				return *errRes, nil
			}
			res := jsonResult(result)
			if rewriteLinks { // rewrite_links=false leaves linkers alone, other KBs' too
				res.crossMoves = crossMovesOf(k, moveMap)
			}
			return res, nil
		},
	}
}

// moveOptions is what concept_archive changes about the shared move core
// (D344).
type moveOptions struct {
	// LogTitle replaces the "concept_move (n move(s))" header of the log entry.
	LogTitle string
	// View is what the caller may be told: the rewritten concepts and the
	// findings of the response keep to pages it can see. nil shows everything.
	View *callerView
	// RefuseStrictType refuses a move into another map whose strict concept_types
	// do not admit the concept's type, before anything is written (#921).
	RefuseStrictType bool
	// ReportMentions adds `mentions` / `mentions_omitted` to the result: the
	// plain-text occurrences of an old ID that the link rewrite does not own.
	// Off for kb_repair, which discards the result.
	ReportMentions bool
	// MentionCandidates, when set, names the concept ids whose content holds
	// one of the old IDs, so the mentions scan reads those files only; nil
	// result = unknown, scan every concept.
	MentionCandidates func(oldIDs []string) map[string]bool
	// MoveMapOut, when set, receives the old -> new id map of every page the
	// call moved (descendants of an expanded concept included): the input of
	// the cross-KB follow-up, kept out of the JSON result.
	MoveMapOut *map[string]string
	// CheckOnly stops after the validation pass, the ignore rules included:
	// nothing is written and both returns are nil when the move would pass.
	CheckOnly bool
}

// applyConceptMoves validates every move, applies them, rebases the moved
// concepts' own links, maintains curated indexes, rewrites inbound links, logs
// and computes the findings. Shared by concept_move and concept_archive; an
// application error comes back as the non-nil ToolResult, nothing else is
// returned in that case.
func applyConceptMoves(k *kb.KB, moves []conceptMoveEntry, rewriteLinks bool, opts moveOptions) (map[string]interface{}, *ToolResult) {
	// --- validation pass: every entry must pass before anything is applied. ---
	type validMove struct {
		sourceID string
		targetID string
		fm       *okf.Frontmatter
		body     string
		expanded bool
		source   kb.ConceptLocation
		target   kb.ConceptLocation
		mappings map[string]string
		// parentLeaves: the target is below a flat page another move takes away.
		parentLeaves bool
	}
	seenSources := map[string]bool{}
	seenTargets := map[string]bool{}
	valid := make([]validMove, 0, len(moves))

	for _, m := range moves {
		if m.SourceID == "" {
			return nil, errRes(errorResult("'source_id' is required for every move"))
		}
		if m.TargetID == "" {
			return nil, errRes(errorResult("'target_id' is required for every move"))
		}
		if seenSources[m.SourceID] {
			return nil, errRes(errorResult("duplicate source_id in batch: " + m.SourceID))
		}
		seenSources[m.SourceID] = true
		if seenTargets[m.TargetID] {
			return nil, errRes(errorResult("duplicate target_id in batch: " + m.TargetID))
		}
		seenTargets[m.TargetID] = true
		if _, err := okf.PathToID(m.TargetID + ".md"); err != nil {
			return nil, errRes(errorResult("invalid target_id: " + m.TargetID))
		}
		for _, rid := range []string{m.SourceID, m.TargetID} {
			if res, bad := reservedIDRefusal(k, "concept_move", rid); bad {
				return nil, errRes(res)
			}
		}

		// Both ends are resolved by the KB, never joined onto
		// DataRoot() here: services/ is rooted at the KB root, and a
		// hand-built path removed data/services/<x>.md while the real
		// services/<x>.md survived, leaving two copies (D269). The
		// resolver also carries the path-confinement check.
		targetLoc, err := k.LocateConcept(okf.ConceptID(m.TargetID))
		if err != nil {
			if errors.Is(err, okf.ErrInvalidPath) {
				return nil, errRes(errorResult("target_id resolves outside KB root: " + m.TargetID))
			}
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: resolve target %q: %v", m.TargetID, relPathErr(err, k.Root))))
		}

		data, err := k.ReadConcept(okf.ConceptID(m.SourceID))
		if err != nil {
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: read source %q: %v", m.SourceID, relPathErr(err, k.Root))))
		}
		sourceLoc, err := k.LocateConcept(okf.ConceptID(m.SourceID))
		if err != nil {
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: resolve source %q: %v", m.SourceID, relPathErr(err, k.Root))))
		}

		if msg := targetOccupied(k, m.TargetID, targetLoc); msg != "" {
			return nil, errRes(errorResult(unseenOccupant(opts.View, m.TargetID, msg)))
		}

		fm, err := okf.ParseFrontmatter(data.FrontmatterRaw)
		if err != nil {
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: parse frontmatter %q: %v", m.SourceID, err)))
		}

		if opts.RefuseStrictType {
			if err := moveTypeViolation(k, m, fm); err != nil {
				return nil, errRes(errorResult(err.Error()))
			}
		}

		vm := validMove{sourceID: m.SourceID, targetID: m.TargetID, fm: fm, body: data.Body, source: sourceLoc, target: targetLoc, mappings: map[string]string{m.SourceID: m.TargetID}}
		if sourceLoc.Expanded {
			if len(strings.Split(m.SourceID, "/")) != 2 || len(strings.Split(m.TargetID, "/")) != 2 {
				return nil, errRes(errorResult("expanded concept moves require two-segment source_id and target_id"))
			}
			if strings.HasPrefix(m.TargetID+"/", m.SourceID+"/") || strings.HasPrefix(m.SourceID+"/", m.TargetID+"/") {
				return nil, errRes(errorResult("expanded concept target cannot be inside, above, or equal to its source"))
			}
			vm.expanded = true
			if err := k.WalkConcepts(func(id okf.ConceptID, _ string) error {
				idStr := string(id)
				if idStr == m.SourceID || strings.HasPrefix(idStr, m.SourceID+"/") {
					vm.mappings[idStr] = m.TargetID + strings.TrimPrefix(idStr, m.SourceID)
				}
				return nil
			}); err != nil {
				return nil, errRes(errorResult(fmt.Sprintf("concept_move: list expanded source %q: %v", m.SourceID, relPathErr(err, k.Root))))
			}
		}

		valid = append(valid, vm)
	}
	for i, left := range valid {
		if !left.expanded {
			continue
		}
		for j, right := range valid {
			if i == j {
				continue
			}
			if strings.HasPrefix(right.sourceID+"/", left.sourceID+"/") || strings.HasPrefix(left.sourceID+"/", right.sourceID+"/") ||
				strings.HasPrefix(right.targetID+"/", left.sourceID+"/") || strings.HasPrefix(left.targetID+"/", right.sourceID+"/") ||
				strings.HasPrefix(right.sourceID+"/", left.targetID+"/") || strings.HasPrefix(left.sourceID+"/", right.targetID+"/") ||
				// target/target: a flat move into "m/y/child" creates the directory an
				// expanded move to "m/y" then fails to rename onto, after the first
				// move was applied.
				strings.HasPrefix(right.targetID+"/", left.targetID+"/") || strings.HasPrefix(left.targetID+"/", right.targetID+"/") {
				return nil, errRes(errorResult("expanded concept moves cannot overlap, swap, or use ancestor/descendant paths in one batch"))
			}
		}
	}

	// A target below a flat page is refused here, before anything is written
	// (#2897): the page is flat on disk and no move takes it away, or an earlier
	// move of the list puts it there.
	arrived, made := map[string]string{}, map[string]bool{} // target -> source
	for i := range valid {
		vm := &valid[i]
		if vm.expanded {
			continue
		}
		parent := gopath.Dir(vm.targetID)
		below := k.BelowFlatPage(okf.ConceptID(vm.targetID))
		from, arrives := arrived[parent]
		if (below && !seenSources[parent]) || (arrives && !made[parent]) {
			msg := "concept_move: "
			if arrives && !made[parent] {
				// The parent is not there yet: it has to land before it can be expanded.
				msg += fmt.Sprintf("this list would write %s as a flat page: move %s to %s in a concept_move of its own first; then ", parent, from, parent)
			}
			msg += kb.FlatParentMoveError(okf.ConceptID(vm.sourceID), okf.ConceptID(vm.targetID), rewriteLinks).Error()
			return nil, errRes(errorResult(unseenOccupant(opts.View, parent, msg)))
		}
		vm.parentLeaves = below
		made[parent], arrived[vm.targetID] = true, vm.sourceID
	}

	// An ignored target would be moved out of every commit: the commit would
	// remove the source and not hold the page.
	var targets []string
	for _, vm := range valid {
		files, err := moveTargets(k, vm.source, vm.target)
		if err != nil {
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: check target %q: %v", vm.targetID, relPathErr(err, k.Root))))
		}
		targets = append(targets, files...)
	}
	// The pages the move rewrites after it (moveRewrites, by their place before
	// the move): one a rule ignores would be refused then, with the folder
	// already renamed and an uncommitted page left behind in it.
	moveRewrites := map[okf.ConceptID]bool{}
	var movedDirs []movedConcept
	allMoves := map[string]string{}
	for _, vm := range valid {
		maps.Copy(allMoves, vm.mappings)
		mc := movedConcept{sourceID: vm.sourceID, targetID: vm.targetID, pages: vm.mappings}
		if vm.expanded {
			mc.targetDir = vm.source.Dir
		}
		movedDirs = append(movedDirs, mc)
	}
	outMap, err := outboundMoveMap(movedDirs, allMoves)
	if err != nil {
		return nil, errRes(errorResult(fmt.Sprintf("concept_move: %v", relPathErr(err, k.Root))))
	}
	for _, mc := range movedDirs {
		if mc.targetDir == "" {
			continue // a flat page is rewritten at its target, listed already
		}
		for oldID, newID := range mc.pages {
			data, err := k.ReadConcept(okf.ConceptID(oldID))
			if err != nil {
				continue // not rewritten either
			}
			if _, err := okf.ParseFrontmatter(data.FrontmatterRaw); err != nil {
				continue
			}
			oldBase, _ := k.ConceptRelPath(okf.ConceptID(oldID))
			newBase := newID + strings.TrimPrefix(oldBase, oldID)
			if _, n := kb.RewriteOutboundLinks(data.Body, oldBase, newBase, outMap); n > 0 {
				moveRewrites[okf.ConceptID(oldID)] = true
			}
		}
	}

	// A linker whose frontmatter does not parse cannot be rewritten, and the
	// rewrite runs after the moves: finding it there left the batch half done.
	// Refuse before any file moves, naming every such linker.
	if rewriteLinks {
		var olds []okf.ConceptID
		for old := range allMoves {
			olds = append(olds, okf.ConceptID(old))
		}
		var bad []string
		if err := k.WalkConceptsLinkingTo(olds, nil, func(id okf.ConceptID, basePath, content string) error {
			fmRaw, body, _ := okf.SplitFrontmatter(content)
			fm, perr := okf.ParseFrontmatter(fmRaw)
			// A page that moves too is read as the pass will find it, rebased.
			// One that does not parse is not rebased: resolve from where it is.
			if newID, ok := allMoves[string(id)]; ok && perr == nil {
				newBase := newID + strings.TrimPrefix(basePath, string(id))
				body, _ = kb.RewriteOutboundLinks(body, basePath, newBase, outMap)
				basePath = newBase
			}
			_, n := kb.RewriteLinks(body, basePath, allMoves, k.AssetExists)
			switch {
			case perr != nil:
				// Only a linker with a link to rewrite fails the pass later
				// (rewriteBacklinks skips one with nothing to do).
				if n > 0 {
					bad = append(bad, fmt.Sprintf("%s (%v)", id, perr))
				}
			case n > 0 || relationMoved(fm, allMoves):
				moveRewrites[id] = true
			}
			return nil
		}); err != nil {
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: list linkers: %v", relPathErr(err, k.Root))))
		}
		if len(bad) > 0 {
			return nil, errRes(errorResult("concept_move: " + unparsedLinkersRefusal + strings.Join(bad, "; ")))
		}
	}

	listed := make(map[string]bool, len(targets))
	for _, t := range targets {
		listed[t] = true
	}
	ids := make([]string, 0, len(moveRewrites))
	for id := range moveRewrites {
		ids = append(ids, string(id))
	}
	sort.Strings(ids)
	for _, id := range ids {
		loc, err := k.LocateConcept(okf.ConceptID(id))
		if err != nil {
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: check linker %q: %v", id, relPathErr(err, k.Root))))
		}
		file := loc.File
		for _, vm := range valid {
			inside, err := filepath.Rel(vm.source.Dir, file)
			switch {
			case vm.expanded && err == nil && filepath.IsLocal(inside):
				file = filepath.Join(vm.target.Dir, inside)
			case !vm.expanded && file == vm.source.File:
				file = vm.target.File
			default:
				continue
			}
			break
		}
		if !listed[file] {
			targets = append(targets, file)
		}
	}
	if err := k.CheckCommittable(targets...); err != nil {
		return nil, errRes(errorResult("concept_move: " + err.Error()))
	}
	if opts.CheckOnly {
		return nil, nil
	}

	// --- apply pass: all entries already validated above. ---
	moveMap := make(map[string]string, len(valid))
	applied := make([]conceptMoveEntry, 0, len(valid))
	logLines := make([]string, 0, len(valid)+1)

	// A failure from here on is late: earlier entries (and, for a flat
	// move, this entry's target) are already on disk; gitWrap restores the
	// tree when it was clean before the call (D1549). It must still be an explicit application error — gitWrap
	// then neither commits nor logs success — and say what is where.
	// entryWritten: this entry already changed the tree, so the recovery hint
	// applies even when no earlier move did.
	appliedNote := func(entryWritten bool) string {
		note := ""
		if len(applied) > 0 {
			note = fmt.Sprintf("; %d earlier move(s) in this batch were already applied", len(applied))
		}
		if len(applied) > 0 || entryWritten {
			note += "; " + recoveryHint
		}
		return note
	}
	for _, mv := range valid {
		if mv.expanded {
			if err := os.MkdirAll(filepath.Dir(mv.target.Dir), 0o755); err != nil {
				return nil, errRes(errorResult(fmt.Sprintf("concept_move: create target parent %q: %v%s", mv.targetID, relPathErr(err, k.Root), appliedNote(false))))
			}
			if err := conceptMoveRename(mv.source.Dir, mv.target.Dir); err != nil {
				return nil, errRes(errorResult(fmt.Sprintf("concept_move: could not move expanded concept %q to %q: %v; its directory was not moved%s", mv.sourceID, mv.targetID, relPathErr(err, k.Root), appliedNote(false))))
			}
		} else {
			write := k.WriteConcept
			if gopath.Base(mv.targetID) == gopath.Base(mv.sourceID) {
				write = k.WriteConceptKeepingName // a legacy stem the move does not change
			}
			if mv.parentLeaves {
				write = func(id okf.ConceptID, fm *okf.Frontmatter, body, _ string) (string, error) {
					return k.WriteBelowLeavingParent(id, fm, body, gopath.Base(mv.targetID) == gopath.Base(mv.sourceID))
				}
			}
			if _, err := write(okf.ConceptID(mv.targetID), mv.fm, mv.body, ""); err != nil {
				return nil, errRes(errorResult(fmt.Sprintf("concept_move: write target %q: %v%s", mv.targetID, relPathErr(err, k.Root), appliedNote(false))))
			}

			// The source was resolved and read in preflight, so even
			// not-found here is a failure: ignoring it is how the move
			// used to report success with the source still in place.
			if err := conceptMoveRemove(mv.source.File); err != nil {
				return nil, errRes(errorResult(fmt.Sprintf("concept_move: target %q was already written but source %q could not be removed: %v%s", mv.targetID, mv.sourceID, relPathErr(err, k.Root), appliedNote(true))))
			}
		}

		for oldID, newID := range mv.mappings {
			moveMap[oldID] = newID
		}
		applied = append(applied, conceptMoveEntry{SourceID: mv.sourceID, TargetID: mv.targetID})
		logLines = append(logLines, fmt.Sprintf("- %s → %s", mv.sourceID, mv.targetID))
	}

	if opts.MoveMapOut != nil {
		*opts.MoveMapOut = moveMap
	}
	result := map[string]interface{}{
		"moves": applied,
	}

	// The moved concept's OWN relative links break when its directory
	// changes: concept_move rewrote inbound links only, which is a
	// half-move (D160). That is every page of an expanded concept, not just
	// its index.md. No flag: a move that leaves the moved body's links
	// broken is simply incomplete, and a flag would preserve that as a
	// supported mode.
	moved := make([]movedConcept, 0, len(valid))
	for _, mv := range valid {
		mc := movedConcept{sourceID: mv.sourceID, targetID: mv.targetID, pages: mv.mappings}
		if mv.expanded {
			mc.targetDir = mv.target.Dir
		}
		moved = append(moved, mc)
	}
	outboundFixed, err := rebaseMovedOutbound(k, moved, moveMap)
	if err != nil {
		return nil, errRes(errorResult("concept_move: " + err.Error()))
	}
	if outboundFixed > 0 {
		result["outbound_rewritten"] = outboundFixed
		logLines = append(logLines, fmt.Sprintf("outbound_links: %d replacement(s) in the moved concept(s)", outboundFixed))
	}

	if rewriteLinks {
		// Curated indexes are not links between concepts, so the backlink
		// pass below never touched them: the source map's index kept
		// listing the moved concept (broken_link) and the destination's did
		// not mention it (index_incomplete). Only maps that asked for a
		// curated index are edited — rewriting prose nobody declared as
		// curated would be an assumption, not a fix (D160).
		if notes := maintainCuratedIndexes(k, applied); len(notes) > 0 {
			result["curated_indexes"] = notes
			logLines = append(logLines, notes...)
		}
	}

	if rewriteLinks {
		touched, totalReplacements, err := rewriteBacklinks(k, moveMap)
		if err != nil {
			// Moves are already applied (and will still be committed by
			// gitWrap only on success); surface the rewrite failure so the
			// caller knows some backlinks may be stale.
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: applied %d move(s) but rewrite_links failed: %v", len(applied), relPathErr(err, k.Root))))
		}
		result["rewritten"] = opts.View.filterRewritten(touched)
		if len(touched) > 0 {
			logLines = append(logLines, fmt.Sprintf("rewrite_links: %d concept(s), %d replacement(s)", len(touched), totalReplacements))
		}
		indexes, err := rewriteIndexLinks(k, moveMap)
		if err != nil {
			return nil, errRes(errorResult(fmt.Sprintf("concept_move: applied %d move(s) but rewriting index links failed: %v", len(applied), relPathErr(err, k.Root))))
		}
		if len(indexes) > 0 {
			result["rewritten_indexes"] = opts.View.filterPaths(indexes)
			logLines = append(logLines, "rewrite_links: index(es) "+strings.Join(indexes, ", "))
		}
	} else {
		var warnings []string
		for _, mv := range valid {
			warnings = append(warnings, fmt.Sprintf("Warning: inbound links to %s are not updated — run lint to find broken links", mv.sourceID))
		}
		result["warning"] = strings.Join(warnings, "\n")
	}

	title := opts.LogTitle
	if title == "" {
		title = fmt.Sprintf("concept_move (%d move(s))", len(applied))
	}
	_ = k.AppendLog(title+":\n"+strings.Join(logLines, "\n"), time.Now())

	if opts.ReportMentions {
		attachMentions(k, result, moveMap, opts.View, opts.MentionCandidates)
	}

	// D312: what the move left behind. Every moved ID is checked, and
	// every old ID as a gone one: a page still linking it (rewrite_links
	// false, or a link the rewrite could not follow) is broken now.
	written := make([]string, 0, len(moveMap))
	gone := make([]string, 0, len(moveMap))
	for oldID, newID := range moveMap {
		written = append(written, newID)
		gone = append(gone, oldID)
	}
	sort.Strings(written)
	sort.Strings(gone)
	f, repaired, _ := repairWritten(k, written, gone, opts.View)
	if f != nil {
		result["findings"] = f
	}
	if len(repaired) > 0 {
		result["repaired"] = repaired
	}
	return result, nil
}

// targetOccupied explains why a move cannot land on targetID, or "" when the
// slot is free. Occupied also means a file ReadConcept cannot parse, or an
// "<id>/" directory holding only assets: moving onto either would silently
// adopt or shadow what is there.
func targetOccupied(k *kb.KB, targetID string, loc kb.ConceptLocation) string {
	if _, err := k.ReadConcept(okf.ConceptID(targetID)); err == nil {
		return "conflict: target already exists: " + targetID
	} else if !errors.Is(err, okf.ErrNotFound) {
		return fmt.Sprintf("concept_move: check target %q: %v", targetID, err)
	}
	if _, err := os.Lstat(loc.File); err == nil {
		return "conflict: target already exists: " + targetID
	} else if !os.IsNotExist(err) {
		return fmt.Sprintf("concept_move: check target %q: %v", targetID, err)
	}
	if _, err := os.Lstat(loc.Dir); err == nil {
		return "conflict: target directory already exists: " + targetID
	} else if !os.IsNotExist(err) {
		return fmt.Sprintf("concept_move: check target directory %q: %v", targetID, err)
	}
	return ""
}

// unseenOccupant words the refusal of a move onto an occupied slot for the
// caller of view: a slot whose occupant the caller cannot read is refused as a
// target outside what the token grants, which names no page and says nothing of
// what is there. A nil view (a whole-KB caller) gets msg.
func unseenOccupant(view *callerView, targetID, msg string) string {
	if view == nil || view.whole || view.visible == nil {
		return msg
	}
	// A directory is no page of the caller's: what it holds is not its to know.
	if view.visible(targetID) && !strings.HasPrefix(msg, "conflict: target directory") {
		return msg
	}
	return deny(denyOutsideScope).Error()
}

// flatParentRefusal words msg, the text of a failed write, for the caller of
// ctx when err is the refusal below a flat page (unseenOccupant).
func flatParentRefusal(ctx requestContext, k *kb.KB, err error, msg string) string {
	var flat *kb.FlatParent
	if !errors.As(err, &flat) {
		return msg
	}
	return unseenOccupant(newCallerView(ctx, k), flat.Parent, msg)
}

// moveTypeViolation refuses a move that re-homes a concept into a strict map
// whose concept_types do not admit its type: the page would only fail the next
// validate, so the move is refused before the filesystem is touched (#921). A
// move inside one map is a rename and a typeless page is a different problem;
// neither is judged here.
func moveTypeViolation(k *kb.KB, m conceptMoveEntry, fm *okf.Frontmatter) error {
	srcMap, _ := conceptMapName(m.SourceID)
	dstMap, ok := conceptMapName(m.TargetID)
	conceptType := fm.Type()
	if !ok || dstMap == srcMap {
		return nil
	}
	meta, err := k.ReadArchiveMetaStrict(dstMap)
	if err != nil {
		return fmt.Errorf("concept_move: %w. Nothing was moved", err)
	}
	if meta == nil || conceptType == "" || strictTypeViolation(meta, dstMap, conceptType) == nil {
		return nil
	}
	return fmt.Errorf("concept_move: %q has type %q, which map %s (strict) does not admit; admitted types: %s. "+
		"Nothing was moved — extend the map's concept_types with map_update, or pick a map that admits the type",
		m.SourceID, conceptType, dstMap, strings.Join(admittedTypes(meta), ", "))
}

func errRes(r ToolResult) *ToolResult { return &r }

// toolConceptMerge folds a satellite into its expanded parent (D160). Consolidating
// a dossier is a routine refactor with no primitive: done by hand it breaks links
// three ways — the merged body's own relative links were relative to the
// satellite's directory, links TO the deleted satellite remain, and so do links
// from sibling satellites. All three are mechanical once the link rule is settled
// (D149), and all three are what rewriteBacklinks already does for a move.
func toolConceptMerge(k *kb.KB) Tool {
	return Tool{
		Name: "concept_merge",
		Description: "Folds a satellite concept into its own expanded parent, in one commit: the satellite's " +
			"body is appended to the parent's index.md under a heading, its own relative links are rebased " +
			"to the parent's directory, every inbound link (markdown and wiki-link, including from sibling " +
			"satellites) is redirected to the parent, and the satellite is deleted. Only a satellite into " +
			"its own parent: arbitrary concept-into-concept merging is out of scope.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["satellite_id", "if_match"],
			"properties": {
				"satellite_id": {"type": "string", "description": "ConceptID of the satellite (3 segments: map/concept/child)"},
				"if_match": {"type": "string", "description": "Expected content-hash of the satellite"},
				"heading": {"type": "string", "description": "Heading the merged body is appended under; defaults to the satellite's title"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				SatelliteID string `json:"satellite_id"`
				IfMatch     string `json:"if_match"`
				Heading     string `json:"heading"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if res, bad := reservedIDRefusal(k, "concept_merge", params.SatelliteID); bad {
				return res, nil
			}
			parts := strings.Split(params.SatelliteID, "/")
			if len(parts) != 3 {
				return errorResult(fmt.Sprintf("concept_merge %q: not a satellite — expected 3 segments (map/concept/child)", params.SatelliteID)), nil
			}
			parentID := okf.ConceptID(strings.Join(parts[:2], "/"))
			parentRel, expanded := k.ConceptRelPath(parentID)
			if !expanded {
				return errorResult(fmt.Sprintf("concept_merge %q: %q is not an expanded concept", params.SatelliteID, parentID)), nil
			}

			satellite, err := k.ReadConcept(okf.ConceptID(params.SatelliteID))
			if err != nil {
				return errorResult(fmt.Sprintf("concept_merge %q: %v", params.SatelliteID, relPathErr(err, k.Root))), nil
			}
			if satellite.ContentHash != params.IfMatch {
				return errorResult(fmt.Sprintf("stale_write: concept_merge %q: if_match %q does not match %q", params.SatelliteID, params.IfMatch, satellite.ContentHash)), nil
			}
			parent, err := k.ReadConcept(parentID)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_merge: read parent %q: %v", parentID, relPathErr(err, k.Root))), nil
			}

			heading := params.Heading
			if heading == "" {
				heading = string(parentID)
				if parsed, parseErr := okf.ParseFrontmatter(satellite.FrontmatterRaw); parseErr == nil && parsed != nil {
					if t, ok := parsed.Get("title"); ok {
						if ts, ok := t.(string); ok && strings.TrimSpace(ts) != "" {
							heading = ts
						}
					}
				}
			}

			// The satellite's own relative links move up one level.
			mergedBody, _ := kb.RewriteOutboundLinks(satellite.Body, okf.IDToPath(okf.ConceptID(params.SatelliteID)), parentRel, nil)
			parentFM, err := okf.ParseFrontmatter(parent.FrontmatterRaw)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_merge: parse parent frontmatter: %v", relPathErr(err, k.Root))), nil
			}
			newParentBody := strings.TrimRight(parent.Body, "\n") + "\n\n## " + heading + "\n\n" + strings.TrimSpace(mergedBody) + "\n"
			moveMap := map[string]string{params.SatelliteID: string(parentID)}
			// Every page the merge writes is checked before the first write:
			// a linker refused after the delete would leave a merge half done,
			// and the restore cannot bring back a satellite git ignores.
			if err := checkMergeCommittable(k, params.SatelliteID, parentID, moveMap); err != nil {
				return errorResult(fmt.Sprintf("concept_merge: %v", relPathErr(err, k.Root))), nil
			}
			if _, err := k.WriteConcept(parentID, parentFM, newParentBody, parent.ContentHash); err != nil {
				return errorResult(fmt.Sprintf("concept_merge: write parent %q: %v", parentID, relPathErr(err, k.Root))), nil
			}
			if err := k.DeleteConcept(okf.ConceptID(params.SatelliteID)); err != nil {
				return errorResult(fmt.Sprintf("concept_merge: delete satellite %q: %v", params.SatelliteID, relPathErr(err, k.Root))), nil
			}

			// Inbound links — including from sibling satellites, which the
			// whole-KB pass covers with no special case.
			touched, replacements, err := rewriteBacklinks(k, moveMap)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_merge: merged %q but redirecting inbound links failed: %v", params.SatelliteID, relPathErr(err, k.Root))), nil
			}
			if _, err := rewriteIndexLinks(k, moveMap); err != nil {
				return errorResult(fmt.Sprintf("concept_merge: merged %q but redirecting index links failed: %v", params.SatelliteID, relPathErr(err, k.Root))), nil
			}
			_ = k.AppendLog(fmt.Sprintf("concept_merge: %s → %s", params.SatelliteID, parentID), time.Now())

			out, _ := json.Marshal(map[string]interface{}{
				"merged_into":  string(parentID),
				"heading":      heading,
				"rewritten":    newCallerView(ctx, k).filterRewritten(touched),
				"replacements": replacements,
			})
			return textResult(string(out)), nil
		},
	}
}

// toolConceptCollapse is the inverse of concept_expand (D160). concept_expand's
// description said there was none, while expanded_as_category actively advises
// going back above 8 children — so the only route was a batch concept_move by
// hand.
//
// Expansion never changes an ID, so neither does this: "<id>/index.md" becomes
// "<id>.md" under the same ID, and no inbound link needs rewriting.
func toolConceptCollapse(k *kb.KB) Tool {
	return Tool{
		Name: "concept_collapse",
		Description: "Turns an expanded concept back into a plain one: \"<id>/index.md\" becomes \"<id>.md\" " +
			"under the SAME ConceptID, so no inbound link changes. The inverse of concept_expand. Refuses " +
			"when the directory still holds satellites, assets or any other file (a hidden one) — none would have a home after the " +
			"collapse — and names them.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id", "if_match"],
			"properties": {
				"id": {"type": "string", "description": "ConceptID to collapse (2 segments: map/concept)"},
				"if_match": {"type": "string", "description": "Expected content-hash of the expanded concept"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID      string `json:"id"`
				IfMatch string `json:"if_match"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			id := okf.ConceptID(params.ID)
			if res, bad := reservedIDRefusal(k, "concept_collapse", params.ID); bad {
				return res, nil
			}
			if len(strings.Split(params.ID, "/")) != 2 {
				return errorResult(fmt.Sprintf("concept_collapse %q: expected exactly 2 segments (map/concept)", params.ID)), nil
			}
			if _, expanded := k.ConceptRelPath(id); !expanded {
				return errorResult(fmt.Sprintf("concept_collapse %q: not an expanded concept", params.ID)), nil
			}
			data, err := k.ReadConcept(id)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			if data.ContentHash != params.IfMatch {
				return errorResult(fmt.Sprintf("stale_write: concept_collapse %q: if_match %q does not match %q", params.ID, params.IfMatch, data.ContentHash)), nil
			}

			// Satellites and assets live in the directory and would have no home.
			var satellites []string
			if err := k.WalkConcepts(func(other okf.ConceptID, _ string) error {
				if strings.HasPrefix(string(other), params.ID+"/") {
					satellites = append(satellites, string(other))
				}
				return nil
			}); err != nil {
				return errorResult(fmt.Sprintf("concept_collapse: walk: %v", relPathErr(err, k.Root))), nil
			}
			if len(satellites) > 0 {
				sort.Strings(satellites)
				return errorResult(fmt.Sprintf("concept_collapse %q: still holds %d satellite(s) — merge or move them first: %s",
					params.ID, len(satellites), strings.Join(satellites, ", "))), nil
			}
			assets, assetErr := k.ListAssets(id)
			if assetErr != nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: %v", params.ID, assetErr)), nil
			}
			if len(assets) > 0 {
				names := make([]string, 0, len(assets))
				for _, a := range assets {
					names = append(names, a.Path)
				}
				sort.Strings(names)
				return errorResult(fmt.Sprintf("concept_collapse %q: still owns %d asset(s), which only an expanded concept can hold — remove them with asset_delete first: %s",
					params.ID, len(assets), strings.Join(names, ", "))), nil
			}

			dirAbs, err := k.ResolvePath(params.ID)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			flatAbs, err := k.ResolvePath(okf.IDToPath(id))
			if err != nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			// A dangling <id>.md link reads as absent to os.Stat and the
			// rename would write through it (D1025).
			for _, rel := range []string{params.ID, okf.IDToPath(id)} {
				if err := k.RejectSymlinkedConceptPath(rel); err != nil {
					return errorResult(fmt.Sprintf("concept_collapse %q: %v", params.ID, relPathErr(err, k.Root))), nil
				}
			}
			if _, statErr := os.Stat(flatAbs); statErr == nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: %s.md already exists (expanded_ambiguous) — remove one form first", params.ID, params.ID)), nil
			}
			// Anything ListAssets does not count (a hidden file, an empty
			// subdirectory) would make the final Remove fail after index.md
			// already moved: refuse before touching anything (D270).
			entries, err := os.ReadDir(dirAbs)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			var leftover, junk []string
			for _, e := range entries {
				switch {
				case e.Name() == "index.md":
				case kb.IsJunkPath(e.Name()) || (e.IsDir() && kb.IsJunkPath(e.Name()+"/x")):
					// Editor junk (a Finder .DS_Store) is no tool's to delete and
					// no content: it goes with the directory (#1377).
					junk = append(junk, e.Name())
				default:
					leftover = append(leftover, e.Name())
				}
			}
			if len(leftover) > 0 {
				return errorResult(fmt.Sprintf("concept_collapse %q: the directory still holds %s, which would have no home after the collapse — remove it first",
					params.ID, strings.Join(leftover, ", "))), nil
			}
			if err := k.CheckCommittable(flatAbs); err != nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: %v", params.ID, err)), nil
			}
			for _, name := range junk {
				if err := os.RemoveAll(filepath.Join(dirAbs, name)); err != nil {
					return errorResult(fmt.Sprintf("concept_collapse %q: remove %s: %v", params.ID, name, relPathErr(err, k.Root))), nil
				}
			}
			if err := os.Rename(filepath.Join(dirAbs, "index.md"), flatAbs); err != nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: move index.md: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			if err := os.Remove(dirAbs); err != nil {
				return errorResult(fmt.Sprintf("concept_collapse %q: remove the now-empty directory: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			_ = k.AppendLog("concept_collapse: "+params.ID, time.Now())

			out, _ := json.Marshal(map[string]interface{}{
				"id":   params.ID,
				"path": okf.IDToPath(id),
			})
			return textResult(string(out)), nil
		},
	}
}

// maintainCuratedIndexes removes the moved concept's entry from the source map's
// curated index and appends one to the destination's (D160). Every curated
// index must list its map's concepts (index_incomplete is always on, D907), so
// every curated index is maintained; a generated one (D301) is the server's
// and gitWrap rewrites it. Returns one human-readable note per action.
//
// Both edits are conservative. A source line is removed only when the moved
// concept is its ONLY link: a line citing two concepts is prose the operator
// wrote, so it is kept and reported instead. The destination entry is appended
// under a "## Moved here" heading created if absent — Cartographer cannot know the
// right thematic section, and a wrong placement in a curated document is worse
// than an obvious one at the end.
func maintainCuratedIndexes(k *kb.KB, applied []conceptMoveEntry) []string {
	var notes []string
	curated := func(mapName string) bool {
		contract, err := k.ReadMapContract(mapName)
		return err == nil && contract.Index != kb.IndexGenerated
	}
	for _, mv := range applied {
		srcMap, srcOK := conceptMapName(mv.SourceID)
		dstMap, dstOK := conceptMapName(mv.TargetID)
		if !srcOK || !dstOK || srcMap == dstMap {
			continue
		}
		if curated(srcMap) {
			removed, kept, err := removeCuratedEntry(k, srcMap, okf.ConceptID(mv.SourceID))
			switch {
			case err != nil:
				notes = append(notes, fmt.Sprintf("curated index %s/index.md: %v", srcMap, err))
			case removed:
				notes = append(notes, fmt.Sprintf("curated index %s/index.md: removed the entry for %s", srcMap, mv.SourceID))
			case kept != "":
				notes = append(notes, fmt.Sprintf("curated index %s/index.md: kept a line citing %s alongside other concepts, edit it by hand: %q", srcMap, mv.SourceID, kept))
			}
		}
		if curated(dstMap) {
			if err := appendCuratedEntry(k, dstMap, okf.ConceptID(mv.TargetID)); err != nil {
				notes = append(notes, fmt.Sprintf("curated index %s/index.md: %v", dstMap, err))
			} else {
				notes = append(notes, fmt.Sprintf("curated index %s/index.md: added an entry for %s", dstMap, mv.TargetID))
			}
		}
	}
	return notes
}

// conceptMapName returns a concept's map name, and false when the ID has none.
func conceptMapName(id string) (string, bool) {
	parts := strings.Split(id, "/")
	if len(parts) < 2 {
		return "", false
	}
	return parts[0], true
}

// removeCuratedEntry drops the entry whose only link is id: its line and the
// lines that continue it (see entryEnd), reporting kept when a line cites id
// alongside other concepts, or when a nested item under the entry cites another
// concept: dropping that item would remove an entry that is not id's (D344).
func removeCuratedEntry(k *kb.KB, mapName string, id okf.ConceptID) (removed bool, kept string, err error) {
	removed, kept, _, err = removeCuratedEntryAt(k, mapName, id)
	return removed, kept, err
}

// removeCuratedEntryAt is removeCuratedEntry that also says the line of the
// index file (1-based) the kept entry sits on, for a caller that must not
// quote the line itself.
// write, when given, stores the new index instead of PatchIndex.
func removeCuratedEntryAt(k *kb.KB, mapName string, id okf.ConceptID, write ...func(content string) error) (removed bool, kept string, keptLine int, err error) {
	content, hash, err := k.IndexHash(mapName)
	if err != nil {
		return false, "", 0, errors.New("unreadable: " + relPathErr(err, k.Root, k.DataRoot()))
	}
	fmRaw, body, hasFM := okf.SplitFrontmatter(content)
	newBody, removed, kept, bodyLine := dropEntryLines(k, mapName+"/index.md", body, id)
	if kept != "" {
		keptLine = strings.Count(content, "\n") - strings.Count(body, "\n") + bodyLine
	}
	if !removed {
		return false, kept, keptLine, nil
	}
	// A write failure is an *fs.PathError with the data directory in it, and the
	// callers print the error into a note: scrubErr keeps the chain (a stale
	// write stays okf.ErrStaleWrite) and hides the path.
	if content = joinIndex(fmRaw, hasFM, newBody); len(write) > 0 {
		err = write[0](content)
	} else {
		_, err = k.PatchIndex(mapName, hash, content)
	}
	return err == nil, kept, keptLine, scrubErr(err, k.Root, k.DataRoot())
}

// dropEntryLines is the line removal of removeCuratedEntry on an index body
// (indexPath resolves its relative links): the entry whose only link is id goes,
// with the lines that continue it; kept is a line that cites id alongside other
// concepts, left as written (keptLine is its 1-based line of the body). Links are
// read from the body with its fenced blocks and code spans masked once, the
// reading lint's own link check uses, so an example in a fence is no entry.
func dropEntryLines(k *kb.KB, indexPath, body string, id okf.ConceptID) (newBody string, removed bool, kept string, keptLine int) {
	lines := strings.Split(body, "\n")
	masked := strings.Split(kb.MaskCodeSpans(body), "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		targets := kb.ExtractLinks(masked[i], indexPath, k.AssetExists)
		if !targetsInclude(targets, id) {
			out = append(out, line)
			continue
		}
		end := entryEnd(lines, i)
		if len(targets) > 1 || continuationCitesOther(k, indexPath, masked[i+1:end], id) {
			kept, keptLine = strings.TrimSpace(line), i+1
			out = append(out, line)
			continue
		}
		removed = true
		i = end - 1
	}
	return strings.Join(out, "\n"), removed, kept, keptLine
}

// mayRewriteIndex says whether the caller may rewrite the curated index of a
// map, as index_patch asks (policy.go): a grant on the map with no type, since
// the index lists pages of every type. No principal is a trusted local caller.
func mayRewriteIndex(ctx requestContext, k *kb.KB, mapName string) bool {
	p := auth.PrincipalFromContext(ctx)
	if p.ID == "" || p.Policy.Admin {
		return true
	}
	journalName := ""
	if meta, err := k.ReadArchiveMeta(mapName); err == nil {
		if kind, _ := meta.Get("kind"); kind == "journal" {
			mapName, journalName = "", mapName
		}
	}
	// A drafts-only rule is accepted: dropDeletedEntry only removes the line of
	// the page just authorized as a draft, and authorizeShaped already refused
	// a delete of any other page. index_patch itself ignores the rule.
	unrestricted, draftsOnly := p.Policy.WriteMatch(kbName(k), mapName, journalName, "")
	return unrestricted || draftsOnly
}

// dropDeletedEntry removes the line that links a retired concept from its map's
// curated index, in the same commit as the write that retires it: a delete
// (concept_delete, concept_batch; D714, #1764) or a supersede (#2512). A
// generated index is the server's and is left alone, and so is the index of a
// caller whose grant is narrower than the map (type-narrowed): the write stands
// and a note says the line is still there. An expanded concept's own index is a
// concept in the graph: a satellite still listed there is an inbound link that
// refuses a delete, and the index of a deleted expanded concept goes with it.
// Returns one note, or "" when there was nothing to do; a failed edit is a note,
// not an error: the write stands and, after a delete, the write gate's
// broken_link names the line.
func dropDeletedEntry(ctx requestContext, k *kb.KB, id string, write ...func(content string) error) string {
	mapName, ok := conceptMapName(id)
	if !ok || strings.Count(id, "/") != 1 {
		return ""
	}
	contract, err := k.ReadMapContract(mapName)
	if err != nil || contract.Index == kb.IndexGenerated {
		return ""
	}
	indexPath := mapName + "/index.md"
	if !mayRewriteIndex(ctx, k, mapName) {
		if content, _, err := k.IndexHash(mapName); err == nil && indexLinks(k, mapName, content, okf.ConceptID(id)) {
			return fmt.Sprintf("curated index %s: still lists %s, not edited: rewriting it needs a token for the whole map", indexPath, id)
		}
		return ""
	}
	removed, kept, keptLine, err := removeCuratedEntryAt(k, mapName, okf.ConceptID(id), write...)
	switch {
	case err != nil:
		return fmt.Sprintf("curated index %s: %v", indexPath, err)
	case removed:
		return fmt.Sprintf("curated index %s: removed the entry for %s", indexPath, id)
	case kept != "":
		return fmt.Sprintf("curated index %s: line %d cites %s alongside other concepts, kept: edit it by hand", indexPath, keptLine, id)
	}
	return ""
}

// entryEnd returns the index just past the list item that starts at lines[i]:
// the non-blank lines after it that are indented deeper than it, which covers a
// wrapped description and a nested sub-list. A blank line, or a line indented at
// or shallower than the item (its next sibling, its parent), ends it. A
// flush-left "lazy" continuation is not recognised: by indentation alone it
// cannot be told from the paragraph that follows.
func entryEnd(lines []string, i int) int {
	indent := indentWidth(lines[i])
	end := i + 1
	for end < len(lines) && strings.TrimSpace(lines[end]) != "" && indentWidth(lines[end]) > indent {
		end++
	}
	return end
}

// indentWidth is the width of a line's leading whitespace in columns, a tab
// advancing to the next multiple of four.
func indentWidth(line string) int {
	w := 0
	for _, r := range line {
		switch r {
		case ' ':
			w++
		case '\t':
			w += 4 - w%4
		default:
			return w
		}
	}
	return w
}

// continuationCitesOther reports whether any of the continuation lines links a
// concept other than id.
func continuationCitesOther(k *kb.KB, indexPath string, continuation []string, id okf.ConceptID) bool {
	for _, line := range continuation {
		for _, t := range kb.ExtractLinks(line, indexPath, k.AssetExists) {
			if !targetsInclude([]okf.ConceptID{t}, id) {
				return true
			}
		}
	}
	return false
}

// targetsInclude reports whether a line's link targets name id, directly or
// through the expanded "<id>/index" form.
func targetsInclude(targets []okf.ConceptID, id okf.ConceptID) bool {
	for _, t := range targets {
		if t == id || strings.TrimSuffix(string(t), "/index") == string(id) {
			return true
		}
	}
	return false
}

// indexLinks reports whether a line of the map's index content already links id
// (same matching as removeCuratedEntry).
func indexLinks(k *kb.KB, mapName, content string, id okf.ConceptID) bool {
	_, body, _ := okf.SplitFrontmatter(content)
	indexPath := mapName + "/index.md"
	for _, line := range strings.Split(body, "\n") {
		if targetsInclude(kb.ExtractLinks(line, indexPath, k.AssetExists), id) {
			return true
		}
	}
	return false
}

// curatedEntryLine renders "- [title](rel.md)" for id, the title falling back
// to the id.
func curatedEntryLine(k *kb.KB, mapName string, id okf.ConceptID) string {
	title := string(id)
	if data, readErr := k.ReadConcept(id); readErr == nil {
		if parsed, parseErr := okf.ParseFrontmatter(data.FrontmatterRaw); parseErr == nil && parsed != nil {
			if t, ok := parsed.Get("title"); ok {
				if ts, ok := t.(string); ok && strings.TrimSpace(ts) != "" {
					title = ts
				}
			}
		}
	}
	// From a map index an expanded concept is "<concept>.md" — the form D149 WP3
	// settled, and the one index_incomplete accepts.
	rel := strings.TrimPrefix(string(id), mapName+"/") + ".md"
	return fmt.Sprintf("- [%s](%s)", title, rel)
}

// appendCuratedEntry adds an entry for id under a "## Moved here" heading.
func appendCuratedEntry(k *kb.KB, mapName string, id okf.ConceptID) error {
	_, err := appendCuratedEntries(k, mapName, "## Moved here", []okf.ConceptID{id})
	return err
}

// appendCuratedEntries adds one entry per id, in order, under heading (created
// at the end of the body if absent): one IndexHash and one PatchIndex for the
// whole list. It returns the index content as it was before the edit, so a
// caller that must undo it can (concept_batch, D714).
func appendCuratedEntries(k *kb.KB, mapName, heading string, ids []okf.ConceptID) (before string, err error) {
	content, hash, err := k.IndexHash(mapName)
	if err != nil {
		return "", errors.New("unreadable: " + relPathErr(err, k.Root, k.DataRoot()))
	}
	fmRaw, body, hasFM := okf.SplitFrontmatter(content)
	entries := make([]string, len(ids))
	for i, id := range ids {
		entries[i] = curatedEntryLine(k, mapName, id)
	}
	block := strings.Join(entries, "\n")
	if nb, found := insertUnderHeading(body, heading, block); found {
		body = nb
	} else {
		body = strings.TrimRight(body, "\n") + "\n\n" + heading + "\n\n" + block + "\n"
	}
	// As in removeCuratedEntryAt: the text loses the data directory, the chain
	// stays (applyIndexEntries and batchWriteError test it for ErrStaleWrite).
	_, err = k.PatchIndex(mapName, hash, joinIndex(fmRaw, hasFM, body))
	return content, scrubErr(err, k.Root, k.DataRoot())
}

// insertUnderHeading puts block at the end of heading's section: after the
// last non-blank line before the next heading of level 2 or lower (D714). The
// heading is a whole-line match outside code fences, so prose that mentions it
// does not count; found is false when no such line exists.
func insertUnderHeading(body, heading, block string) (string, bool) {
	// A CRLF index keeps its line ending: split on "\n", the "\r" stays on each
	// line, and the inserted lines carry it too.
	eol := ""
	if strings.Contains(body, "\r\n") {
		eol = "\r"
	}
	lines := strings.Split(body, "\n")
	inFence := false
	start, end := -1, len(lines)
	for i, line := range lines {
		t := strings.TrimRight(line, " \t\r")
		if strings.HasPrefix(strings.TrimLeft(t, " "), "```") || strings.HasPrefix(strings.TrimLeft(t, " "), "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if start < 0 {
			if t == heading {
				start = i
			}
			continue
		}
		if strings.HasPrefix(t, "# ") || strings.HasPrefix(t, "## ") || t == "#" || t == "##" {
			end = i
			break
		}
	}
	if start < 0 {
		return body, false
	}
	last := start
	for i := start + 1; i < end; i++ {
		if strings.TrimSpace(lines[i]) != "" {
			last = i
		}
	}
	out := append([]string{}, lines[:last+1]...)
	if last == start {
		out = append(out, eol)
	}
	for _, bl := range strings.Split(block, "\n") {
		out = append(out, bl+eol)
	}
	if end < len(lines) {
		out = append(out, eol)
		out = append(out, lines[end:]...)
	} else {
		out = append(out, "")
	}
	return strings.Join(out, "\n"), true
}

// pendingIndexEntry is one concept that asked for an index_entry.
type pendingIndexEntry struct {
	id      string
	mapName string
	note    string // set at preflight when no edit is needed; else filled on write
	add     bool   // an entry will be appended
}

// planIndexEntry decides, before anything is written, what index_entry does
// for a created concept (D714): refuses a top-level id, an id whose first
// folder is not a Map (services/ or no _map.md) or an unreadable curated
// index, notes a generated index or an existing link, else schedules
// an append.
func planIndexEntry(k *kb.KB, id string) (pendingIndexEntry, error) {
	mapName, ok := conceptMapName(id)
	if !ok {
		return pendingIndexEntry{}, fmt.Errorf("'index_entry' needs a concept inside a map")
	}
	p := pendingIndexEntry{id: id, mapName: mapName}
	// The services/ tree is the service registry, never a Map: it has no
	// descriptor and no index, so say that instead of a read error.
	if kb.IsServicesID(okf.ConceptID(id)) {
		return p, fmt.Errorf("'index_entry': %s/ is not a Map, so it has no index to add an entry to: drop index_entry", mapName)
	}
	contract, err := k.ReadMapContract(mapName)
	if err != nil {
		// A first folder with no descriptor is no Map. A descriptor or an
		// index that exists and cannot be read stays an "unreadable" error.
		if errors.Is(err, okf.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return p, fmt.Errorf("'index_entry': %s/ is not a Map (no _map.md): drop index_entry, or create the Map first", mapName)
		}
		return p, fmt.Errorf("'index_entry': %s/index.md unreadable: %s", mapName, relPathErr(err, k.Root, k.DataRoot()))
	}
	if contract.Index == kb.IndexGenerated {
		p.note = fmt.Sprintf("%s/index.md is generated: it will list %s", mapName, id)
		return p, nil
	}
	content, _, err := k.IndexHash(mapName)
	if err != nil {
		return p, fmt.Errorf("'index_entry': %s/index.md unreadable: %s", mapName, relPathErr(err, k.Root, k.DataRoot()))
	}
	if indexLinks(k, mapName, content, okf.ConceptID(id)) {
		p.note = fmt.Sprintf("curated index %s/index.md: already links %s, no entry added", mapName, id)
		return p, nil
	}
	p.add = true
	p.note = fmt.Sprintf("curated index %s/index.md: added an entry for %s", mapName, id)
	return p, nil
}

// applyIndexEntries appends the scheduled entries, one patch per map, in
// request order. On failure it restores the indexes it already patched and
// returns the error. Index files are not covered by WriteConceptBatch's own
// rollback (it restores only what it wrote), so the restore must happen here.
func applyIndexEntries(k *kb.KB, pending []pendingIndexEntry) error {
	var order []string
	byMap := map[string][]okf.ConceptID{}
	for _, p := range pending {
		if !p.add {
			continue
		}
		if _, seen := byMap[p.mapName]; !seen {
			order = append(order, p.mapName)
		}
		byMap[p.mapName] = append(byMap[p.mapName], okf.ConceptID(p.id))
	}
	type undo struct{ mapName, before string }
	var done []undo
	fail := func(err error) error {
		for i := len(done) - 1; i >= 0; i-- {
			u := done[i]
			_, hash, herr := k.IndexHash(u.mapName)
			if herr == nil {
				_, herr = k.PatchIndex(u.mapName, hash, u.before)
			}
			if herr != nil {
				err = fmt.Errorf("%w (and restoring %s/index.md failed: %s)", err, u.mapName, relPathErr(herr, k.Root, k.DataRoot()))
			}
		}
		return err
	}
	for _, mapName := range order {
		if indexPatchHook != nil {
			if err := indexPatchHook(mapName); err != nil {
				return fail(fmt.Errorf("%s/index.md: %w", mapName, err))
			}
		}
		before, err := appendCuratedEntries(k, mapName, kb.NewPagesHeading, byMap[mapName])
		if err != nil {
			return fail(fmt.Errorf("%s/index.md: %w", mapName, err))
		}
		done = append(done, undo{mapName, before})
	}
	return nil
}

// indexPatchHook is a test seam: it runs before each map's index edit in
// applyIndexEntries so a test can fail the Nth one.
var indexPatchHook func(mapName string) error

// indexEntryNotes lists the per-concept notes in request order.
func indexEntryNotes(pending []pendingIndexEntry) []string {
	var notes []string
	for _, p := range pending {
		notes = append(notes, p.note)
	}
	return notes
}

// joinIndex reassembles an index file from its frontmatter and body.
func joinIndex(fmRaw string, hasFM bool, body string) string {
	if !hasFM {
		return body
	}
	return "---\n" + strings.TrimSuffix(fmRaw, "\n") + "\n---\n" + body
}

// relationMoved reports that a superseded_by or provenance entry of fm names a
// moved concept, so rewriteBacklinks writes the page.
func relationMoved(fm *okf.Frontmatter, moveMap map[string]string) bool {
	if v, ok := fm.Get("superseded_by"); ok {
		if old, ok := v.(string); ok && moveMap[old] != "" {
			return true
		}
	}
	return slices.ContainsFunc(kb.ProvenanceEntries(fm), func(e string) bool { return moveMap[e] != "" })
}

// unparsedLinkersRefusal precedes the list of linkers whose links cannot be
// rewritten; a move and a merge refuse them before their first write.
const unparsedLinkersRefusal = "nothing moved: these pages link to a moved concept but their frontmatter does not parse, so their links cannot be rewritten; fix them first: "

// checkMergeCommittable refuses a concept_merge that would fail or be lost
// after its first write: a page rewriteBacklinks cannot rewrite, or the parent
// or a linker git ignores.
func checkMergeCommittable(k *kb.KB, satelliteID string, parentID okf.ConceptID, moveMap map[string]string) error {
	ids := []okf.ConceptID{parentID}
	var bad []string
	if err := k.WalkConceptsLinkingTo([]okf.ConceptID{okf.ConceptID(satelliteID)}, []okf.ConceptID{parentID}, func(id okf.ConceptID, basePath, content string) error {
		if string(id) == satelliteID || id == parentID {
			return nil
		}
		fmRaw, body, _ := okf.SplitFrontmatter(content)
		_, n := kb.RewriteLinks(body, basePath, moveMap, k.AssetExists)
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil && n > 0 {
			bad = append(bad, fmt.Sprintf("%s (%v)", id, err))
		}
		if n > 0 || (err == nil && relationMoved(fm, moveMap)) {
			ids = append(ids, id)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("list linkers: %w", err)
	}
	if len(bad) > 0 {
		return errors.New(unparsedLinkersRefusal + strings.Join(bad, "; "))
	}
	files := make([]string, 0, len(ids))
	for _, id := range ids {
		loc, err := k.LocateConcept(id)
		if err != nil {
			return fmt.Errorf("check %q: %w", id, err)
		}
		files = append(files, loc.File)
	}
	return k.CheckCommittable(files...)
}

// rewriteBacklinks rewrites every markdown/wiki-link whose resolved target is
// a key in moveMap (old ID → new ID, D72 WP1), in the post-move state, so a
// moved concept is visited at its new location. Only the concepts that can
// need it are read (D248): those the link graph says link to an old id, those
// whose superseded_by names one, and the moved concepts themselves (their own
// links to co-moved targets, D160) — in walk order, so the rewritten list is
// the one a whole-KB pass would produce. Concepts with at least one
// replacement are written back through kb.WriteConcept — if_match is the
// content-hash just read, guarding against a concurrent external write.
// Content writes are never best-effort: the first write failure aborts the
// pass and is returned as an error. Returns the list of touched concepts and
// the total number of replacements performed.
func rewriteBacklinks(k *kb.KB, moveMap map[string]string) ([]rewrittenConcept, int, error) {
	var touched []rewrittenConcept
	total := 0

	oldIDs := make([]okf.ConceptID, 0, len(moveMap))
	newIDs := make([]okf.ConceptID, 0, len(moveMap))
	for old, moved := range moveMap {
		oldIDs = append(oldIDs, okf.ConceptID(old))
		newIDs = append(newIDs, okf.ConceptID(moved))
	}

	err := k.WalkConceptsLinkingTo(oldIDs, newIDs, func(id okf.ConceptID, basePath, content string) error {
		fmRaw, body, _ := okf.SplitFrontmatter(content)
		newBody, count := kb.RewriteLinks(body, basePath, moveMap, k.AssetExists)
		// superseded_by is a relation, not a link (D243), but it names a
		// concept all the same: a moved successor must not leave it dangling.
		// The frontmatter is parsed only when there is something to rewrite.
		if count == 0 && !strings.Contains(fmRaw, "superseded_by") && !strings.Contains(fmRaw, "provenance") {
			return nil
		}

		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			if count == 0 {
				return nil // nothing in the body to fix, and no relation to read
			}
			return fmt.Errorf("parse frontmatter %q: %w", id, err)
		}
		if v, ok := fm.Get("superseded_by"); ok {
			if old, ok := v.(string); ok {
				if moved, ok := moveMap[old]; ok {
					fm.Set("superseded_by", moved)
					count++
				}
			}
		}
		// A source citation is a relation too (D278): the provenance entry
		// that names a moved concept follows it, so the Source does not
		// become source_uncited (#1510).
		if entries := kb.ProvenanceEntries(fm); len(entries) > 0 {
			rewritten, changed := make([]string, 0, len(entries)), 0
			for _, e := range entries {
				if moved, ok := moveMap[e]; ok {
					e = moved
					changed++
				}
				// A page citing both ends of a merge would cite the target twice.
				if !slices.Contains(rewritten, e) {
					rewritten = append(rewritten, e)
				}
			}
			if changed > 0 {
				raw, _ := fm.Get("provenance")
				if _, wasScalar := raw.(string); wasScalar && len(rewritten) == 1 {
					fm.Set("provenance", rewritten[0]) // a scalar stays a scalar
				} else {
					fm.Set("provenance", rewritten)
				}
				count += changed
			}
		}
		if count == 0 {
			return nil
		}

		ifMatch := okf.ContentHash(content)
		if _, err := k.WriteConcept(id, fm, newBody, ifMatch); err != nil {
			return fmt.Errorf("write %q: %w", id, err)
		}

		touched = append(touched, rewrittenConcept{ID: string(id), Replacements: count})
		total += count
		return nil
	})
	if err != nil {
		return touched, total, err
	}

	return touched, total, nil
}

// rewriteIndexLinks redirects the links to a moved concept in the root and
// every map's index.md. Indexes are not concepts, so rewriteBacklinks never
// reads them, and maintainCuratedIndexes only edits the source and target
// maps: an index of a third map citing the concept kept the old path, a
// broken_link with no mechanical fix. Pointing an existing link at where its
// target now lives adds or removes no entry (D160 is about entries). Returns
// the index paths written ("" is the root).
func rewriteIndexLinks(k *kb.KB, moveMap map[string]string) ([]string, error) {
	maps, err := k.ListArchives()
	if err != nil {
		return nil, err
	}
	var touched []string
	for _, name := range append([]string{""}, maps...) {
		content, hash, err := k.IndexHash(name)
		if err != nil {
			continue // no index.md: nothing to redirect
		}
		fmRaw, body, hasFM := okf.SplitFrontmatter(content)
		basePath := "index.md"
		if name != "" {
			basePath = name + "/index.md"
		}
		newBody, n := kb.RewriteLinks(body, basePath, moveMap, k.AssetExists)
		if n == 0 {
			continue
		}
		if _, err := k.PatchIndex(name, hash, joinIndex(fmRaw, hasFM, newBody)); err != nil {
			return touched, fmt.Errorf("%s: %w", basePath, err)
		}
		if name == "" {
			touched = append(touched, "index.md")
		} else {
			touched = append(touched, basePath)
		}
	}
	return touched, nil
}

// --- concept_batch ---

// conceptBatchMaxOps bounds the number of operations in one concept_batch
// call; conceptBatchMaxTotalBytes bounds the aggregate decoded size (final
// frontmatter + body, summed across every operation) — both conservative,
// named limits so a runaway batch is rejected deterministically during
// preflight rather than after partially touching the filesystem (D125 WP1).
const (
	conceptBatchMaxOps = 50
	// conceptBatchMaxTotalBytes is kept comfortably under the stdio
	// transport's 1 MiB max JSON-RPC line (server.go's scanner buffer): the
	// full request, including this content plus per-operation JSON
	// structure/escaping, must still fit in one line.
	conceptBatchMaxTotalBytes = 512 * 1024 // 512 KiB
)

// batchOperationRequest is one entry of concept_batch's "operations" array:
// "write" mirrors concept_write's frontmatter/body/if_match triple (if_match
// absent means create-only; updating an existing concept requires it);
// "patch" mirrors concept_patch's required if_match, optional frontmatter
// shallow merge, and single/batch old_string/new_string/edits Edit-tool
// semantics (D125 WP1).
type batchOperationRequest struct {
	Op          string                 `json:"op"`
	ID          string                 `json:"id"`
	Frontmatter map[string]interface{} `json:"frontmatter"`
	FMAppend    map[string]interface{} `json:"frontmatter_append"`
	FMRemove    map[string]interface{} `json:"frontmatter_remove"`
	Unset       []string               `json:"unset"`
	Body        string                 `json:"body"`
	IfMatch     string                 `json:"if_match"`
	OldString   string                 `json:"old_string"`
	NewString   string                 `json:"new_string"`
	ReplaceAll  bool                   `json:"replace_all"`
	Edits       []patchEditItem        `json:"edits"`
	IndexEntry  bool                   `json:"index_entry"`
	// Force, on a delete operation, lifts the cross-KB part of inbound_links;
	// on a write operation, it waives degraded_rewrite.
	Force bool `json:"force"`
}

// batchOpBytes is what one operation adds to the batch's aggregate size. A
// write counts its final body and frontmatter; a patch counts what the caller
// sent (the edits, plus the frontmatter when it changes it), not the full body
// after the patch, so fifteen one-line patches on large concepts are not
// rejected for bytes they never transmitted (D318). The limit bounds the
// request line, not the result.
func batchOpBytes(op batchOperationRequest, hasEdits bool, body string, fm *okf.Frontmatter) int {
	if op.Op != "patch" {
		return len(body) + len(fm.Serialize())
	}
	n := len(op.OldString) + len(op.NewString)
	if hasEdits {
		for _, e := range op.Edits {
			n += len(e.OldString) + len(e.NewString)
		}
	}
	if len(op.Frontmatter) > 0 || len(op.FMAppend) > 0 || len(op.FMRemove) > 0 || len(op.Unset) > 0 {
		n += len(fm.Serialize())
	}
	return max(n, 1)
}

// batchResultEntry is one applied operation's reported outcome, in request order.
type batchResultEntry struct {
	ID          string        `json:"id"`
	ContentHash string        `json:"content_hash"`
	Findings    []findingOut  `json:"findings,omitempty"`
	Repaired    []repairedOut `json:"repaired,omitempty"`
	Deleted     bool          `json:"deleted,omitempty"`
	// Expanded marks the entry of an expand operation.
	Expanded bool `json:"expanded,omitempty"`
}

func toolConceptBatch(k *kb.KB, facts *factFinder) Tool {
	return Tool{
		Name: "concept_batch",
		Description: "All-or-nothing write/patch/delete/expand of distinct concepts: one commit. " +
			fmt.Sprintf("At most %d operations and %s of content per call (a patch counts its edits). ", conceptBatchMaxOps, byteBudget(conceptBatchMaxTotalBytes)) +
			"Each op is 'write' (frontmatter, body; no if_match = create-only), 'patch' (if_match required; the concept_patch fields), 'delete' (id) or 'expand' (id; after a creating write of that id, creates it expanded). " +
			"A creating 'write' may set index_entry. Not covered: move, assets, index edits. Returns id, content_hash, findings per op. " +
			"A write losing half a page or a ## is refused (degraded_rewrite) unless force. dry_run previews (plan_hash).",
		Previews: batchDryRun,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["operations"],
			"properties": {
				"dry_run": {"type": "boolean", "description": "Judge the batch, return plan_hash, commit nothing."},
				"plan_hash": {"type": "string", "description": "From a dry run: refused as stale_plan if a touched page moved."},
				"operations": {
					"type": "array",
					"description": "Distinct concept IDs, applied atomically.",
					"items": {
						"type": "object",
						"required": ["op", "id"],
						"properties": {
							"op": {"type": "string"},
							"id": {"type": "string"},
							"frontmatter": {"type": "object"},
							"frontmatter_append": {"type": "object"},
							"frontmatter_remove": {"type": "object"},
							"unset": {"type": "array", "items": {"type": "string"}},
							"body": {"type": "string"},
							"if_match": {"type": "string"},
							"force": {"type": "boolean", "description": "delete: lifts cross-KB inbound_links; write: waives degraded_rewrite"},
							"index_entry": {"type": "boolean"},
							"old_string": {"type": "string"},
							"new_string": {"type": "string"},
							"replace_all": {"type": "boolean"},
							"edits": {
								"type": "array",
								"items": {
									"type": "object",
									"required": ["old_string", "new_string"],
									"properties": {
										"old_string": {"type": "string"},
										"new_string": {"type": "string"},
										"replace_all": {"type": "boolean"}
									}
								}
							}
						}
					}
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Operations []json.RawMessage `json:"operations"`
				DryRun     bool              `json:"dry_run"`
				PlanHash   string            `json:"plan_hash"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			caps := batchCaps{maxOps: conceptBatchMaxOps, maxBytes: conceptBatchMaxTotalBytes, overHint: importSessionHint}
			if err := caps.checkCount(len(params.Operations)); err != nil {
				return errorResult(err.Error()), nil
			}
			// plan_hash pre-pass: under the KB lock gitWrap holds, on the state
			// the write starts from. Only a dry run or a call that passes a
			// plan_hash pays for it, so a plain call is unchanged.
			var planHash string
			if params.DryRun || params.PlanHash != "" {
				ids := batchOperationIDs(params.Operations)
				if params.DryRun {
					if msg := previewIgnoredPaths(ctx, k, ids); msg != "" {
						return errorResult(msg), nil
					}
				}
				h, err := batchPlanHash(k, ids)
				if err != nil {
					return errorResult(fmt.Sprintf("plan_hash: %v", relPathErr(err, k.Root))), nil
				}
				if params.PlanHash != "" && params.PlanHash != h {
					return errorResult("stale_plan: a page this batch touches changed since the dry run (plan_hash does not match); run the dry run again and use its new plan_hash"), nil
				}
				planHash = h
			}

			prep, err := batchPreflight(ctx, k, params.Operations, caps, nil)
			if err != nil {
				return errorResult(err.Error()), nil
			}
			response, err := batchApply(ctx, k, facts, prep, batchLogMessage("concept_batch", prep))
			if err != nil {
				return errorResult(err.Error()), nil
			}
			if params.DryRun {
				response["dry_run"] = true
				response["plan_hash"] = planHash
			}
			return jsonResult(response), nil
		},
	}
}

// batchCaps are the limits one batchPreflight call enforces: concept_batch
// passes its two constants, a staged import passes its own.
type batchCaps struct {
	maxOps   int // operations per call
	maxBytes int // aggregate decoded content per call
	// overHint ends the two over-cap refusals: where to go for more than one call.
	overHint string
	// opLabel, when set, words the operation at index i in refusals in place of
	// "operation <i+1> of <n>" (the commit of a staged import names the chunk).
	opLabel func(i int) string
}

// checkCount refuses an empty operation list or one over the operation cap.
func (c batchCaps) checkCount(n int) *batchRefusal {
	if n == 0 {
		return refusal("'operations' cannot be empty")
	}
	if n > c.maxOps {
		return refusal(fmt.Sprintf("'operations' has %d entries, exceeding the max of %d%s", n, c.maxOps, c.overHint))
	}
	return nil
}

// stagedIDs maps an id to what an earlier chunk of a staged import staged for
// it, so a later chunk can tell a page an earlier chunk creates from an unknown
// one: stagedCreated is the one value batchPreflight reads (an expand of such a
// page is accepted). concept_batch passes nil.
type stagedIDs map[string]string

// stagedCreated marks an id an earlier chunk creates and does not expand yet.
const stagedCreated = "created"

// batchRefusal is a refusal of a batch with the exact text the handler answers
// (errorResult). Nothing was written when it is returned.
type batchRefusal struct{ msg string }

func (r *batchRefusal) Error() string { return r.msg }

func refusal(msg string) *batchRefusal { return &batchRefusal{msg: msg} }

// withExpandHint adds the way to expand one page to a refusal that does not
// name it already.
func withExpandHint(msg string) string {
	if strings.Contains(msg, "concept_expand") {
		return msg
	}
	return msg + "; one page alone is expanded with concept_expand, in its own call"
}

// preparedBatch is a batch that passed batchPreflight: what batchApply writes.
type preparedBatch struct {
	ops          []kb.BatchWriteOp
	labels       []string // labels[i] words ops[i] as the caller numbered it (a folded expand shifts the kb index)
	indexPending []pendingIndexEntry
	droppedByID  map[string][]findingOut
	prevByID     map[string]string // body before the batch: read before the write (D351)
	deleting     map[string]bool   // ids of the batch's delete operations (D1327)
	forced       map[string]bool   // delete operations with force: the cross-KB refusal is lifted
	dangling     []string          // KBs a forced delete leaves links in
	expanded     map[string]bool   // ids of the kb operations that expand (create-and-expand or expand of a flat page)
	folded       map[string]bool   // ids whose creating write and expand operation are one kb operation: two result entries
}

// batchLogMessage is the log entry of a batch: prefix, the operation count and
// one line per id.
func batchLogMessage(prefix string, p *preparedBatch) string {
	indexed := map[string]bool{}
	for _, ip := range p.indexPending {
		if ip.add {
			indexed[ip.id] = true
		}
	}
	return fmt.Sprintf("%s (%d operation(s)):\n%s", prefix, len(p.ops), strings.Join(batchLogLines(p.ops, indexed), "\n"))
}

// batchPreflight validates every operation of a batch against the KB as it is
// and plans the writes, touching nothing. A refusal is a *batchRefusal.
// staged is nil for concept_batch.
func batchPreflight(ctx requestContext, k *kb.KB, raws []json.RawMessage, caps batchCaps, staged stagedIDs) (_ *preparedBatch, retErr error) {
	// Every refusal of an expand operation names concept_expand, whichever
	// check words it: one place, so a new check cannot forget.
	expanding := false // the operation being judged is an expand
	defer func() {
		var r *batchRefusal
		if expanding && errors.As(retErr, &r) {
			r.msg = withExpandHint(r.msg)
		}
	}()
	if err := caps.checkCount(len(raws)); err != nil {
		return nil, err
	}
	creating := map[string]int{}  // id of a creating write -> its index in ops, the one an expand may fold into
	folded := map[string]bool{}   // creating writes an expand operation folded into
	expanded := map[string]bool{} // ids of the kb operations that expand
	ops := make([]kb.BatchWriteOp, 0, len(raws))
	var labels []string
	seen := make(map[string]bool, len(raws))
	totalBytes := 0
	droppedByID := map[string][]findingOut{}
	prevByID := map[string]string{} // body before the batch: read before the write (D351)
	var indexPending []pendingIndexEntry
	deleting := map[string]bool{} // ids of the batch's delete operations (D1327)
	forced := map[string]bool{}   // delete operations with force: the cross-KB refusal is lifted

	for i, raw := range raws {
		label := fmt.Sprintf("operation %d of %d", i+1, len(raws))
		if caps.opLabel != nil {
			label = caps.opLabel(i)
		}

		var op batchOperationRequest
		if err := unmarshalKeepNumbers(raw, &op); err != nil {
			return nil, refusal(fmt.Sprintf("%s: invalid params: %v", label, err))
		}
		expanding = op.Op == "expand"
		if op.ID == "" {
			return nil, refusal(fmt.Sprintf("%s: 'id' is required", label))
		}
		if res, bad := reservedIDRefusal(k, "concept_batch", op.ID); bad {
			return nil, refusal(fmt.Sprintf("%s: %s", label, res.Content[0].Text))
		}
		if id, err := okf.PathToID(op.ID + ".md"); err != nil || string(id) != op.ID {
			return nil, refusal(fmt.Sprintf("%s (%s): invalid ConceptID (use kebab-case path segments)", label, op.ID))
		}
		var rawFields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rawFields)
		if seen[op.ID] {
			// The one exception: an expand may follow the write that creates
			// its id, and is folded into it as one create-and-expand.
			if op.Op != "expand" {
				return nil, refusal(fmt.Sprintf("%s (%s): duplicate id in batch", label, op.ID))
			}
			label = fmt.Sprintf("%s (%s)", label, op.ID)
			if deleting[op.ID] {
				return nil, refusal(fmt.Sprintf("%s: %s cannot be expanded in the batch that deletes it", label, op.ID))
			}
			at, ok := creating[op.ID]
			if !ok || folded[op.ID] {
				return nil, refusal(fmt.Sprintf("%s: duplicate id in batch: an expand joins only the write that creates its page; expand an existing one with concept_expand, in its own call", label))
			}
			if err := checkExpandOperation(op, rawFields, label); err != nil {
				return nil, err
			}
			if op.IfMatch != "" {
				return nil, refusal(fmt.Sprintf("stale_write: %s: file not found", label))
			}
			ops[at].Expand = true
			folded[op.ID] = true
			expanded[op.ID] = true
			continue
		}
		seen[op.ID] = true
		label = fmt.Sprintf("%s (%s)", label, op.ID)

		if op.Force && op.Op != "delete" && op.Op != "write" {
			return nil, refusal(fmt.Sprintf("%s: force applies to delete and write operations only", label))
		}
		if err := checkOperationFields(op.Op, rawFields, label); err != nil {
			return nil, err
		}
		_, hasEdits := rawFields["edits"]
		hasSingle := op.OldString != "" || op.NewString != "" || op.ReplaceAll

		existing, readErr := k.ReadConcept(okf.ConceptID(op.ID))
		existed := readErr == nil
		if existed {
			prevByID[op.ID] = existing.Body
		}
		if readErr != nil && !errors.Is(readErr, okf.ErrNotFound) {
			return nil, refusal(fmt.Sprintf("%s: %v", label, readErr))
		}

		var fm *okf.Frontmatter
		var body string

		switch op.Op {
		case "write":
			if op.Frontmatter == nil {
				return nil, refusal(fmt.Sprintf("%s: 'frontmatter' is required for a write operation", label))
			}
			if err := rejectToolParamKeys(op.Frontmatter, false); err != nil {
				return nil, refusal(fmt.Sprintf("%s: %v", label, relPathErr(err, k.Root)))
			}
			if existed && op.IfMatch == "" {
				return nil, refusal(fmt.Sprintf("%s: if_match is required to update an existing concept", label))
			}
			if op.IfMatch != "" {
				if !existed {
					return nil, refusal(fmt.Sprintf("stale_write: %s: file not found", label))
				}
				if existing.ContentHash != op.IfMatch {
					return nil, refusal(fmt.Sprintf("stale_write: %s: content_hash does not match if_match%s", label, staleConceptSuffix(ctx, k, op.ID)))
				}
			}
			if existed && !op.Force {
				if d, bad := checkDegradedRewrite(k, existing, op.Body); bad {
					return nil, refusal(degradedRewriteError(label, d))
				}
			}
			var err error
			fm, err = okf.ParseFrontmatter("")
			if err != nil {
				return nil, refusal(fmt.Sprintf("%s: internal frontmatter error: %v", label, relPathErr(err, k.Root)))
			}
			if err := applyFrontmatterMap(fm, op.Frontmatter); err != nil {
				return nil, refusal(fmt.Sprintf("%s: %v", label, relPathErr(err, k.Root)))
			}
			if existed {
				// Take from the existing page, key by key, how each value was
				// written, so a page read and written back whole keeps its
				// writing form (AC-no-lost-data-17).
				if oldFm, perr := okf.ParseFrontmatter(existing.FrontmatterRaw); perr == nil {
					fm.CarryWritingFormFrom(oldFm)
				}
			}
			body = op.Body

		case "patch":
			if op.IfMatch == "" {
				return nil, refusal(fmt.Sprintf("%s: 'if_match' is required for a patch operation: %s", label, ifMatchHowTo))
			}
			if !existed {
				return nil, refusal(fmt.Sprintf("%s: not found", label))
			}
			if existing.ContentHash != op.IfMatch {
				return nil, refusal(fmt.Sprintf("stale_write: %s: content_hash does not match if_match%s", label, staleConceptSuffix(ctx, k, op.ID)))
			}
			if hasEdits && hasSingle {
				return nil, refusal(fmt.Sprintf("%s: 'edits' is mutually exclusive with top-level 'old_string'/'new_string'/'replace_all'", label))
			}
			// Frontmatter-only is legitimate, as in concept_patch (#321).
			pfm := patchFrontmatter{Merge: op.Frontmatter, Append: op.FMAppend, Remove: op.FMRemove, Unset: op.Unset}
			hasFM := pfm.any()
			if !hasEdits && !hasSingle && !hasFM {
				return nil, refusal(fmt.Sprintf("%s: 'old_string' is required (or provide 'edits' for a batch of edits, or 'frontmatter'/'frontmatter_append'/'frontmatter_remove'/'unset' alone)", label))
			}
			if hasEdits && len(op.Edits) == 0 && !hasFM {
				return nil, refusal(fmt.Sprintf("%s: 'edits' cannot be empty", label))
			}
			if hasSingle && op.OldString == "" {
				return nil, refusal(fmt.Sprintf("%s: 'old_string' is required", label))
			}

			body = existing.Body
			if hasEdits {
				for ei, e := range op.Edits {
					if e.OldString == "" {
						return nil, refusal(fmt.Sprintf("%s, edit %d of %d: 'old_string' is required", label, ei+1, len(op.Edits)))
					}
					newBody, _, editErr := applyPatchEdit(body, e.OldString, e.NewString, e.ReplaceAll)
					if editErr != nil {
						return nil, refusal(fmt.Sprintf("%s, edit %d of %d: %v%s", label, ei+1, len(op.Edits), editErr, editChainNote(ei+1)))
					}
					body = newBody
				}
			} else if hasSingle {
				newBody, _, editErr := applyPatchEdit(body, op.OldString, op.NewString, op.ReplaceAll)
				if editErr != nil {
					return nil, refusal(fmt.Sprintf("%s: %v", label, editErr))
				}
				body = newBody
			}

			var err error
			fm, err = okf.ParseFrontmatter(existing.FrontmatterRaw)
			if err != nil {
				return nil, refusal(fmt.Sprintf("%s: parse frontmatter: %v", label, err))
			}
			dropped, err := applyPatchFrontmatter(fm, pfm)
			if err != nil {
				return nil, refusal(fmt.Sprintf("%s: %v", label, relPathErr(err, k.Root)))
			}
			if msg := droppedFinding(op.ID, dropped); msg != nil {
				droppedByID[op.ID] = msg
			}

		case "delete":
			if !existed {
				return nil, refusal(fmt.Sprintf("%s: not found", label))
			}
			if op.IfMatch != "" && existing.ContentHash != op.IfMatch {
				return nil, refusal(fmt.Sprintf("stale_write: %s: content_hash does not match if_match%s", label, staleConceptSuffix(ctx, k, op.ID)))
			}
			deleting[op.ID] = true
			if op.Force {
				forced[op.ID] = true
			}
			ops = append(ops, kb.BatchWriteOp{ID: okf.ConceptID(op.ID), Delete: true})
			labels = append(labels, label)
			continue

		case "expand":
			if err := checkExpandOperation(op, rawFields, label); err != nil {
				return nil, err
			}
			if !existed && staged[op.ID] == stagedCreated && op.IfMatch == "" {
				// The page an earlier chunk creates: the commit folds the
				// expand into that write.
				expanded[op.ID] = true
				continue
			}
			if !existed {
				return nil, refusal(fmt.Sprintf("%s: not found", label))
			}
			if op.IfMatch != "" && existing.ContentHash != op.IfMatch {
				return nil, refusal(fmt.Sprintf("stale_write: %s: content_hash does not match if_match%s", label, staleConceptSuffix(ctx, k, op.ID)))
			}
			expanded[op.ID] = true
			ops = append(ops, kb.BatchWriteOp{ID: okf.ConceptID(op.ID), Expand: true, IfMatch: op.IfMatch})
			labels = append(labels, label)
			continue

		case "":
			return nil, refusal(fmt.Sprintf("%s: 'op' is required (\"write\", \"patch\" or \"delete\")", label))
		default:
			msg := fmt.Sprintf("%s: invalid 'op' %q (must be \"write\", \"patch\", \"delete\" or \"expand\")", label, op.Op)
			switch strings.ToLower(op.Op) {
			case "move", "rename", "mv":
				msg += "; to move or rename a concept use concept_move"
			case "concept_expand":
				msg += "; the operation is \"expand\", and one page alone is expanded with concept_expand"
			}
			return nil, refusal(msg)
		}

		if fm.Type() == "" {
			return nil, refusal(fmt.Sprintf("%s: type field is required", label))
		}
		if err := mapContractViolation(k, op.ID, fm); err != nil {
			return nil, refusal(fmt.Sprintf("%s: %v", label, relPathErr(err, k.Root)))
		}

		if op.IndexEntry {
			if op.Op == "write" {
				if cerr := k.CheckNewConceptID(okf.ConceptID(op.ID)); cerr != nil {
					return nil, refusal(fmt.Sprintf("%s: %v", label, relPathErr(cerr, k.Root)))
				}
			}
			if op.Op != "write" || existed || op.IfMatch != "" {
				return nil, refusal(fmt.Sprintf("%s: 'index_entry' applies only to a creation", label))
			}
			p, planErr := planIndexEntry(k, op.ID)
			if planErr != nil {
				return nil, refusal(fmt.Sprintf("%s: %v", label, planErr))
			}
			indexPending = append(indexPending, p)
		}

		totalBytes += batchOpBytes(op, hasEdits, body, fm)
		if totalBytes > caps.maxBytes {
			return nil, refusal(fmt.Sprintf("%s: aggregate batch content exceeds %d bytes%s", label, caps.maxBytes, caps.overHint))
		}

		if op.Op == "write" && !existed {
			creating[op.ID] = len(ops)
		}
		ops = append(ops, kb.BatchWriteOp{ID: okf.ConceptID(op.ID), FM: fm, Body: body, IfMatch: op.IfMatch})
		labels = append(labels, label)
	}

	expanding = false // what follows judges the deletes
	// A delete is blocked by a link from a page the batch does not
	// delete: the pages deleted together may link each other (D1327).
	written := map[string]bool{} // ids of the batch's write and patch operations
	for _, op := range ops {
		if !op.Delete {
			written[string(op.ID)] = true
		}
	}
	var dangling []string // KBs a forced delete leaves links in
	for _, op := range ops {
		if !op.Delete {
			continue
		}
		// Links from other KBs the caller can write: no page of this
		// batch is theirs, so none is exempt; force lifts this part only.
		if cross := crossDeleteBlockers(ctx, k, string(op.ID)); len(cross) > 0 {
			if !forced[string(op.ID)] {
				return nil, refusal(fmt.Sprintf("inbound_links: %d page(s) of other KBs still link to %s: %s. "+
					"Relink them there, set force: true on this delete operation to leave them dangling, or use concept_delete; nothing was deleted",
					len(cross), op.ID, formatIDList(cross)))
			}
			dangling = append(dangling, crossKBsOf(cross)...)
		}
		linkers, err := deleteBlockers(ctx, k, string(op.ID))
		if err != nil {
			return nil, refusal(fmt.Sprintf("operation (%s): read links: %v", op.ID, relPathErr(err, k.Root)))
		}
		// A linker the batch deletes does not block; one it writes or
		// patches is judged on its content after the batch (D1327).
		var outside []string
		for _, l := range linkers {
			if !deleting[l] && !written[l] {
				outside = append(outside, l)
			}
		}
		for _, w := range ops {
			if !w.Delete && batchOpLinksTo(k, w, string(op.ID)) {
				outside = append(outside, string(w.ID))
			}
		}
		sort.Strings(outside)
		if len(outside) > 0 {
			return nil, refusal(fmt.Sprintf("inbound_links: %d concept(s) outside the batch still link to %s: %s. "+
				"Delete or relink them in the same batch, or use supersede (retire the page but keep it); nothing was deleted",
				len(outside), op.ID, formatIDList(outside)))
		}
	}

	return &preparedBatch{ops: ops, labels: labels, indexPending: indexPending, droppedByID: droppedByID, prevByID: prevByID,
		deleting: deleting, forced: forced, dangling: dangling, expanded: expanded, folded: folded}, nil
}

// batchOpFields is what each operation of a batch takes, expand apart
// (checkExpandOperation). batchDeclaredFields, their union, is what the schema
// of concept_batch declares, so a client may fill any of it.
var (
	batchOpFields = map[string][]string{
		"write":  {"op", "id", "frontmatter", "body", "if_match", "force", "index_entry"},
		"patch":  {"op", "id", "if_match", "old_string", "new_string", "replace_all", "edits", "frontmatter", "frontmatter_append", "frontmatter_remove", "unset"},
		"delete": {"op", "id", "if_match", "force"},
	}
	batchEditFields     = []string{"old_string", "new_string", "replace_all"}
	batchDeclaredFields = slices.Concat(batchOpFields["write"], batchOpFields["patch"], batchOpFields["delete"])
)

// checkOperationFields refuses, before anything is written, a field the
// operation would ignore (D100012): an undeclared key
// always, a declared one the operation does not take only when it carries a
// value, and any other key in an item of a patch's edits.
func checkOperationFields(op string, rawFields map[string]json.RawMessage, label string) *batchRefusal {
	allowed, ok := batchOpFields[op]
	if !ok {
		return nil // expand has its own check; an unknown op its own refusal
	}
	var bad, unknown []string
	for key, value := range rawFields {
		switch {
		case slices.Contains(allowed, key):
		case key == "index_entry" && op == "patch": // refused below: it applies only to a creation
		case !slices.Contains(batchDeclaredFields, key):
			bad, unknown = append(bad, key), append(unknown, key)
		case carriesValue(value):
			bad = append(bad, key)
		}
	}
	if len(bad) > 0 {
		return fieldRefusal(label, "a "+op+" operation", bad, unknown, allowed)
	}
	if op != "patch" {
		return nil
	}
	return checkEditFields(label, rawFields["edits"])
}

// checkEditFields refuses any other key in an item of the edits of a patch:
// the one check of concept_batch, concept_patch and index_patch. label names
// the operation or the call; raw is the edits value, its shape already judged by
// the caller's decode.
func checkEditFields(label string, raw json.RawMessage) *batchRefusal {
	var edits []map[string]json.RawMessage
	_ = json.Unmarshal(raw, &edits)
	for i, item := range edits {
		var bad []string
		for key := range item {
			if !slices.Contains(batchEditFields, key) {
				bad = append(bad, key)
			}
		}
		if len(bad) > 0 {
			return fieldRefusal(fmt.Sprintf("%s, edit %d of %d", label, i+1, len(edits)), "an edits item", bad, bad, batchEditFields)
		}
	}
	return nil
}

// carriesValue is false for what a client fills an unused field with: null, "",
// false, an empty list or object.
func carriesValue(raw json.RawMessage) bool {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return true
	}
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// fieldRefusal words the refusal of checkOperationFields; the hint looks only
// among the fields this operation takes.
func fieldRefusal(label, what string, bad, unknown, allowed []string) *batchRefusal {
	sort.Strings(bad)
	sort.Strings(unknown)
	props := make(map[string]json.RawMessage, len(allowed))
	for _, f := range allowed {
		props[f] = nil
	}
	return refusal(fmt.Sprintf("%s: %s does not take the field(s) %s; it takes %s%s",
		label, what, strings.Join(bad, ", "), strings.Join(allowed, ", "), didYouMean(unknown, props)))
}

// checkExpandOperation judges the shape of an expand operation: an id of two
// segments (the rule and the text of concept_expand) and no field but 'id' and
// 'if_match'. label names the operation.
func checkExpandOperation(op batchOperationRequest, rawFields map[string]json.RawMessage, label string) *batchRefusal {
	for key := range rawFields {
		if key != "op" && key != "id" && key != "if_match" {
			return refusal(fmt.Sprintf("%s: an expand operation takes only 'id' and 'if_match', as concept_expand does: change the page in another call", label))
		}
	}
	if n := len(strings.Split(op.ID, "/")); n != 2 {
		return refusal(fmt.Sprintf("%s: concept_expand requires an id with exactly 2 segments (map/concept), got %d: %s", label, n, op.ID))
	}
	return nil
}

// batchApply writes a prepared batch in one WriteConceptBatch (curated index
// entries, delete index lines, all-or-nothing rollback) and assembles the
// response. A failure is a *batchRefusal and leaves the KB untouched.
func batchApply(ctx requestContext, k *kb.KB, facts *factFinder, prep *preparedBatch, logMessage string) (map[string]interface{}, error) {
	ops, indexPending, droppedByID, prevByID := prep.ops, prep.indexPending, prep.droppedByID, prep.prevByID
	deleting, dangling := prep.deleting, prep.dangling
	// TRAP (D714): WriteConceptBatch restores only the files and log it
	// wrote; applyIndexEntries restores the indexes it patched itself
	// before returning its error, which then rolls the rest back.
	var dropNotes []string
	results, err := k.WriteConceptBatch(ops, logMessage, func([]kb.BatchWriteResult) error {
		if err := applyIndexEntries(k, indexPending); err != nil {
			return err
		}
		// The deleted concepts' lines leave their curated indexes in the
		// same commit (#1764); a failed edit is a note, so it needs no undo.
		for _, op := range ops {
			if op.Delete {
				if note := dropDeletedEntry(ctx, k, string(op.ID)); note != "" {
					dropNotes = append(dropNotes, note)
				}
			}
		}
		return nil
	})
	if err != nil {
		msg := relabelBatchError(batchWriteError(ctx, k, ops, err), prep.labels)
		if strings.Contains(msg, "already_expanded") {
			msg = withExpandHint(msg) // only an expand operation gets it
		}
		return nil, refusal(msg)
	}

	entries := make([]batchResultEntry, 0, len(results)+len(prep.folded))
	factBudget := newFactBudget() // one lookup budget for the whole batch
	// A call with more results than concept_batch accepts (a staged import)
	// lints the written pages once: one scoped check per page rebuilds what
	// the whole KB is, which is quadratic over thousands of pages.
	var once *onceFindings
	if len(results) > conceptBatchMaxOps {
		once = lintWrittenOnce(ctx, k, results, deleting)
	}
	for _, r := range results {
		if deleting[r.ID] {
			entries = append(entries, batchResultEntry{ID: r.ID, Deleted: true})
			continue
		}
		var findings []findingOut
		var repaired []repairedOut
		var hashes map[string]string
		if once != nil {
			findings, hashes = once.byID[r.ID], once.hashes
		} else {
			findings, repaired, hashes = repairWritten(k, []string{r.ID}, nil, newCallerView(ctx, k))
		}
		findings = append(findings, droppedByID[r.ID]...)
		findings = withFacts(findings, facts, ctx, r.ID, prevByID[r.ID], factBudget)
		hash := r.ContentHash
		if h, ok := hashes[r.ID]; ok {
			hash = h
		}
		entry := batchResultEntry{ID: r.ID, ContentHash: hash, Findings: findings, Repaired: repaired}
		switch {
		case prep.folded[r.ID]:
			// One kb operation, two request operations: the write entry, then
			// the expand one, both with the final hash.
			entries = append(entries, entry)
			entry = batchResultEntry{ID: r.ID, ContentHash: hash, Expanded: true}
		case prep.expanded[r.ID]:
			entry.Expanded = true
		}
		entries = append(entries, entry)
	}
	if once != nil {
		entries = append(entries, once.extra...)
	}
	response := map[string]interface{}{"results": entries}
	if once != nil && len(once.repaired) > 0 {
		response["repaired"] = once.repaired
	}
	if dangling = uniqueSorted(dangling); len(dangling) > 0 {
		response["cross_kb"] = map[string][]string{"dangling": dangling}
	}
	if notes := append(indexEntryNotes(indexPending), dropNotes...); len(notes) > 0 {
		response["curated_indexes"] = notes
	}
	return response, nil
}

// batchDryRun is Tool.Previews of concept_batch: the call has dry_run true. An
// undecodable argument object is not a dry run (the handler reports it).
func batchDryRun(args json.RawMessage) bool {
	var p struct {
		DryRun bool `json:"dry_run"`
	}
	return json.Unmarshal(args, &p) == nil && p.DryRun
}

// batchOperationIDs lists the valid, distinct operation ids of a batch, for the
// plan_hash pre-pass. An empty, invalid or duplicate id is skipped: the
// per-operation loop reports it exactly as it does without a plan_hash.
func batchOperationIDs(raw []json.RawMessage) []string {
	seen := map[string]bool{}
	var ids []string
	for _, r := range raw {
		var op struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(r, &op) != nil || op.ID == "" || seen[op.ID] {
			continue
		}
		if id, err := okf.PathToID(op.ID + ".md"); err != nil || string(id) != op.ID {
			continue
		}
		seen[op.ID] = true
		ids = append(ids, op.ID)
	}
	return ids
}

// previewIgnoredPaths refuses a dry run that would write a git-ignored path:
// the restore (reset --hard, clean -fd) keeps ignored files, so a previewed
// page there would survive and an existing one would be overwritten for good.
func previewIgnoredPaths(ctx context.Context, k *kb.KB, ids []string) string {
	paths := make([]string, 0, len(ids))
	for _, id := range ids {
		rel, _ := k.ConceptRelPath(okf.ConceptID(id))
		r, err := filepath.Rel(k.Root, filepath.Join(k.DataRoot(), rel))
		if err != nil {
			return "dry_run: cannot place " + id + " in the KB to check it against the ignore rules: " + callerGitText(ctx, k, err.Error())
		}
		paths = append(paths, filepath.ToSlash(r))
	}
	ignored, err := gitx.IgnoredPaths(k.Root, paths)
	if err != nil {
		// Fail closed: a path nobody could check may be one the restore keeps.
		return "dry_run: cannot check the ignore rules: " + callerGitText(ctx, k, err.Error())
	}
	if len(ignored) == 0 {
		return ""
	}
	return "dry_run: a git-ignored path cannot be previewed, the restore would not undo it: " + strings.Join(ignored, ", ")
}

// batchPlanHash is the sha256 over the sorted "<id>\x00<content hash|absent>\n"
// lines of the touched ids: the state a batch starts from. It binds the
// pre-state of those pages only, not the operations nor untouched pages.
func batchPlanHash(k *kb.KB, ids []string) (string, error) {
	sorted := slices.Clone(ids)
	sort.Strings(sorted)
	h := sha256.New()
	for _, id := range sorted {
		state := "absent"
		c, err := k.ReadConcept(okf.ConceptID(id))
		switch {
		case err == nil:
			state = c.ContentHash
		case !errors.Is(err, okf.ErrNotFound):
			return "", fmt.Errorf("%s: %w", id, err)
		}
		fmt.Fprintf(h, "%s\x00%s\n", id, state)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// batchOpLinksTo says whether the page a write or patch operation leaves
// behind links to id: by a body link or, for a Source, a provenance entry.
func batchOpLinksTo(k *kb.KB, op kb.BatchWriteOp, id string) bool {
	rel, _ := k.ConceptRelPath(op.ID)
	for _, l := range kb.ExtractLinks(op.Body, rel) {
		if string(l) == id {
			return true
		}
	}
	return slices.Contains(kb.ProvenanceEntries(op.FM), id)
}

// batchLogLines renders one "- <id>" line per applied operation for the
// batch's single summary log.md entry (D125 WP2: one entry for the whole
// call, not one per concept, mirroring concept_move's summary line).
func batchLogLines(ops []kb.BatchWriteOp, indexed map[string]bool) []string {
	lines := make([]string, len(ops))
	for i, op := range ops {
		lines[i] = "- " + string(op.ID)
		if op.Delete {
			lines[i] += " (deleted)"
		}
		if op.Expand {
			lines[i] += " (expanded)"
		}
		if indexed[string(op.ID)] {
			lines[i] += " (+ index entry)"
		}
	}
	return lines
}

// strictTypeViolation is the strict-ontology rule alone: the map's
// descriptor lists concept_types and conceptType is not among them. The mode
// is derived (D907): a non-empty list makes the map strict, whatever a
// leftover ontology_mode key says.
func strictTypeViolation(meta *okf.Frontmatter, archiveName, conceptType string) error {
	ctVal, _ := meta.Get("concept_types")
	ctList, ok := ctVal.([]string)
	if !ok || len(ctList) == 0 || slices.Contains(ctList, conceptType) {
		return nil
	}
	return fmt.Errorf("type %q not allowed in map %s (strict)", conceptType, archiveName)
}

// introducedTypeViolation is the one strict-type rule of every write tool
// (D1314): a write is refused when it introduces a type its map does not
// declare, a new page or a type change. A write that leaves the type of an
// existing page as it is passes even if that type is already undeclared: the
// page is no worse, as kb.RepairConcept reasons. concept_write, concept_new and
// concept_patch reach it through writeConceptAndLog, concept_batch through
// its preflight; a move into another map has moveTypeViolation.
func introducedTypeViolation(k *kb.KB, id string, fm *okf.Frontmatter) error {
	parts := strings.SplitN(id, "/", 2)
	if len(parts) < 2 {
		return nil
	}
	meta, err := k.ReadArchiveMetaStrict(parts[0])
	if err != nil {
		return err
	}
	if meta == nil {
		return nil
	}
	conceptType := fm.Type()
	violation := strictTypeViolation(meta, parts[0], conceptType)
	if violation == nil {
		return nil
	}
	if existing, err := k.ReadConcept(okf.ConceptID(id)); err == nil {
		if old, perr := okf.ParseFrontmatter(existing.FrontmatterRaw); perr == nil && old.Type() == conceptType {
			return nil
		}
	}
	return fmt.Errorf("%w; declared types: %s. Use one of them; to fix an existing page of another type, change its type (or run kb_repair)",
		violation, strings.Join(admittedTypes(meta), ", "))
}

// admittedTypes is the concept_types list of a descriptor, empty when the key
// is absent or not a list. The one reader of the three refusal messages, so
// none of them can panic on a shape strictTypeViolation stops refusing.
func admittedTypes(meta *okf.Frontmatter) []string {
	v, _ := meta.Get("concept_types")
	list, _ := v.([]string)
	return list
}

// mapContractViolation checks a proposed concept id/frontmatter against its
// Map's strict-ontology palette (only a type it introduces, D1314) and required-field contract — the same
// checks kb.Validate's inline ontology pass and lint's missing_required_field
// finding perform after a write. concept_batch's preflight (D125 WP1) must
// catch them before any file changes: v1 offers no per-operation recovery
// mid-batch beyond an all-or-nothing preflight rejection. A concept outside
// any map (top-level, or a map with no descriptor) has nothing to enforce.
func mapContractViolation(k *kb.KB, id string, fm *okf.Frontmatter) error {
	parts := strings.SplitN(id, "/", 2)
	if len(parts) < 2 {
		return nil
	}
	archiveName := parts[0]
	conceptType := fm.Type()
	if err := introducedTypeViolation(k, id, fm); err != nil {
		return err
	}
	contract, err := k.ReadMapContract(archiveName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, okf.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("the descriptor of map %s is unreadable, so its contract cannot be checked: %v", archiveName, err)
	}
	for _, field := range contract.RequiredFor(conceptType) {
		if _, ok := fm.Get(field); !ok {
			return fmt.Errorf("missing required field %q for map %s", field, archiveName)
		}
	}
	return nil
}

// --- concept_delete ---

func toolConceptDelete(k *kb.KB) Tool {
	return Tool{
		Name:        "concept_delete",
		Description: "Permanently removes a concept (git commit) and its line in the curated index. Refuses with inbound_links (the linkers) while other concepts, or pages of other KBs you can write (listed <kb>:<id>), link it: relink them in the same concept_batch, supersede, or concept_move. Links are never rewritten. force lifts the cross-KB part (those links dangle; the result names the KBs); a git KB's write gate still refuses a delete that leaves a broken internal link. An expanded concept that owns assets also needs force=true.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id"],
			"properties": {
				"id": {
					"type": "string"
				},
				"if_match": {
					"type": "string",
					"description": "Optional content hash"
				},
				"force": {
					"type": "boolean",
					"description": "Skip the inbound_links check, cross-KB included (a git KB's write gate still refuses broken internal links); allow deleting an expanded concept's assets; not for a drafts-only token"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID      string `json:"id"`
				IfMatch string `json:"if_match"`
				Force   bool   `json:"force"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}

			if res, bad := reservedIDRefusal(k, "concept_delete", params.ID); bad {
				return res, nil
			}
			if params.IfMatch != "" {
				data, err := k.ReadConcept(okf.ConceptID(params.ID))
				if err != nil {
					if errors.Is(err, okf.ErrNotFound) {
						return errorResult(fmt.Sprintf("concept_delete %q: not found", params.ID)), nil
					}
					return errorResult(fmt.Sprintf("concept_delete %q: %v", params.ID, relPathErr(err, k.Root))), nil
				}
				if data.ContentHash != params.IfMatch {
					return errorResult("stale_write: content_hash does not match if_match" + staleConceptSuffix(ctx, k, params.ID)), nil
				}
			}

			linkers, err := deleteBlockers(ctx, k, params.ID)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_delete %q: read links: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			cross := crossDeleteBlockers(ctx, k, params.ID)
			if (len(linkers) > 0 || len(cross) > 0) && !params.Force {
				// Dangling links to a missing concept are not a reason to refuse:
				// report not found, as the delete itself would.
				if _, err := k.ReadConcept(okf.ConceptID(params.ID)); errors.Is(err, okf.ErrNotFound) {
					return errorResult(fmt.Sprintf("concept_delete %q: not found", params.ID)), nil
				}
				all := append(append([]string(nil), linkers...), cross...)
				tail := "in a git KB force: true does not lift this, the write gate refuses a delete that leaves broken links"
				if len(linkers) == 0 {
					tail = "force: true deletes it anyway and leaves those links dangling"
				}
				return errorResult(fmt.Sprintf("inbound_links: %d concept(s) still link to %s: %s. "+
					"Relink them in the same concept_batch, use supersede (retire the page but keep it) or concept_move (rename with backlink rewrite); %s",
					len(all), params.ID, formatIDList(all), tail)), nil
			}

			if _, err := k.DeleteConceptWithAssets(okf.ConceptID(params.ID), params.Force); err != nil {
				if errors.Is(err, okf.ErrNotFound) {
					return errorResult(fmt.Sprintf("concept_delete %q: not found", params.ID)), nil
				}
				return errorResult(fmt.Sprintf("concept_delete %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}

			_ = k.AppendLog("concept_delete: "+params.ID, time.Now())
			msg := fmt.Sprintf("deleted %s", params.ID)
			if note := dropDeletedEntry(ctx, k, params.ID); note != "" {
				msg += "\n" + note
			}
			if len(linkers) > 0 {
				msg += fmt.Sprintf("\nWarning: %d concept(s) still link to %s: %s", len(linkers), params.ID, formatIDList(linkers))
			}
			if kbs := crossKBsOf(cross); len(kbs) > 0 {
				msg += "\ncross_kb: links in " + strings.Join(kbs, ", ") + " now dangle"
			}
			return textResult(msg), nil
		},
	}
}

// maxListedLinkers caps how many linking concepts a concept_delete message names.
const maxListedLinkers = 20

// visibleInboundLinkers returns, sorted, the concepts the caller can see that
// link to id. The concept itself and, for an expanded concept, everything under
// id+"/" (its satellites and index) are not inbound links: the same call removes
// or preserves the files that carry them. A linker hidden from the caller is
// dropped so a narrowed token learns nothing about it (D271).
func visibleInboundLinkers(ctx requestContext, k *kb.KB, id string) ([]string, error) {
	in, err := k.IncomingLinks()
	if err != nil {
		return nil, err
	}
	var out []string
	for src := range in[okf.ConceptID(id)] {
		s := string(src)
		if s == id || strings.HasPrefix(s, id+"/") || !Visible(ctx, k, s) {
			continue
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out, nil
}

// formatIDList joins ids, naming at most maxListedLinkers of them.
func formatIDList(ids []string) string {
	if len(ids) <= maxListedLinkers {
		return strings.Join(ids, ", ")
	}
	return strings.Join(ids[:maxListedLinkers], ", ") + fmt.Sprintf(", and %d more", len(ids)-maxListedLinkers)
}

// maxMapUpdateHints caps the hints of a map_update response.
const maxMapUpdateHints = 5

// templateNarrowingHints says what D352 allows by design: a template whose
// value list for a field is a proper subset of the map's own. It is
// information, never an error: the pages with the other values get
// template_field_value, which the operator may want to know before it happens.
func templateNarrowingHints(contract kb.MapContract, catalog kb.TemplateCatalog) []string {
	slugs := append([]string(nil), contract.Templates...)
	if contract.DefaultTemplate != "" {
		slugs = append(slugs, contract.DefaultTemplate)
	}
	sort.Strings(slugs)
	slugs = slices.Compact(slugs)
	var hints []string
	for _, slug := range slugs {
		tpl, ok := catalog[slug]
		if !ok {
			continue
		}
		fields := make([]string, 0, len(tpl.FieldValues))
		for f := range tpl.FieldValues {
			fields = append(fields, f)
		}
		sort.Strings(fields)
		for _, f := range fields {
			allowed, constrained := contract.AllowedValues(tpl.Type, f)
			if !constrained {
				continue
			}
			own := sortedUnique(tpl.FieldValues[f])
			wide := sortedUnique(allowed)
			if len(own) == 0 || len(own) >= len(wide) {
				continue
			}
			inside := true
			for _, v := range own {
				if !slices.Contains(wide, v) {
					inside = false
					break
				}
			}
			if inside {
				hints = append(hints, fmt.Sprintf("template %q allows only [%s] for %q while map allows [%s]: pages with the other values get template_field_value",
					slug, strings.Join(own, ", "), f, strings.Join(wide, ", ")))
			}
		}
	}
	if len(hints) > maxMapUpdateHints {
		hints = hints[:maxMapUpdateHints]
	}
	return hints
}

func sortedUnique(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return slices.Compact(out)
}
