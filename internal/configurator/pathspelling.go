package configurator

import (
	"fmt"
	"strings"
)

// Every denied or protected name is ASCII, and a file system with full case
// folding (APFS) reads exactly these characters as plain ASCII letters beyond
// upper and lower case. The table is closed: Unicode does not change the
// folding of an assigned character. Keep the \u escapes, an editor may
// normalise the characters. ß and ẞ (the first two) are ordinary letters of
// German: they are compared as "ss" and never refused.
var oddLetters = map[rune]string{
	'\u00df': "ss", '\u1e9e': "ss",
	'\u017f': "s", '\u212a': "k",
	'\ufb00': "ff", '\ufb01': "fi", '\ufb02': "fl", '\ufb03': "ffi", '\ufb04': "ffl", '\ufb05': "st", '\ufb06': "st",
}

// SpellOut writes the odd letters of s as the plain ones, keeping the case of
// everything else: what a comparison that keeps the case on Linux uses.
func SpellOut(s string) string {
	if !strings.ContainsFunc(s, isOddLetter) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if plain, ok := oddLetters[r]; ok {
			b.WriteString(plain)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isOddLetter(r rune) bool { return oddLetters[r] != "" }

// FoldSegment is the form of a path segment (or of a whole path) under which it
// is compared with a denied or protected name: lower case, odd letters spelled
// out. strings.ToLower comes second: it keeps U+017F and turns U+1E9E into ß.
func FoldSegment(s string) string { return strings.ToLower(SpellOut(s)) }

// SameSegment reports whether a file system may read a and b as one name.
func SameSegment(a, b string) bool {
	return FoldSegment(a) == FoldSegment(b) || strings.EqualFold(a, b)
}

// HasPrefixFold reports whether segs starts with prefix, segment by segment
// under SameSegment.
func HasPrefixFold(segs, prefix []string) bool {
	if len(segs) < len(prefix) {
		return false
	}
	for i, p := range prefix {
		if !SameSegment(segs[i], p) {
			return false
		}
	}
	return true
}

// SpellingProblem is why a segment a plugin wrote or a glob met is refused for
// its spelling, "" when it is not: an odd letter other than ß and ẞ, which
// nobody needs in a path and the person who approves cannot tell from plain
// letters. Never ask it of the part of a path that comes from the user's own
// environment (home, a redirected anchor): that part is only compared.
func SpellingProblem(seg string) string {
	for _, r := range seg {
		if plain := oddLetters[r]; plain != "" && r != '\u00df' && r != '\u1e9e' {
			return fmt.Sprintf(`has \u%04x in a segment: a file system may read it as %q, so write %q`, r, plain, plain)
		}
	}
	return ""
}

// EscapeSpelling is s with each odd letter written as its \u escape, so a
// reader can tell it from plain letters.
func EscapeSpelling(s string) string {
	if !strings.ContainsFunc(s, isOddLetter) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isOddLetter(r) {
			fmt.Fprintf(&b, `\u%04x`, r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
