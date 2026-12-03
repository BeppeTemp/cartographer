package kb

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func lineageOf(t *testing.T, m Mounts, k *KB, readable func(string) bool) []Ancestor {
	t.Helper()
	l, err := Lineage(RelationEnv{Mounts: m, Readable: readable}, k)
	if err != nil {
		t.Fatalf("Lineage: %v", err)
	}
	return l
}

func summary(l []Ancestor) [][2]any {
	out := [][2]any{}
	for _, a := range l {
		out = append(out, [2]any{a.Name, a.Depth})
	}
	return out
}

// AC-lineage-search-1
func TestLineageDistanceOrder(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("c", relKB(t, "c", [2]string{"b", "b"}))
	f.add("b", relKB(t, "b", [2]string{"a", "a"}))
	f.add("a", relKB(t, "a"))
	m := f.mount(nil)
	got := summary(lineageOf(t, m, f.byName["c"], nil))
	want := [][2]any{{"b", 1}, {"a", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chain: got %v want %v", got, want)
	}

	// Diamond with a shortcut: top -> x, y; x -> z; y -> z; top also -> w -> z.
	d := newFleet()
	d.add("top", relKB(t, "top", [2]string{"y", "y"}, [2]string{"x", "x"}, [2]string{"w", "w"}))
	d.add("x", relKB(t, "x", [2]string{"z", "z"}))
	d.add("y", relKB(t, "y", [2]string{"z", "z"}))
	d.add("w", relKB(t, "w", [2]string{"v", "v"}))
	d.add("v", relKB(t, "v", [2]string{"z", "z"}))
	d.add("z", relKB(t, "z"))
	dm := d.mount(nil)
	l := lineageOf(t, dm, d.byName["top"], nil)
	want = [][2]any{{"w", 1}, {"x", 1}, {"y", 1}, {"v", 2}, {"z", 2}}
	if got := summary(l); !reflect.DeepEqual(got, want) {
		t.Fatalf("diamond: got %v want %v", got, want)
	}
	for _, a := range l {
		if a.Name == "z" && !reflect.DeepEqual(a.Parents, []string{"v", "x", "y"}) {
			t.Fatalf("z parents: %v", a.Parents)
		}
		if a.Name == "x" && len(a.Parents) != 0 {
			t.Fatalf("self is never a parent: %v", a.Parents)
		}
	}
}

// AC-lineage-search-2
func TestLineageEqualsClosure(t *testing.T) {
	t.Parallel()
	check := func(name string, m Mounts, k *KB) {
		env := RelationEnv{Mounts: m}
		v, err := ResolveRelations(env, k)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		l, err := Lineage(env, k)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var names []string
		for _, a := range l {
			names = append(names, a.Name)
		}
		want := append([]string{}, v.Closure...)
		sort.Strings(names)
		sort.Strings(want)
		if len(names) != len(want) || (len(want) > 0 && !reflect.DeepEqual(names, want)) {
			t.Fatalf("%s: lineage %v, closure %v", name, names, want)
		}
	}
	// chain
	f := newFleet()
	f.add("a", relKB(t, "a", [2]string{"b", "b"}))
	f.add("b", relKB(t, "b", [2]string{"c", "c"}))
	f.add("c", relKB(t, "c"))
	m := f.mount(nil)
	check("chain", m, f.byName["a"])
	// diamond
	d := newFleet()
	d.add("a", relKB(t, "a", [2]string{"b", "b"}, [2]string{"c", "c"}))
	d.add("b", relKB(t, "b", [2]string{"d", "d"}))
	d.add("c", relKB(t, "c", [2]string{"d", "d"}))
	d.add("d", relKB(t, "d"))
	check("diamond", d.mount(nil), d.byName["a"])
	// cycle through self, and one beside it
	c := newFleet()
	c.add("a", relKB(t, "a", [2]string{"b", "b"}, [2]string{"e", "e"}))
	c.add("b", relKB(t, "b", [2]string{"a", "a"}))
	c.add("e", relKB(t, "e", [2]string{"f", "f"}))
	c.add("f", relKB(t, "f", [2]string{"e", "e"}))
	cm := c.mount(nil)
	check("cycle", cm, c.byName["a"])
	check("cycle-beside", cm, c.byName["e"])
	// alias: a declares "old", renamed "new"
	al := newFleet()
	al.add("a", relKB(t, "a", [2]string{"old", "n"}))
	al.add("new", relKB(t, "n", [2]string{"z", "z"}))
	al.add("z", relKB(t, "z"))
	check("alias", al.mount(map[string]string{"old": "new"}), al.byName["a"])
	// remote mismatch
	r := newFleet()
	r.add("a", relKB(t, "a", [2]string{"b", "other"}))
	r.add("b", relKB(t, "b"))
	check("mismatch", r.mount(nil), r.byName["a"])
	// no mounts
	check("no-mounts", nil, f.byName["a"])
}

// AC-lineage-search-3
func TestLineageUnreadableEqualsAbsent(t *testing.T) {
	t.Parallel()
	build := func(withB bool) ([]Ancestor, error) {
		f := newFleet()
		f.add("c", relKB(t, "c", [2]string{"b", "b"}, [2]string{"d", "d"}))
		if withB {
			f.add("b", relKB(t, "b", [2]string{"a", "a"}))
		}
		f.add("a", relKB(t, "a"))
		f.add("d", relKB(t, "d", [2]string{"a", "a"}))
		m := f.mount(nil)
		readable := func(n string) bool { return n != "b" }
		return Lineage(RelationEnv{Mounts: m, Readable: readable}, f.byName["c"])
	}
	hidden, err := build(true)
	if err != nil {
		t.Fatal(err)
	}
	absent, err := build(false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hidden, absent) {
		t.Fatalf("unreadable differs from absent: %+v vs %+v", hidden, absent)
	}
	// a stays reachable through the readable d; b is never a parent of it.
	if got := summary(hidden); !reflect.DeepEqual(got, [][2]any{{"d", 1}, {"a", 2}}) {
		t.Fatalf("got %v", got)
	}
	for _, a := range hidden {
		if a.Name == "a" && !reflect.DeepEqual(a.Parents, []string{"d"}) {
			t.Fatalf("a parents: %v", a.Parents)
		}
	}
}

// AC-lineage-search-4
func TestLineageReadErrorIsAnError(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("a", relKB(t, "a", [2]string{"b", "b"}))
	f.add("b", relKB(t, "b", [2]string{"c", "c"}))
	f.add("c", relKB(t, "c"))
	m := f.mount(nil)
	c := f.byName["c"]
	c.NormalizedOrigin()
	if err := os.RemoveAll(filepath.Join(c.Root, ".git")); err != nil {
		t.Fatal(err)
	}
	l, err := Lineage(RelationEnv{Mounts: m}, f.byName["a"])
	if err == nil {
		t.Fatalf("expected an error, got %+v", l)
	}
	if l != nil {
		t.Fatalf("a partial list came back with the error: %+v", l)
	}
}

// midWalkEnv returns an env whose Readable behaves as plain until the walk of
// Lineage starts (after the calls ResolveRelations makes, counted by a dry
// run), then calls hook with the name asked.
func midWalkEnv(t *testing.T, f *relFleet, hook func(name string) bool) RelationEnv {
	t.Helper()
	m := f.mount(nil)
	calls := 0
	count := RelationEnv{Mounts: m, Readable: func(string) bool { calls++; return true }}
	if _, err := ResolveRelations(count, f.byName["a"]); err != nil {
		t.Fatal(err)
	}
	first := calls
	calls = 0
	return RelationEnv{Mounts: m, Readable: func(n string) bool {
		calls++
		if calls <= first {
			return true
		}
		return hook(n)
	}}
}

func chain4(t *testing.T) *relFleet {
	f := newFleet()
	f.add("a", relKB(t, "a", [2]string{"b", "b"}))
	f.add("b", relKB(t, "b", [2]string{"c", "c"}))
	f.add("c", relKB(t, "c", [2]string{"d", "d"}))
	f.add("d", relKB(t, "d"))
	for _, n := range []string{"b", "c", "d"} {
		f.byName[n].NormalizedOrigin()
	}
	return f
}

// AC-lineage-search-4
func TestLineageRelationsErrorInWalkIsAnError(t *testing.T) {
	t.Parallel()
	f := chain4(t)
	c := f.byName["c"]
	env := midWalkEnv(t, f, func(n string) bool {
		if n == "c" {
			// c's relations memo expires and git no longer answers; its origin
			// memo is still valid, so only Relations() of the walk fails.
			c.relMemo.mu.Lock()
			c.relMemo.checkedAt = time.Time{}
			c.relMemo.mu.Unlock()
			if err := os.RemoveAll(filepath.Join(c.Root, ".git")); err != nil {
				t.Error(err)
			}
		}
		return true
	})
	l, err := Lineage(env, f.byName["a"])
	if err == nil || l != nil {
		t.Fatalf("expected an error and no list, got %+v, %v", l, err)
	}
}

// AC-lineage-search-4
func TestLineageUnreachedClosureEntryIsAnError(t *testing.T) {
	t.Parallel()
	f := chain4(t)
	env := midWalkEnv(t, f, func(n string) bool { return n != "d" })
	l, err := Lineage(env, f.byName["a"])
	if err == nil || l != nil {
		t.Fatalf("expected an error and no list, got %+v, %v", l, err)
	}
	if !strings.Contains(err.Error(), "not reached by the walk") {
		t.Fatalf("unexpected error: %v", err)
	}
}
