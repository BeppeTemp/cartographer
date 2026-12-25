package mcpserver

import (
	"net/http"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/branding"
)

// apiTier says how stable a route is promised to be.
type apiTier int

const (
	// tierStable: a breaking change is a new API version.
	tierStable apiTier = 1 << iota
	// tierPreview: may change in a minor release.
	tierPreview
	// tierInternal: the Atlas's own, never offered to another client.
	tierInternal
)

// tierAll is what the Atlas mount serves.
const tierAll = tierStable | tierPreview | tierInternal

func (t apiTier) String() string {
	switch t {
	case tierStable:
		return "stable"
	case tierPreview:
		return "preview"
	case tierInternal:
		return "internal"
	}
	return "unknown"
}

// apiHandler serves one route. kbName and srv are empty/nil for a route that is
// not KB-scoped; for a KB-scoped one the KB is resolved, exists and is visible
// to the caller by the time the handler runs.
type apiHandler func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, kbName string, srv *Server)

// apiRoute is one read route of the UI API: one definition, with its tier.
// A new read route is added here, never by a `case` in the dispatcher.
type apiRoute struct {
	// Pattern is relative to the mount prefix; `{kb}` is the second segment of
	// a KB-scoped route. Any other `{x}` segment is a path variable that
	// matches one non-empty segment; the handler reads it from the URL.
	Pattern string
	Tier    apiTier
	Summary string
	Handler apiHandler
	// Query are the query parameters the OpenAPI document declares.
	Query []apiParam
	// Response is a value of the 200 body's Go type; nil is a free-form
	// object, allowed for preview routes only (TestAPIRoutes_TableIsComplete).
	Response any
	// Errors are the statuses besides 401 (and 404 on a KB route) the route
	// documents.
	Errors []int
	// Events, when set, makes the route a server-sent event stream: the 200
	// body is text/event-stream and these are its events (Response stays nil
	// or the main payload). Tests that GET every route skip it.
	Events []apiEvent

	segments []string
}

func (rt apiRoute) kbScoped() bool {
	return len(rt.segments) >= 2 && rt.segments[1] == "{kb}"
}

func isPathVar(seg string) bool {
	return len(seg) > 2 && seg[0] == '{' && seg[len(seg)-1] == '}'
}

// pathVars names the path variables of the route other than {kb}.
func (rt apiRoute) pathVars() []string {
	var out []string
	for _, seg := range rt.segments {
		if isPathVar(seg) && seg != "{kb}" {
			out = append(out, seg[1:len(seg)-1])
		}
	}
	return out
}

// match reports whether the path segments are the route's. Literal segments
// are compared exactly; a `{x}` variable matches any non-empty segment.
func (rt apiRoute) match(segments []string) bool {
	if len(segments) != len(rt.segments) {
		return false
	}
	for i, want := range rt.segments {
		if isPathVar(want) {
			if segments[i] == "" {
				return false
			}
			continue
		}
		if segments[i] != want {
			return false
		}
	}
	return true
}

// apiEvent is one event name of a stream and the Go type of its data.
type apiEvent struct {
	Name string
	Data any
}

// kbRoute adapts a handler that needs only the resolved server.
func kbRoute(fn func(w http.ResponseWriter, r *http.Request, srv *Server)) apiHandler {
	return func(_ *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, srv *Server) {
		fn(w, r, srv)
	}
}

// apiParam is a documented query parameter.
type apiParam struct {
	Name, Description, Type string
	Required                bool
}

var (
	errsBadRequest = []int{http.StatusBadRequest}
	limitParam     = apiParam{Name: "limit", Description: "Maximum number of items", Type: "integer"}
)

// apiRoutes is the table. Tiers: stable = what an external dashboard is
// promised; preview = readable by one but may change in a minor release;
// internal = the Atlas's own (settings, secrets, artifacts, operator panels).
var apiRoutes = buildAPIRoutes([]apiRoute{
	{Pattern: "/kbs", Tier: tierStable, Summary: "List the KBs the caller can see", Response: uiKBList{},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) { m.uiListKBs(w, r) }},
	{Pattern: "/kb-map", Tier: tierPreview, Summary: "The KBs the caller can see, with their relations and cross-KB links", Response: uiKBMap{},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) { m.uiKBMap(w, r) }},
	{Pattern: "/whoami", Tier: tierStable, Summary: "Describe the caller's identity and permissions", Response: uiWhoamiBody{},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) { m.uiWhoami(w, r) }},
	{Pattern: "/settings", Tier: tierInternal, Summary: "Read the server settings the Atlas edits",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiSettings(w, r)
		}},
	{Pattern: "/tokens/last-use", Tier: tierInternal, Summary: "The last use of each live token, from the audit log (admin only)",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiTokensLastUse(w, r)
		}},
	{Pattern: "/extensions", Tier: tierInternal, Summary: "Read the plugin views, apps and plugins the Atlas shows", Response: uiExtensionsBody{},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiExtensions(w, r)
		}},
	{Pattern: "/plugins/{plugin}/page", Tier: tierInternal, Summary: "A capability URL for a plugin's sandboxed Atlas page", Response: uiPluginPageBody{},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiPluginPage(w, r)
		}},
	{Pattern: "/branding", Tier: tierInternal, Summary: "Read the plugin branding the Atlas wears", Response: uiBrandingBody{},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiBranding(w, r)
		}},
	{Pattern: "/branding/logo-light", Tier: tierInternal, Summary: "Read the branding image logo-light",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiBrandingAsset(w, r, func(b *branding.Active) string { return b.Meta.LogoLight })
		}},
	{Pattern: "/branding/logo-dark", Tier: tierInternal, Summary: "Read the branding image logo-dark",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiBrandingAsset(w, r, func(b *branding.Active) string { return b.Meta.LogoDark })
		}},
	{Pattern: "/releases", Tier: tierInternal, Summary: "Read the release notes the Atlas shows",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiReleases(w, r)
		}},

	{Pattern: "/kbs/{kb}/overview", Tier: tierStable, Summary: "Counts and collections of a KB", Response: uiOverviewBody{},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, srv *Server) {
			m.uiOverviewCached(w, r, srv)
		}},
	{Pattern: "/kbs/{kb}/concept", Tier: tierStable, Summary: "Read one concept", Response: uiConceptBody{}, Errors: errsBadRequest,
		Query:   []apiParam{{Name: "id", Description: "Concept id", Required: true}},
		Handler: kbRoute(func(w http.ResponseWriter, r *http.Request, srv *Server) { uiConcept(w, r, srv.kbRef, srv) })},
	{Pattern: "/kbs/{kb}/search", Tier: tierStable, Summary: "Keyword search over a KB", Response: apiSearchResult{}, Errors: errsBadRequest,
		Query: []apiParam{{Name: "q", Description: "Query", Required: true}, {Name: "scope", Description: "A map name or id prefix"},
			limitParam, {Name: "include_archived", Description: "1 to include archived pages"}},
		Handler: kbRoute(uiSearch)},
	{Pattern: "/kbs/{kb}/changes", Tier: tierStable, Summary: "Changes since a point in time", Response: changesSinceResult{}, Errors: errsBadRequest,
		Query:   []apiParam{{Name: "since", Description: "RFC 3339 time or <N>d/<N>h, default 7d"}, limitParam},
		Handler: kbRoute(uiChanges)},
	{Pattern: "/kbs/{kb}/events", Tier: tierStable, Summary: "A resumable stream of the KB's changes (server-sent events)",
		Response: apiStreamChanges{}, Errors: []int{http.StatusTooManyRequests, http.StatusMethodNotAllowed, http.StatusInternalServerError, http.StatusServiceUnavailable},
		Query: []apiParam{{Name: "cursor", Description: "The id of an event to continue from, a commit sha or a blind cursor (the Last-Event-ID header wins)"}},
		Events: []apiEvent{{"hello", apiStreamHello{}}, {"changes", apiStreamChanges{}},
			{"reset", apiStreamReset{}}, {"end", apiStreamEnd{}}},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, name string, srv *Server) {
			m.apiEvents(w, r, name, srv)
		}},

	{Pattern: "/kbs/{kb}/graph", Tier: tierPreview, Summary: "The link graph",
		Handler: kbRoute(func(w http.ResponseWriter, r *http.Request, srv *Server) { uiGraphCached(w, r, srv.kbRef) })},
	{Pattern: "/kbs/{kb}/graph/external", Tier: tierPreview, Summary: "The cross-KB edges of the pages the caller sees", Response: uiGraphExternalBody{}, Errors: errsBadRequest,
		Query:   []apiParam{{Name: "scope", Description: "One top-level collection"}, limitParam},
		Handler: kbRoute(func(w http.ResponseWriter, r *http.Request, srv *Server) { uiGraphExternal(w, r, srv.kbRef) })},
	{Pattern: "/kbs/{kb}/graph/clusters", Tier: tierPreview, Summary: "The link graph as clusters", Errors: errsBadRequest,
		Query: []apiParam{{Name: "scope", Description: "One top-level collection"},
			{Name: "unfold", Description: "Comma-separated cluster ids to unfold, at most 50"},
			{Name: "focus", Description: "A concept id whose cluster is unfolded and which is drawn"},
			{Name: "type", Description: "A type to keep, repeatable: clusters answer with how many members match"},
			{Name: "status", Description: "A status to keep, repeatable: clusters answer with how many members match"}},
		Handler: kbRoute(func(w http.ResponseWriter, r *http.Request, srv *Server) { uiGraphClustersCached(w, r, srv.kbRef) })},
	{Pattern: "/kbs/{kb}/lint", Tier: tierPreview, Summary: "Lint findings",
		Query: []apiParam{limitParam, {Name: "cursor", Description: "The next_cursor of the previous page"},
			{Name: "concept", Description: "Only the findings of this concept id (counts describe them)"}},
		Handler: kbRoute(uiLintCached)},
	{Pattern: "/kbs/{kb}/checks", Tier: tierPreview, Summary: "The lint checks and their state",
		Handler: kbRoute(func(w http.ResponseWriter, _ *http.Request, srv *Server) { uiChecks(w, srv.kbRef) })},
	{Pattern: "/kbs/{kb}/maps", Tier: tierPreview, Summary: "Maps and journals with their ontology",
		Handler: kbRoute(uiMaps)},
	{Pattern: "/kbs/{kb}/history", Tier: tierPreview, Summary: "The commit history of a concept",
		Handler: kbRoute(uiHistory)},
	{Pattern: "/kbs/{kb}/diff", Tier: tierPreview, Summary: "A concept's text before and after a time span", Errors: errsBadRequest,
		Query: []apiParam{
			{Name: "id", Description: "The concept id", Required: true},
			{Name: "from", Description: "Start of the span, RFC 3339: the span is [from, to]; the text before is the newest revision strictly before from", Required: true},
			{Name: "to", Description: "End of the span, RFC 3339 (default now): the text after is the newest revision at or before it"}},
		Handler: kbRoute(uiDiff)},
	{Pattern: "/kbs/{kb}/work", Tier: tierPreview, Summary: "Open work items and unchecked items",
		Handler: kbRoute(uiWork)},
	{Pattern: "/kbs/{kb}/sources", Tier: tierPreview, Summary: "Registered sources",
		Handler: kbRoute(uiSources)},
	{Pattern: "/kbs/{kb}/retired", Tier: tierPreview, Summary: "Retired pages",
		Handler: kbRoute(uiRetired)},
	{Pattern: "/kbs/{kb}/services", Tier: tierPreview, Summary: "The Service concepts",
		Handler: kbRoute(func(w http.ResponseWriter, r *http.Request, srv *Server) { uiServices(w, r, srv.kbRef) })},
	{Pattern: "/kbs/{kb}/conflicts", Tier: tierPreview, Summary: "Open git conflicts",
		Handler: kbRoute(uiConflicts)},
	{Pattern: "/kbs/{kb}/assets", Tier: tierPreview, Summary: "The assets of a concept",
		Handler: kbRoute(uiAssets)},
	{Pattern: "/kbs/{kb}/feeds", Tier: tierPreview, Summary: "Feeds of a KB",
		Handler: kbRoute(uiFeeds)},
	{Pattern: "/kbs/{kb}/births", Tier: tierPreview, Summary: "The commit that added each concept",
		Handler: kbRoute(func(w http.ResponseWriter, r *http.Request, srv *Server) { uiBirths(w, r, srv.kbRef) })},
	{Pattern: "/kbs/{kb}/journal", Tier: tierPreview, Summary: "The last entries of the KB log",
		Handler: kbRoute(func(w http.ResponseWriter, r *http.Request, srv *Server) { uiJournal(w, r, srv.kbRef) })},
	{Pattern: "/kbs/{kb}/status", Tier: tierPreview, Summary: "Open gaps and searches that found nothing",
		Handler: kbRoute(uiStatus)},
	{Pattern: "/kbs/{kb}/revision", Tier: tierPreview, Summary: "The KB revision, for change polling",
		Handler: kbRoute(func(w http.ResponseWriter, r *http.Request, srv *Server) { uiRevision(w, r, srv.kbRef) })},
	{Pattern: "/kbs/{kb}/dashboards", Tier: tierPreview, Summary: "The KB's dashboards",
		Handler: kbRoute(uiDashboards)},
	{Pattern: "/kbs/{kb}/dashboards/{name}", Tier: tierPreview, Summary: "One dashboard, resolved for the caller", Errors: errsBadRequest,
		Handler: kbRoute(uiDashboard)},
	{Pattern: "/kbs/{kb}/maintenance/review", Tier: tierPreview, Summary: "The doctor's review agenda",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, name string, srv *Server) {
			uiMaintenance(w, r, srv, "review", func() repairInfo { return m.repairInfoOf(name, srv) })
		}},

	{Pattern: "/kbs/{kb}/maintenance/summary", Tier: tierInternal, Summary: "Auto-repair and doctor state",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, name string, srv *Server) {
			uiMaintenance(w, r, srv, "summary", func() repairInfo { return m.repairInfoOf(name, srv) })
		}},
	{Pattern: "/kbs/{kb}/components", Tier: tierInternal, Summary: "Deployed components, their runs and alarms",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, name string, srv *Server) {
			m.uiComponents(w, r, name, srv)
		}},
	{Pattern: "/kbs/{kb}/surveyor-history", Tier: tierInternal, Summary: "Daily Surveyor run counters", Response: surveyorHistoryBody{}, Errors: errsBadRequest,
		Query: []apiParam{{Name: "days", Description: "Days to return, 1 to 90, default 30"}},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, name string, srv *Server) {
			m.uiSurveyorHistory(w, r, name, srv)
		}},
	{Pattern: "/feedback/candidates", Tier: tierInternal, Summary: "Report candidates a Surveyor recorded", Errors: []int{http.StatusNotFound},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiFeedbackCandidates(w, r)
		}},
	{Pattern: "/feedback/candidates/draft", Tier: tierInternal, Summary: "A redacted draft report of one candidate, and its URL", Errors: errsBadRequest,
		Query: []apiParam{{Name: "id", Description: "The id of a candidate", Required: true}},
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, _ *Server) {
			m.uiFeedbackDraft(w, r)
		}},
	{Pattern: "/kbs/{kb}/asset", Tier: tierInternal, Summary: "Read one image asset of a concept", Errors: errsBadRequest,
		Query: []apiParam{{Name: "id", Description: "Concept id", Required: true},
			{Name: "path", Description: "The asset path, relative to the concept", Required: true}},
		Handler: kbRoute(uiAsset)},
	{Pattern: "/kbs/{kb}/artifacts", Tier: tierInternal, Summary: "Artifacts of a KB",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, srv *Server) {
			m.uiArtifactsCached(w, r, srv)
		}},
	{Pattern: "/kbs/{kb}/artifact", Tier: tierInternal, Summary: "One artifact",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, srv *Server) {
			m.uiArtifact(w, r, srv)
		}},
	{Pattern: "/kbs/{kb}/secrets", Tier: tierInternal, Summary: "Secrets panel",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, srv *Server) {
			m.uiSecrets(w, r, srv)
		}},
	{Pattern: "/kbs/{kb}/placeholders", Tier: tierInternal, Summary: "Placeholders and their resolution",
		Handler: func(m *MultiKBServer, w http.ResponseWriter, r *http.Request, _ string, srv *Server) {
			m.uiPlaceholders(w, r, srv)
		}},
	{Pattern: "/kbs/{kb}/audit", Tier: tierInternal, Summary: "The audit chain (admin only)",
		Handler: func(_ *MultiKBServer, w http.ResponseWriter, r *http.Request, name string, srv *Server) {
			uiAudit(w, r, name, srv)
		}},
})

func buildAPIRoutes(routes []apiRoute) []apiRoute {
	for i := range routes {
		routes[i].segments = strings.Split(strings.Trim(routes[i].Pattern, "/"), "/")
	}
	return routes
}

// serveAPI routes a request under prefix to the table, serving only the routes
// whose tier is in tiers. Read-only by construction: the table holds no route
// that mutates anything, so a bearer token that could write still cannot here.
// A route outside tiers, an unknown path and a KB the caller cannot see all
// answer the same 404.
// The one POST of the UI API, a plugin page's tool relay, is not in this table
// (handleUIAPI branches before here, uiapi_pluginrelay.go): a table of reads stays one.
func (m *MultiKBServer) serveAPI(w http.ResponseWriter, r *http.Request, prefix string, tiers apiTier) {
	ms := m.setFor(r.Context())
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeUIError(w, http.StatusMethodNotAllowed, uiCodeMethodNotAllow,
			"this API is read-only: use GET or HEAD", "")
		return
	}

	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/")
	segments := []string{}
	if rest != "" {
		segments = strings.Split(rest, "/")
	}

	if prefix == APIPrefix && len(segments) == 1 && "/"+segments[0] == apiOpenAPIPath {
		serveOpenAPI(w)
		return
	}

	var route *apiRoute
	for i := range apiRoutes {
		if apiRoutes[i].Tier&tiers != 0 && apiRoutes[i].match(segments) {
			route = &apiRoutes[i]
			break
		}
	}
	if route == nil {
		writeUINotFound(w)
		return
	}
	if !route.kbScoped() {
		m.auditAPIRead(w, r, prefix, route, segments, nil, func(w http.ResponseWriter) { route.Handler(m, w, r, "", nil) })
		return
	}

	name := segments[1]
	srv, ok := ms.servers[name]
	if !ok || srv.kbRef == nil || !uiKBVisible(r.Context(), srv.kbRef) {
		writeUINotFound(w)
		return
	}
	// Every read that reached a route is audited (apiaudit.go).
	m.auditAPIRead(w, r, prefix, route, segments, srv, func(w http.ResponseWriter) { route.Handler(m, w, r, name, srv) })
}
