package okf

import (
	"regexp"
	"strings"
)

// LineKind says what a body line is with respect to fenced code blocks.
type LineKind uint8

const (
	LineText       LineKind = iota // outside any fence
	LineFenceOpen                  // the opening fence line
	LineFenceBody                  // inside a fence
	LineFenceClose                 // the closing fence line
)

// fenceRe matches an opening or closing code fence: three or more backticks or
// tildes at the start of a line, after optional indentation.
var fenceRe = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})")

// FenceKinds classifies every line of body (split on "\n", so the index is
// the one strings.Split gives) by the ONE fence rule of the repository: a
// fence opens with three or more backticks or tildes at the start of a line
// after optional indentation, and closes with a run of the same character at
// least as long; an unclosed fence runs to the end of the body. Heading
// parsing (ListHeadings, ExtractSection, SectionHashes), link masking and the
// lint checks all go through it, so two of them cannot disagree about the same
// block (a four-backtick fence holding a three-backtick line is one block).
func FenceKinds(body string) []LineKind {
	return FenceKindsOf(strings.Split(body, "\n"))
}

// FenceKindsOf is FenceKinds over lines already split.
func FenceKindsOf(lines []string) []LineKind {
	kinds := make([]LineKind, len(lines))
	var fence string // the open fence's delimiter run, empty when outside
	for i, line := range lines {
		var m []string
		if strings.ContainsAny(line, "`~") {
			m = fenceRe.FindStringSubmatch(line)
		}
		if fence == "" {
			if m != nil {
				fence = m[1]
				kinds[i] = LineFenceOpen
			}
			continue
		}
		kinds[i] = LineFenceBody
		if m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence) {
			kinds[i] = LineFenceClose
			fence = ""
		}
	}
	return kinds
}
