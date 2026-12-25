package mcpserver

import (
	"encoding/json"
	"log"
	"net/http"
	gopath "path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// UIAPIPrefix is the versioned read-only JSON surface the embedded web UI
// consumes. It is deliberately *not* an MCP endpoint and not a public path:
// it sits behind the same OriginGuard → TokenStore chain as /mcp, and every
// response is filtered with the caller's own principal.
//
// The version is in the path because a browser and a server are upgraded at
// different moments: a stale tab must fail on a route that no longer exists
// rather than misread a changed shape.
const UIAPIPrefix = "/api/ui/v1"

// uiError is the one error envelope every UI API failure uses. A client that
// has to pattern-match on prose cannot tell a bad request from a missing
// concept, so the machine-readable code is mandatory and the message is for a
// human reading a panel.
type uiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

const (
	uiCodeInvalidRequest = "invalid_request"
	uiCodeNotFound       = "not_found"
	uiCodeMethodNotAllow = "method_not_allowed"
	uiCodeInternal       = "internal"
	uiNotFoundMessage    = "not found"
	uiInternalMessage    = "internal error"
)

// writeUIHeaders sets the headers shared by every UI API response, success or
// failure. no-store rather than a short max-age: these responses are derived
// from the caller's permissions, and a shared cache must never hand one
// principal's projection to another.
func writeUIHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}

func writeUIJSON(w http.ResponseWriter, status int, payload interface{}) {
	writeUIHeaders(w)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeUIError(w http.ResponseWriter, status int, code, message, field string) {
	writeUIJSON(w, status, map[string]interface{}{
		"error": uiError{Code: code, Message: message, Field: field},
	})
}

// writeUINotFound is the single answer for "no such KB", "no such concept" and
// "you may not see this one". Distinguishing them would turn the API into an
// existence oracle for a narrowed token, which is exactly what the MCP read
// path refuses to be.
func writeUINotFound(w http.ResponseWriter) {
	writeUIError(w, http.StatusNotFound, uiCodeNotFound, uiNotFoundMessage, "")
}

func writeUIInternal(w http.ResponseWriter, context string, err error) {
	log.Printf("ui api: %s: %v", context, err)
	writeUIError(w, http.StatusInternalServerError, uiCodeInternal, uiInternalMessage, "")
}

// handleUIAPI serves the Atlas mount: every tier of the route table.
func (m *MultiKBServer) handleUIAPI(w http.ResponseWriter, r *http.Request) {
	// The Atlas is the operator's own surface: it keeps the full texts (D1101).
	r = r.WithContext(withOperator(r.Context()))
	uiGzip(func(w http.ResponseWriter, r *http.Request) {
		// The one POST of the UI API (uiapi_pluginrelay.go): a plugin page's tool
		// call, relayed by the Atlas. It is not an entry of apiRoutes, which is
		// read-only by construction; every other POST keeps serveAPI's 405.
		if plugin, ok := relayPlugin(r.URL.Path); ok {
			m.uiPluginCall(w, r, plugin)
			return
		}
		m.serveAPI(w, r, UIAPIPrefix, tierAll)
	})(w, r)
}

// uiKBVisible reports whether the principal may see anything at all in this
// KB. A KB whose every collection is hidden is absent from the listing and
// answers 404 on every route, so its existence is not disclosed.
func uiKBVisible(ctx requestContext, k *kb.KB) bool {
	if WholeVisible(ctx, k, false) {
		return true
	}
	archives, err := k.ListArchives()
	if err != nil {
		return false
	}
	for _, name := range archives {
		if VisibleCollection(ctx, k, name, uiArchiveKind(k, name)) {
			return true
		}
	}
	return false
}

// uiArchiveKind reads a collection's declared kind, defaulting to "map" the
// same way map_list does: the kind decides whether a rule's `journals` or its
// `maps` list governs visibility.
func uiArchiveKind(k *kb.KB, name string) string {
	kind := "map"
	if meta, err := k.ReadArchiveMeta(name); err == nil {
		if v, ok := meta.Get("kind"); ok {
			if s, ok := v.(string); ok && s != "" {
				kind = s
			}
		}
	}
	return kind
}

// uiKBRow is one KB of GET /kbs.
type uiKBRow struct {
	Name         string                  `json:"name"`
	Status       string                  `json:"status"`
	Ready        bool                    `json:"ready"`
	Capabilities map[string]KBCapability `json:"capabilities,omitempty"`
	// Artifacts says whether this principal may open the Artifacts
	// panel: they are whole-KB resources (D238).
	Artifacts bool `json:"artifacts"`
	// Secrets says whether this principal may open the Secrets panel.
	Secrets bool `json:"secrets"`
	// ConceptsTotal is how many concepts this principal sees in the KB, and
	// ClusterThreshold the size above which the graph is served clustered:
	// together they let the Atlas choose flat or clustered before it asks for
	// any graph, without waiting for the overview. Both are omitted when the
	// KB could not be read.
	ConceptsTotal    *int `json:"concepts_total,omitempty"`
	ClusterThreshold int  `json:"cluster_threshold,omitempty"`
	// Relations is the view of the KBs this KB depends on, from the same
	// function and predicate as sync_pull's. It is present only for a caller
	// who reads the KB whole (settings.yaml is a whole-KB file) and only when
	// the KB declares any.
	Relations *kb.RelationView `json:"relations,omitempty"`
	// Contains is the view of the KBs this KB groups (settings.yaml contains),
	// present under the same conditions as Relations and only when the KB
	// declares any.
	Contains *kb.ContainsView `json:"contains,omitempty"`
	// RelationsUnavailable replaces Relations and Contains when reading either
	// failed: the list still loads, it is a display. It covers the KB's
	// relations in both senses, the dependencies and the contained KBs.
	RelationsUnavailable bool `json:"relations_unavailable,omitempty"`
	// RelationsUnavailableReason says why, whenever RelationsUnavailable is
	// set: no_origin_head (the remote's default branch is not known yet: sync
	// first) or read_failed.
	RelationsUnavailableReason string `json:"relations_unavailable_reason,omitempty"`
}

type uiKBList struct {
	KBs []uiKBRow `json:"kbs"`
}

// uiVisibleKB is one KB the caller may see: a row of GET /kbs and a node of
// GET /kb-map.
type uiVisibleKB struct {
	Info KBInfo
	Srv  *Server
}

// visibleKBs is the one loop that decides which KBs the caller is shown, sorted
// by name: GET /kbs and GET /kb-map both call it, so their sets cannot drift.
func (m *MultiKBServer) visibleKBs(ctx requestContext) []uiVisibleKB {
	ms := m.setFor(ctx)
	_, infos, _ := ms.readiness()
	var out []uiVisibleKB
	for _, info := range infos {
		srv, ok := ms.servers[info.Name]
		if !ok || srv.kbRef == nil || !uiKBVisible(ctx, srv.kbRef) {
			continue
		}
		out = append(out, uiVisibleKB{Info: info, Srv: srv})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Info.Name < out[j].Info.Name })
	return out
}

func (m *MultiKBServer) uiListKBs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows := []uiKBRow{}
	for _, v := range m.visibleKBs(ctx) {
		info, srv := v.Info, v.Srv
		row := uiKBRow{
			Name:         info.Name,
			Status:       info.Status,
			Ready:        info.Status == "normal",
			Capabilities: m.capsCache.get(info.Name, srv.kbRef, m.capsCache.current()),
			Artifacts:    uiArtifactsVisible(ctx, srv.kbRef),
			Secrets:      uiSecretsVisible(ctx, srv.kbRef),
		}
		if row.Ready {
			// Only a ready KB: an error is not memoized, so a KB that cannot
			// read its relations would repeat its git calls on every poll.
			if WholeVisible(ctx, srv.kbRef, false) {
				if v, cv, err := relationViewsFor(ctx, srv.kbRef); err != nil {
					row.RelationsUnavailable = true
					row.RelationsUnavailableReason = relationsReasonFor(err)
				} else {
					if len(v.Declared) > 0 {
						row.Relations = &v
					}
					if len(cv.Declared) > 0 {
						row.Contains = &cv
					}
				}
			}
			if n, ok := uiVisibleTotal(ctx, srv.kbRef); ok {
				row.ConceptsTotal, row.ClusterThreshold = &n, kb.ClusterThreshold
			}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	writeUIJSON(w, http.StatusOK, uiKBList{KBs: rows})
}

type uiCollectionRow struct {
	Name     string `json:"name"`
	Title    string `json:"title,omitempty"`
	Kind     string `json:"kind"`
	Concepts int    `json:"concepts"`
	Expanded int    `json:"expanded_concepts"`
	// Archive marks a map that lists retired pages by design (D820).
	Archive bool `json:"archive"`

	// Description is the Map's one line, cut as atlas_overview cuts it.
	Description string `json:"description,omitempty"`
}

type uiConceptCounts struct {
	ByStatus map[string]int `json:"by_status"`
	ByType   map[string]int `json:"by_type"`
	Total    int            `json:"total"`
}

type uiLintCounts struct {
	ByCheck map[string]int `json:"by_check"`
	Total   int            `json:"total"`
}

// uiOverviewBody is the body of GET /kbs/{kb}/overview.
type uiOverviewBody struct {
	Collections []uiCollectionRow `json:"collections"`
	Concepts    uiConceptCounts   `json:"concepts"`
	Lint        uiLintCounts      `json:"lint"`
}

func (m *MultiKBServer) uiOverview(w http.ResponseWriter, r *http.Request, srv *Server) {
	k := srv.kbRef
	ctx := r.Context()
	// The facets come from the stat-validated graph cache (D241), not from a
	// read of every concept file: a warm overview parses nothing, which is
	// what keeps a 50k-concept KB's page load, KB switch and live refresh
	// cheap.
	catalog, err := k.ConceptCatalog()
	if err != nil {
		writeUIInternal(w, "overview: walk", err)
		return
	}
	var res ConceptQueryResult
	res.Entries = make([]ConceptEntry, 0, len(catalog))
	for _, c := range catalog {
		id := string(c.ID)
		if !Visible(ctx, k, id) {
			continue
		}
		res.Entries = append(res.Entries, ConceptEntry{
			ID: id, Collection: conceptCollection(id), Expanded: c.Expanded,
			Title: c.Title, Type: c.Type, Status: c.Status,
		})
	}

	// Every count below is derived from the permission-filtered walk, never
	// from kb_status' own totals: kb_status walks the whole KB, so reusing its
	// numbers here would let a narrowed token infer how many concepts it is
	// not allowed to see.
	byType := map[string]int{}
	byStatus := map[string]int{}
	perCollection := map[string]*struct{ Concepts, Expanded int }{}
	for _, e := range res.Entries {
		if e.Type != "" {
			byType[e.Type]++
		}
		if e.Status != "" {
			byStatus[e.Status]++
		}
		if e.Collection == "" {
			continue
		}
		agg, ok := perCollection[e.Collection]
		if !ok {
			agg = &struct{ Concepts, Expanded int }{}
			perCollection[e.Collection] = agg
		}
		agg.Concepts++
		if e.Expanded {
			agg.Expanded++
		}
	}

	archives, err := k.ListArchives()
	if err != nil {
		writeUIInternal(w, "overview: list archives", err)
		return
	}
	collections := []uiCollectionRow{}
	counts := archiveCounts(res.Entries)
	for _, name := range archives {
		if isReservedFolder(name) {
			continue
		}
		kind := uiArchiveKind(k, name)
		if !VisibleCollection(ctx, k, name, kind) {
			continue
		}
		row := uiCollectionRow{Name: name, Kind: kind, Archive: isArchiveCollection(k, name, counts[name])}
		if agg, ok := perCollection[name]; ok {
			row.Concepts, row.Expanded = agg.Concepts, agg.Expanded
		}
		if meta, err := k.ReadArchiveMeta(name); err == nil {
			if v, ok := meta.Get("title"); ok {
				row.Title, _ = v.(string)
			}
			row.Description = mapDescriptionLine(meta)
		}
		collections = append(collections, row)
	}

	findings, err := uiWholeFindings(ctx, srv)
	if err != nil {
		writeUIInternal(w, "overview: lint", err)
		return
	}
	byCheck := lint.CountsByCheck(findings)

	payload := uiOverviewBody{
		Collections: collections,
		Concepts:    uiConceptCounts{Total: len(res.Entries), ByType: byType, ByStatus: byStatus},
		Lint:        uiLintCounts{Total: len(findings), ByCheck: byCheck},
	}
	writeUIJSON(w, http.StatusOK, payload)
}

func uiGraph(w http.ResponseWriter, r *http.Request, k *kb.KB) {
	ctx := r.Context()
	query := r.URL.Query()

	limit := 0
	if raw := query.Get("limit"); raw != "" {
		if uiBadLimit(w, r) {
			return
		}
		limit, _ = strconv.Atoi(raw)
	}
	scope, ok := uiGraphScope(w, r)
	if !ok {
		return
	}

	snap, err := k.GraphSnapshot(kb.GraphSnapshotOptions{
		Scope:   scope,
		Limit:   limit,
		Include: func(id string) bool { return Visible(ctx, k, id) },
	})
	if err != nil {
		writeUIInternal(w, "graph: snapshot", err)
		return
	}
	writeUIJSON(w, http.StatusOK, snap)
}

// uiGraphScope reads the scope of a graph route: one top-level collection.
func uiGraphScope(w http.ResponseWriter, r *http.Request) (string, bool) {
	scope := r.URL.Query().Get("scope")
	if strings.ContainsAny(scope, "/\\") {
		writeUIError(w, http.StatusBadRequest, uiCodeInvalidRequest,
			"scope is a single top-level collection name, not a path", "scope")
		return "", false
	}
	return scope, true
}

// uiMaxUnfolds bounds the cluster ids one request may unfold: far more than
// fit the element budget, so only a malformed client reaches it.
const uiMaxUnfolds = 50

// uiMaxFilterValues and uiMaxFilterValueLen bound the type and status filters
// of the clusters route: a KB has a handful of each.
const (
	uiMaxFilterValues   = 50
	uiMaxFilterValueLen = 100
)

// uiGraphClusters serves the link graph projected onto its communities. The
// ranking and the community member lists come from the memo kept per graph
// generation and visible set (snapshotrank.go); unfold, focus and scope are
// derived per request.
//
// Trap: the predicate is the caller's, so the memo key is the set of ids that
// caller sees; two principals with different rules never share an entry, and
// no cluster, count or weight includes a concept the caller cannot see (D226,
// D244).
func uiGraphClusters(w http.ResponseWriter, r *http.Request, k *kb.KB) {
	ctx := r.Context()
	scope, ok := uiGraphScope(w, r)
	if !ok {
		return
	}
	var unfold []string
	for _, id := range strings.Split(r.URL.Query().Get("unfold"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			unfold = append(unfold, id)
		}
	}
	if len(unfold) > uiMaxUnfolds {
		writeUIError(w, http.StatusBadRequest, uiCodeInvalidRequest,
			"unfold lists at most "+strconv.Itoa(uiMaxUnfolds)+" cluster ids", "unfold")
		return
	}
	for _, param := range []string{"type", "status"} {
		vals := r.URL.Query()[param]
		over := len(vals) > uiMaxFilterValues
		for _, v := range vals {
			over = over || len(v) > uiMaxFilterValueLen
		}
		if over {
			writeUIError(w, http.StatusBadRequest, uiCodeInvalidRequest,
				param+" lists at most "+strconv.Itoa(uiMaxFilterValues)+" values of at most "+strconv.Itoa(uiMaxFilterValueLen)+" bytes", param)
			return
		}
	}
	g, err := k.GraphClusters(kb.GraphClusterOptions{
		Scope:    scope,
		Unfold:   unfold,
		Focus:    r.URL.Query().Get("focus"),
		Types:    r.URL.Query()["type"],
		Statuses: r.URL.Query()["status"],
		Include:  func(id string) bool { return Visible(ctx, k, id) },
	})
	if err != nil {
		writeUIInternal(w, "graph: clusters", err)
		return
	}
	writeUIJSON(w, http.StatusOK, g)
}

func uiConcept(w http.ResponseWriter, r *http.Request, k *kb.KB, srv *Server) {
	ctx := r.Context()
	id := r.URL.Query().Get("id")
	if id == "" {
		writeUIError(w, http.StatusBadRequest, uiCodeInvalidRequest, "id is required", "id")
		return
	}
	if !Visible(ctx, k, id) {
		writeUINotFound(w)
		return
	}
	data, err := k.ReadConcept(okf.ConceptID(id))
	if err != nil {
		// A concept that cannot be read is indistinguishable from one that
		// does not exist, on purpose.
		writeUINotFound(w)
		return
	}
	if isLogConcept(k, id) {
		data = redactLogData(ctx, data)
	}

	frontmatter := map[string]interface{}{}
	var title string
	if fm, parseErr := okf.ParseFrontmatter(data.FrontmatterRaw); parseErr == nil {
		for _, key := range fm.Keys() {
			if v, ok := fm.Get(key); ok {
				frontmatter[key] = v
			}
		}
		title = frontmatterString(fm, "title")
	}

	// One graph read for both directions (D241).
	graph, err := k.Links()
	if err != nil {
		writeUIInternal(w, "concept: graph", err)
		return
	}
	outbound, brokenOutbound := uiVisibleNeighbors(ctx, k, graph, graph.Out[okf.ConceptID(id)], id)
	inbound, _ := uiVisibleNeighbors(ctx, k, graph, graph.In[okf.ConceptID(id)], id)

	// The supersede chain as relations (D818), not only as raw frontmatter.
	// superseded_by is a frontmatter relation, not a link (D243): supersede
	// writes no body link, so the predecessors are found on the facets of the
	// caller's view, and its own successor is only named when the caller
	// may see it.
	supersedes := []string{}
	if lg, err := visibleGraph(ctx, k); err == nil {
		for i, f := range lg.Facets {
			if f.SupersededBy == id {
				supersedes = append(supersedes, string(lg.IDs[i]))
			}
		}
	}
	supersededBy := ""
	if next := k.ConceptFacets(okf.ConceptID(id)).SupersededBy; next != "" && Visible(ctx, k, next) {
		supersededBy = next
	}

	outline := []uiOutlineRow{}
	for _, h := range okf.ListHeadings(data.Body) {
		outline = append(outline, uiOutlineRow{Level: h.Level, Title: h.Title, Bytes: h.Bytes})
	}
	writeUIJSON(w, http.StatusOK, uiConceptBody{
		ID: id, Title: title, Collection: conceptCollection(id), Frontmatter: frontmatter,
		Body: data.Body, BodyBytes: len(data.Body), Outline: outline, ContentHash: data.ContentHash,
		Outbound: outbound, Inbound: inbound, Broken: brokenOutbound, UsedBy: artifactsReading(ctx, srv, id),
		Supersedes: supersedes, SupersededBy: supersededBy,
		Cross: append([]crossEdge{}, crossEdgesOf(ctx, k, okf.ConceptID(id), true, true)...),
	})
}

// uiConceptBody is the body of GET /kbs/{kb}/concept. The fields are in
// alphabetical order of their JSON keys: the body used to be a map, which
// marshals sorted, and the wire bytes must not change.
type uiConceptBody struct {
	Body        string   `json:"body"`
	BodyBytes   int      `json:"body_bytes"`
	Broken      []string `json:"broken"`
	Collection  string   `json:"collection"`
	ContentHash string   `json:"content_hash"`
	// Cross lists the page's links to and from other KBs per caller, never
	// null. The route is not cached: the answer depends on the caller's
	// rights on those KBs and on their pages, not on this KB's generation.
	Cross        []crossEdge            `json:"cross"`
	Frontmatter  map[string]interface{} `json:"frontmatter"`
	ID           string                 `json:"id"`
	Inbound      []string               `json:"inbound"`
	Outbound     []string               `json:"outbound"`
	Outline      []uiOutlineRow         `json:"outline"`
	SupersededBy string                 `json:"superseded_by"`
	Supersedes   []string               `json:"supersedes"`
	Title        string                 `json:"title"`
	// UsedBy is null for a principal that cannot see the whole KB.
	UsedBy []uiArtifactRef `json:"used_by" openapi:"nullable"`
}

// uiOutlineRow is one heading of a concept's outline.
type uiOutlineRow struct {
	Bytes int    `json:"bytes"`
	Level int    `json:"level"`
	Title string `json:"title"`
}

// uiVisibleNeighbors returns, from one direction of id's links, the
// neighbours the caller may see, sorted, plus the targets that are not
// concepts at all. The concept itself is never its own neighbour.
//
// Two filters, for two different reasons. The link graph is not
// permission-aware — it answers about the files — so a concept the caller may
// not see is dropped here. And it records a link's target whether or not that
// target exists, so a missing one is kept apart instead of being offered as a
// neighbour the UI would render as a dead chip. An existing-but-invisible
// target is as absent as a missing one, so it is listed as broken with them.
func uiVisibleNeighbors(ctx requestContext, k *kb.KB, graph kb.Links, links map[okf.ConceptID]struct{}, id string) (neighbours, broken []string) {
	neighbours, broken = []string{}, []string{}
	for target := range links {
		neighbor := string(target)
		if neighbor == id {
			continue
		}
		if _, exists := graph.Exists[target]; !exists || !Visible(ctx, k, neighbor) {
			broken = append(broken, neighbor)
		} else {
			neighbours = append(neighbours, neighbor)
		}
	}
	sort.Strings(neighbours)
	sort.Strings(broken)
	return neighbours, broken
}

func uiLint(w http.ResponseWriter, r *http.Request, srv *Server) {
	if uiBadLimit(w, r) {
		return
	}
	k := srv.kbRef
	ctx := r.Context()
	scope := strings.TrimSuffix(strings.ReplaceAll(r.URL.Query().Get("scope"), "\\", "/"), "/")

	var findings []lint.Finding
	var err error
	if scope == "" {
		findings, err = uiWholeFindings(ctx, srv)
	} else {
		findings, err = uiVisibleFindings(ctx, k, scope)
	}
	if err != nil {
		writeUIInternal(w, "lint: run", err)
		return
	}
	// One page's findings (the inspector asks for these, not for the whole KB):
	// the counts below then describe that page's findings.
	if concept := r.URL.Query().Get("concept"); concept != "" {
		findings = slices.DeleteFunc(slices.Clone(findings), func(f lint.Finding) bool { return findingConcept(f) != concept })
	}
	// Every finding is a problem (D947): the response lists them in the
	// registry's category order, with the totals by check, a page at a time.
	byCheck := lint.CountsByCheck(findings)
	ordered := lint.Order(findings)
	start, ok := uiLintCursor(w, r, len(ordered))
	if !ok {
		return
	}
	end := len(ordered)
	if page := uiLimit(r, uiLintDefaultLimit, uiLintMaxLimit); end-start > page {
		end = start + page
	}
	kept := ordered[start:end]
	type findingRow struct {
		Path    string `json:"path"`
		Concept string `json:"concept,omitempty"`
		Check   string `json:"check"`
		Message string `json:"message"`
		Handler string `json:"handler"`
	}
	auto := uiAutoChecks()
	rows := make([]findingRow, 0, len(kept))
	for _, f := range kept {
		rows = append(rows, findingRow{
			Path:    f.Path,
			Concept: findingConcept(f),
			Check:   f.Check,
			Message: f.Message,
			Handler: findingHandler(k, f, auto),
		})
	}
	body := map[string]interface{}{
		"findings": rows,
		"count":    len(ordered),
		"by_check": byCheck,
	}
	if end < len(ordered) {
		body["next_cursor"] = strconv.Itoa(end)
	}
	writeUIJSON(w, http.StatusOK, body)
}

// A lint page: the default keeps a response small on a KB with tens of
// thousands of findings, the maximum bounds what a caller can ask for.
const (
	uiLintDefaultLimit = 1000
	uiLintMaxLimit     = 5000
)

// uiLintCursor reads the cursor of a lint page: the position of its first
// finding in the ordered list, handed out as next_cursor. A page of a list that
// changes between two calls may repeat or skip a finding; the Atlas reloads the
// whole list when the revision moves. It answers whether the request goes on.
func uiLintCursor(w http.ResponseWriter, r *http.Request, total int) (int, bool) {
	raw := r.URL.Query().Get("cursor")
	if raw == "" {
		return 0, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		writeUIError(w, http.StatusBadRequest, uiCodeInvalidRequest, "cursor is not one this list handed out", "cursor")
		return 0, false
	}
	// A list that shrank since the cursor was handed out ends the walk.
	return min(n, total), true
}

// Who acts on a finding (D365): "auto" when the background repair will fix it
// by itself (it carries a fix of a check the heartbeat runs unattended), else
// "doctor", the agent session that decides it or records it as a question for
// a person.
const (
	findingHandlerAuto   = "auto"
	findingHandlerDoctor = "doctor"
)

// uiAutoChecks is the set of checks the background repair runs:
// every check whose fix is safe to run unattended (D907).
func uiAutoChecks() map[string]bool {
	out := map[string]bool{}
	for _, c := range lint.AutoRepairChecks() {
		out[c] = true
	}
	return out
}

// uiChecks lists every lint check the server runs (D365), by category, with
// whether it can be fixed mechanically and whether this KB's background repair
// fixes it by itself. It says what the KB is checked for; the counts come from
// /lint, so a caller sees the coverage of exactly the findings it may see.
// Every check is active (D371) unless it has nothing to compare against on this
// KB or every map able to run it opted out; the row then says why.
func uiChecks(w http.ResponseWriter, k *kb.KB) {
	type checkRow struct {
		Name     string `json:"name"`
		Category string `json:"category"`
		Fixable  bool   `json:"fixable"`
		Auto     bool   `json:"auto"`
		// Active is false when the check cannot run on this KB (D371): Reason
		// says why, so a zero count is not read as "clean".
		Active bool   `json:"active"`
		Reason string `json:"reason,omitempty"`
	}
	auto := uiAutoChecks()
	inactive := lint.Inactive(k)
	rows := []checkRow{}
	for _, s := range lint.Checks() {
		if s.Category == "" {
			continue // a kb_review kind, not a lint check
		}
		rows = append(rows, checkRow{
			Name: s.Name, Category: s.Category,
			Fixable: len(s.FixKinds) > 0, Auto: auto[s.Name],
			Active: inactive[s.Name] == "", Reason: inactive[s.Name],
		})
	}
	writeUIJSON(w, http.StatusOK, map[string]any{"categories": lint.Categories, "checks": rows})
}

func findingHandler(k *kb.KB, f lint.Finding, auto map[string]bool) string {
	if f.Fix != nil && auto[f.Check] && !roleHeldFix(k, f) {
		return findingHandlerAuto
	}
	return findingHandlerDoctor
}

// uiVisibleFindings runs lint (or uses precomputed findings when provided) and
// drops every finding the caller may not see. A finding that does not name a
// concept — a directory-level check — is only for a caller that can see the
// whole KB: its message can describe files the caller has no access to.
// uiWholeFindings is uiVisibleFindings over the whole KB, from kb_status'
// lint cache (D294) when the server has one: the overview asks for it on
// every page load, KB switch and live refresh, and an uncached whole-KB lint
// is most of what those cost. The visibility filter stays outside the cache.
func uiWholeFindings(ctx requestContext, srv *Server) ([]lint.Finding, error) {
	if srv.conformance != nil {
		if all, err := srv.conformance.lintFindings(srv.kbRef); err == nil {
			if all == nil {
				// A clean KB: nil would mean "no precomputed findings" below.
				all = []lint.Finding{}
			}
			return uiVisibleFindingsFrom(ctx, srv.kbRef, "", appendRelationFindings(ctx, srv.kbRef, all))
		}
	}
	all, err := lint.Run(srv.kbRef, "", false)
	if err != nil {
		return nil, err
	}
	if all == nil {
		all = []lint.Finding{} // nil would mean "no precomputed findings"
	}
	return uiVisibleFindingsFrom(ctx, srv.kbRef, "", appendRelationFindings(ctx, srv.kbRef, all))
}

func uiVisibleFindings(ctx requestContext, k *kb.KB, scope string) ([]lint.Finding, error) {
	return uiVisibleFindingsFrom(ctx, k, scope, nil)
}

// uiVisibleFindingsFrom is uiVisibleFindings with an optional pre-computed
// findings slice: when non-nil it skips lint.Run entirely (D294 cache path).
func uiVisibleFindingsFrom(ctx requestContext, k *kb.KB, scope string, precomputed []lint.Finding) ([]lint.Finding, error) {
	var findings []lint.Finding
	var err error
	if precomputed != nil {
		findings = precomputed
	} else {
		findings, err = lint.Run(k, scope, false)
		if err != nil {
			return nil, err
		}
	}
	whole := WholeVisible(ctx, k, false)
	out := make([]lint.Finding, 0, len(findings))
	for _, f := range findings {
		// Structural checks read the whole graph (D243): on a visible concept
		// they still count and name hidden ones.
		if !whole && lint.WholeGraphChecks[f.Check] {
			continue
		}
		if !crossFindingVisible(ctx, k, f) {
			continue
		}
		concept := findingConcept(f)
		if concept == "" {
			if whole {
				out = append(out, f)
			}
			continue
		}
		if Visible(ctx, k, concept) {
			out = append(out, f)
		}
	}
	if !whole {
		out = readerAbsentFindings(ctx, k, scope, out)
	}
	return out, nil
}

// readerMaskedChecks are the checks whose verdict on a visible page depends on
// pages the caller cannot read (a hidden page is a linker, a target, a citer or
// a successor). For a reader of part of the KB they are judged again on the
// readable KB, where a hidden page is as absent as a missing one.
var readerMaskedChecks = map[string]bool{
	"broken_link": true, "orphan": true, "reciprocal_link_item": true,
	"index_link_form": true, "broken_relation": true, "source_uncited": true,
}

// readerAbsentFindings replaces, in findings, the readerMaskedChecks of the
// readable pages (under scope, when set) by the ones lint.ScopedCheckVisible and
// lint.SourceUncitedVisible give on the KB the caller can read.
func readerAbsentFindings(ctx requestContext, k *kb.KB, scope string, findings []lint.Finding) []lint.Finding {
	all, err := k.ConceptIDs()
	if err != nil {
		return findings
	}
	var ids []okf.ConceptID
	for _, id := range all {
		s := string(id)
		if scope != "" && s != scope && !strings.HasPrefix(s, scope+"/") {
			continue
		}
		if Visible(ctx, k, s) {
			ids = append(ids, id)
		}
	}
	mask := func(id okf.ConceptID) bool { return Visible(ctx, k, string(id)) }
	out := slices.DeleteFunc(append([]lint.Finding(nil), findings...), func(f lint.Finding) bool { return readerMaskedChecks[f.Check] })
	for _, f := range lint.ScopedCheckVisible(k, ids, mask) {
		if readerMaskedChecks[f.Check] {
			out = append(out, f)
		}
	}
	return append(out, lint.SourceUncitedVisible(k, ids, mask)...)
}

// findingConcept is uiFindingConcept for a finding: an artifact finding
// (skills/x/SKILL.md, agents/x.md, instructions.md) names a file, never a
// concept, even when its path ends in .md (D316). Being concept-less, it is
// shown only to a caller that can see the whole KB, like the artifacts.
func findingConcept(f lint.Finding) string {
	if f.Artifact {
		return ""
	}
	return uiFindingConcept(f.Path)
}

// uiFindingConcept maps a finding's path back to the concept id it belongs to,
// honouring the expanded form ("map/concept/index.md" → "map/concept").
// Returns "" when the path is not a concept file -- including a map's own
// index.md, log.md or descriptor: "infra/index.md" is the map's curated index,
// not a concept "infra", and naming one sent the Health panel to a concept that
// does not exist instead of saying there is no node to reveal (D228).
func uiFindingConcept(path string) string {
	p := strings.ReplaceAll(path, "\\", "/")
	if !strings.HasSuffix(p, ".md") {
		return ""
	}
	switch gopath.Base(p) {
	case "log.md", "_map.md", "_archive.md":
		return ""
	}
	if p == "index.md" {
		return ""
	}
	if id, ok := strings.CutSuffix(p, "/index.md"); ok {
		// An expanded concept is <map>/<concept>/index.md; one segment before
		// index.md is a map, whose index is not a concept.
		if !strings.Contains(id, "/") {
			return ""
		}
		return id
	}
	return strings.TrimSuffix(p, ".md")
}
