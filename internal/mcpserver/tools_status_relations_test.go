package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// statusOf runs kb_status of name for ctx and returns the decoded body and the raw text.
func (f *relFixture) statusOf(t *testing.T, ctx context.Context, name string) (map[string]json.RawMessage, string) {
	t.Helper()
	text, isErr := callJSON(t, f.srv[name], ctx, "kb_status", `{}`)
	if isErr {
		t.Fatal(text)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out, text
}

func partialCtx(kbName string) context.Context {
	return auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "u", Policy: auth.Policy{Permissions: []auth.Permission{{KB: kbName, Maps: []string{"ops"}}}}})
}

// AC-kb-relations-agents-1
func TestKBStatusRelations(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"app-kb", "core-kb", "user-kb", "user-kb-2"}, map[string][][2]string{
		"app-kb":    {{"core-kb", "core-kb"}, {"core-kb", "core-kb"}, {"other-kb", "other-kb"}},
		"user-kb":   {{"app-kb", "app-kb"}},
		"user-kb-2": {{"app-kb", "app-kb"}},
	})
	body, text := f.statusOf(t, adminCtx, "app-kb")
	want := `{"depends_on":{"resolved":["core-kb"],"unresolved":[{"name":"other-kb","remote":"git.example.com/org/other-kb","reason":"not_mounted"}]},"dependents":["user-kb","user-kb-2"],"contains":{"resolved":[],"unresolved":[]},"contained_by":[]}`
	if string(body["relations"]) != want {
		t.Errorf("relations = %s\nwant %s", body["relations"], want)
	}
	if _, ok := body["relations_unavailable"]; ok {
		t.Errorf("unexpected relations_unavailable: %s", text)
	}
	// Only dependents: depends_on arrays are empty, never null.
	body, _ = f.statusOf(t, adminCtx, "core-kb")
	if string(body["relations"]) != `{"depends_on":{"resolved":[],"unresolved":[]},"dependents":["app-kb"],"contains":{"resolved":[],"unresolved":[]},"contained_by":[]}` {
		t.Errorf("core-kb relations = %s", body["relations"])
	}
}

// AC-kb-relations-agents-2
func TestKBStatusRelationsEmptyWhenNone(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"lone-kb", "other-kb"}, nil)
	body, text := f.statusOf(t, adminCtx, "lone-kb")
	// #2754: present with empty arrays, never an absent key.
	want := `{"depends_on":{"resolved":[],"unresolved":[]},"dependents":[],"contains":{"resolved":[],"unresolved":[]},"contained_by":[]}`
	if string(body["relations"]) != want {
		t.Errorf("relations = %s", body["relations"])
	}
	if _, ok := body["relations_unavailable"]; ok {
		t.Errorf("relations_unavailable present: %s", text)
	}
}

// AC-kb-relations-agents-3
func TestKBStatusRelationsUnreadableEqualsUnmounted(t *testing.T) {
	t.Parallel()
	deps := map[string][][2]string{
		"app-kb":   {{"core-kb", "core-kb"}},
		"user-kb":  {{"app-kb", "app-kb"}},
		"part-kb":  {{"app-kb", "app-kb"}},
		"other-kb": {{"app-kb", "app-kb"}},
	}
	all := newRelFixture(t, []string{"app-kb", "core-kb", "user-kb", "part-kb", "other-kb"}, deps)
	// The server where the three KBs the caller does not read whole are not mounted.
	few := newRelFixture(t, []string{"app-kb"}, map[string][][2]string{"app-kb": {{"core-kb", "core-kb"}}})
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "u", Policy: auth.Policy{Permissions: []auth.Permission{
		{KB: "app-kb"}, {KB: "part-kb", Maps: []string{"ops"}},
	}}})
	// kb_status carries per-KB figures of its own: compare the relations members only.
	a, _ := all.statusOf(t, ctx, "app-kb")
	b, _ := few.statusOf(t, ctx, "app-kb")
	for _, key := range []string{"relations", "relations_unavailable", "relations_unavailable_reason"} {
		if string(a[key]) != string(b[key]) {
			t.Errorf("%s: with unreadable KBs %s, unmounted %s", key, a[key], b[key])
		}
	}
	if !strings.Contains(string(a["relations"]), `"not_mounted"`) || !strings.Contains(string(a["relations"]), `"dependents":[]`) {
		t.Errorf("relations = %s", a["relations"])
	}
}

// AC-kb-relations-agents-4: the KB's own failure is unavailable, never an empty relations.
func TestKBStatusRelationsUnavailableNotEmpty(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"app-kb", "user-kb"}, map[string][][2]string{
		"app-kb": {{"user-kb", "user-kb"}},
	})
	f.byName["app-kb"].NormalizedOrigin()
	if err := os.RemoveAll(filepath.Join(f.byName["app-kb"].Root, ".git")); err != nil {
		t.Fatal(err)
	}
	body, text := f.statusOf(t, adminCtx, "app-kb")
	if _, ok := body["relations"]; ok {
		t.Errorf("relations must be absent: %s", text)
	}
	if string(body["relations_unavailable"]) != "true" || string(body["relations_unavailable_reason"]) != `"read_failed"` {
		t.Errorf("unavailable = %s reason = %s", body["relations_unavailable"], body["relations_unavailable_reason"])
	}
}

// A sibling whose settings cannot be read is skipped in the reverse scan: the
// KB's own relations stay available, relations_partial says the lists may be
// short with a count and no name (#2738).
func TestKBStatusRelationsSiblingFailureIsPartial(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"app-kb", "user-kb", "good-kb"}, map[string][][2]string{
		"user-kb": {{"app-kb", "app-kb"}},
		"good-kb": {{"app-kb", "app-kb"}},
	})
	f.byName["user-kb"].NormalizedOrigin()
	if err := os.RemoveAll(filepath.Join(f.byName["user-kb"].Root, ".git")); err != nil {
		t.Fatal(err)
	}
	body, text := f.statusOf(t, adminCtx, "app-kb")
	if _, ok := body["relations_unavailable"]; ok {
		t.Fatalf("a sibling made the relations unavailable: %s", text)
	}
	if string(body["relations_partial"]) != "true" || string(body["relations_skipped"]) != "1" {
		t.Errorf("partial = %s skipped = %s", body["relations_partial"], body["relations_skipped"])
	}
	if !strings.Contains(string(body["relations"]), `"dependents":["good-kb"]`) {
		t.Errorf("the healthy sibling is lost: %s", body["relations"])
	}
	if strings.Contains(text, "user-kb") {
		t.Errorf("the skipped KB is named: %s", text)
	}
}

// AC-kb-relations-agents-5
func TestKBStatusRelationsPartialReaderGetsNothing(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"app-kb", "core-kb"}, map[string][][2]string{"app-kb": {{"core-kb", "core-kb"}}})
	// The tool itself refuses a partial reader (needs_whole_kb): nothing of relations in it.
	text, _ := callJSON(t, f.srv["app-kb"], partialCtx("app-kb"), "kb_status", `{}`)
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(text), &body)
	if strings.Contains(text, "core-kb") {
		t.Errorf("partial reader was told of a dependency: %s", text)
	}
	for _, key := range []string{"relations", "relations_unavailable", "relations_unavailable_reason"} {
		if _, ok := body[key]; ok {
			t.Errorf("partial reader got %s: %s", key, text)
		}
	}
	// The Atlas relay of the same tool is a whole-KB route: GET /kbs/{kb}/status
	// is not found for a partial reader, and says nothing of relations.
	handler := homeUIHandler(t)
	rr := getUI(t, handler, UIAPIPrefix+"/kbs/docs/status", "narrow")
	if rr.Code != http.StatusNotFound || strings.Contains(rr.Body.String(), "relations") {
		t.Errorf("narrow GET status = %d %s, want 404 and no relations", rr.Code, rr.Body.String())
	}
}

func TestKBStatusRelationsCycleAndDuplicates(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"a-kb", "b-kb"}, map[string][][2]string{
		"a-kb": {{"b-kb", "b-kb"}, {"b-kb", "b-kb"}},
		"b-kb": {{"a-kb", "a-kb"}},
	})
	body, _ := f.statusOf(t, adminCtx, "a-kb")
	var got statusRelations
	if err := json.Unmarshal(body["relations"], &got); err != nil {
		t.Fatalf("%s: %v", body["relations"], err)
	}
	if len(got.DependsOn.Unresolved) != 1 || len(got.Dependents) != 0 {
		t.Errorf("a cycle gives one unresolved edge and no dependent: %s", body["relations"])
	}
	for _, u := range got.DependsOn.Unresolved {
		if u.Reason != "cycle" {
			t.Errorf("unresolved %+v, want reason cycle", u)
		}
	}
	seen := map[string]int{}
	for _, d := range append(got.DependsOn.Resolved, got.Dependents...) {
		seen[d]++
	}
	for n, c := range seen {
		if c > 1 && n != "b-kb" {
			t.Errorf("%s counted %d times", n, c)
		}
	}
	if len(got.DependsOn.Resolved) > 1 {
		t.Errorf("resolved = %v, two declared names reaching one KB count once", got.DependsOn.Resolved)
	}
}

// AC-kb-relations-agents-6
func TestGuideRelationsSentence(t *testing.T) {
	t.Parallel()
	const marker = "`kb_status` `relations`"
	names := []string{"app-kb", "core-kb"}
	declaring := newRelFixture(t, names, map[string][][2]string{"app-kb": {{"core-kb", "core-kb"}}})
	none := newRelFixture(t, names, nil)
	writer := withRoutedSet(principal(auth.Permission{KB: "app-kb", Write: true}, auth.Permission{KB: "core-kb", Write: true}), names)
	reader := withRoutedSet(principal(auth.Permission{KB: "app-kb"}, auth.Permission{KB: "core-kb"}), names)
	kbGuide := func(f *relFixture, ctx context.Context, name string) string {
		return renderKBGuide(ctx, f.byName[name], nil, feedback.Mode(""))
	}
	initGuide := func(f *relFixture, ctx context.Context, served ...string) string {
		s := f.srv["app-kb"]
		s.connKBs = served
		s.connKB = func(n string) *kb.KB { return f.byName[n] }
		return s.connectionGuide(ctx)
	}
	// initialize and kb_guide {} agree, whichever KB of the connection kb_guide renders.
	for _, name := range names {
		if g := kbGuide(declaring, writer, name); !strings.Contains(g, marker) {
			t.Errorf("kb_guide of %s lacks the sentence while a served KB declares a dependency", name)
		}
	}
	if g := initGuide(declaring, writer, names...); !strings.Contains(g, marker) {
		t.Errorf("initialize lacks the sentence")
	}
	// A served KB the caller cannot read, declaring a dependency, adds no line:
	// initialize and kb_guide agree and the flag carries no bit about it.
	three := []string{"app-kb", "core-kb", "hidden-kb"}
	hidden := newRelFixture(t, three, map[string][][2]string{"hidden-kb": {{"app-kb", "app-kb"}}})
	w2 := withRoutedSet(principal(auth.Permission{KB: "app-kb", Write: true}, auth.Permission{KB: "core-kb", Write: true}), three)
	if g := kbGuide(hidden, w2, "app-kb"); strings.Contains(g, marker) {
		t.Errorf("kb_guide: an unreadable KB's dependency set the line")
	}
	if g := initGuide(hidden, w2, three...); strings.Contains(g, marker) {
		t.Errorf("initialize: an unreadable KB's dependency set the line")
	}
	// Absent: nothing declared. A one-KB or read-only connection carries it too.
	if g := kbGuide(none, writer, "app-kb"); strings.Contains(g, marker) {
		t.Errorf("kb_guide: sentence with no declared dependency")
	}
	if g := initGuide(none, writer, names...); strings.Contains(g, marker) {
		t.Errorf("initialize: sentence with no declared dependency")
	}
	if g := kbGuide(declaring, withRoutedSet(writer, []string{"app-kb"}), "app-kb"); !strings.Contains(g, marker) {
		t.Errorf("kb_guide: no sentence on a one-KB connection")
	}
	if g := initGuide(declaring, writer, "app-kb"); !strings.Contains(g, marker) {
		t.Errorf("initialize: no sentence on a one-KB connection")
	}
	if g := kbGuide(declaring, reader, "app-kb"); !strings.Contains(g, marker) {
		t.Errorf("kb_guide: no sentence on a read-only connection")
	}
	if g := initGuide(declaring, reader, names...); !strings.Contains(g, marker) {
		t.Errorf("initialize: no sentence on a read-only connection")
	}
}

// declareContains commits a `contains` list in name's settings.yaml (children are mount names).
func (f *relFixture) declareContains(t *testing.T, name string, children ...string) {
	t.Helper()
	k := f.byName[name]
	var b strings.Builder
	if old, err := os.ReadFile(filepath.Join(k.Root, kb.SettingsFile)); err == nil {
		b.Write(old)
	}
	b.WriteString("contains:\n")
	for _, c := range children {
		b.WriteString("  - {name: " + c + ", remote: git.example.com/org/" + c + "}\n")
	}
	if err := os.WriteFile(filepath.Join(k.Root, kb.SettingsFile), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	relGit(t, k, "add", kb.SettingsFile)
	relGit(t, k, "commit", "-q", "-m", "contains")
	relGit(t, k, "update-ref", "refs/remotes/origin/main", "HEAD")
}

func relationsOf(t *testing.T, body map[string]json.RawMessage) statusRelations {
	t.Helper()
	var r statusRelations
	if err := json.Unmarshal(body["relations"], &r); err != nil {
		t.Fatalf("relations %s: %v", body["relations"], err)
	}
	return r
}

// AC-kb-relations-agents-8
func TestKBStatusRelationsContains(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"group-kb", "group-kb-2", "child-kb", "child-kb-2"}, nil)
	f.declareContains(t, "group-kb", "child-kb", "child-kb-2", "gone-kb")
	f.declareContains(t, "group-kb-2", "child-kb")
	g, _ := f.statusOf(t, adminCtx, "group-kb")
	r := relationsOf(t, g)
	if strings.Join(r.Contains.Resolved, ",") != "child-kb,child-kb-2" || len(r.Contains.Unresolved) != 1 || r.Contains.Unresolved[0].Name != "gone-kb" || r.Contains.Unresolved[0].Reason != "not_mounted" || len(r.ContainedBy) != 0 {
		t.Errorf("group-kb relations = %s", g["relations"])
	}
	// A KB under two parents lists both, sorted.
	c, _ := f.statusOf(t, adminCtx, "child-kb")
	r = relationsOf(t, c)
	if strings.Join(r.ContainedBy, ",") != "group-kb,group-kb-2" || r.Contains.Resolved == nil || len(r.Contains.Resolved) != 0 || r.Contains.Unresolved == nil {
		t.Errorf("child-kb relations = %s", c["relations"])
	}
	// A child the caller may not read at all answers like an unmounted one (a
	// partly read one is named, as a dependency is: kbRosterVisible, D1096).
	few := newRelFixture(t, []string{"group-kb"}, nil)
	few.declareContains(t, "group-kb", "child-kb", "child-kb-2", "gone-kb")
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "u", Policy: auth.Policy{Permissions: []auth.Permission{
		{KB: "group-kb"},
	}}})
	a, _ := f.statusOf(t, ctx, "group-kb")
	b, _ := few.statusOf(t, ctx, "group-kb")
	if string(a["relations"]) != string(b["relations"]) {
		t.Errorf("unreadable children: %s, unmounted: %s", a["relations"], b["relations"])
	}
	// An unreadable or partly readable parent leaves no trace in child-kb's answer.
	own := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "u", Policy: auth.Policy{Permissions: []auth.Permission{
		{KB: "child-kb"}, {KB: "group-kb", Maps: []string{"ops"}},
	}}})
	alone := newRelFixture(t, []string{"child-kb"}, nil)
	x, _ := f.statusOf(t, own, "child-kb")
	y, _ := alone.statusOf(t, own, "child-kb")
	if string(x["relations"]) != string(y["relations"]) {
		t.Errorf("child-kb told of a parent it cannot read: %s, alone: %s", x["relations"], y["relations"])
	}
	// A child with a relation of its own and a parent the caller may not read:
	// the answer is the one of a server where that parent is not mounted.
	deps := map[string][][2]string{"child-kb": {{"core-kb", "core-kb"}}}
	withParent := newRelFixture(t, []string{"child-kb", "core-kb", "group-kb"}, deps)
	withParent.declareContains(t, "group-kb", "child-kb")
	noParent := newRelFixture(t, []string{"child-kb", "core-kb"}, deps)
	reader := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "u", Policy: auth.Policy{Permissions: []auth.Permission{
		{KB: "child-kb"}, {KB: "core-kb"},
	}}})
	p1, _ := withParent.statusOf(t, reader, "child-kb")
	p2, _ := noParent.statusOf(t, reader, "child-kb")
	if string(p1["relations"]) == "" || string(p1["relations"]) != string(p2["relations"]) {
		t.Errorf("unreadable parent: %s, unmounted: %s", p1["relations"], p2["relations"])
	}
	// A contains cycle lists the edges: the field does not judge.
	cyc := newRelFixture(t, []string{"a-kb", "b-kb"}, nil)
	cyc.declareContains(t, "a-kb", "b-kb")
	cyc.declareContains(t, "b-kb", "a-kb")
	ca, _ := cyc.statusOf(t, adminCtx, "a-kb")
	r = relationsOf(t, ca)
	if strings.Join(r.Contains.Resolved, ",") != "b-kb" || strings.Join(r.ContainedBy, ",") != "b-kb" {
		t.Errorf("cycle relations = %s", ca["relations"])
	}
}

// AC-kb-relations-agents-9
func TestRelationsFromContainsAlone(t *testing.T) {
	t.Parallel()
	const marker = "`kb_status` `relations`"
	names := []string{"group-kb", "child-kb"}
	f := newRelFixture(t, names, nil)
	f.declareContains(t, "group-kb", "child-kb")
	none := newRelFixture(t, names, nil)
	body, _ := f.statusOf(t, adminCtx, "child-kb")
	if _, ok := body["relations"]; !ok {
		t.Error("contains alone: relations missing")
	}
	body, _ = none.statusOf(t, adminCtx, "child-kb")
	if r := relationsOf(t, body); len(r.ContainedBy) != 0 || len(r.Dependents) != 0 {
		t.Error("no relation of any kind: relations not empty")
	}
	writer := withRoutedSet(principal(auth.Permission{KB: "group-kb", Write: true}, auth.Permission{KB: "child-kb", Write: true}), names)
	if g := renderKBGuide(writer, f.byName["child-kb"], nil, feedback.Mode("")); !strings.Contains(g, marker) {
		t.Error("guide lacks the sentence with contains declared")
	}
	if g := renderKBGuide(writer, none.byName["child-kb"], nil, feedback.Mode("")); strings.Contains(g, marker) {
		t.Error("guide has the sentence with none of the four")
	}
}

// A declared child that does not resolve is shown with its reason, as depends_on
// does (D-new-kb-status-contains-shape): not_mounted and remote_mismatch.
func TestKBStatusRelationsContainsUnresolved(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"group-kb", "child-kb"}, nil)
	f.declareContains(t, "group-kb", "child-kb", "gone-kb")
	k := f.byName["group-kb"]
	p := filepath.Join(k.Root, kb.SettingsFile)
	old, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// child-kb is mounted, but its remote is another repository.
	mismatch := strings.Replace(string(old), "git.example.com/org/child-kb", "git.example.com/org/elsewhere", 1)
	if mismatch == string(old) {
		t.Fatal("remote not found in the settings")
	}
	if err := os.WriteFile(p, []byte(mismatch), 0o644); err != nil {
		t.Fatal(err)
	}
	relGit(t, k, "add", kb.SettingsFile)
	relGit(t, k, "commit", "-q", "-m", "mismatch")
	relGit(t, k, "update-ref", "refs/remotes/origin/main", "HEAD")
	g, text := f.statusOf(t, adminCtx, "group-kb")
	r := relationsOf(t, g)
	got := map[string]string{}
	for _, u := range r.Contains.Unresolved {
		got[u.Name] = u.Reason
	}
	if len(r.Contains.Resolved) != 0 || got["gone-kb"] != "not_mounted" || got["child-kb"] != "remote_mismatch" {
		t.Errorf("contains = %s", text)
	}
}

// The symptom of the issue: a KB created on an empty remote has no origin/HEAD,
// and a sibling's kb_status answered relations_unavailable (no_origin_head).
// Once the new KB's first push has run, the sibling's first call is available.
func TestKBStatusRelationsAfterAKBIsCreatedOnAnEmptyRemote(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"app-kb", "new-kb"}, map[string][][2]string{"app-kb": {{"core-kb", "core-kb"}}}, "new-kb")
	// The window: new-kb cannot be inspected. It leaves app-kb's own relations
	// available and the answer says, with a count, that the lists may be short.
	body, text := f.statusOf(t, adminCtx, "app-kb")
	if _, ok := body["relations_unavailable"]; ok {
		t.Fatalf("a sibling that cannot be inspected made the relations unavailable: %s", text)
	}
	if _, ok := body["relations"]; !ok {
		t.Fatalf("relations missing in the window: %s", text)
	}
	if string(body["relations_partial"]) != "true" || string(body["relations_skipped"]) != "1" {
		t.Errorf("relations_partial = %s skipped = %s", body["relations_partial"], body["relations_skipped"])
	}
	if strings.Contains(text, "new-kb") {
		t.Errorf("the skipped KB is named: %s", text)
	}
	// new-kb gets a real, empty remote and its first sync pushes the branch.
	k := f.byName["new-kb"]
	bare := filepath.Join(t.TempDir(), "new-kb.git")
	relGit(t, k, "init", "-q", "--bare", bare)
	relGit(t, k, "remote", "set-url", "origin", bare)
	if err := k.SyncOut(); err != nil {
		t.Fatalf("SyncOut: %v", err)
	}
	body, text = f.statusOf(t, adminCtx, "app-kb")
	if _, ok := body["relations_unavailable"]; ok {
		t.Errorf("relations unavailable after the first push: %s", text)
	}
	if _, ok := body["relations_partial"]; ok {
		t.Errorf("relations_partial after the first push: %s", text)
	}
	if _, ok := body["relations"]; !ok {
		t.Errorf("relations missing: %s", text)
	}
}

// The guide's `sits under` is isolated per sibling like kb_status: a KB that
// cannot be inspected does not drop the parent the others declare (#2738).
func TestHierarchyOfSkipsASiblingThatCannotBeInspected(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"group-kb", "child-kb", "broken-kb"}, nil)
	f.declareContains(t, "group-kb", "child-kb")
	f.byName["broken-kb"].NormalizedOrigin()
	if err := os.RemoveAll(filepath.Join(f.byName["broken-kb"].Root, ".git")); err != nil {
		t.Fatal(err)
	}
	under, _ := hierarchyOf(adminCtx, f.byName["child-kb"])
	if len(under) != 1 || under[0] != "group-kb" {
		t.Errorf("under = %v, want [group-kb]", under)
	}
}

// Two siblings failing different scans are two skipped KBs; one failing both is one.
func TestReverseEdgesSkippedAreDistinctAcrossScans(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"app-kb", "a-kb", "b-kb"}, nil)
	k := f.byName["app-kb"]
	failing := func(bad ...string) func(*kb.KB) ([]string, error) {
		return func(o *kb.KB) ([]string, error) {
			for _, n := range bad {
				if o.MountName() == n {
					return nil, os.ErrNotExist
				}
			}
			return nil, nil
		}
	}
	_, s1, err := reverseEdgesFor(adminCtx, k, failing("a-kb", "b-kb"))
	if err != nil {
		t.Fatal(err)
	}
	_, s2, _ := reverseEdgesFor(adminCtx, k, failing("a-kb"))
	if got := distinctCount(s1, s2); got != 2 {
		t.Errorf("same siblings in both scans = %d, want 2", got)
	}
	_, s3, _ := reverseEdgesFor(adminCtx, k, failing("b-kb"))
	if got := distinctCount(s2, s3); got != 2 {
		t.Errorf("different siblings per scan = %d, want 2 (max would say 1)", got)
	}
}

// #2754: a contained KB that cannot be read leaves the healthy sibling's
// kb_status whole: `relations` is present, its parent still lists it in
// contained_by, and the parent's own contains says read_failed for the other.
func TestKBStatusRelationsUnreadableSiblingChildKeepsHealthyOnes(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"root-kb", "kb-h", "kb-x"}, nil)
	f.declareContains(t, "root-kb", "kb-h", "kb-x")
	if err := os.RemoveAll(filepath.Join(f.byName["kb-x"].Root, ".git")); err != nil {
		t.Fatal(err)
	}
	body, text := f.statusOf(t, adminCtx, "kb-h")
	if _, ok := body["relations"]; !ok {
		t.Fatalf("relations absent: %s", text)
	}
	r := relationsOf(t, body)
	if len(r.ContainedBy) != 1 || r.ContainedBy[0] != "root-kb" {
		t.Errorf("contained_by = %v: %s", r.ContainedBy, text)
	}
	if strings.Contains(text, "kb-x") {
		t.Errorf("the skipped KB is named: %s", text)
	}
	pb, ptext := f.statusOf(t, adminCtx, "root-kb")
	pr := relationsOf(t, pb)
	if len(pr.Contains.Resolved) != 1 || pr.Contains.Resolved[0] != "kb-h" ||
		len(pr.Contains.Unresolved) != 1 || pr.Contains.Unresolved[0].Reason != "read_failed" {
		t.Errorf("parent contains = %s", ptext)
	}
}

// A contained KB the caller reads only in part is not compared by origin: even
// with an unreadable clone it is a resolved leaf, never read_failed.
func TestKBStatusRelationsContainsPartialChildIsNotCompared(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"group-kb", "child-kb"}, nil)
	f.declareContains(t, "group-kb", "child-kb")
	if err := os.RemoveAll(filepath.Join(f.byName["child-kb"].Root, ".git")); err != nil {
		t.Fatal(err)
	}
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "u", Policy: auth.Policy{Permissions: []auth.Permission{
		{KB: "group-kb"}, {KB: "child-kb", Maps: []string{"ops"}},
	}}})
	body, text := f.statusOf(t, ctx, "group-kb")
	r := relationsOf(t, body)
	if len(r.Contains.Resolved) != 1 || r.Contains.Resolved[0] != "child-kb" || len(r.Contains.Unresolved) != 0 {
		t.Errorf("contains = %s", text)
	}
}
