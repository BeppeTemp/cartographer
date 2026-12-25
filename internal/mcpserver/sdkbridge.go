package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/BeppeTemp/cartographer/internal/configurator"
)

// This file is the seam between Cartographer's tool registry and the official
// MCP SDK (D168). Everything above it — Tool, ToolResult, RegisterKBTools and
// the ~7k lines of tool implementations — is unchanged; everything the
// protocol itself dictates (JSON-RPC framing, the era envelope, header
// mirroring, version negotiation, tools/list paging) now comes from the SDK
// instead of from protocol.go.
//
// The registry stays the source of truth rather than registering tools
// directly on an sdk.Server: Cartographer's authorization, audit and client
// roster are keyed on the tool name, the agent
// profile hides tools from tools/list while keeping them callable, and an
// unknown tool has a deliberately informative message (D151). None of those
// are protocol concerns, so they stay on this side of the seam and are applied
// by the wrappers below.

// sdkImplementation is the name/version pair the SDK reports as serverInfo.
// The name is the display name when one is set (D102: "cartographer:<kb>" on a
// multi-KB server), otherwise the historical bare "cartographer".
func (s *Server) sdkImplementation() *sdk.Implementation {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := "cartographer"
	if s.displayName != "" {
		name = s.displayName
	}
	return &sdk.Implementation{Name: name, Version: s.version}
}

// readOnlyInstructions is the initialize instructions of a read-only routed
// session: one sentence, so the agent knows why it has no write tool.
const readOnlyInstructions = "This session is read-only: the folder it was started in is bound to no KB, so only read tools are available. " +
	"Bind the folder with `cartographer workspace bind <provider> <path> --kb <name>` to write."

// readMinInstructions is the initialize instructions of an ?access=read-min
// connection (D1184). It names no CLI command: a generic client never gets one.
const readMinInstructions = "This connection is read-only: only the minimal reading tools are listed, " +
	"every other read tool (graph_path, lint, kb_status, work_list, artifact_list...) can still be called by name, " +
	"and every write is refused with read_only_profile."

// kbsReadOnlyInstructions is the instructions of a connection whose every KB is
// read-only (#1409). Generic wording: no CLI command.
const kbsReadOnlyInstructions = "This connection is read-only: its KBs are read-only on the client (access: read, a KB the folder reaches only by a binding's subtree, or a transversal KB outside a bound folder), so no write tool is listed and every write is refused with read_only_kb."

// readOnlyKBsSentence is the per-handshake sentence of a connection where only
// some KBs are read-only (#1409): the names come from the request context.
//
// reach are the names among them that the session only reaches (?reach=): they
// are read-only too, so the sentence names the others and says the reached ones
// are read-only, or "the others are writable" would be false for them. Without
// reach names the text is the one without the parameter.
func readOnlyKBsSentence(names, reach []string) string {
	var own []string
	for _, n := range names {
		if !containsString(reach, n) {
			own = append(own, n)
		}
	}
	switch {
	case len(reach) == 0 || len(own) == len(names):
		return "Read-only on this connection: " + strings.Join(names, ", ") + "; the others are writable."
	case len(own) == 0:
		return "The KBs reached read-only are read-only here; the others are writable."
	}
	return "Read-only on this connection: " + strings.Join(own, ", ") + " and the KBs reached read-only; the others are writable."
}

func (s *Server) sessionInstructions() string {
	if s.kbsReadOnly {
		return kbsReadOnlyInstructions
	}
	if s.readMinSession {
		return readMinInstructions
	}
	if s.readOnlySession {
		return readOnlyInstructions
	}
	return ""
}

// SDKServer returns the SDK server for this Server, building it on first use.
//
// It is built once and memoised because the SDK infers its advertised
// capabilities from the tools present at construction, and because tools are
// registered during mount, before any transport is served. Registering a tool
// after the first request would therefore not be reflected — which is exactly
// the lifecycle Cartographer already has (RegisterKBTools runs at mount).
func (s *Server) SDKServer() *sdk.Server {
	s.sdkOnce.Do(func() { s.sdkSrv = &sdkServerHandle{srv: s.buildSDKServer()} })
	return s.sdkSrv.srv
}

func (s *Server) buildSDKServer() *sdk.Server {
	srv := sdk.NewServer(s.sdkImplementation(), &sdk.ServerOptions{
		// Cartographer implements no optional capability: no prompts, no
		// resources, no completion, and logging has never been served. The SDK
		// defaults to advertising {"logging":{}} "for historical reasons", so
		// an explicit empty value is what keeps the advertised set honest —
		// D151's rule that a capability is advertised only where it is
		// implemented. Tools is set (empty) because the SDK adds
		// tools.listChanged to an absent one as soon as a tool exists, and the
		// tool list is fixed per session: this server never sends
		// notifications/tools/list_changed.
		Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
		// No Instructions here: the SDK server is memoised, so build-time text
		// would be stale and the same for every caller. guideMiddleware sets
		// them per handshake (D1097).
	})

	s.mu.Lock()
	names := append([]string(nil), s.toolsOrd...)
	s.mu.Unlock()

	for _, name := range names {
		s.mu.Lock()
		t := s.tools[name]
		s.mu.Unlock()
		if t == nil {
			continue
		}
		schema := t.InputSchema
		if schema == nil {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		var annotations *sdk.ToolAnnotations
		if t.ReadOnly {
			annotations = &sdk.ToolAnnotations{ReadOnlyHint: true}
		}
		var meta sdk.Meta
		if t.AlwaysLoad {
			meta = sdk.Meta(configurator.AlwaysLoadMeta())
		}
		srv.AddTool(&sdk.Tool{
			Meta:        meta,
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
			Annotations: annotations,
		}, s.sdkToolHandler(t.Name))
	}

	// Order matters: the SDK applies receiving middleware outermost-first, so
	// the gate runs before the roster records a request it may reject, and the
	// unknown-tool answer is produced before the SDK's own routing rejects the
	// name with a bare protocol error.
	srv.AddReceivingMiddleware(
		s.metadataGateMiddleware(),
		s.rosterMiddleware(),
		s.unknownToolMiddleware(),
		s.agentProfileMiddleware(),
		s.guideMiddleware(),
	)
	return srv
}

// sdkToolHandler wraps one registered tool as an SDK tool handler, reproducing
// the authorization, audit and error semantics tools/call had before the SDK
// carried the protocol.
//
// Every failure below returns a *result* with IsError set, never a Go error: a
// Go error out of an SDK ToolHandler becomes a JSON-RPC protocol error, which
// is a different thing on the wire and would change what every existing client
// sees for an ordinary denial or a failing tool.
func (s *Server) sdkToolHandler(name string) sdk.ToolHandler {
	return func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		ctx = withSurveyor(withSurveyorRun(withCallerAuthor(withCallerSession(withCallerClient(ctx, req), req), req), req), req)
		// The unknown-argument check runs inside the shared path, after the
		// unknown-tool answer and the authorization decision (#1279): a caller
		// that may not use the tool gets the denial, not a schema probe.
		// On a routed view the authorization is the target KB's and happens
		// only in the dispatch, so a faulted call asks it first (#2945).
		check := func(tool *Tool, args json.RawMessage) error {
			err := s.unknownArgumentsError(tool, args)
			if err != nil && s.targetRefusal != nil {
				if refused := s.targetRefusal(ctx, name, args); refused != nil {
					return refused
				}
			}
			return err
		}
		result, err := s.callToolChecked(ctx, name, json.RawMessage(req.Params.Arguments), check)
		if err != nil {
			return nil, err
		}
		return sdkResult(result), nil
	}
}

// kbRefusal is the refusal a KB's own authorization gives a routed call that the
// routed check faulted: a denial result, audited by that KB, not a -32602.
type kbRefusal struct {
	srv  *Server
	args json.RawMessage
	err  error
}

func (r *kbRefusal) Error() string { return r.err.Error() }

// unknownArgumentsError refuses, as JSON-RPC -32602 invalid params, a call that
// carries a top-level argument its tool's input schema does not declare (#1279):
// a typo such as `if_mach` would otherwise drop the check it was meant to
// request without a word. A schema that allows additional properties, or that
// declares no properties object, is not enforced; free-form nested objects are
// not entered.
func (s *Server) unknownArgumentsError(tool *Tool, args json.RawMessage) error {
	if tool == nil || len(args) == 0 {
		return nil
	}
	name := tool.Name
	if trimmed := bytes.TrimSpace(args); len(trimmed) > 0 && trimmed[0] != '{' && string(trimmed) != "null" {
		return &jsonrpc.Error{
			Code:    jsonrpc.CodeInvalidParams,
			Message: fmt.Sprintf("invalid params: arguments of tool %s must be an object", name),
		}
	}
	unknown, props := unknownArguments(tool, args)
	if len(unknown) == 0 {
		return nil
	}
	return &jsonrpc.Error{
		Code:    jsonrpc.CodeInvalidParams,
		Message: fmt.Sprintf("invalid params: unknown argument(s) %s for tool %s", strings.Join(unknown, ", "), name) + didYouMean(unknown, props),
	}
}

// unknownArguments are the top-level arguments of an object the tool's schema
// does not declare, sorted, and the declared properties.
func unknownArguments(tool *Tool, args json.RawMessage) ([]string, map[string]json.RawMessage) {
	schema := tool.InputSchema
	if schema == nil {
		schema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	var decl struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Additional json.RawMessage            `json:"additionalProperties"`
	}
	if json.Unmarshal(schema, &decl) != nil || decl.Properties == nil || string(decl.Additional) == "true" {
		return nil, nil
	}
	var given map[string]json.RawMessage
	if json.Unmarshal(args, &given) != nil {
		return nil, nil // not an object: the handler reports it
	}
	var unknown []string
	for k := range given {
		if _, ok := decl.Properties[k]; !ok && !(tool.AcceptsKB && k == routedKBArgument) && !slices.Contains(tool.HiddenArguments, k) {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown, decl.Properties
}

// didYouMean names the declared property an unknown key abbreviates (#2850):
// a key that is a prefix, or a "_"-suffix, of exactly one declared property
// (`id` for `concept_id`). A key with no match or with two matches gets no
// hint, and the refusal text is otherwise unchanged. A key that equals a
// declared property once underscores and case are ignored (`dryrun` for
// `dry_run`, #2857) is a match too. The unknown list is
// sorted, so the hint is deterministic.
func didYouMean(unknown []string, props map[string]json.RawMessage) string {
	type hint struct{ key, prop string }
	var hints []hint
	for _, k := range unknown {
		if len(k) < 2 { // `q` or an empty key is a prefix of too much to be a hint
			continue
		}
		var match string
		n := 0
		for p := range props {
			if strings.HasPrefix(p, k) || strings.HasSuffix(p, "_"+k) || foldArgName(p) == foldArgName(k) {
				match = p
				n++
			}
		}
		if n == 1 {
			hints = append(hints, hint{k, match})
		}
	}
	var parts []string
	for _, h := range hints {
		if len(hints) == 1 {
			parts = append(parts, "did you mean "+h.prop+"?")
		} else {
			parts = append(parts, h.key+": did you mean "+h.prop+"?")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "; " + strings.Join(parts, " ")
}

// foldArgName drops the underscores and the case of an argument name, so
// `dryrun` and `DryRun` fold to what `dry_run` folds to (#2857).
func foldArgName(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "_", ""))
}

// callTool performs one tools/call end to end: the unknown-tool answer, the
// authorization decision, the audit pair, and the tool itself. It is the whole
// of what Cartographer does with a tool call, with nothing about the wire in
// it, so the SDK handler, the unknown-tool middleware and the tests that used
// to reach the old dispatch entry point all share one path.
//
// It never returns a Go error: every failure is a result with IsError set. A
// Go error out of an SDK ToolHandler becomes a JSON-RPC protocol error, which
// is a different thing on the wire and would change what every existing client
// sees for an ordinary denial or a failing tool.
func (s *Server) callTool(ctx context.Context, name string, args json.RawMessage) ToolResult {
	result, _ := s.callToolChecked(ctx, name, args, nil)
	return result
}

// callToolChecked is callTool with an optional pre-dispatch check, run once
// the tool is known and the call is authorized, before the audit pair opens.
// A check error is audited as a denial (D119/D132) and returned as the Go
// error, which the SDK handler turns into a JSON-RPC protocol error; it is the
// only Go error this path produces. A *kbRefusal is instead answered and
// audited as the target KB's own denial.
//
// A panic anywhere below (authorization, the handler, the doctor nudge, the
// audit close) is turned into an "internal error" result (D1516): the go-sdk
// runs each request in its own goroutine with no recover, so one panic would
// end the process and every KB and agent on it. The stack is logged and an
// audit call already opened is closed with the internal-error outcome.
func (s *Server) callToolChecked(ctx context.Context, name string, args json.RawMessage, check func(*Tool, json.RawMessage) error) (res ToolResult, resErr error) {
	defer s.beginCall()()
	var open *auditCall // the audit call whose completion is still owed
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		log.Printf("cartographer: panic in tool %s: %v\n%s", name, r, debug.Stack())
		res, resErr = s.internalError(fmt.Sprintf(client.InternalErrorPrefix+": tool %s panicked", name)), nil
		if open != nil {
			func() {
				defer func() { _ = recover() }() // the audit close must not re-panic
				open.end(s, audit.OutcomeInternalErr, res)
			}()
		}
	}()
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}

	who := auditWhoOf(ctx)
	principal := who.id

	s.mu.Lock()
	tool := s.tools[name]
	s.mu.Unlock()

	if tool == nil {
		// D151: a client sees one message for "not registered", "hidden by the
		// agent profile" and "absent from this build", and only the server can
		// tell them apart. Arguments are deliberately not resolved or recorded
		// for a name this server has no allow-list entry for.
		msg := s.legacyToolMessage(ctx, name)
		if msg == "" {
			msg = removedToolMessage(ctx, name)
		}
		if msg == "" {
			msg = "tool not found: " + name
		}
		result := errorResult(msg)
		call, rejected, ok := s.beginAuditCall(ctx, who, name, false, nil)
		if !ok {
			return rejected, nil
		}
		call.end(s, audit.OutcomeUnknownTool, result)
		return result, nil
	}

	if key, ok := unambiguousArguments(args); !ok {
		// Refused before any other check reads them; the record names no resource.
		s.auditDenied(who, name, nil)
		return errorResult(denyAmbiguous(key).Error()), nil
	}

	if err := s.authorize(ctx, name, args); err != nil {
		// D119/D132: the denial is audited at the point the decision happens,
		// not where the call would have been dispatched.
		s.auditDenied(who, name, args)
		return errorResult(err.Error()), nil
	}

	if check != nil {
		if err := check(tool, args); err != nil {
			var refused *kbRefusal
			if errors.As(err, &refused) {
				refused.srv.auditDenied(who, name, refused.args)
				return errorResult(refused.Error()), nil
			}
			s.auditDenied(who, name, args)
			return ToolResult{}, err
		}
	}

	resources := extractResources(name, args)
	s.mu.Lock()
	refusalsOnly := s.auditRefusalsOnly
	hookReg, hookKB := s.hooks, s.kbName
	s.mu.Unlock()
	// A write the identity requirement will refuse never reaches a hook: no hook
	// call for a write that will be refused (D1974). A routed
	// view has no KB of its own here; the target KB's server decides.
	if s.toolWrites(name) && !isUnattended(ctx) {
		if msg := identityRefusal(ctx, s.kbRef); msg != "" {
			s.auditDenied(who, name, args)
			return errorResult(msg), nil
		}
	}
	// The write veto: after the core authorization, outside the KB lock (see
	// vetoWrite). A routed view leaves it to the target KB's server, so a routed
	// write calls the hooks once; with no hook configured this is a no-op.
	preview := tool.Previews != nil && tool.Previews(args)
	if !refusalsOnly && hookReg.Len() > 0 && s.toolWrites(name) && callWrites(tool, args) {
		extra, err := s.vetoWrite(ctx, hookReg, hookKB, name, args, resources, preview)
		if err != nil {
			s.auditDeniedWith("", who, name, args, extra)
			return errorResult(err.Error()), nil
		}
		resources = withAuditResources(resources, extra)
	}
	var call auditCall // zero: end is a no-op on a routed view, the target KB audits the pair
	var rejected ToolResult
	ok := true
	if !refusalsOnly {
		if preview {
			// Only a real dry run adds the resource: never through the
			// veto's target, which was built before this point.
			resources = withAuditResources(resources, map[string]string{"dry_run": "true"})
		}
		call, rejected, ok = s.beginAuditCall(ctx, who, name, tool.ReadOnly || preview, resources)
	}
	if !ok {
		// Required mode, attempt-phase append failed: reject before the tool
		// ever runs — see beginAuditCall.
		return rejected, nil
	}

	open = &call
	// After the audit attempt: touchActivity reads the clock, and a panic there
	// must still close the audit pair with internal_error (D1516).
	s.touchActivity(principal, auth.PrincipalFromContext(ctx).Kind == auth.KindSurveyor, name)
	if !refusalsOnly && hookReg.Len() > 0 {
		ctx = withHookRegistry(ctx, hookReg) // the resolver point, reached from the handler
	}
	result, err := tool.Handler(ctx, args)
	// The nudge runs before the audit closes: a panic in it leaves the call
	// open for the deferred recover, which audits the internal-error outcome
	// the client will see (D1516). The audit records the handler's result.
	nudged := result
	if err == nil {
		nudged = s.withDoctorNudge(ctx, name, result)
	}
	open = nil
	call.end(s, classifyOutcome(result, err), result)
	if err != nil {
		return s.internalError(client.InternalErrorPrefix + ": " + err.Error()), nil
	}
	return nudged, nil
}

// sdkResult converts Cartographer's ToolResult into the SDK's.
func sdkResult(r ToolResult) *sdk.CallToolResult {
	content := make([]sdk.Content, 0, len(r.Content))
	for _, block := range r.Content {
		content = append(content, &sdk.TextContent{Text: block.Text})
	}
	return &sdk.CallToolResult{Content: content, IsError: r.IsError}
}

// unknownToolMiddleware answers tools/call for a name this server did not
// register, so that the refusal carries D151's wording rather than the SDK's
// bare "unknown tool" protocol error. It is JSON-RPC -32602 (#1303); the call is
// still audited as an unknown tool.
//
// The distinction is D151's: a client sees one message for "not registered",
// "hidden by the agent profile" and "absent from this build", and only the
// server can tell them apart — which is how a documented capability once
// stayed unfound.
func (s *Server) unknownToolMiddleware() sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			params, ok := req.GetParams().(*sdk.CallToolParamsRaw)
			if !ok || params == nil {
				return next(ctx, method, req)
			}
			s.mu.Lock()
			_, known := s.tools[params.Name]
			s.mu.Unlock()
			if known {
				return next(ctx, method, req)
			}
			// The call is audited as an unknown tool (callTool), and refused as
			// JSON-RPC -32602 as the MCP spec has it (#1303).
			res := s.callTool(ctx, params.Name, params.Arguments)
			if len(res.Content) == 1 && strings.HasPrefix(res.Content[0].Text, "tool not found: ") {
				return nil, &jsonrpc.Error{
					Code:    jsonrpc.CodeInvalidParams,
					Message: "unknown tool " + strings.TrimPrefix(res.Content[0].Text, "tool not found: "),
				}
			}
			return sdkResult(res), nil
		}
	}
}

// metadataGateMiddleware is the fail-closed check that used to sit at the top
// of dispatchMethod: protocol metadata is not resource access, but a caller
// with no resolvable principal must still be denied rather than implicitly
// treated as having full access.
//
// tools/call is deliberately not gated here — it carries its own per-tool
// authorization in sdkToolHandler, where the tool name and arguments are
// available to the policy.
func (s *Server) metadataGateMiddleware() sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if isMetadataMethod(method) {
				if err := s.authorize(ctx, "", json.RawMessage(`{}`)); err != nil {
					// A denial is a JSON-RPC error here, where the old
					// hand-written dispatch returned a success envelope
					// carrying isError. isError is a tools/call concept: the
					// result types of tools/list and server/discover have no
					// place to put it, and a client that reads the envelope
					// literally saw a *successful* empty tool list where it
					// should have seen a refusal. A coded error is the shape
					// the spec has for this.
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: err.Error()}
				}
			}
			return next(ctx, method, req)
		}
	}
}

// rosterMiddleware records one request per dispatched call in the client
// roster (D132), keyed by the identity the SDK resolved from the request.
func (s *Server) rosterMiddleware() sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			// Notifications are not requests: they get no response and the
			// roster counts what clients ask of this server. Counting them
			// would also double every session, since the initialized
			// notification immediately follows initialize.
			if !strings.HasPrefix(method, "notifications/") {
				s.recordSDKRequest(method, req)
			}
			return next(ctx, method, req)
		}
	}
}

// guideMiddleware sets the instructions of an initialize and of a
// server/discover result (D1097): the operating guide of this connection, or
// what a provisioned one gets (sessionInstructions). The text is edited on the
// result, which the SDK builds fresh per call, rather than at build time: the
// SDK server is memoised and its views are shared by every URL that resolves to
// the same set, while the guide depends on the caller and on files read at each
// handshake. The discover result varies by caller, so it is not public.
func (s *Server) guideMiddleware() sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			res, err := next(ctx, method, req)
			if err != nil {
				return res, err
			}
			switch r := res.(type) {
			case *sdk.InitializeResult:
				r.Instructions = s.handshakeInstructions(ctx)
			case *sdk.DiscoverResult:
				r.Instructions = s.handshakeInstructions(ctx)
				r.CacheScope = "private"
			}
			return res, nil
		}
	}
}

// MetaAllTools is the _meta key of a tools/list request that asks for the
// advanced tools too, which the agent profile hides. It widens only that: the
// read-only and read-min filters and the authorization of a call are unchanged.
const MetaAllTools = "cartographer/allTools"

// agentProfileMiddleware hides advanced tools from tools/list while leaving
// them callable through tools/call (D65). The SDK lists every tool added to
// it, so the filter is applied to the result rather than at registration —
// registering them is what keeps them callable. A read-only routed session
// (readOnlySession) or a token view that writes nothing (tokenReadOnly) also
// drops every write tool from the list; those stay
// registered so a call is refused with a reason, not with "tool not found".
func (s *Server) agentProfileMiddleware() sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			res, err := next(ctx, method, req)
			if err != nil || method != "tools/list" {
				return res, err
			}
			s.mu.Lock()
			hide := s.agentProfile
			readOnly := s.readOnlySession || s.tokenReadOnly || s.kbsReadOnly
			readMin := s.readMinSession
			s.mu.Unlock()
			if p, ok := req.GetParams().(*sdk.ListToolsParams); ok && p != nil && p.Meta[MetaAllTools] == true {
				hide = false // `cartographer call --describe` (#2923)
			}
			if !hide && !readOnly && !readMin {
				return res, nil
			}
			list, ok := res.(*sdk.ListToolsResult)
			if !ok {
				return res, nil
			}
			if readMin {
				// The allowlist wins over the agent profile; order is readMinTools'.
				byName := make(map[string]*sdk.Tool, len(list.Tools))
				for _, t := range list.Tools {
					byName[t.Name] = t
				}
				kept := make([]*sdk.Tool, 0, len(readMinTools))
				for _, n := range readMinTools {
					if t, ok := byName[n]; ok {
						kept = append(kept, t)
					}
				}
				list.Tools = kept
				return list, nil
			}
			kept := make([]*sdk.Tool, 0, len(list.Tools))
			for _, t := range list.Tools {
				if hide && ToolAdvanced(t.Name) {
					continue
				}
				// A read-only session lists only what it may call; the call
				// itself is refused by the routed authorizer (denyUnboundFolder).
				if readOnly && s.toolWrites(t.Name) {
					continue
				}
				kept = append(kept, t)
			}
			list.Tools = kept
			return list, nil
		}
	}
}

// sdkHTTPHandler serves this Server over Streamable HTTP.
//
// Stateless and JSONResponse together reproduce the transport Cartographer has
// always offered and documents: every POST is self-contained, no session id is
// read or issued, and a request gets one complete JSON-RPC response rather
// than an event stream. They are not tuning knobs — a session-bearing or
// streaming server would be a different product contract (docs/transport-auth.md
// §Stateless behavior).
func (s *Server) sdkHTTPHandler() http.Handler {
	s.sdkHTTPOnce.Do(func() {
		s.sdkHTTP = sdk.NewStreamableHTTPHandler(
			func(*http.Request) *sdk.Server { return s.SDKServer() },
			&sdk.StreamableHTTPOptions{
				Stateless:    true,
				JSONResponse: true,
				// The SDK's DNS-rebinding guard answers a plain-text 403 to
				// any loopback listener reached with a non-loopback Host, token
				// or not, which breaks every same-host reverse proxy that keeps
				// Host. The rule is owned elsewhere: OriginGuard (same-origin),
				// and LoopbackHostGuard when a loopback listener has auth off;
				// with auth on the token is the access control
				// (docs/transport-auth.md §Origin).
				DisableLocalhostProtection: true,
			},
		)
	})
	return s.sdkHTTP
}

// sdkStdioRun serves this Server over stdio until the peer disconnects or ctx
// is cancelled. The reader and writer are adapted to the ReadCloser/WriteCloser
// the SDK transport wants; closing them is the caller's business, so the
// adapters' Close is a no-op.
func (s *Server) sdkStdioRun(ctx context.Context, reader io.Reader, writer io.Writer) error {
	pr, guarded, _ := guardStdio(reader, writer)
	defer pr.Close() // releases the guard goroutine when the session ends
	return s.SDKServer().Run(ctx, &sdk.IOTransport{
		Reader: nopReadCloser{pr},
		Writer: nopWriteCloser{guarded},
	})
}

type nopReadCloser struct{ io.Reader }

func (nopReadCloser) Close() error { return nil }

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// recordSDKRequest records one client-roster row (D132) for a dispatched
// request. Identity comes from what the SDK resolved: ClientInfo from the
// handshake or from the request's _meta, and the negotiated protocol version.
// A request that carries no identity is recorded as "unknown" rather than
// dropped — the roster's purpose is to show what is actually talking to this
// server, and an anonymous client is exactly the case an operator needs to
// see before retiring an era.
func (s *Server) recordSDKRequest(method string, req sdk.Request) {
	name, version := "unknown", "unknown"
	protocol := ""
	apply := func(info *sdk.Implementation) {
		if info == nil {
			return
		}
		if info.Name != "" {
			name = info.Name
		}
		if info.Version != "" {
			version = info.Version
		}
	}

	type identified interface {
		ClientInfo() *sdk.Implementation
		ProtocolVersion() string
	}
	if r, ok := req.(identified); ok {
		apply(r.ClientInfo())
		protocol = r.ProtocolVersion()
	}

	// initialize is the one request whose identity is not yet on the session:
	// the SDK adopts clientInfo as a *result* of handling it, and this
	// middleware runs before that. Reading the params directly is what keeps a
	// client from being filed as "unknown" on the very request that introduces
	// it — which would put a spurious anonymous row in front of every real one.
	if p, ok := req.GetParams().(*sdk.InitializeParams); ok && p != nil {
		apply(p.ClientInfo)
		if protocol == "" {
			protocol = p.ProtocolVersion
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roster.record(name, version, protocol, eraForProtocol(protocol), s.now())
}

// eraForProtocol labels a roster row with the era its protocol version belongs
// to. The label is what makes the roster answer the only question it exists to
// answer — whether anything still speaks the old era (issue #118) — now that
// the SDK, not Cartographer, decides how each request is framed.
func eraForProtocol(protocolVersion string) protocolEra {
	if protocolVersion == ProtocolVersion20260728 {
		return era20260728
	}
	return eraHandshake
}

// sdkServerHandle boxes the memoised SDK server so Server's zero value stays
// usable (a nil handle simply means "not built yet").
type sdkServerHandle struct{ srv *sdk.Server }
