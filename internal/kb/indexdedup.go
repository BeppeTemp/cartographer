package kb

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strings"
)

// entryStartRe matches a list item up to the "[" of the link it opens with.
var entryStartRe = regexp.MustCompile(`^[ \t]*(?:[-*+]|[0-9]{1,9}[.)])[ \t]+(?:\[[ xX]\][ \t]+)?[*_]{0,3}\[`)

var (
	// htmlCommentRe matches an HTML comment; an unclosed one runs to the end.
	htmlCommentRe = regexp.MustCompile(`(?s)<!--.*?(?:-->|\z)`)
	// ownBlockRe matches a line that does not go on with the entry above it.
	ownBlockRe   = regexp.MustCompile(`^(?:#{1,6}(?:[ \t\r]|$)|[ \t]*(?:[-*+]|[0-9]{1,9}[.)])(?:[ \t\r]|$))`)
	nonNewlineRe = regexp.MustCompile(`[^\n]`)
)

// indexEntry is a line of a curated index that lists one page: a list item that
// opens with its only link, to a concept of this KB.
type indexEntry struct {
	line    int    // index in the content's lines
	page    string // concept ID, with the link's "#section"
	text    string // the line without trailing blanks
	raw     string
	heading string
	wrapped bool // other lines may go on with it
}

// indexEntries reads the entries of an index; indexPath is relative to the data
// root. Frontmatter, code and HTML comments hold none.
func (k *KB) indexEntries(content, indexPath string) []indexEntry {
	lines := strings.Split(content, "\n")
	first := 0
	if strings.TrimRight(lines[0], "\r") == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimRight(lines[i], "\r") == "---" {
				first = i + 1
				break
			}
		}
	}
	body := htmlCommentRe.ReplaceAllStringFunc(MaskCodeSpans(strings.Join(lines[first:], "\n")), func(c string) string {
		return nonNewlineRe.ReplaceAllString(c, " ")
	})
	indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }
	var out []indexEntry
	heading := ""
	// wrapped: the next line is plain text, or the next non-blank one is indented
	// under the entry.
	wrapped := func(i int) bool {
		for j := i + 1; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) != "" {
				return indent(lines[j]) > indent(lines[i]) || j == i+1 && !ownBlockRe.MatchString(lines[j])
			}
		}
		return false
	}
	for i, m := range strings.Split(body, "\n") {
		line := strings.TrimRight(lines[first+i], " \t\r")
		if strings.HasPrefix(m, "#") {
			heading = line
			continue
		}
		start := entryStartRe.FindStringIndex(m)
		if start == nil {
			continue
		}
		md := mdLinkRe.FindAllStringSubmatchIndex(m, -1)
		wiki := wikiLinkRe.FindAllStringSubmatchIndex(m, -1)
		var id, section string
		var ok bool
		// "[[id]]" is no markdown link: it has no "(href)" after the label.
		switch open := start[1] - 1; {
		case len(md) == 1 && len(wiki) == 0 && md[0][0] == open:
			raw := m[md[0][4]:md[0][5]]
			from, to := linkDest(raw)
			href := raw[from:to]
			id, ok = mdLinkTarget(path.Dir(indexPath), href, k.AssetExists)
			if _, after, found := strings.Cut(href, "#"); found {
				section = "#" + after
			}
		case len(wiki) == 1 && len(md) == 0 && wiki[0][0] == open:
			id, ok = wikiLinkTarget(m[wiki[0][2]:wiki[0][3]])
			if wiki[0][4] >= 0 {
				section = m[wiki[0][4]:wiki[0][5]]
			}
		}
		if !ok {
			continue
		}
		out = append(out, indexEntry{
			line:    first + i,
			page:    strings.TrimSuffix(id, "/index") + section,
			text:    line,
			raw:     lines[first+i],
			heading: heading,
			wrapped: wrapped(first + i),
		})
	}
	return out
}

// oneLinePerPage takes off the union of two versions of a curated index the
// entries the union itself doubled (#2939). A page that a side or the base
// lists more than once, or with a wrapped entry, is left as the union wrote it:
// nothing tells which listing a line stands for, or whose continuation it got.
// The entry that stays depends on the lines alone, never on which side is
// local, so two servers reconciling the same pair agree: one the merge base has
// not, then the longer line, then the first in byte order (of the line, of its
// heading, of the line with its trailing blanks). left are the removed lines
// whose text the kept line has not.
func (k *KB) oneLinePerPage(union, base, ours, theirs, indexPath string) (out string, left []string) {
	several, inBase := map[string]bool{}, map[string]bool{}
	for _, content := range []string{base, ours, theirs} {
		seen := map[string]bool{}
		for _, e := range k.indexEntries(content, indexPath) {
			several[e.page] = several[e.page] || seen[e.page]
			seen[e.page] = true
		}
	}
	for _, e := range k.indexEntries(base, indexPath) {
		inBase[e.text] = true
	}
	byPage := map[string][]indexEntry{}
	var pages []string
	for _, e := range k.indexEntries(union, indexPath) {
		if byPage[e.page] == nil {
			pages = append(pages, e.page)
		}
		byPage[e.page] = append(byPage[e.page], e)
	}
	bit := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	drop := map[int]bool{}
	for _, page := range pages {
		entries := byPage[page]
		if several[page] || slices.ContainsFunc(entries, func(e indexEntry) bool { return e.wrapped }) {
			continue
		}
		best := slices.MinFunc(entries, func(a, b indexEntry) int {
			return cmp.Or(
				cmp.Compare(bit(inBase[a.text]), bit(inBase[b.text])),
				cmp.Compare(len(b.text), len(a.text)),
				strings.Compare(a.text, b.text),
				strings.Compare(a.heading, b.heading),
				strings.Compare(a.raw, b.raw),
			)
		})
		for _, e := range entries {
			if e.line == best.line {
				continue
			}
			drop[e.line] = true
			if e.text != best.text {
				left = append(left, e.text)
			}
		}
	}
	if len(drop) == 0 {
		return union, nil
	}
	var kept []string
	for i, line := range strings.Split(union, "\n") {
		if !drop[i] {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n"), left
}
