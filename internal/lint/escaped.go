package lint

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// escaped_newlines: a body that went through JSON twice is one line with the
// literal characters \n (and \") where the line breaks (and quotes) should be.
// The write gate takes no waiver, so the rule is a double-encoding signature,
// not the bare presence of "\n": a Windows path (C:\data\new), a UNC path, LaTeX
// (\nabla) or a regex explained in a multi-line page all carry the two
// characters and are not encoded twice.
//
// Known limit: text inside a code span or fence is left as written. A
// double-encoded body whose fence opens mid-line (``` after a literal \n) is
// masked by kb.MaskCodeSpans as an inline span, so its \n are neither reported
// nor unescaped.

// escapedNewlineMessage is constant on purpose: the write gate compares a
// finding by {path, check, message}, so a message with counts would turn a
// page that loses some hits into a new finding. The count is Finding.Count.
const escapedNewlineMessage = "the body looks JSON-encoded twice: line breaks appear as the characters \\n instead of real line breaks. Send real line breaks; write literal \\n text inside backticks; text inside code spans is left as written"

// escHit is one literal line break (\n or \r\n) outside code.
type escHit struct {
	start, end int
	startsLine bool
}

// backslashRun returns the end of the run of backslashes beginning at i.
func backslashRun(s string, i int) int {
	for i < len(s) && s[i] == '\\' {
		i++
	}
	return i
}

// escapedHits finds the literal \n and \r\n of the body outside code, whose
// backslash is not itself escaped.
func escapedHits(body, masked string) []escHit {
	var hits []escHit
	for i := 0; i < len(masked); i++ {
		if masked[i] != '\\' {
			continue
		}
		e := backslashRun(masked, i)
		odd := (e-i)%2 == 1
		switch {
		case odd && e < len(masked) && masked[e] == 'n':
			hits = append(hits, escHit{start: e - 1, end: e + 1})
		case odd && e+2 < len(masked) && masked[e] == 'r' && masked[e+1] == '\\' && masked[e+2] == 'n':
			hits = append(hits, escHit{start: e - 1, end: e + 3})
			e += 2 // the \n of a \r\n is part of this hit
		}
		i = e - 1
	}
	for j := range hits {
		hits[j].startsLine = startsLikeLine(body[hits[j].end:])
	}
	return hits
}

// startsLikeLine reports whether what follows a break looks like the start of
// a line: another break, a heading, a list marker or a capitalised sentence.
func startsLikeLine(rest string) bool {
	if rest == "" {
		return false
	}
	switch {
	case strings.HasPrefix(rest, `\n`), strings.HasPrefix(rest, `\r\n`),
		strings.HasPrefix(rest, "#"), strings.HasPrefix(rest, "- "), strings.HasPrefix(rest, "* "):
		return true
	}
	d := 0
	for d < len(rest) && rest[d] >= '0' && rest[d] <= '9' {
		d++
	}
	if d > 0 && strings.HasPrefix(rest[d:], ". ") {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return unicode.IsUpper(r)
}

// escapedSignature returns the hits when the body carries the double-encoding
// signature: at least 2 hits, more hits than real line breaks (a trailing one
// not counted), and at least one hit that starts a line.
func escapedSignature(body string) ([]escHit, bool) {
	if !strings.Contains(body, `\`) {
		return nil, false
	}
	hits := escapedHits(body, kb.MaskCodeSpans(body))
	if len(hits) < 2 {
		return nil, false
	}
	if len(hits) <= strings.Count(strings.TrimSuffix(body, "\n"), "\n") {
		return nil, false
	}
	for _, h := range hits {
		if h.startsLine {
			return hits, true
		}
	}
	return nil, false
}

// HasEscapedBreak reports whether text carries a literal \n or \r\n outside
// code spans. A repair that overwrites a line asks it of the line first: one
// escape is under the escaped_newlines signature, but the text after it may
// be a paragraph the overwrite would lose.
func HasEscapedBreak(text string) bool {
	return strings.Contains(text, `\`) && len(escapedHits(text, kb.MaskCodeSpans(text))) > 0
}

// escapedNewlineFindings reports, once per page, a body that carries the
// double-encoding signature. The fix carries no copy of the body.
func escapedNewlineFindings(relPath, body string) []Finding {
	hits, ok := escapedSignature(body)
	if !ok {
		return nil
	}
	return []Finding{newFinding("escaped_newlines", Finding{
		Path:    relPath,
		Message: escapedNewlineMessage,
		Count:   len(hits),
		Fix:     &Fix{Kind: FixUnescapeNewlines, Field: "body"},
	})}
}

// UnescapeNewlines turns the literal \n and \r\n of the body outside code into
// real line breaks, and \" into " when at least one break was found. It reports
// false, with the body unchanged, when there is none (idempotent). It does not
// judge the signature: callers act on a finding.
func UnescapeNewlines(body string) (string, bool) {
	if !strings.Contains(body, `\`) {
		return body, false
	}
	masked := kb.MaskCodeSpans(body)
	hits := escapedHits(body, masked)
	if len(hits) == 0 {
		return body, false
	}
	type cut struct {
		start, end int
		to         string
	}
	cuts := make([]cut, 0, len(hits))
	for _, h := range hits {
		cuts = append(cuts, cut{h.start, h.end, "\n"})
	}
	for i := 0; i < len(masked); i++ {
		if masked[i] != '\\' {
			continue
		}
		e := backslashRun(masked, i)
		if (e-i)%2 == 1 && e < len(masked) && masked[e] == '"' {
			cuts = append(cuts, cut{e - 1, e + 1, `"`})
		}
		i = e - 1
	}
	// Merge the two lists in byte order: O(n log n), the sort is stable.
	sort.SliceStable(cuts, func(a, b int) bool { return cuts[a].start < cuts[b].start })
	var sb strings.Builder
	last := 0
	for _, c := range cuts {
		sb.WriteString(body[last:c.start])
		sb.WriteString(c.to)
		last = c.end
	}
	sb.WriteString(body[last:])
	return sb.String(), true
}
