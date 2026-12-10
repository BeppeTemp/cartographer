package plugin

import "github.com/BeppeTemp/cartographer/internal/plugin/core"

// ToolName is core.ToolName: the name a plugin's tool is served and called by.
func ToolName(plugin, tool string) string { return core.ToolName(plugin, tool) }
