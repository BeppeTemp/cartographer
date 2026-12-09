package mcpexec

import (
	"fmt"
)

// approveCommand names the command that approves mcp/<slug>.json of kb, for an
// error message: the command only when both are plain words (a name comes from
// a KB and may hold what a shell reads), else a description of it.
func approveCommand(kb, slug string) string {
	if SafeWord(kb) && SafeWord(slug) {
		return fmt.Sprintf("`cartographer approve mcp %s --kb %s`", slug, kb)
	}
	return "`cartographer approve mcp` (its name has characters a shell would read: no command is printed; see `cartographer approve --help`)"
}
