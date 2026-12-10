package mcpserver

import "github.com/BeppeTemp/cartographer/internal/client"

// readOnlyToolNames is the list of tool names that never mutate KB content and
// are therefore safe to call with a read-only ("kb:<name>:r") scope token. The
// source of truth is client.ReadOnlyToolNames (internal/client/readonly.go: a
// tool author adds the name there); this is an alias of it. It must be kept in sync with the ReadOnly field set on each
// tool's Tool{} literal in tools_*.go — TestReadOnlyToolsGolden (httpserver_auth_test.go)
// builds a real registry via RegisterKBTools and fails if the two diverge.

var readOnlyToolNames = client.ReadOnlyToolNames

// ToolRequiresWrite reports whether calling the named tool requires write
// access to the KB. Fail-closed: unknown tool names require write.
func ToolRequiresWrite(name string) bool {
	return client.ToolRequiresWrite(name)
}

// toolShape is what the dispatch gates need to know of a tool: whether calling
// it writes, and its authorization class.
type toolShape struct {
	write bool
	class string
}

// coreToolShape is the shape of a tool by its name alone, the static table. It
// is for the callers that run only core tools (the git wrapper, the two-KB
// move); anything that can see a plugin tool asks Server.toolShape.
func coreToolShape(name string) toolShape {
	return toolShape{write: ToolRequiresWrite(name), class: resourceClassForTool(name)}
}

// toolShape is the shape of a registered tool: a plugin's tool answers from its
// registration (a whole-KB tool that writes exactly when it was registered
// writes=True), any other name from the static table. Every dispatch gate asks
// here (or coreToolShape), so a plugin tool is never classified by its name,
// which the table reads as an unknown write (fail-closed).
func (s *Server) toolShape(name string) toolShape {
	s.mu.Lock()
	t := s.tools[name]
	s.mu.Unlock()
	if t != nil && t.Plugin != "" {
		return toolShape{write: !t.ReadOnly, class: resourceWhole}
	}
	return coreToolShape(name)
}

// toolWrites reports whether calling the named tool requires write access.
func (s *Server) toolWrites(name string) bool { return s.toolShape(name).write }
