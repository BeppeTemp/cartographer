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
// whose stdio command is a shell interpreter with a command-string flag, or a
// skill or agent whose frontmatter declares such an MCP server. It
// is an observation, not a check: the descriptor still syncs and a maintainer
// may keep it after reading the approval line. A descriptor that does not
// parse is mcp_invalid's.
func mcpShellObservations(k *kb.KB) []Finding {
	entries, _ := os.ReadDir(filepath.Join(k.Root, "mcp")) // none: a KB without descriptors still has frontmatter to read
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
	found = append(found, frontmatterShellObservations(k)...)
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	return found
}

// frontmatterShellObservations is the same observation for the MCP servers a
// skill (skills/<slug>/SKILL.md) or an agent (agents/<slug>.md) declares in
// its frontmatter: one item per file, naming every server that hits.
func frontmatterShellObservations(k *kb.KB) []Finding {
	var files []string
	if dirs, err := os.ReadDir(filepath.Join(k.Root, "skills")); err == nil {
		for _, d := range dirs {
			if d.IsDir() {
				files = append(files, "skills/"+d.Name()+"/SKILL.md")
			}
		}
	}
	if es, err := os.ReadDir(filepath.Join(k.Root, "agents")); err == nil {
		for _, e := range es {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
				files = append(files, "agents/"+e.Name())
			}
		}
	}
	var found []Finding
	for _, rel := range files {
		data, _, err := contract.ReadFileCapped(filepath.Join(k.Root, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		hits := contract.FrontmatterMCPShellCommands(data)
		if len(hits) == 0 {
			continue
		}
		var what []string
		for _, h := range hits {
			what = append(what, fmt.Sprintf("%s (%s %s)", h.Server, h.Interpreter, h.Flag))
		}
		found = append(found, newObservation("mcp_shell_command", Finding{
			Path:     rel,
			Message:  fmt.Sprintf("the frontmatter declares MCP server(s) that start a shell running a command string: %s; the approval shows each on a `shell:` line", strings.Join(what, ", ")),
			Artifact: true,
		}))
	}
	return found
}
