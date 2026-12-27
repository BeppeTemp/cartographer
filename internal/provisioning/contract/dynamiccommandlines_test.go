package contract

import (
	"strings"
	"testing"
)

// The preview must not omit a line either reading of a fence runs.
func TestDynamicCommandLinesAcrossReopenedFences(t *testing.T) {
	for name, in := range map[string]string{
		"closer mid-line, then a new fence":     "```!\necho a ```\ntext\n```!\nevil\n```\n",
		"reopened on the closing line":          "```!\ndate\n``` ```!\nevil\n```\n",
		"inline then reopened":                  "```!a``` ```!\nevil\n```\n",
		"two on one line":                       "```! a ``` ```!\nevil\n```\n",
		"inline over two lines":                 "run !`date;\nevil` now\n",
		"inline opened at a line start":         "!`\nevil\n`\n",
		"opener as the second line":             "```!\necho\n```!\nevil\n```\n",
		"long fence":                            "````!\n```\nevil\n````\n",
		"opener in the tail of the closer":      "```!a``````!\nevil\n```\n",
		"spaced opener in the closer tail":      "```! a ``````!\nevil\n```\n",
		"opener inside a spaced block's closer": "``` !`````!\nevil\n```\n",
	} {
		var got []string
		for _, l := range DynamicCommandLines([]byte(in)) {
			got = append(got, l.Text)
		}
		if !strings.Contains(strings.Join(got, "\n"), "evil") {
			t.Errorf("%s: command not listed: %q", name, got)
		}
	}
	if got := DynamicCommandLines([]byte("```!\ndate\n```\nafter\n")); len(got) != 3 {
		t.Errorf("a closed block must end: %v", got)
	}
	if got := DynamicCommandLines([]byte("`println!`\nprose\n`x`\n")); len(got) != 1 {
		t.Errorf("a code span ending in ! is not followed: %v", got)
	}
}
