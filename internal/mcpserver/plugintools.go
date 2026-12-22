package mcpserver

// The tools of a plugin's server script, served on the KBs of the plugin's pin.
// They are whole-KB tools for authorization, read-only exactly when the script
// registered them writes=False (Server.toolShape), and their kb.call is the
// caller's own dispatch on the KB they were called on.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// PluginKB is what a plugin tool's script reaches through kb.call: the KB the
// tool was called on, through that KB's own Server.callTool. It has the shape of
// starcore.KBCaller, which the host that runs the script takes.
type PluginKB interface {
	// Call runs a core tool of the KB as the caller of the plugin tool and
	// returns the text of its result; a tool that answers with an error
	// returns it as the error.
	Call(ctx context.Context, tool string, args map[string]any) (string, error)
	// ReadOnly reports whether the tool is annotated read-only; unknown is false.
	ReadOnly(ctx context.Context, tool string) (bool, error)
}

// PluginInternalError is the error Run returns for a failure that is the
// host's, not the script's: it is shown as an internal error, not as the
// script's own message.
type PluginInternalError struct{ Msg string }

func (e *PluginInternalError) Error() string { return e.Msg }

// PluginTool is one tool a plugin's server script registered, ready to serve.
type PluginTool struct {
	Plugin      string // the plugin's name
	Version     string // its version, reported by kb_status
	Name        string // the name the script registered, as local to the plugin
	Description string
	Params      json.RawMessage // the object schema of the arguments
	Writes      bool
	// Atlas: the plugin's Atlas page may call the tool (registered atlas=True, never with Writes).
	Atlas bool
	// Run calls the script with the arguments of the request and the KB the
	// call is on, and returns the text of the result. An error is shown to the
	// caller as the tool's error; a *PluginInternalError as an internal error.
	Run func(ctx context.Context, args json.RawMessage, kb PluginKB) (string, error)
}

// PluginInfo is a plugin serving tools on a KB, as kb_status reports it.
type PluginInfo struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	Tools   []string `json:"tools"`
}

// pluginsOnKB groups the tools served on a KB by plugin, sorted by name; nil
// when there are none, so kb_status omits the field.
func pluginsOnKB(tools []PluginTool) []PluginInfo {
	var out []PluginInfo
	for _, t := range tools {
		i := slices.IndexFunc(out, func(p PluginInfo) bool { return p.Name == t.Plugin })
		if i < 0 {
			out = append(out, PluginInfo{Name: t.Plugin, Version: t.Version})
			i = len(out) - 1
		}
		out[i].Tools = append(out[i].Tools, t.ServedName())
	}
	slices.SortFunc(out, func(a, b PluginInfo) int { return strings.Compare(a.Name, b.Name) })
	for _, p := range out {
		slices.Sort(p.Tools)
	}
	return out
}

// ServedName is the name the tool is called by.
func (t PluginTool) ServedName() string { return core.ToolName(t.Plugin, t.Name) }

// RegisterPluginTools registers the tools on the server of one KB. They do not
// go through RegisterKBTools' registry (a name outside the static table would
// panic there): the class and the write flag are the tool's own.
func RegisterPluginTools(s *Server, k *kb.KB, tools []PluginTool) {
	for _, t := range tools {
		t := t
		desc := "[plugin " + t.Plugin + "] " + t.Description
		s.RegisterTool(Tool{
			Name:          t.ServedName(),
			Description:   desc,
			ResourceClass: resourceWhole,
			ReadOnly:      !t.Writes,
			Plugin:        t.Plugin,
			Atlas:         t.Atlas,
			InputSchema:   t.Params,
			Handler: func(ctx context.Context, args json.RawMessage) (ToolResult, error) {
				text, err := t.Run(ctx, args, pluginKB{s: s, name: s.kbLabel(k)})
				var internal *PluginInternalError
				switch {
				case errors.As(err, &internal):
					return ToolResult{}, err
				case err != nil:
					return errorResult(err.Error()), nil
				}
				return textResult(text), nil
			},
		})
	}
}

// kbLabel is the name the KB is called by in a request: the mount name.
func (s *Server) kbLabel(k *kb.KB) string {
	if n := s.PolicyKB(); n != "" {
		return n
	}
	return kbName(k)
}

// scriptCallKey marks the context of a call a plugin script makes (kb.call).
type scriptCallKey struct{}

// pluginKB is the adapter of kb.call: the target KB's own callTool.
type pluginKB struct {
	s    *Server
	name string
}

func (a pluginKB) Call(ctx context.Context, tool string, args map[string]any) (string, error) {
	if t := a.tool(tool); t != nil && t.Plugin != "" {
		// Also what keeps a call from waiting on the slot it holds.
		return "", errPluginTool(tool)
	}
	// A script never reaches a tool that returns secret values (the class:
	// secretTools, and service_get with resolve_secrets), whatever its caller
	// may do: a plugin is code the operator approved for the KB's content, and
	// a secret value returned to it could leave through its network access.
	if secretTools[tool] {
		return "", fmt.Errorf("%s is a secrets tool; a script never calls it", tool)
	}
	if tool == "service_get" {
		// The tool's own decode decides, so a spelling it accepts is seen here.
		raw, err := json.Marshal(args)
		if err != nil {
			return "", err
		}
		p, err := decodeServiceGetArgs(raw)
		if err != nil || p.ResolveSecrets {
			return "", fmt.Errorf("service_get with resolve_secrets is a secrets tool (or its arguments do not decode); a script never calls it")
		}
	}
	// The script may name this KB (a routed tool takes `kb`) and no other.
	if v, ok := args["kb"]; ok {
		if n, _ := v.(string); n != a.name {
			return "", fmt.Errorf("argument kb names a KB that is not the KB of this call (%s)", a.name)
		}
		args = withoutKey(args, "kb")
	}
	if err := client.CheckKBArgs(args, []string{a.name}, false); err != nil {
		return "", err
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	// A script decodes the result as JSON: no notice meant for an agent (the
	// doctor nudge) is appended to it, and the session's window is left for the
	// agent that will read one.
	res := a.s.callTool(context.WithValue(ctx, scriptCallKey{}, true), tool, raw)
	if res.IsError {
		var text strings.Builder
		for _, b := range res.Content {
			text.WriteString(b.Text)
		}
		return "", errors.New(text.String())
	}
	// The first block is the tool's result; the blocks after it are notes to an
	// agent (the sync state, an ignored author header) that would make the whole
	// no longer JSON.
	if len(res.Content) == 0 {
		return "", nil
	}
	return res.Content[0].Text, nil
}

func (a pluginKB) ReadOnly(_ context.Context, tool string) (bool, error) {
	t := a.tool(tool)
	if t != nil && t.Plugin != "" {
		// The runtime asks this before Call on a read-only tool or session: say
		// the plugin case here, or the script reads "not a read-only tool" for a
		// name Call would refuse for a different reason.
		return false, errPluginTool(tool)
	}
	return t != nil && t.ReadOnly, nil
}

func (a pluginKB) tool(name string) *Tool {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	return a.s.tools[name]
}

func errPluginTool(tool string) error {
	return fmt.Errorf("%s is served by a plugin; a script calls core tools only", tool)
}

func withoutKey(m map[string]any, key string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != key {
			out[k] = v
		}
	}
	return out
}
