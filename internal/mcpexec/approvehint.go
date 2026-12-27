package mcpexec

import (
	"fmt"
	"strings"
)

// approveCommand names the command that approves mcp/<slug>.json of kb, for an
// error message: the command only when both are plain words (a name comes from
// a KB and may hold what a shell reads), else a description of it.
func approveCommand(kb, slug string) string {
	if safeKB(kb) && SafeWord(slug) {
		return fmt.Sprintf("`cartographer approve mcp %s --kb %s`", slug, kb)
	}
	return "`cartographer approve mcp` (its name has characters a shell would read: no command is printed; see `cartographer approve --help`)"
}

// safeKB is SafeWord for a KB name, which may be <server>/<kb>.
func safeKB(kb string) bool {
	server, rest, qualified := strings.Cut(kb, "/")
	if qualified {
		return SafeWord(server) && SafeWord(rest)
	}
	return SafeWord(kb)
}
