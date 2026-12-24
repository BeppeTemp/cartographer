package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
)

// This file is the single seam (D119) that turns every dispatched tools/call
// into an attempt+completion pair of internal/audit events: attempt before
// authorization/execution, completion afterward, with the reduced argument
// set from auditResourceFields. It never touches internal/auth: principal
// attribution is derived here, directly from the request's bearer token,
// solely as an opaque, irreversible hash — the raw token itself is never
// logged. See docs/transport-auth.md and docs/deployment.md for the
// operator-facing description of this boundary.

// auditResourceFields is the golden, per-tool allow-list of argument field
// names that may be copied into an audit event's Resources map. Only
// identifiers belong here (concept ID, map/journal name, artifact kind/name,
// asset path, scope prefix, service ID, ...) — never frontmatter/body,
// patch/edit values, secret names or values, or free-text query strings. A
// tool with no entry (or an empty list) never records any argument; adding a
// new write tool without an entry here is safe by default (no leakage), just
// less specific in the audit trail (TestAuditResourceFieldsNeverLeakSecrets
// guards the leakage side; there is deliberately no "must cover every tool"
// test, since silence is always safe here).
var auditResourceFields = map[string][]string{
	"concept_read":         {"id"},
	"concept_history":      {"id"},
	"concept_write":        {"id", "force"},
	"concept_new":          {"id", "template"},
	"concept_patch":        {"id"},
	"concept_expand":       {"id"},
	"import_session":       {"action"},
	"concept_collapse":     {"id"},
	"concept_merge":        {"satellite_id"},
	"concept_delete":       {"id"},
	"concept_move":         {"source_id", "target_id"},
	"concept_archive":      {"id", "to"},
	"concept_transfer":     {"target_kb"},
	"supersede":            {"source_id", "target_id"},
	"map_create":           {"name", "map", "kind"},
	"map_update":           {"map"},
	"map_delete":           {"map", "force"},
	"log_append":           {"path"},
	"graph_neighbors":      {"id"},
	"graph_context":        {"ids"},
	"link_suggest":         {"id"},
	"graph_path":           {"source", "target"},
	"graph_edges":          {"ids"},
	"concept_list":         {"scope"},
	"source_register":      {"map"},
	"source_list":          {"scope"},
	"contradiction_report": {"scope"},
	"asset_read":           {"concept_id", "path"},
	"asset_list":           {"concept_id"},
	"asset_write":          {"concept_id", "path"},
	"asset_delete":         {"concept_id", "path"},
	// The artifact tools address their target by path only (see
	// tools_artifact.go: "required": ["path", ...]); "kind"/"name" were never
	// arguments of theirs, so those entries recorded nothing. artifact_list
	// takes no arguments at all, so it has no entry (silence is safe here).
	"artifact_read":    {"path"},
	"artifact_write":   {"path"},
	"artifact_delete":  {"path"},
	"artifact_move":    {"target_kb", "paths"},
	"dashboard_patch":  {"name"},
	"dashboard_delete": {"name"},
	// service_get's "resolve_secrets" and "reveal" are recorded for the same
	// reason as secret_resolve's "reveal": decrypting, and then printing, a
	// credential is the event the trail exists for (D261).
	// service_id is attached to the result once it names a Service (withResultAudit).
	"service_get": {"resolve_secrets", "reveal"},
	// secret_resolve's "names" and secret_set's "key" are secret field
	// names, not resource identifiers — deliberately excluded.
	// "reveal" is recorded: the argument name is not secret, and the decision
	// to print a credential is exactly what an audit trail is for (D158).
	// concept_id is attached to the result once it names a concept (withResultAudit).
	"secret_resolve": {"reveal"},
	// secret_set's "path" is attached to the result once validated
	// (withResultAudit), never read raw from the call (R178).
	// secrets_init: the recipient is public but needs no logging, only force.
	"secrets_init":         {"force"},
	"skill_install":        {"name"},
	"conflict_resolve":     {"contradiction_id"},
	"git_conflict_resolve": {"concept_id"},
}

// auditBoolFields are the allow-listed fields that are flags: they are recorded
// only when the argument is a JSON boolean. Any other value (a string, a number,
// an object) is never logged as given, since a caller may have put a credential
// there by mistake: the record carries auditInvalidMarker instead.
var auditBoolFields = map[string]bool{"reveal": true, "resolve_secrets": true, "force": true}

// auditInvalidMarker stands for the value of a flag argument that is not a boolean.
const auditInvalidMarker = "invalid"

// auditListMaxItems and auditListMaxBytes bound what an array argument adds to
// an audit entry: a call may name many identifiers, and the trail must not grow
// with its caller. The suffix naming the omitted count is inside the byte bound.
const (
	auditListMaxItems = 20
	auditListMaxBytes = 512
	auditListReserve  = len(" (+999999 more)")
)

// joinAuditList renders an identifier array as one string: the non-empty items
// in order, joined with ", ", stopping at auditListMaxItems or auditListMaxBytes
// and then saying how many were left out ("(+N more)"). Items are recorded as
// given, as a string argument is: the entry is JSON-encoded, so a control
// character cannot break the line.
func joinAuditList(items []string) string {
	var kept []string
	for _, it := range items {
		if it != "" {
			kept = append(kept, it)
		}
	}
	var b strings.Builder
	taken := 0
	for _, it := range kept {
		sep := 0
		if taken > 0 {
			sep = len(", ")
		}
		if taken >= auditListMaxItems || b.Len()+sep+len(it) > auditListMaxBytes-auditListReserve {
			break
		}
		if sep > 0 {
			b.WriteString(", ")
		}
		b.WriteString(it)
		taken++
	}
	if taken == 0 && len(kept) > 0 {
		// A single item over the bound: keep its head, cut on a character boundary.
		head := kept[0][:auditListMaxBytes-auditListReserve]
		for !utf8.ValidString(head) {
			head = head[:len(head)-1]
		}
		b.WriteString(head)
		taken = 1
	}
	if more := len(kept) - taken; more > 0 {
		fmt.Fprintf(&b, " (+%d more)", more)
	}
	return b.String()
}

// extractResources returns the redacted Resources map for one tool call:
// only the fields named in auditResourceFields[tool] that are actually present
// in args and hold a non-empty string, an array of strings (joined and bounded,
// see joinAuditList) or a boolean (recorded as "true"/"false"). Any other JSON
// type is dropped. Booleans are kept because the flags that
// matter most to an audit ("reveal", "resolve_secrets") are booleans, and a
// string-only filter silently discarded them (D261); the allow-list remains the
// only gate on what is recorded. Returns nil if the tool has no allow-list entry,
// the entry is empty, or none of its fields are present — the safe default
// for any tool (including every read-only/introspection tool, and any tool
// added without an explicit entry here).
func extractResources(tool string, args json.RawMessage) map[string]string {
	fields := auditResourceFields[tool]
	if len(fields) == 0 || len(args) == 0 {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(args, &raw); err != nil {
		return nil
	}
	var out map[string]string
	for _, f := range fields {
		v, ok := raw[f]
		if !ok {
			continue
		}
		var s string
		var b bool
		switch {
		case auditBoolFields[f]:
			if string(v) == "null" {
				continue
			}
			if json.Unmarshal(v, &b) != nil {
				s = auditInvalidMarker
			} else {
				s = strconv.FormatBool(b)
			}
		case json.Unmarshal(v, &s) == nil:
			if s == "" {
				continue
			}
			s = truncateUTF8(s, auditListMaxBytes)
		case json.Unmarshal(v, &b) == nil:
			s = strconv.FormatBool(b)
		default:
			var list []string
			if json.Unmarshal(v, &list) != nil {
				continue
			}
			if s = joinAuditList(list); s == "" {
				continue
			}
		}
		if out == nil {
			out = make(map[string]string, len(fields))
		}
		out[f] = s
	}
	return out
}

// classifyOutcome maps a tool call's result onto the audit outcome taxonomy
// (internal/audit.Outcome*). Unauthenticated/unauthorized/cancelled are
// produced by other callers (auditDenied, called from handleToolsCall's
// authorize-failure path, for unauthorized; the other two are not reachable
// from this iteration's call sites — see docs/testing.md).
func classifyOutcome(result ToolResult, err error) string {
	switch {
	case err != nil:
		return audit.OutcomeInternalErr
	case result.IsError:
		return audit.OutcomeApplicationErr
	default:
		return audit.OutcomeSuccess
	}
}

// auditWho is the attribution a record carries: the principal id, the kind of
// token behind it and, for a person named by a trusted proxy, that token's id.
type auditWho struct{ id, kind, via string }

// auditWhoOf reads the attribution from the request's principal. A principal
// with an id and no kind is human (the zero Kind); no id, no kind.
func auditWhoOf(ctx context.Context) auditWho {
	p := auth.PrincipalFromContext(ctx)
	w := auditWho{id: p.ID, kind: string(p.Kind), via: p.Via}
	if w.kind == "" && w.id != "" {
		w.kind = string(auth.KindHuman)
	}
	return w
}

// auditCall correlates one tool call's attempt and completion audit events.
// recorded is false when there is nothing to pair a completion with — either
// no audit sink is attached, or the attempt itself failed to append in
// best_effort mode (see beginAuditCall) — in which case end is a no-op: a
// completion event with no corresponding on-disk attempt would otherwise be
// reported as chain corruption by audit.VerifyAudit.
type auditCall struct {
	requestID string
	who       auditWho
	tool      string
	readOnly  bool
	resources map[string]string
	start     time.Time
	recorded  bool
}

// beginAuditCall emits the attempt-phase event for one tool call, if an audit
// sink is attached. Three outcomes:
//   - no sink attached: (call, ToolResult{}, true) — call.recorded is false,
//     end is later a no-op.
//   - sink attached, append fails, best_effort mode: (call, ToolResult{},
//     true) — the call proceeds un-audited (backward compatible default).
//   - sink attached, append fails, required mode: (call, rejected, false) —
//     the caller must return rejected to the client WITHOUT ever invoking the
//     tool handler (fail closed) and must not call end.
func (s *Server) beginAuditCall(ctx context.Context, who auditWho, tool string, readOnly bool, resources map[string]string) (call auditCall, rejected ToolResult, ok bool) {
	s.mu.Lock()
	log, kbName, transport, sinks := s.auditLog, s.kbName, s.transport, s.blockingSinks
	s.mu.Unlock()

	tool = truncateUTF8(tool, auditListMaxBytes)
	call = auditCall{
		requestID: newAuditRequestID(), who: who, tool: tool,
		readOnly: readOnly, resources: resources, start: time.Now(),
	}
	if log == nil {
		return call, ToolResult{}, true
	}
	attempt, err := log.AppendEvent(audit.Entry{
		RequestID: call.requestID, PrincipalID: who.id, Transport: transport, KB: kbName,
		Tool: tool, ReadOnly: readOnly, Resources: resources,
		Phase: audit.PhaseAttempt, PrincipalKind: who.kind, Via: who.via,
	})
	if err != nil {
		if log.Required() {
			return call, errorResult("audit log unavailable: call rejected (required mode): " + err.Error()), false
		}
		return call, ToolResult{}, true
	}
	call.recorded = true
	if len(sinks) > 0 {
		// Blocking audit sinks (D1991): the attempt is durable
		// locally; the call waits for the external copy. A rejection closes the
		// pair with audit_unavailable, so the chain stays paired.
		if name := awaitBlockingSinks(ctx, sinks, attempt.Hash); name != "" {
			rejected = errorResult("audit sink " + name + " unavailable: call rejected (blocking, fail_closed)")
			call.end(s, audit.OutcomeAuditUnavailable, rejected)
			return call, rejected, false
		}
	}
	return call, ToolResult{}, true
}

// end emits the paired completion event, if the attempt was itself durably
// recorded (see auditCall.recorded). result.CommitSHA (set by gitWrap on a
// successful write, under the per-KB git lock — never a later racy HEAD
// query) is carried onto the completion event's CommitSHA field.
//
// A failure to append the completion is deliberately not retried or surfaced
// to the caller here: the tool call already ran (and, for a write, already
// committed) and cannot be rolled back or silently repeated. It instead
// degrades the sink's health (audit.Log.State), which is what makes the
// NEXT call's attempt-phase append fail in required mode — see
// beginAuditCall and docs/deployment.md's readiness/recovery description.
func (c auditCall) end(s *Server, outcome string, result ToolResult) {
	c.endWith(s, outcome, result, resultBytes(result))
}

// endWith is end with the size of the answer given by the caller: an HTTP
// read measures the body it wrote, not a tool result.
func (c auditCall) endWith(s *Server, outcome string, result ToolResult, size int64) {
	if !c.recorded {
		return
	}
	s.mu.Lock()
	log, kbName, transport := s.auditLog, s.kbName, s.transport
	s.mu.Unlock()
	if log == nil {
		return
	}
	_, _ = log.AppendEvent(audit.Entry{
		RequestID: c.requestID, PrincipalID: c.who.id, Transport: transport, KB: kbName,
		Tool: c.tool, ReadOnly: c.readOnly, Resources: withAuditResources(c.resources, result.AuditResources),
		Phase: audit.PhaseCompletion, Outcome: outcome,
		DurationMs: time.Since(c.start).Milliseconds(), CommitSHA: result.CommitSHA,
		ResultBytes: size, PrincipalKind: c.who.kind, Via: c.who.via,
	})
}

// resultBytes is the total size of a result's text blocks (D301): with it the
// audit log measures read amplification per session without logging content.
func resultBytes(result ToolResult) int64 {
	var n int64
	for _, c := range result.Content {
		n += int64(len(c.Text))
	}
	return n
}

// auditDenied records an authorization denial (handleToolsCall's
// s.authorize failure path, server.go) as one attempt+completion pair with
// outcome=unauthorized. This is the only point that can audit that denial:
// dispatch never reaches the tool, so beginAuditCall/end never runs for it.
// principal is read from the request context by the caller (D118) rather
// than derived here, so this function has no *http.Request dependency and
// audits identically over HTTP and stdio. It never blocks or changes the
// caller's already-decided error response — if the sink itself is
// unavailable, the denial is simply not recorded (best_effort) rather than
// failing the already-decided rejection a second time.
func (s *Server) auditDenied(who auditWho, toolName string, rawArgs json.RawMessage) {
	s.auditDeniedFor("", who, toolName, rawArgs)
}

// auditDeniedFor is auditDenied attributing the event to kbOverride when it
// is not empty (a routed view has no KB of its own: the KB the refusal
// resolved to, never a name the caller merely typed).
func (s *Server) auditDeniedFor(kbOverride string, who auditWho, toolName string, rawArgs json.RawMessage) {
	s.auditDeniedWith(kbOverride, who, toolName, rawArgs, nil)
}

// auditDeniedWith is auditDeniedFor adding extra audit resources (the hook that
// vetoed a write and its verdict).
func (s *Server) auditDeniedWith(kbOverride string, who auditWho, toolName string, rawArgs json.RawMessage, extra map[string]string) {
	s.mu.Lock()
	log, kbName, transport := s.auditLog, s.kbName, s.transport
	s.mu.Unlock()
	if log == nil {
		return
	}
	if kbOverride != "" {
		kbName = kbOverride
	}

	canonical := toolName
	readOnly := false
	if t, ok := s.Tools()[toolName]; ok {
		readOnly = t.ReadOnly
	}
	canonical = truncateUTF8(canonical, auditListMaxBytes)
	resources := withAuditResources(extractResources(canonical, rawArgs), extra)
	requestID := newAuditRequestID()
	start := time.Now()

	_, err := log.AppendEvent(audit.Entry{
		RequestID: requestID, PrincipalID: who.id, Transport: transport, KB: kbName,
		Tool: canonical, ReadOnly: readOnly, Resources: resources,
		Phase: audit.PhaseAttempt, PrincipalKind: who.kind, Via: who.via,
	})
	if err != nil {
		// Sink unhealthy: nothing safe to record for this denial (a
		// completion here would pair with an attempt that never landed on
		// disk). The denial response is unaffected either way — the call was
		// already going to be denied.
		return
	}
	_, _ = log.AppendEvent(audit.Entry{
		RequestID: requestID, PrincipalID: who.id, Transport: transport, KB: kbName,
		Tool: canonical, ReadOnly: readOnly, Resources: resources,
		PrincipalKind: who.kind, Via: who.via,
		Phase: audit.PhaseCompletion, Outcome: audit.OutcomeUnauthorized,
		DurationMs: time.Since(start).Milliseconds(),
	})
}

var lockoutAuditFailureLogged atomic.Bool

// AuditAuthLockout records one lockout of the failed-authentication brake as an
// attempt+completion pair of tool audit.ToolAuthLockout (outcome unauthenticated,
// no principal: the refused bearers named none). It carries the masked peer (an
// IPv4 address in full, an IPv6 one reduced to its /64: an address is personal
// data in some jurisdictions and the chain cannot be edited), the number of
// distinct refused bearers and the ids of the expired tokens they matched, never
// a bearer value. One pair per lockout, not per refused request. A failed
// append is logged once and never changes the 429 the caller answers.
func AuditAuthLockout(l *audit.Log, ev auth.LockoutEvent) {
	if l == nil {
		return
	}
	resources := map[string]string{"peer": ev.Peer, "failures": strconv.Itoa(ev.Failures)}
	if len(ev.TokenIDs) > 0 {
		resources["token_ids"] = truncateUTF8(strings.Join(ev.TokenIDs, ","), auditListMaxBytes)
	}
	requestID := newAuditRequestID()
	base := audit.Entry{RequestID: requestID, Transport: "http", Tool: audit.ToolAuthLockout, ReadOnly: true, Resources: resources}
	attempt := base
	attempt.Phase = audit.PhaseAttempt
	_, err := l.AppendEvent(attempt)
	if err == nil {
		done := base
		done.Phase, done.Outcome = audit.PhaseCompletion, audit.OutcomeUnauthenticated
		_, err = l.AppendEvent(done)
	}
	if err != nil && lockoutAuditFailureLogged.CompareAndSwap(false, true) {
		log.Printf("audit: could not record an authentication lockout: %v (not logged again)", err)
	}
}

// newAuditRequestID returns a random 32-hex-char correlation ID pairing one
// tool call's attempt and completion audit events.
func newAuditRequestID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is effectively unreachable on any supported
		// platform; degrade to a low-collision-risk fallback rather than
		// panicking mid-dispatch.
		return hex.EncodeToString([]byte(time.Now().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(b)
}
