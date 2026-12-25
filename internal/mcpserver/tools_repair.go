package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// repairPlannedCap bounds the planned list of a kb_repair response; the total
// is always reported next to it.
const repairPlannedCap = 50

// repairItem is one finding's fix, bound to the concept it applies to.
type repairItem struct {
	Path string    `json:"path"`
	Fix  *lint.Fix `json:"fix"`
}

// repairSkip is a concept the repair left alone, and why.
type repairSkip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// repairTarget is one concept with every fix it needs and the content hash read
// when the plan was made: the apply step writes with it as if_match.
type repairTarget struct {
	ID    okf.ConceptID
	Path  string
	Hash  string
	Fixes []*lint.Fix
}

// repairLintRun is the lint pass of a repair plan; a test seam that counts it.
var repairLintRun = lint.Run

// repairFindings caches the findings of one lint pass for the checks of a
// multi-check dry run. A nil cache lints on every call.
type repairFindings struct {
	done     bool
	scope    string
	findings []lint.Finding
	// keep, when set, drops the findings the caller may not be told of: one that
	// names another KB (kb_text_cross_ref) is planned only for a caller who reads
	// that KB whole, so an unreadable KB gives no plan item (same rule as lint,
	// crossFindingVisible). fresh never reuses a cached pass (an apply run).
	keep  func(lint.Finding) bool
	fresh bool
	// holdRole leaves out the fixes of roleHeldFix; held counts the ones the
	// plan of value_case_variant left out.
	holdRole bool
	held     int
}

// callerRepairFindings is the repairFindings of one kb_repair call for the
// caller of ctx: a dry run of several checks shares one lint pass, an apply
// run re-lints for every check.
func callerRepairFindings(ctx context.Context, k *kb.KB, shared bool) *repairFindings {
	return &repairFindings{fresh: !shared, keep: func(f lint.Finding) bool {
		return !crossNamed(f) || crossFindingVisible(ctx, k, f)
	}}
}

func (c *repairFindings) get(k *kb.KB, scope string) ([]lint.Finding, error) {
	if c != nil && c.done && c.scope == scope && !c.fresh {
		return c.findings, nil
	}
	f, err := repairLintRun(k, scope, false)
	if err != nil {
		return nil, err
	}
	if c != nil && c.keep != nil {
		kept := make([]lint.Finding, 0, len(f))
		for _, x := range f {
			if c.keep(x) {
				kept = append(kept, x)
			}
		}
		f = kept
	}
	if c != nil {
		c.done, c.scope, c.findings = true, scope, f
	}
	return f, nil
}

// planRepair runs lint on scope and returns the concepts whose findings of
// check carry a fix, sorted by path, with the hash of each at listing time.
// It reads, never writes.
func planRepair(k *kb.KB, check, scope string, fc *repairFindings) ([]repairTarget, []repairItem, error) {
	findings, err := fc.get(k, scope)
	if err != nil {
		return nil, nil, err
	}
	byPath := map[string]*repairTarget{}
	var items []repairItem
	held := 0
	for _, f := range findings {
		if f.Check != check || f.Fix == nil || f.Artifact {
			continue
		}
		if fc != nil && fc.holdRole && roleHeldFix(k, f) {
			held++
			continue
		}
		// A fix that edits other concepts than the finding's own (D366) is
		// planned against those: each is a target with the fix attached.
		edited := []string{f.Path}
		if len(f.Fix.Targets) > 0 {
			edited = edited[:0]
			for _, id := range f.Fix.Targets {
				edited = append(edited, okf.IDToPath(okf.ConceptID(id)))
			}
		}
		for _, path := range edited {
			concept := uiFindingConcept(path)
			if concept == "" {
				continue
			}
			t := byPath[path]
			if t == nil {
				cd, err := k.ReadConcept(okf.ConceptID(concept))
				if err != nil {
					continue // vanished since the walk: nothing to repair
				}
				t = &repairTarget{ID: okf.ConceptID(concept), Path: path, Hash: cd.ContentHash}
				byPath[path] = t
			}
			t.Fixes = append(t.Fixes, f.Fix)
			items = append(items, repairItem{Path: path, Fix: f.Fix})
		}
	}
	if fc != nil && check == "value_case_variant" {
		fc.held = held
	}
	targets := make([]repairTarget, 0, len(byPath))
	for _, t := range byPath {
		targets = append(targets, *t)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Path < targets[j].Path })
	sort.SliceStable(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return targets, items, nil
}

// applyRepair writes each target through k.RepairConcept (D356: a page may stay
// as invalid as it was, never worse) with the hash read at planning time as
// if_match: a concept that changed since is skipped, never overwritten. A move
// (nonslug_file_name) goes through concept_move's code path instead. It returns the targets written and the skipped ones. The caller
// holds the KB lock (gitWrap).
//
// mutualGuard (reciprocal_link_item, D309) keeps at most one side of a mutual
// pair: an item A→B is not dropped when this run already dropped B→A, or the
// edge would leave the graph. The lint suppresses such pairs already; this is
// defence-in-depth against a regression there.
func applyRepair(k *kb.KB, targets []repairTarget, mutualGuard bool) (applied []repairTarget, skipped []repairSkip) {
	removed := map[[2]okf.ConceptID]bool{} // (source, target) items dropped in this run
	for _, t := range targets {
		var dropped []okf.ConceptID
		if mutualGuard {
			var fixes []*lint.Fix
			for _, fx := range t.Fixes {
				target := linkItemTarget(t.Path, fx)
				if target != "" && removed[[2]okf.ConceptID{target, t.ID}] {
					skipped = append(skipped, repairSkip{t.Path, fmt.Sprintf("%s: mutual pair: other side already removed", fx.Field)})
					continue
				}
				if target != "" {
					dropped = append(dropped, target)
				}
				fixes = append(fixes, fx)
			}
			if len(fixes) == 0 {
				continue
			}
			t.Fixes = fixes
		}
		cd, err := k.ReadConcept(t.ID)
		if err != nil {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
			continue
		}
		if len(t.Fixes) > 0 && t.Fixes[0].Kind == lint.FixMove {
			if reason := applyMoveRepair(k, t, cd.ContentHash); reason != "" {
				skipped = append(skipped, repairSkip{t.Path, reason})
				continue
			}
			applied = append(applied, t)
			continue
		}
		fm, _, err := parseForRepair(cd.FrontmatterRaw, hasFixKind(t.Fixes, lint.FixQuoteValue))
		if err != nil {
			skipped = append(skipped, repairSkip{t.Path, "unreadable frontmatter: " + err.Error()})
			continue
		}
		body := cd.Body
		changed, partial, reason := applyFixes(k, t.ID, fm, &body, t.Fixes)
		if reason == "" && changed == 0 && len(partial) > 0 {
			reason = strings.Join(partial, "; ")
			partial = nil
		}
		if reason != "" {
			skipped = append(skipped, repairSkip{t.Path, reason})
			continue
		}
		// A fix that needs a person does not hold back the others on the
		// same concept: they are written, and it is reported on its own.
		for _, p := range partial {
			skipped = append(skipped, repairSkip{t.Path, p})
		}
		if _, err := k.RepairConcept(t.ID, fm, body, t.Hash); err != nil {
			reason := err.Error()
			if errors.Is(err, okf.ErrStaleWrite) {
				reason = "stale_write: the concept changed since it was listed"
			}
			skipped = append(skipped, repairSkip{t.Path, reason})
			continue
		}
		for _, target := range dropped {
			removed[[2]okf.ConceptID{t.ID, target}] = true
		}
		applied = append(applied, t)
	}
	return applied, skipped
}

// parseForRepair parses a raw frontmatter block for a repair. A block that does
// not parse is repaired in memory when quote is set and the answer is unique
// (lint.QuoteBrokenValue, unparseable_frontmatter): quoted reports it. A page
// without frontmatter has an empty raw block, which parses to an empty
// Frontmatter: add_frontmatter fills it.
func parseForRepair(raw string, quote bool) (fm *okf.Frontmatter, quoted bool, err error) {
	fm, err = okf.ParseFrontmatter(raw)
	if err == nil || !quote {
		return fm, false, err
	}
	fixed, _, ok := lint.QuoteBrokenValue(raw)
	if !ok {
		return nil, false, err
	}
	fm, err = okf.ParseFrontmatter(fixed)
	return fm, err == nil, err
}

func hasFixKind(fixes []*lint.Fix, kind string) bool {
	for _, fx := range fixes {
		if fx.Kind == kind {
			return true
		}
	}
	return false
}

// applyMoveRepair renames a concept to its slug through the concept_move code
// path, so inbound links are rewritten (nonslug_file_name, D356). hash is the
// content hash read now; the plan's own hash must still match. It returns the
// reason the move was not made, or "".
func applyMoveRepair(k *kb.KB, t repairTarget, hash string) string {
	if t.Hash != "" && t.Hash != hash {
		return "stale_write: the concept changed since it was listed"
	}
	fx := t.Fixes[0]
	_, errRes := applyConceptMoves(k, []conceptMoveEntry{{SourceID: fx.Field, TargetID: fx.To}}, true,
		moveOptions{LogTitle: "kb_repair: nonslug_file_name"})
	if errRes != nil {
		if len(errRes.Content) > 0 {
			return errRes.Content[0].Text
		}
		return "move failed"
	}
	return ""
}

// linkItemTarget is the concept a drop_link_item fix unlinks, or "" for any
// other fix. The item is resolved against the ID-derived path: a relative
// markdown link in an expanded concept may not resolve, and the guard then
// simply does not apply to it — the lint check is the primary protection.
func linkItemTarget(path string, fx *lint.Fix) okf.ConceptID {
	if fx.Kind != lint.FixDropLinkItem {
		return ""
	}
	if ids := kb.ExtractLinks(fx.Field, path); len(ids) == 1 {
		return ids[0]
	}
	return ""
}

// applyFixes applies fixes to fm and body in place. It returns how many
// fixes it applied, the fixes it left for a person (partial: the others still
// apply), and a non-empty fatal reason when the concept must not be written.
func applyFixes(k *kb.KB, id okf.ConceptID, fm *okf.Frontmatter, body *string, fixes []*lint.Fix) (changed int, partial []string, fatal string) {
	handled, renamed, partial := applyRenameGroups(fm, fixes)
	changed += renamed
	changed += applyPrefixReplacements(body, fixes, handled)
	for _, fx := range fixes {
		if handled[fx] {
			continue
		}
		changed++
		switch fx.Kind {
		case lint.FixRenameField, lint.FixReplacePrefix:
			// Never reached: applyRenameGroups decides every rename,
			// applyPrefixReplacements every prefix rewrite.
			changed--
		case lint.FixDropField:
			fm.Delete(fx.Field)
		case lint.FixRebaseLink:
			// Replace the old href with the new one in the body.
			*body = rebaseHrefInBody(*body, fx.Field, fx.To)
		case lint.FixRewriteWikiLink:
			*body = rewriteWikiLinkInBody(*body, fx.Field, fx.To)
		case lint.FixLinkTextRef:
			// Applied only by an explicit kb_repair (never AutoRepairSafe). A target
			// page that vanished since listing is no failure: the new link is then
			// reported by broken_cross_kb_link afterwards.
			if next := kb.RewriteTextRef(*body, fx.Field, fx.To); next != *body {
				*body = next
			} else {
				changed--
			}
		case lint.FixSetValue:
			fm.Set(fx.Field, fx.To)
		case lint.FixListValue:
			raw, ok := fm.Get(fx.Field)
			items, isList := raw.([]string)
			if !ok || !isList {
				changed-- // a scalar or absent field: nothing to rewrite
				continue
			}
			next, hit := rewriteListItem(items, fx.From, fx.To)
			if !hit {
				changed-- // the item is gone already: idempotent
				continue
			}
			if len(next) == 0 {
				fm.Delete(fx.Field)
			} else {
				fm.Set(fx.Field, next)
			}
		case lint.FixQuoteValue:
			// Done when the block was parsed (parseForRepair): the fix only
			// makes the page be written.
		case lint.FixAddFrontmatter:
			if fm.Type() != "" {
				changed-- // already has a type: idempotent
				continue
			}
			fm.Set("type", fx.To)
			if _, has := fm.Get("title"); !has {
				fm.Set("title", lint.DeriveTitle(*body, id))
			}
		case lint.FixSplitValue:
			raw, ok := fm.Get(fx.Field)
			v, isStr := raw.(string)
			if !ok || !isStr {
				continue
			}
			_, rest, prose := lint.SplitProse(v)
			if !prose {
				continue // already split: idempotent
			}
			fm.Set(fx.Field, fx.To)
			*body = insertAfterH1(*body, "> "+fx.Field+": "+rest)
		case lint.FixListifyField:
			raw, ok := fm.Get(fx.Field)
			v, isStr := raw.(string)
			if !ok || !isStr {
				changed-- // already a list: idempotent
				continue
			}
			items := lint.ListItems(fx.Field, v)
			if len(items) == 0 {
				partial = append(partial, fx.Field+": no items to extract from the string")
				changed--
				continue
			}
			fm.Set(fx.Field, items)
		case lint.FixSyncH1:
			nb, ok := replaceFirstH1(*body, fx.To)
			if !ok {
				changed-- // no heading, or already equal: idempotent
				continue
			}
			*body = nb
		case lint.FixUnescapeNewlines:
			nb, ok := lint.UnescapeNewlines(*body)
			if !ok {
				changed-- // already unescaped: idempotent
				continue
			}
			*body = nb
		case lint.FixUnlinkRepeat:
			nb, ok := lint.UnlinkRepeats(*body, fx.Field)
			if !ok {
				changed-- // already unlinked: idempotent
				continue
			}
			*body = nb
		case lint.FixRenameHeading:
			nb, ok := lint.RenameHeading(*body, fx.Field, fx.To)
			if !ok {
				changed-- // already renamed: idempotent
				continue
			}
			*body = nb
		case lint.FixReorderSections:
			// Idempotent and tolerant: a page whose headings are no longer the
			// ones the finding listed (an earlier fix of this pass renamed one)
			// is left for the next pass, which recomputes the order.
			nb, ok := lint.ReorderSections(*body, strings.Split(fx.To, "\n"))
			if !ok {
				changed--
				continue
			}
			*body = nb
		case lint.FixRetargetLinks:
			// Every link to the retired concept, markdown or wiki-link, now
			// names its successor: label, anchor and alias stay (D366). The
			// base is the file that holds the body, which for an expanded
			// concept is its index.md.
			base, _ := k.ConceptRelPath(id)
			nb, n := kb.RewriteLinks(*body, base, map[string]string{fx.Field: fx.To}, k.AssetExists)
			if n == 0 {
				changed-- // already retargeted: idempotent
				continue
			}
			*body = nb
		case lint.FixDropLinkItem:
			*body = lint.DropLinkItem(*body, fx.Field, lint.TemplateRequiresHeading(k, id, fm))
		case lint.FixRewriteLinkItem:
			*body = lint.ReplaceLinkItem(*body, fx.Field, fx.To, lint.TemplateRequiresHeading(k, id, fm))
		default:
			return 0, nil, "unknown fix kind " + fx.Kind
		}
	}
	return changed, partial, ""
}

// applyPrefixReplacements applies every replace_prefix fix of one concept in
// a single pass, longest prefix first (D316): applied one after the other,
// "wiki/" could rewrite the text "wiki/ops/" was declared for, or rewrite what
// an earlier replacement produced. It marks the fixes it applied in handled
// and returns how many.
func applyPrefixReplacements(body *string, fixes []*lint.Fix, handled map[*lint.Fix]bool) int {
	var prefixes []*lint.Fix
	for _, fx := range fixes {
		if fx.Kind == lint.FixReplacePrefix && fx.Field != "" {
			prefixes = append(prefixes, fx)
			handled[fx] = true
		}
	}
	if len(prefixes) == 0 {
		return 0
	}
	sort.SliceStable(prefixes, func(i, j int) bool { return len(prefixes[i].Field) > len(prefixes[j].Field) })
	from := make([]string, len(prefixes))
	to := make([]string, len(prefixes))
	for i, fx := range prefixes {
		from[i], to[i] = fx.Field, fx.To
	}
	// One pass over the code-masked body, longest prefix first, path
	// occurrences only (#1503): the matcher is the one legacy_path detects with.
	*body = lint.RewritePathPrefixes(*body, from, to)
	return len(prefixes)
}

// artifactRepairTarget is one artifact file with every fix it needs and the
// sha256 read when the plan was made.
type artifactRepairTarget struct {
	Path  string
	Hash  string
	Fixes []*lint.Fix
}

// planArtifactRepair is planRepair for an artifact check. Artifact findings
// exist only in a whole-KB lint, so a scoped plan is empty.
func planArtifactRepair(k *kb.KB, check, scope string, fc *repairFindings) ([]artifactRepairTarget, []repairItem, error) {
	findings, err := fc.get(k, scope)
	if err != nil {
		return nil, nil, err
	}
	byPath := map[string]*artifactRepairTarget{}
	var items []repairItem
	for _, f := range findings {
		if f.Check != check || f.Fix == nil || !f.Artifact {
			continue
		}
		t := byPath[f.Path]
		if t == nil && f.Fix.Kind == lint.FixUntrack {
			// A tracked junk file is untracked, not rewritten: no content hash
			// to guard, and the file may already be gone from the working tree.
			// The path still goes through the checks every artifact fix has.
			if _, rerr := k.ResolveRootPath(f.Path); rerr != nil {
				continue
			}
			if rerr := rejectArtifactSymlinks(k.Root, f.Path); rerr != nil {
				continue
			}
			t = &artifactRepairTarget{Path: f.Path}
			byPath[f.Path] = t
		}
		if t == nil {
			abs, rerr := k.ResolveRootPath(f.Path)
			if rerr != nil {
				continue
			}
			data, rerr := os.ReadFile(abs)
			if rerr != nil {
				continue // vanished since the lint: nothing to repair
			}
			t = &artifactRepairTarget{Path: f.Path, Hash: sha256Hex(data)}
			byPath[f.Path] = t
		}
		t.Fixes = append(t.Fixes, f.Fix)
		items = append(items, repairItem{Path: f.Path, Fix: f.Fix})
	}
	targets := make([]artifactRepairTarget, 0, len(byPath))
	for _, t := range byPath {
		targets = append(targets, *t)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Path < targets[j].Path })
	sort.SliceStable(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return targets, items, nil
}

// fieldReCompiles counts compileFieldRe calls (tests only).
var fieldReCompiles atomic.Int64

// compileFieldRe matches a tool name as a whole word.
func compileFieldRe(field string) *regexp.Regexp {
	fieldReCompiles.Add(1)
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(field) + `\b`)
}

// applyArtifactRepair rewrites each artifact file with its fixes, under the
// same rules as artifact_write: no symlink on the path, the content hash read
// at planning time as if_match, the per-kind validation, the file mode kept.
// The caller holds the KB lock (gitWrap).
func applyArtifactRepair(k *kb.KB, targets []artifactRepairTarget) (applied []artifactRepairTarget, skipped []repairSkip) {
	var untrack []artifactRepairTarget
	fieldRes := map[string]*regexp.Regexp{} // one compile per field per call, not per fix per file
	for _, t := range targets {
		if hasFixKind(t.Fixes, lint.FixUntrack) {
			untrack = append(untrack, t)
			continue
		}
		info, err := classifyArtifactPath(t.Path)
		if err != nil {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
			continue
		}
		if err := rejectArtifactSymlinks(k.Root, t.Path); err != nil {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
			continue
		}
		abs, err := k.ResolveRootPath(t.Path)
		if err != nil {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
			continue
		}
		if sha256Hex(data) != t.Hash {
			skipped = append(skipped, repairSkip{t.Path, "stale_write: the file changed since it was listed"})
			continue
		}
		text := string(data)
		for _, fx := range t.Fixes {
			if fx.Kind != lint.FixStripToolPrefix || fx.Field == "" {
				continue
			}
			re := fieldRes[fx.Field]
			if re == nil {
				re = compileFieldRe(fx.Field)
				fieldRes[fx.Field] = re
			}
			text = re.ReplaceAllLiteralString(text, fx.To)
		}
		if text == string(data) {
			skipped = append(skipped, repairSkip{t.Path, "nothing to rewrite"})
			continue
		}
		if err := validateArtifactContent(info, t.Path, []byte(text)); err != nil {
			skipped = append(skipped, repairSkip{t.Path, "the rewritten file would not validate: " + err.Error()})
			continue
		}
		st, err := os.Stat(abs)
		if err != nil {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
			continue
		}
		if err := os.WriteFile(abs, []byte(text), st.Mode().Perm()); err != nil {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
			continue
		}
		applied = append(applied, t)
	}
	a, sk := applyUntrack(k, untrack)
	return append(applied, a...), append(skipped, sk...)
}

// applyUntrack removes the tracked junk files (junk_file, #1377) from the index
// with git rm --cached, one call, the working-tree files left alone. The path
// must still match kb.IsJunkPath and be tracked now: a finding that went stale
// (the file was deleted and committed, or was never tracked) is skipped. The
// commit that records the removal is the caller's (gitWrap); the file stays
// out of it because Init and Open exclude kb.JunkPatterns locally.
func applyUntrack(k *kb.KB, targets []artifactRepairTarget) (applied []artifactRepairTarget, skipped []repairSkip) {
	if len(targets) == 0 {
		return nil, nil
	}
	paths := make([]string, 0, len(targets))
	for _, t := range targets {
		paths = append(paths, t.Path)
	}
	tracked, err := gitx.TrackedPaths(k.Root, paths...)
	if err != nil {
		for _, t := range targets {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
		}
		return nil, skipped
	}
	var todo []artifactRepairTarget
	var rm []string
	for _, t := range targets {
		switch {
		case rejectArtifactSymlinks(k.Root, t.Path) != nil:
			skipped = append(skipped, repairSkip{t.Path, "path not allowed: symlink"})
		case !kb.IsJunkPath(t.Path):
			skipped = append(skipped, repairSkip{t.Path, "not a junk path"})
		case !tracked[t.Path]:
			skipped = append(skipped, repairSkip{t.Path, "not tracked by git"})
		default:
			todo = append(todo, t)
			rm = append(rm, t.Path)
		}
	}
	if len(rm) == 0 {
		return nil, skipped
	}
	if err := gitx.Untrack(k.Root, rm...); err != nil {
		for _, t := range todo {
			skipped = append(skipped, repairSkip{t.Path, err.Error()})
		}
		return nil, skipped
	}
	return todo, skipped
}

// mapRepairTarget is one data/ folder with the title its descriptor gets.
type mapRepairTarget struct {
	Folder, Title string
	// Entry, when set, makes the target a curated index (Folder is its map):
	// the entry of that concept is dropped (index_lists_retired, D366).
	Entry string
	// Realign, when set, makes the target the map's descriptor (Folder is the
	// map): it is rewritten to the current contract shape (contract_legacy_key,
	// D907).
	Realign bool
	// Artifact and DropKey, when set, make the target a KB-root artifact
	// whose frontmatter loses that key (lint_accept in instructions.md, D907).
	Artifact, DropKey string
	// MoveFrom and MoveTo, when set, make the target a skill directory that
	// moves to its post-D958 name (legacy_skill_name).
	MoveFrom, MoveTo string
	// IndexFolder, when set, makes the target a folder ("map/dir") that gets a
	// stub index.md (expanded_missing_index).
	IndexFolder string
	// Finish, when set, makes the target a concept whose expansion is completed
	// over the server's stub index.md (expanded_ambiguous).
	Finish string
}

// key is what the target's finding path is, for the limit filter.
func (t mapRepairTarget) key() string {
	switch {
	case t.Finish != "":
		return t.Finish + ".md"
	case t.IndexFolder != "":
		return t.IndexFolder + "/index.md"
	case t.MoveFrom != "":
		return t.MoveFrom
	case t.Artifact != "":
		return t.Artifact
	case t.Realign:
		return t.Folder + "/_map.md"
	case t.Entry != "":
		return t.Folder + "/index.md"
	}
	return t.Folder
}

// planMapRepair is planRepair for a check whose findings name a data/ folder
// (unmapped_folder, D357), a map's index or descriptor, or a removed key of
// instructions.md. It reads, never writes.
func planMapRepair(k *kb.KB, check, scope string, fc *repairFindings) ([]mapRepairTarget, []repairItem, error) {
	findings, err := fc.get(k, scope)
	if err != nil {
		return nil, nil, err
	}
	var targets []mapRepairTarget
	var items []repairItem
	for _, f := range findings {
		if f.Check != check || f.Fix == nil {
			continue
		}
		switch f.Fix.Kind {
		case lint.FixScaffoldMap:
			targets = append(targets, mapRepairTarget{Folder: f.Fix.Field, Title: f.Fix.To})
		case lint.FixDropIndexEntry:
			mapName, _, _ := strings.Cut(f.Path, "/")
			targets = append(targets, mapRepairTarget{Folder: mapName, Entry: f.Fix.Field})
		case lint.FixRewriteContract:
			if mapName, ok := strings.CutSuffix(f.Path, "/_map.md"); ok {
				targets = append(targets, mapRepairTarget{Folder: mapName, Realign: true})
			} else {
				targets = append(targets, mapRepairTarget{Artifact: f.Path, DropKey: f.Fix.Field})
			}
		case lint.FixMoveSkill:
			targets = append(targets, mapRepairTarget{MoveFrom: f.Fix.Field, MoveTo: f.Fix.To})
		case lint.FixWriteIndexStub:
			targets = append(targets, mapRepairTarget{IndexFolder: f.Fix.Field})
		case lint.FixFinishExpansion:
			targets = append(targets, mapRepairTarget{Finish: f.Fix.Field})
		default:
			continue
		}
		items = append(items, repairItem{Path: f.Path, Fix: f.Fix})
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].key() != targets[j].key() {
			return targets[i].key() < targets[j].key()
		}
		return targets[i].Entry < targets[j].Entry
	})
	sort.SliceStable(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return targets, items, nil
}

// applyMapRepair writes the descriptor of each folder through the code map_create
// uses (kb.ScaffoldMap), drops a curated index entry, realigns a descriptor
// (kb.RealignContract) or drops a removed key from an artifact. A folder that
// gained a descriptor since the plan, or vanished, is skipped, and so is a
// target the plan no longer applies to. The caller holds the KB lock (gitWrap).
func applyMapRepair(k *kb.KB, targets []mapRepairTarget) (applied []mapRepairTarget, skipped []repairSkip) {
	for _, t := range targets {
		if t.Finish != "" {
			if err := k.FinishExpansion(okf.ConceptID(t.Finish)); err != nil {
				skipped = append(skipped, repairSkip{t.key(), relPathErr(err, k.Root)})
				continue
			}
			applied = append(applied, t)
			continue
		}
		if t.IndexFolder != "" {
			if err := k.ScaffoldExpandedIndex(t.IndexFolder); err != nil {
				skipped = append(skipped, repairSkip{t.key(), err.Error()})
				continue
			}
			applied = append(applied, t)
			continue
		}
		if t.MoveFrom != "" {
			if err := moveLegacySkill(k, t.MoveFrom, t.MoveTo); err != nil {
				skipped = append(skipped, repairSkip{t.key(), err.Error()})
				continue
			}
			applied = append(applied, t)
			continue
		}
		if t.Artifact != "" {
			if err := dropArtifactFrontmatterKey(k, t.Artifact, t.DropKey); err != nil {
				skipped = append(skipped, repairSkip{t.key(), err.Error()})
				continue
			}
			applied = append(applied, t)
			continue
		}
		if t.Realign {
			changed, err := k.RealignContract(t.Folder)
			switch {
			case err != nil:
				skipped = append(skipped, repairSkip{t.key(), err.Error()})
			case !changed:
				skipped = append(skipped, repairSkip{t.key(), "the descriptor carries no removed key any more"})
			default:
				applied = append(applied, t)
			}
			continue
		}
		if t.Entry != "" {
			removed, _, err := removeCuratedEntry(k, t.Folder, okf.ConceptID(t.Entry))
			switch {
			case err != nil:
				skipped = append(skipped, repairSkip{t.key(), err.Error()})
			case !removed:
				skipped = append(skipped, repairSkip{t.key(), "no line lists only " + t.Entry + " any more"})
			default:
				applied = append(applied, t)
			}
			continue
		}
		if err := k.ScaffoldMap(t.Folder, t.Title); err != nil {
			skipped = append(skipped, repairSkip{t.Folder, err.Error()})
			continue
		}
		applied = append(applied, t)
	}
	return applied, skipped
}

// dropArtifactFrontmatterKey removes one frontmatter key of a KB-root artifact
// under the rules artifact_write and the artifact repair follow: no symlink on the path, the rewritten file must
// validate, the file mode is kept. Every other key, its comments and the body
// are left as they are.
func dropArtifactFrontmatterKey(k *kb.KB, rel, key string) error {
	info, err := classifyArtifactPath(rel)
	if err != nil {
		return err
	}
	if err := rejectArtifactSymlinks(k.Root, rel); err != nil {
		return err
	}
	abs, err := k.ResolveRootPath(rel)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	fmRaw, body, ok := okf.SplitFrontmatter(string(data))
	if !ok {
		return fmt.Errorf("%s has no frontmatter any more", rel)
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	if _, has := fm.Get(key); !has {
		return fmt.Errorf("%s carries no %s any more", rel, key)
	}
	fm.Delete(key)
	text := "---\n" + fm.Serialize() + "\n---\n" + body
	if err := validateArtifactContent(info, rel, []byte(text)); err != nil {
		return fmt.Errorf("the rewritten file would not validate: %w", err)
	}
	st, err := os.Lstat(abs)
	if err != nil {
		return err
	}
	return os.WriteFile(abs, []byte(text), st.Mode().Perm())
}

// moveLegacySkill moves the skill directory from to to (both skills/<name>) and
// sets the SKILL.md name to the new directory name; the body and every other
// key stay as written. It leaves both copies when to exists: two skills that
// diverged are a person's merge, not a mechanical move. Nothing is touched when
// a check fails, and a second run finds no from directory.
func moveLegacySkill(k *kb.KB, from, to string) error {
	// The folder moves whole and the commit that follows records it at its new
	// path: no hidden segment in either name (as for any artifact path), and
	// no hidden entry inside, a nested .git above all.
	for _, rel := range []string{from, to} {
		if seg, hidden := hiddenPathSegment(rel); hidden {
			return fmt.Errorf("path not allowed: %q has the hidden segment %q", rel, seg)
		}
	}
	// from/SKILL.md too: the KB comes from a remote, and a SKILL.md that is a
	// link would make the WriteFile below truncate its target outside the KB.
	for _, rel := range []string{from + "/SKILL.md", to} {
		if err := rejectArtifactSymlinks(k.Root, rel); err != nil {
			return err
		}
	}
	absFrom, err := k.ResolveRootPath(from + "/SKILL.md")
	if err != nil {
		return err
	}
	data, err := os.ReadFile(absFrom)
	if err != nil {
		return fmt.Errorf("%s has no SKILL.md any more", from)
	}
	absTo, err := k.ResolveRootPath(to)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(absTo); err == nil {
		return fmt.Errorf("conflict: %s already exists; both copies are left as they are, merge them by hand", to)
	}
	hidden, err := hiddenEntryUnder(filepath.Dir(absFrom))
	if err != nil {
		return err
	}
	if hidden != "" {
		return fmt.Errorf("%s holds %s: a skill has no hidden file or folder (a name starting with a dot); remove it, then the move can run", from, hidden)
	}
	fmRaw, body, ok := okf.SplitFrontmatter(string(data))
	if !ok {
		return fmt.Errorf("%s/SKILL.md has no frontmatter", from)
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return fmt.Errorf("%s/SKILL.md: %w", from, err)
	}
	// Every path the folder would have at its new name, as for any writer.
	var renamed []string
	if err := filepath.WalkDir(filepath.Dir(absFrom), func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return werr
		}
		r, rerr := filepath.Rel(filepath.Dir(absFrom), p)
		if rerr != nil {
			return rerr
		}
		renamed = append(renamed, to+"/"+filepath.ToSlash(r))
		return nil
	}); err != nil {
		return err
	}
	for _, r := range renamed {
		if why := existingArtifactPathRefusal(k, r); why != "" {
			return fmt.Errorf("path not allowed: %s: %s", r, why)
		}
	}
	newName := filepath.Base(to)
	fm.Set("name", newName)
	text := "---\n" + fm.Serialize() + "\n---\n" + body
	info, err := classifyArtifactPathFor(to+"/SKILL.md", true)
	if err != nil {
		return err
	}
	if err := validateArtifactContent(info, to+"/SKILL.md", []byte(text)); err != nil {
		return fmt.Errorf("the moved skill would not validate: %w", err)
	}
	st, err := os.Lstat(absFrom)
	if err != nil {
		return err
	}
	absFromDir := filepath.Dir(absFrom)
	// The files at their new path, as for a concept move: an ignore rule that
	// matches one would commit only its removal.
	targets, err := moveTargets(k, kb.ConceptLocation{Expanded: true, Dir: absFromDir}, kb.ConceptLocation{Dir: absTo})
	if err != nil {
		return err
	}
	if err := k.CheckCommittable(targets...); err != nil {
		return err
	}
	if err := os.Rename(absFromDir, absTo); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(absTo, "SKILL.md"), []byte(text), st.Mode().Perm()); err != nil {
		_ = os.Rename(absTo, absFromDir)
		return err
	}
	return nil
}

// applyRenameGroups applies the rename_field fixes grouped by their target:
// several synonyms of one standard field (date and updated both meaning
// timestamp) are one decision, not a rename followed by a collision with
// itself. When every present value agrees, one is renamed and the rest
// dropped; when they differ, the group is left for a person and named in
// full. handled marks every rename fix it decided.
func applyRenameGroups(fm *okf.Frontmatter, fixes []*lint.Fix) (handled map[*lint.Fix]bool, changed int, partial []string) {
	handled = map[*lint.Fix]bool{}
	var order []string
	groups := map[string][]*lint.Fix{}
	for _, fx := range fixes {
		if fx.Kind != lint.FixRenameField {
			continue
		}
		handled[fx] = true
		if _, ok := fm.Get(fx.Field); !ok {
			continue // already gone: idempotent
		}
		if _, seen := groups[fx.To]; !seen {
			order = append(order, fx.To)
		}
		groups[fx.To] = append(groups[fx.To], fx)
	}
	for _, to := range order {
		group := groups[to]
		var names []string
		var values []string
		for _, fx := range group {
			v, _ := fm.Get(fx.Field)
			names = append(names, fmt.Sprintf("%q", fx.Field))
			values = append(values, fmt.Sprint(v))
		}
		existing, hasTo := fm.Get(to)
		if hasTo {
			values = append(values, fmt.Sprint(existing))
		}
		agree := true
		for _, v := range values[1:] {
			agree = agree && v == values[0]
		}
		if !agree {
			if hasTo {
				partial = append(partial, fmt.Sprintf("%s and the existing %q hold different values: merge them into %q by hand", strings.Join(names, ", "), to, to))
			} else {
				partial = append(partial, fmt.Sprintf("%s all mean %q and hold different values: keep one as %q by hand", strings.Join(names, ", "), to, to))
			}
			continue
		}
		for i, fx := range group {
			if i == 0 && !hasTo {
				fm.Rename(fx.Field, to)
			} else {
				fm.Delete(fx.Field)
			}
			changed++
		}
	}
	return handled, changed, partial
}

// insertAfterH1 inserts line as its own paragraph after the body's first H1,
// or at the top when there is none (D296 split_value: the prose that leaves a
// vocabulary field is kept in the body, never dropped).
func insertAfterH1(body, line string) string {
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "# ") {
			rest := append([]string{l, "", line}, lines[i+1:]...)
			return strings.Join(append(lines[:i:i], rest...), "\n")
		}
	}
	return line + "\n\n" + body
}

// replaceFirstH1 overwrites the body's first level-1 heading with `# title`
// (sync_h1, D315). The title is plain text: any formatting the old heading
// carried (bold, a link, a code span) goes with it. A "# " line inside a
// code fence is never touched. ok is false when there is no heading or it
// already reads title, and when the heading line holds a literal \n outside
// code spans: a body encoded twice below the escaped_newlines signature (one
// escape) is a heading with its paragraph glued on, and the overwrite would
// lose the paragraph. The finding stays reported, nothing is rewritten.
func replaceFirstH1(body, title string) (string, bool) {
	lines := strings.Split(body, "\n")
	inFence := false
	for i, l := range lines {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || !strings.HasPrefix(l, "# ") {
			continue
		}
		cr := ""
		if strings.HasSuffix(l, "\r") {
			cr = "\r"
		}
		if strings.TrimSpace(l) == "# "+title {
			return body, false
		}
		if lint.HasEscapedBreak(l) {
			return body, false
		}
		lines[i] = "# " + title + cr
		return strings.Join(lines, "\n"), true
	}
	return body, false
}

// rebaseHrefInBody replaces all occurrences of oldHref with newHref inside
// markdown link parentheses — [text](oldHref) → [text](newHref) — leaving
// non-link occurrences untouched. An empty newHref drops the link and keeps
// its label (a link to the concept itself, D310). Idempotent: if the oldHref
// is absent, the body is returned unchanged.
func rebaseHrefInBody(body, oldHref, newHref string) string {
	// The search runs on the code-masked body, offsets preserved, and the
	// edits are written from the original: a link shown as an example in a
	// fence or a code span is not a link (#1503), and an image is not a link
	// to rebase or to unwrap.
	masked := kb.MaskCodeSpans(body)
	needle := "](" + oldHref
	var sb strings.Builder
	pos := 0 // body[:pos] is already written
	search := 0
	for {
		rel := strings.Index(masked[search:], needle)
		if rel == -1 {
			break
		}
		idx := search + rel
		hrefEnd := idx + len(needle)
		search = hrefEnd
		// The character after the href must be ")" or "#" (fragment).
		if hrefEnd < len(masked) && masked[hrefEnd] != ')' && masked[hrefEnd] != '#' {
			continue
		}
		open := strings.LastIndex(masked[pos:idx], "[")
		if open >= 0 {
			open += pos
		}
		if open > 0 && masked[open-1] == '!' {
			continue // an image
		}
		if newHref == "" {
			end := strings.Index(masked[hrefEnd:], ")")
			if open < 0 || end < 0 || strings.Contains(masked[open:idx], "]") {
				continue
			}
			sb.WriteString(body[pos:open])
			sb.WriteString(body[open+1 : idx])
			pos = hrefEnd + end + 1
			search = pos
			continue
		}
		sb.WriteString(body[pos:idx])
		sb.WriteString("](")
		sb.WriteString(newHref)
		pos = hrefEnd
	}
	sb.WriteString(body[pos:])
	return sb.String()
}

// rewriteWikiLinkInBody replaces the ID of every wiki-link [[old]], [[old#a]],
// [[old|t]] with newID, keeping the anchor and the alias. Code spans are left
// alone, as the link extraction does (D150). Idempotent.
func rewriteWikiLinkInBody(body, oldID, newID string) string {
	masked := kb.MaskCodeSpans(body)
	var sb strings.Builder
	last := 0
	for _, m := range wikiLinkRewriteRe.FindAllStringSubmatchIndex(masked, -1) {
		if masked[m[2]:m[3]] != oldID {
			continue
		}
		sb.WriteString(body[last:m[2]])
		sb.WriteString(newID)
		last = m[3]
	}
	sb.WriteString(body[last:])
	return sb.String()
}

var wikiLinkRewriteRe = regexp.MustCompile(`\[\[([^\[\]|#]+)(#[^\[\]|]*)?(\|[^\[\]]*)?\]\]`)

// renameInContracts rewrites the _map.md of every map in which a renamed field
// is named by required_fields or field_values, so the contract keeps pointing
// at the key the concepts now carry (D289). Only the renamed names change; it
// returns the maps rewritten.
func renameInContracts(k *kb.KB, applied []repairTarget) ([]string, error) {
	renames := map[string]map[string]string{} // map → old → new
	for _, t := range applied {
		mapName, _, ok := strings.Cut(string(t.ID), "/")
		if !ok {
			continue
		}
		for _, fx := range t.Fixes {
			if fx.Kind != lint.FixRenameField {
				continue
			}
			if renames[mapName] == nil {
				renames[mapName] = map[string]string{}
			}
			renames[mapName][fx.Field] = fx.To
		}
	}
	names := make([]string, 0, len(renames))
	for n := range renames {
		names = append(names, n)
	}
	sort.Strings(names)
	var rewritten []string
	for _, name := range names {
		c, err := k.ReadMapContract(name)
		if err != nil {
			continue // no readable descriptor: nothing to keep in step
		}
		upd, changed := contractRenameUpdate(c, renames[name])
		if !changed {
			continue
		}
		if _, err := k.UpdateMapContract(name, upd); err != nil {
			return rewritten, fmt.Errorf("map %s: %w", name, err)
		}
		rewritten = append(rewritten, name)
	}
	return rewritten, nil
}

// contractRenameUpdate builds the MapContractUpdate that renames fields in the
// parts of c that name them, leaving the other parts nil (untouched).
func contractRenameUpdate(c kb.MapContract, ren map[string]string) (kb.MapContractUpdate, bool) {
	var upd kb.MapContractUpdate
	changed := false
	renameList := func(in []string) ([]string, bool) {
		out := make([]string, len(in))
		hit := false
		for i, f := range in {
			if to, ok := ren[f]; ok {
				out[i], hit = to, true
			} else {
				out[i] = f
			}
		}
		return out, hit
	}
	renameValues := func(in map[string][]string) (map[string][]string, bool) {
		out := map[string][]string{}
		hit := false
		for f, v := range in {
			if to, ok := ren[f]; ok {
				f, hit = to, true
			}
			out[f] = append(out[f], v...)
		}
		return out, hit
	}
	// The update replaces the whole shape keyed by type ("*" for every type,
	// D907), so a rename in one part writes every part back.
	req := map[string][]string{}
	hitReq := false
	if l, hit := renameList(c.RequiredFields); len(c.RequiredFields) > 0 {
		req[kb.AllTypes], hitReq = l, hit
	}
	for typ, l := range c.RequiredFieldsByType {
		nl, hit := renameList(l)
		req[typ] = nl
		hitReq = hitReq || hit
	}
	if hitReq {
		upd.RequiredFields, changed = req, true
	}
	fv := map[string]map[string][]string{}
	hitFV := false
	if v, hit := renameValues(c.FieldValues); len(c.FieldValues) > 0 {
		fv[kb.AllTypes], hitFV = v, hit
	}
	for typ, m := range c.FieldValuesByType {
		nm, hit := renameValues(m)
		fv[typ] = nm
		hitFV = hitFV || hit
	}
	if hitFV {
		upd.FieldValues, changed = fv, true
	}
	return upd, changed
}

// repairRun is what one check's plan-and-apply produced. The functions that
// build it neither log nor set the commit subject: the caller does, once per
// call, so a single-check call and a multi-check call share the same code and
// differ only in how many entries they write (WP1 of D1317).
type repairRun struct {
	// Result is the per-check response map, in the single-check shape.
	Result map[string]interface{}
	// Found is found_total (in scope, before limit).
	Found int
	// Applied counts what was written; Skipped what was left alone.
	Applied int
	Skipped []repairSkip
	// Removals counts the planned fixes that delete data (Fix.Removes).
	Removals int
	// LogEntry and Subject are what a single-check call writes when Applied > 0.
	LogEntry string
	Subject  string
}

// countRemovals counts the items whose fix deletes data.
func countRemovals(items []repairItem) int {
	n := 0
	for _, it := range items {
		if it.Fix.Removes() {
			n++
		}
	}
	return n
}

// finishRun fills the apply half of a run's Result: applied, skipped, and no
// planned list once something was applied (D318).
func finishRun(run *repairRun, applied int, skipped []repairSkip) {
	run.Applied, run.Skipped = applied, skipped
	run.Result["applied"] = applied
	delete(run.Result, "planned") // applied/skipped say what happened; the plan is a dry run's product (D318)
	if skipped != nil {
		run.Result["skipped"] = skipped
	}
}

// repairMapsCheck is the map-check path of kb_repair: the same response
// shape, counted in folders.
func repairMapsCheck(k *kb.KB, check, scope string, dryRun bool, limit, plannedCap int, fc *repairFindings) (*repairRun, error) {
	targets, items, err := planMapRepair(k, check, scope, fc)
	if err != nil {
		return nil, err
	}
	foundTotal := len(items)
	if limit > 0 && len(targets) > limit {
		targets = targets[:limit]
		keep := map[string]bool{}
		for _, t := range targets {
			keep[t.key()] = true
		}
		kept := items[:0]
		for _, it := range items {
			if keep[it.Path] {
				kept = append(kept, it)
			}
		}
		items = kept
	}
	planned := items
	if len(planned) > plannedCap {
		planned = planned[:plannedCap]
	}
	run := &repairRun{Found: foundTotal, Removals: countRemovals(items), Result: map[string]interface{}{
		"check":         check,
		"dry_run":       dryRun,
		"planned":       planned,
		"planned_total": len(items),
		"found_total":   foundTotal,
		"found_folders": foundTotal,
		"applied":       0,
		"skipped":       []repairSkip{},
	}}
	if !dryRun && len(targets) > 0 {
		applied, skipped := applyMapRepair(k, targets)
		if len(applied) > 0 {
			run.LogEntry = fmt.Sprintf("kb_repair: %s (%d folders)\n\n%d applied, %d skipped", check, len(applied), len(applied), len(skipped))
			run.Subject = fmt.Sprintf("kb_repair: %s (%d folders)", check, len(applied))
		}
		finishRun(run, len(applied), skipped)
	}
	return run, nil
}

// repairArtifactsCheck is the artifact-check path of kb_repair: the same
// response shape, counted in files instead of concepts.
func repairArtifactsCheck(k *kb.KB, check, scope string, dryRun bool, limit, plannedCap int, fc *repairFindings) (*repairRun, error) {
	targets, items, err := planArtifactRepair(k, check, scope, fc)
	if err != nil {
		return nil, err
	}
	foundTotal, foundFiles := len(items), len(targets)
	if limit > 0 && len(targets) > limit {
		targets = targets[:limit]
		keep := map[string]bool{}
		for _, t := range targets {
			keep[t.Path] = true
		}
		kept := items[:0]
		for _, it := range items {
			if keep[it.Path] {
				kept = append(kept, it)
			}
		}
		items = kept
	}
	planned := items
	if len(planned) > plannedCap {
		planned = planned[:plannedCap]
	}
	run := &repairRun{Found: foundTotal, Removals: countRemovals(items), Result: map[string]interface{}{
		"check":         check,
		"dry_run":       dryRun,
		"planned":       planned,
		"planned_total": len(items),
		"found_total":   foundTotal,
		"found_files":   foundFiles,
		"applied":       0,
		"skipped":       []repairSkip{},
	}}
	if !dryRun && len(targets) > 0 {
		applied, skipped := applyArtifactRepair(k, targets)
		if len(applied) > 0 {
			run.LogEntry = fmt.Sprintf("kb_repair: %s (%d files)\n\n%d applied, %d skipped", check, len(applied), len(applied), len(skipped))
			run.Subject = fmt.Sprintf("kb_repair: %s (%d files)", check, len(applied))
		}
		finishRun(run, len(applied), skipped)
	}
	return run, nil
}

// repairAfterPlan and repairContractRewrite are test seams, nil/real in
// production: the first runs between a concept check's plan and its apply (the
// window in which a concept can change under the plan, which if_match turns
// into a skip), the second is the contract rewrite whose failure is the one
// hard error of a check.
var (
	repairAfterPlan       func(check string)
	repairContractRewrite = renameInContracts
)

// repairConceptsCheck is the concept-check path of kb_repair. An error is a
// plan failure or, after concepts were written, a failed contract rewrite
// (the caller words the "uncommitted" part).
func repairConceptsCheck(k *kb.KB, check, scope string, dryRun bool, limit, plannedCap int, fc *repairFindings) (*repairRun, error) {
	targets, items, err := planRepair(k, check, scope, fc)
	if err != nil {
		return nil, err
	}
	if repairAfterPlan != nil {
		repairAfterPlan(check)
	}
	// The whole job, before limit: a dry run with a limit must still
	// say how much work there is, not only the page it shows.
	foundTotal, foundConcepts := len(items), len(targets)
	if limit > 0 && len(targets) > limit {
		targets = targets[:limit]
		keep := map[string]bool{}
		for _, t := range targets {
			keep[t.Path] = true
		}
		kept := items[:0]
		for _, it := range items {
			if keep[it.Path] {
				kept = append(kept, it)
			}
		}
		items = kept
	}
	planned := items
	if len(planned) > plannedCap {
		planned = planned[:plannedCap]
	}
	run := &repairRun{Found: foundTotal, Removals: countRemovals(items), Result: map[string]interface{}{
		"check":         check,
		"dry_run":       dryRun,
		"planned":       planned,
		"planned_total": len(items),
		// found_*: in scope before limit; equal to planned_* without one.
		"found_total":    foundTotal,
		"found_concepts": foundConcepts,
		"applied":        0,
		"skipped":        []repairSkip{},
	}}
	if !dryRun && len(targets) > 0 {
		applied, skipped := applyRepair(k, targets, check == "reciprocal_link_item")
		var rewritten []string
		if len(applied) > 0 {
			var cerr error
			rewritten, cerr = repairContractRewrite(k, applied)
			if cerr != nil {
				return nil, &repairWrittenError{Applied: len(applied), Err: cerr}
			}
			run.LogEntry = fmt.Sprintf("kb_repair: %s (%d concepts)\n\n%d applied, %d skipped, %d map contract(s) rewritten",
				check, len(applied), len(applied), len(skipped), len(rewritten))
			run.Subject = fmt.Sprintf("kb_repair: %s (%d concepts)", check, len(applied))
		}
		finishRun(run, len(applied), skipped)
		if len(rewritten) > 0 {
			run.Result["contracts_rewritten"] = rewritten
		}
	}
	return run, nil
}

// repairWrittenError is a failure after concepts were already written.
type repairWrittenError struct {
	Applied int
	Err     error
}

func (e *repairWrittenError) Error() string {
	return fmt.Sprintf("contract rewrite failed after %d concept(s) were written (uncommitted; discarded when the KB had no other uncommitted changes, otherwise re-run): %v", e.Applied, e.Err)
}

// repairOneCheck routes a check to its path.
func repairOneCheck(k *kb.KB, check, scope string, dryRun bool, limit, plannedCap int, fc *repairFindings) (*repairRun, error) {
	switch {
	case lint.ArtifactRepairCheck(check):
		return repairArtifactsCheck(k, check, scope, dryRun, limit, plannedCap, fc)
	case lint.MapRepairCheck(check):
		return repairMapsCheck(k, check, scope, dryRun, limit, plannedCap, fc)
	}
	return repairConceptsCheck(k, check, scope, dryRun, limit, plannedCap, fc)
}

// repairMultiPlannedCap bounds the planned list of each check in a multi-check
// dry run, so a "*" plan stays small.
const repairMultiPlannedCap = 5

// parseRepairChecks turns the check argument (a string or an array of
// strings; "*" is every fixable check) into the checks to run, in the server's
// order: lint.AutoRepairOrder first (D352: fixes depend on each other, so a
// caller's order must not change the result), then the other fixable checks in
// lint.FixableChecks order. multi is false for one plain check name. Every
// unknown name is refused before anything is planned.
func parseRepairChecks(raw json.RawMessage) (checks []string, multi bool, err error) {
	var list []string
	var one string
	if len(raw) == 0 || string(raw) == "null" {
		// A missing check keeps the old refusal, which lists the fixable ones.
		list = []string{""}
	} else if json.Unmarshal(raw, &one) == nil {
		list = []string{one}
	} else if json.Unmarshal(raw, &list) != nil {
		return nil, false, errors.New("kb_repair: 'check' must be a string or an array of strings")
	} else {
		multi = true
	}
	if len(list) == 0 {
		return nil, false, errors.New("kb_repair: 'check' is empty; pass a check name, a list of them or \"*\"")
	}
	fixable := map[string]bool{}
	for _, c := range lint.FixableChecks {
		fixable[c] = true
	}
	want := map[string]bool{}
	var unknown []string
	for _, c := range list {
		switch {
		case c == "*":
			multi = true
			for _, f := range lint.FixableChecks {
				if !lint.ExplicitRepairOnly(f) {
					want[f] = true
				}
			}
		case fixable[c]:
			want[c] = true
		default:
			unknown = append(unknown, fmt.Sprintf("%q", c))
		}
	}
	if len(unknown) > 0 {
		return nil, false, fmt.Errorf("kb_repair: check %s emits no mechanical fix (unknown, or judgement-only: see its findings with the lint tool); checks that emit fixes: %s",
			strings.Join(unknown, ", "), fixableCheckList())
	}
	for _, c := range lint.AutoRepairOrder {
		if want[c] {
			checks = append(checks, c)
			delete(want, c)
		}
	}
	for _, c := range lint.FixableChecks {
		if want[c] {
			checks = append(checks, c)
		}
	}
	return checks, multi, nil
}

// namesCheck reports whether the check argument names check itself, alone or in
// a list: "*" does not.
func namesCheck(raw json.RawMessage, check string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == check
	}
	var list []string
	return json.Unmarshal(raw, &list) == nil && slices.Contains(list, check)
}

// fixableCheckList names the checks kb_repair accepts; one that "*" leaves out
// is marked "only when named".
func fixableCheckList() string {
	names := make([]string, 0, len(lint.FixableChecks))
	for _, c := range lint.FixableChecks {
		if lint.ExplicitRepairOnly(c) {
			c += " (only when named)"
		}
		names = append(names, c)
	}
	return strings.Join(names, ", ")
}

// repairMany runs several checks in the server's order, planning each against
// the tree the previous ones left (the caller holds the KB lock, gitWrap), and
// answers with one response, one log entry and one commit subject.
func repairMany(ctx context.Context, k *kb.KB, checks []string, scope string, dryRun bool, limit int, holdRole bool) (ToolResult, error) {
	var entries []map[string]interface{}
	var lines, logLines []string
	appliedTotal, plannedAll, changed := 0, 0, 0
	// A dry run writes nothing, so every check sees the same tree: one lint
	// pass serves them all. An apply run re-lints, each check planning against
	// what the previous ones wrote.
	fc := callerRepairFindings(ctx, k, dryRun)
	fc.holdRole = holdRole
	for _, c := range checks {
		run, err := repairOneCheck(k, c, scope, dryRun, limit, repairMultiPlannedCap, fc)
		if err != nil {
			msg := fmt.Sprintf("kb_repair: %s: %v", c, err)
			if len(lines) > 0 {
				msg += fmt.Sprintf("; already written and uncommitted: %s (discarded when the KB had no other uncommitted changes, otherwise re-run)", strings.Join(lines, ", "))
			}
			return errorResult(msg), nil
		}
		if run.Found == 0 {
			continue
		}
		if run.Removals > 0 {
			run.Result["removals"] = run.Removals
		}
		if n, ok := run.Result["planned_total"].(int); ok {
			plannedAll += n
		}
		entries = append(entries, run.Result)
		if run.Applied > 0 {
			appliedTotal += run.Applied
			changed++
			lines = append(lines, fmt.Sprintf("%s: %d", c, run.Applied))
		}
		if !dryRun && (run.Applied > 0 || len(run.Skipped) > 0) {
			logLines = append(logLines, fmt.Sprintf("%s: %d applied, %d skipped", c, run.Applied, len(run.Skipped)))
		}
	}
	if entries == nil {
		entries = []map[string]interface{}{}
	}
	answer := map[string]interface{}{
		"dry_run":           dryRun,
		"checks":            entries,
		"applied_total":     appliedTotal,
		"planned_total_all": plannedAll,
		"checks_run":        len(checks),
	}
	if fc.held > 0 {
		answer["held_back"] = heldBackNote(fc.held)
	}
	out, _ := json.Marshal(answer)
	res := ToolResult{Content: textResult(string(out)).Content}
	if appliedTotal > 0 {
		head := fmt.Sprintf("kb_repair: %d checks (%d applied)", changed, appliedTotal)
		_ = k.AppendLog(fmt.Sprintf("kb_repair: %d checks (%d changes)\n\n%s", changed, appliedTotal, strings.Join(logLines, "\n")), time.Now())
		res.CommitSubject = head + "\n\n" + strings.Join(lines, "\n")
	}
	return res, nil
}

// kbRepairTool is kb_repair as registered: git-wrapped, and a check "auto" call
// is stamped with the Reason trailer of its commit before gitWrap reads it
// (autoRepairReasonFor), so repair_revert and the Atlas recognise it.
func kbRepairTool(s *Server, k *kb.KB) Tool {
	t := gitWrap(k, toolKBRepair(k))
	t.WritesNothing = repairDryRun
	h := t.Handler
	t.Handler = func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
		res, err := h(ctx, stampAutoRepairReason(args))
		// A successful auto call (a clean run included) is what lets the
		// timer step aside for a surveyor: the server's own observation of
		// the authenticated caller, never anything the caller declares. A
		// refused or failed call records nothing.
		if err == nil && !res.IsError && s != nil {
			var m map[string]json.RawMessage
			if json.Unmarshal(args, &m) == nil && isAutoCheck(m["check"]) {
				s.noteSurveyorRepair(auth.PrincipalFromContext(ctx).ID)
			}
		}
		return res, err
	}
	return t
}

// repairDryRun says whether a kb_repair call is a dry run (the default): it
// writes nothing, so the write veto does not judge it. A body that does not
// parse is left to the handler, which refuses it.
func repairDryRun(args json.RawMessage) bool {
	var p struct {
		DryRun *bool `json:"dry_run"`
	}
	return json.Unmarshal(args, &p) == nil && (p.DryRun == nil || *p.DryRun)
}

// isAutoCheck says whether the check argument is the string "auto" (alone: a
// list holding it is refused like any unknown check).
func isAutoCheck(raw json.RawMessage) bool {
	var one string
	return json.Unmarshal(raw, &one) == nil && one == "auto"
}

// autoRepairReasonFor is the Reason (and commit subject) of a check "auto"
// call: always "(mcp)". A reason string is caller text and proves nothing, so
// a caller cannot claim the Surveyor's label; autoRepairSurveyorReason is
// reserved for the call a Surveyor's authenticated identity makes (the repair
// task), which no code path produces yet.
func autoRepairReasonFor(json.RawMessage) string { return autoRepairMCPReason }

// stampAutoRepairReason rewrites the reason argument of a check "auto" call to
// autoRepairReasonFor; any other call is returned as it came.
func stampAutoRepairReason(args json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(args, &m) != nil || !isAutoCheck(m["check"]) {
		return args
	}
	m["reason"], _ = json.Marshal(autoRepairReasonFor(args))
	out, err := json.Marshal(m)
	if err != nil {
		return args
	}
	return out
}

func toolKBRepair(k *kb.KB) Tool {
	// The rotation cursor of this tool's auto calls (the timer keeps the
	// Server's): in memory, touched under the KB lock, advanced by AfterCommit
	// only when the call's commit held, as the timer does.
	var autoCursor, autoNext string
	// autoStats is what the auto call in flight did; AfterCommit logs it as the
	// timer logs its runs (the Atlas runs[] and last_auto_repair), once the
	// commit is known.
	var autoStats *stagedRepair
	return Tool{
		AfterCommit: func(res ToolResult) {
			autoCursor = autoNext
			if autoStats != nil {
				logAutoRepairCall(k, lint.AutoRepairChecks(), autoStats, res.CommitSHA)
				autoStats = nil
			}
		},
		Name: "kb_repair",
		// The fixable checks are not listed here: a finding carries its fix,
		// and an unknown check is refused naming them (D301 budget).
		Description: "Applies a lint finding's mechanical fix for one check, a list or * (all but escaped_newlines, named only), " +
			"in one commit. dry_run defaults to true. " +
			"Changed pages are skipped. Judgement fixes: kb_review. " +
			"check \"auto\" (dry_run false, no scope or limit) runs the background repair now.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["check"],
			"properties": {
				"check": {
					"oneOf": [
						{"type": "string"},
						{"type": "array", "items": {"type": "string"}}
					]
				},
				"scope": {"type": "string"},
				"dry_run": {"type": "boolean"},
				"limit": {"type": "integer"},
				"unattended": {"type": "boolean"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Check  json.RawMessage `json:"check"`
				Scope  string          `json:"scope"`
				DryRun *bool           `json:"dry_run"`
				Limit  int             `json:"limit"`
				// Unattended is set by a caller nobody watches (kb repair
				// --apply): the fixes held for a person are left out.
				Unattended bool `json:"unattended"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			autoNext = autoCursor // a call that is not auto must not carry a stale one
			autoStats = nil
			if isAutoCheck(params.Check) {
				if params.DryRun == nil || *params.DryRun {
					return errorResult("kb_repair: auto has no dry run; pass dry_run false, or use check \"*\" to preview"), nil
				}
				if params.Scope != "" || params.Limit != 0 {
					return errorResult("kb_repair: auto takes no scope or limit: it repairs the whole KB within the server's own per-stage quota"), nil
				}
				if blocked := autoRepairBlocked(k); blocked != "" {
					_ = appendAutoRepairRun(k, autoRepairRun{At: time.Now().UTC().Format(time.RFC3339), Skipped: blocked})
					return errorResult("kb_repair: auto-repair refused: " + blocked), nil
				}
				return stagedRepairHandler(k, lint.AutoRepairChecks(), autoRepairLimit, &autoNext, autoRepairReasonFor(args), &autoStats)(ctx, args)
			}
			checks, multi, err := parseRepairChecks(params.Check)
			if err != nil {
				return errorResult(err.Error()), nil
			}
			dryRun := params.DryRun == nil || *params.DryRun
			// A fix that changes who reaches a page needs a call that names its
			// check: "*" and an unattended caller leave it.
			holdRole := params.Unattended || !namesCheck(params.Check, "value_case_variant")
			if multi {
				return repairMany(ctx, k, checks, params.Scope, dryRun, params.Limit, holdRole)
			}
			fc := callerRepairFindings(ctx, k, false)
			fc.holdRole = holdRole
			run, err := repairOneCheck(k, checks[0], params.Scope, dryRun, params.Limit, repairPlannedCap, fc)
			if err != nil {
				return errorResult(fmt.Sprintf("kb_repair: %v", relPathErr(err, k.Root))), nil
			}
			res := ToolResult{}
			if run.LogEntry != "" {
				_ = k.AppendLog(run.LogEntry, time.Now())
				res.CommitSubject = run.Subject
			}
			if fc.held > 0 {
				run.Result["held_back"] = heldBackNote(fc.held)
			}
			out, _ := json.Marshal(run.Result)
			res.Content = textResult(string(out)).Content
			return res, nil
		},
	}
}

// fixpointCheck evaluates the rewritten content of a concept on every pass but
// the first; a variable so a test can feed it synthetic fixes (a cycle cannot
// be built from the real checks).
var fixpointCheck = lint.CheckConcept

// repairFixpointMax bounds the apply passes of repairConceptFixpoint (D355):
// real chains are three or four links long (rename a field, split its prose,
// normalise the value), so more than this is a cycle, not a long chain.
const repairFixpointMax = 8

// fixpointOutcome is what repairConceptFixpoint did to one concept.
type fixpointOutcome struct {
	// Changed counts, per check, the fixes applied across all passes.
	Changed map[string]int
	// Renames are the rename_field fixes that took effect, for the map
	// contracts that name the renamed field (renameInContracts).
	Renames []*lint.Fix
	// Fields says, per check, which field each applied fix touched ("stato ->
	// status", "lint_ignore dropped"), so a write's `repaired` names what changed.
	Fields map[string][]string
	// StatusRenamed is set when a rename landed on "status": its value may lie
	// outside the status vocabulary, which repairWritten then reports.
	StatusRenamed bool
	// Stuck lists the checks left with a finding the applier could not fix on
	// its own (a person's call, or a fix that does nothing): reported once.
	Stuck []string
	// Notes says why, one line per stuck check.
	Notes []string
	// Hash is the content hash after the write ("" when nothing was written).
	Hash string
}

// conceptContent is the file text WriteConcept produces for fm and body: what
// lint.CheckConcept must be fed to judge a rewrite before it is written.
func conceptContent(fm *okf.Frontmatter, body string) string {
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return "---\n" + fm.Serialize() + "\n---\n" + body
}

// repairConceptFixpoint applies the allowed checks' mechanical fixes to one
// concept until none is left (D355). Deterministic repairs depend on each
// other (a rename exposes a prose value, a split exposes an invalid value), so
// one pass converges a KB only over several runs; here the loop runs on the
// in-memory content and the concept is written once, whatever the number of
// passes.
//
// Pass 0 uses seed (the findings the caller already has, which can include
// graph-level checks such as duplicate_link that CheckConcept does not
// compute); later passes re-evaluate the rewritten content with
// lint.CheckConcept. Cross-concept checks, artifact findings and checks outside
// allowed are never applied here: stage 2 of the heartbeat owns them. allowed
// is also the order checks are applied in within a pass.
//
// At most repairFixpointMax passes; a content seen twice is an oscillation.
// Both write nothing and return a skip naming the checks. The caller holds the
// KB lock (gitWrap).
func repairConceptFixpoint(k *kb.KB, id okf.ConceptID, allowed []string, seed []lint.Finding) (fixpointOutcome, *repairSkip) {
	return repairConceptFixpointOnly(k, id, allowed, seed, nil)
}

// rewriteListItem replaces from with to in items, or removes it when to is
// empty, then deduplicates keeping the first occurrence. hit is false when
// from is not in the list.
func rewriteListItem(items []string, from, to string) (next []string, hit bool) {
	seen := map[string]bool{}
	for _, it := range items {
		if strings.TrimSpace(it) == from {
			hit = true
			it = to
		}
		if it == "" || seen[it] {
			continue
		}
		seen[it] = true
		next = append(next, it)
	}
	return next, hit
}

// unattendedFix keeps the findings a fix may be applied to without anyone
// asking (D1197): a removal never is. invalid_field_value runs on every write
// and in the background, and a drop there would erase a new tag an agent wrote
// before the map_update that declares it. Only an explicit kb_repair (or
// `cartographer kb repair --apply`) removes.
func unattendedFix(f lint.Finding) bool {
	return !f.Fix.Removes()
}

// repairConceptFixpointOnly is repairConceptFixpoint limited to the findings
// keep accepts (nil keeps all): the heartbeat uses it to drop a lint_ignore
// field without applying the other nonstandard_field renames.
func repairConceptFixpointOnly(k *kb.KB, id okf.ConceptID, allowed []string, seed []lint.Finding, keep func(lint.Finding) bool) (fixpointOutcome, *repairSkip) {
	out := fixpointOutcome{Changed: map[string]int{}}
	path := okf.IDToPath(id)
	skip := func(reason string) (fixpointOutcome, *repairSkip) {
		return fixpointOutcome{Changed: map[string]int{}}, &repairSkip{Path: path, Reason: reason}
	}
	allow := map[string]bool{}
	for _, c := range allowed {
		allow[c] = true
	}
	cd, err := k.ReadConcept(id)
	if err != nil {
		return skip(err.Error())
	}
	fm, quoted, err := parseForRepair(cd.FrontmatterRaw, allow["unparseable_frontmatter"])
	if err != nil {
		return skip("unreadable frontmatter: " + err.Error())
	}
	body := cd.Body
	content := conceptContent(fm, body)
	last := okf.ContentHash(content)
	origHash := last
	if quoted {
		// The block was repaired in memory: what is on disk differs from it
		// even if no other fix changes anything.
		origHash = cd.ContentHash
	}
	seen := map[string]bool{last: true}
	stuck := map[string]bool{}

	for pass := 0; ; pass++ {
		var found []lint.Finding
		if pass == 0 && seed != nil {
			found = seed
		} else {
			found = fixpointCheck(k, id, content)
		}
		byCheck := map[string][]*lint.Fix{}
		for _, f := range found {
			if f.Fix == nil || f.Artifact || !allow[f.Check] || stuck[f.Check] || (keep != nil && !keep(f)) {
				continue
			}
			if s, ok := lint.Spec(f.Check); !ok || s.CrossConcept {
				continue
			}
			if pass == 0 && seed != nil && uiFindingConcept(f.Path) != string(id) {
				continue
			}
			byCheck[f.Check] = append(byCheck[f.Check], f.Fix)
		}
		if len(byCheck) == 0 {
			break
		}
		if pass == repairFixpointMax {
			return skip(nonConvergence(byCheck, id, "did not converge"))
		}
		passChanged := 0
		for _, check := range allowed {
			fixes := byCheck[check]
			if len(fixes) == 0 {
				continue
			}
			savedFM, savedBody := fm.Serialize(), body
			changed, partial, fatal := applyFixes(k, id, fm, &body, fixes)
			if fatal != "" {
				if restored, perr := okf.ParseFrontmatter(savedFM); perr == nil {
					fm, body = restored, savedBody
				}
				stuck[check] = true
				out.Notes = append(out.Notes, check+": "+fatal)
				continue
			}
			// A fix that needs a person does not hold back the others, and is
			// reported once instead of being retried on every pass.
			if len(partial) > 0 || changed == 0 {
				stuck[check] = true
				for _, p := range partial {
					out.Notes = append(out.Notes, check+": "+p)
				}
			}
			if changed > 0 {
				out.Changed[check] += changed
				passChanged += changed
				for _, fx := range fixes {
					switch fx.Kind {
					case lint.FixRenameField:
						out.Renames = append(out.Renames, fx)
						if _, still := fm.Get(fx.Field); !still {
							out.addField(check, fx.Field+" -> "+fx.To)
							out.StatusRenamed = out.StatusRenamed || fx.To == "status"
						}
					case lint.FixDropField:
						out.addField(check, fx.Field+" dropped")
					case lint.FixSetValue:
						out.addField(check, fx.Field+" set to "+fx.To)
					}
				}
			}
		}
		if passChanged == 0 {
			break
		}
		content = conceptContent(fm, body)
		h := okf.ContentHash(content)
		if h == last {
			break // the fixes cancelled out: converged on what was already there
		}
		if seen[h] {
			return skip(nonConvergence(byCheck, id, "did not converge"))
		}
		seen[h], last = true, h
	}
	if quoted && out.Changed["unparseable_frontmatter"] == 0 {
		out.Changed["unparseable_frontmatter"] = 1 // no seed named it, the repair still happened
	}
	for c := range stuck {
		out.Stuck = append(out.Stuck, c)
	}
	sort.Strings(out.Stuck)
	if okf.ContentHash(content) == origHash {
		out.Changed, out.Renames = map[string]int{}, nil
		return out, nil
	}
	hash, err := k.RepairConcept(id, fm, body, cd.ContentHash)
	if err != nil {
		reason := err.Error()
		if errors.Is(err, okf.ErrStaleWrite) {
			reason = "stale_write: the concept changed since it was read"
		}
		return skip(reason)
	}
	out.Hash = hash
	return out, nil
}

// addField records one touched field under a check, once.
func (o *fixpointOutcome) addField(check, what string) {
	if o.Fields == nil {
		o.Fields = map[string][]string{}
	}
	if !slices.Contains(o.Fields[check], what) {
		o.Fields[check] = append(o.Fields[check], what)
	}
}

// nonConvergence is the skip reason of a concept the fixpoint left alone, and
// the stderr line that tells an operator which fixes keep undoing each other.
func nonConvergence(byCheck map[string][]*lint.Fix, id okf.ConceptID, what string) string {
	names := make([]string, 0, len(byCheck))
	for c := range byCheck {
		names = append(names, c)
	}
	sort.Strings(names)
	reason := what + ": " + strings.Join(names, ", ")
	fmt.Fprintf(os.Stderr, "cartographer: repair %s: %s\n", id, reason)
	return reason
}
