package provisioning

import (
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// AC-plugin-path-spellings-4: the checks refuse on their own, without the
// parser before them.
func TestPluginChecksReadOtherSpellings(t *testing.T) {
	cell := func(dir ...string) map[string]contract.Destination {
		return map[string]contract.Destination{"skill": {Dir: dir}}
	}
	for _, dir := range [][]string{{".\u00dfh", "skills"}, {".\u212airo", "skills"}} {
		if checkGlobalCells("p", cell(dir...)) == nil {
			t.Errorf("global cell %q accepted", dir)
		}
	}
	if checkProjectCells("p", cell(".hu\u017fky", "x")) == nil {
		t.Error("project cell accepted")
	}
	for _, file := range [][]string{{".\u00dfh", "a", "mcp.json"}, {".\u212airo", "settings", "mcp.json"}} {
		if configurator.CheckPluginMCPPaths("p", file, nil) == nil {
			t.Errorf("mcp.config %q accepted", file)
		}
		if configurator.CheckPluginMCPPaths("p", []string{".acme", "mcp.json"}, [][]string{file}) == nil {
			t.Errorf("mcp.stale %q accepted", file)
		}
	}
}
