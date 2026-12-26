package mcpbridge

// With several servers in the client file the session is one, its KBs are not:
// each server has a Bridge of its own (URL, token, /health check, access
// confirmation), and this file sends every message to the one that serves the
// KB. A token is only ever on the Bridge of its server.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

type route struct {
	server string
	kbs    []string // merged names of the session's KBs on this server
	b      *Bridge
}

type serverSet struct {
	perServer map[string][]string // bare names, from each server's cache
	once      sync.Once
	routes    []route
	err       error
}

// multi is true for a run over several servers. Tokens, set by the caller, has
// one entry per server: without it the bridge follows the first server only.
func (b *Bridge) multi() bool { return b.Fixed == nil && len(b.Tokens) > 1 }

// mergeServers gives the session the merged KB names of every server.
func (b *Bridge) mergeServers() {
	if !b.multi() {
		return
	}
	b.servers.perServer = map[string][]string{}
	for _, s := range b.Cfg.ServerNames() {
		if view, err := b.Cfg.ForServer(s); err == nil {
			b.servers.perServer[s] = view.KnownKBs
		}
	}
	ancestors := map[string][]string{}
	for _, s := range b.Cfg.ServerNames() {
		ancestors[s] = b.Cfg.AncestorsOf(s)
	}
	names, _ := clientconfig.KBNames(b.servers.perServer, ancestors)
	cfg := *b.Cfg
	cfg.MergeServers(nil, names, b.servers.perServer)
	b.Cfg = &cfg
}

// routes are the servers this session reaches, built on first use: by then the
// scope is final (roots are asked before any message is routed).
func (b *Bridge) routes(scope Scope) ([]route, error) {
	b.servers.once.Do(func() {
		for _, name := range b.Cfg.ServerNames() {
			if b.Only != "" && name != b.Only {
				continue
			}
			view, err := b.Cfg.ForServer(name)
			if err != nil {
				b.servers.err = err
				return
			}
			merged := map[string]string{} // bare -> merged
			pick := func(list []string) (out []string) {
				for _, n := range list {
					if s, kb, err := b.Cfg.Resolve(n, b.servers.perServer); err == nil && s == name {
						merged[kb] = n
						out = append(out, kb)
					}
				}
				return out
			}
			sub := scope
			sub.KBs, sub.ReadOnlyKBs, sub.Reach = pick(scope.KBs), pick(scope.ReadOnlyKBs), pick(scope.Reach)
			sub.Transversal, sub.Subtree = pick(scope.Transversal), pick(scope.Subtree)
			if scope.Dirs != nil {
				sub.Dirs = map[string][]string{}
				for n, dirs := range scope.Dirs {
					for _, kb := range pick([]string{n}) {
						sub.Dirs[kb] = dirs
					}
				}
			}
			// Never an empty kbs=, which means every KB of the server.
			if sub.None() {
				continue
			}
			var kbs []string
			for _, kb := range view.KnownKBs {
				n := b.Cfg.KBIdentity(clientconfig.QualifiedName(name, kb))
				if sub.All || slices.Contains(sub.KBs, kb) {
					kbs = append(kbs, n)
					merged[kb] = n
				}
			}
			b.servers.routes = append(b.servers.routes, route{server: name, kbs: kbs, b: &Bridge{
				perServer: true,
				Cfg:       view, Provider: b.Provider, Dir: b.Dir, Fixed: &sub,
				Token: b.Tokens[name], Version: b.Version, HTTP: b.HTTP,
				Out: parentOut{b}, Log: b.Log, OneShot: b.OneShot, Guide: b.Guide,
				kbName: func(kb string) string {
					if n := merged[kb]; n != "" {
						return n
					}
					return kb
				},
			}})
		}
	})
	b.mu.Lock()
	proto := b.protocol
	b.mu.Unlock()
	for _, r := range b.servers.routes {
		r.b.noteNegotiated(proto)
	}
	return b.servers.routes, b.servers.err
}

// parentOut writes what a server's Bridge answers on the session's stdout.
type parentOut struct{ b *Bridge }

func (p parentOut) Write(raw []byte) (int, error) {
	p.b.outMu.Lock()
	defer p.b.outMu.Unlock()
	return p.b.Out.Write(raw)
}

// kbArgKeys are the tool arguments that name a KB.
var kbArgKeys = []string{"kb", "target_kb", "from_kb", "kbs"}

// routeCall picks the server of a tools/call from the KBs its arguments name,
// and returns params with those names as that server knows them.
func (b *Bridge) routeCall(routes []route, params json.RawMessage) (route, json.RawMessage, error) {
	var p, args map[string]json.RawMessage
	if json.Unmarshal(params, &p) != nil {
		return route{}, nil, errors.New("invalid params")
	}
	_ = json.Unmarshal(p["arguments"], &args)
	server := ""
	bare := func(name string) (string, error) {
		s, kb, err := b.Cfg.Resolve(name, b.servers.perServer)
		if b.Only != "" && slices.Contains(b.servers.perServer[b.Only], name) {
			s, kb, err = b.Only, name, nil
		}
		if err != nil && b.Picked != nil {
			// Only an ambiguity is an error of Resolve: the first that serves it.
			for _, first := range b.Cfg.ServerNames() {
				if slices.Contains(b.servers.perServer[first], name) {
					s, kb, err = first, name, nil
					break
				}
			}
		}
		switch {
		case err != nil:
			return "", err
		case s == "":
			return "", fmt.Errorf("KB %q is not one of the KBs this session serves", name)
		case server != "" && s != server:
			return "", fmt.Errorf("one call cannot name KBs of two servers (%s and %s)", server, s)
		}
		server = s
		return kb, nil
	}
	for _, key := range kbArgKeys {
		var one string
		var many []string
		var out any
		var err error
		switch {
		case json.Unmarshal(args[key], &one) == nil && strings.TrimSpace(one) != "":
			out, err = bare(strings.TrimSpace(one))
		case json.Unmarshal(args[key], &many) == nil && len(many) > 0:
			for i := range many {
				if many[i], err = bare(many[i]); err != nil {
					break
				}
			}
			out = many
		default:
			continue
		}
		if err != nil {
			return route{}, nil, err
		}
		args[key], _ = json.Marshal(out)
	}
	if server == "" {
		// Never a silent choice between servers: a write would land in the
		// wrong one.
		if len(routes) == 0 || len(routes) > 1 && b.Picked == nil {
			return route{}, nil, errors.New("pass kb=<name>: the KBs of this session are on several servers")
		}
		server = routes[0].server
	}
	i := slices.IndexFunc(routes, func(r route) bool { return r.server == server })
	if i < 0 {
		return route{}, nil, fmt.Errorf("this session serves no KB of the server %s", server)
	}
	if b.Picked != nil {
		b.Picked(server)
	}
	if args != nil {
		p["arguments"], _ = json.Marshal(args)
	}
	out, err := json.Marshal(p)
	return routes[i], out, err
}

// route answers one message of a session over several servers.
func (b *Bridge) route(ctx context.Context, scope Scope, raw []byte, m message) {
	routes, err := b.routes(scope)
	if err != nil {
		b.writeError(m.ID, -32000, err.Error())
		return
	}
	send := func(r route, raw []byte, m message) {
		var wg sync.WaitGroup
		r.b.dispatch(ctx, &wg, raw, m)
		wg.Wait()
	}
	switch {
	case m.Method == "" && len(m.ID) == 0:
		b.logf("a batch cannot be routed to several servers: dropped")
	case m.Method == "":
		// A client response: no server of the list asks anything.
	case !m.isRequest():
		for _, r := range routes {
			send(r, raw, m)
		}
	case m.Method == "ping":
		b.writeResult(m.ID, map[string]any{})
	case m.Method == "initialize":
		b.routeInitialize(ctx, scope, routes, m)
	case m.Method == "tools/list":
		tools, err := b.routeTools(ctx, routes, m.Params)
		if err != nil {
			b.writeError(m.ID, -32000, err.Error())
			return
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"tools": tools}})
		if fix := b.responseRewriter(scope, m, false); fix != nil {
			out = fix(out)
		}
		b.write(out)
	case m.Method == "tools/call":
		r, params, err := b.routeCall(routes, m.Params)
		if err != nil {
			b.writeError(m.ID, -32602, err.Error())
			return
		}
		var full map[string]json.RawMessage
		if err := json.Unmarshal(raw, &full); err != nil {
			b.writeError(m.ID, -32700, "parse error")
			return
		}
		full["params"], m.Params = params, params
		raw, _ = json.Marshal(full)
		send(r, raw, m)
	default:
		b.writeError(m.ID, -32601, "method not found")
	}
}

// routeInitialize answers the handshake with what every server says.
func (b *Bridge) routeInitialize(ctx context.Context, scope Scope, routes []route, m message) {
	b.noteNegotiated(negotiatedFrom(m.Params))
	parts := []string{"The KBs of this session are on several Cartographer servers. A KB name served by two of them is written <server>/<kb>."}
	for _, r := range routes {
		var res struct {
			Instructions string `json:"instructions"`
		}
		raw, err := r.b.exchange(ctx, r.b.currentScope(), "initialize", m.Params)
		if err == nil {
			err = json.Unmarshal(raw, &res)
		}
		if err != nil {
			res.Instructions = "not available: " + err.Error()
		}
		parts = append(parts, fmt.Sprintf("Server %s (KBs: %s): %s", r.server, strings.Join(r.kbs, ", "), res.Instructions))
	}
	if scope.Unbound && !scope.ReadOnly {
		parts = append(parts, "This is an unbound session: "+unboundWriteNote)
	}
	b.answerInitialize(m, strings.Join(parts, "\n\n"))
}

func negotiatedFrom(params json.RawMessage) string {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	return negotiate(p.ProtocolVersion)
}

// routeTools is the union of the servers' tools, each taking kb over the merged
// names. A server that does not answer is left out; none answering is an error.
func (b *Bridge) routeTools(ctx context.Context, routes []route, params json.RawMessage) ([]map[string]any, error) {
	var names, seen []string
	for _, r := range routes {
		names = append(names, r.kbs...)
	}
	tools := []map[string]any{}
	var failed error
	answered := false
	for _, r := range routes {
		next := params
		for {
			var page struct {
				Tools      []map[string]any `json:"tools"`
				NextCursor string           `json:"nextCursor"`
			}
			raw, err := r.b.exchange(ctx, r.b.currentScope(), "tools/list", next)
			if err == nil {
				err = json.Unmarshal(raw, &page)
			}
			if err != nil {
				failed = fmt.Errorf("[%s] %w", r.server, err)
				b.logf("%s", failed)
				break
			}
			answered = true
			for _, t := range page.Tools {
				name, _ := t["name"].(string)
				if slices.Contains(seen, name) {
					continue
				}
				seen = append(seen, name)
				// A server with one KB drops kb from its schemas; over several
				// servers it is what picks one, so every tool takes it.
				schema, _ := t["inputSchema"].(map[string]any)
				if schema != nil {
					props, _ := schema["properties"].(map[string]any)
					if props == nil {
						props = map[string]any{}
						schema["properties"] = props
					}
					props["kb"] = map[string]any{"type": "string", "enum": names, "description": "The KB this call is for."}
				}
				tools = append(tools, t)
			}
			if page.NextCursor == "" {
				break
			}
			next, _ = json.Marshal(map[string]any{"cursor": page.NextCursor})
		}
	}
	if !answered && failed != nil {
		return nil, failed
	}
	return tools, nil
}

// routedExchange is exchange over several servers, for the plugin calls.
func (b *Bridge) routedExchange(ctx context.Context, scope Scope, method string, params json.RawMessage) (json.RawMessage, error) {
	routes, err := b.routes(b.currentScope())
	if err != nil {
		return nil, err
	}
	if method == "tools/list" {
		tools, err := b.routeTools(ctx, routes, params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"tools": tools})
	}
	r, out, err := b.routeCall(routes, params)
	if err != nil {
		return nil, err
	}
	sub := r.b.currentScope()
	if sub.All && !scope.All {
		// The plugin narrowed an unbound session: keep its server to what it knows.
		sub.All, sub.KBs = false, slices.Clone(r.b.Cfg.KnownKBs)
	}
	return r.b.exchange(ctx, sub, method, out)
}
