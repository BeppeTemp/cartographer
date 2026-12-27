package synthesis

import (
	"regexp"
	"strings"
)

// missingConcept is the whole of an admin's concept_read of a missing page.
var missingConcept = regexp.MustCompile(`^concept_read "[^\n]*": concept not found: [^\n]*\.md$`)

// NotFound reports whether text, the tool error of a call of tool, is the
// server saying there is nothing to read. It is the one test of the Surveyor,
// declared here because this package cannot import package surveyor.
//
// The server words a missing concept in two ways, by who asks: an admin reads
// the cause, any other token a bare "not found" that also covers a page it may
// not see (the server refuses the write of one). A KB without a log answers
// every token alike, so a bare "not found" from log_tail is not that answer:
// reading it as an empty log would reset the budget. Whole texts only: anything
// else is a failure, and a caller does not act on it.
func NotFound(tool, text string) bool {
	text = strings.TrimSpace(text)
	switch tool {
	case "concept_read":
		return text == "not found" || missingConcept.MatchString(text)
	case "log_tail":
		return text == "log_tail: concept not found: log.md"
	}
	return false
}
