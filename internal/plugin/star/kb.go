package star

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
)

// KBCaller is what kb.call reaches; it lives in starcore, the server uses it too.
type KBCaller = starcore.KBCaller

// ToolClient is the part of client.MCPClient that MCPKB uses.
type ToolClient interface {
	CallContext(ctx context.Context, tool string, args any) (json.RawMessage, error)
	ListToolsContext(ctx context.Context) ([]client.ToolInfo, error)
}

// toolsTTL is how long the read-only classification is trusted: a bridge lives
// as long as its session, and the server's tools can change under it.
const toolsTTL = 5 * time.Minute

// toolsMinRefresh bounds the refetch for an unknown name, so a script cannot
// turn a loop of made-up names into a request each.
const toolsMinRefresh = 5 * time.Second

// MCPKB is the KBCaller over an MCP client: both surfaces build it, so the
// read-only decision (the server's tools/list annotation, kept for toolsTTL)
// exists once. The script passes `kb` itself, as every routed tool requires; it
// is not restricted here, the server's token scopes and session KB set are.
type MCPKB struct {
	c   ToolClient
	now func() time.Time // a seam of tests

	mu      sync.Mutex
	tools   map[string]bool // name -> read-only; nil until fetched
	fetched time.Time
}

func NewMCPKB(c ToolClient) *MCPKB { return &MCPKB{c: c, now: time.Now} }

// refresh loads the list; the caller holds mu. A failure leaves the previous
// list in place and is returned, so it is never cached as an answer.
func (m *MCPKB) refresh(ctx context.Context) error {
	list, err := m.c.ListToolsContext(ctx)
	if err != nil {
		return err
	}
	m.tools = make(map[string]bool, len(list))
	for _, t := range list {
		m.tools[t.Name] = t.ReadOnly
	}
	m.fetched = m.now()
	return nil
}

// ReadOnly answers from the list, refetching it when it is older than toolsTTL
// or does not know the tool (a tool added since); a tool still unknown after a
// fresh fetch is a write.
func (m *MCPKB) ReadOnly(ctx context.Context, tool string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	fresh := false
	if m.tools == nil || m.now().Sub(m.fetched) > toolsTTL {
		if err := m.refresh(ctx); err != nil {
			return false, err
		}
		fresh = true
	}
	ro, known := m.tools[tool]
	if !known && !fresh && m.now().Sub(m.fetched) >= toolsMinRefresh {
		if err := m.refresh(ctx); err != nil {
			return false, err
		}
		ro = m.tools[tool]
	}
	return ro, nil
}

// ServerPlugins reads kb_status of the KB and returns the plugins it says serve
// tools there; a server that predates the field reports none.
func (m *MCPKB) ServerPlugins(ctx context.Context, kbName string) ([]starcore.ServerPlugin, error) {
	raw, err := m.c.CallContext(ctx, "kb_status", map[string]any{"kb": kbName})
	if err != nil {
		return nil, err
	}
	var st struct {
		Plugins []struct {
			Name, Version string
			Tools         []string
		} `json:"plugins"`
		Access, Total json.RawMessage
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	// A caller scoped to maps, journals or types gets `access` and no totals:
	// that answer says nothing about plugins.
	if st.Access != nil && st.Total == nil {
		return nil, errors.New("forbidden: needs_whole_kb: the plugins served are told only to a caller who reads the whole KB")
	}
	out := make([]starcore.ServerPlugin, len(st.Plugins))
	for i, p := range st.Plugins {
		out[i] = starcore.ServerPlugin{Name: p.Name, Version: p.Version, Tools: p.Tools}
	}
	return out, nil
}

// Call abandons the request when the call's context ends, so a write is not
// left running after the script was told the call failed.
func (m *MCPKB) Call(ctx context.Context, tool string, args map[string]any) (string, error) {
	raw, err := m.c.CallContext(ctx, tool, args)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
