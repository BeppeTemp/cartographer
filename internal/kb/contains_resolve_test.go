package kb

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// conKB is relKB with a committed settings.yaml of `contains` items and, when
// dependsOn is not empty, depends_on items (both name, repo pairs).
func conKB(t *testing.T, repoName string, contains [][2]string, dependsOn ...[2]string) *KB {
	t.Helper()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k := newTestKB(t)
	if repoName != "" {
		gitHere(t, k.Root, "remote", "add", "origin", "https://git.example.com/org/"+repoName+".git")
	}
	var b strings.Builder
	for _, kv := range []struct {
		key  string
		deps [][2]string
	}{{"contains", contains}, {"depends_on", dependsOn}} {
		if len(kv.deps) == 0 {
			continue
		}
		b.WriteString(kv.key + ":\n")
		for _, d := range kv.deps {
			fmt.Fprintf(&b, "  - {name: %s, remote: git.example.com/org/%s}\n", d[0], d[1])
		}
	}
	if b.Len() > 0 {
		commitSettingsHere(t, k, b.String())
	}
	if repoName != "" {
		gitHere(t, k.Root, "update-ref", "refs/remotes/origin/main", "HEAD")
		gitHere(t, k.Root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	}
	return k
}

func resolveContains(t *testing.T, m Mounts, k *KB, readable func(string) bool) ContainsView {
	t.Helper()
	v, err := ResolveContains(RelationEnv{Mounts: m, Readable: readable}, k)
	if err != nil {
		t.Fatalf("ResolveContains: %v", err)
	}
	return v
}

func containsReasons(v ContainsView) map[string]string {
	out := map[string]string{}
	for _, u := range v.Unresolved {
		out[u.Name] = u.Reason
	}
	return out
}

// AC-kb-contains-4
func TestResolveContainsEdgesAndReasons(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("parent", conKB(t, "parent", [][2]string{{"b", "b"}, {"old-c", "c"}, {"wrong", "w"}, {"folder", "folder"}, {"parent", "x"}, {"gone", "gone"}, {"b2", "b"}}))
	f.add("b", conKB(t, "b", nil))
	f.add("c", conKB(t, "c", nil))
	f.add("wrong", conKB(t, "other", nil))
	f.add("folder", conKB(t, "", nil))
	m := f.mount(map[string]string{"old-c": "c"})
	v := resolveContains(t, m, f.byName["parent"], nil)
	// "b" and "b2" name no mount alias of one another: b2 is not mounted, b resolves once.
	if !reflect.DeepEqual(v.Resolved, []string{"b", "c"}) {
		t.Fatalf("resolved = %v", v.Resolved)
	}
	want := map[string]string{"wrong": RelationRemoteMismatch, "folder": RelationNoRemote, "parent": RelationSelf, "gone": RelationNotMounted, "b2": RelationNotMounted}
	if got := containsReasons(v); !reflect.DeepEqual(got, want) {
		t.Fatalf("reasons = %v, want %v", got, want)
	}
	if len(v.Declared) != 7 {
		t.Fatalf("declared = %v", v.Declared)
	}
	empty := resolveContains(t, m, f.byName["b"], nil)
	if empty.Declared == nil || empty.Resolved == nil || empty.Unresolved == nil {
		t.Fatalf("nil array: %+v", empty)
	}
}

func TestResolveContainsTwoNamesOneTargetCountOnce(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("parent", conKB(t, "parent", [][2]string{{"b", "b"}, {"old-b", "b"}}))
	f.add("b", conKB(t, "b", nil))
	v := resolveContains(t, f.mount(map[string]string{"old-b": "b"}), f.byName["parent"], nil)
	if !reflect.DeepEqual(v.Resolved, []string{"b"}) || len(v.Declared) != 2 {
		t.Fatalf("view = %+v", v)
	}
}

// AC-kb-contains-5
func TestResolveContainsUnreadableEqualsUnmounted(t *testing.T) {
	t.Parallel()
	mk := func(mountSecret bool) []byte {
		f := newFleet()
		f.add("parent", conKB(t, "parent", [][2]string{{"secret", "secret"}, {"open", "open"}}))
		f.add("open", conKB(t, "open", nil))
		if mountSecret {
			f.add("secret", conKB(t, "secret", [][2]string{{"deep", "deep"}}, [2]string{"dep", "dep"}))
		}
		m := f.mount(nil)
		v := resolveContains(t, m, f.byName["parent"], func(n string) bool { return n != "secret" })
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if a, b := mk(true), mk(false); string(a) != string(b) {
		t.Fatalf("an unreadable KB differs from an unmounted one:\n%s\n%s", a, b)
	}
}

// AC-kb-contains-6
func TestResolveContainsGitFailureIsAnError(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("parent", conKB(t, "parent", [][2]string{{"b", "b"}}))
	f.add("b", conKB(t, "b", nil))
	m := f.mount(nil)
	// A target whose origin cannot be read.
	if err := os.Rename(filepath.Join(f.byName["b"].Root, ".git"), filepath.Join(f.byName["b"].Root, ".git-away")); err != nil {
		t.Fatal(err)
	}
	// ... is isolated: the item is unresolved with read_failed, no error (#2754).
	v, err := ResolveContains(RelationEnv{Mounts: m}, f.byName["parent"])
	if err != nil {
		t.Fatalf("a target's origin failure failed the parent: %v", err)
	}
	if got := containsReasons(v); got["b"] != RelationReadFailed || len(v.Resolved) != 0 {
		t.Fatalf("view = %+v", v)
	}
	// The parent's own settings.
	g := newFleet()
	g.add("parent", conKB(t, "parent", [][2]string{{"b", "b"}}))
	if err := os.Rename(filepath.Join(g.byName["parent"].Root, ".git"), filepath.Join(g.byName["parent"].Root, ".git-away")); err != nil {
		t.Fatal(err)
	}
	if v, err := ResolveContains(RelationEnv{Mounts: g.mount(nil)}, g.byName["parent"]); err == nil {
		t.Fatalf("the parent's settings failure gave a view: %+v", v)
	}
}

// A contained KB's own depends_on and contains add nothing: the view is the direct children.
func TestResolveContainsDoesNotDescend(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("parent", conKB(t, "parent", [][2]string{{"b", "b"}}))
	f.add("b", conKB(t, "b", [][2]string{{"c", "c"}}, [2]string{"d", "d"}))
	f.add("c", conKB(t, "c", nil))
	f.add("d", conKB(t, "d", nil))
	v := resolveContains(t, f.mount(nil), f.byName["parent"], nil)
	if !reflect.DeepEqual(v.Resolved, []string{"b"}) || len(v.Unresolved) != 0 {
		t.Fatalf("view = %+v", v)
	}
}

// AC-kb-contains-8
func TestContainsDoesNotChangeTheDependencyResolution(t *testing.T) {
	t.Parallel()
	build := func(withContains bool) RelationView {
		f := newFleet()
		var c [][2]string
		if withContains {
			c = [][2]string{{"c", "c"}, {"b", "b"}}
		}
		f.add("a", conKB(t, "a", c, [2]string{"b", "b"}))
		f.add("b", conKB(t, "b", c))
		f.add("c", conKB(t, "c", nil))
		return resolve(t, f.mount(nil), f.byName["a"], nil)
	}
	if with, without := build(true), build(false); !reflect.DeepEqual(with, without) {
		t.Fatalf("contains changed the dependency view:\n%+v\n%+v", with, without)
	}
}

func TestContainsCyclesShapes(t *testing.T) {
	t.Parallel()
	cycles := func(f *relFleet, self string) []RelationUnresolved {
		out, err := ContainsCycles(RelationEnv{Mounts: f.mount(nil)}, f.byName[self])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// a -> b -> c -> a
	f := newFleet()
	f.add("a", conKB(t, "a", [][2]string{{"b", "b"}}))
	f.add("b", conKB(t, "b", [][2]string{{"c", "c"}}))
	f.add("c", conKB(t, "c", [][2]string{{"a", "a"}}))
	got := cycles(f, "a")
	if len(got) != 1 || got[0].Reason != RelationCycle || !reflect.DeepEqual(got[0].Via, []string{"b", "c"}) {
		t.Fatalf("3-cycle: %+v", got)
	}
	// a contains itself
	g := newFleet()
	g.add("a", conKB(t, "a", [][2]string{{"a", "a"}}))
	if got := cycles(g, "a"); len(got) != 1 || got[0].Reason != RelationSelf {
		t.Fatalf("self: %+v", got)
	}
	// diamond (two parents of one KB) and a missing child: no cycle, and not_mounted is no finding
	h := newFleet()
	h.add("a", conKB(t, "a", [][2]string{{"b", "b"}, {"c", "c"}, {"gone", "gone"}}))
	h.add("b", conKB(t, "b", [][2]string{{"d", "d"}}))
	h.add("c", conKB(t, "c", [][2]string{{"d", "d"}}))
	h.add("d", conKB(t, "d", nil))
	if got := cycles(h, "a"); len(got) != 0 {
		t.Fatalf("diamond: %+v", got)
	}
}

// A non-self unresolved item is reported with its reason, like a dependency;
// a walk that meets the node cap says too_deep.
func TestContainsReachReportsUnresolvedAndCap(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("a", conKB(t, "a", [][2]string{{"gone", "gone"}, {"b", "other"}}))
	f.add("b", conKB(t, "b", nil))
	got, _, err := ContainsReach(RelationEnv{Mounts: f.mount(nil)}, f.byName["a"])
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, u := range got {
		reasons[u.Name] = u.Reason
	}
	if _, ok := reasons["gone"]; ok || reasons["b"] != RelationRemoteMismatch {
		t.Fatalf("reasons = %v", reasons)
	}

	// a chain longer than the cap
	g := newFleet()
	n := relationNodeCap + 3
	for i := 0; i < n; i++ {
		var kids [][2]string
		if i+1 < n {
			c := fmt.Sprintf("n%d", i+1)
			kids = [][2]string{{c, c}}
		}
		name := fmt.Sprintf("n%d", i)
		g.add(name, conKB(t, name, kids))
	}
	got, _, err = ContainsReach(RelationEnv{Mounts: g.mount(nil)}, g.byName["n0"])
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Reason != RelationTooDeep || len(got[0].Via) != relationNodeCap {
		t.Fatalf("cap: %+v", got)
	}
}

// #2754: one unreadable child leaves the healthy sibling resolved, in the
// resolver, the lint walk and the descendants.
func TestContainsOneUnreadableItemIsIsolated(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("parent", conKB(t, "parent", [][2]string{{"good", "good"}, {"bad", "bad"}}))
	f.add("good", conKB(t, "good", nil))
	f.add("bad", conKB(t, "bad", nil))
	m := f.mount(nil)
	if err := os.Rename(filepath.Join(f.byName["bad"].Root, ".git"), filepath.Join(f.byName["bad"].Root, ".git-away")); err != nil {
		t.Fatal(err)
	}
	env := RelationEnv{Mounts: m}
	v, err := ResolveContains(env, f.byName["parent"])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(v.Resolved, []string{"good"}) || containsReasons(v)["bad"] != RelationReadFailed {
		t.Fatalf("view = %+v", v)
	}
	out, _, err := ContainsReach(env, f.byName["parent"])
	if err != nil {
		t.Fatalf("lint walk: %v", err)
	}
	if len(out) != 1 || out[0].Name != "bad" || out[0].Reason != RelationReadFailed {
		t.Fatalf("reach = %+v", out)
	}
	d, err := Descendants(DescendantEnv{RelationEnv: env}, f.byName["parent"])
	if err != nil {
		t.Fatalf("descendants: %v", err)
	}
	if got := descSummary(d); !reflect.DeepEqual(got, [][2]any{{"good", 1}}) {
		t.Fatalf("descendants = %v", got)
	}
}

// A detached contained KB whose folder is gone, its origin still memoized, ends
// its branch of the reach instead of failing it.
func TestContainsReach_DetachedRemovedTarget(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-a", conKB(t, "kb-a", [][2]string{{"kb-b", "kb-b"}}))
	f.add("kb-b", conKB(t, "kb-b", nil))
	m := f.mount(nil)
	b := f.byName["kb-b"]
	if _, ok := b.NormalizedOrigin(); !ok {
		t.Fatal("kb-b has no origin")
	}
	b.SetDetached(true)
	if err := os.RemoveAll(b.Root); err != nil {
		t.Fatal(err)
	}
	_, reach, err := ContainsReach(RelationEnv{Mounts: m}, f.byName["kb-a"])
	if err != nil || !reflect.DeepEqual(reach, []string{"kb-b"}) {
		t.Fatalf("ContainsReach = %v, %v", reach, err)
	}
}
