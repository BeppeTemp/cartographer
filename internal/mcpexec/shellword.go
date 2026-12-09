package mcpexec

import "regexp"

var plainWord = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// SafeWord decides whether a name that came from a KB is a plain word, the only
// kind a printed, paste-ready command may carry unquoted. It reports whether s is
// made only of letters, digits, '.', '_' and '-' and does not start with '-' (a
// shell would pass it on as an option).
func SafeWord(s string) bool {
	return plainWord.MatchString(s) && s[0] != '-'
}

var plainKey = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)

// SafeKey is SafeWord for a placeholder key such as "path:data" or "repo:org/x":
// it also allows ':' and '/'.
func SafeKey(s string) bool {
	return plainKey.MatchString(s) && s[0] != '-'
}
