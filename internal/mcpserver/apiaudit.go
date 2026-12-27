package mcpserver

import (
	"net/http"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/audit"
)

// The read routes of /api/ui/v1 and /api/v1 are audited like a tool call
// (D119): one attempt+completion pair per request that reached a route, with
// the principal, the KB, the route as the record's tool ("GET /api/v1/kbs/{kb}/concept")
// and the outcome. serveAPI is the one dispatcher of both mounts, so wrapping
// the handler there covers every route of the table, present and future.

// apiAuditParams are the query parameters copied into Resources: identifiers
// only, as auditResourceFields does for the tools. Free text (q), cursors and
// limits are never recorded.
var apiAuditParams = []string{"id", "scope", "kind", "name", "path"}

// apiAuditResources reads the allow-listed query parameters and the path
// variables other than {kb} of one request.
func apiAuditResources(r *http.Request, rt *apiRoute, segments []string) map[string]string {
	var out map[string]string
	set := func(k, v string) {
		if v == "" {
			return
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = joinAuditList([]string{v})
	}
	q := r.URL.Query()
	for _, p := range apiAuditParams {
		set(p, q.Get(p))
	}
	for i, seg := range rt.segments {
		if isPathVar(seg) && seg != "{kb}" && i < len(segments) {
			set(strings.Trim(seg, "{}"), segments[i])
		}
	}
	return out
}

// apiOutcome maps an HTTP status onto the audit outcome taxonomy.
func apiOutcome(status int) string {
	switch {
	case status >= 500:
		return audit.OutcomeInternalErr
	case status >= 400:
		return audit.OutcomeApplicationErr
	default:
		return audit.OutcomeSuccess
	}
}

// apiAuditWriter records the status and the size of the body written through
// it. It has no Flush of its own: Unwrap lets canFlush and
// http.ResponseController reach the writer underneath, so the event stream
// flushes and sets deadlines exactly as without it.
type apiAuditWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (a *apiAuditWriter) WriteHeader(code int) {
	if a.status == 0 {
		a.status = code
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *apiAuditWriter) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	n, err := a.ResponseWriter.Write(b)
	a.bytes += int64(n)
	return n, err
}

func (a *apiAuditWriter) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// SetAPIAuditLog attaches the audit sink of the API routes that are not
// KB-scoped (/kbs, /whoami, /settings, ...). It is the multi-KB server's own,
// not the routed view's, so it exists with no KB mounted. A KB-scoped route is
// recorded by that KB's server.
func (m *MultiKBServer) SetAPIAuditLog(l *audit.Log) {
	if l == nil {
		m.apiAudit = nil
		return
	}
	s := New(m.version)
	s.SetAuditLog(l)
	s.SetTransport("http")
	m.apiAudit = s
}

// auditAPIRead runs one route's handler between an attempt and a completion
// event. srv is the KB's server for a KB-scoped route; a route that is not
// KB-scoped is recorded by the sink of SetAPIAuditLog, with no KB. With no
// sink the handler simply runs (required mode always has one: the server does
// not start without its log). In required mode a sink that cannot record the
// attempt refuses the read (503) before the handler runs, as a tool call is
// refused. A handler that panics is recorded as internal_error, and the panic
// goes on to the server's recovery.
func (m *MultiKBServer) auditAPIRead(w http.ResponseWriter, r *http.Request, prefix string, rt *apiRoute, segments []string, srv *Server, run func(http.ResponseWriter)) {
	sink := srv
	if sink == nil {
		sink = m.apiAudit
	}
	if sink == nil {
		run(w)
		return
	}
	tool := r.Method + " " + prefix + rt.Pattern
	call, _, ok := sink.beginAuditCall(r.Context(), auditWhoOf(r.Context()), tool, true, apiAuditResources(r, rt, segments))
	if !ok {
		writeUIError(w, http.StatusServiceUnavailable, uiCodeUnavailable, "audit log unavailable: request rejected", "")
		return
	}
	aw := &apiAuditWriter{ResponseWriter: w}
	defer func() {
		if p := recover(); p != nil {
			call.endWith(sink, audit.OutcomeInternalErr, ToolResult{}, aw.bytes)
			panic(p)
		}
		status := aw.status
		if status == 0 {
			status = http.StatusOK
		}
		// The size is the body before compression, like result_bytes of a tool.
		call.endWith(sink, apiOutcome(status), ToolResult{}, aw.bytes)
	}()
	run(aw)
}
