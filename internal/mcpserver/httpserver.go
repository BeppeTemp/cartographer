package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/branding"
	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/componentproto"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/webui"
)

// handleMCP serves one KB's MCP endpoint through the official SDK (D168).
// POST remains the whole transport: the SDK's stateless mode answers GET and
// DELETE with 405, which is what 2026-07-28 requires now that neither the
// event stream nor sessions exist.
//
// A POST's Accept header is not enforced (D200): the SDK refuses one that
// does not name both application/json and text/event-stream, but this server
// only ever answers with JSON, and Antigravity omits text/event-stream on its
// notifications. Appending both media types satisfies the SDK's presence
// check without changing what is returned; the request is cloned so the
// caller's headers are left untouched.
//
// Mcp-Protocol-Version is stripped on notifications (D210): a 2026-07-28
// client sets the header on every POST, but JSON-RPC notifications carry no
// _meta — the SDK's SEP-2575 validation rejects a body that names 2026-07-28
// in the header but omits it in _meta. Removing the header on notifications
// makes the SDK treat them as legacy (202 Accepted), which is the correct
// answer for a fire-and-forget message.
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		r = r.Clone(r.Context())
		r.Header.Add("Accept", "application/json, text/event-stream")

		// D210: strip the protocol version header on notifications so the
		// SDK's SEP-2575 _meta enforcement does not reject them.
		if isNewProtocol(r) {
			stripHeaderIfNotification(r)
		}
	}
	if r.Method != http.MethodPost {
		s.sdkHTTPHandler().ServeHTTP(w, r)
		return
	}
	// The SDK refuses a malformed message with a plain-text 400; a client
	// parses a JSON-RPC error body (#1279), so those refusals are rewritten.
	// An id with no method, result or error is no response: the SDK would
	// take it for one and answer 202 (#2820). Only a body that fits the sniff
	// prefix is judged, the same bound as the notification sniff.
	prefix, err := io.ReadAll(io.LimitReader(r.Body, notificationSniffLimit))
	rest := r.Body
	if err == nil && len(prefix) < notificationSniffLimit && bodyHasIDOnly(prefix) {
		_ = rest.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(errorResponse(requestID(prefix), ErrCodeInvalidRequest, idOnlyMessage))
		return
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(prefix), rest), rest}
	tee := &prefixTee{rc: r.Body}
	r.Body = tee
	rw := &protocolErrorWriter{ResponseWriter: w, body: tee}
	s.sdkHTTPHandler().ServeHTTP(rw, r)
	rw.finish()
}

// prefixTee passes a request body through and remembers its first
// notificationSniffLimit bytes, enough to read the id of the message the SDK
// refuses.
type prefixTee struct {
	rc   io.ReadCloser
	head []byte
}

func (t *prefixTee) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if room := notificationSniffLimit - len(t.head); room > 0 && n > 0 {
		t.head = append(t.head, p[:min(n, room)]...)
	}
	return n, err
}

func (t *prefixTee) Close() error { return t.rc.Close() }

// protocolErrorWriter holds back a plain-text 400 from the SDK and, in finish,
// answers it as a JSON-RPC error: -32700 for a body that is not JSON, -32600
// for JSON that is not a valid request (empty batch, wrong jsonrpc version,
// non-scalar id), -32601 for an unknown method. Any other response, and any 400
// the SDK words differently (a missing Accept, an unsupported protocol
// version), passes through untouched.
type protocolErrorWriter struct {
	http.ResponseWriter
	body    *prefixTee
	held    bool
	buf     bytes.Buffer
	started bool
}

func (p *protocolErrorWriter) WriteHeader(code int) {
	if p.started {
		return
	}
	p.started = true
	if code == http.StatusBadRequest && strings.HasPrefix(p.Header().Get("Content-Type"), "text/plain") {
		p.held = true
		return
	}
	p.ResponseWriter.WriteHeader(code)
}

func (p *protocolErrorWriter) Write(b []byte) (int, error) {
	if !p.started {
		p.WriteHeader(http.StatusOK)
	}
	if p.held {
		return p.buf.Write(b)
	}
	return p.ResponseWriter.Write(b)
}

func (p *protocolErrorWriter) Flush() {
	if f, ok := p.ResponseWriter.(http.Flusher); ok && !p.held {
		f.Flush()
	}
}

func (p *protocolErrorWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func (p *protocolErrorWriter) finish() {
	if !p.held {
		return
	}
	msg := strings.TrimSpace(p.buf.String())
	code := protocolErrorCode(msg)
	id := json.RawMessage(nil)
	if code == ErrCodeMethodNotFound {
		id = requestID(p.body.head)
	}
	if code == 0 {
		// Not a protocol error we know: restore the SDK's answer.
		p.ResponseWriter.WriteHeader(http.StatusBadRequest)
		_, _ = p.ResponseWriter.Write(p.buf.Bytes())
		return
	}
	h := p.Header()
	h.Set("Content-Type", "application/json")
	h.Del("Content-Length")
	p.ResponseWriter.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(p.ResponseWriter).Encode(errorResponse(id, code, msg))
}

// protocolErrorCode classifies the SDK's wording of a message it cannot take
// (D1279): the one function behind the HTTP 400 and the stdio loop's error
// lines. It returns 0 for a text that is not a protocol error.
func protocolErrorCode(msg string) int {
	switch {
	case strings.Contains(msg, "JSON RPC not handled"):
		return ErrCodeMethodNotFound
	case strings.Contains(msg, "empty batch"), strings.Contains(msg, "invalid message version tag"),
		strings.Contains(msg, "invalid ID type"), strings.Contains(msg, "cannot unmarshal"),
		// Valid JSON that is no request ({"jsonrpc":"2.0"}): the SDK prefixes it
		// "malformed payload", but it is -32600, not a parse error (#2820).
		msg == "malformed payload: invalid request":
		return ErrCodeInvalidRequest
	case strings.HasPrefix(msg, "malformed payload"), strings.HasPrefix(msg, "POST requires a non-empty body"):
		return ErrCodeParseError
	}
	return 0
}

// requestID returns the scalar id of a JSON-RPC message read from head, or nil
// (JSON null) when there is none or it is not a string or a number.
func requestID(head []byte) json.RawMessage {
	var env struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(head, &env) != nil || len(env.ID) == 0 {
		return nil
	}
	if c := env.ID[0]; c == '"' || c == '-' || (c >= '0' && c <= '9') {
		return env.ID
	}
	return nil
}

// notificationSniffLimit bounds how much of a body the notification sniff
// reads. A notification is tiny — Antigravity's is 74 bytes — and the SDK
// caps an MCP POST body at 4 MiB (a plain-text 413) only after this sniff, so
// reading the whole body to inspect two top-level keys would make every POST
// from a modern client hold its entire body in memory (D210).
const notificationSniffLimit = 8 << 10

// stripHeaderIfNotification removes Mcp-Protocol-Version from r when r's body
// is a JSON-RPC notification, and leaves r's body readable in full either way.
//
// The prefix that was consumed is put back in front of the unread remainder
// with io.MultiReader, so the SDK downstream sees the same byte stream and a
// body larger than the sniff limit still streams rather than being buffered.
// A body that does not fit in the prefix is left alone: it cannot be the
// message this exists for.
func stripHeaderIfNotification(r *http.Request) {
	prefix, err := io.ReadAll(io.LimitReader(r.Body, notificationSniffLimit))
	rest := r.Body
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(prefix), rest), rest}
	if err != nil {
		return
	}
	if isJSONRPCNotification(prefix) {
		r.Header.Del("Mcp-Protocol-Version")
	}
}

// isNewProtocol reports whether r carries a Mcp-Protocol-Version header naming
// 2026-07-28 or a later revision — the revisions that enforce the SEP-2575
// _meta agreement. The comparison is lexicographic on a YYYY-MM-DD value, so a
// malformed value sorting above 2026-07-28 also qualifies; that only ever
// loosens a check on a body with no id, which the SDK rejects on its own terms
// anyway (D210).
func isNewProtocol(r *http.Request) bool {
	return r.Header.Get("Mcp-Protocol-Version") >= ProtocolVersion20260728
}

// isJSONRPCNotification reports whether body is a JSON-RPC 2.0 notification:
// it has a "method" field but no "id" field. A notification carries no _meta
// in the 2026-07-28 protocol, yet some clients (Antigravity/go-sdk v1.7.0)
// set the Mcp-Protocol-Version header on all POSTs, triggering the SDK's
// SEP-2575 validation.
//
// Only the top-level keys are inspected: the full body is not unmarshalled.
// A truncated body — one longer than notificationSniffLimit — fails to
// unmarshal and is therefore not treated as a notification, which is the
// intended answer.
func isJSONRPCNotification(body []byte) bool {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return false
	}
	return envelope.Method != "" && len(envelope.ID) == 0
}

// auditState returns this Server's attached audit sink health (D119), or nil
// if no sink is attached (SetAuditLog never called) — the pre-D119 default.
func (s *Server) auditState() *audit.State {
	s.mu.Lock()
	l := s.auditLog
	s.mu.Unlock()
	if l == nil {
		return nil
	}
	st := l.State()
	return &st
}

// auditGate is the one rule the readiness paths apply (D119/D176): no sink contributes nothing, an unhealthy required-mode
// sink makes the server not ready. Shared because two implementations of one
// readiness rule is how they drifted apart in the first place.
func auditGate(st *audit.State) bool { return st == nil || st.Ready }

// KBInfo holds metadata about a mounted KB for kb_list responses.
type KBInfo struct {
	Name   string `json:"name"`
	Status string `json:"status"` // always "normal": a mounted KB is serving
	// Capabilities is what this KB is allowed to do, keyed by gate name, with
	// the configuration key that controls each one (D151). Advertised here so
	// `cartographer doctor` can report a capability that is off without a
	// session: a client otherwise has no way to ask.
	Capabilities map[string]KBCapability `json:"capabilities,omitempty"`
	// Audit is this KB's audit-sink state when one is attached (D119/D176).
	// Omitted when there is no sink. Reported per KB rather than folded into a
	// single boolean so an operator knows where to look.
	Audit interface{} `json:"audit,omitempty"`
	// Push is this KB's push state while it is worth a human's attention
	// (pushhealth.go); filled per request, only for the KBs the caller reads.
	Push *KBPush `json:"push,omitempty"`
	// Surveyor is set while a Surveyor task on this KB is failing
	// (surveyorhealth.go); filled per request, only for who can act on it.
	Surveyor *KBSurveyor `json:"surveyor,omitempty"`
}

// KBCapability is one gate's state plus the configuration key controlling it.
type KBCapability struct {
	State   string `json:"state"`
	Setting string `json:"setting"`
	// Hint says what to do about a state that needs it (D1191); empty otherwise.
	Hint string `json:"hint,omitempty"`
}

// MultiKBServer wraps multiple KB instances served by a single HTTP server.
type MultiKBServer struct {
	// mounted is the snapshot of the mounted KBs, read with set() (mountset.go).
	mounted atomic.Pointer[mountSet]
	// mountMu serialises the changes of a serving set (livemount.go).
	mountMu sync.Mutex
	// liveMounts says a KB can be mounted without a restart (EnableLiveMounts).
	liveMounts bool
	// pages are the plugin pages the Atlas may frame (uiapi_pluginpage.go).
	pages pluginPages
	// background counts the goroutines serve must see end before it returns
	// (WarmUI, the push-health refresher): WaitBackground.
	background sync.WaitGroup
	// bgMu guards bgClosed: set by WaitBackground, after which no background
	// work starts, so no Add races the Wait.
	bgMu     sync.Mutex
	bgClosed bool
	skipped  *SkippedKBs // KBs the start could not mount (#1963); nil when none
	version  string
	// pushHealth holds each KB's push state for /health, filled in the
	// background (pushhealth.go).
	pushHealth pushHealthCache
	// capsCache holds the capabilities of /health and the Atlas list: derived
	// from the KB at read time, not at mount (#2150), at most every 15 s.
	capsCache capabilitiesCache
	// repairLimit is the limit of the background repairs of every mounted KB
	// (RepairLimiter).
	repairLimit     repairLimiter
	repairLimitOnce sync.Once
	// routedVersion/routedSetup rebuild a routed server for a narrower KB set
	// (D288); the snapshot caches one per distinct set. routedMu guards
	// routedWarned.
	routedVersion string
	routedSetup   func(s *Server)
	routedMu      sync.Mutex
	routedWarned  map[string]bool // "effective set|unknown" pairs already logged (D756), at most routedWarnedMax
	// routedWarnSuppressed counts the warnings dropped past that bound.
	routedWarnSuppressed int
	// routedAliases maps the old name of a renamed KB to its mounted target
	// (kb_aliases, D772); see SetKBAliases.
	routedAliases map[string]string
	// web gates the read-only UI surface (D226/D227). Nil -- the default, and
	// what stdio mode always leaves it as -- means neither /ui/ nor
	// /api/ui/v1 is routed and both fall through to 404, restoring exactly the
	// HTTP surface that existed before the UI.
	web *webMount
	// api gates the public read-only API at /api/v1. Nil -- the default --
	// means the prefix falls through to 404. Independent of web.
	api *APIConfig
	// streams are the open event streams of /api/v1 (apistream.go).
	streams streamHub
	// latestVersion is the /health source of a newer release (D254).
	latestVersion func() string
	// tokenRoster lists the live tokens for GET /tokens/last-use; nil when
	// authentication is off.
	tokenRoster func() []auth.TokenInfo
	// authReloadHealth is the /health source of the secret files the auth
	// reloader keeps on a previous value (authreloadhealth.go).
	authReloadHealth func() AuthReloadHealth
	// feedback is handed to every server the multi-KB server builds.
	feedback feedback.Destination
	// apiAudit records the API reads that are not KB-scoped (apiaudit.go).
	apiAudit *Server
	// settings and updateChannel feed GET /api/ui/v1/settings (D743).
	settings      *config.Config
	updateChannel string
	// releasesSource and releases feed GET /api/ui/v1/releases (D862).
	releasesSource ReleasesSource
	releases       releasesCache
	// clientReports are the client settings each principal's machines sent
	// (D818), shown back to that principal only.
	clientReports clientReports
	// surveyors are the declarations of the surveyors' heartbeats (uiapi_surveyors.go).
	surveyors surveyorStore
	// runHistory counts the runs the surveyors report, persistently (surveyorhistory.go).
	runHistory *runHistory
	// components is the registry of expected components (components.go).
	components componentRegistry
	// atlasURL is where a browser opens the Atlas (SetAtlasAddr).
	atlasURL string
	// extensions are the views, apps and plugins of GET /api/ui/v1/extensions
	// (uiapi_extensions.go), set once before serving.
	extensions extensionSet

	// branding is what the Atlas wears (uiapi_branding.go), nil without one.
	branding *branding.Active
}

// webMount is the UI surface a server may expose. Static may be nil: the JSON
// API is useful on its own, and the handler tests mount it without a bundle.
type webMount struct {
	Static http.Handler
}

// EnableWeb turns on the read-only UI surface: the JSON API at /api/ui/v1 and,
// when static is non-nil, the embedded bundle at /ui/ with / redirecting to
// it. Called by the HTTP server when web.enabled is on; never in stdio mode.
func (m *MultiKBServer) EnableWeb(static http.Handler) {
	m.web = &webMount{Static: static}
}

// SetAtlasAddr gives the listen address kb_status derives ui_url from (#1945).
// It keeps the address only if webui.LoopbackURL accepts it (a loopback or
// wildcard bind) and reports whether it did: serve cannot hand over a URL of
// its own choosing, so the bind rule lives in one place. Call it before
// serving; ui_url is reported only while the bundle is mounted, and only to a
// local caller (atlasKBURL).
func (m *MultiKBServer) SetAtlasAddr(addr string, tls bool) bool {
	m.atlasURL = webui.LoopbackURL(addr, tls)
	return m.atlasURL != ""
}

// servedAtlasURL is the Atlas address, "" unless EnableWeb mounted a bundle.
func (m *MultiKBServer) servedAtlasURL() string {
	if m == nil || m.web == nil || m.web.Static == nil {
		return ""
	}
	return m.atlasURL
}

// APIPrefix is the public, versioned, read-only API.
const APIPrefix = "/api/v1"

// apiPublicTiers is the explicit mask of the tiers /api/v1 serves. Never "all
// but internal": a tier added later must be closed on the public mount by default.
const apiPublicTiers = tierStable | tierPreview

// APIConfig is what the public API mount needs from the configuration.
type APIConfig struct {
	CORSOrigins        []string
	MaxStreamsPerToken int
	MaxStreams         int
}

// EnableAPI turns on the public read-only API at /api/v1 (api.enabled). It is
// independent of EnableWeb.
func (m *MultiKBServer) EnableAPI(cfg APIConfig) {
	m.api = &cfg
}

// readiness folds every mounted KB's audit state into one verdict, and returns
// the per-KB view alongside it (D176).
//
// Readiness gates on a required-mode audit sink (D119) so an operator — or a
// readinessProbe — notices before the next required-mode call is rejected. The
// single-KB handlers did that; this one did not, and serveHTTP builds a
// MultiKBServer unconditionally, so on the HTTP path the audit-aware code was
// unreachable and a server that would refuse every write reported itself ready.
//
// Any degraded KB makes the process not ready: a probe must pick one answer,
// and the conservative one is the only safe choice.
func (s *mountSet) readiness() (ready bool, kbs []KBInfo, degraded []string) {
	ready = len(s.servers) > 0
	kbs = make([]KBInfo, len(s.kbs))
	copy(kbs, s.kbs)
	for i := range kbs {
		srv, ok := s.servers[kbs[i].Name]
		if !ok {
			continue
		}
		st := srv.auditState()
		if st == nil {
			continue
		}
		kbs[i].Audit = st
		if !auditGate(st) {
			ready = false
			degraded = append(degraded, kbs[i].Name)
		}
	}
	return ready, kbs, degraded
}

// NewMultiKBServer creates a multi-KB server.
func NewMultiKBServer(version string) *MultiKBServer {
	m := &MultiKBServer{
		version:    version,
		runHistory: newRunHistory(),
	}
	m.mounted.Store(&mountSet{servers: map[string]*Server{}, views: &routedViewCache{byKey: map[string]*Server{}}})
	return m
}

// MountKB registers a KB with the given name and creates a dedicated MCP
// server for it.
func (m *MultiKBServer) MountKB(name string, setupFn func(s *Server)) {
	srv := m.newKBServer(name, setupFn)
	next := m.set().with(name, srv)
	if next.routed != nil {
		// The copied view reads the previous snapshot: build it again.
		next.routed = m.buildRouted(next, next.routedNames, routedNormal)
		next.views.byKey[routedViewKey(next.routedNames, routedNormal)] = next.routed
	}
	m.mounted.Store(next)
}

// newKBServer builds the dedicated server of the KB name, not yet mounted.
func (m *MultiKBServer) newKBServer(name string, setupFn func(s *Server)) *Server {
	srv := New(m.version)
	srv.liveSurveyor = m.surveyors.hasLive
	srv.SetPolicyKB(name)
	srv.SetFeedback(m.feedback)
	srv.atlasURL = m.servedAtlasURL
	setupFn(srv)
	return srv
}

// FlushReadAccess writes the read-access log of every mounted KB. serveHTTP
// calls it once the listener has drained (D1529).
func (m *MultiKBServer) FlushReadAccess() {
	for _, srv := range m.set().servers {
		srv.FlushReadAccess()
	}
}

// MaxBareToolNameLen is the length of the longest tool name the registry
// registers. The client uses it to compute a tool
// identifier budget without listing tools (D201); TestMaxBareToolNameLen
// fails when a longer tool is added without raising it.
const MaxBareToolNameLen = 20

// resourceBaseURL reconstructs this server's own externally-visible base URL
// (scheme://host, no path) from one request, for RFC 9728's self-describing
// "resource" and "authorization_servers" fields (D132): cartographer
// validates its own static bearer tokens rather than delegating to a
// separate OAuth authorization server (docs/transport-auth.md), so there is
// no distinct issuer to plumb through config — the server names itself in
// both fields. scheme is inferred from X-Forwarded-Proto (set by a
// TLS-terminating reverse proxy) or, failing that, from whether the
// connection itself is TLS (which then wins over the header); r.Host already carries the port, if any.
// X-Forwarded-Proto is client-controlled when no proxy overwrites it, so only
// the two schemes this server can actually be reached on are honoured, and
// only the first hop of a proxy chain ("https, http") is read.
//
// This is the answer of a server without auth.resource_metadata. With the
// section and authentication on, the auth middleware answers from the
// operator's values and nothing of the request (D100052).
func resourceBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		// TRAP: this server terminates TLS, so no header may say otherwise.
		return "https://" + r.Host
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		first := strings.TrimSpace(strings.Split(proto, ",")[0])
		if first == "http" || first == "https" {
			scheme = first
		}
	}
	return scheme + "://" + r.Host
}

// Handler returns the HTTP handler that routes MCP requests to the correct
// KB server, plus /health, /ready, /clients and the RFC 9728
// well-known/oauth-protected-resource metadata endpoint (D132; auth.go's
// isPublicPath exempts the same path from authentication). With
// auth.resource_metadata and authentication on, the auth middleware answers
// that path first and this route is not reached. Three ways to select a KB:
//   - bare /mcp: auto-routes when exactly one KB is mounted;
//   - /mcp?kb=<name>: explicit selection by query parameter;
//   - /mcp/<name>: explicit selection by path.
//
// /mcp/<name> and ?kb= may not disagree: if both are present and name the
// same KB, path wins as the explicit route; if they differ, the request is
// rejected with 400 (conflicting kb selection) rather than silently
// preferring one over the other.
func (m *MultiKBServer) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = withLocalCaller(r)
		ms := m.set()
		r = r.WithContext(context.WithValue(r.Context(), mountSetKey{}, ms))
		switch {
		case r.URL.Path == "/health":
			// Liveness: always 200 with status "ok", even when not ready.
			// auth.isPublicPath exempts this path, and probes depend on the
			// shape. Only `ready` reflects the audit gate (D176).
			w.Header().Set("Content-Type", "application/json")
			ready, kbs, _ := ms.readiness()
			result := map[string]interface{}{
				"status":     "ok",
				"version":    m.version,
				"started_at": processStartedAt,
				"ready":      ready,
				// The component protocol (internal/componentproto), public so
				// a Surveyor can refuse an unsupported server before its
				// first beat. /health stays liveness.
				"component_protocol":     componentproto.Protocol,
				"component_min_protocol": componentproto.MinProtocol,
			}
			// The build of the answering executable (D2164):
			// two builds can share a version, and a restart or a repair has to
			// tell them apart. Absent when the binary cannot name itself.
			if b := buildid.Self(); b != "" {
				result["build"] = b
			}
			// D187: the client needs to know the mount topology before it
			// writes a single MCP entry, and /health is the probe it already
			// performs first. Emitted only when routing is on, so an older
			// client and a per-KB server stay byte-identical.
			if ms.routed != nil {
				result["mount_mode"] = "routed"
				result["routed_path"] = RoutedMountPath
			}
			// D1096: the body follows the caller's token. An anonymous probe
			// (auth on, no valid token: the middleware attaches no principal)
			// learns that the server is alive, ready, which version and where
			// the routed endpoint is, and no KB. An identified caller (a valid
			// token, or the local admin with auth off) also gets the KBs it
			// reads. TRAP: kbs is always a list, never null, for an identified
			// caller: client.Health.KBs is a pointer and null would read as
			// "this server does not list its KBs".
			if auth.PrincipalFromContext(r.Context()).ID != "" {
				visible := make([]KBInfo, 0, len(kbs))
				for _, info := range kbs {
					if kbRosterVisible(r.Context(), info.Name) {
						if srv, ok := ms.servers[info.Name]; ok {
							info.Capabilities = m.capsCache.get(info.Name, srv.kbRef, m.capsCache.current())
							if pushHealthVisible(r.Context(), info.Name) {
								info.Push = m.pushHealth.peek(info.Name) // never git here (D2595)
							}
							if m.runHistory != nil && surveyorHealthVisible(r.Context(), info.Name) {
								info.Surveyor = m.runHistory.health(info.Name, m.surveyors.clock())
							}
						}
						visible = append(visible, info)
					}
				}
				result["kbs"] = visible
				if rows := m.skipped.visible(r.Context()); len(rows) > 0 {
					result["skipped_kbs"] = rows
				}
				// D254: additive, and only when a newer release is known —
				// absent means unknown or up to date.
				if m.latestVersion != nil {
					if latest := m.latestVersion(); latest != "" {
						result["latest_version"] = latest
					}
				}
				// Admin only: the names of the degraded files are operational
				// detail. Absent when healthy; ready and status never move.
				if p := auth.PrincipalFromContext(r.Context()); p.ID != "" && p.Policy.Admin && m.authReloadHealth != nil {
					if h := m.authReloadHealth(); h.Degraded() {
						result["auth_reload"] = h
					}
				}
			}
			json.NewEncoder(w).Encode(result)
			return

		case r.URL.Path == auth.WellKnownProtectedResourcePath:
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			base := resourceBaseURL(r)
			w.Write(auth.ProtectedResourceMetadata(base, base))
			return

		case r.URL.Path == "/ready":
			w.Header().Set("Content-Type", "application/json")
			ready, _, degraded := ms.readiness()
			if !ready {
				w.WriteHeader(http.StatusServiceUnavailable)
				// The count and the names follow the caller's token, as on
				// /health (D1096): a token scoped to kb-a learns neither how
				// many KBs are mounted nor which others are degraded. Admin
				// and the auth-off local admin read every KB.
				mounted := make([]string, 0, len(ms.servers))
				for name := range ms.servers {
					mounted = append(mounted, name)
				}
				body := map[string]interface{}{"ready": false, "kbs": len(readableKBs(r.Context(), mounted))}
				if visible := readableKBs(r.Context(), degraded); len(visible) > 0 {
					// Name them: a single boolean tells an operator that
					// something is wrong and nothing about where to look.
					body["degraded"] = visible
				}
				json.NewEncoder(w).Encode(body)
				return
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"ready": true})
			return

		case r.URL.Path == "/clients":
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			// Collect KB names and sort them for deterministic output.
			names := make([]string, 0, len(ms.servers))
			for name := range ms.servers {
				names = append(names, name)
			}
			sort.Strings(names)
			var overflow int64
			allRows := make([]ClientStat, 0)
			// The routed views record the traffic of every synchronized client
			// (their middleware, not the per-KB servers', sees it): one block
			// of rows per view, the view's set as kb.
			routedRows, routedOverflow := m.routedRoster(r.Context(), ms)
			overflow += routedOverflow
			for _, name := range names {
				// Rows of a KB the token cannot read are skipped before
				// ClientStats, so they add nothing to overflow either.
				if !kbRosterVisible(r.Context(), name) {
					continue
				}
				srv := ms.servers[name]
				stats, o := srv.ClientStats()
				overflow += o
				for _, st := range stats {
					st.KB = name
					allRows = append(allRows, st)
				}
			}
			allRows = append(allRows, routedRows...)
			sort.SliceStable(allRows, func(i, j int) bool {
				x, y := allRows[i], allRows[j]
				if x.KB != y.KB {
					return x.KB < y.KB
				}
				if x.ClientName != y.ClientName {
					return x.ClientName < y.ClientName
				}
				return x.ClientVersion < y.ClientVersion
			})
			result := map[string]interface{}{"clients": allRows}
			if overflow > 0 {
				result["overflow"] = overflow
			}
			json.NewEncoder(w).Encode(result)
			return

		// D187/D288: the routed mount. The KB travels in the tool arguments here
		// (the allowed set in ?kbs=, which only narrows), so a ?kb= on this URL is a second channel for the same choice — refused
		// rather than silently preferred, the same rule /mcp/<name> already
		// applies to a conflicting ?kb=. The guard is on ms.routed, not on the
		// path alone: with no routed mount enabled the path falls through to
		// /mcp/<name>, so a KB that happens to be named "routed" keeps its own
		// endpoint instead of being shadowed by a mode nobody turned on.
		case r.URL.Path == RoutedMountPath && ms.routed != nil:
			if r.URL.Query().Get("kb") != "" {
				http.Error(w, "conflicting kb selection: the routed mount takes the KB as a tool argument, not as a query parameter", http.StatusBadRequest)
				return
			}
			access := r.URL.Query().Get("access")
			switch access {
			case "", AccessReadValue, AccessReadMinValue:
			default:
				http.Error(w, fmt.Sprintf("invalid access %q: the accepted values are %q and %q (omit it for the connection's normal access)", access, AccessReadValue, AccessReadMinValue), http.StatusBadRequest)
				return
			}
			provisioned := false
			switch v := r.URL.Query().Get(ProvisionedParam); v {
			case "":
			case ProvisionedValue:
				provisioned = true
			default:
				http.Error(w, fmt.Sprintf("invalid provisioned %q: the only accepted value is %q (omit it for a client that has no Cartographer client side)", v, ProvisionedValue), http.StatusBadRequest)
				return
			}
			isolated := false
			switch v := r.URL.Query().Get(IsolatedParam); v {
			case "":
			case IsolatedValue:
				isolated = true
			default:
				http.Error(w, fmt.Sprintf("invalid isolated %q: the only accepted value is %q (omit it for a session that may name the other KBs of the token)", v, IsolatedValue), http.StatusBadRequest)
				return
			}
			q := r.URL.Query()
			srv, unknown, renamed, ro, err := m.routedForReadOnlyIn(ms, r.Context(), q["kbs"], access, q[ReadonlyParam], isolated)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if access != "" {
				w.Header().Set(AccessHeader, access)
			}
			// #1409: confirm the names applied (even none) to a request that
			// carried the parameter; an older server never sends it.
			if _, asked := q[ReadonlyParam]; asked {
				w.Header().Set(ReadonlyHeader, strings.Join(ro, ","))
			}
			ctx := withRoutedRenamed(withRoutedUnknown(r.Context(), unknown), renamed)
			// access= already makes the whole connection read-only and wins: the
			// names are redundant there (decision 3), so they are not applied.
			if access == "" {
				ctx = withRoutedReadOnly(ctx, ro)
				// reach=: only the names this request also set read-only (the
				// same resolution as readonly=, against ro), so a name outside
				// the set or still writable here is dropped without a trace.
				ctx = withRoutedReach(ctx, m.readOnlyIn(ms, ro, q[ReachParam]))
			}
			if provisioned {
				ctx = withProvisioned(ctx)
			}
			// Isolated: the set goes on the OUTER context, so the code that runs
			// before dispatch (the connection notice, the refusals) already sees
			// it. The header is confirmed on every response.
			if isolated {
				w.Header().Set(IsolatedHeader, IsolatedValue)
				ctx = withRoutedSet(withIsolated(ctx), srv.connKBs)
			}
			srv.handleMCP(w, r.WithContext(ctx))
			return

		case r.URL.Path == "/mcp":
			kbName := r.URL.Query().Get("kb")

			// Single-KB mode: if only one KB is mounted, use it as default.
			if kbName == "" && len(ms.servers) == 1 {
				for name, srv := range ms.servers {
					srv := srv
					// A token with no grant on the only KB is told what a server
					// of several KBs tells a request that names none.
					if p := auth.PrincipalFromContext(r.Context()); p.ID != "" && !kbRosterVisible(r.Context(), name) {
						http.Error(w, "kb parameter required", http.StatusBadRequest)
						return
					}
					srv.handleMCP(w, r)
					return
				}
			}

			if kbName == "" {
				http.Error(w, "kb parameter required", http.StatusBadRequest)
				return
			}
			m.serveKB(w, r, ms, kbName)
			return

		case strings.HasPrefix(r.URL.Path, "/mcp/"):
			pathName := strings.TrimPrefix(r.URL.Path, "/mcp/")
			if queryName := r.URL.Query().Get("kb"); queryName != "" && queryName != pathName {
				http.Error(w, "conflicting kb selection: /mcp/<name> and ?kb= name different KBs, use one of them", http.StatusBadRequest)
				return
			}
			m.serveKB(w, r, ms, pathName)
			return

		// The component route family (internal/componentproto): the
		// Surveyor's heartbeat and settings, Compass's usage and settings.
		// Client-to-server metadata, always routed and inside the same auth
		// chain as /mcp.
		case componentPathRouted(r.URL.Path):
			m.handleComponent(w, r)
			return

		// The 0.28 routes, released and so kept as aliases for the 0.29
		// series: frozen, protocol 0 (no negotiation), with the token-kind
		// check of the client routes they alias.
		case r.URL.Path == componentproto.LegacyUsagePath:
			if !requireKind(w, r, componentproto.KindClient) {
				return
			}
			m.handleUsage(w, r, false)
			return
		case r.URL.Path == componentproto.LegacyClientSettingsPath:
			if !requireKind(w, r, componentproto.KindClient) {
				return
			}
			m.handleClientSettings(w, r)
			return

		// The read-only UI API (D226). It sits inside the same auth chain as
		// /mcp and below every endpoint above, so a KB named "api" keeps its
		// own /mcp/<name> route and nothing here shadows /health or the OAuth
		// metadata. Absent when the UI is disabled: the path then 404s like
		// any other unknown one, with no hint that it could have existed.
		case m.web != nil && (r.URL.Path == UIAPIPrefix || strings.HasPrefix(r.URL.Path, UIAPIPrefix+"/")):
			m.handleUIAPI(w, r)
			return

		// The public read-only API: no withOperator (generic wording), only the
		// stable and preview tiers. Absent unless api.enabled.
		case m.api != nil && (r.URL.Path == APIPrefix || strings.HasPrefix(r.URL.Path, APIPrefix+"/")):
			m.serveAPI(w, r, APIPrefix, apiPublicTiers)
			return

		// The embedded UI (D227). The SPA owns everything below /ui/ and
		// nothing outside it, which is what stops the client-routing fallback
		// from swallowing /mcp, /health, /ready, /clients or /api.
		// A plugin's page (uiapi_pluginpage.go): plugin code, served sandboxed
		// on an opaque origin and never by the SPA, whose CSP is the Atlas's.
		case m.web != nil && strings.HasPrefix(r.URL.Path, PluginPagePrefix):
			m.servePluginPageFile(w, r)
			return

		case m.web != nil && m.web.Static != nil && strings.HasPrefix(r.URL.Path, webui.MountPath):
			m.web.Static.ServeHTTP(w, r)
			return

		// /ui without its trailing slash is a permanent redirect, so a
		// bookmark ends up on the canonical path. "/" is handled outside the
		// auth chain by webui.RedirectRoot, because a browser reaching the
		// bare address has no token yet.
		case m.web != nil && m.web.Static != nil && r.URL.Path == "/ui":
			http.Redirect(w, r, webui.MountPath, http.StatusMovedPermanently)
			return

		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})
}

// serveKB routes r to the named KB's MCP handler, or responds 404 "unknown
// kb" if no KB with that name is mounted. Per-tool/per-resource
// authorization happens centrally in Server.dispatch (installPolicy), not
// here.
func (m *MultiKBServer) serveKB(w http.ResponseWriter, r *http.Request, ms *mountSet, kbName string) {
	srv, ok := ms.servers[kbName]
	// A KB the token holds no grant on answers as one that is not mounted.
	if p := auth.PrincipalFromContext(r.Context()); ok && p.ID != "" && !kbRosterVisible(r.Context(), kbName) {
		ok = false
	}
	if !ok {
		if text := m.notMountedText(r.Context(), kbName); text != "" {
			http.Error(w, text, http.StatusNotFound)
			return
		}
		http.Error(w, fmt.Sprintf("unknown kb %q", kbName), http.StatusNotFound)
		return
	}
	srv.handleMCP(w, r)
}
