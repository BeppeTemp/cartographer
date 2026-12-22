package lint

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// Conformance checks (D289): lint compares a KB with the standard fields the
// server reads, not only with the contracts the KB declared for itself.

// Fix kinds a Finding may carry. A fix is mechanical: applying it needs no
// judgement, so a repair tool never parses the message.
const (
	FixRenameField  = "rename_field"   // Field → To
	FixDropField    = "drop_field"     // Field
	FixRebaseLink   = "rebase_link"    // Field = old href, To = new href (D295 WP2)
	FixDropLinkItem = "drop_link_item" // Field = the exact list line to remove from the links section (D295 WP4)
	// FixRewriteLinkItem: Field = the exact list line, To = that line without
	// the links the text already carries (D307). An item holding other links
	// keeps them; one left with none is dropped (FixDropLinkItem instead).
	FixRewriteLinkItem = "rewrite_link_item"
	// FixStripToolPrefix: Field = a pre-D288 prefixed tool name in an
	// artifact file, To = the bare name it becomes (D316). The path is the
	// artifact's, not a concept's.
	FixStripToolPrefix = "strip_tool_prefix"
	// FixReplacePrefix: Field = a legacy path prefix declared in
	// instructions.md, To = its replacement (D316). Every occurrence in the
	// body is rewritten; several on one concept apply longest first, in one
	// pass.
	FixReplacePrefix = "replace_prefix"
	// FixRewriteWikiLink: Field = the ID a wiki-link names, To = the ID it
	// becomes (index_link_form, D310). Alias and anchor stay as written.
	FixRewriteWikiLink = "rewrite_wiki_link"
	// FixLinkTextRef: Field = a text reference as written ("kb-a:ops/runbook"),
	// To = the link it becomes ("[[kb:kb-a/ops/runbook]]"), kb_text_cross_ref.
	FixLinkTextRef = "link_text_ref"
	// FixListifyField: Field = a list-valued key stored as a string that
	// looks like a list (stringified_list, D314). The repair parses the
	// current value with ListItems and stores the items as a real list.
	FixListifyField = "listify_field"
	// FixSyncH1: To = the concept's frontmatter title (title_h1_mismatch,
	// D315). The repair overwrites the body's first level-1 heading with it:
	// the title is the source of truth, the H1 its rendering.
	FixSyncH1 = "sync_h1"
	// FixUnlinkRepeat: Field = the href linked more than once in a paragraph
	// (repeated_link, D357). In every paragraph, the occurrences after the first
	// become their label text.
	FixUnlinkRepeat = "unlink_repeat"
	// FixUnescapeNewlines: Field = "body" (escaped_newlines). The literal \n and
	// \r\n outside code become real line breaks, and \" becomes ". To is always
	// empty in lint output (a finding never carries a copy of the body): the
	// corrected text is computed by UnescapeNewlines.
	FixUnescapeNewlines = "unescape_newlines"
	// FixScaffoldMap: Field = a data/ folder with concepts and no _map.md, To =
	// the title to give it (unmapped_folder, D357). The repair writes the
	// descriptor map_create would, with no contract.
	FixScaffoldMap = "scaffold_map"
	// FixRetargetLinks: Field = a retired concept, To = the live concept its
	// superseded_by names, Targets = the live concepts linking it
	// (link_to_retired, D366). The finding sits on the retired concept; the
	// repair edits the Targets, pointing every link to Field at To with the
	// label kept.
	FixRetargetLinks = "retarget_links"
	// FixDropIndexEntry: Field = a retired concept listed in the finding's
	// curated map index (index_lists_retired, D366). The repair drops the
	// index line whose only link is Field; the path is the index's, not a
	// concept's.
	FixDropIndexEntry = "drop_index_entry"
	// FixRewriteContract: a removed key of a map's contract (D907). Field = the
	// key found (for a `_map.md`), or "lint_accept" on instructions.md; the
	// repair rewrites the descriptor to the current shape, or drops the key.
	FixRewriteContract = "rewrite_contract"
	// FixMoveSkill: Field = a KB skill directory named as a bundled skill was
	// before D958, To = the directory it moves to (legacy_skill_name). The
	// repair also sets the SKILL.md name; the body stays as written.
	FixMoveSkill = "move_skill"
	// FixUntrack: Field = a junk file git tracks (junk_file, #1377). The repair
	// untracks it (git rm --cached) and leaves the working-tree file alone.
	FixUntrack = "untrack"
	// FixWriteIndexStub: Field = a folder directly under a Map that holds pages
	// or assets and no index.md ("map/dir", expanded_missing_index). The repair
	// writes a stub index listing its pages; it never overwrites, so it is
	// applied only by an explicit kb_repair.
	FixWriteIndexStub = "write_index_stub"
	// FixFinishExpansion: Field = a concept ("map/concept") held by both
	// "<id>.md" and the stub "<id>/index.md" the server generated
	// (expanded_ambiguous). The repair moves the page into the folder; it removes
	// a file, so it is applied only by an explicit kb_repair.
	FixFinishExpansion = "finish_expansion"
	// FixRenameHeading and FixReorderSections (D352) are declared with the
	// template checks, in template.go.
)

// Fix is the machine-readable remedy of a finding whose repair is mechanical.
type Fix struct {
	Kind  string `json:"kind"`
	Field string `json:"field"`
	// From is the list item a list_value fix replaces or removes (D1197).
	From string `json:"from,omitempty"`
	// To is the replacement text. unescape_newlines has none: the corrected
	// body is computed by UnescapeNewlines and sent raw by the write gate.
	To string `json:"to,omitempty"`
	// Targets are the concepts a fix edits when they are not the finding's own
	// (retarget_links, D366); empty for every other kind.
	Targets []string `json:"targets,omitempty"`
}

// Removes reports a fix that deletes data a person wrote: a list_value with
// no replacement (D1197). Such a fix is applied only by an explicit
// kb_repair, never by the write path or the background repair.
func (f *Fix) Removes() bool {
	return f != nil && f.Kind == FixListValue && f.To == ""
}

// FixableChecks are the checks whose findings carry a Fix, which is what
// kb_repair accepts (D290). A check that gains a Fix is added here: the list
// is the repair tool's contract, and a test pins it to what the checks emit.
var FixableChecks = checkNames(func(s CheckSpec) bool { return len(s.FixKinds) > 0 })

// ExplicitRepairOnly reports whether the check's fix is applied only by a
// kb_repair that names it (kb_repair "*" leaves it out).
func ExplicitRepairOnly(name string) bool {
	s, ok := Spec(name)
	return ok && s.ExplicitRepairOnly
}

// StandardFieldSynonyms maps each standard frontmatter field to the synonyms
// KBs are known to use for it (nonstandard_field). Keys are matched
// case-insensitively. docs/lint.md lists every entry: the table is the
// documentation, so a new entry needs its line there. No synonym may appear
// under two standard fields.
var StandardFieldSynonyms = map[string][]string{
	"timestamp":     {"updated", "updated_at", "last_updated", "modified", "date", "aggiornato", "data"},
	"provenance":    {"sources", "source", "refs", "fonti", "fonte"},
	"status":        {"state", "stato"},
	"description":   {"summary", "sommario"},
	"tags":          {"keywords", "parole_chiave"},
	"review_after":  {"review_by"},
	"superseded_by": {"replaced_by"},
}

// synonymOf is StandardFieldSynonyms inverted: synonym → standard field.
var synonymOf = func() map[string]string {
	m := map[string]string{}
	for std, syns := range StandardFieldSynonyms {
		for _, s := range syns {
			m[s] = std
		}
	}
	return m
}()

// ToolParamFields are the parameter names of the concept-write tools
// (concept_write, concept_new, concept_patch, concept_batch and its operation
// entries). A frontmatter key with one of these names is an agent that passed
// a tool argument inside the frontmatter object: never intentional, so it is
// reported (tool_param_field) and rejected on write. A test in mcpserver fails
// when a schema property is missing here. "id" carries no frontmatter meaning
// anywhere in the code base (D289), so it is included.
var ToolParamFields = []string{
	"id", "frontmatter", "body", "if_match",
	"template", "vars",
	"old_string", "new_string", "replace_all", "edits", "unset",
	"frontmatter_append", "frontmatter_remove",
	"operations", "op", "index_entry",
	"dry_run", "plan_hash",
}

// IsToolParamField reports whether key is a concept-write tool parameter name.
func IsToolParamField(key string) bool {
	for _, p := range ToolParamFields {
		if p == key {
			return true
		}
	}
	return false
}

// Thresholds of missing_value_contract.
const (
	valueContractMinConcepts = 5
	valueContractMaxValues   = 8
	valueContractMinValues   = 2 // distinct values observed before a vocabulary is proposed (#2239)
	valueContractTypedShare  = 0.9
)

// conceptInput is what the frontmatter-driven checks of one concept need.
type conceptInput struct {
	RelPath        string
	Body           string
	FrontmatterRaw string           // raw frontmatter block (between ---), for malformed detection
	Parsed         *okf.Frontmatter // nil when the concept has no readable frontmatter
	Registry       registryLint
	// RemotePrefixes are the KB's remote_path_prefixes: machine_path does not
	// flag a path under one.
	RemotePrefixes []string
	MapName        string          // "" outside a map
	Contract       *kb.MapContract // nil outside a map
	// Catalog is the KB's templates (D352); nil unless the page's map sets a
	// template key, so a map without them reads no template.
	Catalog kb.TemplateCatalog
	// History says whether the page has git history; nil when unknown.
	History func() bool
	// PersonalData is the KB's personal_data mode; the zero value is warn and
	// off skips the personal_data check.
	PersonalData kb.PersonalDataMode
}

// frontmatterFindings computes the checks that depend only on one concept's
// own frontmatter, body and map contract: stale_claim, machine_path,
// missing_title, the map field contract and the two conformance checks. Run and
// CheckConcept both call it, so there is one implementation.
func frontmatterFindings(in conceptInput) []Finding {
	var out []Finding
	parsed := in.Parsed

	// --- malformed_frontmatter (D295 WP5) ---
	// A scalar value followed by indented lines that look like block-list
	// continuations: the stdlib-only parser (D8) silently truncates the value.
	if in.FrontmatterRaw != "" {
		out = append(out, detectMalformedFrontmatter(in.RelPath, in.FrontmatterRaw)...)
	}

	// --- stringified_list (D314) ---
	if parsed != nil {
		out = append(out, detectStringifiedLists(in.RelPath, parsed)...)
	}

	// --- stale_claim ---
	if parsed != nil {
		if raVal, ok := parsed.Get("review_after"); ok {
			if dateStr, ok := raVal.(string); ok {
				if ReviewAfterPast(dateStr) {
					out = append(out, newFinding("stale_claim", Finding{
						Path:    in.RelPath,
						Message: fmt.Sprintf("review_after %s is in the past", dateStr),
					}))
				}
			}
		}
	}

	// --- status_semantics (D321) ---
	if parsed != nil {
		if status, _ := frontmatterValue(parsed, "status").(string); activeNotOpen(parsed, in.Contract) {
			out = append(out, newFinding("status_semantics", Finding{Path: in.RelPath,
				Message: fmt.Sprintf("status %q in a journal means the page is valid, not that work is open — use open, in-progress, blocked or another work status; if this journal reads it as open, list it in open_statuses", status)}))
		}
	}

	// --- contradiction_status (#2187) ---
	if parsed != nil {
		if msg := contradictionStatusProblem(parsed, in.Contract); msg != "" {
			out = append(out, newFinding("contradiction_status", Finding{Path: in.RelPath, Message: msg}))
		}
	}

	// --- machine_path (D75 WP6 / D124) ---
	// A verbatim external document is not the KB's writing (#1195, D1195).
	if all := disallowedMachinePaths(in.Body, in.RemotePrefixes); len(all) > 0 && !externalOrigin(parsed) {
		disallowed := all[0]
		msg := fmt.Sprintf("client-local path %q — use {{repo:<key>}}/{{path:<name>}} instead (D75), or $HOME/… for a path in the reader's own home; a path on a remote host the KB documents is covered by listing its prefix under remote_path_prefixes in settings.yaml; operational paths on containers/remote hosts are not client-local (D124): a path on a remote host goes in a fenced block that opens with its `ssh <host>` line or a `user@host$` prompt, or follows a line naming `ssh <host>`; a verbatim third-party document is marked `origin: external`", disallowed)
		// One finding per concept, but naming every path: fixing the first
		// must not be how the author learns about the second.
		if rest := all[1:]; len(rest) > 0 {
			shown := rest
			if len(shown) > 5 {
				shown = shown[:5]
			}
			msg += fmt.Sprintf(" — and %d more here: %s", len(rest), strings.Join(shown, ", "))
		}
		// A declared key whose default covers the path is the answer,
		// not a generic hint (D263).
		if s := in.Registry.suggestion(disallowed); s != "" {
			msg += fmt.Sprintf(" — use `%s`, declared in %s", s, kb.PathRegistryFile)
		}
		out = append(out, newFinding("machine_path", Finding{Path: in.RelPath, Message: msg}))
	}

	// --- mangled_placeholder (D314) ---
	if f, ok := detectMangledPlaceholders(in.RelPath, in.Body); ok {
		out = append(out, f)
	}

	// --- missing_title ---
	// validate only requires a type, yet the title is the label concept_list,
	// search results and curated indexes show: an untitled concept is listed
	// with an empty one. The first H1 is the value an author almost always
	// meant; without a usable one, a slug file name is the label (D357).
	if parsed == nil || emptyFrontmatterValue(frontmatterValue(parsed, "title")) {
		msg := "no title in frontmatter: concept_list and search show it with an empty label"
		f := Finding{Path: in.RelPath}
		if h1 := firstH1(in.Body); h1 != "" {
			msg += fmt.Sprintf(" — suggested: title: %q (its first heading)", h1)
		}
		if to := suggestedTitle(in); to != "" && parsed != nil {
			f.Fix = &Fix{Kind: FixSetValue, Field: "title", To: to}
		}
		f.Message = msg
		out = append(out, newFinding("missing_title", f))
	}

	// --- title_h1_mismatch (D315, D357) ---
	// Both exist and differ. The title is what listings, search and the Atlas
	// show, so the heading is normally the one that is wrong; but when the
	// title is the one title_quality rejects and the heading is not, the
	// heading is the good side and the title takes its text.
	if parsed != nil {
		title := titleOf(parsed)
		if h1 := firstH1(in.Body); title != "" && h1 != "" && h1 != title {
			f := Finding{
				Path:    in.RelPath,
				Message: fmt.Sprintf("title %q and first heading %q differ: the title is the label shown in concept_list, search and the Atlas; the heading should match", title, h1),
			}
			_, hasStatus := parsed.Get("status")
			titleBad := len(titleTextIssues(in.Contract, hasStatus, title)) > 0
			h1Bad := len(titleTextIssues(in.Contract, hasStatus, h1)) > 0
			switch {
			case titleBad && h1Bad:
				f.Message += "; both fail title_quality, so neither is picked for you"
			case titleBad:
				f.Fix = &Fix{Kind: FixSetValue, Field: "title", To: h1}
				f.Message += "; the title fails title_quality and the heading does not, so the title takes the heading's text"
			default:
				f.Fix = &Fix{Kind: FixSyncH1, To: title}
			}
			out = append(out, newFinding("title_h1_mismatch", f))
		}
		if !externalOrigin(parsed) { // #1195, D1195
			out = append(out, titleQualityFindings(in, parsed, title)...)
		}
	}

	// --- repeated_link (D357) ---
	out = append(out, repeatedLinkFindings(in.RelPath, in.Body)...)
	// --- escaped_newlines ---
	out = append(out, escapedNewlineFindings(in.RelPath, in.Body)...)

	// --- missing_required_field / invalid_field_value / forbidden_field ---
	if in.Contract != nil {
		conceptType := ""
		if parsed != nil {
			conceptType = parsed.Type()
		}
		for _, field := range in.Contract.RequiredFor(conceptType) {
			missing := parsed == nil
			if !missing {
				value, exists := parsed.Get(field)
				missing = !exists || emptyFrontmatterValue(value)
			}
			if missing {
				out = append(out, newFinding("missing_required_field", Finding{
					Path:    in.RelPath,
					Message: fmt.Sprintf("missing required field %q required by map %q", field, in.MapName),
				}))
			}
		}
		out = append(out, mapFieldContractFindings(in.RelPath, in.MapName, *in.Contract, parsed)...)
	}

	if parsed != nil {
		out = append(out, nonstandardFieldFindings(in)...)
		out = append(out, proseValueFindings(in)...)
		out = append(out, decayFindings(in)...)
		out = append(out, templateFindings(in)...)
		out = append(out, toolParamFieldFindings(in.RelPath, parsed)...)
	}
	return out
}

// contractNamesField says whether the contract requires the field or lists
// allowed values for it, for the concept type or for every type.
func contractNamesField(c kb.MapContract, conceptType, field string) bool {
	for _, f := range c.RequiredFor(conceptType) {
		if strings.EqualFold(f, field) {
			return true
		}
	}
	_, ok := c.AllowedValues(conceptType, field)
	return ok
}

// nonstandardFieldFindings reports each frontmatter key that is a known
// synonym of a standard field (nonstandard_field, warning).
func nonstandardFieldFindings(in conceptInput) []Finding {
	var out []Finding
	conceptType := in.Parsed.Type()
	for _, key := range in.Parsed.Keys() {
		// lint_ignore was a field (D159) until D907 removed every way to
		// silence a finding: the key does nothing now, and the repair drops it.
		if key == "lint_ignore" {
			out = append(out, newFinding("nonstandard_field", Finding{
				Path:    in.RelPath,
				Message: `frontmatter key "lint_ignore" was removed (D907): nothing silences a finding, so fix the page instead — the repair drops the key`,
				Fix:     &Fix{Kind: FixDropField, Field: key},
			}))
			continue
		}
		std, ok := synonymOf[strings.ToLower(key)]
		if !ok {
			continue
		}
		// A field the page's own map contract names (required_fields or
		// field_values, for the page's type or "*") is the name the map asks
		// for: the page keeps it, the contract being explicit.
		if in.Contract != nil && contractNamesField(*in.Contract, conceptType, key) {
			continue
		}
		// A field a keyed type owns (IngestPlan.sources, IngestUnit.source: D1201)
		// is that type's own key, never a synonym of provenance.
		if kb.IsKeyedField(conceptType, key) {
			continue
		}
		// A timestamp synonym such as "data" or "date" is an ordinary English
		// word: only a date-shaped value makes it a stand-in for the timestamp.
		if std == "timestamp" {
			if v, _ := in.Parsed.Get(key); !dateShaped(v) {
				continue
			}
		}
		f := newFinding("nonstandard_field", Finding{Path: in.RelPath})
		if _, both := in.Parsed.Get(std); both {
			f.Message = fmt.Sprintf("has both %q and the standard field %q — merge the values by hand and drop %q", key, std, key)
		} else {
			f.Message = fmt.Sprintf("uses %q for the standard field %q — rename it, so the tools that read %q see it", key, std, std)
			f.Fix = &Fix{Kind: FixRenameField, Field: key, To: std}
		}
		out = append(out, f)
	}
	return out
}

// toolParamFieldFindings reports each frontmatter key named like a concept-write
// tool parameter (tool_param_field, warning, drop_field).
func toolParamFieldFindings(relPath string, parsed *okf.Frontmatter) []Finding {
	var out []Finding
	for _, key := range parsed.Keys() {
		if !IsToolParamField(key) {
			continue
		}
		out = append(out, newFinding("tool_param_field", Finding{
			Path:    relPath,
			Message: fmt.Sprintf("frontmatter key %q is a write-tool parameter, not a field — it was probably passed inside the frontmatter object by mistake", key),
			Fix:     &Fix{Kind: FixDropField, Field: key},
		}))
	}
	return out
}

// CheckConcept computes the page-level checks for one concept without walking
// the KB (D289): conceptFindings restricted to the OnWrite checks (D354), the
// ones a write response can return. Nothing silences a finding (D907). Graph
// checks are out of scope, they need the whole KB.
func CheckConcept(k *kb.KB, id okf.ConceptID, content string) []Finding {
	fmRaw, body, hasFM := okf.SplitFrontmatter(content)
	var parsed *okf.Frontmatter
	if hasFM {
		parsed, _ = okf.ParseFrontmatter(fmRaw)
	}
	in := conceptInput{RelPath: okf.IDToPath(id), Body: body, FrontmatterRaw: fmRaw, Parsed: parsed, History: pageHistory(k, id)}
	in.Registry, _ = loadRegistryLint(k)
	in.RemotePrefixes = loadRemotePathPrefixes(k)
	in.PersonalData = k.PersonalDataMode()
	if parts := strings.Split(string(id), "/"); len(parts) > 1 {
		if contract, err := k.ReadMapContract(parts[0]); err == nil {
			in.MapName, in.Contract = parts[0], &contract
			if contract.HasTemplateKeys() {
				in.Catalog = k.TemplateCatalog()
			}
		}
	}
	return conceptFindings(conceptCtx{
		ID: id, In: in, Write: true,
		KBRoot: k.Root, HasSecretsDir: secretsDirExists(k), LegacyPaths: readInstructions(k).legacyPaths,
	})
}

// valueContractFindings reports, per map, the scalar fields that look like a
// vocabulary and have no field_values contract (the missing_value_contract observation, D947).
func valueContractFindings(mapName string, contract kb.MapContract, fms map[okf.ConceptID]*okf.Frontmatter) []Finding {
	type carrier struct{ typ, value string }
	byField := map[string][]carrier{}
	prefix := mapName + "/"
	for id, parsed := range fms {
		if !strings.HasPrefix(string(id), prefix) {
			continue
		}
		for _, key := range parsed.Keys() {
			if v, isStr := frontmatterValue(parsed, key).(string); isStr && strings.TrimSpace(v) != "" {
				byField[key] = append(byField[key], carrier{parsed.Type(), strings.TrimSpace(v)})
			}
		}
	}
	skip := map[string]bool{
		"title": true, "type": true, "description": true, "timestamp": true,
		"review_after": true, "superseded_by": true,
		"waiting_on": true, // free text (D321)
		// D295 WP3: free-form, source-like and list-valued fields are never
		// vocabulary candidates.
		"provenance": true, "tags": true, "resource": true, "secrets_source": true,
	}
	var fields []string
	for f := range byField {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	var out []Finding
	for _, field := range fields {
		if skip[field] {
			continue
		}
		if _, syn := synonymOf[strings.ToLower(field)]; syn {
			continue
		}
		carriers := byField[field]
		if len(carriers) < valueContractMinConcepts {
			continue
		}
		counts, types := map[string]int{}, map[string]int{}
		for _, c := range carriers {
			counts[c.value]++
			types[c.typ]++
		}
		// D313: a field whose every value is date-shaped (claimed_at, due) holds
		// instants, not a vocabulary: proposing one is noise nobody can accept.
		if field != "status" && allDateShaped(counts) {
			continue
		}
		// #1378: a commit SHA (source_revision) repeats across a batch of pages
		// but changes at the next pass: it is a stamp, not a vocabulary.
		if field != "status" && allSHAShaped(counts) {
			continue
		}
		// #686: an identifier (every value its own, or a URL) is not a vocabulary.
		if field != "status" && identifierValued(counts, len(carriers)) {
			continue
		}
		// #2239: one observed value is no vocabulary; a contract made from it
		// would refuse the next legitimate value.
		if len(counts) < valueContractMinValues {
			continue
		}
		// D295 WP3: status is always eligible (vocabulary every reader
		// assumes), with no distinct-value cap.
		if field != "status" && len(counts) > valueContractMaxValues {
			continue
		}
		dominant := ""
		for t, n := range types {
			if n > types[dominant] || (n == types[dominant] && t < dominant) {
				dominant = t
			}
		}
		// #2226: the server writes this field with its own vocabulary; a
		// contract built from the values seen now would refuse its next write.
		if _, owned := kb.ServerOwnedValues(dominant, field); owned {
			continue
		}
		typed := dominant != "" && float64(types[dominant])/float64(len(carriers)) >= valueContractTypedShare
		if _, declared := contract.FieldValues[field]; declared {
			continue
		}
		if _, declared := contract.FieldValuesByType[dominant][field]; declared && dominant != "" {
			continue
		}
		values := make([]string, 0, len(counts))
		for v := range counts {
			values = append(values, v)
		}
		// D296: status folds its synonyms onto one member per family.
		var proposed []string
		var mapping map[string]string
		if field == "status" {
			// A prose value proposes its leading token (prose_value moves
			// the rest into the body).
			tokens := map[string]int{}
			proseTo := map[string]string{}
			for v, n := range counts {
				if tok, _, prose := SplitProse(v); prose {
					tokens[tok] += n
					proseTo[v] = tok
				} else {
					tokens[v] += n
				}
			}
			proposed, mapping = foldVocabulary(tokens, familiesFor(&contract))
			for v, tok := range proseTo {
				if mapping == nil {
					mapping = map[string]string{}
				}
				if canon, ok := mapping[tok]; ok {
					tok = canon
				}
				mapping[v] = tok
			}
		}
		sort.Slice(values, func(i, j int) bool {
			if counts[values[i]] != counts[values[j]] {
				return counts[values[i]] > counts[values[j]]
			}
			return values[i] < values[j]
		})
		observed := make([]string, len(values))
		for i, v := range values {
			observed[i] = fmt.Sprintf("%s ×%d", v, counts[v])
		}
		sort.Strings(values)
		key := "field_values." + field
		if typed {
			key = "field_values." + dominant + "." + field
		}
		if proposed == nil {
			proposed = values
		}
		msg := fmt.Sprintf("field %q takes %d distinct value(s) across %d concepts (%s) and has no value contract — declare it in _map.md: %s: [%s]",
			field, len(counts), len(carriers), strings.Join(observed, ", "), key, strings.Join(proposed, ", "))
		msg += " (declaring it narrows future writes: any other value is refused until the list names it)"
		if len(mapping) > 0 {
			from := make([]string, 0, len(mapping))
			for m := range mapping {
				from = append(from, m)
			}
			sort.Strings(from)
			pairs := make([]string, len(from))
			for i, m := range from {
				pairs[i] = fmt.Sprintf("%s→%s ×%d", m, mapping[m], counts[m])
			}
			msg += "; then kb_repair invalid_field_value converges " + strings.Join(pairs, ", ")
		}
		p := &Proposal{Key: key, Field: field, Values: proposed, Mapping: mapping}
		if typed {
			p.Type = dominant
		}
		out = append(out, newObservation("missing_value_contract", Finding{
			Path:     mapName + "/_map.md",
			Message:  msg,
			Proposal: p,
		}))
	}
	return out
}

// detectMalformedFrontmatter checks for a scalar value followed by indented
// block-list-like lines that the OKF parser (D8) silently ignores, truncating
// the value. The shape: `key: "- a"` then `  - b` (indented, unquoted).
func detectMalformedFrontmatter(relPath, fmRaw string) []Finding {
	lines := strings.Split(strings.ReplaceAll(fmRaw, "\r\n", "\n"), "\n")
	var out []Finding
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Only a top-level key can own a value; an indented or list line is
		// itself a continuation and is reported under its key.
		if line[0] == ' ' || line[0] == '\t' || line[0] == '-' {
			continue
		}
		colonIdx := strings.Index(line, ":")
		if colonIdx < 0 {
			continue
		}
		key := strings.TrimSpace(line[:colonIdx])
		valueRaw := strings.TrimSpace(line[colonIdx+1:])
		// Only scalar values: not empty (block list), not flow list.
		if valueRaw == "" || strings.HasPrefix(valueRaw, "[") || strings.HasPrefix(valueRaw, "|") || strings.HasPrefix(valueRaw, ">") {
			continue
		}
		// Check if the next non-blank line is indented and starts with "- ".
		for j := i + 1; j < len(lines); j++ {
			next := lines[j]
			if strings.TrimSpace(next) == "" {
				continue
			}
			// Indented (leading spaces) and starts with "- " after trimming.
			if len(next) > 0 && (next[0] == ' ' || next[0] == '\t') && strings.HasPrefix(strings.TrimSpace(next), "- ") {
				out = append(out, newFinding("malformed_frontmatter", Finding{
					Path:    relPath,
					Message: fmt.Sprintf("key %q has a scalar value followed by indented list lines (line %d): the parser silently truncates the value", key, j+1),
				}))
			}
			break // only check the immediately following non-blank line
		}
	}
	return out
}

// identifierMinCarriers is the fewest carriers for "every value distinct" to
// mean an identifier: two distinct values could still be a two-member vocabulary.
const identifierMinCarriers = 3

// identifierValued reports whether a field's values (value → carriers count,
// carriers in total) are identifiers, not a vocabulary (#686): every value is
// URL-shaped, or each carrier holds a value of its own (at least
// identifierMinCarriers carriers). A vocabulary is a field whose values repeat.
func identifierValued(counts map[string]int, carriers int) bool {
	if len(counts) == 0 {
		return false
	}
	urls := true
	for v := range counts {
		if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
			urls = false
			break
		}
	}
	return urls || (carriers >= identifierMinCarriers && len(counts) == carriers)
}

// allSHAShaped reports whether every value is a commit SHA: hex of 7 to 40
// characters or 64 (SHA-256), either case (#1378). The test is on the shape,
// never on the field name; digests with a prefix and semver are not matched.
func allSHAShaped(counts map[string]int) bool {
	for v := range counts {
		n := len(v)
		if n < 7 || (n > 40 && n != 64) {
			return false
		}
		for _, r := range v {
			if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
				return false
			}
		}
	}
	return len(counts) > 0
}

func allDateShaped(counts map[string]int) bool {
	for v := range counts {
		if !dateShaped(v) {
			return false
		}
	}
	return len(counts) > 0
}

// dateShaped reports whether v is a scalar string that parses as YYYY-MM-DD or
// RFC3339. Anything else (other text, a list) is not a timestamp.
func dateShaped(v interface{}) bool {
	str, ok := v.(string)
	if !ok {
		return false
	}
	str = strings.TrimSpace(str)
	if _, err := time.Parse("2006-01-02", str); err == nil {
		return true
	}
	_, err := time.Parse(time.RFC3339, str)
	return err == nil
}

// listFields are the frontmatter keys whose value is a list of strings. A
// string stored under one of them is the shape stringified_list reports.
var listFields = map[string]bool{
	"provenance": true, "tags": true, "related": true,
	"open": true, "secrets_source": true,
}

// listFieldOrder fixes the order findings are emitted in (map iteration is
// random, and lint output is compared by tests and diffed by people).
var listFieldOrder = []string{"provenance", "tags", "related", "open", "secrets_source"}

// listLike reports whether a string value is written as a list: a bracketed
// flow list, several of them joined by "; " ("[a]; [b]"), or a block-list item
// that lost its siblings ("- a"). The OKF parser sends a quoted "[a, b]" to the
// scalar branch (a leading quote is not "["), so the value reaches lint as a
// string, not a []string (D314).
func listLike(v string) bool {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "- ") {
		return true
	}
	if strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
		return true
	}
	return strings.Contains(v, "; [")
}

// looksStringified reports whether a string stored under a list field is the
// wrong type (D357): any non-blank string is, whether it is written as a list
// or is a bare scalar (`tags: "x, y"`, `tags: backup`).
func looksStringified(v string) bool { return strings.TrimSpace(v) != "" }

// splitFields are the list fields whose items are identifiers, so a bare
// "x, y" is two items. provenance and secrets_source hold citations, which may
// contain commas ("Talk, 2024"): a bare string there is one item (D357).
var splitFields = map[string]bool{"tags": true, "related": true, "open": true}

// ListItems extracts the items of a string stored under the list field
// `field`. A written list ("[a, b]", "[a]; [b]", "- a") gives its elements,
// trimmed of brackets, quotes and spaces. A bare string gives its
// comma-separated items for an identifier field and itself, whole, for a
// citation field.
func ListItems(field, v string) []string {
	v = strings.TrimSpace(v)
	if !listLike(v) {
		if !splitFields[field] {
			if v = strings.Trim(v, `"'`); strings.TrimSpace(v) == "" {
				return nil
			}
			return []string{strings.TrimSpace(v)}
		}
		return splitItems(v)
	}
	v = strings.TrimPrefix(v, "- ")
	var items []string
	for _, group := range strings.Split(v, "; ") {
		group = strings.TrimSpace(group)
		group = strings.TrimPrefix(group, "[")
		group = strings.TrimSuffix(group, "]")
		items = append(items, splitItems(group)...)
	}
	return items
}

// splitItems splits on commas, trimming spaces and quotes, dropping empties.
func splitItems(s string) []string {
	var items []string
	for _, it := range strings.Split(s, ",") {
		it = strings.Trim(strings.TrimSpace(it), `"'`)
		if it = strings.TrimSpace(it); it != "" {
			items = append(items, it)
		}
	}
	return items
}

// detectStringifiedLists implements stringified_list (D314, D357): a list field
// whose parsed value is a string. The data type is wrong, and no other check
// sees it.
func detectStringifiedLists(relPath string, fm *okf.Frontmatter) []Finding {
	var out []Finding
	for _, key := range listFieldOrder {
		raw, ok := fm.Get(key)
		if !ok {
			continue
		}
		str, isStr := raw.(string)
		if !isStr || !looksStringified(str) {
			continue
		}
		out = append(out, newFinding("stringified_list", Finding{
			Path:    relPath,
			Message: fmt.Sprintf("key %q is a string where a list is expected — rewrite it as a proper YAML list", key),
			Fix:     &Fix{Kind: FixListifyField, Field: key},
		}))
	}
	return out
}

// mangledPlaceholderRe matches a placeholder an import unwrapped into prose:
// a `repo:key` / `path:key` code span followed, within 40 characters, by the
// words "between double braces" in one of the languages seen in the field.
var mangledPlaceholderRe = regexp.MustCompile("(?i)`(?:repo|path):[a-z][a-z0-9_-]*`.{0,40}?(?:fra doppie graffe|tra doppie graffe|between double braces|between double curly|in double braces|in double curly|entre doubles accolades)")

// detectMangledPlaceholders implements mangled_placeholder (D314): one finding
// per concept naming every match. Fenced blocks are skipped, and so is any
// line holding "{{": that is documentation of the syntax, not a casualty of it.
// MaskCodeSpans is deliberately not used: it would blank the very code span
// the pattern is anchored on.
func detectMangledPlaceholders(relPath, body string) (Finding, bool) {
	var matches []string
	lines := strings.Split(body, "\n")
	kinds := kb.FenceKinds(body)
	for i, line := range lines {
		if kinds[i] != kb.LineText {
			continue
		}
		if strings.Contains(line, "{{") {
			continue
		}
		matches = append(matches, mangledPlaceholderRe.FindAllString(line, -1)...)
	}
	if len(matches) == 0 {
		return Finding{}, false
	}
	return newFinding("mangled_placeholder", Finding{
		Path:    relPath,
		Message: fmt.Sprintf("body contains what looks like a placeholder rewritten as prose: %s — restore the {{…}} syntax", strings.Join(matches, "; ")),
	}), true
}

// titleOf is a concept's frontmatter title with its whitespace collapsed, or
// "" when it has none or it is not a scalar.
func titleOf(fm *okf.Frontmatter) string {
	v, _ := frontmatterValue(fm, "title").(string)
	return strings.Join(strings.Fields(v), " ")
}

// defaultTitleMaxLength is the length above which a title is a sentence, not
// a label (title_quality). No key changes it (D907).
const defaultTitleMaxLength = 100

// titleStatusWords are lifecycle words that decay when embedded in a title.
var titleStatusWords = []string{"attivo", "active", "dismesso", "deprecated", "draft", "superseded", "preparazione", "archiviato", "archived", "declassato"}

var datePrefixedSlug = regexp.MustCompile(`^\d{4}-\d{2}`)

// titleQualityFindings implements title_quality (D315): decorative
// characters, over-long titles, a status word where the status field already
// says it, a term the map forbids, and a date-prefixed slug outside a
// journal. Only the decorative-characters case has a fix (D366): stripping
// them leaves one possible title. The rest are judgements about wording.
func titleQualityFindings(in conceptInput, fm *okf.Frontmatter, title string) []Finding {
	if title == "" {
		return nil
	}
	var out []Finding
	add := func(msg string) {
		out = append(out, newFinding("title_quality", Finding{Path: in.RelPath, Message: msg}))
	}
	_, hasStatus := fm.Get("status")
	for _, msg := range titleTextIssues(in.Contract, hasStatus, title) {
		if strings.HasPrefix(msg, decorativeTitleMsg) {
			f := newFinding("title_quality", Finding{Path: in.RelPath, Message: msg})
			// Only when something usable is left: a title that is all
			// decoration has no unique replacement.
			if to := StripDecoration(title); to != "" && to != title {
				f.Fix = &Fix{Kind: FixSetValue, Field: "title", To: to}
			}
			out = append(out, f)
			continue
		}
		add(msg)
	}
	slug := strings.TrimSuffix(path.Base(in.RelPath), ".md")
	if in.MapName != "" && datePrefixedSlug.MatchString(slug) && (in.Contract == nil || in.Contract.Kind != "journal") {
		add("date-prefixed ID in a non-journal map; journal entries belong in a journal, map concepts use a descriptive slug")
	}
	return out
}

// titleTextIssues is the title_quality predicate over a text (D357): what is
// wrong with it as a label, one message per problem. title_quality reports it
// for the title, and title_h1_mismatch / missing_title ask it of the heading
// they would copy into the title, so the two checks cannot disagree about
// what a good title is. hasStatus: the concept carries a status field.
func titleTextIssues(contract *kb.MapContract, hasStatus bool, title string) []string {
	if title == "" {
		return nil
	}
	var out []string
	var deco []string
	for _, r := range title {
		if isDecorative(r) {
			deco = append(deco, string(r))
		}
	}
	if len(deco) > 0 {
		out = append(out, fmt.Sprintf(decorativeTitleMsg+" (%s); titles are labels shown in listings and the Atlas: prefer plain text", strings.Join(deco, " ")))
	}
	if n := len([]rune(title)); n > defaultTitleMaxLength {
		out = append(out, fmt.Sprintf("title is %d characters (limit %d); a title is a label, not a sentence", n, defaultTitleMaxLength))
	}
	lower := strings.ToLower(title)
	if hasStatus {
		for _, w := range titleStatusWords {
			if statusWordInPosition(lower, w) {
				out = append(out, fmt.Sprintf("title contains status word %q; the status field tracks lifecycle — a status in the title decays with the page", w))
				break
			}
		}
	}
	if contract != nil {
		for _, term := range contract.ForbiddenTitleTerms {
			if t := strings.ToLower(strings.TrimSpace(term)); t != "" && strings.Contains(lower, t) {
				out = append(out, fmt.Sprintf("title contains forbidden term %q (declared in the map contract)", term))
			}
		}
	}
	return out
}

// trailingGroup matches a title's trailing (...) or [...].
var trailingGroup = regexp.MustCompile(`[(\[]([^()\[\]]*)[)\]]\s*$`)

// statusWordInPosition reports whether word sits where a status sits in the
// lowercased title: its last word (which covers "X — active" and "X active")
// or inside a trailing (...) or [...]. The word in the middle of a name
// ("the active pool", "Active-active cluster") is vocabulary, not a status.
func statusWordInPosition(lower, word string) bool {
	if m := trailingGroup.FindStringSubmatch(lower); m != nil && containsWord(m[1], word) {
		return true
	}
	f := strings.Fields(lower)
	if len(f) == 0 {
		return false
	}
	last := strings.TrimFunc(f[len(f)-1], func(r rune) bool { return !unicode.IsLetter(r) })
	return last == word
}

// decorativeTitleMsg opens the title_quality message about decorative
// characters; titleQualityFindings recognises the case by it.
const decorativeTitleMsg = "title contains decorative characters"

// isDecorative is true for emoji and pictographs only: the Unicode Emoji
// property (including the dingbats that are emoji), regional indicators,
// variation selectors and the zero-width joiner. The text dingbats ✓ ✗ ❯ ➜
// are not emoji and stay (they appear in titles as marks and prompts). ASCII
// symbols (^ ` ~), the degree sign and the registered, copyright and
// trade-mark signs are part of a title's meaning, never decoration (#1503).
func isDecorative(r rune) bool {
	switch {
	case r == '\u00B0' || r == '\u00AE' || r == '\u00A9' || r == '\u2122':
		return false
	case r < 0x80:
		return false
	case r == '\u200D' || (r >= '\uFE00' && r <= '\uFE0F'):
		return true
	case r >= 0x1F1E6 && r <= 0x1F1FF: // regional indicators (flags)
		return true
	}
	return unicode.Is(extendedPictographic, r)
}

// extendedPictographic holds the characters of the Unicode Emoji property that
// titles meet. It is the emoji themselves, not the whole Extended_Pictographic
// property: that one also reserves the ranges around them (U+2669..U+267A holds
// the music signs, U+2300..U+23FF the technical symbols), and "C♯ minor",
// "♭ key" or "⌥ shortcuts" are part of a title's meaning. The arrows
// U+2194..U+21AA are left out for the same reason ("A ↔ B").
var extendedPictographic = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x203C, 0x203C, 1}, {0x2049, 0x2049, 1}, {0x2139, 0x2139, 1}, {0x231A, 0x231B, 1},
		{0x2328, 0x2328, 1}, {0x23CF, 0x23CF, 1}, {0x23E9, 0x23F3, 1}, {0x23F8, 0x23FA, 1},
		{0x24C2, 0x24C2, 1}, {0x25AA, 0x25AB, 1}, {0x25B6, 0x25B6, 1}, {0x25C0, 0x25C0, 1},
		{0x25FB, 0x25FE, 1}, {0x2600, 0x2604, 1}, {0x260E, 0x260E, 1}, {0x2611, 0x2611, 1},
		{0x2614, 0x2615, 1}, {0x2618, 0x2618, 1}, {0x261D, 0x261D, 1}, {0x2620, 0x2620, 1},
		{0x2622, 0x2623, 1}, {0x2626, 0x2626, 1}, {0x262A, 0x262A, 1}, {0x262E, 0x262F, 1},
		{0x2638, 0x263A, 1}, {0x2640, 0x2640, 1}, {0x2642, 0x2642, 1}, {0x2648, 0x2653, 1},
		{0x265F, 0x2660, 1}, {0x2663, 0x2663, 1}, {0x2665, 0x2666, 1}, {0x2668, 0x2668, 1},
		{0x267B, 0x267B, 1}, {0x267E, 0x267F, 1}, {0x2692, 0x2697, 1}, {0x2699, 0x2699, 1},
		{0x269B, 0x269C, 1}, {0x26A0, 0x26A1, 1}, {0x26A7, 0x26A7, 1}, {0x26AA, 0x26AB, 1},
		{0x26B0, 0x26B1, 1}, {0x26BD, 0x26BE, 1}, {0x26C4, 0x26C5, 1}, {0x26C8, 0x26C8, 1},
		{0x26CE, 0x26CF, 1}, {0x26D1, 0x26D1, 1}, {0x26D3, 0x26D4, 1}, {0x26E9, 0x26EA, 1},
		{0x26F0, 0x26F5, 1}, {0x26F7, 0x26FA, 1}, {0x26FD, 0x26FD, 1},
		{0x2702, 0x2702, 1}, {0x2705, 0x2705, 1}, {0x2708, 0x270D, 1}, {0x270F, 0x270F, 1},
		{0x2712, 0x2712, 1}, {0x2714, 0x2714, 1}, {0x2716, 0x2716, 1}, {0x271D, 0x271D, 1},
		{0x2721, 0x2721, 1}, {0x2728, 0x2728, 1}, {0x2733, 0x2734, 1}, {0x2744, 0x2744, 1},
		{0x2747, 0x2747, 1}, {0x274C, 0x274C, 1}, {0x274E, 0x274E, 1}, {0x2753, 0x2755, 1},
		{0x2757, 0x2757, 1}, {0x2763, 0x2764, 1}, {0x2795, 0x2797, 1}, {0x27A1, 0x27A1, 1},
		{0x27B0, 0x27B0, 1}, {0x27BF, 0x27BF, 1}, {0x2934, 0x2935, 1},
		{0x2B05, 0x2B07, 1}, {0x2B1B, 0x2B1C, 1}, {0x2B50, 0x2B50, 1}, {0x2B55, 0x2B55, 1},
		{0x3030, 0x3030, 1}, {0x303D, 0x303D, 1}, {0x3297, 0x3297, 1}, {0x3299, 0x3299, 1},
	},
	R32: []unicode.Range32{
		{0x1F004, 0x1F004, 1}, {0x1F0CF, 0x1F0CF, 1}, {0x1F170, 0x1F171, 1}, {0x1F17E, 0x1F17F, 1},
		{0x1F18E, 0x1F18E, 1}, {0x1F191, 0x1F19A, 1}, {0x1F201, 0x1F202, 1}, {0x1F21A, 0x1F21A, 1},
		{0x1F22F, 0x1F22F, 1}, {0x1F232, 0x1F23A, 1}, {0x1F250, 0x1F251, 1}, {0x1F300, 0x1F321, 1},
		{0x1F324, 0x1F393, 1}, {0x1F396, 0x1F397, 1}, {0x1F399, 0x1F39B, 1}, {0x1F39E, 0x1F3F0, 1},
		{0x1F3F3, 0x1F3F5, 1}, {0x1F3F7, 0x1F4FD, 1}, {0x1F4FF, 0x1F53D, 1}, {0x1F549, 0x1F54E, 1},
		{0x1F550, 0x1F567, 1}, {0x1F56F, 0x1F570, 1}, {0x1F573, 0x1F57A, 1}, {0x1F587, 0x1F587, 1},
		{0x1F58A, 0x1F58D, 1}, {0x1F590, 0x1F590, 1}, {0x1F595, 0x1F596, 1}, {0x1F5A4, 0x1F5A5, 1},
		{0x1F5A8, 0x1F5A8, 1}, {0x1F5B1, 0x1F5B2, 1}, {0x1F5BC, 0x1F5BC, 1}, {0x1F5C2, 0x1F5C4, 1},
		{0x1F5D1, 0x1F5D3, 1}, {0x1F5DC, 0x1F5DE, 1}, {0x1F5E1, 0x1F5E1, 1}, {0x1F5E3, 0x1F5E3, 1},
		{0x1F5E8, 0x1F5E8, 1}, {0x1F5EF, 0x1F5EF, 1}, {0x1F5F3, 0x1F5F3, 1}, {0x1F5FA, 0x1F64F, 1},
		{0x1F680, 0x1F6C5, 1}, {0x1F6CB, 0x1F6D2, 1}, {0x1F6D5, 0x1F6D7, 1}, {0x1F6DC, 0x1F6E5, 1},
		{0x1F6E9, 0x1F6E9, 1}, {0x1F6EB, 0x1F6EC, 1}, {0x1F6F0, 0x1F6F0, 1}, {0x1F6F3, 0x1F6FC, 1},
		{0x1F7E0, 0x1F7EB, 1}, {0x1F7F0, 0x1F7F0, 1}, {0x1F90C, 0x1F93A, 1}, {0x1F93C, 0x1F945, 1},
		{0x1F947, 0x1F9FF, 1}, {0x1FA70, 0x1FA7C, 1}, {0x1FA80, 0x1FA89, 1}, {0x1FA8F, 0x1FAC6, 1},
		{0x1FACE, 0x1FADC, 1}, {0x1FADF, 0x1FAE9, 1}, {0x1FAF0, 0x1FAF8, 1},
	},
}

// StripDecoration removes the decorative characters title_quality reports
// (D366) and collapses the whitespace they leave. Idempotent.
func StripDecoration(title string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if isDecorative(r) {
			return -1
		}
		return r
	}, title)), " ")
}

// suggestedTitle is the value missing_title's fix gives a concept (D357): its
// first heading when that passes the title_quality predicate, else the
// humanized file stem when the stem is a slug, else "" (nothing to derive).
func suggestedTitle(in conceptInput) string {
	hasStatus := false
	if in.Parsed != nil {
		_, hasStatus = in.Parsed.Get("status")
	}
	if h1 := firstH1(in.Body); h1 != "" && len(titleTextIssues(in.Contract, hasStatus, h1)) == 0 {
		return h1
	}
	stem := strings.TrimSuffix(path.Base(in.RelPath), ".md")
	if slugPattern.MatchString(stem) {
		return HumanizeName(stem)
	}
	return ""
}

// HumanizeName turns a slug-like name into a label: separators become spaces
// and the first letter is upper-cased ("server-b" → "Server b"). Used for the
// title missing_title derives from a file name and the one unmapped_folder's
// scaffold gives a folder (D357).
func HumanizeName(name string) string {
	s := strings.Join(strings.Fields(strings.NewReplacer("-", " ", "_", " ").Replace(name)), " ")
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// containsWord reports whether word occurs in s delimited by non-letters, so
// "draft" matches "Draft plan" and "(draft)" but "active" not "proactive".
func containsWord(s, word string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], word)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(word)
		before := i == 0 || !unicode.IsLetter([]rune(s[:i])[len([]rune(s[:i]))-1])
		after := end == len(s) || !unicode.IsLetter([]rune(s[end:])[0])
		if before && after {
			return true
		}
		from = end
	}
}

// AutoRepairOrder is the checks the server repairs by itself (D323,
// D355, D907): every check whose registered fix may run with no person
// (AutoRepairSafe, D354). Each is mechanical and already guarded; leaving one
// off is what keeps imported KBs drifting. broken_link and
// reciprocal_link_item are deliberately absent: they rewrite or drop links,
// and D309 showed a mutual-pair drop can lose hundreds of edges in one commit.
// The list is a literal, pinned equal to the AutoRepairSafe set by a test, so
// a check added to the registry as safe fails that test until someone decides
// it belongs here. Read it through AutoRepairChecks.
var AutoRepairOrder = []string{
	"nonstandard_field", "tool_param_field", "prose_value", "invalid_field_value",
	"stringified_list", "title_h1_mismatch", "legacy_path", "duplicate_link",
	"index_link_form", "legacy_tool_name", "missing_frontmatter", "unparseable_frontmatter",
	"missing_type", "nonslug_file_name", "missing_title", "repeated_link",
	"value_case_variant", "unmapped_folder",
	// D366: the unambiguous part of three doctor-only checks.
	"index_lists_retired", "link_to_retired", "title_quality",
	// D907: a removed contract key is realigned by one unattended commit.
	"contract_legacy_key",
	// D352, in the order a page needs them: bind it, set its type, its values,
	// reorder its sections, then rename the aliases (a reorder lists headings
	// as written, so it runs before the rename changes them).
	"template_missing", "template_type_mismatch", "template_field_value",
	"template_section_order", "template_section_alias",
}

// AutoRepairChecks returns the checks whose safe fix the server always applies:
// in the write's own commit, by the background repair and by `kb repair
// --apply`. No setting narrows the list (D907). The slice is a copy.
func AutoRepairChecks() []string {
	return append([]string(nil), AutoRepairOrder...)
}
