// Package mcpserver implements the control plane: the MCP protocol over stdio
// and Streamable HTTP, and the tool registry that exposes a KB to an agent.
//
// The tools are split by domain across tools_*.go and registered by
// RegisterKBTools; readonly.go classifies each one read or read-write, and
// gitwrap.go wraps every write in the per-KB lock, the commit and the git sync,
// so a tool handler never does any of that itself.
package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// requestContext is an alias kept package-local so every tool implementation
// receives the transport request context without importing context itself.
type requestContext = context.Context

// Tool describes an MCP tool registered in the server.
type Tool struct {
	Name        string
	Description string
	// ResourceClass declares the authorization shape of this tool. It is
	// assigned from the exhaustive registry inventory before registration;
	// unknown tools are rejected rather than inheriting a permissive default.
	ResourceClass string
	// Plugin names the plugin whose server script registered this tool; empty
	// for a core tool. A plugin tool is a whole-KB tool that writes exactly
	// when ReadOnly is false, and the dispatch gates read that through
	// Server.toolShape, never the static name table.
	Plugin string
	// Atlas is set only by RegisterPluginTools, from a tool registered atlas=True:
	// with Plugin and ReadOnly, the one input of the Atlas relay (uiapi_pluginrelay.go).
	Atlas bool
	// ReadOnly marks tools that never mutate KB content (safe under a read-only
	// scope token). See ToolRequiresWrite and the readOnlyTools golden test.
	ReadOnly bool
	// InputSchema is the JSON Schema for the "arguments" parameter.
	InputSchema json.RawMessage
	// GitWrapped is set by gitWrap: the tool commits (and syncs) after a
	// successful call, so it accepts the optional `reason` argument (D272).
	GitWrapped bool
	// OwnsCommit marks a tool that commits without gitWrap (git_conflict_resolve
	// takes the KB lock and finalizes the merge itself). With GitWrapped it is
	// what the write veto calls a writing tool (callWrites).
	OwnsCommit bool
	// WritesNothing, when set, reports that this call of a committing tool
	// writes nothing (kb_repair in dry run), so the write veto skips it.
	WritesNothing func(args json.RawMessage) bool
	// Previews, when set, reports that this call of a gitWrapped tool is a
	// preview (concept_batch dry_run): gitWrap runs it up to the write gate and
	// restores the tree to HEAD instead of committing. It is the opposite of
	// WritesNothing: the call does write the tree and is judged by the write
	// veto (callWrites ignores it), so never set WritesNothing for a preview,
	// which would hide it from the hooks. The restore stays in gitWrap, under
	// the KB lock; a handler never restores, and no hook runs under the lock
	// (TestNoHookUnderTheLock).
	Previews func(args json.RawMessage) bool
	// AcceptsKB is set on a routed tool: its handler strips and resolves `kb`
	// even when the schema does not declare it (a one-KB URL), so the
	// unknown-argument check lets it through (#1279).
	AcceptsKB bool
	// HiddenArguments lists top-level arguments the handler accepts but the
	// InputSchema deliberately does not declare (tools/list budget, D285), such
	// as the `map` alias of map_create (#836). The unknown-argument check
	// (#1279) lets them through; they stay out of tools/list.
	HiddenArguments []string
	// AlwaysLoad marks an entry tool (configurator.EntryTools, D1724):
	// buildSDKServer lists it with the vendor `alwaysLoad` _meta keys, so a
	// client that hides MCP tools behind a tool search or a code mode still
	// declares it. A test pins the flag to the one list.
	AlwaysLoad bool
	// Handler receives the request context and raw parameters (JSON object)
	// and returns a result and application error. Application errors go in
	// the ToolResult (isError:true), not as Go errors.
	Handler func(context.Context, json.RawMessage) (ToolResult, error)
	// AfterCommit is gitWrap's: called under the KB lock once the commit of a
	// successful call was attempted without error (res.CommitSHA is empty when
	// nothing changed). It is not called when the call failed, was refused or
	// the commit failed, so state that must follow only a commit that held
	// (the repair rotation cursor) is advanced here.
	AfterCommit func(res ToolResult)
}

// Server is the MCP stdio server.
type Server struct {
	version string
	// feedback is the operator's feedback.destination (feedback.go).
	feedback feedback.Destination
	// reads is the KB's read-access log, set by RegisterKBTools; FlushReadAccess
	// writes it at shutdown (D1529). Nil on a server with no KB tools.
	reads *readAccessLog
	// latestVersion reports a newer release when one is known (D254,
	// latestrelease.go). Nil means never known.
	latestVersion func() string
	tools         map[string]*Tool
	// calls is how many calls run right now (calls.go).
	calls    atomic.Int64
	toolsOrd []string // maintains registration order for tools/list
	// agentProfile hides advanced tools (advancedToolNames, D65) from
	// tools/list; they remain callable via tools/call. Zero value = full list,
	// so New() keeps its historical behavior; `serve` always sets "agent"
	// (D906: there is no setting for it).
	agentProfile bool
	// displayName, when non-empty, overrides the "cartographer" literal
	// reported as serverInfo.name by initialize (D102). Set via
	// SetDisplayName.
	displayName string
	// kbRef is the KB this server's tools were registered against, kept so
	// non-MCP read adapters in this package (the UI API) can reach the data
	// plane of a mounted KB. Nil for a server built without RegisterKBTools:
	// an adapter then treats the KB as absent rather than assuming one.
	kbRef *kb.KB
	// autoRepairCursor is the last concept the background repair's concept
	// stage processed while more than a quota qualified; the next run resumes
	// after it. In memory only; touched under the KB lock.
	autoRepairCursor string
	// autoRepairQuota overrides autoRepairLimit when positive (tests).
	autoRepairQuota int
	// repairLimit bounds the background repair runs of the process
	// (SetRepairLimiter); nil means no limit.
	repairLimit repairLimiter
	// repairDelegation answers which live surveyors own this KB's repair; the
	// timer skips its run while it is non-empty (SetRepairDelegation).
	repairDelegation func() []string
	// autoRepairRecheck overrides autoRepairRecheck when positive (tests).
	autoRepairRecheckFor time.Duration
	// surveyorRepairs is when this server last served a successful
	// kb_repair check "auto" to each principal (noteSurveyorRepair): the
	// observation the handover needs. In memory; a restart forgets it.
	surveyorRepairMu sync.Mutex
	surveyorRepairs  map[string]time.Time
	// delegationLogged is the last delegation answer the loop logged (only the
	// loop goroutine touches it).
	delegationLogged string
	// autoRepairOff is true when maintenance.auto_repair switched the
	// background repair off (SetAutoRepairEnabled). The zero value is on, the
	// default.
	autoRepairOff bool
	// kbArtifacts is what the UI API's artifact routes need beside kbRef to
	// list the KB's artifacts as artifact_list and sync do (D238): the
	// artifact signer. Set with kbRef.
	kbArtifacts artifactSource
	// conformance is the KB's lint and review cache, shared by kb_status and
	// the doctor nudge (D299); nudgedAt is when the nudge last went out to
	// each MCP session (D358), guarded by mu. Set with kbRef.
	conformance *conformanceCache
	// artifactRefs caches which artifacts read each concept, for the Atlas's
	// concept panel (artifactsReading).
	artifactRefs artifactRefsCache
	nudgedAt     map[string]time.Time
	// uiSearch is the search tool's handler without the search-miss log: the
	// Atlas searches as the reader types, and every keystroke that matches
	// nothing would otherwise be recorded as a knowledge gap. Set with kbRef.
	uiSearch func(requestContext, json.RawMessage) (ToolResult, error)
	// policyKB is the mounted logical KB name used by authorization rules
	// (SetPolicyKB); it lets the authorizer resolve the right KB even before
	// RegisterKBTools sets kb.KB.AuthName.
	policyKB string
	// connKBs are the KBs a routed connection serves (buildRouted), used only
	// to name the KB in the legacy prefixed-tool message (D320). Empty on a
	// per-KB server, which names policyKB instead.
	connKBs []string
	// connKB resolves a name of connKBs to its KB, for the guide (D1097).
	// Installed by buildRouted; nil on a per-KB server, which uses kbRef.
	connKB func(name string) *kb.KB
	// guideBundle is the bundled skills FS the guide lists procedures from
	// (#1316); nil means no list. Set by RegisterKBTools, copied to a routed view.
	guideBundle fs.FS
	// readOnlySession marks a routed connection that asked for ?access=read:
	// tools/list carries no write tool and a call to one is refused with
	// denyUnboundFolder. Set once by buildRouted, before the server is served.
	readOnlySession bool
	// readMinSession marks a routed connection that asked for ?access=read-min
	// (D1184): tools/list carries only readMinTools, a write is refused with
	// denyReadOnlyProfile. Set once by buildRouted.
	readMinSession bool
	// kbsReadOnly marks a routed view whose every KB is read-only on the client
	// (?readonly= naming the whole set, #1409): like readOnlySession, no write
	// tool is listed, but the refusal is read_only_kb. Set once by buildRouted.
	kbsReadOnly bool
	// tokenReadOnly marks a routed view for a principal that can write none of
	// the connection's KBs (D1096): tools/list carries no write tool, but the
	// call is not refused here: it reaches the target KB, which answers
	// read_only_token. Unlike readOnlySession it sends no instructions.
	tokenReadOnly bool
	// authorizer is installed during KB tool registration (installPolicy). It
	// is a closure over immutable registration dependencies, never mutable
	// request-global state.
	authorizer func(context.Context, string, json.RawMessage) error
	// auditLog, if set (SetAuditLog), records an attempt+completion event pair
	// for every tools/call dispatched through this server (D119). Nil (the
	// default) means auditing is off — byte-identical to pre-D119 behaviour.
	auditLog *audit.Log
	// auditRefusalsOnly marks the routed view (SetRefusalAuditLog): it audits
	// the calls it refuses itself and leaves the pair of a call it dispatches
	// to the target KB's server, so a dispatched call is recorded once.
	auditRefusalsOnly bool
	// hooks is the registry of the operator's hooks (SetHooks); nil means none.
	hooks *hooks.Registry
	// blockingSinks are the audit_sink hooks in blocking mode (SetBlockingAuditSinks).
	blockingSinks []*hooks.Sink
	// kbName identifies the KB this server serves, recorded on every audit
	// event. Set via SetKBName at mount time.
	kbName string
	// registryInfo is the source of kb_status' `registry` block
	// (SetRegistryInfo); nil when no registry can speak of this KB.
	registryInfo func(name string) (RegistryInfo, bool)
	// transport is the fixed transport ("stdio" or "http") this Server
	// instance dispatches over, recorded on every audit event. Set via
	// SetTransport at mount time.
	transport string
	// roster tracks per-client request counts, keyed by (clientName,
	// clientVersion, protocolVersion, era). Guarded by mu.
	roster *clientRoster
	// now returns the current time; defaulted to time.Now in New, overridable
	// in tests for determinism.
	now func() time.Time
	mu  sync.Mutex

	// activity is the unix-nanosecond time of the last tool call that counts
	// as someone using this KB (zero = never); see touchActivity.
	activity atomic.Int64
	// liveSurveyor reports whether a principal currently has a live surveyor
	// declaration (uiapi_surveyors.go). Nil when no store is wired (stdio,
	// tests): every principal then counts as activity.
	liveSurveyor func(principal string) bool
	// atlasURL is the Atlas address of the HTTP server that mounted this KB,
	// read at request time ("" when no Atlas is served); nil under stdio.
	atlasURL func() string

	// autoRepairTrigger asks the background repair for a run after a git pull
	// moved HEAD (D355). Buffered, so a signal never blocks the pull; created
	// by StartAutoRepair. autoRepairPullGap is the debounce between runs
	// (overridable in tests).
	autoRepairTrigger chan struct{}
	// autoRepairCancel ends the loop StartAutoRepair started and
	// autoRepairDone closes when it has returned; nil when none was started.
	autoRepairCancel  context.CancelFunc
	autoRepairDone    chan struct{}
	autoRepairPullGap time.Duration
	// autoRepairAfter replaces time.After for the debounce; nil in production.
	autoRepairAfter func(time.Duration) <-chan time.Time

	// sdkOnce/sdkSrv memoise the official-SDK server this Server is served
	// through (D168). Built on first use, from the tools registered at mount.
	sdkOnce sync.Once
	sdkSrv  *sdkServerHandle

	sdkHTTPOnce sync.Once
	sdkHTTP     http.Handler

	// targetRefusal, set on a routed view only, is the target KB's refusal of a
	// call, or nil (see MultiKBServer.targetRefusal).
	targetRefusal func(ctx context.Context, tool string, args json.RawMessage) error
}

// authLocalContext returns a context carrying an explicit local-admin
// principal, used for auth-disabled HTTP and trusted stdio transports so
// handlers never infer authority from a missing context value.
func authLocalContext() context.Context {
	return auth.ContextWithPrincipal(context.Background(), auth.LocalAdminPrincipal())
}

// SetAuthorizer installs the transport-neutral policy gate used by both HTTP
// and stdio dispatch. A nil authorizer is fail-closed for non-admin callers.
func (s *Server) SetAuthorizer(fn func(context.Context, string, json.RawMessage) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authorizer = fn
}

// authorize resolves the transport-neutral policy decision for tool
// (already prefix-stripped) against args. name=="" gates protocol metadata
// calls (initialize/ping/tools/list): any resolved principal, even a
// restricted one, is enough as long as it can reach the KB in some way. A
// missing principal (no authorizer installed and no admin context) is fail
// closed rather than treated as full access.
func (s *Server) authorize(ctx context.Context, name string, args json.RawMessage) error {
	s.mu.Lock()
	fn := s.authorizer
	s.mu.Unlock()
	if fn == nil {
		if auth.PrincipalFromContext(ctx).Policy.Admin {
			return nil
		}
		return deny(denyNoPrincipal)
	}
	return fn(ctx, name, args)
}

// New creates a new Server with the given version.
func New(version string) *Server {
	return &Server{
		version: version,
		tools:   make(map[string]*Tool),
		roster:  newClientRoster(),
		now:     time.Now,
	}
}

// SetToolsProfile selects which tools tools/list advertises: "agent" hides
// the advancedToolNames set, anything else ("full", "") advertises everything.
// tools/call is unaffected — hidden tools stay callable by name.
func (s *Server) SetToolsProfile(profile string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentProfile = profile == "agent"
}

// SetDisplayName overrides the serverInfo.name reported by initialize
// (D102). Empty (the default) keeps the historical "cartographer".
func (s *Server) SetDisplayName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.displayName = name
}

// SetPolicyKB sets the mounted logical KB name used by authorization rules.
func (s *Server) SetPolicyKB(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policyKB = name
}

// PolicyKB returns the mounted logical KB name set by SetPolicyKB.
func (s *Server) PolicyKB() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policyKB
}

// SetAuditLog attaches the operational audit sink (D119): every subsequent
// tools/call dispatched through this Server records an attempt event before
// the tool runs and a completion event afterward (internal/mcpserver/audit.go).
// nil (the default, unchanged from pre-D119) leaves auditing off.
func (s *Server) SetAuditLog(l *audit.Log) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auditLog = l
}

// SetRefusalAuditLog attaches the audit sink to a routed view (D288), which
// records only what it refuses itself, before any KB server sees the call:
// the argument checks, the profile and read-only gates, a missing or foreign
// `kb`, a tool the target KB lacks. A call it dispatches is audited by the
// target KB's server, as before.
func (s *Server) SetRefusalAuditLog(l *audit.Log) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auditLog = l
	s.auditRefusalsOnly = true
}

// SetKBName records the KB name (config.KBSpec-resolved) attributed to every
// audit event this Server emits (D119).
func (s *Server) SetKBName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kbName = name
}

// SetTransport records the fixed transport ("stdio" or "http") attributed to
// every audit event this Server emits (D119). A Server instance only ever
// dispatches over one transport for its whole lifetime.
func (s *Server) SetTransport(transport string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transport = transport
}

// ClientStats returns a snapshot of the client roster: a slice of ClientStat
// rows sorted deterministically by (ClientName, ClientVersion, ProtocolVersion,
// Era), plus the overflow counter. The returned slice is a copy — callers may
// inspect it without holding s.mu.
func (s *Server) ClientStats() ([]ClientStat, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.roster.stats()
}

// Tools returns a snapshot of all registered tools, keyed by name (for
// introspection/tests, e.g. the ReadOnly golden test).
func (s *Server) Tools() map[string]Tool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Tool, len(s.tools))
	for name, t := range s.tools {
		out[name] = *t
	}
	return out
}

// FlushReadAccess writes the read-access log now. The five-minute flush inside
// the log bounds what a crash loses; a clean stop calls this so it loses
// nothing (D1529).
func (s *Server) FlushReadAccess() {
	if err := s.reads.save(); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: read-access log: shutdown flush failed: %v\n", err)
	}
}

// hasTool reports whether this server registered the tool.
func (s *Server) hasTool(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.tools[name]
	return ok
}

// RegisterTool registers an MCP tool. Overwrites if the same name is already
// registered.
func (s *Server) RegisterTool(t Tool) {
	// Counted here too: the UI API calls a Handler directly, past callTool.
	if h := t.Handler; h != nil {
		t.Handler = func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			defer s.beginCall()()
			return h(ctx, args)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tools[t.Name]; !exists {
		s.toolsOrd = append(s.toolsOrd, t.Name)
	}
	s.tools[t.Name] = &t
}

// Run starts the read/write loop on reader/writer under an explicit
// local-admin principal (trusted stdio transport).
// Blocks until EOF on reader or a fatal I/O error.
// Diagnostic logs (if needed) must go to stderr, not to the writer.
func (s *Server) Run(reader io.Reader, writer io.Writer) error {
	return s.RunContext(authLocalContext(), reader, writer)
}

// RunContext starts the read/write loop on reader/writer under ctx, the
// given request context (which must carry the caller's principal —
// PrincipalFromContext returns the zero value, fail-closed, otherwise).
func (s *Server) RunContext(ctx context.Context, reader io.Reader, writer io.Writer) error {
	return s.sdkStdioRun(ctx, reader, writer)
}

// isMetadataMethod reports whether the method is protocol metadata rather than
// resource access.
func isMetadataMethod(m string) bool {
	switch m {
	case "initialize", "ping", "tools/list", "server/discover":
		return true
	}
	return false
}
