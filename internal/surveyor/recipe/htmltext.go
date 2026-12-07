package recipe

import (
	"html"
	"regexp"
	"strings"
)

var (
	reDropBlocks = regexp.MustCompile(`(?is)<(script|style|head)\b.*?</(script|style|head)>`)
	reTags       = regexp.MustCompile(`(?s)<[^>]*>`)
)

// HTMLText strips the tags of a page with the standard library only: the text
// the unit executor reads, and the text whose hash is the revision of a page
// that has no validator (a nonce in a script or an attribute is not content).
func HTMLText(s string) string {
	s = reTags.ReplaceAllString(reDropBlocks.ReplaceAllString(s, " "), "\n")
	var lines []string
	for _, l := range strings.Split(html.UnescapeString(s), "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}
