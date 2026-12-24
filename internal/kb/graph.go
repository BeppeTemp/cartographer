package kb

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// The label may hold one level of balanced brackets ("[RFC] foo"); groups stay (label, href).
var mdLinkRe = regexp.MustCompile(`\[((?:[^\[\]]|\[[^\[\]]*\])*)\]\(([^)]+)\)`)

// linkDest returns the bounds of the destination inside the parenthesised part
// of a markdown link, which may carry a title after it: `a.md "T"`, `a.md 'T'`,
// `a.md (T)`, or `<a b.md> "T"` (CommonMark). Everything that reads or rewrites
// a destination goes through it, so a titled link is a link and a rewrite keeps
// the title.
func linkDest(raw string) (start, end int) {
	start = len(raw) - len(strings.TrimLeft(raw, " \t\n"))
	rest := raw[start:]
	if strings.HasPrefix(rest, "<") {
		if i := strings.Index(rest, ">"); i > 0 {
			return start + 1, start + i
		}
	}
	// A destination may hold spaces ("Raw file v1.xlsx", written without
	// angle brackets by hand): only a trailing quoted or parenthesised part is
	// a title. mdLinkRe stops at the first ")", so a "(title)" arrives unclosed.
	// A quoted title wins over a parenthesised one: mdLinkRe stops at the first
	// ")", so a title like "see (b)" arrives as `a.md "see (b`, an unterminated
	// quote that would otherwise match the "(b" alternative.
	for _, re := range []*regexp.Regexp{linkQuotedTitleRe, linkOpenQuoteRe, linkParenTitleRe} {
		if loc := re.FindStringIndex(rest); loc != nil {
			return start, start + loc[0]
		}
	}
	return start, start + len(strings.TrimRight(rest, " \t\n"))
}

// linkOpenQuoteRe is a quoted title cut short by a ")" inside it.
var linkOpenQuoteRe = regexp.MustCompile(`[ \t]+["'][^"']*$`)

var (
	linkQuotedTitleRe = regexp.MustCompile(`[ \t]+(?:"[^"]*"|'[^']*')[ \t]*$`)
	linkParenTitleRe  = regexp.MustCompile(`[ \t]+\([^)]*[ \t]*$`)
)

// wikiLinkRe matches wiki-links [[id]], [[id#section]] and the alias forms
// [[id|text]] / [[id#section|text]] (D150). The ID is capture group 1: whatever
// precedes the first "|" or "#". The label is deliberately not returned —
// ExtractLinks yields ConceptIDs and no caller needs the text — but it must be
// matched, because the alias form is the only way to keep a readable label on a
// wiki-link, and a wiki-link is the only base-independent form (D149).
var wikiLinkRe = regexp.MustCompile(`\[\[([^\[\]|#]+)(#[^\[\]|]*)?(\|[^\[\]]*)?\]\]`)

// inlineCodeRe matches an inline code span delimited by matched runs of
// backticks on one line.
var inlineCodeRe = regexp.MustCompile("(`+)[^`\n]*?(`+)")

// MaskCodeSpans blanks every byte inside a fenced block or an inline code span,
// keeping newlines and total length identical so byte offsets stay valid for
// any other span-based reasoning over the same body (lint's machine_path check
// already works that way).
//
// Without this, two constructs that are normal in any KB documenting commands or
// drawing diagrams became link targets: a Mermaid subroutine node
// (N1[["a label"]] inside a mermaid block) and a POSIX character class
// (grep -E "x[[:alpha:]]"), plus any markdown link shown as an example. In the
// field, every surviving broken_link finding had this root cause (D150).
//
// Indented (four-space) code blocks are deliberately NOT treated as code: they
// are indistinguishable from a continuation line inside a list, which is how
// most KB bodies indent, so masking them would hide real links.
func MaskCodeSpans(body string) string {
	// No backtick and no tilde: no fence and no inline span, nothing to mask.
	if !strings.ContainsAny(body, "`~") {
		return body
	}
	lines := strings.Split(body, "\n")
	kinds := okf.FenceKindsOf(lines)
	for i, line := range lines {
		switch {
		case kinds[i] != LineText:
			// A fence line carries no link; neither does the block.
			lines[i] = strings.Repeat(" ", len(line))
		case strings.Contains(line, "`"):
			lines[i] = inlineCodeRe.ReplaceAllStringFunc(line, func(s string) string {
				return strings.Repeat(" ", len(s))
			})
		}
	}
	return strings.Join(lines, "\n")
}

// LineKind says what a body line is with respect to fenced code blocks; the
// rule lives in okf (okf.FenceKinds), the one every heading and link reader uses.
type LineKind = okf.LineKind

const (
	LineText       = okf.LineText       // outside any fence
	LineFenceOpen  = okf.LineFenceOpen  // the opening fence line
	LineFenceBody  = okf.LineFenceBody  // inside a fence
	LineFenceClose = okf.LineFenceClose // the closing fence line
)

// FenceKinds classifies every line of body by the one fence rule of the
// package, the one MaskCodeSpans masks with (okf.FenceKinds).
func FenceKinds(body string) []LineKind { return okf.FenceKinds(body) }

// MaskLinks returns text with the link targets blanked: the href of every
// markdown link and the ID of every wiki-link, found on exactly the code-span
// masking ExtractLinks and RewriteLinks use, so "is this occurrence a link"
// cannot disagree with the rewrite (D149). Newlines are kept and every other
// byte of a target becomes a space, so line numbers and byte offsets survive.
// A link label and everything else stay visible: it is how a caller scans for
// a plain mention of an ID that the link rewrite does not own.
func MaskLinks(text string) string {
	masked := MaskCodeSpans(text)
	b := []byte(text)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if b[i] != '\n' {
				b[i] = ' '
			}
		}
	}
	for _, m := range mdLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		blank(m[4], m[5])
	}
	for _, m := range wikiLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		blank(m[2], m[3])
	}
	return string(b)
}

// ExtractLinks parses markdown links and wiki-links from the body of a
// concept and returns the referenced concept IDs. Absolute URLs and anchors
// are skipped. basePath is the concept's own path relative to the KB root
// (e.g. "arch/dossier/concept.md").
//
// Markdown links [text](path.md) are resolved relative to basePath. Wiki-
// links [[id]], [[id#section]] and their alias forms [[id|text]] are
// root-relative: the ID is taken as-is (path from the KB root, without .md).
// Fenced blocks and inline code spans are not scanned (D150). Both syntaxes
// dedup against the same seen set.
// assetResolver, when supplied, reports whether a data-root-relative path is an
// existing asset. Variadic so every existing caller and test keeps compiling and
// keeps today's behaviour: with no resolver, an extensionless href stays a
// ConceptID shorthand.
func ExtractLinks(body string, basePath string, assetResolver ...func(relPath string) bool) []okf.ConceptID {
	isAsset := firstResolver(assetResolver)
	body = MaskCodeSpans(body)
	baseDir := path.Dir(basePath)
	seen := map[string]bool{}
	var ids []okf.ConceptID

	addID := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, okf.ConceptID(id))
	}

	// Trap: RewriteLinks must resolve exactly as this does — same masking, same
	// resolvers (mdLinkTarget, wikiLinkTarget) — or concept_move, which only
	// reads the pages the graph says link to a moved id (D248), misses a link
	// this function never reported or rewrites one it does not know about.
	// Pinned by TestRewriteLinks_MatchesExtractLinks.
	for _, m := range mdLinkRe.FindAllStringSubmatch(body, -1) {
		ds, de := linkDest(m[2])
		if id, ok := mdLinkTarget(baseDir, m[2][ds:de], isAsset); ok {
			addID(id)
		}
	}

	for _, m := range wikiLinkRe.FindAllStringSubmatch(body, -1) {
		if id, ok := wikiLinkTarget(m[1]); ok {
			addID(id)
		}
	}

	return ids
}

func firstResolver(assetResolver []func(relPath string) bool) func(string) bool {
	if len(assetResolver) > 0 {
		return assetResolver[0]
	}
	return nil
}

// mdLinkTarget resolves one markdown href, from a concept whose file sits in
// baseDir, to the concept ID it names. ok is false for anything that is not a
// concept link: an absolute URL, an anchor, a mailto:, a non-Markdown file, an
// existing extensionless asset, or a path escaping the KB. It is the single
// resolver both ExtractLinks and RewriteLinks use (D248).
func mdLinkTarget(baseDir, href string, isAsset func(string) bool) (string, bool) {
	if strings.HasPrefix(href, "#") || HasURIScheme(href) {
		return "", false
	}

	href = strings.SplitN(href, "#", 2)[0]
	if href == "" {
		return "", false
	}

	// A leading "/" is a bundle-relative link: the path is from the KB root,
	// not from the page's folder (docs/conventions.md, docs/data-plane.md).
	// "//host/x" is a protocol-relative URL, not a concept link.
	if rooted(href) {
		if strings.HasPrefix(href, "//") {
			return "", false
		}
		baseDir, href = ".", href[1:]
		if href == "" {
			return "", false
		}
	}

	// A path with a non-Markdown extension is a file/asset link, not a
	// shorthand ConceptID. In particular, report.csv must not become the
	// false graph target report.csv.md.
	if ext := path.Ext(href); ext != "" && !strings.EqualFold(ext, ".md") {
		return "", false
	}
	if !strings.EqualFold(path.Ext(href), ".md") {
		// An extensionless href may cite an extensionless ASSET of the
		// citing concept — a Dockerfile, a Makefile, a LICENSE (D150).
		// Appending .md unconditionally turned those into links to
		// nonexistent concepts and left the asset orphan_asset forever,
		// while renaming the file to satisfy the linter would be worse than
		// the finding. Scoped to the concept's own asset set, so a stray
		// file elsewhere in the KB cannot absorb a shorthand ConceptID.
		if isAsset != nil && isAsset(path.Clean(path.Join(baseDir, href))) {
			return "", false
		}
		href += ".md"
	}

	resolved := path.Clean(path.Join(baseDir, href))
	if strings.HasPrefix(resolved, "..") {
		return "", false
	}
	id := strings.TrimSuffix(resolved, ".md")
	return id, id != ""
}

// urlSchemeRe matches an href that starts with a URI scheme ("https:", "mailto:",
// "tel:", "sms:", "data:", "kb:"): never a concept id, since an id cannot hold a
// colon. Only the start counts: "ops/kb:x" is still a path.
var urlSchemeRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// HasURIScheme reports whether href starts with a URI scheme: such an href is
// never a concept link, and the lint link forms must not offer a ".md" fix for it.
func HasURIScheme(href string) bool { return urlSchemeRe.MatchString(href) }

// kbScheme opens a link to a concept of another KB mounted on the same server
// ("[[kb:kb-b/ops/x]]", "[x](kb:kb-b/ops/x)"). It is not a concept id of this
// KB: no map name can carry a colon (okf.isKebabSegment), so no id starts with
// it. Every link reader goes through mdLinkTarget/wikiLinkTarget, so the graph,
// the lint, RewriteLinks and UnlinkTargets agree and leave such a link as is.
// Only the start of the raw target counts: "ops/kb:x" is still an id.
const kbScheme = "kb:"

func hasKBScheme(raw string) bool { return strings.HasPrefix(raw, kbScheme) }

// rooted reports a bundle-relative href (it starts with "/").
func rooted(href string) bool { return strings.HasPrefix(href, "/") }

// wikiLinkTarget resolves the ID group of a wiki-link match (root-relative).
func wikiLinkTarget(raw string) (string, bool) {
	if raw == "" || strings.Contains(raw, "://") || hasKBScheme(raw) {
		return "", false
	}
	id := strings.TrimSuffix(raw, ".md")
	return id, id != ""
}

// ExtractAssetLinks returns the physical KB-relative targets of Markdown
// links that name a non-Markdown file. It deliberately does not turn those
// paths into ConceptIDs. basePath is the actual source file path, so links in
// an expanded owner's index.md resolve from the owner directory.
func ExtractAssetLinks(body string, basePath string, assetResolver ...func(relPath string) bool) []string {
	var isAsset func(string) bool
	if len(assetResolver) > 0 {
		isAsset = assetResolver[0]
	}
	baseDir := path.Dir(basePath)
	seen := map[string]bool{}
	var links []string
	for _, m := range mdLinkRe.FindAllStringSubmatch(body, -1) {
		ds, de := linkDest(m[2])
		raw := m[2][ds:de]
		if strings.Contains(raw, "://") || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "mailto:") || strings.HasPrefix(raw, "/") {
			continue
		}
		for _, href := range assetHrefForms(raw) {
			if href == "" || strings.EqualFold(path.Ext(href), ".md") {
				continue
			}
			resolved := path.Clean(path.Join(baseDir, href))
			// An extensionless href counts as an asset citation only when it really
			// resolves to one — a Dockerfile, a Makefile, a LICENSE (D150).
			// Otherwise it is a ConceptID shorthand and not this function's business.
			if path.Ext(href) == "" && (isAsset == nil || !isAsset(resolved)) {
				continue
			}
			if strings.HasPrefix(resolved, "..") || seen[resolved] {
				continue
			}
			seen[resolved] = true
			links = append(links, resolved)
		}
	}
	return links
}

// assetHrefForms returns the file paths a Markdown destination may name. The
// destination is unwrapped from the CommonMark angle-bracket form
// (<dir/a file.xlsx>, which allows spaces) and cut at its query or fragment
// first; only then is it percent-decoded, once, so an encoded "#" or "?"
// (a%23b.xlsx) stays part of the name. The undecoded form is offered too, for
// a file really named with a literal "%20".
func assetHrefForms(href string) []string {
	href = strings.TrimSpace(href)
	if strings.HasPrefix(href, "<") {
		if end := strings.Index(href, ">"); end > 0 {
			href = href[1:end]
		}
	}
	if idx := strings.IndexAny(href, "?#"); idx >= 0 {
		href = href[:idx]
	}
	forms := []string{href}
	if decoded, err := url.PathUnescape(href); err == nil && decoded != href {
		forms = append(forms, decoded)
	}
	return forms
}

// RewriteLinks rewrites, in body, every markdown link and wiki-link whose
// resolved target concept ID is a key in moveMap (old ID → new ID), and
// returns the updated body plus the number of replacements performed.
// basePath is the linking concept's own current path relative to the KB root
// (same meaning and resolution rules as ExtractLinks' basePath): markdown
// hrefs are resolved relative to path.Dir(basePath) and rewritten to the new
// relative path (from the same directory) to the moved target, preserving
// any "#fragment" and adding back the ".md" suffix. Wiki-links are
// root-relative and are rewritten by simple ID substitution, preserving any
// "#section" suffix and "|label". Links whose resolved target is not in
// moveMap are left untouched.
//
// Trap: a link is rewritten exactly when ExtractLinks reports it — the same
// code-span masking and the same resolvers, assetResolver included (D248).
// Fenced blocks and inline code are not links (D150), so they are not
// rewritten either; and concept_move only reads the pages the link graph says
// link to a moved id, so a link this function saw but ExtractLinks did not
// would silently stay stale. Pinned by TestRewriteLinks_MatchesExtractLinks.
func RewriteLinks(body string, basePath string, moveMap map[string]string, assetResolver ...func(relPath string) bool) (string, int) {
	if len(moveMap) == 0 {
		return body, 0
	}
	isAsset := firstResolver(assetResolver)
	baseDir := path.Dir(basePath)
	// Matches are found on the masked body, which keeps every byte offset, and
	// the replacements are applied to the original body at those offsets.
	masked := MaskCodeSpans(body)
	var edits []spanEdit

	for _, m := range mdLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		ds, de := linkDest(masked[m[4]:m[5]])
		hrefStart, hrefEnd := m[4]+ds, m[4]+de
		href := masked[hrefStart:hrefEnd]
		targetID, ok := mdLinkTarget(baseDir, href, isAsset)
		if !ok {
			continue
		}
		newID, ok := moveMap[targetID]
		if !ok {
			continue
		}
		frag := ""
		if idx := strings.Index(href, "#"); idx >= 0 {
			frag = href[idx:]
		}
		// A bundle-relative link stays bundle-relative: its form is the stable
		// one and does not depend on where the page sits.
		newHref := relLink(baseDir, newID+".md")
		if rooted(href) {
			newHref = "/" + newID + ".md"
		}
		edits = append(edits, spanEdit{hrefStart, hrefEnd, newHref + frag})
	}

	for _, m := range wikiLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		// Only the ID group is replaced: the "#section" and the "|label"
		// segment (D150) stay verbatim, so a rename never costs the label.
		idStart, idEnd := m[2], m[3]
		targetID, ok := wikiLinkTarget(masked[idStart:idEnd])
		if !ok {
			continue
		}
		newID, ok := moveMap[targetID]
		if !ok {
			continue
		}
		edits = append(edits, spanEdit{idStart, idEnd, newID})
	}

	return applySpanEdits(body, edits)
}

// UnlinkTargets is RewriteLinks' sibling for a target that leaves the KB
// (concept_transfer, D760): every markdown link and wiki-link whose resolved
// target concept ID is in targets is replaced by its label as plain text —
// "[label](x.md)" becomes "label", "[[id|label]]" becomes "label", a bare
// "[[id#section]]" becomes "id". The reader keeps the words and loses the
// hyperlink. A cross-KB link ([[kb:...]]) is not an internal link: it is left as written (the cross links to a transferred page are retargeted by cross_link_rewrite, not here). Returns the new body and
// the number of links removed.
//
// Trap: it must resolve exactly as ExtractLinks and RewriteLinks do — same
// code-span masking (D248), same resolvers, assetResolver included — or the
// walk that finds the linkers (WalkConceptsLinkingTo, built on ExtractLinks)
// and this rewrite disagree about what a link is. An image
// ("![alt](x.md)") goes the same way, leaving its alt text.
func UnlinkTargets(body string, basePath string, targets map[string]bool, assetResolver ...func(relPath string) bool) (string, int) {
	if len(targets) == 0 {
		return body, 0
	}
	isAsset := firstResolver(assetResolver)
	baseDir := path.Dir(basePath)
	masked := MaskCodeSpans(body)
	var edits []spanEdit

	for _, m := range mdLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		ds, de := linkDest(masked[m[4]:m[5]])
		targetID, ok := mdLinkTarget(baseDir, masked[m[4]+ds:m[4]+de], isAsset)
		if !ok || !targets[targetID] {
			continue
		}
		start := m[0]
		if start > 0 && masked[start-1] == '!' {
			start-- // ExtractLinks counts an image as a link, so it goes too: the alt text stays
		}
		edits = append(edits, spanEdit{start, m[1], body[m[2]:m[3]]})
	}

	for _, m := range wikiLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		targetID, ok := wikiLinkTarget(masked[m[2]:m[3]])
		if !ok || !targets[targetID] {
			continue
		}
		text := body[m[2]:m[3]]
		if m[6] >= 0 { // alias: "|label"
			if label := strings.TrimSpace(body[m[6]+1 : m[7]]); label != "" {
				text = label
			}
		}
		edits = append(edits, spanEdit{m[0], m[1], text})
	}

	return applySpanEdits(body, edits)
}

// RetargetLinksToKB is UnlinkTargets' sibling for a page that now lives in the
// KB mounted as toKB (concept_transfer): a link whose resolved target is a key
// of moves (old id -> new id there) becomes a cross-KB wiki-link. A wiki-link
// changes its target only, so "#section" and "|label" stay as written; a
// markdown link becomes "[[kb:<toKB>/<new>#frag|label]]", its title dropped.
// A link no wiki-link can carry (a label or fragment holding "[", "]", "|" or a
// newline, or a target that does not parse) and an image become text, as in
// UnlinkTargets. Returns the new body and the number of links changed.
//
// Trap: it must resolve exactly as UnlinkTargets does, for the same reason.
func RetargetLinksToKB(body, basePath, toKB string, moves map[string]string, assetResolver ...func(relPath string) bool) (string, int) {
	if len(moves) == 0 {
		return body, 0
	}
	isAsset := firstResolver(assetResolver)
	baseDir := path.Dir(basePath)
	masked := MaskCodeSpans(body)
	var edits []spanEdit
	cross := func(id string) (string, bool) {
		target := kbScheme + toKB + "/" + id
		l, ok := ParseCrossLink(target)
		return target, ok && !l.Malformed && l.Server == ""
	}
	const unfit = "[]|\n" // what the wiki-link regex cannot carry

	for _, m := range mdLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		ds, de := linkDest(masked[m[4]:m[5]])
		targetID, ok := mdLinkTarget(baseDir, masked[m[4]+ds:m[4]+de], isAsset)
		newID, moved := moves[targetID]
		if !ok || !moved {
			continue
		}
		start, label := m[0], body[m[2]:m[3]]
		if start > 0 && masked[start-1] == '!' {
			edits = append(edits, spanEdit{start - 1, m[1], label}) // an image is no page link
			continue
		}
		_, frag, _ := strings.Cut(body[m[4]+ds:m[4]+de], "#")
		target, fits := cross(newID)
		text := label
		if fits && !strings.ContainsAny(label+frag, unfit) {
			if frag != "" {
				target += "#" + frag
			}
			if label != "" {
				target += "|" + label
			}
			text = "[[" + target + "]]"
		}
		edits = append(edits, spanEdit{start, m[1], text})
	}

	for _, m := range wikiLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		targetID, ok := wikiLinkTarget(masked[m[2]:m[3]])
		newID, moved := moves[targetID]
		if !ok || !moved {
			continue
		}
		if target, fits := cross(newID); fits {
			edits = append(edits, spanEdit{m[2], m[3], target})
			continue
		}
		text := body[m[2]:m[3]]
		if m[6] >= 0 {
			if label := strings.TrimSpace(body[m[6]+1 : m[7]]); label != "" {
				text = label
			}
		}
		edits = append(edits, spanEdit{m[0], m[1], text})
	}

	return applySpanEdits(body, edits)
}

// spanEdit replaces body[start:end] with text.
type spanEdit struct {
	start, end int
	text       string
}

// applySpanEdits applies edits in offset order and returns the result and the
// number applied. An edit overlapping one already applied is dropped (a
// wiki-link written inside a markdown href), so the output stays well formed.
func applySpanEdits(body string, edits []spanEdit) (string, int) {
	if len(edits) == 0 {
		return body, 0
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start < edits[j].start })
	var b strings.Builder
	last, count := 0, 0
	for _, e := range edits {
		if e.start < last {
			continue
		}
		b.WriteString(body[last:e.start])
		b.WriteString(e.text)
		last = e.end
		count++
	}
	b.WriteString(body[last:])
	return b.String(), count
}

// RewriteOutboundLinks rebases every relative markdown link in body from oldBase
// to newBase, both being the linking concept's own path relative to the KB root
// (the same meaning as ExtractLinks' basePath). Returns the updated body and the
// number of replacements.
//
// concept_move rewrote inbound links only, so the moved concept's own relative
// links broke whenever the directory depth changed — documented, and still a
// half-move (D160). The delta is known at move time, so this is arithmetic, not
// guesswork.
//
// moveMap, when non-empty, is consulted first so a batch of moves composes: a
// link whose target is itself being moved resolves to the target's new location
// rather than to where it used to sit. Wiki-links are root-relative and
// deliberately untouched; absolute URLs, anchors and mailto: are skipped, and a
// link resolving outside the KB is left alone.
func RewriteOutboundLinks(body, oldBase, newBase string, moveMap map[string]string) (string, int) {
	return rewriteOutboundLinks(body, oldBase, newBase, moveMap, nil)
}

// rewriteOutboundLinks is RewriteOutboundLinks with keep: when non-nil, a link
// whose target (resolved against oldBase, relative to the data root, link
// text as written) makes keep return true is left exactly as written.
func rewriteOutboundLinks(body, oldBase, newBase string, moveMap map[string]string, keep func(resolved, pathPart string) bool) (string, int) {
	oldDir, newDir := path.Dir(oldBase), path.Dir(newBase)
	if oldDir == newDir && len(moveMap) == 0 {
		return body, 0
	}
	// Code spans are not links (D150), so a move does not rebase them either
	// (D248): matched on the masked body, replaced at the same offsets.
	masked := MaskCodeSpans(body)
	var edits []spanEdit
	for _, m := range mdLinkRe.FindAllStringSubmatchIndex(masked, -1) {
		ds, de := linkDest(masked[m[4]:m[5]])
		hrefStart, hrefEnd := m[4]+ds, m[4]+de
		href := masked[hrefStart:hrefEnd]
		if strings.Contains(href, "://") || strings.HasPrefix(href, "#") || strings.HasPrefix(href, "mailto:") || strings.HasPrefix(href, "/") {
			continue
		}
		pathPart, frag := href, ""
		if idx := strings.Index(href, "#"); idx >= 0 {
			pathPart, frag = href[:idx], href[idx:]
		}
		if pathPart == "" {
			continue
		}
		resolved := path.Clean(path.Join(oldDir, pathPart))
		if strings.HasPrefix(resolved, "..") {
			continue
		}
		if keep != nil && keep(resolved, pathPart) {
			continue
		}
		// A target moved in the same batch lands at its new path.
		target := resolved
		if moved, ok := moveMap[strings.TrimSuffix(resolved, ".md")]; ok {
			target = moved + ".md"
		}
		newHref := RelLink(newDir, target)
		if !strings.EqualFold(path.Ext(pathPart), ".md") {
			newHref = strings.TrimSuffix(newHref, ".md")
		}
		if newHref+frag == href {
			continue
		}
		edits = append(edits, spanEdit{hrefStart, hrefEnd, newHref + frag})
	}
	return applySpanEdits(body, edits)
}

// RelLink is relLink exported (D160): concept_move needs it to rewrite the moved
// concept's own outbound links, and cmd/cartographer/import.go had a private copy
// whose comment said it existed "to avoid exporting KB-internal move machinery for
// a single caller". There are now two callers, so the copy is gone.
func RelLink(baseDir, targetPath string) string { return relLink(baseDir, targetPath) }

// relLink returns the relative path (forward-slash, markdown-link style)
// from directory baseDir to file targetPath, both expressed as clean
// forward-slash paths relative to the KB root (baseDir "." means the root).
func relLink(baseDir, targetPath string) string {
	baseDir = path.Clean(baseDir)
	var baseParts []string
	if baseDir != "." {
		baseParts = strings.Split(baseDir, "/")
	}
	targetParts := strings.Split(path.Clean(targetPath), "/")

	i := 0
	for i < len(baseParts) && i < len(targetParts)-1 && baseParts[i] == targetParts[i] {
		i++
	}

	var relParts []string
	for j := i; j < len(baseParts); j++ {
		relParts = append(relParts, "..")
	}
	relParts = append(relParts, targetParts[i:]...)
	return strings.Join(relParts, "/")
}

// linkAdjacency is the disposable directed graph derived from concept files.
// It deliberately retains links to missing concepts and self-edges: lint needs
// both facts. Graph traversal filters self-edges separately.
type linkAdjacency struct {
	out map[okf.ConceptID]map[okf.ConceptID]struct{}
	in  map[okf.ConceptID]map[okf.ConceptID]struct{}
}

// AssetExists reports whether relPath (from the data root) is an existing
// regular file that is not a concept — i.e. an asset. Used as ExtractLinks'
// asset resolver (D150); os.Lstat, never os.Stat, so a symlinked path is not an
// asset (same rule as asset.go).
func (kb *KB) AssetExists(relPath string) bool {
	if strings.EqualFold(path.Ext(relPath), ".md") {
		return false
	}
	abs, err := kb.ResolvePath(relPath)
	if err != nil {
		return false
	}
	info, err := os.Lstat(abs)
	return err == nil && info.Mode().IsRegular()
}

// buildLinkAdjacency returns the link graph of the current cached view
// (D241): validated against the files on every call, so it always follows
// them, but re-parsing only what changed. The maps belong to an immutable view
// and must not be mutated.
func (kb *KB) buildLinkAdjacency() (linkAdjacency, error) {
	view, err := kb.graphView()
	if err != nil {
		return linkAdjacency{}, err
	}
	return view.adj, nil
}

// Links is the whole link graph at one moment, as maps: both directions and
// the set of ids that are concepts. It belongs to an immutable cached view
// (D241): callers read it freely and must never mutate it. LinkGraph is the
// int-indexed projection the graph algorithms run on.
type Links struct {
	Out    map[okf.ConceptID]map[okf.ConceptID]struct{}
	In     map[okf.ConceptID]map[okf.ConceptID]struct{}
	Exists map[okf.ConceptID]struct{}
	// Bytes is each concept's file size (D301). Shared: read-only.
	Bytes map[okf.ConceptID]int64
}

// Links validates the cache against the files once and returns the current
// graph, for a caller that needs several lookups to agree with each other and
// not to re-validate per lookup.
func (kb *KB) Links() (Links, error) {
	view, err := kb.graphView()
	if err != nil {
		return Links{}, err
	}
	return Links{Out: view.adj.out, In: view.adj.in, Exists: view.exists, Bytes: view.bytes}, nil
}

// IncomingLinks returns the derived inbound links keyed by target concept.
// The graph is validated against the KB files on every call (D241). The
// returned map is shared and must not be mutated.
func (kb *KB) IncomingLinks() (map[okf.ConceptID]map[okf.ConceptID]struct{}, error) {
	graph, err := kb.buildLinkAdjacency()
	if err != nil {
		return nil, err
	}
	return graph.in, nil
}

// GraphNeighbors returns the concept IDs reachable from id within depth hops.
// The optional direction is out (default), in, or both. The returned map is
// conceptID → minimum distance from the starting concept. The starting concept
// and self-edges are not included. depth <= 0 defaults to 1.
func (kb *KB) GraphNeighbors(id okf.ConceptID, depth int, directions ...string) (map[string]int, error) {
	graph, err := kb.Links()
	if err != nil {
		return nil, err
	}
	return graph.Neighbors(id, depth, directions...)
}

// Neighbors is GraphNeighbors over this graph, for a caller that already
// holds one and needs its other lookups to agree with the traversal.
func (g Links) Neighbors(id okf.ConceptID, depth int, directions ...string) (map[string]int, error) {
	direction := ""
	if len(directions) > 0 {
		direction = directions[0]
	}
	return g.NeighborsWithin(id, depth, direction, nil)
}

// NeighborsWithin is Neighbors on the subgraph induced by the nodes include
// accepts (D249): an excluded node is neither reported nor traversed, and an
// excluded start id keeps only its in-edges, as if its file were deleted. A
// nil include accepts every node, so the result is exactly Neighbors'.
func (g Links) NeighborsWithin(id okf.ConceptID, depth int, direction string, include func(okf.ConceptID) bool) (map[string]int, error) {
	result, _, err := g.neighborsWithin(id, depth, direction, include)
	return result, err
}

// neighborsWithin is NeighborsWithin plus the number of levels it expanded.
// The walk stops at the first empty frontier, so its cost is bounded by the
// size of the graph whatever depth is: a level is expanded only when the
// previous one reached a node it had not seen.
func (g Links) neighborsWithin(id okf.ConceptID, depth int, direction string, include func(okf.ConceptID) bool) (map[string]int, int, error) {
	if depth <= 0 {
		depth = 1
	}
	if direction == "" {
		direction = "out"
	}
	if direction != "out" && direction != "in" && direction != "both" {
		return nil, 0, fmt.Errorf("invalid graph direction %q", direction)
	}
	keep := func(n okf.ConceptID) bool { return include == nil || include(n) }

	result := map[string]int{}
	frontier := []okf.ConceptID{id}
	levels := 0

	for d := 1; d <= depth && len(frontier) > 0; d++ {
		levels++
		var next []okf.ConceptID
		for _, cur := range frontier {
			neighbors := make(map[okf.ConceptID]struct{})
			if (direction == "out" || direction == "both") && keep(cur) {
				for neighbor := range g.Out[cur] {
					neighbors[neighbor] = struct{}{}
				}
			}
			if direction == "in" || direction == "both" {
				for neighbor := range g.In[cur] {
					neighbors[neighbor] = struct{}{}
				}
			}
			for neighbor := range neighbors {
				if neighbor == cur || neighbor == id || !keep(neighbor) {
					continue
				}
				if _, seen := result[string(neighbor)]; !seen {
					result[string(neighbor)] = d
					next = append(next, neighbor)
				}
			}
		}
		frontier = next
	}

	return result, levels, nil
}

// WalkConcepts calls fn for every non-reserved .md file in the KB, plus every
// expanded concept's index.md (D77 WP2): an index.md at exactly two path
// segments deep — e.g. "map/concept/index.md" — is the expanded form of the
// concept "map/concept" (see ExpandConcept) and is emitted with that ID.
// index.md at the root or at one segment deep (map-level, e.g.
// "map/index.md") stays reserved/excluded, same as before.
//
// It walks the data/ conceptual tree plus the services/ tree (a sibling of
// data/ under Root whose type:Service concepts must participate in search,
// graph, lint and service_list). Other reserved files (log.md, _map.md,
// _archive.md, AGENTS.md) are always skipped. raw/ is outside both roots.
func (kb *KB) WalkConcepts(fn func(id okf.ConceptID, content string) error) error {
	return kb.walkConceptPaths(func(id okf.ConceptID, _ string, content string) error {
		return fn(id, content)
	})
}

// ConceptIDs lists the id of every concept of the cached link graph (D241), in
// no particular order: what a counter needs, without reading a file that the
// graph already holds.
func (kb *KB) ConceptIDs() ([]okf.ConceptID, error) {
	view, err := kb.graphView()
	if err != nil {
		return nil, err
	}
	ids := make([]okf.ConceptID, 0, len(view.exists))
	for id := range view.exists {
		ids = append(ids, id)
	}
	return ids, nil
}

// WalkConceptPaths is WalkConcepts' physical-path-aware variant: fn also
// receives the actual KB-relative Markdown path holding the concept, which is
// what tells an expanded concept ("map/concept/index.md") from a flat one
// without a second stat per concept.
func (kb *KB) WalkConceptPaths(fn func(id okf.ConceptID, physicalPath, content string) error) error {
	return kb.walkConceptPaths(fn)
}

// WalkConceptsLinkingTo is WalkConceptPaths restricted to the concepts that
// can hold a reference to one of targets: every file whose links (as
// ExtractLinks reports them) include a target, every file whose superseded_by
// or provenance facet names one, and every file emitting one of also. Candidates come from
// the cached link graph (D241) and are visited in walk order; only they are
// read, each once, at its physical path. A candidate that vanished since the
// graph was validated is skipped, as the walk skips an unreadable file.
//
// This is what makes concept_move cost the pages that link to the moved
// concept instead of the whole KB (D248). It is exact only because
// RewriteLinks resolves links exactly as ExtractLinks does.
func (kb *KB) WalkConceptsLinkingTo(targets, also []okf.ConceptID, fn func(id okf.ConceptID, physicalPath, content string) error) error {
	view, err := kb.graphView()
	if err != nil {
		return err
	}
	want := make(map[okf.ConceptID]struct{}, len(targets))
	for _, t := range targets {
		want[t] = struct{}{}
	}
	extra := make(map[okf.ConceptID]struct{}, len(also))
	for _, a := range also {
		extra[a] = struct{}{}
	}
	isCandidate := func(e *graphEntry) bool {
		if _, ok := extra[e.id]; ok {
			return true
		}
		if _, ok := want[okf.ConceptID(e.facets.SupersededBy)]; ok && e.facets.SupersededBy != "" {
			return true
		}
		for _, l := range e.links {
			if _, ok := want[l]; ok {
				return true
			}
		}
		for _, p := range e.facets.Provenance {
			if _, ok := want[okf.ConceptID(p)]; ok {
				return true
			}
		}
		return false
	}
	for _, e := range view.entries {
		if !isCandidate(e) {
			continue
		}
		content, err := kb.ReadRaw(e.rel)
		if err != nil {
			continue
		}
		if err := fn(e.id, e.rel, content); err != nil {
			return err
		}
	}
	return nil
}

// WalkConceptPathsUnder is WalkConceptPaths restricted to the concept scope
// itself and the ones under it (id prefix scope + "/"). The candidates come from
// the cached link graph (D241) and only they are read, so a scoped listing
// costs its scope, not the KB. An empty scope walks everything.
func (kb *KB) WalkConceptPathsUnder(scope string, fn func(id okf.ConceptID, physicalPath, content string) error) error {
	if scope == "" {
		return kb.walkConceptPaths(fn)
	}
	view, err := kb.graphView()
	if err != nil {
		return err
	}
	for _, e := range view.entries {
		if id := string(e.id); id != scope && !strings.HasPrefix(id, scope+"/") {
			continue
		}
		content, err := kb.ReadRaw(e.rel)
		if err != nil {
			continue
		}
		if err := fn(e.id, e.rel, content); err != nil {
			return err
		}
	}
	return nil
}

// WalkConceptPathsIn is WalkConceptPaths restricted to the concepts whose id
// is in ids. The candidates come from the cached link graph (D241) and only
// they are read, each once, in walk order; one that vanished since is skipped.
func (kb *KB) WalkConceptPathsIn(ids map[string]bool, fn func(id okf.ConceptID, physicalPath, content string) error) error {
	view, err := kb.graphView()
	if err != nil {
		return err
	}
	for _, e := range view.entries {
		if !ids[string(e.id)] {
			continue
		}
		content, err := kb.ReadRaw(e.rel)
		if err != nil {
			continue
		}
		if err := fn(e.id, e.rel, content); err != nil {
			return err
		}
	}
	return nil
}

// ConceptIDsOnDisk is the id of every concept file present, readable or not:
// WalkConcepts skips a file it cannot read, so a caller that must tell a
// deleted concept from an unreadable one asks here.
func (kb *KB) ConceptIDsOnDisk() (map[okf.ConceptID]bool, error) {
	files, err := kb.conceptFiles()
	if err != nil {
		return nil, err
	}
	ids := make(map[okf.ConceptID]bool, len(files))
	for _, f := range files {
		ids[f.id] = true
	}
	return ids, nil
}

// walkConceptPaths is WalkConcepts' internal physical-path-aware variant.
// physicalPath is always the actual KB-relative Markdown path for id.
func (kb *KB) walkConceptPaths(fn func(id okf.ConceptID, physicalPath, content string) error) error {
	files, err := kb.conceptFiles()
	if err != nil {
		return err
	}
	for _, f := range files {
		content, err := kb.ReadRaw(f.rel)
		if err != nil {
			continue
		}
		if err := fn(f.id, f.rel, content); err != nil {
			return err
		}
	}
	return nil
}
