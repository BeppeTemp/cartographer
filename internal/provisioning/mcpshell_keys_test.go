package provisioning_test

import (
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// AC-secrets-run-7: the key list of contract.FrontmatterMCPServerKeys (the
// server cannot import this package) is the MCP half of what the approval gate
// reads: each key gates a frontmatter, in any case, and a near miss does not.
func TestFrontmatterMCPServerKeysMatchTheGate(t *testing.T) {
	t.Parallel()
	declares := func(key string) bool {
		return provisioning.FrontmatterDeclaresCommands([]byte("---\nname: x\ndescription: d\n" + key + ":\n  s:\n    command: srv\n---\nbody\n"))
	}
	for _, k := range contract.FrontmatterMCPServerKeys {
		if !declares(k) {
			t.Errorf("the gate does not read %q", k)
		}
	}
	if !declares("hooks") {
		t.Error("the gate stopped reading hooks: the comparison is stale")
	}
	for _, k := range []string{"mcpserver", "mcp servers", "servers", "mcp_server"} {
		if declares(k) {
			t.Errorf("the gate reads %q, which the key list lacks", k)
		}
	}
}
