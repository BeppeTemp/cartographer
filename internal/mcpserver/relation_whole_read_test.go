package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

func mapGrant(n string) auth.Permission   { return auth.Permission{KB: n, Maps: []string{"ops"}} }
func wholeGrant(n string) auth.Permission { return auth.Permission{KB: n} }

// kb-self -> kb-b -> kb-a, kb-b projecting its descendants' readers.
func relWholeRig(t *testing.T) *relFixture {
	t.Helper()
	f := newRelFixture(t, []string{"kb-self", "kb-b", "kb-a"}, map[string][][2]string{
		"kb-self": {{"kb-b", "kb-b"}},
		"kb-b":    {{"kb-a", "kb-a"}},
	})
	b := f.byName["kb-b"]
	body := "descent: projected\ndepends_on:\n  - {name: kb-a, remote: git.example.com/org/kb-a}\n"
	if err := os.WriteFile(filepath.Join(b.Root, kb.SettingsFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	relGit(t, b, "add", kb.SettingsFile)
	relGit(t, b, "commit", "-q", "-m", "descent")
	relGit(t, b, "update-ref", "refs/remotes/origin/main", "HEAD")
	rereadRelations(t, b)
	return f
}

func chainNames(c kb.Chain) []string {
	out := []string{}
	for _, e := range c.Ancestors {
		out = append(out, e.Name)
	}
	return out
}

// An ancestor the caller reads only in part is not delivered as projected: it
// answers like an unreadable one (here it does not project, so it is absent).
func TestChainForPartialAncestorIsNotProjected(t *testing.T) {
	t.Parallel()
	f := relWholeRig(t)
	self := f.byName["kb-self"]
	ctx := principal(wholeGrant("kb-self"), mapGrant("kb-a"))
	c, err := chainFor(ctx, self)
	if err != nil {
		t.Fatal(err)
	}
	// kb-b projects but kb-a does not: only kb-b, as for no grant on kb-a.
	none, err := chainFor(principal(wholeGrant("kb-self")), self)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, none) {
		t.Fatalf("partial reader of kb-a: %v, no grant: %v", chainNames(c), chainNames(none))
	}
	for _, e := range c.Ancestors {
		if e.Name == "kb-a" {
			t.Fatalf("kb-a delivered: %+v", e)
		}
	}
	whole, err := chainFor(principal(wholeGrant("kb-self"), wholeGrant("kb-a")), self)
	if err != nil {
		t.Fatal(err)
	}
	var sawA bool
	for _, e := range whole.Ancestors {
		sawA = sawA || (e.Name == "kb-a" && e.Mode == kb.ModeProjected)
	}
	if !sawA {
		t.Fatalf("a whole reader of kb-a gets it: %v", chainNames(whole))
	}
}

// A partial reader of the KB itself has no ancestors.
func TestChainForPartialSelfHasNoAncestors(t *testing.T) {
	t.Parallel()
	f := relWholeRig(t)
	c, err := chainFor(principal(mapGrant("kb-self"), wholeGrant("kb-b"), wholeGrant("kb-a")), f.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Ancestors) != 0 {
		t.Fatalf("chain = %v", chainNames(c))
	}
}

// The depends_on closure stops at a KB the caller reads only in part: its
// settings.yaml is not read, so the view equals the one of a KB that declares
// nothing.
func TestRelationViewPartialTargetIsALeaf(t *testing.T) {
	t.Parallel()
	f := relWholeRig(t)
	bare := newRelFixture(t, []string{"kb-self", "kb-b", "kb-a"}, map[string][][2]string{"kb-self": {{"kb-b", "kb-b"}}})
	ctx := principal(wholeGrant("kb-self"), mapGrant("kb-b"), wholeGrant("kb-a"))
	partial, err := relationViewFor(ctx, f.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	none, err := relationViewFor(ctx, bare.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(partial, none) || !reflect.DeepEqual(partial.Closure, []string{"kb-b"}) {
		t.Fatalf("partial %+v, bare %+v", partial, none)
	}
	whole, err := relationViewFor(principal(wholeGrant("kb-self"), wholeGrant("kb-b"), wholeGrant("kb-a")), f.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(whole.Closure, []string{"kb-b", "kb-a"}) {
		t.Fatalf("whole closure = %v", whole.Closure)
	}
}

// A partial reader of the KB itself learns none of its own depends_on.
func TestRelationViewPartialSelfDeclaresNothing(t *testing.T) {
	t.Parallel()
	f := relWholeRig(t)
	v, err := relationViewFor(principal(mapGrant("kb-self"), wholeGrant("kb-b")), f.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Declared)+len(v.Resolved)+len(v.Closure)+len(v.Unresolved) != 0 {
		t.Fatalf("view = %+v", v)
	}
}

// The lineage search plan stops at a KB read in part: what it depends on is not learned.
func TestLineageForPartialAncestorIsALeaf(t *testing.T) {
	t.Parallel()
	f := relWholeRig(t)
	var ctx context.Context = principal(wholeGrant("kb-self"), mapGrant("kb-b"), wholeGrant("kb-a"))
	p, err := lineageFor(ctx, f.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	want := lineagePlan{Searched: []string{"kb-self", "kb-b"}, OutOfScope: []string{}}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("plan = %+v", p)
	}
}

// The origin of a target the caller reads only in part is not compared: no
// remote_mismatch or no_remote tells anything about it, and the view equals
// the one of a target whose origin matches.
func TestRelationViewPartialTargetOriginIsNotCompared(t *testing.T) {
	t.Parallel()
	ctx := principal(wholeGrant("kb-self"), mapGrant("kb-b"))
	match := newRelFixture(t, []string{"kb-self", "kb-b"}, map[string][][2]string{"kb-self": {{"kb-b", "kb-b"}}})
	mismatch := newRelFixture(t, []string{"kb-self", "kb-b"}, map[string][][2]string{"kb-self": {{"kb-b", "kb-b"}}})
	relGit(t, mismatch.byName["kb-b"], "remote", "set-url", "origin", "https://git.example.com/org/other.git")
	want, err := relationViewFor(ctx, match.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	got, err := relationViewFor(ctx, mismatch.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) || len(got.Unresolved) != 0 {
		t.Fatalf("partial target's origin showed: %+v vs %+v", got, want)
	}
	// A whole reader still sees the mismatch.
	whole, err := relationViewFor(principal(wholeGrant("kb-self"), wholeGrant("kb-b")), mismatch.byName["kb-self"])
	if err != nil {
		t.Fatal(err)
	}
	if len(whole.Unresolved) != 1 || whole.Unresolved[0].Reason != kb.RelationRemoteMismatch {
		t.Fatalf("whole reader: %+v", whole)
	}
}

// kb_status is refused to a caller who reads the KB in part: neither the
// settings findings (which quote settings.yaml) nor the remote come with it.
func TestKBStatusPartialReaderGetsNoSettingsNorRemote(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"app-kb", "core-kb"}, map[string][][2]string{"app-kb": {{"core-kb", "core-kb"}}})
	k := f.byName["app-kb"]
	if err := os.WriteFile(filepath.Join(k.Root, kb.SettingsFile), []byte("depends_on:\n  - {name: core-kb, remote: git.example.com/org/core-kb}\n  - {name: secret-kb}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	text, _ := callJSON(t, f.srv["app-kb"], partialCtx("app-kb"), "kb_status", `{}`)
	for _, leak := range []string{"settings_findings", "remote_url", "git.example.com", "secret-kb", "core-kb"} {
		if strings.Contains(text, leak) {
			t.Errorf("partial reader got %q: %s", leak, text)
		}
	}
}

func chainModes(c kb.Chain) map[string]kb.Mode {
	out := map[string]kb.Mode{}
	for _, e := range c.Ancestors {
		out[e.Name] = e.Mode
	}
	return out
}

// A direct dependency read only in part is not full: like an unreadable one it
// is projected only by its own descent.
func TestChainForPartialDirectDependencyIsNotFull(t *testing.T) {
	t.Parallel()
	f := relWholeRig(t) // kb-b projects
	self := f.byName["kb-self"]
	partial, err := chainFor(principal(wholeGrant("kb-self"), mapGrant("kb-b")), self)
	if err != nil {
		t.Fatal(err)
	}
	none, err := chainFor(principal(wholeGrant("kb-self")), self)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(partial, none) || chainModes(partial)["kb-b"] != kb.ModeProjected {
		t.Fatalf("partial %v, no grant %v", chainModes(partial), chainModes(none))
	}
}

// A partial ancestor behind a whole one is not full either.
func TestChainForPartialAncestorBehindAWholeOneIsNotFull(t *testing.T) {
	t.Parallel()
	f := relWholeRig(t)
	a := f.byName["kb-a"]
	if err := os.WriteFile(filepath.Join(a.Root, kb.SettingsFile), []byte("descent: projected\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	relGit(t, a, "add", kb.SettingsFile)
	relGit(t, a, "commit", "-q", "-m", "descent")
	relGit(t, a, "update-ref", "refs/remotes/origin/main", "HEAD")
	rereadRelations(t, a)
	self := f.byName["kb-self"]
	partial, err := chainFor(principal(wholeGrant("kb-self"), wholeGrant("kb-b"), mapGrant("kb-a")), self)
	if err != nil {
		t.Fatal(err)
	}
	if m := chainModes(partial); m["kb-b"] != kb.ModeFull || m["kb-a"] != kb.ModeProjected {
		t.Fatalf("modes = %v", m)
	}
}
