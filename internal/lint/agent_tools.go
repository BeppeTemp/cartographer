package lint

import (
	"fmt"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// agentToolsObservations is the `agent_tools_foreign_vocabulary` detector: the
// top-level `tools` of an agent is Claude Code's allow-list, so an entry that
// belongs to another client's vocabulary is a list written for the wrong
// client. It is an observation (D947): the agent may target only that client.
// One item per agent, naming each entry and its client.
func agentToolsObservations(k *kb.KB) []Finding {
	var found []Finding
	for _, name := range kbAgentNames(k) {
		rel := "agents/" + name + ".md"
		data, ok := readKBArtifactFile(k, rel)
		if !ok {
			continue
		}
		fmRaw, _, _ := okf.SplitFrontmatter(string(data))
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil || fm == nil {
			continue
		}
		foreign := contract.ForeignToolNames(fm)
		if len(foreign) == 0 {
			continue
		}
		parts := make([]string, len(foreign))
		for i, f := range foreign {
			parts[i] = fmt.Sprintf("%s (%s)", f.Name, strings.Join(f.Clients, ", "))
		}
		found = append(found, newObservation("agent_tools_foreign_vocabulary", Finding{
			Path:     rel,
			Message:  fmt.Sprintf("tools names %s, which is another client's vocabulary: Claude Code enforces this list and does not know those names", strings.Join(parts, "; ")),
			Artifact: true,
		}))
	}
	return found
}
