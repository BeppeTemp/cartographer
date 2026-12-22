package core

import "strings"

// ToolName is the name a plugin's tool is served and called by:
// <plugin>_<tool> with hyphens turned into underscores (a client's tool names
// are identifiers). The bridge, the approval-time `tools` hint, `plugin
// validate`, the approval preview and the server that serves a server script's
// tools all use this one function, so the name a user reads is the name
// `cartographer call` takes. It lives in core because the server may not import
// internal/plugin (D1933).
func ToolName(plugin, tool string) string {
	return strings.ReplaceAll(plugin+"_"+tool, "-", "_")
}

// ArgumentNameRule says which names IsArgumentName takes.
const ArgumentNameRule = "an argument name, in the argument object and in the objects of its top-level lists, is written in lower case ASCII letters, digits and _"

// IsArgumentName reports whether a call can pass s as an argument name, or as a
// key of an object of a top-level list: the server refuses any other (D100015).
func IsArgumentName(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}
