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
	want := `{"depends_on":{"resolved":["core-kb"],"unresolved":[{"name":"other-kb","remote":"git.example.com/org/other-kb","reason":"not_mounted"}]},"dependents":["user-kb","user-kb-2"]}`
	if string(body["relations"]) != want {
		t.Errorf("relations = %s\nwant %s", body["relations"], want)
	}
	if _, ok := body["relations_unavailable"]; ok {
		t.Errorf("unexpected relations_unavailable: %s", text)
	}
	// Only dependents: depends_on arrays are empty, never null.
	body, _ = f.statusOf(t, adminCtx, "core-kb")
	if string(body["relations"]) != `{"depends_on":{"resolved":[],"unresolved":[]},"dependents":["app-kb"]}` {
		t.Errorf("core-kb relations = %s", body["relations"])
	}
}

// AC-kb-relations-agents-2
func TestKBStatusRelationsAbsentWhenNone(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"lone-kb", "other-kb"}, nil)
	body, text := f.statusOf(t, adminCtx, "lone-kb")
	if _, ok := body["relations"]; ok {
		t.Errorf("relations present: %s", text)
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

// AC-kb-relations-agents-4
func TestKBStatusRelationsUnavailableNotEmpty(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"app-kb", "user-kb"}, map[string][][2]string{
		"user-kb": {{"app-kb", "app-kb"}},
	})
	// user-kb is inspected for dependents of app-kb: its settings cannot be read.
	f.byName["user-kb"].NormalizedOrigin()
	if err := os.RemoveAll(filepath.Join(f.byName["user-kb"].Root, ".git")); err != nil {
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
	// Absent: nothing declared, one KB, read-only.
	if g := kbGuide(none, writer, "app-kb"); strings.Contains(g, marker) {
		t.Errorf("kb_guide: sentence with no declared dependency")
	}
	if g := initGuide(none, writer, names...); strings.Contains(g, marker) {
		t.Errorf("initialize: sentence with no declared dependency")
	}
	if g := kbGuide(declaring, withRoutedSet(writer, []string{"app-kb"}), "app-kb"); strings.Contains(g, marker) {
		t.Errorf("kb_guide: sentence on a one-KB connection")
	}
	if g := initGuide(declaring, writer, "app-kb"); strings.Contains(g, marker) {
		t.Errorf("initialize: sentence on a one-KB connection")
	}
	if g := kbGuide(declaring, reader, "app-kb"); strings.Contains(g, marker) {
		t.Errorf("kb_guide: sentence on a read-only connection")
	}
	if g := initGuide(declaring, reader, names...); strings.Contains(g, marker) {
		t.Errorf("initialize: sentence on a read-only connection")
	}
}
