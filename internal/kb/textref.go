package kb

import (
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// TextRef is a hand-written "<name>:<id>" reference to a page of another KB,
// as opposed to the [[kb:<name>/<id>]] link: invisible to the graph until it
// is turned into one (kb_repair, check kb_text_cross_ref). Text is the token
// as written, a ".md" suffix included; KB is the name as written.
type TextRef struct {
	KB   string
	ID   okf.ConceptID
	Text string
}

// textRefSpan is one token found in a body, with its byte range.
type textRefSpan struct {
	start, end int
	ref        TextRef
}

// textRefIDStop ends the id candidate after a colon: whitespace is checked
// apart. Trailing punctuation inside the run is trimmed by textRefTrim.
const textRefIDStop = "[]()<>\"'`|*\\,;:"

// textRefTrim is the sentence punctuation that is never the end of an id.
const textRefTrim = ".,;:)!?/"

// scanTextRefs is the one scanner of ExtractTextRefs and RewriteTextRef: they
// must not diverge (a rewrite of a token the extractor did not list would
// touch text the lint never judged; TestRewriteTextRef_MatchesExtract).
//
// A token is "<name>:<id>" read on the code-masked body: name matches
// kbNameRe and is not the scheme "kb"; id is the run after the colon with
// trailing punctuation and a ".md" suffix left out, and a valid concept id.
// It starts at the beginning of the text or after a character that is not a
// letter, digit, "_", "-", ".", "/", "@" or ":", and is not followed by "//"
// (a URL). A token inside a wiki-link or a markdown link (text or target) is
// skipped. It does not look at mounts.
func scanTextRefs(body string) []textRefSpan {
	if !strings.Contains(body, ":") {
		return nil
	}
	masked := MaskCodeSpans(body)
	var spans [][2]int
	for _, m := range wikiLinkRe.FindAllStringIndex(masked, -1) {
		spans = append(spans, [2]int{m[0], m[1]})
	}
	for _, m := range mdLinkRe.FindAllStringIndex(masked, -1) {
		spans = append(spans, [2]int{m[0], m[1]})
	}
	// Merged into disjoint sorted ranges, so inSkip is a binary search: a linear
	// scan per colon is quadratic on a large body (TestScanTextRefsIsLinear).
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	var skip [][2]int
	for _, r := range spans {
		if n := len(skip); n > 0 && r[0] <= skip[n-1][1] {
			skip[n-1][1] = max(skip[n-1][1], r[1])
		} else {
			skip = append(skip, r)
		}
	}
	inSkip := func(p int) bool {
		i := sort.Search(len(skip), func(i int) bool { return skip[i][1] > p })
		return i < len(skip) && skip[i][0] <= p
	}
	var out []textRefSpan
	for i := 0; i < len(masked); i++ {
		if masked[i] != ':' {
			continue
		}
		start := i
		for start > 0 && isNameByte(masked[start-1]) {
			start--
		}
		name := masked[start:i]
		if name == "" || name == "kb" || !kbNameRe.MatchString(name) || inSkip(i) {
			continue
		}
		if start > 0 {
			r, _ := utf8.DecodeLastRuneInString(masked[:start])
			if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-./@:", r) {
				continue
			}
		}
		end := i + 1
		for end < len(masked) && !isIDStop(masked[end]) {
			end++
		}
		cand := masked[i+1 : end]
		cand = strings.TrimRight(strings.TrimSuffix(strings.TrimRight(cand, textRefTrim), ".md"), textRefTrim)
		if cand == "" || okf.ValidateID(cand) != nil {
			continue
		}
		tokEnd := i + 1 + len(cand)
		if strings.HasPrefix(masked[tokEnd:], ".md") {
			tokEnd += len(".md")
		}
		if strings.HasPrefix(masked[tokEnd:], "//") || inSkip(tokEnd-1) {
			continue
		}
		out = append(out, textRefSpan{start, tokEnd, TextRef{KB: name, ID: okf.ConceptID(cand), Text: body[start:tokEnd]}})
		i = tokEnd - 1
	}
	return out
}

func isNameByte(c byte) bool {
	return c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isIDStop(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || strings.IndexByte(textRefIDStop, c) >= 0
}

// ExtractTextRefs lists the "<name>:<id>" tokens of a body outside code,
// wiki-links, markdown links and longer tokens or URLs, once each by Text, in
// order of appearance. It shares its scanner with RewriteTextRef (see
// scanTextRefs) and, like ExtractCrossLinks, reads no mounts: whether the name
// is a KB and the page exists is the lint's question.
func ExtractTextRefs(body string) []TextRef {
	var out []TextRef
	seen := map[string]bool{}
	for _, s := range scanTextRefs(body) {
		if !seen[s.ref.Text] {
			seen[s.ref.Text] = true
			out = append(out, s.ref)
		}
	}
	return out
}

// RewriteTextRef replaces every token ExtractTextRefs lists with Text equal to
// text by link, and nothing else: every other byte of body is kept. Idempotent
// when link is a wiki-link (the scanner skips it). Same scanner as
// ExtractTextRefs: they must not diverge.
func RewriteTextRef(body, text, link string) string {
	var edits []spanEdit
	for _, s := range scanTextRefs(body) {
		if s.ref.Text == text {
			edits = append(edits, spanEdit{s.start, s.end, link})
		}
	}
	out, _ := applySpanEdits(body, edits)
	return out
}

// TextRefs returns, per concept, the text references of its body, from the
// current view. The map is shared: never mutate it.
func (kb *KB) TextRefs() (map[okf.ConceptID][]TextRef, error) {
	return kb.TextRefsWithin(0)
}

// TextRefsWithin is TextRefs for a poller (see CrossLinksWithin).
func (kb *KB) TextRefsWithin(maxAge time.Duration) (map[okf.ConceptID][]TextRef, error) {
	v, err := kb.graphViewWithin(maxAge)
	if err != nil {
		return nil, err
	}
	return v.textRefs, nil
}
