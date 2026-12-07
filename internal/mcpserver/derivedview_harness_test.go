package mcpserver

// The derived-view confidentiality test (D118, D249).
//
// For a reader who cannot read a page, no derived view carries a trace of it:
// no id, title, count, rank, degree, cursor or revision that depends on it.
// This file holds the two-world harness and the completeness guard; the rows
// that apply them are in derivedview_http_content_test.go.
//
// The two worlds. A world is a KB served to one reader (HTTP rows go through
// the token middleware, tool rows call the registry with the reader's policy). World A
// holds the pages that reader cannot read, world B is the same KB without
// them: same bytes in every other file and same visible commits. A hidden page
// is, for the reader, an absent one, so a visible page may link it: in B the link
// is a broken link, and in A the view must report it the same way (the page
// visible/probe). The hidden pages link
// to visible ones, which is what makes inbound lists, degree and rank observable. A row sends the same request to both and the answers must
// match; the expectation is never written by hand. A row runs for two
// readers: one narrowed by map (auth.Permission.Maps) and one narrowed by type
// (Types). The pages hidden from one are visible to the other, so the worlds
// are built per reader.
//
// The contract for search order. On the in-memory index the answers are
// byte-identical (status and body, after normaliseGolden). On the SQLite/FTS5
// backend the contract is weaker: a partial reader's search answer carries
// the same set of hits, each hit with the same fields, and the same value of
// every other field as on the KB without the hidden page; the ORDER of the
// hits is a property of the backend's ranking and is not part of the contract.
// A row of kind cmpHitSet is therefore compared byte for byte on the
// in-memory index and as a set on FTS5. It relies on the answer carrying no
// score to a partial reader (a score would depend on the hidden pages).
//
// What this test does not cover (it checks what D118 enforces on reads: a map
// the reader's Permission.Maps does not list, a type its Types does not
// list): archived pages, read-only artifacts, NoSecrets, journals. No row
// claims them.
//
// A row that fails is a defect of the view, possibly a security one: it is
// never exempted and never committed red. A new route or read-only tool is a
// row, an exemption with a reason, or an entry of classifiedLater, which holds
// only what waits for a change outside this test, each with its reason.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// confidentialityReader is one partial reader and the page it cannot read.
type confidentialityReader struct {
	name   string
	perm   auth.Permission
	hidden string // id of the page hidden from this reader
	// hiddenSvc is the id a service_get row asks for: the hidden Service page
	// of the map-narrowed reader's hidden map; for the type-narrowed reader
	// the one hidden page again (a Service is visible to it).
	hiddenSvc string
}

var confidentialityReaders = []confidentialityReader{
	{name: "map-narrowed", hidden: "hidden/secret", hiddenSvc: "hidden/svc",
		perm: auth.Permission{KB: "docs", Maps: []string{"visible"}}},
	{name: "type-narrowed", hidden: "visible/classified", hiddenSvc: "visible/classified",
		perm: auth.Permission{KB: "docs", Types: []string{"Runbook", "Note", "Source", "Service"}}},
}

// confidentialityWorld is one served KB.
type confidentialityWorld struct {
	h            http.Handler
	srv          *Server // the KB's tool registry, for a tool row
	perm         auth.Permission
	k            *kb.KB
	hiddenCommit int // commits that exist only because of the hidden pages
}

const worldToken = "reader"

// worldEpoch is the date of the first fixture commit, fixed once per process
// (recent enough for since=30d) and shared by every world.
var worldEpoch = time.Now().Add(-72 * time.Hour).Truncate(time.Hour)

// worldGroup is a step of the fixture: the pages and commit of one group exist
// in every world, except the group hidden from the reader, which the world
// without hidden pages skips.
type worldGroup struct {
	hiddenFrom string // reader name, "all" for every reader, or "" for a group everyone sees
	message    string
	files      map[string]string
	maps       []string
	rootFiles  map[string]string // files outside data/, such as dashboards/
}

func worldGroups() []worldGroup {
	page := func(typ, title, extra, body string) string {
		return "---\ntype: " + typ + "\ntitle: " + title + "\n" + extra + "---\n" + body
	}
	// Open work, a source, a Service and a dashboard are what the work,
	// source, service and dashboard views list; the hidden pages carry their
	// own, and cite the visible source (a count the view must not raise).
	const open = "status: open\n"
	const cites = "provenance: [visible/src, visible/src2]\n"
	return []worldGroup{
		{message: "visible pages", maps: []string{"visible"}, files: map[string]string{
			"visible/alpha.md": page("Runbook", "Alpha", open, "Zeppelin hangar. Links [beta](beta.md) and [gone](nope.md).\n\n- [ ] ship alpha\n"),
			"visible/beta.md":  page("Note", "Beta", "", "Second zeppelin page. Back to [alpha](alpha.md).\n"),
			"visible/gamma.md": page("Note", "Gamma", "", "Third zeppelin page, unlinked.\n"),
			"visible/src.md":   page("Source", "Visible source", "ingest_status: pending\nsource_kind: document\n", "A source about the zeppelin.\n"),
			"visible/svc.md":   page("Service", "Visible service", "", "A zeppelin service.\n"),
			// Pages whose findings a hidden page would change: one only a hidden page
			// links, a Source only a hidden page cites, a links section whose item a
			// hidden page answers, and a supersession naming a hidden page.
			"visible/lonely.md":  page("Note", "Lonely", "", "Linked by nobody a reader can read.\n"),
			"visible/src2.md":    page("Source", "Second source", "ingest_status: ingested\nsource_kind: document\n", "A source cited from a hidden page.\n"),
			"visible/recip.md":   page("Note", "Recip", "", "Zeppelin notes.\n\n## Links\n\n- [secret](../hidden/secret.md) the hidden plans\n- [classified](classified.md) the dossier\n"),
			"visible/supers.md":  page("Note", "Supers", "status: superseded\nsuperseded_by: hidden/secret\n", "Replaced.\n"),
			"visible/supers2.md": page("Note", "Supers two", "status: superseded\nsuperseded_by: visible/classified\n", "Replaced too.\n"),
		}, rootFiles: map[string]string{
			"dashboards/main.yaml": "title: Board\nwidgets:\n  - id: open\n    type: list\n    title: Open\n",
		}},
		{hiddenFrom: "map-narrowed", message: "hidden map", maps: []string{"hidden"}, files: map[string]string{
			"hidden/secret.md": page("Runbook", "Secret", open+cites, "Zeppelin plans.\n\n- [ ] ship the zeppelin\n\nLinks [alpha](../visible/alpha.md), [beta](../visible/beta.md), [lonely](../visible/lonely.md), [recip](../visible/recip.md) and [missing](missing.md).\n"),
			"hidden/src.md":    page("Source", "Hidden source", "ingest_status: pending\nsource_kind: document\n", "A hidden zeppelin source.\n"),
			"hidden/svc.md":    page("Service", "Hidden service", "", "A hidden zeppelin service.\n"),
		}},
		{hiddenFrom: "type-narrowed", message: "hidden type", files: map[string]string{
			"visible/classified.md": page("Classified", "Classified", open+cites, "Zeppelin dossier.\n\n- [ ] ship the dossier\n\nLinks [alpha](alpha.md), [lonely](lonely.md) and [recip](recip.md).\n"),
		}},
		{message: "edit alpha", files: map[string]string{
			"visible/alpha.md": page("Runbook", "Alpha", open, "Zeppelin hangar, revised. Links [beta](beta.md) and [gone](nope.md).\n\n- [ ] ship alpha\n"),
		}},
		{hiddenFrom: "map-narrowed", message: "edit hidden", files: map[string]string{
			"hidden/secret.md": page("Runbook", "Secret", open+cites, "Zeppelin plans, revised.\n\n- [ ] ship the zeppelin\n\nLinks [alpha](../visible/alpha.md), [beta](../visible/beta.md), [lonely](../visible/lonely.md), [recip](../visible/recip.md) and [missing](missing.md).\n"),
		}},
		{hiddenFrom: "type-narrowed", message: "edit hidden type", files: map[string]string{
			"visible/classified.md": page("Classified", "Classified", open+cites, "Zeppelin dossier, revised.\n\n- [ ] ship the dossier\n\nLinks [alpha](alpha.md), [lonely](lonely.md) and [recip](recip.md).\n"),
		}},
		// A visible page that links a page each reader cannot read ("secret" for
		// the reader of one map, "classified" for the reader of one type) and one
		// that is not there: for the reader they are all absent, and the same.
		{message: "probe", files: map[string]string{
			"visible/probe.md": page("Note", "Probe", "", "Links [secret](../hidden/secret.md), [classified](classified.md) and [gone](nope.md).\n"),
		}},
		// The last commit exists only for a page neither reader can read, so a
		// window opened after the one before it holds no commit they can observe.
		{hiddenFrom: "all", message: "tail", maps: nil, files: map[string]string{
			"hidden/tail.md": page("Classified", "Tail", "", "Zeppelin tail.\n"),
		}},
	}
}

// tailSince opens a window that holds only the last group of the fixture.
func tailSince() string {
	return worldEpoch.Add(time.Duration(len(worldGroups())-2)*time.Hour + 30*time.Minute).UTC().Format(time.RFC3339)
}

func worldCommitCount(t testing.TB, root string) int {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "rev-list", "--count", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// buildConfidentialityWorld serves the fixture to reader. withHidden false
// skips exactly the groups hidden from that reader. sql mounts the FTS5 index.
func buildConfidentialityWorld(t *testing.T, reader confidentialityReader, withHidden, sql bool) confidentialityWorld {
	t.Helper()
	k := setupTestKB(t)
	k.AuthName = "docs"
	hiddenCommit := 0
	for i, g := range worldGroups() {
		hidden := g.hiddenFrom == reader.name || g.hiddenFrom == "all"
		if hidden && !withHidden {
			continue
		}
		for _, m := range g.maps {
			if err := k.CreateMap(m, strings.ToUpper(m[:1])+m[1:], "map", nil); err != nil {
				t.Fatal(err)
			}
		}
		for rel, content := range g.rootFiles {
			full := filepath.Join(k.Root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for rel, content := range g.files {
			full := filepath.Join(k.DataRoot(), filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// One fixed date per group, the same in both worlds: the changes view
		// orders pages by the second of their last commit (LastAt, then id), so
		// wall-clock dates would make the order depend on the runner's speed.
		date := worldEpoch.Add(time.Duration(i) * time.Hour).Format(time.RFC3339)
		if err := gitx.Commit(k.Root, g.message, "Tester", "tester@example.test",
			"GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date); err != nil {
			t.Fatal(err)
		}
		if hidden {
			hiddenCommit++
		}
	}
	// The bundle registers skill_list, sync_check and sync_pull.
	deps := Deps{BundleFS: fstest.MapFS{}}
	if sql {
		ix, err := sqlindex.Open(filepath.Join(t.TempDir(), "search.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ix.Close() })
		if _, err := EnsureSQLIndexFresh(k, ix); err != nil {
			t.Fatal(err)
		}
		deps.SQLIndex = ix
	}
	multi := NewMultiKBServer("test")
	var srv *Server
	multi.MountKB("docs", func(s *Server) { srv = s; RegisterKBTools(s, k, deps) })
	multi.EnableWeb(nil)
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{{Token: worldToken, Policy: auth.Policy{Permissions: []auth.Permission{reader.perm}}}})
	return confidentialityWorld{h: ts.Middleware(multi.Handler()), srv: srv, perm: reader.perm, k: k, hiddenCommit: hiddenCommit}
}

// viewAnswer is status plus body of one request, normalised.
func (w confidentialityWorld) answer(t *testing.T, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+worldToken)
	rr := httptest.NewRecorder()
	w.h.ServeHTTP(rr, req)
	return rr.Code, normaliseGolden(rr.Body.String(), w.k.Root)
}

type compareKind int

const (
	cmpBytes  compareKind = iota // status and body identical
	cmpHitSet                    // bytes on the in-memory index; hit set + rest on FTS5 (header contract)
)

// compareViews applies the contract and returns "" or the failure text.
func compareViews(kind compareKind, sql bool, codeA int, bodyA string, codeB int, bodyB string) string {
	fail := func(why string) string {
		return why + "\n--- with hidden pages:\n" + bodyA + "\n--- without:\n" + bodyB
	}
	if codeA != codeB {
		return fail("status differs: " + http.StatusText(codeA) + " vs " + http.StatusText(codeB))
	}
	if kind == cmpBytes || !sql {
		if bodyA != bodyB {
			return fail("bodies differ")
		}
		return ""
	}
	restA, hitsA, okA := splitHits(bodyA)
	restB, hitsB, okB := splitHits(bodyB)
	if !okA || !okB {
		return fail("body is not a search answer")
	}
	if restA != restB {
		return fail("answers differ outside the hit lists")
	}
	if len(hitsA) != len(hitsB) {
		return fail("hit sets differ in size")
	}
	for id, a := range hitsA {
		if b, ok := hitsB[id]; !ok || a != b {
			return fail("hit set differs at " + id)
		}
	}
	return ""
}

// splitHits removes the hit lists ("results", "related") from a search body
// and returns the rest as canonical JSON plus each hit by id.
func splitHits(body string) (string, map[string]string, bool) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return "", nil, false
	}
	hits := map[string]string{}
	for _, key := range []string{"results", "related", "seeds", "candidates"} {
		list, _ := doc[key].([]any)
		for _, h := range list {
			obj, _ := h.(map[string]any)
			raw, _ := json.Marshal(obj)
			hits[key+":"+toString(obj["id"])] = string(raw)
		}
		delete(doc, key)
	}
	rest, _ := json.Marshal(doc)
	return string(rest), hits, true
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}

// callTool runs a read tool as the world's reader and returns the first text
// content (the JSON the agent gets), normalised; the status is 200, or 422 for
// an error result.
func (w confidentialityWorld) callTool(t *testing.T, name, args string) (int, string) {
	t.Helper()
	ctx := restrictedContext(auth.Policy{Permissions: []auth.Permission{w.perm}})
	res := w.srv.callTool(ctx, name, json.RawMessage(args))
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].Text
	}
	code := http.StatusOK
	if res.IsError {
		code = http.StatusUnprocessableEntity
	}
	return code, normaliseGolden(text, w.k.Root)
}

// revOf is the newest commit that touched the page, or forty zeros in a world
// that does not hold it: a request for it must answer alike in both.
func (w confidentialityWorld) revOf(t *testing.T, id string) string {
	t.Helper()
	rel, err := filepath.Rel(w.k.Root, filepath.Join(w.k.DataRoot(), filepath.FromSlash(id)+".md"))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("git", "-C", w.k.Root, "log", "-1", "--format=%H", "--", filepath.ToSlash(rel)).Output()
	if rev := strings.TrimSpace(string(out)); rev != "" {
		return rev
	}
	return strings.Repeat("0", 40)
}

// derivedViewRow is one view with the request that reaches the hidden page.
type derivedViewRow struct {
	name    string // the route pattern or the tool name
	request string // "{kb}" is docs, "{hidden}" the id the reader cannot read
	compare compareKind
	// refused: the route is for a reader of the whole KB (or an admin), so a
	// partial reader must get a refusal (not 200), the same in both worlds.
	refused bool
	// reads: a text the answer of the world WITHOUT the hidden pages must
	// carry (its visible counterpart), so a row that compares two empty answers
	// fails (TestDerivedViews_NoRowIsVacuous).
	reads string
}

func (r derivedViewRow) path(reader confidentialityReader) string {
	p := strings.ReplaceAll(strings.ReplaceAll(r.request, "{tail}", tailSince()), "{hidden}", reader.hidden)
	return UIAPIPrefix + strings.ReplaceAll(p, "{kb}", "docs")
}

// classifiedLater lists a route or tool whose row a later change of the chain
// adds, with the slug of that change. The last change deletes it. A name that
// is also a row, an exemption or no route and no tool fails the guard.
var classifiedLater = map[string]laterEntry{}

// laterEntry says what a classifiedLater name waits for: the slug of a change
// outside the test's chain, and why the row cannot exist yet.
type laterEntry struct{ slug, reason string }

// coverageProblems checks names (routes or tools) against the rows, the
// exemptions and classifiedLater.
func coverageProblems(names []string, rows []string, exempt, later map[string]string) []string {
	var out []string
	isName := map[string]bool{}
	for _, n := range names {
		isName[n] = true
	}
	isRow := map[string]bool{}
	for _, r := range rows {
		isRow[r] = true
		if !isName[r] {
			out = append(out, "row "+r+" names no route or tool")
		}
	}
	for n, reason := range exempt {
		switch {
		case !isName[n]:
			out = append(out, "exemption "+n+" names no route or tool")
		case strings.TrimSpace(reason) == "":
			out = append(out, "exemption "+n+" has no reason")
		case isRow[n]:
			out = append(out, n+" is both a row and an exemption")
		}
	}
	for n, slug := range later {
		switch {
		case !isName[n]:
			out = append(out, "classifiedLater "+n+" names no route or tool")
		case strings.TrimSpace(slug) == "":
			out = append(out, "classifiedLater "+n+" has no slug")
		case isRow[n]:
			out = append(out, n+" is both a row and in classifiedLater")
		case exempt[n] != "":
			out = append(out, n+" is both exempted and in classifiedLater")
		}
	}
	for _, n := range names {
		if !isRow[n] && exempt[n] == "" && later[n] == "" {
			out = append(out, n+" is neither a row, an exemption nor classified for a later change")
		}
	}
	sort.Strings(out)
	return out
}

func rowNames(rows []derivedViewRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.name)
	}
	return out
}

func routePatterns() []string {
	var out []string
	for _, rt := range apiRoutes {
		out = append(out, rt.Pattern)
	}
	return out
}

func readToolNames(t *testing.T) []string {
	t.Helper()
	var out []string
	for name, tool := range fullRegistry(t) {
		if tool.ReadOnly {
			out = append(out, name)
		}
	}
	for name := range client.ReadOnlyToolNames {
		found := false
		for _, n := range out {
			found = found || n == name
		}
		if !found {
			t.Errorf("client.ReadOnlyToolNames lists %q but the registry has no read-only tool of that name", name)
		}
	}
	sort.Strings(out)
	return out
}

func TestDerivedViews_EveryRouteIsCovered(t *testing.T) {
	t.Parallel()
	exempt := map[string]string{}
	for k, v := range derivedRouteExempt {
		exempt[k] = v
	}
	for k, v := range derivedRestExempt {
		exempt[k] = v
	}
	rows := append(rowNames(derivedRouteRows), rowNames(derivedRestRows)...)
	for _, p := range coverageProblems(routePatterns(), rows, exempt, laterOf(routePatterns())) {
		t.Error(p)
	}
}

func TestDerivedViews_EveryReadToolIsCovered(t *testing.T) {
	t.Parallel()
	names := readToolNames(t)
	for _, p := range coverageProblems(names, append(rowNames(derivedToolRows), rowNames(derivedToolRestRows)...), derivedToolExempt, laterOf(names)) {
		t.Error(p)
	}
}

// laterOf is classifiedLater restricted to names of one surface, so a tool
// name is not read as a missing route. A name that is on neither surface is
// reported by TestDerivedViews_ClassifiedLaterNamesExist.
func laterOf(names []string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		if e, ok := classifiedLater[n]; ok {
			out[n] = e.slug
		}
	}
	return out
}

func TestDerivedViews_ClassifiedLaterNamesExist(t *testing.T) {
	t.Parallel()
	all := map[string]bool{}
	for _, n := range routePatterns() {
		all[n] = true
	}
	for _, n := range readToolNames(t) {
		all[n] = true
	}
	for n, e := range classifiedLater {
		slug := e.slug
		if strings.TrimSpace(e.reason) == "" {
			t.Errorf("classifiedLater %q has no reason", n)
		}
		if strings.TrimSpace(slug) == "" {
			t.Errorf("classifiedLater %q has no slug", n)
		}
		// "tool:param" names a parameter of a tool that a later change covers.
		if tool, _, ok := strings.Cut(n, ":"); ok && all[tool] {
			continue
		}
		if !all[n] {
			t.Errorf("classifiedLater %q names no route or read-only tool", n)
		}
	}
}

// AC-derived-view-confidentiality-2: the guard fails on an unclassified name,
// an exemption for a missing name, without a reason, or for a covered name.
func TestDerivedViews_GuardFailsOnEveryMisuse(t *testing.T) {
	t.Parallel()
	names := []string{"/a", "/b", "/c"}
	if p := coverageProblems(names, []string{"/a"}, map[string]string{"/b": "public by design"}, map[string]string{"/c": "next-change"}); len(p) != 0 {
		t.Fatalf("a complete classification reported %v", p)
	}
	cases := map[string]struct {
		rows          []string
		exempt, later map[string]string
	}{
		"unclassified name":      {[]string{"/a", "/b"}, nil, nil},
		"exemption of no name":   {[]string{"/a", "/b", "/c"}, map[string]string{"/zzz": "no KB content"}, nil},
		"exemption with no text": {[]string{"/a", "/b"}, map[string]string{"/c": " "}, nil},
		"exemption of a row":     {[]string{"/a", "/b", "/c"}, map[string]string{"/a": "stream"}, nil},
		"row of no name":         {[]string{"/a", "/b", "/c", "/zzz"}, nil, nil},
		"later and a row":        {[]string{"/a", "/b", "/c"}, nil, map[string]string{"/a": "x"}},
		"later of no name":       {[]string{"/a", "/b", "/c"}, nil, map[string]string{"/zzz": "x"}},
		"later and an exemption": {[]string{"/a", "/b"}, map[string]string{"/c": "stream"}, map[string]string{"/c": "x"}},
	}
	for name, c := range cases {
		if p := coverageProblems(names, c.rows, c.exempt, c.later); len(p) == 0 {
			t.Errorf("%s: the guard did not fail", name)
		}
	}
}

// AC-derived-view-confidentiality-1: the two worlds differ by the hidden
// pages only, and the comparer fails on a body that carries a trace of one.
func TestDerivedViewHarness_DetectsATrace(t *testing.T) {
	t.Parallel()
	for _, reader := range confidentialityReaders {
		reader := reader
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			a := buildConfidentialityWorld(t, reader, true, false)
			b := buildConfidentialityWorld(t, reader, false, false)
			hiddenRel := reader.hidden + ".md"
			files := func(w confidentialityWorld) map[string]string {
				out := map[string]string{}
				_ = filepath.Walk(w.k.DataRoot(), func(p string, info os.FileInfo, err error) error {
					if err != nil || info.IsDir() || strings.Contains(p, string(filepath.Separator)+".") {
						return nil
					}
					data, _ := os.ReadFile(p)
					rel, _ := filepath.Rel(w.k.DataRoot(), p)
					out[filepath.ToSlash(rel)] = string(data)
					return nil
				})
				return out
			}
			fa, fb := files(a), files(b)
			if _, ok := fa[hiddenRel]; !ok {
				t.Fatalf("world with hidden pages has no %s", hiddenRel)
			}
			if _, ok := fb[hiddenRel]; ok {
				t.Fatalf("world without hidden pages has %s", hiddenRel)
			}
			delete(fa, hiddenRel)
			delete(fa, "hidden/tail.md") // hidden from both readers
			for rel, content := range fa {
				if strings.HasPrefix(rel, "hidden/") && reader.hidden == "hidden/secret" {
					delete(fa, rel)
					continue
				}
				if fb[rel] != content {
					t.Errorf("%s differs between the worlds", rel)
				}
			}
			if got, want := worldCommitCount(t, a.k.Root)-worldCommitCount(t, b.k.Root), a.hiddenCommit; got != want || want == 0 {
				t.Errorf("worlds differ by %d commits, the hidden groups made %d", got, want)
			}
			code, body := a.answer(t, UIAPIPrefix+"/kbs/docs/overview")
			if msg := compareViews(cmpBytes, false, code, body, code, body+" "+reader.hidden); msg == "" {
				t.Error("the comparer accepted a body with the hidden id planted in it")
			}
			if msg := compareViews(cmpBytes, false, code, body, code, body); msg != "" {
				t.Errorf("the comparer rejected two identical answers: %s", msg)
			}
		})
	}
}

// AC-derived-view-confidentiality-3: byte-strict on the in-memory index,
// set-based on FTS5 (the contract of the header).
func TestDerivedViewHarness_HitSetContract(t *testing.T) {
	t.Parallel()
	a := `{"count":2,"mode":"keyword","results":[{"id":"x","snippet":"s"},{"id":"y","snippet":"t"}]}`
	reordered := `{"count":2,"mode":"keyword","results":[{"id":"y","snippet":"t"},{"id":"x","snippet":"s"}]}`
	if compareViews(cmpHitSet, false, 200, a, 200, reordered) == "" {
		t.Error("a reordered answer passed on the in-memory index")
	}
	if msg := compareViews(cmpHitSet, true, 200, a, 200, reordered); msg != "" {
		t.Errorf("a reordered answer failed on FTS5: %s", msg)
	}
	other := `{"count":3,"mode":"keyword","results":[{"id":"x","snippet":"s"},{"id":"y","snippet":"t"}]}`
	if compareViews(cmpHitSet, true, 200, a, 200, other) == "" {
		t.Error("a different count passed on FTS5")
	}
	extra := `{"count":2,"mode":"keyword","results":[{"id":"x","snippet":"s"},{"id":"z","snippet":"t"}]}`
	if compareViews(cmpHitSet, true, 200, a, 200, extra) == "" {
		t.Error("a different hit set passed on FTS5")
	}
}
