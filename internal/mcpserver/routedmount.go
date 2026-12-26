package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// routedmount.go (D187) — one endpoint for a multi-KB server.
//
// A client that uses N Knowledge Bases pays N copies of the same tool schemas
// in its fixed context, on every model round-trip: measured against a running
// server with three KBs, tools/list returned 82,341 bytes of which two thirds
// were duplicates. D102's tool-name prefix makes multi-KB *work* on a
// flat-namespace client; the D65/D123 agent profile shrinks the set *per
// mount*. Neither removes the duplication, because the duplication is the
// mount topology.
//
// The routed mount registers the union of the mounted KBs' tool descriptors
// exactly once and carries the KB as an explicit `kb` tool argument. It is
// additive over the per-KB plumbing: MountKB and the ?kb=/
// /mcp/<name> endpoints keep answering as before. Since D288 it is the only
// topology written into agent clients, and a connection may narrow it to a
// subset of the KBs with ?kbs= (one KB: no `kb` argument at all).
//
// Everything that is per-KB is resolved *after* `kb`: the read/write
// classification, the auth policy (D118), the git lock and commit wrapper, the
// audit record's KB, and whether a gated tool exists at all. That is achieved
// by dispatching into the target KB's own Server.callTool, which is the whole
// of what a per-KB endpoint does with a call — so the routed path cannot drift
// from the per-KB one.

// RoutedMountPath is the URL path the routed mount is served on. It is
// deliberately not /mcp: a bare /mcp already auto-routes a single-KB server and
// requires ?kb= otherwise, and overloading it would make the same URL mean two
// different things depending on configuration.
const RoutedMountPath = "/mcp/routed"

// routedKBArgument is the tool argument naming the KB a call is for.
const routedKBArgument = "kb"

// EnableRoutedMount builds the routed mount over the KBs already mounted on m.
// Call it after every MountKB. It returns an error when no KB
// is mounted; on success the routed endpoint is served alongside the per-KB
// ones.
//
// D288: the routed mount is the one agent-facing topology. The connection
// chooses its KB set (`?kbs=`, see routedForReadOnly): with the default binding the
// schemas carry a required `kb` enum, with a single KB they carry no `kb` at
// all. The caller (serve.go) skips a KB named like the endpoint's own path
// before mounting it, so no name can shadow the route here.
func (m *MultiKBServer) EnableRoutedMount(version string, setup func(s *Server)) error {
	cur := m.set()
	if len(cur.servers) == 0 {
		return errors.New("routed mount: no KB is mounted")
	}
	m.routedVersion = version
	m.routedSetup = setup
	names := cur.mountedNames()
	next := &mountSet{gen: cur.gen, servers: cur.servers, kbs: cur.kbs, routedNames: names, views: &routedViewCache{byKey: map[string]*Server{}}}
	next.routed = m.buildRouted(next, names, routedNormal)
	next.views.byKey[routedViewKey(names, routedNormal)] = next.routed
	m.mounted.Store(next)
	return nil
}

// AccessReadValue is an accepted value of the routed endpoint's `access`
// query parameter. Absent keeps the connection's normal access.
const AccessReadValue = "read"

// AccessReadMinValue is the second accepted value of `access` (D1184): read-only,
// and tools/list narrowed to the minimal reading profile (readMinTools).
const AccessReadMinValue = "read-min"

// ProvisionedParam and ProvisionedValue are the routed endpoint's `provisioned`
// query parameter (D1097): a client that has the managed instructions block
// sends it, and gets no operating guide in `initialize`. Absent or empty means
// "not provisioned": the connection gets the guide. A server that predates the
// parameter ignores it (unknown query parameters are ignored), so a client
// always sends it.
const (
	ProvisionedParam = "provisioned"
	ProvisionedValue = "1"
)

// IsolatedParam and IsolatedValue are the routed endpoint's `isolated` query
// parameter (D2769): a folder bound as isolated asks the server to
// name no KB outside the session's own set. The server confirms it with
// IsolatedHeader on every response it serves; a server that predates the
// parameter ignores it and serves a session that names every readable KB, so a
// client that asked checks the header and fails closed without it.
const (
	IsolatedParam  = "isolated"
	IsolatedValue  = "1"
	IsolatedHeader = "Cartographer-Isolated"
)

// AccessHeader is set on every response of a read-only routed session. A bridge
// that asked for ?access=read checks it: a server that predates the parameter
// ignores it and would serve a read-write session without saying so.
const AccessHeader = "Cartographer-Access"

// ReadonlyParam and ReadonlyHeader are the routed endpoint's `readonly` query
// parameter (#1409): the KBs the client set read-only. The response header
// lists the names actually applied (sorted, present even when empty) so a bridge
// can tell a server that predates the parameter, which ignores it, from one that
// honoured it.
const (
	ReadonlyParam  = "readonly"
	ReadonlyHeader = "Cartographer-Readonly"
)

// ReachParam is the routed endpoint's `reach` query parameter: the KBs of the
// effective set the client only reaches read-only (its subtree, trade and
// transversal KBs, not bound by the folder). It only shortens the guide: those
// KBs are named on one line instead of a routing paragraph each. It is never
// read for access, never confirmed by a header (a server that predates it
// ignores it and sends the full guide) and never a 400.
const ReachParam = "reach"

// routedMode is how a routed view treats writes (D1096). It is part of the
// view's cache key, so the cached Server never depends on who asks.
type routedMode int

const (
	// routedNormal lists every tool; the target KB decides each call.
	routedNormal routedMode = iota
	// routedTokenReadOnly is the view of a principal that can write none of
	// the set: no write tool is listed, and a call to one falls through to the
	// target KB, which refuses with read_only_token. No instructions.
	routedTokenReadOnly
	// routedBridgeReadOnly is the bridge's twin (?access=read, D1018): no
	// write tool, the workspace-bind sentence, and a call to a write tool is
	// refused with unbound_folder at this level.
	routedBridgeReadOnly
	// routedReadMin is ?access=read-min (D1184): no write tool, only the
	// readMinTools listed (the other read tools stay callable by name), and a
	// call to a write tool is refused with read_only_profile at this level.
	routedReadMin
	// routedKBsReadOnly is ?readonly= naming every KB of the set (#1409): no
	// write tool, and a write is refused with read_only_kb at this level. A
	// strict subset is not a mode: it rides the request context.
	routedKBsReadOnly
)

// denyNoReadableKBHint is the hint of the denied view: it names no KB.
const denyNoReadableKBHint = "the token has no read access to any KB this server serves"

// buildRouted assembles the routed server for one effective KB set: the union
// of those KBs' tools, once, with the schemas shaped for that set. The mode
// shapes the read-only views (see routedMode). An empty set is the denied
// view: no tool, and every metadata call is refused.
func (m *MultiKBServer) buildRouted(ms *mountSet, set []string, mode routedMode) *Server {
	routed := New(m.routedVersion)
	routed.readOnlySession = mode == routedBridgeReadOnly
	routed.tokenReadOnly = mode == routedTokenReadOnly
	routed.readMinSession = mode == routedReadMin
	routed.kbsReadOnly = mode == routedKBsReadOnly
	routed.SetDisplayName("cartographer")
	routed.SetFeedback(m.feedback)
	routed.connKBs = append([]string(nil), set...)
	routed.targetRefusal = m.targetRefusal(ms, set)
	routed.connKB = func(name string) *kb.KB {
		if srv := ms.servers[name]; srv != nil {
			return srv.kbRef
		}
		return nil
	}
	for _, n := range set {
		if srv := ms.servers[n]; srv != nil && srv.guideBundle != nil {
			routed.guideBundle = srv.guideBundle
			break
		}
	}
	if m.routedSetup != nil {
		m.routedSetup(routed)
	}
	// The real authorization decision belongs to the target KB and is taken
	// inside its own callTool, after `kb` has been resolved. What this
	// authorizer still has to answer is the metadata gate (initialize, ping,
	// tools/list): a caller with no resolvable principal must be denied rather
	// than implicitly treated as having full access. The set is already the
	// KBs the principal reads (routedForReadOnly), so this is defence in depth (D1096).
	routed.SetAuthorizer(func(ctx context.Context, tool string, args json.RawMessage) error {
		if tool != "" {
			// Fail-closed: an unknown name requires write (ToolRequiresWrite).
			if routed.toolWrites(tool) {
				switch code, target := sessionWriteDenial(ctx, mode, set, args); code {
				case "":
				case denyReadOnlyKB:
					return deny(code, readOnlyKBHint(ctx, target))
				default:
					return deny(code)
				}
			}
			return nil
		}
		if len(set) == 0 {
			return deny(denyNoKBAccess, denyNoReadableKBHint)
		}
		var lastErr error = deny(denyNoPrincipal)
		for _, name := range set {
			if err := ms.servers[name].authorize(ctx, "", args); err == nil {
				return nil
			} else {
				lastErr = err
			}
		}
		return lastErr
	})
	for _, t := range m.unionTools(ms, set, mode, routed) {
		routed.RegisterTool(t)
	}
	return routed
}

// sessionWriteDenial is the code the connection itself refuses a write with,
// "" when it does not; target is the KB a read_only_kb refusal names. A write
// that passes here is still decided by the target KB's policy.
//
// The routed authorizer and the `access` of kb_status (withSessionAccess) both
// ask it: a new session limit goes here, or `access` promises a refused write.
func sessionWriteDenial(ctx context.Context, mode routedMode, set []string, args json.RawMessage) (code, target string) {
	switch mode {
	case routedBridgeReadOnly:
		return denyUnboundFolder, ""
	// A write is refused here, not left to the target KB: a read-write token
	// would be accepted there (D1184).
	case routedReadMin:
		return denyReadOnlyProfile, ""
	// #1409: the KBs the client set read-only. The all-KBs case is a mode; a
	// strict subset is read from the request context (TRAP: the names never
	// live on the cached view). A tokenReadOnly view leaves the refusal to the
	// target KB (read_only_token).
	case routedKBsReadOnly:
		target, _ = writesReadOnlyKB(ctx, set, args)
		return denyReadOnlyKB, target
	case routedNormal:
		if target, hit := writesReadOnlyKB(ctx, set, args); hit {
			return denyReadOnlyKB, target
		}
	}
	return "", ""
}

// routedUnknownKey carries the request's unknown `kbs` names from the HTTP
// layer to routedHandler. They are request-scoped: the cached Server is shared
// by every URL that resolves to the same effective set, so they never live on it.
type routedUnknownKey struct{}

func withRoutedUnknown(ctx context.Context, unknown []string) context.Context {
	if len(unknown) == 0 {
		return ctx
	}
	return context.WithValue(ctx, routedUnknownKey{}, unknown)
}

func routedUnknown(ctx context.Context) []string {
	u, _ := ctx.Value(routedUnknownKey{}).([]string)
	return u
}

// routedReadOnlyKey carries the request's read-only KB names (?readonly=, #1409),
// already intersected with the effective set. Request-scoped for the same
// reason as routedUnknownKey.
type routedReadOnlyKey struct{}

func withRoutedReadOnly(ctx context.Context, ro []string) context.Context {
	if len(ro) == 0 {
		return ctx
	}
	return context.WithValue(ctx, routedReadOnlyKey{}, ro)
}

func routedReadOnly(ctx context.Context) []string {
	r, _ := ctx.Value(routedReadOnlyKey{}).([]string)
	return r
}

// routedReachKey carries the request's reach KB names (?reach=), already
// intersected with the read-only names of the same request. Request-scoped like
// routedReadOnlyKey. TRAP (D214): it is NEVER part of a routed view's cache key
// (routedViewKey): it changes text only, so two requests that differ only in
// reach share one view (AC-compact-reach-6).
type routedReachKey struct{}

func withRoutedReach(ctx context.Context, reach []string) context.Context {
	if len(reach) == 0 {
		return ctx
	}
	return context.WithValue(ctx, routedReachKey{}, reach)
}

func routedReach(ctx context.Context) []string {
	r, _ := ctx.Value(routedReachKey{}).([]string)
	return r
}

// writesReadOnlyKB reports whether a write call over set targets a KB the
// request set read-only: its `kb` (the single KB of the set when absent, as
// routedHandler infers it, renamed names resolved) or its `target_kb`
// (concept_transfer, artifact_move). Arguments that do not decode are not this
// check's business: they fall through to the existing path.
func writesReadOnlyKB(ctx context.Context, set []string, args json.RawMessage) (string, bool) {
	ro := routedReadOnly(ctx)
	if len(ro) == 0 {
		return "", false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(args, &raw) != nil {
		return "", false
	}
	name := func(key string) string {
		var v string
		if json.Unmarshal(raw[key], &v) != nil {
			return ""
		}
		v = strings.TrimSpace(v)
		if to, ok := routedRenamed(ctx)[v]; ok {
			v = to
		}
		return v
	}
	if kbName := name(routedKBArgument); kbName != "" {
		if containsString(ro, kbName) {
			return kbName, true
		}
	} else if len(set) == 1 && containsString(ro, set[0]) {
		return set[0], true
	}
	if t := name("target_kb"); containsString(ro, t) {
		return t, true
	}
	return "", false
}

// readOnlyKBHint is the reason of a read_only_kb refusal of KB name (#2836):
// the cause the request itself knows. A request that carried reach= says which
// of its read-only KBs the folder only reaches (subtree, trade, transversal)
// and which the client set read (access: read); without reach= the cause is not
// known and the generic text stays. It names no KB: the caller named this one.
func readOnlyKBHint(ctx context.Context, name string) string {
	reach := routedReach(ctx)
	if name == "" || len(reach) == 0 {
		return denyHints[denyReadOnlyKB]
	}
	if containsString(reach, name) {
		return "this KB is read-only on this connection: the folder reaches it only through the subtree of a bound KB, a trade relation or as a transversal KB, and is not bound to it (D2410); the other KBs of the connection stay writable"
	}
	return "this KB is read-only on this connection: its access is read on the client (knowledge_bases access: read); the other KBs of the connection stay writable"
}

// provisionedKey marks a request whose client declared itself provisioned
// (?provisioned=1, D1097). TRAP: like unknown and renamed it rides the request
// context and never the cached routed view: the view is shared by every URL that
// resolves to the same set, and the target KB's server (where the doctor nudge
// runs) is not the view.
type provisionedKey struct{}

func withProvisioned(ctx context.Context) context.Context {
	return context.WithValue(ctx, provisionedKey{}, true)
}

// isProvisioned reports whether the request carried ?provisioned=1 on the
// routed endpoint.
func isProvisioned(ctx context.Context) bool {
	v, _ := ctx.Value(provisionedKey{}).(bool)
	return v
}

// isolatedKey marks a request of an isolated session (?isolated=1). TRAP: like
// provisionedKey it rides the request context and never the cached routed view
// (the view is shared by every URL that resolves to the same set). The session
// set rides the same context (withRoutedSet, put on the outer context by the
// routed mount), and isolatedOutside is the one predicate that reads both.
type isolatedKey struct{}

func withIsolated(ctx context.Context) context.Context {
	return context.WithValue(ctx, isolatedKey{}, true)
}

func isIsolated(ctx context.Context) bool {
	v, _ := ctx.Value(isolatedKey{}).(bool)
	return v
}

// isolatedOutside reports whether the request is isolated and name is not in
// its session set: the KB must then be named nowhere. An isolated context with
// no set holds nothing, so it answers true for every name (fail closed). A
// request that is not isolated is never outside.
func isolatedOutside(ctx context.Context, name string) bool {
	return isIsolated(ctx) && !containsString(routedSetFrom(ctx), name)
}

// operatorKey marks a request that is the operator's own surface (the Atlas UI
// API), which keeps the full, command-bearing texts like a provisioned client.
type operatorKey struct{}

func withOperator(ctx context.Context) context.Context {
	return context.WithValue(ctx, operatorKey{}, true)
}

// addressesOperator reports whether the texts of this request may name a
// `cartographer` command or the operator's tools (D1101): true for a
// connection that declared ?provisioned=1 and for the Atlas. Everything else
// (per-KB endpoints, stdio, an unmarked routed URL, tests) is generic and gets
// neutral wording. The marker selects wording, never access. TRAP: like
// provisionedKey it rides the request context and never the cached routed
// view, and the texts are read in the target KB's Server, which the context
// reaches through routedHandler's callTool.
func addressesOperator(ctx context.Context) bool {
	if isProvisioned(ctx) {
		return true
	}
	v, _ := ctx.Value(operatorKey{}).(bool)
	return v
}

// routedRenamedKey carries the request's names resolved through kb_aliases
// (old → new), request-scoped for the same reason as routedUnknownKey.
type routedRenamedKey struct{}

func withRoutedRenamed(ctx context.Context, renamed map[string]string) context.Context {
	if len(renamed) == 0 {
		return ctx
	}
	return context.WithValue(ctx, routedRenamedKey{}, renamed)
}

func routedRenamed(ctx context.Context) map[string]string {
	r, _ := ctx.Value(routedRenamedKey{}).(map[string]string)
	return r
}

// SetKBAliases records the renamed KBs' old names (D772). Call it after every
// MountKB: a mounted name always beats an alias, so an item whose from is
// mounted is logged and dropped here, once, instead of being consulted on every
// request. An item whose target is not mounted is kept and stays unknown at
// resolution. A from mounted later (MountKBLive) wins at resolution too.
func (m *MultiKBServer) SetKBAliases(aliases []config.KBAlias) {
	ms := m.set()
	m.routedAliases = map[string]string{}
	for _, a := range aliases {
		if _, mounted := ms.servers[a.From]; mounted {
			log.Printf("kb_aliases: %q is a mounted KB, so the alias to %q is ignored (a mounted name wins)", a.From, a.To)
			continue
		}
		m.routedAliases[a.From] = a.To
	}
}

// routedScopeHint is appended to the refusal of a KB outside the connection's
// set. A client with a workspace binding starts a local bridge that sets the
// set from the folder the session runs in (D737), so "not allowed" can mean
// "this folder is bound elsewhere". No local path is sent to the server: the
// agent is told which command shows the answer on the machine that has it.
const routedScopeHint = "If the client has a workspace binding, this connection's KB set comes from the folder " +
	"the session was started in: run `cartographer workspace resolve` there to see which binding applies."

// The two wordings that bind a KB to a connection (D712), shared by the
// refusal of a call and by bindHint (the state out_of_scope of a cross-KB link).
const (
	bindTextGeneric = "The connection's KB set is fixed when the integration connects: whoever runs the integration adds the KB to its URL (?kbs=), " +
		"then the integration reconnects or re-synchronizes its tool list — an open session keeps the tool list it started with."
	bindSyncTail = "run cartographer sync, then start a new agent session — an open session keeps the tool list it started with. "
)

// splitNames splits comma-joined query values into trimmed, non-empty names.
func splitNames(raws []string) map[string]bool {
	seen := map[string]bool{}
	for _, raw := range raws {
		for _, n := range strings.Split(raw, ",") {
			if n = strings.TrimSpace(n); n != "" {
				seen[n] = true
			}
		}
	}
	return seen
}

// readOnlyIn resolves the ?readonly= names (#1409) against the effective set:
// a name in the set stays, a renamed one is applied to its target (aliases only
// for a name that is not mounted, as for kbs), anything else is dropped without
// a trace: an unreadable and a non-existent name are indistinguishable. It only
// narrows: the result is a sorted subset of set.
func (m *MultiKBServer) readOnlyIn(ms *mountSet, set []string, rawRO []string) []string {
	var out []string
	for n := range splitNames(rawRO) {
		if _, mounted := ms.servers[n]; !mounted {
			if to, ok := m.routedAliases[n]; ok {
				n = to
			}
		}
		if containsString(set, n) && !containsString(out, n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// routedForReadOnly resolves the `kbs` query parameter of a routed request to the
// server that answers it (D288). The effective set is what the principal can
// read, narrowed by `kbs` (D1096): absent or empty means every mounted KB it
// reads. The binding only narrows: the effective set is the requested names
// that are mounted and readable (D756). A name that is not mounted but is the
// old name of a renamed KB (kb_aliases, D772) selects that KB, if the target is
// readable too; the pair is returned so the caller reports it, and a mounted
// name always wins over an alias. Names that are neither (a KB removed since
// the client was synced, or one the principal cannot read: the two are
// indistinguishable by design, D1096) are returned sorted, not dropped
// silently: the caller reports them to the agent. Duplicates are ignored and
// per-KB authorization still runs at the target, by the name the KB has now:
// an alias selects a KB, it never grants access.
//
// An empty effective set stays an error naming every unknown name and the
// readable KBs. It must not become "every mounted KB": that would widen the
// binding, which only narrows, and an empty set would be a server with no
// tools. A principal that reads no mounted KB at all gets the denied view (a
// Server with an empty set: D118 has no HTTP 403 from the gate).
//
// One Server is built per distinct (effective set, mode) and cached: the set
// is part of the URL, so tools/list differs per connection and cannot come
// from a single shared registry. The number of views is bounded by the subsets
// of the mounted KBs times the modes; stale URLs with different unknown or
// renamed names share a view.
//
// TRAP: the cache key is the set and the mode and nothing else. A cached Server
// never carries the principal or the request's names (unknown, renamed): those
// come from the request context, as routedHandler reads them.
//
// access (?access=, "", AccessReadValue or AccessReadMinValue) wins over the
// token's own read-only view: the client asked for it and checks the response
// header.
//
// It also takes the ?readonly= names and returns the
// ones applied, the subset of the effective set the client set read-only
// (#1409). When they are the whole set (and the connection is not already
// read-only through access=) the view is the routedKBsReadOnly one; a strict
// subset leaves the view alone and the caller puts the names on the request
// context (TRAP: only the all-KBs case may enter the cache key).
func (m *MultiKBServer) routedForReadOnly(ctx context.Context, rawKBs []string, access string, rawRO []string, isolated bool) (*Server, []string, map[string]string, []string, error) {
	return m.routedForReadOnlyIn(m.set(), ctx, rawKBs, access, rawRO, isolated)
}

// routedForReadOnlyIn is routedForReadOnly over one snapshot.
func (m *MultiKBServer) routedForReadOnlyIn(ms *mountSet, ctx context.Context, rawKBs []string, access string, rawRO []string, isolated bool) (*Server, []string, map[string]string, []string, error) {
	seen := splitNames(rawKBs)
	readable := readableKBs(ctx, ms.routedNames)
	if len(readable) == 0 {
		return m.routedViewIn(ms, nil, routedNormal), nil, nil, nil, nil
	}
	if len(seen) == 0 {
		ro := m.readOnlyIn(ms, readable, rawRO)
		return m.routedViewIn(ms, readable, m.routedModeFor(ctx, readable, access, len(ro) == len(readable))), nil, nil, ro, nil
	}
	isReadable := make(map[string]bool, len(readable))
	for _, n := range readable {
		isReadable[n] = true
	}
	var unknown []string
	renamed := map[string]string{}
	inSet := map[string]bool{}
	for n := range seen {
		if isReadable[n] {
			inSet[n] = true
			continue
		}
		// TRAP: the mounted check comes first. A name that is mounted is never
		// looked up as an alias, so a KB created later under an old name is
		// reached by its own name, not redirected to the renamed one. (A
		// mounted name the principal cannot read falls to unknown below, with
		// no alias lookup, also when it was mounted after SetKBAliases.)
		_, mounted := ms.servers[n]
		if to, ok := m.routedAliases[n]; ok && !mounted && isReadable[to] {
			renamed[n] = to
			inSet[to] = true
			continue
		}
		unknown = append(unknown, n)
	}
	set := make([]string, 0, len(inSet))
	for n := range inSet {
		set = append(set, n)
	}
	sort.Strings(set)
	sort.Strings(unknown)
	if len(set) == 0 {
		// An isolated session names only what the client itself sent: the KBs the
		// token reads are not told to a folder that asked not to hear of them.
		if isolated {
			return nil, unknown, nil, nil, fmt.Errorf("unknown kb in kbs: %s not mounted on this server", quoteJoin(unknown))
		}
		return nil, unknown, nil, nil, fmt.Errorf("unknown kb in kbs: %s not mounted on this server, which mounts %s",
			quoteJoin(unknown), strings.Join(readable, ", "))
	}
	key := strings.Join(set, ",")
	m.routedMu.Lock()
	if len(renamed) > 0 {
		m.warnRoutedOnceLocked(key+"|renamed|"+renamedKey(renamed),
			"routed mount: kbs names %s resolved through kb_aliases; serving %s (the client URL is stale: run cartographer sync on the client)",
			cutBytes(renamedKey(renamed), routedWarnNameMax), cutBytes(key, routedWarnNameMax))
	}
	if len(unknown) > 0 {
		m.warnRoutedOnceLocked(key+"|"+strings.Join(unknown, ","),
			"routed mount: kbs names %s not mounted or not readable by the token; serving %s (renamed or removed? run cartographer sync on the client)",
			cutBytes(quoteJoin(unknown), routedWarnNameMax), cutBytes(key, routedWarnNameMax))
	}
	m.routedMu.Unlock()
	if len(renamed) == 0 {
		renamed = nil
	}
	ro := m.readOnlyIn(ms, set, rawRO)
	return m.routedViewIn(ms, set, m.routedModeFor(ctx, set, access, len(ro) == len(set))), unknown, renamed, ro, nil
}

// routedModeFor picks the view mode of a connection over set (see routedForReadOnly).
// allReadOnly says the client set every KB of set read-only (#1409). TRAP: the
// read-only names ride the request context and only this all-KBs case enters the
// cache key (routedViewKey), because it changes the tool list.
func (m *MultiKBServer) routedModeFor(ctx context.Context, set []string, access string, allReadOnly bool) routedMode {
	switch {
	case access == AccessReadMinValue:
		return routedReadMin
	case access == AccessReadValue:
		return routedBridgeReadOnly
	case !writesAnyKB(ctx, set):
		return routedTokenReadOnly
	case allReadOnly && len(set) > 0:
		return routedKBsReadOnly
	}
	return routedNormal
}

// routedView returns the cached view for (set, mode), building it on first use.
// The default view (every mounted KB, normal) is the pre-built routed.
func (m *MultiKBServer) routedView(set []string, mode routedMode) *Server {
	return m.routedViewIn(m.set(), set, mode)
}

// routedViewIn is routedView over one snapshot.
func (m *MultiKBServer) routedViewIn(ms *mountSet, set []string, mode routedMode) *Server {
	key := routedViewKey(set, mode)
	ms.views.mu.Lock()
	defer ms.views.mu.Unlock()
	if srv, ok := ms.views.byKey[key]; ok {
		return srv
	}
	srv := m.buildRouted(ms, set, mode)
	ms.views.byKey[key] = srv
	return srv
}

// routedViewKey is the one function that names a view in routedViewCache: the
// sorted set and the mode. A KB name cannot contain "|", so a suffix never
// collides with a set key. An empty set is the denied view.
func routedViewKey(set []string, mode routedMode) string {
	if len(set) == 0 {
		return "|denied"
	}
	key := strings.Join(set, ",")
	switch mode {
	case routedTokenReadOnly:
		key += "|token=read"
	case routedBridgeReadOnly:
		key += "|access=read"
	case routedReadMin:
		key += "|access=read-min"
	case routedKBsReadOnly:
		key += "|readonly=all"
	}
	return key
}

// renamedKey renders old → new pairs in a stable order, for logs.
func renamedKey(renamed map[string]string) string {
	pairs := make([]string, 0, len(renamed))
	for from, to := range renamed {
		pairs = append(pairs, fmt.Sprintf("%q → %q", from, to))
	}
	sort.Strings(pairs)
	return strings.Join(pairs, ", ")
}

func quoteJoin(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(q, ", ")
}

// mountedNames returns the mounted KB names in deterministic order.
func (s *mountSet) mountedNames() []string {
	names := make([]string, 0, len(s.servers))
	for name := range s.servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// unionTools assembles the routed tool list for a KB set: every tool
// registered by any KB of the set, once, in the registration order of the first
// KB that has it, with the `kb` argument shaped into each schema at this single
// point rather than in fifty schema literals.
//
// The exposed set is the **union**, not the intersection. An intersection would
// silently hide a tool from a KB that registers it because a sibling KB does
// not; the union registers it once and refuses it per KB at dispatch, with an
// error naming the KB — which is the answer a caller can act on.
func (m *MultiKBServer) unionTools(ms *mountSet, set []string, mode routedMode, sink *Server) []Tool {
	seen := map[string]bool{}
	var out []Tool
	for _, name := range set {
		srv := ms.servers[name]
		srv.mu.Lock()
		ord := append([]string(nil), srv.toolsOrd...)
		srv.mu.Unlock()
		for _, toolName := range ord {
			if seen[toolName] {
				continue
			}
			seen[toolName] = true
			srv.mu.Lock()
			t := srv.tools[toolName]
			srv.mu.Unlock()
			if t == nil {
				continue
			}
			routedTool := *t
			routedTool.InputSchema = withKBProperty(t.InputSchema, len(set) >= 2)
			routedTool.Handler = m.routedHandler(ms, toolName, set, mode, sink)
			routedTool.AcceptsKB = true
			out = append(out, routedTool)
		}
	}
	return out
}

// routedHandler resolves `kb` within the connection's set, strips it from the
// arguments and hands the call to that KB's own Server.callTool — the same
// entry point the per-KB endpoint uses, so authorization, audit, the
// read/write classification and the git wrapper are the per-KB ones,
// unchanged, applied to the KB actually named.
//
// What the connection adds to a kb_status answer is added here, per call: the
// session limit of `access` comes from sessionWriteDenial, which the routed
// authorizer shares.
func (m *MultiKBServer) routedHandler(ms *mountSet, toolName string, set []string, mode routedMode, sink *Server) func(context.Context, json.RawMessage) (ToolResult, error) {
	return func(ctx context.Context, args json.RawMessage) (ToolResult, error) {
		// A refusal decided here never reaches a KB server, so it is audited
		// here, as the denial the target KB would have recorded. The KB is
		// attributed only once resolved within the set.
		refuse := func(kbFor string, res ToolResult) (ToolResult, error) {
			if sink != nil {
				sink.auditDeniedFor(kbFor, auditWhoOf(ctx), toolName, args)
			}
			return res, nil
		}
		kbName, rest, err := splitKBArgument(args)
		if err != nil {
			return refuse("", errorResult(err.Error()))
		}
		kbName = routedTarget(ctx, set, kbName)
		if kbName == "" {
			return refuse("", errorResult(fmt.Sprintf(
				"%q is required on this endpoint: it serves %d Knowledge Bases (%s) and the KB is never inferred",
				routedKBArgument, len(set), strings.Join(set, ", "))))
		}
		if !containsString(set, kbName) {
			allowed := strings.Join(ms.describeRoutedKBs(set), ", ")
			// D1096: only a KB the principal can read is confirmed as mounted;
			// an unreadable one is "unknown" (named in the URL) or "not
			// available", with the same texts as a name that does not exist.
			operator := addressesOperator(ctx)
			if text := m.notMountedText(ctx, kbName); text != "" {
				return refuse("", errorResult(text+" — allowed: "+allowed))
			}
			if _, mounted := ms.servers[kbName]; mounted && kbRosterVisible(ctx, kbName) {
				if !operator {
					return refuse("", errorResult(fmt.Sprintf("kb %q is mounted on this server but is not part of this connection (allowed: %s). "+bindTextGeneric, kbName, allowed)))
				}
				return refuse("", errorResult(fmt.Sprintf("kb %q is mounted on this server but not bound to this connection (allowed: %s): "+
					"bind it to this client (cartographer client bind), "+bindSyncTail+routedScopeHint, kbName, allowed)))
			}
			if containsString(routedUnknown(ctx), kbName) {
				if !operator {
					return refuse("", errorResult(fmt.Sprintf("kb %q is named by this connection's URL but is not mounted on this server (renamed or removed?): "+
						"whoever runs the integration needs to update the URL — allowed: %s", kbName, allowed)))
				}
				return refuse("", errorResult(fmt.Sprintf("kb %q is in this connection's kbs but is not mounted on this server (renamed or removed?): "+
					"run cartographer sync on this client, then start a new agent session — allowed: %s", kbName, allowed)))
			}
			if !operator {
				return refuse("", errorResult(fmt.Sprintf("kb %q is not available on this connection — allowed: %s. "+
					"Use one of the allowed KBs.", kbName, allowed)))
			}
			later := "a KB created after the server started is mounted only by a server restart (cartographer service restart), then "
			if m.liveMounts {
				later = "a KB added after this session started needs "
			}
			return refuse("", errorResult(fmt.Sprintf("kb %q is not available on this connection — allowed: %s"+
				"; %scartographer sync and a new agent session. "+routedScopeHint, kbName, allowed, later)))
		}
		srv := ms.servers[kbName]
		if !srv.hasTool(toolName) {
			// The union exposed it because a sibling KB has it. Attribute the
			// refusal: the caller must learn which KB refused and why, not that
			// a tool it can see does not exist.
			return refuse(kbName, errorResult(fmt.Sprintf("kb %q: tool not found: %s", kbName, toolName)))
		}
		res := srv.callTool(withRoutedSet(ctx, set), toolName, rest)
		if toolName == "kb_status" && !res.IsError {
			res = withSessionAccess(ctx, res, mode, set, kbName)
			res = m.withConnectionNotice(ms, ctx, res, set, routedUnknown(ctx), routedRenamed(ctx))
		}
		return res, nil
	}
}

// routedTarget is the KB a routed call is for, "" when it names none.
func routedTarget(ctx context.Context, set []string, kbName string) string {
	if kbName == "" && len(set) == 1 {
		// The URL named this KB explicitly (D288), exactly like /mcp/<name>:
		// there is nothing to infer.
		return set[0]
	}
	// A session that outlived the rename still names the old KB in its tool
	// schemas and instructions: dispatch to the KB it became. The call runs
	// through that KB's own callTool, so policy, audit and the git wrapper are
	// the target's (D772).
	if to, ok := routedRenamed(ctx)[kbName]; ok {
		return to
	}
	return kbName
}

// targetRefusal asks the KB a routed call is for whether it would refuse the
// call (#2945). Nil when it would not, and when the call reaches no KB of the
// set or no tool of that KB: those keep the routed view's own answers.
func (m *MultiKBServer) targetRefusal(ms *mountSet, set []string) func(context.Context, string, json.RawMessage) error {
	return func(ctx context.Context, tool string, args json.RawMessage) error {
		kbName, rest, err := splitKBArgument(args)
		if err != nil {
			if bytes.HasPrefix(bytes.TrimSpace(args), []byte("{")) {
				return nil // `kb` is not a string
			}
			rest = args // not an object: only a one-KB set still has a target
		}
		kbName = routedTarget(ctx, set, kbName)
		if !containsString(set, kbName) || !ms.servers[kbName].hasTool(tool) {
			return nil
		}
		srv := ms.servers[kbName]
		if err := srv.authorize(withRoutedSet(ctx, set), tool, rest); err != nil {
			return &kbRefusal{srv: srv, args: rest, err: err}
		}
		return nil
	}
}

// CallKB runs tool of the KB mounted as name through that KB's own Server
// (callTool, the entry routedHandler uses): the policy, write veto, audit and
// git wrapper are the target's, applied to the caller of ctx. Deps.CallKB.
// It reads the snapshot of the request: the follow-ups of one call reach the
// same servers even when the set is swapped between them.
func (m *MultiKBServer) CallKB(ctx context.Context, name, tool string, args json.RawMessage) ToolResult {
	ms := m.setFor(ctx)
	srv, ok := ms.servers[name]
	if !ok {
		return errorResult(fmt.Sprintf("kb %q is not mounted", name))
	}
	if k := srv.kbRef; k != nil {
		done, ok := k.Use() // a write here must land before the unmount's flush
		if !ok {
			return errorResult(fmt.Sprintf("kb %q is not mounted", name))
		}
		defer done()
	}
	return srv.callTool(ctx, tool, args)
}

// withSessionAccess narrows the `access` of a kb_status result of KB name when
// the connection cannot write it: write, secrets and artifacts become false
// (their write tools are refused; service_get with resolve_secrets is a read
// tool and still resolves) and `limited` carries the code of the refusal. A
// session that is not limited, a result without `access` and one that does not
// decode are returned unchanged.
func withSessionAccess(ctx context.Context, res ToolResult, mode routedMode, set []string, name string) ToolResult {
	// The question is a write to this KB alone, never the call's own arguments.
	args, err := json.Marshal(map[string]string{routedKBArgument: name})
	if err != nil {
		return res
	}
	code, _ := sessionWriteDenial(ctx, mode, set, args)
	if code == "" || len(res.Content) == 0 {
		return res
	}
	var obj, access map[string]json.RawMessage
	if json.Unmarshal([]byte(res.Content[0].Text), &obj) != nil || json.Unmarshal(obj["access"], &access) != nil || access == nil {
		return res
	}
	limited, err := json.Marshal(code)
	if err != nil {
		return res
	}
	for _, key := range []string{"write", "secrets", "artifacts"} {
		access[key] = json.RawMessage("false")
	}
	access["limited"] = limited
	if obj["access"], err = json.Marshal(access); err != nil {
		return res
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return res
	}
	res.Content = append([]ContentBlock(nil), res.Content...)
	res.Content[0].Text = string(out)
	return res
}

// routedConnectionHint is the fixed text of kb_status.connection.hint.
const routedConnectionHint = "A KB listed in mounted but missing from your instructions' KB list was added after this session started: " +
	"run cartographer sync (bind it first with cartographer client bind if it is in unbound), then start a new agent session."

// The generic wordings of the three hints (D1101): the same facts, no command.
const (
	routedConnectionHintGeneric = "A KB listed in mounted but missing from your instructions' KB list was added after this session started: " +
		"the integration picks it up when it reconnects or re-synchronizes its tool list."
	routedUnknownHintGeneric = "Names in unknown are in this connection's kbs but not mounted on this server (renamed or removed?): the integration's URL needs updating."
	routedRenamedHintGeneric = "Names in renamed are the old names of KBs served under their new name: the URL still works, but it is stale: update the integration's URL."
)

// routedUnknownHint is appended to the hint when the URL named unmounted KBs (D756).
const routedUnknownHint = "Names in unknown are in this connection's kbs but not mounted on this server (renamed or removed?): run cartographer sync on this client."

// routedRenamedHint is appended to the hint when the URL named a renamed KB by
// its old name (D772).
const routedRenamedHint = "Names in renamed are the old names of KBs served under their new name: the URL still works, but it is stale: run cartographer sync on this client."

// withConnectionNotice adds the routed-only `connection` object to a kb_status
// result (D712): the connection's set, every mounted KB the principal reads
// (D1096: no other name is spoken), the ones the
// connection does not serve, and the server start time, so an agent whose
// session predates a KB can spot the difference. It decodes and re-encodes the
// JSON instead of appending a content block because CLI callers decode
// Content[0] only and a second block breaks them (doctornudge.go). On any
// decoding trouble the result is returned unchanged: the notice must never
// break kb_status.
func (m *MultiKBServer) withConnectionNotice(ms *mountSet, ctx context.Context, res ToolResult, set, unknown []string, renamed map[string]string) ToolResult {
	if len(res.Content) == 0 {
		return res
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.Content[0].Text), &obj); err != nil || obj == nil {
		return res
	}
	mounted := readableKBs(ctx, ms.mountedNames())
	kbs := append([]string(nil), set...)
	sort.Strings(kbs)
	base, unknownHint, renamedHint := routedConnectionHint, routedUnknownHint, routedRenamedHint
	if !addressesOperator(ctx) {
		base, unknownHint, renamedHint = routedConnectionHintGeneric, routedUnknownHintGeneric, routedRenamedHintGeneric
	}
	conn := map[string]any{
		"kbs":               kbs,
		"mounted":           mounted,
		"server_started_at": processStartedAt,
	}
	// The hint exists only when there is something to act on: a mounted KB
	// outside kbs, or unknown / renamed names. Each part is added for its own
	// fact, so a hint never says what the lists do not show.
	var unbound []string
	for _, n := range mounted {
		if !containsString(set, n) {
			unbound = append(unbound, n)
		}
	}
	var hint []string
	if len(unbound) > 0 {
		conn["unbound"] = unbound
		hint = append(hint, base)
	}
	if len(unknown) > 0 {
		conn["unknown"] = unknown
		hint = append(hint, unknownHint)
	}
	if len(renamed) > 0 {
		conn["renamed"] = renamed
		hint = append(hint, renamedHint)
	}
	if len(hint) > 0 {
		conn["hint"] = strings.Join(hint, " ")
	}
	raw, err := json.Marshal(conn)
	if err != nil {
		return res
	}
	obj["connection"] = raw
	out, err := json.Marshal(obj)
	if err != nil {
		return res
	}
	res.Content = append([]ContentBlock(nil), res.Content...)
	res.Content[0].Text = string(out)
	return res
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// describeRoutedKBs names the mounted KBs with their state, so an error about
// an unknown kb carries the same information readiness() already assembles
// rather than a bare list.
func (m *MultiKBServer) describeRoutedKBs(set []string) []string {
	return m.set().describeRoutedKBs(set)
}

func (s *mountSet) describeRoutedKBs(set []string) []string {
	_, kbs, degraded := s.readiness()
	bad := map[string]bool{}
	for _, d := range degraded {
		bad[d] = true
	}
	out := make([]string, 0, len(kbs))
	for _, info := range kbs {
		if !containsString(set, info.Name) {
			continue
		}
		state := info.Status
		if bad[info.Name] {
			state = "degraded"
		}
		out = append(out, fmt.Sprintf("%s (%s)", info.Name, state))
	}
	sort.Strings(out)
	return out
}

// splitKBArgument extracts the `kb` argument and returns the remaining
// arguments with it removed, so the per-KB handler receives exactly the
// arguments it would have received on its own endpoint.
func splitKBArgument(args json.RawMessage) (string, json.RawMessage, error) {
	if len(args) == 0 {
		return "", json.RawMessage(`{}`), nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(args, &raw); err != nil {
		return "", nil, fmt.Errorf("invalid params: %v", err)
	}
	v, ok := raw[routedKBArgument]
	if !ok {
		return "", args, nil
	}
	var name string
	if err := json.Unmarshal(v, &name); err != nil {
		return "", nil, fmt.Errorf("invalid params: %q must be a string", routedKBArgument)
	}
	delete(raw, routedKBArgument)
	rest, err := json.Marshal(raw)
	if err != nil {
		return "", nil, fmt.Errorf("invalid params: %v", err)
	}
	return strings.TrimSpace(name), rest, nil
}

// routedKBDescription is the description of the `kb` property: fixed, free of
// any KB name, pointing at the KB list the connection already has (D1183) and,
// for the KBs past the cap of that list, at the route that names them
// (D2685; a test pins that this route exists).
const routedKBDescription = "Target KB: a name from the KB list in your instructions; for others, call `kb_guide` or any tool without `kb` to be told the names."

// withKBProperty shapes the `kb` property of one tool's input schema for a
// connection's KB set (D288, D1183): with two or more KBs it is a required
// string with no enum and a short description that is the same for every set,
// so the list does not grow with the number of KBs (the valid names are in the
// instructions' KB list, and a wrong one is refused server-side naming them);
// with exactly one the property is absent, because the URL already named the KB. It edits the decoded schema object rather than the JSON text: a tool
// whose schema is absent or not an object is given the minimal one.
//
// Outside Go, deploy/demo/smoke.sh and test/e2e scenario 17 assert this shape.
// The demo smoke runs in CI's docker job, which a PR touching only internal/
// does not trigger (scripts/ci-filters.sh): change the shape, update it too.
func withKBProperty(schema json.RawMessage, several bool) json.RawMessage {
	obj := map[string]any{}
	if len(schema) > 0 {
		if err := json.Unmarshal(schema, &obj); err != nil {
			obj = map[string]any{}
		}
	}
	obj["type"] = "object"
	if !several {
		out, err := json.Marshal(obj)
		if err != nil {
			return schema
		}
		return out
	}

	props, _ := obj["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
	}
	props[routedKBArgument] = map[string]any{
		"type":        "string",
		"description": routedKBDescription,
	}
	obj["properties"] = props

	var req []any
	if existing, ok := obj["required"].([]any); ok {
		req = existing
	}
	found := false
	for _, r := range req {
		if s, ok := r.(string); ok && s == routedKBArgument {
			found = true
			break
		}
	}
	if !found {
		req = append([]any{routedKBArgument}, req...)
	}
	obj["required"] = req

	out, err := json.Marshal(obj)
	if err != nil {
		return schema
	}
	return out
}

// routedWarnedMax bounds the warn-once map: the names of ?kbs= come from the
// client, so every distinct unknown set is a new key. Past the bound nothing
// more is stored and one counter stands in for the lines (the first line past
// the bound says so). Names are cut in the log line; a long key is stored as
// its hash.
const (
	routedWarnedMax   = 256
	routedWarnKeyMax  = 128
	routedWarnNameMax = 200
)

// warnRoutedOnceLocked logs format once per distinct key, within the bound.
// The caller holds routedMu.
func (m *MultiKBServer) warnRoutedOnceLocked(key, format string, args ...any) {
	if len(key) > routedWarnKeyMax {
		sum := sha256.Sum256([]byte(key))
		key = hex.EncodeToString(sum[:])
	}
	if m.routedWarned[key] {
		return
	}
	if len(m.routedWarned) >= routedWarnedMax {
		if m.routedWarnSuppressed == 0 {
			log.Printf("routed mount: %d distinct kbs warnings already logged; further ones are counted, not logged", routedWarnedMax)
		}
		m.routedWarnSuppressed++
		return
	}
	if m.routedWarned == nil {
		m.routedWarned = map[string]bool{}
	}
	m.routedWarned[key] = true
	log.Printf(format, args...)
}

// routedRoster returns the roster rows of the routed views the caller may see,
// each with the view's KB set as kb, and the overflow they add up. A view is
// visible when the token can read every KB of its set: the set is the row's
// name, so a partly readable one would name a KB the token cannot see
// (kbRosterVisible). Views that differ only by mode (read-only variants) of one
// set are merged into one row per client identity.
func (m *MultiKBServer) routedRoster(ctx context.Context, ms *mountSet) ([]ClientStat, int64) {
	ms.views.mu.Lock()
	views := make(map[string]*Server, len(ms.views.byKey))
	for key, srv := range ms.views.byKey {
		views[key] = srv
	}
	ms.views.mu.Unlock()

	type rowKey struct{ kb, name, version, protocol, era string }
	merged := map[rowKey]*ClientStat{}
	var overflow int64
	keys := make([]string, 0, len(views))
	for key := range views {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		set, _, _ := strings.Cut(key, "|")
		if set == "" { // the denied view
			continue
		}
		visible := true
		for _, name := range strings.Split(set, ",") {
			if !kbRosterVisible(ctx, name) {
				visible = false
				break
			}
		}
		if !visible {
			continue
		}
		stats, o := views[key].ClientStats()
		overflow += o
		for _, st := range stats {
			st.KB = set
			k := rowKey{st.KB, st.ClientName, st.ClientVersion, st.ProtocolVersion, st.Era}
			if cur, ok := merged[k]; ok {
				cur.Count += st.Count
				if st.LastSeen.After(cur.LastSeen) {
					cur.LastSeen = st.LastSeen
				}
				continue
			}
			c := st
			merged[k] = &c
		}
	}
	rows := make([]ClientStat, 0, len(merged))
	for _, st := range merged {
		rows = append(rows, *st)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.KB != b.KB {
			return a.KB < b.KB
		}
		if a.ClientName != b.ClientName {
			return a.ClientName < b.ClientName
		}
		return a.ClientVersion < b.ClientVersion
	})
	return rows, overflow
}
