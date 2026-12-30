package mcpbridge

// With several servers in the client file the session is one, its KBs are not:
// each server has a Bridge of its own (URL, token, /health check, access
// confirmation), and this file sends every message to the one that serves the
// KB. A token is only ever on the Bridge of its server.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

type route struct {
	server string
	kbs    []string // merged names of the session's KBs on this server
	b      *Bridge
}

type serverSet struct {
	perServer map[string][]string // bare names, from each server's cache

	mu     sync.Mutex // guards the fields below
	scope  string     // the scope routes were built for
	routes []route
	err    error
}

// serverDeadline bounds what the session asks every server before it can
// answer (the handshake, the tool list): one that hangs must not hold the
// others' answer, and clients give up on a server after some tens of seconds.
const serverDeadline = 5 * time.Second

// routedRetry is how long a server that did not say its routed path is not
// asked again.
const routedRetry = 30 * time.Second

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

// routes are the servers scope reaches. They follow the scope in force at each
// message: routes built before the roots were known must not outlive them.
func (b *Bridge) routes(scope Scope) ([]route, error) {
	b.servers.mu.Lock()
	if key := fmt.Sprintf("%+v", scope); key != b.servers.scope {
		b.servers.scope = key
		b.servers.routes, b.servers.err = b.buildRoutes(scope)
	}
	routes, err := b.servers.routes, b.servers.err
	b.servers.mu.Unlock()
	b.mu.Lock()
	proto := b.protocol
	b.mu.Unlock()
	for _, r := range routes {
		r.b.noteNegotiated(proto)
	}
	return routes, err
}

func (b *Bridge) buildRoutes(scope Scope) (out []route, err error) {
	for _, name := range b.Cfg.ServerNames() {
		if b.Only != "" && name != b.Only {
			continue
		}
		view, err := b.Cfg.ForServer(name)
		if err != nil {
			return nil, err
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
		out = append(out, route{server: name, kbs: kbs, b: &Bridge{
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
	return out, nil
}

// parentOut writes what a server's Bridge answers on the session's stdout.
type parentOut struct{ b *Bridge }

func (p parentOut) Write(raw []byte) (int, error) {
	p.b.outMu.Lock()
	defer p.b.outMu.Unlock()
	return p.b.Out.Write(raw)
}

// soleCall is a tools/call with one server listed: <server>/<kb> is <kb> to it,
// and a bare name another server had is refused as with several (Moved), as is
// <server>/<kb> of a server that is not listed. It returns raw and params as
// they are when no name changes.
func (b *Bridge) soleCall(scope Scope, raw []byte, params json.RawMessage) ([]byte, json.RawMessage, error) {
	var msg, p, args map[string]json.RawMessage
	if json.Unmarshal(raw, &msg) != nil || json.Unmarshal(params, &p) != nil {
		return raw, params, nil
	}
	_ = json.Unmarshal(p["arguments"], &args)
	var tool string
	_ = json.Unmarshal(p["name"], &tool)
	write := client.ToolRequiresWrite(tool)
	named, changed := false, false
	var refused error
	bare := func(name string) string {
		named = true
		out := b.Cfg.RunName(name)
		changed = changed || out != name
		// Still <server>/<kb>: the server it names is not the one listed.
		if gone, _, ok := clientconfig.SplitQualified(out); ok {
			refused = cmp.Or(refused, fmt.Errorf("no server named %q in the client file (the one listed is %s): nothing was sent", gone, b.Cfg.ServerName))
		}
		// A call picks the server of a read itself, as with several.
		if write || b.Picked == nil {
			// The name as typed: <server>/<kb> says which server, and never moves.
			// The call goes to the one server whatever its cache lists, which a
			// sync that held every provider did not save.
			refused = cmp.Or(refused, b.Cfg.Moved(name, map[string][]string{b.Cfg.ServerName: {name}}))
		}
		return out
	}
	for _, key := range kbArgKeys {
		var one string
		var many []string
		var out any
		switch {
		case json.Unmarshal(args[key], &one) == nil && strings.TrimSpace(one) != "":
			out = bare(strings.TrimSpace(one))
		case json.Unmarshal(args[key], &many) == nil && len(many) > 0:
			for i := range many {
				many[i] = bare(many[i])
			}
			out = many
		default:
			continue
		}
		args[key], _ = json.Marshal(out)
	}
	// A write that names no KB goes to the one the session has.
	in := scope.KBs
	if scope.All {
		in = b.Cfg.KnownKBs
	}
	if !named && write && len(in) == 1 {
		bare(in[0])
	}
	if refused != nil || !changed {
		return raw, params, refused
	}
	p["arguments"], _ = json.Marshal(args)
	params, _ = json.Marshal(p)
	msg["params"] = params
	raw, _ = json.Marshal(msg)
	return raw, params, nil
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
	var tool string
	_ = json.Unmarshal(p["name"], &tool)
	// A write never takes the first of several servers on its own.
	write := client.ToolRequiresWrite(tool)
	server := ""
	bare := func(name string) (string, error) {
		s, kb, err := b.Cfg.ResolveTyped(name, b.servers.perServer)
		if !write && b.Only != "" && slices.Contains(b.servers.perServer[b.Only], name) {
			s, kb, err = b.Only, name, nil
		}
		if err != nil && !write && b.Picked != nil {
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
	if server == "" && write && b.WriteErr != nil {
		return route{}, nil, b.WriteErr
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
	// Answered before any server is involved.
	switch {
	case m.Method == "" && len(m.ID) == 0:
		b.routeUnparsed(ctx, raw)
		return
	case m.Method == "ping" && m.isRequest():
		b.writeResult(m.ID, map[string]any{})
		return
	}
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
	case m.Method == "":
		// A client response: no server of the list asks anything.
	case !m.isRequest():
		var all sync.WaitGroup
		for _, r := range routes {
			all.Go(func() { send(r, raw, m) })
		}
		all.Wait()
	case m.Method == "initialize":
		b.noteNegotiated(negotiatedFrom(m.Params))
		b.answerInitialize(m, b.routedInstructions(ctx, scope, routes, m))
	case m.Method == "server/discover":
		b.writeResult(m.ID, map[string]any{
			"resultType":        "complete",
			"supportedVersions": knownProtocols,
			"capabilities":      map[string]any{"tools": map[string]any{}},
			"serverInfo":        map[string]any{"name": "cartographer", "version": orUnknown(b.Version)},
			"instructions":      b.routedInstructions(ctx, scope, routes, m),
			"ttlMs":             0,
			"cacheScope":        "private",
		})
	case m.Method == "resources/list":
		b.writeResult(m.ID, listResult(m, map[string]any{"resources": []any{}}))
	case m.Method == "prompts/list":
		b.writeResult(m.ID, listResult(m, map[string]any{"prompts": []any{}}))
	case m.Method == "tools/list":
		tools, err := b.routeTools(ctx, routes, m.Params)
		if err != nil {
			b.writeError(m.ID, -32000, err.Error())
			return
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": listResult(m, map[string]any{"tools": tools})})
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

// listResult adds to a list what a server adds to it under the protocol of
// 2026-07-28.
func listResult(m message, result map[string]any) map[string]any {
	if metaProtocol(m.Params) >= "2026-07-28" {
		result["resultType"], result["ttlMs"], result["cacheScope"] = "complete", 0, "private"
	}
	return result
}

// routeUnparsed takes a line that is no single message: a batch goes element
// by element, anything else is told so.
func (b *Bridge) routeUnparsed(ctx context.Context, raw []byte) {
	null := json.RawMessage("null")
	var batch []json.RawMessage
	switch err := json.Unmarshal(raw, &batch); {
	case !json.Valid(raw):
		b.writeError(null, -32700, "parse error")
		return
	case err != nil || len(batch) == 0:
		b.writeError(null, -32600, "invalid request")
		return
	}
	var wg sync.WaitGroup
	for _, one := range batch {
		var m message
		if json.Unmarshal(one, &m) != nil || m.Method == "" && len(m.ID) == 0 {
			b.writeError(null, -32600, "invalid request")
			continue
		}
		b.dispatch(ctx, &wg, one, m)
	}
	wg.Wait()
}

// routedInstructions is what the handshake (initialize or server/discover)
// says with what every server answers to it.
func (b *Bridge) routedInstructions(ctx context.Context, scope Scope, routes []route, m message) string {
	ctx, cancel := context.WithTimeout(ctx, serverDeadline)
	defer cancel()
	said := make([]string, len(routes))
	var wg sync.WaitGroup
	for i, r := range routes {
		wg.Go(func() {
			var res struct {
				Instructions string `json:"instructions"`
			}
			raw, err := r.b.exchange(ctx, r.b.currentScope(), m.Method, m.Params)
			if err == nil {
				err = json.Unmarshal(raw, &res)
			}
			if err != nil {
				b.logf("[%s] %v", r.server, err)
				res.Instructions = "not available: " + err.Error()
			}
			said[i] = fmt.Sprintf("Server %s (KBs: %s): %s", r.server, strings.Join(r.kbs, ", "), res.Instructions)
		})
	}
	wg.Wait()
	parts := append([]string{"The KBs of this session are on several Cartographer servers. A KB name served by two of them is written <server>/<kb>."}, said...)
	if scope.Unbound && !scope.ReadOnly {
		parts = append(parts, "This is an unbound session: "+unboundWriteNote)
	}
	return strings.Join(parts, "\n\n")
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
	lists := make([][]map[string]any, len(routes))
	errs := make([]error, len(routes))
	var wg sync.WaitGroup
	for i, r := range routes {
		wg.Go(func() { lists[i], errs[i] = r.tools(ctx, params) })
	}
	wg.Wait()
	tools := []map[string]any{}
	var failed error
	answered := false
	for i, r := range routes {
		if errs[i] != nil {
			failed = fmt.Errorf("[%s] %w", r.server, errs[i])
			b.logf("%s", failed)
			continue
		}
		answered = true
		for _, t := range lists[i] {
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
	}
	if !answered && failed != nil {
		return nil, failed
	}
	return tools, nil
}

// tools is one server's whole tool list, from the page params ask for.
func (r route) tools(ctx context.Context, params json.RawMessage) ([]map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, serverDeadline)
	defer cancel()
	var out []map[string]any
	seen := map[string]bool{}
	for range 100 {
		var page struct {
			Tools      []map[string]any `json:"tools"`
			NextCursor string           `json:"nextCursor"`
		}
		raw, err := r.b.exchange(ctx, r.b.currentScope(), "tools/list", params)
		if err == nil {
			err = json.Unmarshal(raw, &page)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, page.Tools...)
		if page.NextCursor == "" || seen[page.NextCursor] {
			return out, nil
		}
		seen[page.NextCursor] = true
		params, _ = json.Marshal(map[string]any{"cursor": page.NextCursor})
	}
	return nil, errors.New("the tool list never ends")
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
