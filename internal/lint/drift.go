package lint

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/settingschema"
)

// The drift audit's checks (D357): shapes a KB drifts into that nothing
// reported. unknown_type and value_case_variant need KB-wide data (the type
// palette, the spellings of status and type in use), computed once per run in
// newDriftData;
// unmapped_folder and stray_file read the data/ tree.

// An access rule that selects by a type makes rewriting its case an access
// change. These are the words a finding and a repair say it in; they name no
// rule, role or token.
const (
	AccessRuleNote    = "an access rule selects pages by this type"
	AccessRuleFixNote = AccessRuleNote + " and the fix changes who reaches them"
)

// driftData is the KB-wide input of unknown_type and value_case_variant.
type driftData struct {
	// palette is the known concept types: those the KB's templates declare
	// plus the concept_types of its strict maps. Empty means no palette, and
	// unknown_type is silent.
	palette map[string]bool
	// statuses counts each spelling of the status field over every concept.
	statuses map[string]int
	// types counts each spelling of the type field over every concept.
	types map[string]int
	// declaredTypes are the types a map's per-type contract key names.
	declaredTypes map[string]bool
	// roleSelects reports whether an access rule selects by a type.
	roleSelects func(string) bool
}

func newDriftData(k *kb.KB, concepts map[okf.ConceptID]string, contracts map[string]kb.MapContract) driftData {
	d := driftData{palette: map[string]bool{}, statuses: map[string]int{}, types: map[string]int{}, declaredTypes: map[string]bool{}, roleSelects: k.RoleSelectsType}
	for _, t := range k.TemplateTypes() {
		d.palette[t] = true
	}
	for _, c := range contracts {
		for t := range c.RequiredFieldsByType {
			d.declaredTypes[t] = true
		}
		for t := range c.FieldValuesByType {
			d.declaredTypes[t] = true
		}
		if c.OntologyMode != "strict" {
			continue
		}
		for _, t := range c.ConceptTypes {
			if t = strings.TrimSpace(t); t != "" {
				d.palette[t] = true
			}
		}
	}
	for _, content := range concepts {
		raw, _, ok := okf.SplitFrontmatter(content)
		if !ok {
			continue
		}
		fm, err := okf.ParseFrontmatter(raw)
		if err != nil {
			continue
		}
		if s := statusSpelling(fm); s != "" {
			d.statuses[s]++
		}
		if t := typeSpelling(fm); t != "" {
			d.types[t]++
		}
	}
	return d
}

// keyedExempt reports whether typ is a type the server keys on that unknown_type
// leaves alone: no declared type matches it in any case and the page's map is
// not strict (D853).
func (d driftData) keyedExempt(typ string, contract *kb.MapContract) bool {
	if !kb.IsKeyedType(typ) || (contract != nil && contract.OntologyMode == "strict") {
		return false
	}
	for known := range d.palette {
		if strings.EqualFold(known, typ) {
			return false
		}
	}
	return true
}

// statusSpelling is a concept's status as written, or "" when it has none or it
// is not a plain string.
func statusSpelling(fm *okf.Frontmatter) string {
	v, _ := fm.Get("status")
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// typeSpelling is a concept's type as value_case_variant counts it, or "" when
// it has none or it is a template placeholder.
func typeSpelling(fm *okf.Frontmatter) string {
	t := strings.TrimSpace(fm.Type())
	if strings.HasPrefix(t, "{{") {
		return ""
	}
	return t
}

// conceptFindings are the findings of the two per-concept checks.
func (d driftData) conceptFindings(relPath string, fm *okf.Frontmatter, contract *kb.MapContract) []Finding {
	if fm == nil {
		return nil
	}
	var out []Finding

	// --- unknown_type (D357) ---
	// A type the server keys on (D853) is known without a template: skipped
	// unless a declared spelling matches it (that spelling's case fix still
	// applies) or the page's map is strict, where validate refuses the page
	// too and the warning stays.
	// A strict map admits only its own concept_types: a type another strict
	// map declares is in the KB-wide palette but still refused here (#896).
	typ := fm.Type()
	strict := contract != nil && contract.OntologyMode == "strict"
	if strict && typ != "" && d.palette[typ] && !slices.Contains(contract.ConceptTypes, typ) && !strings.HasPrefix(typ, "{{") {
		out = append(out, newFinding("unknown_type", Finding{Path: relPath,
			Message: fmt.Sprintf("type %q is not one of this map's concept_types (%s) — fix: add it to the map's concept_types (map_update), or move the page", typ, strings.Join(contract.ConceptTypes, ", "))}))
	} else if typ != "" && len(d.palette) > 0 && !d.palette[typ] && !strings.HasPrefix(typ, "{{") && !d.keyedExempt(typ, contract) {
		var match []string
		for known := range d.palette {
			if strings.EqualFold(known, typ) {
				match = append(match, known)
			}
		}
		f := Finding{Path: relPath}
		known := make([]string, 0, len(d.palette))
		for t := range d.palette {
			known = append(known, t)
		}
		sort.Strings(known)
		f.Message = fmt.Sprintf("type %q is not one the KB declares (templates and strict maps: %s)", typ, strings.Join(known, ", "))
		report := true
		switch {
		case len(match) == 1:
			f.Fix = &Fix{Kind: FixSetValue, Field: "type", To: match[0]}
			f.Message += fmt.Sprintf(" — fix: set it to %q", match[0])
		case kb.IsKeyedType(typ) && strict:
			f.Message += " — fix: add it to the map's concept_types (map_update), or move the page"
		default:
			// A page in a map that has not adopted types (not strict, no
			// templates required) is a type the KB has not declared yet, not
			// drift, and a KB written before templates would light one problem
			// per page on upgrade (#688). The declaration is the KB's to make,
			// so it is not a finding (D947): kb_review's template_proposal
			// proposes the template its pages already follow.
			report = contract != nil && (contract.OntologyMode == "strict" || contract.StrictTemplates())
			f.Message += fmt.Sprintf(" — fix: declare a %s template (kb_review kind=template_proposal proposes one), or set type to a declared one", typ)
		}
		if report {
			out = append(out, newFinding("unknown_type", f))
		}
	}

	// --- value_case_variant (D357) ---
	// type, unless unknown_type already reported this page (one finding per
	// cause). A spelling the page's own map names stays: a strict map would
	// refuse any other, and per-type rules are looked up by the exact type. A
	// page on another spelling is fixed to the one its map names.
	if t := typeSpelling(fm); t != "" && len(out) == 0 && !ownMapNames(contract, t) {
		if f, ok := d.caseVariant("type", relPath, t, contract); ok {
			out = append(out, f)
		}
	}
	// status in a map whose contract does not constrain it: a constrained
	// field belongs to invalid_field_value.
	if s := statusSpelling(fm); s != "" {
		if contract != nil {
			if _, constrained := contract.AllowedValues(fm.Type(), "status"); constrained {
				return out
			}
		}
		if f, ok := d.caseVariant("status", relPath, s, contract); ok {
			out = append(out, f)
		}
	}
	return out
}

// ownMapNames reports whether the page's map names exactly the type t, in its
// strict concept_types or a per-type contract key. declaredTypes is the union of
// all maps, so without this a page could be fixed to another map's spelling and
// silently leave its own map's required_fields and field_values.
func ownMapNames(c *kb.MapContract, t string) bool {
	if c == nil {
		return false
	}
	_, required := c.RequiredFieldsByType[t]
	_, values := c.FieldValuesByType[t]
	return required || values || (c.OntologyMode == "strict" && slices.Contains(c.ConceptTypes, t))
}

// caseVariant reports a status or type (field) spelled differently,
// case-folded, from one more concepts use. The fix goes to the majority
// spelling; a tie has none. contract is the page's map, read for type only.
//
// For type, a spelling something else recognises beats the majority: fixing a
// page away from it would take the page out of its rules. A palette spelling
// comes first, because unknown_type rewrites any other one to it and the two
// fixes would undo each other; then a type the server keys on, which no map key
// outranks (the server would stop seeing the page); then the spelling the page's
// own map names, whatever the KB-wide count says; then one any per-type map key
// names.
func (d driftData) caseVariant(field, relPath, spelling string, contract *kb.MapContract) (Finding, bool) {
	counts := d.statuses
	if field == "type" {
		counts = d.types
	}
	var variants []string
	for s := range counts {
		if strings.EqualFold(s, spelling) {
			variants = append(variants, s)
		}
	}
	if len(variants) < 2 {
		return Finding{}, false
	}
	sort.Strings(variants)
	candidates := variants
	if field == "type" {
		candidates = d.typeCandidates(variants, contract)
	}
	top, topN, tied := "", 0, false
	for _, s := range candidates {
		switch n := counts[s]; {
		case n > topN:
			top, topN, tied = s, n, false
		case n == topN:
			tied = true
		}
	}
	if !tied && spelling == top {
		return Finding{}, false
	}
	f := Finding{Path: relPath}
	if tied {
		listed := variants
		if field == "type" {
			listed = slices.DeleteFunc(slices.Clone(candidates), func(s string) bool { return counts[s] != topN })
		}
		f.Message = fmt.Sprintf("%s %q is also spelled %s elsewhere, equally often: pick one spelling", field, spelling, quoteList(without(listed, spelling)))
	} else {
		why := "by more concepts"
		// A recognised spelling can win without being the majority.
		if slices.ContainsFunc(variants, func(v string) bool { return v != top && counts[v] >= topN }) {
			why = "where the server or a map recognises it"
		}
		f.Message = fmt.Sprintf("%s %q is spelled %q %s — fix: set it to %q", field, spelling, top, why, top)
		f.Fix = &Fix{Kind: FixSetValue, Field: field, To: top}
	}
	if field == "type" && d.roleSelects(spelling) {
		note := AccessRuleNote
		if f.Fix != nil {
			note = AccessRuleFixNote
		}
		f.Message += "; " + note
	}
	return newFinding("value_case_variant", f), true
}

// typeCandidates are the type spellings the majority is judged among: the
// palette ones, else those the server keys on, else those a per-type map key
// names, else all of them. A spelling the page's map names narrows the palette
// or the keyed ones (Service and digest are keyed in any case).
func (d driftData) typeCandidates(variants []string, contract *kb.MapContract) []string {
	own := func(v string) bool { return ownMapNames(contract, v) }
	for _, recognised := range []func(string) bool{
		func(v string) bool { return d.palette[v] && own(v) },
		func(v string) bool { return d.palette[v] },
		func(v string) bool { return kb.IsKeyedType(v) && own(v) },
		kb.IsKeyedType,
		own,
		func(v string) bool { return d.declaredTypes[v] },
	} {
		var out []string
		for _, v := range variants {
			if recognised(v) {
				out = append(out, v)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return variants
}

func without(list []string, drop string) []string {
	var out []string
	for _, s := range list {
		if s != drop {
			out = append(out, s)
		}
	}
	return out
}

func quoteList(list []string) string {
	q := make([]string, len(list))
	for i, s := range list {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, ", ")
}

// unmappedFolderFindings reports the data/ folders that hold concepts and no
// _map.md (or legacy _archive.md): map_list shows them with no title or kind,
// and no contract applies. Only a top-level folder is a map; a directory inside
// an expanded concept is not reported.
func unmappedFolderFindings(k *kb.KB, archives []string, concepts map[okf.ConceptID]string, scopeMatches func(string) bool) []Finding {
	withConcepts := map[string]bool{}
	for id := range concepts {
		if m, _, ok := strings.Cut(string(id), "/"); ok {
			withConcepts[m] = true
		}
	}
	var out []Finding
	for _, name := range archives {
		if slices.Contains(okf.ReservedMapNames, name) {
			// A hand-made folder (a clone, an import) with a reserved name is
			// invisible to every read, concept_list and lint included (#2710):
			// say so once, whatever it holds. No fix: its pages need a person's
			// concept_move.
			if scopeMatches(name) {
				out = append(out, newFinding("unmapped_folder", Finding{
					Path:    name,
					Message: fmt.Sprintf("folder %q has a reserved name (reserved names: %s): its pages are invisible to concept_list and lint and map_list does not list it — reserved name: rename the folder, e.g. with concept_move of its pages", name, strings.Join(okf.ReservedMapNames, ", ")),
				}))
			}
			continue
		}
		if !withConcepts[name] || !scopeMatches(name) {
			continue
		}
		if _, err := k.ReadRaw(name + "/_map.md"); err == nil {
			continue
		}
		if _, err := k.ReadRaw(name + "/_archive.md"); err == nil {
			continue // legacy_archive_descriptor owns it
		}
		out = append(out, unmappedFolderFinding(k, name, archives))
	}
	return out
}

// declaredMaps returns the top-level folders that carry a descriptor
// (_map.md, or the legacy _archive.md), sorted. A KB with none is a legacy one
// and declares no Maps: no folder is then judged against them.
func declaredMaps(k *kb.KB, archives []string) []string {
	var out []string
	for _, name := range archives {
		if hasMapDescriptor(k, name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func hasMapDescriptor(k *kb.KB, name string) bool {
	if _, err := k.ReadRaw(name + "/_map.md"); err == nil {
		return true
	}
	_, err := k.ReadRaw(name + "/_archive.md")
	return err == nil
}

// closestMaps returns up to three of the declared maps nearest to name by
// edit distance (ties by name): the likely intent behind a typo.
func closestMaps(name string, declared []string) []string {
	type cand struct {
		name string
		d    int
	}
	cs := make([]cand, 0, len(declared))
	for _, m := range declared {
		cs = append(cs, cand{m, settingschema.EditDistance(name, m)})
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].d != cs[j].d {
			return cs[i].d < cs[j].d
		}
		return cs[i].name < cs[j].name
	})
	if len(cs) > 3 {
		cs = cs[:3]
	}
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.name
	}
	return out
}

// unmappedFolderFinding is the unmapped_folder finding of folder name. The
// message names the closest declared Maps when the KB declares any, and
// map_create as the way to declare a new one (#2185): the whole-KB lint and the
// write gate report the same finding, so a refused write and a later lint read
// alike.
func unmappedFolderFinding(k *kb.KB, name string, archives []string) Finding {
	msg := fmt.Sprintf("folder %q holds concepts but is not a declared Map (no _map.md): map_list shows it with no title or kind and no contract applies", name)
	if declared := declaredMaps(k, archives); len(declared) > 0 {
		msg += fmt.Sprintf("; closest declared maps: %s — write under one of them, or declare this one with map_create first", strings.Join(closestMaps(name, declared), ", "))
	}
	if _, err := okf.PathToID(name + ".md"); err != nil {
		// The scaffold would refuse this name at apply: say so now and offer
		// no fix, so a dry run never plans what the apply skips.
		return newFinding("unmapped_folder", Finding{
			Path:    name,
			Message: msg + " — and its name is not a valid map name (no spaces or special characters): rename the folder, then scaffold the descriptor",
		})
	}
	msg += " — fix: scaffold the descriptor"
	return newFinding("unmapped_folder", Finding{
		Path:    name,
		Message: msg,
		Fix:     &Fix{Kind: FixScaffoldMap, Field: name, To: HumanizeName(name)},
	})
}

// strayFileFindings reports the non-Markdown files in data/ that are not an
// asset: at the top of data/ or directly in a map. Anything deeper belongs to
// an expanded concept, whose assets orphan_asset and junk_asset cover; junk and
// dot files are other checks' (junk_file) or the server's own.
func strayFileFindings(k *kb.KB, scope string) []Finding {
	root := k.DataRoot()
	var out []Finding
	_ = filepath.WalkDir(root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil || abs == root {
			return nil
		}
		rel, rerr := filepath.Rel(root, abs)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		depth := strings.Count(rel, "/") + 1
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if depth >= 2 {
				return filepath.SkipDir // an expanded concept: its files are assets
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.EqualFold(filepath.Ext(rel), ".md") || kb.IsJunkPath(rel) {
			return nil
		}
		if scope != "" && rel != scope && !strings.HasPrefix(rel, scope+"/") {
			return nil
		}
		out = append(out, newFinding("stray_file", Finding{
			Path:    rel,
			Message: fmt.Sprintf("%s is not Markdown and not an asset of an expanded concept: move it out of data/, or give it an owner (concept_expand + asset_write); deleting it is your call", rel),
		}))
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// CheckType is unknown_type for one written page: the part of the drift audit
// that needs the type palette (templates and strict maps) but not a read of
// every concept, so the write gate and gate_check with changed_ids report what
// lint reports on that page (#2220). value_case_variant needs the status and
// type spellings of the whole KB and stays with lint.
func CheckType(k *kb.KB, id okf.ConceptID, content string) []Finding {
	// A map's index is no concept for lint (its type is Index), and a write or
	// gate_check can name it.
	if strings.HasSuffix(string(id), "/index") || id == "index" {
		return nil
	}
	fmRaw, _, ok := okf.SplitFrontmatter(content)
	if !ok {
		return nil
	}
	parsed, err := okf.ParseFrontmatter(fmRaw)
	if err != nil || parsed == nil {
		return nil
	}
	archives, err := k.ListArchives()
	if err != nil {
		return nil
	}
	contracts := map[string]kb.MapContract{}
	for _, a := range archives {
		if c, err := k.ReadMapContract(a); err == nil {
			contracts[a] = c
		}
	}
	var contract *kb.MapContract
	if parts := strings.Split(string(id), "/"); len(parts) > 1 {
		if c, ok := contracts[parts[0]]; ok {
			contract = &c
		}
	}
	var out []Finding
	for _, f := range newDriftData(k, nil, contracts).conceptFindings(okf.IDToPath(id), parsed, contract) {
		if f.Check == "unknown_type" {
			out = append(out, f)
		}
	}
	return out
}
