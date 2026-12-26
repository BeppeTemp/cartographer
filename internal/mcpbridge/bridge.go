package mcpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// accessHeader and accessRead mirror mcpserver.AccessHeader and
// mcpserver.AccessReadValue: the bridge does not import the server package.
const (
	accessHeader = "Cartographer-Access"
	accessRead   = "read"
	// readonlyHeader mirrors mcpserver.ReadonlyHeader (#1409): the names of the
	// request's readonly= the server applied; present even when empty.
	readonlyHeader = "Cartographer-Readonly"
	// isolatedHeader mirrors mcpserver.IsolatedHeader (D2769): the
	// server sets it to "1" on every response of a session that asked for
	// isolated=1; an older server never does.
	isolatedHeader = "Cartographer-Isolated"
	// provisionedParam and provisionedValue mirror mcpserver.ProvisionedParam
	// and mcpserver.ProvisionedValue (D1097): a bridge runs under a client that
	// has the managed instructions block, so it never needs the server's guide.
	provisionedParam = "provisioned"
	provisionedValue = "1"
)

// rootsTimeout bounds the wait for a client's answer to roots/list. A client
// that declares roots and never answers must not hang the session.
const rootsTimeout = 5 * time.Second

// eofGrace is how long Run lets in-flight calls finish once the session is
// over (stdin closed) before it aborts them. A variable so tests can shorten it.
var eofGrace = 30 * time.Second

// maxLine is the largest single JSON-RPC message accepted on stdin.
const maxLine = 16 * 1024 * 1024

// maxBody is the largest JSON answer of the server that is relayed.
const maxBody = 64 * 1024 * 1024

// Bridge proxies one stdio MCP session to the routed endpoint, restricted to
// the KBs of the folder it was started in.
type Bridge struct {
	Cfg      *clientconfig.Config
	Provider string
	// Dir is the folder the session runs in: the process working directory.
	Dir string
	// Token is the bearer token (from cfg.TokenEnv), empty when auth is off.
	Token string
	// Only keeps a run over several servers to that one.
	Only string
	// Picked (call --batch) lets each call go to the server of its KB, and is told which.
	Picked  func(server string)
	Version string
	HTTP    *http.Client
	In      io.Reader
	Out     io.Writer
	Log     io.Writer
	// Plugins are the tools of the active plugins, served beside the server's
	// (plugintools.go). Empty means the bridge is the plain proxy it was.
	Plugins []PluginTool
	// OneShot marks a bridge that serves a single `cartographer call`: there is
	// no agent session to restart, so kb_status.connection.hint drops its
	// "start a new agent session" tail (withOneShotHint).
	OneShot bool
	// Guide leaves the "provisioned" marker (D1097) out of the routed URL, so
	// the server's initialize answer carries the operating guide. For a caller
	// that has no managed instructions block and wants initialize.instructions
	// (`cartographer call --instructions`); `call` sets it, and `mcp` in a
	// fixed-scope run (no managed block exists there).
	Guide bool
	// Fixed is the scope of a run with no client config (FixedScope): when set,
	// currentScope returns it, Resolve and ResolveRoots are never called and a
	// roots/list answer never replaces it.
	Fixed *Scope
	// Narrow is the --kb of a run with a client config: the resolved scope is
	// restricted to these names (Scope.Narrow), after Resolve and after roots.
	Narrow []string
	// Tokens is the bearer token of each server, by name (empty with auth
	// off). With several the session is routed by KB (servers.go).
	Tokens map[string]string
	// WriteErr refuses a write that names no KB: the run's own --kb is a name
	// several servers serve.
	WriteErr error

	servers serverSet
	// kbName is, on the Bridge of one server, the session's name of its KB.
	kbName func(string) string

	outMu sync.Mutex
	logMu sync.Mutex // logf is called from the read loop and from plugin calls
	pl    pluginState

	serverVerified int32 // atomic: /health identified the server (authorize)

	// accessGate: one request at a time until the server confirms the session's
	// mode. perServer: one server of several, called from several goroutines.
	accessGate sync.Mutex
	perServer  bool

	mu         sync.Mutex // guards the fields below
	scope      *Scope
	rootsAware bool
	// accessConfirmed is set once a server response of a read-only session
	// carried Cartographer-Access: read; serverTooOld once one did not.
	accessConfirmed bool
	serverTooOld    bool
	// readonlyConfirmed is set once a response to a request that carried
	// readonly= had Cartographer-Readonly (#1409), in any value.
	readonlyConfirmed bool
	// isolatedConfirmed is set once a response to a request that carried
	// isolated=1 had Cartographer-Isolated: 1.
	isolatedConfirmed bool
	protocol          string
	sessionID         string
	routedPath        string // learnRouted
	routedFailed      time.Time

	authorMu       sync.Mutex // guards the fields below
	gitAuthors     map[string]gitAuthor
	warnedIdentity map[string]bool
	// workTreeIdent replaces gitx.WorkTreeIdent in tests.
	workTreeIdent func(dir string) string
}

// line is one message read from stdin.
type line struct {
	raw []byte
	err error
}

// message is the part of a JSON-RPC message the bridge looks at.
type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

func (m message) isRequest() bool  { return m.Method != "" && len(m.ID) > 0 }
func (m message) isResponse() bool { return m.Method == "" && len(m.ID) > 0 }

// Scope returns the scope in force, resolving it from the working directory on
// first use.
func (b *Bridge) currentScope() Scope {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.scope == nil {
		var s Scope
		if b.Fixed != nil {
			s = *b.Fixed
		} else {
			s = b.narrowed(Resolve(b.Cfg, b.Provider, b.Dir))
		}
		b.scope = &s
		b.logf("scope for %s: %s", b.Dir, s.Describe())
	}
	return *b.scope
}

// narrowed applies Narrow to a resolved scope. A refusal becomes Scope.Err,
// which the bridge serves as "no KB": the commands check --kb once before they
// start (usage error), so this is only reached when roots change the scope.
func (b *Bridge) narrowed(s Scope) Scope {
	if len(b.Narrow) == 0 {
		return s
	}
	var known []string
	if b.Cfg != nil {
		known = b.Cfg.KnownKBs
	}
	n, err := s.Narrow(b.Narrow, known)
	if err != nil {
		return Scope{Source: s.Source, Err: err}
	}
	return n
}

func (b *Bridge) logf(format string, args ...any) {
	if b.Log != nil {
		b.logMu.Lock()
		defer b.logMu.Unlock()
		fmt.Fprintf(b.Log, "cartographer mcp: "+format+"\n", args...)
	}
}

// Run serves the session until stdin closes or ctx is done.
func (b *Bridge) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if b.HTTP == nil {
		// No overall Timeout: a response header only arrives when the tool
		// finishes, so no per-phase timeout can tell a slow tool (a reindex, a
		// sync on a large KB) from a dead server, and the server deliberately
		// has no write deadline. A call is bounded by the session context.
		b.HTTP = &http.Client{}
	}
	b.mergeServers()
	lines := make(chan line)
	// send hands one item to Run, or gives up when the session is over: a send
	// that ignored ctx would block this goroutine forever once Run returned.
	send := func(l line) bool {
		select {
		case lines <- l:
			return true
		case <-ctx.Done():
			return false
		}
	}
	go func() {
		defer close(lines)
		// The scanner stops at maxLine bytes without a newline; reading the
		// whole line first would let a peer make this process hold any amount.
		sc := bufio.NewScanner(b.In)
		sc.Buffer(make([]byte, 0, 64*1024), maxLine)
		for sc.Scan() {
			// \r\n is tolerated: Windows clients and shells write it.
			raw := bytes.TrimSpace(sc.Bytes())
			if len(raw) == 0 {
				continue
			}
			if !send(line{raw: append([]byte(nil), raw...)}) {
				return
			}
		}
		if err := sc.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				err = errors.New("message too large")
			}
			send(line{err: err})
		}
	}()

	var wg sync.WaitGroup
	defer b.closeSession()
	defer func() {
		// Requests read before EOF are answered (a piped smoke test relies on
		// it), but not forever: with no client Timeout, a server that never
		// answers would keep the process alive after its client is gone.
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(eofGrace):
			cancel()
			<-done
		}
	}()
	var stash [][]byte
	// pendingErr is a read error that askRoots consumed while waiting: it is
	// handed back here so Run returns it instead of a clean EOF.
	var pendingErr error
	next := func() (line, bool) {
		if len(stash) > 0 {
			l := line{raw: stash[0]}
			stash = stash[1:]
			return l, true
		}
		if pendingErr != nil {
			err := pendingErr
			pendingErr = nil
			return line{err: err}, true
		}
		select {
		case l, ok := <-lines:
			return l, ok
		case <-ctx.Done():
			return line{}, false
		}
	}

	for {
		l, ok := next()
		if !ok {
			return nil
		}
		if l.err != nil {
			return l.err
		}
		var m message
		if err := json.Unmarshal(l.raw, &m); err != nil {
			// A batch (JSON array) or garbage: forward untouched and let the
			// server answer. Batches are not parsed, so they cannot carry the
			// handshake, which is always a single message.
			b.dispatch(ctx, &wg, l.raw, message{})
			continue
		}
		switch {
		case m.Method == "initialize":
			b.noteInitialize(m.Params)
			if m.isRequest() && b.wantsRoots() {
				// The folder is under no binding and the client has roots: the
				// final set is not known until `initialized`, and a server
				// cannot ask for roots before it has answered. Forwarding now
				// would put the instructions of another set (naming its KBs)
				// into a session that ends up with a different one, so the
				// handshake is answered here without naming any KB.
				instr := rootsPendingInstructions
				if sc := b.currentScope(); sc.Unbound && !sc.ReadOnly {
					instr += rootsUnboundWriteNote
				}
				b.answerInitialize(m, instr)
				continue
			}
		case m.Method == "notifications/initialized":
			if b.wantsRoots() {
				stash = b.askRoots(ctx, lines, stash, &pendingErr)
			}
		}
		b.dispatch(ctx, &wg, l.raw, m)
	}
}

// noteInitialize records what the handshake says about the client.
func (b *Bridge) noteInitialize(params json.RawMessage) {
	var p struct {
		Capabilities struct {
			Roots json.RawMessage `json:"roots"`
		} `json:"capabilities"`
	}
	_ = json.Unmarshal(params, &p)
	b.mu.Lock()
	defer b.mu.Unlock()
	// b.protocol is not set from p.ProtocolVersion: it is what the client asked
	// for, and the server may negotiate another. It is the answer's version
	// (noteNegotiated), whether the server's or the bridge's own.
	b.rootsAware = len(p.Capabilities.Roots) > 0 && string(p.Capabilities.Roots) != "null"
}

// wantsRoots is true when the client declares roots and the working directory
// matched no binding: only then can a root change the answer. The plugin-only
// scope (pluginOnlyScope) is not Unbound: it is the HTTP entry's scope, which
// never asked for roots, so it never does.
func (b *Bridge) wantsRoots() bool {
	b.mu.Lock()
	aware := b.rootsAware
	b.mu.Unlock()
	if !aware {
		return false
	}
	s := b.currentScope()
	return s.Binding == nil && s.Err == nil && s.Unbound
}

// askRoots asks the client for its roots and, when one is bound, narrows the
// scope to them. It runs once, between `initialized` and the first request, so
// the scope is fixed before any tool is listed. Messages that arrive while it
// waits are stashed and processed afterwards, in order.
func (b *Bridge) askRoots(ctx context.Context, lines <-chan line, stash [][]byte, pendingErr *error) [][]byte {
	const id = "cartographer-roots-1"
	req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "roots/list"})
	b.write(req)
	timeout := time.After(rootsTimeout)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return stash
			}
			if l.err != nil {
				*pendingErr = l.err
				return stash
			}
			var m message
			if json.Unmarshal(l.raw, &m) == nil && m.isResponse() && strings.Trim(string(m.ID), `"`) == id {
				var res struct {
					Roots []struct {
						URI string `json:"uri"`
					} `json:"roots"`
				}
				_ = json.Unmarshal(m.Result, &res)
				uris := make([]string, 0, len(res.Roots))
				for _, r := range res.Roots {
					uris = append(uris, r.URI)
				}
				if s, ok := ResolveRoots(b.Cfg, b.Provider, uris); ok && b.Fixed == nil {
					s = b.narrowed(s)
					b.mu.Lock()
					b.scope = &s
					b.mu.Unlock()
					b.logf("scope from roots: %s", s.Describe())
				}
				return stash
			}
			stash = append(stash, l.raw)
		case <-timeout:
			b.logf("client did not answer roots/list; keeping the working directory scope")
			return stash
		case <-ctx.Done():
			return stash
		}
	}
}

// write emits one message on stdout, atomically with respect to other writers.
// Stdout is protocol only: a plugin's print and log go to b.Log (stderr), never
// here (PluginCall.Log), or the client would read them as a malformed message.
func (b *Bridge) write(raw []byte) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return
	}
	compact.WriteByte('\n')
	b.outMu.Lock()
	defer b.outMu.Unlock()
	_, _ = b.Out.Write(compact.Bytes())
}

func (b *Bridge) writeError(id json.RawMessage, code int, msg string) {
	if len(id) == 0 {
		b.logf("%s", msg)
		return
	}
	out, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": msg},
	})
	b.write(out)
}

func (b *Bridge) writeResult(id json.RawMessage, result any) {
	out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	b.write(out)
}

// dispatch answers a message locally (a session with no KB) or forwards it on
// its own goroutine, so a slow tool call never blocks a cancellation.
func (b *Bridge) dispatch(ctx context.Context, wg *sync.WaitGroup, raw []byte, m message) {
	if m.Method == "notifications/cancelled" {
		b.cancelPluginCall(m.Params) // the notification is still forwarded below
	}
	scope := b.currentScope()
	if b.isServerTooOld() {
		scope = serverTooOldScope(scope)
	}
	if scope.None() {
		b.answerLocally(scope, m)
		return
	}
	if !b.multi() && b.Fixed == nil && b.Cfg != nil && m.Method == "tools/call" {
		var err error
		if raw, m.Params, err = b.soleCall(scope, raw, m.Params); err != nil {
			b.writeError(m.ID, -32000, err.Error())
			return
		}
	}
	if b.isPluginCall(m) {
		b.dispatchPluginCall(ctx, wg, scope, raw, m)
		return
	}
	if !b.multi() && b.awaitingAccess(scope) {
		// TRAP: until the server has confirmed read-only mode, forward one
		// message at a time and wait for its confirmation. Concurrent forwards
		// would put the next requests on an old server that ignores
		// ?access=read before the first answer says so. The wait ends when
		// forward has checked the response headers, not when the body is done:
		// a long-lived event stream (subscriptions/listen) must not hold the
		// read loop, and a stream's headers already carry the verdict.
		// Several servers dispatch each message from its own goroutine.
		b.accessGate.Lock()
		defer b.accessGate.Unlock()
		if b.isServerTooOld() {
			b.answerLocally(serverTooOldScope(scope), m)
			return
		}
		if !b.awaitingAccess(scope) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				b.forward(ctx, scope, raw, m, func() {})
			}()
			return
		}
		released := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(released) }) }
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer release()
			b.forward(ctx, scope, raw, m, release)
		}()
		<-released
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		b.forward(ctx, scope, raw, m, func() {})
	}()
}

// awaitingAccess is true for a read-only scope whose mode the server has not
// confirmed yet.
func (b *Bridge) awaitingAccess(scope Scope) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.confirmedLocked(scope)
}

// needsReadonlyCheck is true for a scope that sends readonly= (#1409): some KBs
// read-only on a session that is not read-only as a whole (Query never sends it
// with access=read).
func needsReadonlyCheck(scope Scope) bool { return !scope.ReadOnly && len(scope.ReadOnlyKBs) > 0 }

// needsIsolatedCheck is true for a scope that sends isolated=1: an older server
// ignores it and would name every KB the token reads, so the session waits for
// the server's confirmation like a read-only one (fail closed).
func needsIsolatedCheck(scope Scope) bool { return scope.asksIsolation() }

// confirmedLocked reports whether the server has confirmed every mode scope
// asks for. b.mu must be held.
func (b *Bridge) confirmedLocked(scope Scope) bool {
	if scope.ReadOnly && !b.accessConfirmed {
		return false
	}
	if needsIsolatedCheck(scope) && !b.isolatedConfirmed {
		return false
	}
	return !needsReadonlyCheck(scope) || b.readonlyConfirmed
}

// answerLocally serves a session whose folder is bound to no KB: the handshake
// and an empty tool list, never a request to the server (an empty kbs= would
// mean every KB there).
func (b *Bridge) answerLocally(scope Scope, m message) {
	if !m.isRequest() {
		return
	}
	switch m.Method {
	case "initialize":
		b.answerInitialize(m, noKBInstructions(scope))
	case "tools/list":
		b.writeResult(m.ID, map[string]any{"tools": []any{}})
	case "ping":
		b.writeResult(m.ID, map[string]any{})
	case "tools/call":
		b.writeError(m.ID, -32602, "no Cartographer tool is available in this folder: "+noKBInstructions(scope))
	default:
		b.writeError(m.ID, -32601, "method not found")
	}
}

// rootsPendingInstructions is the handshake text while the client's roots decide
// the set. It names no KB: the tool list that follows is the real answer.
const rootsPendingInstructions = "Cartographer's KBs for this session are chosen from the workspace roots " +
	"the client reports; list the tools to see them."

// rootsUnboundWriteNote is appended to rootsPendingInstructions when the
// unbound folder is read-write (#1356).
const rootsUnboundWriteNote = " If none of the roots is bound to a KB, the session is unbound: " + unboundWriteNote

// unboundWriteNote is the sentence the bridge adds to the initialize result of
// an unbound read-write session (#1356). The server's own text for a bridge
// session is the entry paragraph only (provisioned=1), so this is the only
// wording about the unbound folder.
const unboundWriteNote = "this session was started in a folder bound to no KB and has write access to the provider's KBs. " +
	"No KB skills, agents or instructions are installed here: pass `kb` explicitly to every tool and read the KB's guide before writing. " +
	"`cartographer workspace bind` gives the folder a KB's skills."

// withUnboundNote returns body with unboundWriteNote appended to the
// instructions of an initialize result; any other body comes back untouched.
func withUnboundNote(body []byte) []byte {
	var env map[string]json.RawMessage
	if json.Unmarshal(body, &env) != nil || env["result"] == nil {
		return body
	}
	var res map[string]json.RawMessage
	if json.Unmarshal(env["result"], &res) != nil || res == nil {
		return body
	}
	var cur string
	if raw, ok := res["instructions"]; ok {
		_ = json.Unmarshal(raw, &cur)
	}
	if cur != "" {
		cur += "\n\n"
	}
	res["instructions"], _ = json.Marshal(cur + "This is an unbound session: " + unboundWriteNote)
	env["result"], _ = json.Marshal(res)
	out, err := json.Marshal(env)
	if err != nil {
		return body
	}
	return out
}

// knownProtocols are the MCP revisions the bridge can speak, newest first. It
// is a copy of the server's list, and a test pins the two together so they
// cannot drift (the bridge does not import the SDK).
var knownProtocols = []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// negotiate returns the client's version when the bridge knows it, otherwise
// the newest it knows.
func negotiate(requested string) string {
	for _, v := range knownProtocols {
		if v == requested {
			return v
		}
	}
	return knownProtocols[0]
}

// noteNegotiated stores the protocol version of the session: the one a header
// is built from.
func (b *Bridge) noteNegotiated(v string) {
	if v == "" {
		return
	}
	b.mu.Lock()
	b.protocol = v
	b.mu.Unlock()
}

// noteInitializeResult reads result.protocolVersion of an initialize response.
func (b *Bridge) noteInitializeResult(raw []byte) {
	var r struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &r) == nil {
		b.noteNegotiated(r.Result.ProtocolVersion)
	}
}

// answerInitialize answers the handshake locally.
func (b *Bridge) answerInitialize(m message, instructions string) {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(m.Params, &p)
	// Answer the client's version only when the bridge knows it; the header of
	// every later request carries what was answered here.
	version := negotiate(p.ProtocolVersion)
	b.noteNegotiated(version)
	b.writeResult(m.ID, map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "cartographer", "version": orUnknown(b.Version)},
		"instructions":    instructions,
	})
}

func orUnknown(v string) string {
	if v == "" {
		return "unknown"
	}
	return v
}

// errServerTooOld is the scope error of a read-only session whose server did
// not confirm the mode (Cartographer-Access: read). An older server ignores
// ?access=read and would serve write tools silently, so the bridge serves no
// KB instead (fail closed across versions).
var errServerTooOld = errors.New("the Cartographer server must be upgraded to serve read-only sessions " +
	"(this folder is bound to no KB, so the session must be read-only, and this server did not confirm it)")

// errServerTooOldKBs is the same failure for knowledge_bases access: read (#1409): an
// older server ignores readonly= and would serve those KBs read-write.
var errServerTooOldKBs = errors.New("this server cannot honour knowledge_bases access: read; upgrade it " +
	"(until then the session serves no KB rather than writing to one set read-only)")

// errServerTooOldIsolated is the same failure for an isolated folder: an older
// server ignores isolated=1 and would name KBs the folder must not see.
var errServerTooOldIsolated = errors.New("this server cannot isolate a session; upgrade it " +
	"(until then the session serves no KB rather than one that names KBs outside the folder's own)")

func serverTooOldScope(s Scope) Scope {
	if needsIsolatedCheck(s) {
		return Scope{Source: s.Source, Err: errServerTooOldIsolated}
	}
	if needsReadonlyCheck(s) {
		return Scope{Source: s.Source, Err: errServerTooOldKBs}
	}
	return Scope{Source: s.Source, ReadOnly: true, Err: errServerTooOld}
}

// isolatedUnconfirmed is true for a scope that asks for isolation while no
// response has confirmed it yet.
func (b *Bridge) isolatedUnconfirmed(scope Scope) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return needsIsolatedCheck(scope) && !b.isolatedConfirmed
}

func (b *Bridge) isServerTooOld() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.serverTooOld
}

// checkAccess verifies the server's confirmation of a read-only session on a
// successful response. It returns false when the response must not be relayed.
func (b *Bridge) checkAccess(scope Scope, resp *http.Response) bool {
	b.mu.Lock()
	confirmed := b.confirmedLocked(scope)
	b.mu.Unlock()
	if confirmed || resp.StatusCode >= 300 {
		return true
	}
	b.mu.Lock()
	if scope.ReadOnly && !b.accessConfirmed {
		if resp.Header.Get(accessHeader) != accessRead {
			b.serverTooOld = true
			b.mu.Unlock()
			b.logf("%s", errServerTooOld)
			return false
		}
		b.accessConfirmed = true
	}
	if needsIsolatedCheck(scope) && !b.isolatedConfirmed {
		if resp.Header.Get(isolatedHeader) != "1" {
			b.serverTooOld = true
			b.mu.Unlock()
			b.logf("%s", errServerTooOldIsolated)
			return false
		}
		b.isolatedConfirmed = true
	}
	if needsReadonlyCheck(scope) && !b.readonlyConfirmed {
		// Present even when empty: an older server never sets it.
		if _, ok := resp.Header[http.CanonicalHeaderKey(readonlyHeader)]; !ok {
			b.serverTooOld = true
			b.mu.Unlock()
			b.logf("%s", errServerTooOldKBs)
			return false
		}
		b.readonlyConfirmed = true
	}
	b.mu.Unlock()
	return true
}

func noKBInstructions(scope Scope) string {
	if errors.Is(scope.Err, errServerTooOld) || errors.Is(scope.Err, errServerTooOldKBs) || errors.Is(scope.Err, errServerTooOldIsolated) {
		return "Cartographer serves no KB in this session: " + scope.Err.Error() + "."
	}
	if scope.Err != nil {
		return "This folder's Cartographer binding cannot be honoured, so no KB is served here: " + scope.Err.Error()
	}
	return "This folder is bound to no KB, so Cartographer serves none in this session (" + scope.Source + "). " +
		"See `cartographer workspace resolve` to change that."
}

// endpoint is the routed URL for a scope.
func (b *Bridge) endpoint(scope Scope) (string, error) {
	// The bridge builds its own requests with the bearer header, so the gate is
	// here: both the POST forward and the shutdown DELETE go through endpoint (D1023).
	if err := client.CheckServerURL(b.Cfg.ServerURL, b.Cfg.InsecureHTTPAllowed()); err != nil {
		return "", err
	}
	u, err := url.Parse(b.Cfg.ServerURL)
	if err != nil {
		return "", fmt.Errorf("parse server URL %q: %w", b.Cfg.ServerURL, err)
	}
	path := b.Cfg.ServerRoutedPath
	if path == "" && b.perServer {
		path = b.learnRouted()
	}
	if path == "" {
		return "", clientconfig.NoRoutedEndpointError(b.Cfg)
	}
	u.Path = path
	// scope.Query() stays scope-only (an empty set never produces a kbs= query);
	// the marker is added here so forward and the closing DELETE both carry it.
	q := scope.Query()
	if q != "" {
		q += "&"
	}
	if b.Guide {
		// No marker: the server answers initialize with its guide (D1097).
		u.RawQuery = strings.TrimSuffix(q, "&")
	} else {
		u.RawQuery = q + provisionedParam + "=" + provisionedValue
	}
	return u.String(), nil
}

// learnRouted asks one server of several for the routed path its cache does
// not have, so a server that was never synced does not fail beside the others.
func (b *Bridge) learnRouted() string {
	b.mu.Lock()
	path, failed := b.routedPath, time.Since(b.routedFailed) < routedRetry
	b.mu.Unlock()
	if path != "" || failed {
		return path
	}
	// Outside the lock: a silent server holds up no other message.
	h, err := client.New(b.Cfg.ServerURL, b.Token).WithInsecureHTTP(b.Cfg.InsecureHTTPAllowed()).Health(serverDeadline)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil && h.Routed() {
		b.routedPath = h.RoutedPath
	} else {
		b.routedFailed = time.Now()
	}
	return b.routedPath
}

// newRequest is the POST of one message to the routed endpoint: the token, the
// session id, the protocol version, the mirrored method and name headers and,
// for a tools/call, the author (D904). forward and the bridge's own exchanges
// (plugintools.go) build their requests here, so they cannot differ.
func (b *Bridge) newRequest(ctx context.Context, scope Scope, reqURL string, raw []byte, m message) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if err := b.authorize(req); err != nil {
		return nil, err
	}
	b.mu.Lock()
	sid, proto := b.sessionID, b.protocol
	b.mu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	if v := metaProtocol(m.Params); v != "" {
		proto = v
	}
	if proto != "" && m.Method != "initialize" {
		req.Header.Set("MCP-Protocol-Version", proto)
	}
	if m.Method != "" {
		req.Header.Set("Mcp-Method", m.Method)
		if name := mirroredName(m); name != "" {
			req.Header.Set("Mcp-Name", name)
		}
	}
	// Only a write names an author: the two git processes behind it cost about
	// 140 ms, nearly half of a one-shot `cartographer call`, and a read never
	// commits. An unknown or plugin tool counts as a write (fail closed).
	if m.Method == "tools/call" && client.ToolRequiresWrite(mirroredName(m)) {
		if a := b.author(scope, m.Params); a != "" {
			req.Header.Set(client.AuthorHeader, client.EncodeAuthor(a))
		}
	}
	return req, nil
}

// responseRewriter is what forward applies to the response of m: the unbound
// note on the handshake of an unbound read-write session, the plugin tools on
// the last page of tools/list. Nil when the response goes through untouched.
func (b *Bridge) responseRewriter(scope Scope, m message, unboundNote bool) func([]byte) []byte {
	switch {
	case unboundNote:
		return withUnboundNote
	case b.OneShot && m.Method == "tools/call" && mirroredName(m) == "kb_status":
		return withOneShotHint
	case m.Method == "tools/list" && len(b.Plugins) > 0:
		return func(body []byte) []byte { return b.mergePluginTools(scope, m, body) }
	}
	return nil
}

// verifyServer is client.VerifyServerContext; a variable so the package's own
// tests, whose stub servers are not /health-aware, can step over it. It is
// bounded by the request's context: the probe of a silent server must not
// outlive the session (#2464).
var verifyServer = client.VerifyServerContext

// authorize attaches the bearer token once an anonymous /health identified the
// configured server as a Cartographer server (client.VerifyServer); until then
// the request fails unsent. The /health shape is not authentication: the trust
// in the destination is the configured URL.
func (b *Bridge) authorize(req *http.Request) error {
	if b.Token == "" {
		return nil
	}
	if atomic.LoadInt32(&b.serverVerified) == 0 {
		if err := verifyServer(req.Context(), b.Cfg.ServerURL, b.Cfg.InsecureHTTPAllowed(), b.HTTP); err != nil {
			return err
		}
		atomic.StoreInt32(&b.serverVerified, 1)
	}
	req.Header.Set("Authorization", "Bearer "+b.Token)
	return nil
}

// forward POSTs one message to the routed endpoint and writes what comes back.
// release is called once the access check of a response that opens an event
// stream has passed, before the stream is relayed.
func (b *Bridge) forward(ctx context.Context, scope Scope, raw []byte, m message, release func()) {
	if b.multi() {
		b.route(ctx, scope, raw, m)
		return
	}
	reqURL, err := b.endpoint(scope)
	if err != nil {
		b.writeError(m.ID, -32000, err.Error())
		return
	}
	req, err := b.newRequest(ctx, scope, reqURL, raw, m)
	if err != nil {
		b.writeError(m.ID, -32000, err.Error())
		return
	}

	// The handshake of an unbound read-write session says it is unbound.
	rewrite := m.Method == "initialize" && scope.Unbound && !scope.ReadOnly
	fix := b.responseRewriter(scope, m, rewrite)

	resp, err := client.HTTPClient(b.HTTP, b.Cfg.InsecureHTTPAllowed()).Do(req)
	if err != nil {
		b.writeError(m.ID, -32000, client.UnreachableMessage(reqURL, err)+": "+err.Error())
		return
	}
	defer resp.Body.Close()
	// A plain 2xx answer is judged before the access check: a login page has no
	// confirmation header and says nothing about the server's version, so it
	// must not mark the server too old for the rest of the session. Only the
	// verdict, never the body, leaves before the check. A stream is not read
	// here: subscriptions/listen never ends.
	empty := resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent
	plain := resp.StatusCode >= 200 && resp.StatusCode < 300 &&
		(empty || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"))
	var body []byte
	if plain {
		if !empty {
			if body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody+1)); err != nil {
				b.brokenOff(m, reqURL, resp, err)
				return
			}
		}
		reason := client.NoResponseReason(resp, body, maxBody)
		switch {
		case reason == "":
		case m.isRequest():
			b.writeError(m.ID, -32000, reqURL+" "+reason)
			return
		case !empty && (len(body) > maxBody || client.Classify(body) == client.NotJSONRPC):
			// Nothing is owed an answer here: the cause goes to the log.
			b.logf("%s %s", reqURL, reason)
			return
		}
	}
	if !b.checkAccess(scope, resp) {
		b.answerLocally(serverTooOldScope(scope), m)
		return
	}
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		b.mu.Lock()
		b.sessionID = id
		b.mu.Unlock()
	}

	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		c := client.New(reqURL, b.Token).WithInsecureHTTP(b.Cfg.InsecureHTTPAllowed()).WithTokenEnv(b.Cfg.TokenEnv())
		msg := reqURL + " rejected the request: " + c.UnauthorizedError().Error()
		if b.Fixed != nil && b.Token == "" {
			// A fixed-scope run sends a bearer only for an explicit --token-env.
			msg += " (no token was sent: pass --token-env <VAR>)"
		}
		b.writeError(m.ID, -32000, msg)
	case resp.StatusCode == http.StatusTooManyRequests:
		// The attempt limiter: the same words, with Retry-After, as the client's
		// other paths; the message never carries the body (#2815).
		b.writeError(m.ID, -32000, client.TooManyAttempts(reqURL, resp).Error())
	case resp.StatusCode >= 300 && b.isolatedUnconfirmed(scope):
		// An older server ignores isolated=1 and its error text can name KBs
		// outside the folder (a 400 listing everything the token mounts): until
		// a response confirmed isolation, no error body is relayed.
		b.writeError(m.ID, -32000, fmt.Sprintf("%s returned HTTP %d", reqURL, resp.StatusCode))
	case resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent:
		// A notification or a client response: nothing to relay.
	case strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"):
		// A stream that carries no verdict (an error status) keeps the
		// serialization until forward returns.
		b.mu.Lock()
		confirmed := b.confirmedLocked(scope)
		b.mu.Unlock()
		if confirmed {
			release()
		}
		b.relayEvents(resp.Body, fix, m)
	default:
		if !plain {
			if body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody)); err != nil {
				b.brokenOff(m, reqURL, resp, err)
				return
			}
		}
		body = bytes.TrimSpace(body)
		kind := client.Classify(body)
		msg := fmt.Sprintf("%s returned HTTP %d: %s", reqURL, resp.StatusCode, body)
		switch {
		case m.isRequest() && kind != client.Response:
			// A plain 2xx one returned above: this is an error status.
			b.writeError(m.ID, -32000, msg)
			return
		case m.isRequest() && !client.Answers(body):
			// The client cannot match it: the server's message goes under the
			// request's id. After the access check, which the message is not
			// to leave ahead of.
			b.writeError(m.ID, -32000, fmt.Sprintf("%s answered HTTP %d with %s", reqURL, resp.StatusCode, client.Escape(client.Unmatched(body))))
			return
		case resp.StatusCode >= 300 && kind == client.NotJSONRPC:
			// What is owed no answer gets none, not even under the id of a
			// client reply: the cause goes to the log.
			b.logf("%s", msg)
			return
		}
		if len(body) > 0 {
			if m.Method == "initialize" && resp.StatusCode == http.StatusOK {
				b.noteInitializeResult(body)
			}
			out, ok := b.relayable(body, m)
			if !ok {
				if m.isRequest() {
					b.writeError(m.ID, -32000, reqURL+" answered another request")
				}
				return
			}
			if body = out; fix != nil {
				body = fix(body)
			}
			b.write(body)
		}
	}
}

// brokenOff reports an answer cut in transit: an error to a request, a log line
// for what is owed no answer.
func (b *Bridge) brokenOff(m message, reqURL string, resp *http.Response, err error) {
	msg := reqURL + " " + client.BrokenOffReason(resp, err)
	if !m.isRequest() {
		b.logf("%s", msg)
		return
	}
	b.writeError(m.ID, -32000, msg)
}

// relayEvents copies each complete `data:` event of an SSE response that is
// JSON-RPC to stdout; to a request, a batch that holds a response and a response
// without an id are held back.
// When the stream ends (broken or cut) without m's own response having been
// forwarded, m gets a -32000 error like the JSON branch does, so the client is
// never left waiting for an id.
func (b *Bridge) relayEvents(r io.Reader, fix func([]byte) []byte, m message) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxLine)
	var data []string
	answered := false // this request's response was forwarded
	unmatched := ""   // what a response without an id said
	flush := func() {
		if len(data) > 0 {
			ev := []byte(strings.Join(data, "\n"))
			data = nil
			switch kind := client.Classify(ev); {
			case kind == client.NotJSONRPC:
				b.logf("dropped an event of the response stream that is not JSON-RPC")
				return
			case m.isRequest() && kind == client.Batch:
				// Never the answer to one request, which gets an error instead.
				unmatched = "a batch to a single request"
				return
			case m.isRequest() && kind == client.Response && !client.Answers(ev):
				unmatched = client.Escape(client.Unmatched(ev))
				return
			}
			// Over several servers nothing follows a request's answer.
			if answered && b.perServer {
				return
			}
			out, ok := b.relayable(ev, m)
			if !ok {
				if client.Classify(ev) == client.Response {
					unmatched = "a response to another request"
				}
				return
			}
			ev = out
			var em message
			if json.Unmarshal(ev, &em) == nil && em.isResponse() && string(em.ID) == string(m.ID) {
				answered = true
			}
			if m.Method == "initialize" {
				b.noteInitializeResult(ev)
			}
			if fix != nil {
				ev = fix(ev)
			}
			b.write(ev)
		}
	}
	for sc.Scan() {
		t := strings.TrimRight(sc.Text(), "\r")
		switch {
		case t == "":
			flush()
		case strings.HasPrefix(t, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(t, "data:"), " "))
		}
	}
	// What is pending now is an event the stream never terminated (a broken
	// stream, or an EOF mid-event): truncated JSON, never forwarded. Notifications
	// relayed before do not answer the request, so it gets an error unless its
	// own response went through.
	if !answered && len(m.ID) > 0 {
		reason := "the response stream ended without a response"
		if err := sc.Err(); err != nil {
			reason = "the response stream broke: " + err.Error()
		}
		if unmatched != "" {
			reason = "the response stream carried " + unmatched
		}
		b.writeError(m.ID, -32000, reason)
	}
}

// relayable is what of a server's answer to m goes on the session's stdout.
// With several servers that is the response to m and notifications, rebuilt
// from the members checked here: a server never answers a call sent to another,
// nor asks the client anything, and its bytes could say both to a reader that
// takes member names in any case.
func (b *Bridge) relayable(raw []byte, m message) ([]byte, bool) {
	if !b.perServer {
		return raw, true
	}
	in, ok := envelope(raw)
	if !ok {
		return nil, false
	}
	out := map[string]json.RawMessage{"jsonrpc": json.RawMessage(`"2.0"`)}
	id, hasID := in["id"]
	keep := []string{"result", "error"}
	if method, call := in["method"]; call {
		var name string
		if hasID || json.Unmarshal(method, &name) != nil || name == "" {
			return nil, false
		}
		keep = []string{"method", "params"}
	} else {
		_, result := in["result"]
		_, failed := in["error"]
		if !m.isRequest() || !hasID || result == failed || !sameID(m.ID, id) {
			return nil, false
		}
		out["id"] = m.ID // as the client sent it
	}
	for _, k := range keep {
		if v, has := in[k]; has {
			out[k] = v
		}
	}
	body, err := json.Marshal(out)
	return body, err == nil
}

// envelope is the members of the object raw under their exact names. A name
// given twice, or a JSON-RPC one in another case, refuses the message.
func envelope(raw []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		name, isName := t.(string)
		var v json.RawMessage
		if err != nil || !isName || dec.Decode(&v) != nil {
			return nil, false
		}
		if _, twice := out[name]; twice || slices.ContainsFunc([]string{"jsonrpc", "id", "method", "params", "result", "error"}, func(k string) bool {
			return k != name && strings.EqualFold(k, name)
		}) {
			return nil, false
		}
		out[name] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	_, err := dec.Token()
	return out, errors.Is(err, io.EOF)
}

// sameID compares two ids as values: one string may be written in several ways.
func sameID(a, b json.RawMessage) bool {
	value := func(raw json.RawMessage) (v any) {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if dec.Decode(&v) != nil {
			return nil
		}
		return v
	}
	switch v := value(a).(type) {
	case string:
		return v == value(b)
	case json.Number:
		w, ok := value(b).(json.Number)
		if !ok || v == w {
			return ok
		}
		// A server echoes 1.0 as 1 and 2^63+1 as a float.
		x, errX := v.Float64()
		y, errY := w.Float64()
		return errX == nil && errY == nil && x == y
	}
	return false
}

// metaProtocol reads the 2026-07-28 revision's per-request protocol version.
func metaProtocol(params json.RawMessage) string {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	var v string
	_ = json.Unmarshal(p.Meta["io.modelcontextprotocol/protocolVersion"], &v)
	return v
}

// mirroredName is the value of the Mcp-Name header the 2026-07-28 revision
// mirrors from the body, for the three methods that carry one.
func mirroredName(m message) string {
	var p struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return ""
	}
	switch m.Method {
	case "tools/call", "prompts/get":
		return p.Name
	case "resources/read":
		return p.URI
	}
	return ""
}

// closeSession ends the server-side session, if the server opened one. The
// routed server is stateless and opens none, so this is normally a no-op; it
// keeps the bridge correct against a server that does. Best effort.
//
// Not done: the optional GET stream. Server notifications and requests that
// are not part of a POST response never reach the client; the routed server
// sends none (D737).
func (b *Bridge) closeSession() {
	b.mu.Lock()
	sid, scope := b.sessionID, b.scope
	b.mu.Unlock()
	if sid == "" || scope == nil || scope.None() {
		return
	}
	reqURL, err := b.endpoint(*scope)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, reqURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Mcp-Session-Id", sid)
	if err := b.authorize(req); err != nil {
		return
	}
	if resp, err := client.HTTPClient(b.HTTP, b.Cfg.InsecureHTTPAllowed()).Do(req); err == nil {
		resp.Body.Close()
	}
}

// SessionHintTail is the end of the server's kb_status.connection.hint
// (mcpserver routedConnectionHint) that only an agent session can act on;
// TestOneShotHintTailIsTheServers pins it to the server's text.
const SessionHintTail = ", then start a new agent session."

// withOneShotHint rewrites connection.hint in the kb_status result of body so
// that it ends at the command: a one-shot call has no session to restart. Any
// other body, or one that cannot be decoded, comes back untouched.
func withOneShotHint(body []byte) []byte {
	var env map[string]json.RawMessage
	if json.Unmarshal(body, &env) != nil || env["result"] == nil {
		return body
	}
	var res map[string]json.RawMessage
	if json.Unmarshal(env["result"], &res) != nil || res == nil {
		return body
	}
	var content []map[string]json.RawMessage
	if json.Unmarshal(res["content"], &content) != nil || len(content) == 0 {
		return body
	}
	var text string
	if json.Unmarshal(content[0]["text"], &text) != nil {
		return body
	}
	var st map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &st) != nil || st["connection"] == nil {
		return body
	}
	var conn map[string]json.RawMessage
	if json.Unmarshal(st["connection"], &conn) != nil || conn["hint"] == nil {
		return body
	}
	var hint string
	if json.Unmarshal(conn["hint"], &hint) != nil || !strings.Contains(hint, SessionHintTail) {
		return body
	}
	conn["hint"], _ = json.Marshal(strings.ReplaceAll(hint, SessionHintTail, "."))
	st["connection"], _ = json.Marshal(conn)
	t, err := json.Marshal(st)
	if err != nil {
		return body
	}
	content[0]["text"], _ = json.Marshal(string(t))
	res["content"], _ = json.Marshal(content)
	env["result"], _ = json.Marshal(res)
	out, err := json.Marshal(env)
	if err != nil {
		return body
	}
	return out
}
