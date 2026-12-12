package lint

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// mcpShellObservations is mcp_shell_command (R133a, D947): an mcp/<name>.json
// whose stdio command is a shell interpreter with a command-string flag. It
// is an observation, not a check: the descriptor still syncs and a maintainer
// may keep it after reading the approval line. A descriptor that does not
// parse is mcp_invalid's.
func mcpShellObservations(k *kb.KB) []Finding {
	entries, err := os.ReadDir(filepath.Join(k.Root, "mcp"))
	if err != nil {
		return nil
	}
	var found []Finding
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		rel := "mcp/" + e.Name()
		data, _, readErr := contract.ReadFileCapped(filepath.Join(k.Root, filepath.FromSlash(rel)))
		if readErr != nil {
			continue
		}
		spec, perr := contract.ParseMCPServerSpec(strings.TrimSuffix(e.Name(), ".json"), data)
		if perr != nil {
			continue
		}
		if interpreter, flag, ok := spec.ShellCommand(); ok {
			found = append(found, newObservation("mcp_shell_command", Finding{
				Path:     rel,
				Message:  fmt.Sprintf("command %s with %s starts a shell that runs a command string; the approval shows it on a `shell:` line", interpreter, flag),
				Artifact: true,
			}))
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	return found
}
