package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func descendantsOf(t *testing.T, m Mounts, k *KB, readable, expand func(string) bool) []Descendant {
	t.Helper()
	l, err := Descendants(DescendantEnv{RelationEnv: RelationEnv{Mounts: m, Readable: readable}, Expand: expand}, k)
	if err != nil {
		t.Fatalf("Descendants: %v", err)
	}
	return l
}

func descSummary(l []Descendant) [][2]any {
	out := [][2]any{}
	for _, d := range l {
		out = append(out, [2]any{d.Name, d.Depth})
	}
	return out
}

func con(t *testing.T, name string, children ...string) *KB {
	t.Helper()
	var items [][2]string
	for _, c := range children {
		items = append(items, [2]string{c, c})
	}
	return conKB(t, name, items)
}

// AC-subtree-search-1
func TestDescendantsDistanceOrder(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-a", con(t, "kb-a", "kb-c", "kb-b"))
	f.add("kb-b", con(t, "kb-b", "kb-d"))
	f.add("kb-c", con(t, "kb-c"))
	f.add("kb-d", con(t, "kb-d"))
	m := f.mount(nil)
	got := descSummary(descendantsOf(t, m, f.byName["kb-a"], nil, nil))
	want := [][2]any{{"kb-b", 1}, {"kb-c", 1}, {"kb-d", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tree: got %v want %v", got, want)
	}

	// Diamond with a shortcut: top groups y, x, w; x and y group z; w groups v, v groups z.
	d := newFleet()
	d.add("top", con(t, "top", "y", "x", "w"))
	d.add("x", con(t, "x", "z"))
	d.add("y", con(t, "y", "z"))
	d.add("w", con(t, "w", "v"))
	d.add("v", con(t, "v", "z"))
	d.add("z", con(t, "z"))
	got = descSummary(descendantsOf(t, d.mount(nil), d.byName["top"], nil, nil))
	want = [][2]any{{"w", 1}, {"x", 1}, {"y", 1}, {"v", 2}, {"z", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diamond: got %v want %v", got, want)
	}
}

// AC-subtree-search-2
func TestDescendantsCycleEnteredOnce(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-a", con(t, "kb-a", "kb-b", "kb-a"))
	f.add("kb-b", con(t, "kb-b", "kb-a", "kb-b", "kb-c"))
	f.add("kb-c", con(t, "kb-c", "kb-b"))
	m := f.mount(nil)
	got := descSummary(descendantsOf(t, m, f.byName["kb-a"], nil, nil))
	want := [][2]any{{"kb-b", 1}, {"kb-c", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cycle: got %v want %v", got, want)
	}
}

// AC-subtree-search-3
func TestDescendantsUnreadableEqualsAbsent(t *testing.T) {
	t.Parallel()
	build := func(withB bool) []Descendant {
		f := newFleet()
		f.add("kb-a", con(t, "kb-a", "kb-b", "kb-d"))
		if withB {
			f.add("kb-b", con(t, "kb-b", "kb-c"))
		}
		f.add("kb-c", con(t, "kb-c"))
		f.add("kb-d", con(t, "kb-d", "kb-c"))
		readable := func(n string) bool { return n != "kb-b" }
		return descendantsOf(t, f.mount(nil), f.byName["kb-a"], readable, nil)
	}
	hidden, absent := build(true), build(false)
	if !reflect.DeepEqual(hidden, absent) {
		t.Fatalf("unreadable differs from absent: %+v vs %+v", hidden, absent)
	}
	for _, d := range hidden {
		if d.Name == "kb-b" {
			t.Fatalf("unreadable kb-b listed: %+v", hidden)
		}
	}
	// kb-c stays reachable through the readable kb-d, at distance 2.
	if got := descSummary(hidden); !reflect.DeepEqual(got, [][2]any{{"kb-d", 1}, {"kb-c", 2}}) {
		t.Fatalf("got %v", got)
	}
}

// AC-subtree-search-4
func TestDescendantsExpandGate(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-a", con(t, "kb-a", "kb-b"))
	f.add("kb-b", con(t, "kb-b", "kb-c"))
	f.add("kb-c", con(t, "kb-c"))
	m := f.mount(nil)
	got := descSummary(descendantsOf(t, m, f.byName["kb-a"], nil, func(n string) bool { return n != "kb-b" }))
	if want := [][2]any{{"kb-b", 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("node gate: got %v want %v", got, want)
	}
	got = descSummary(descendantsOf(t, m, f.byName["kb-a"], nil, func(n string) bool { return n != "kb-a" }))
	if len(got) != 0 {
		t.Fatalf("self gate: got %v", got)
	}
}

// AC-subtree-search-5
func TestDescendantsReadErrorIsAnError(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-a", con(t, "kb-a", "kb-b"))
	f.add("kb-b", con(t, "kb-b", "kb-c"))
	f.add("kb-c", con(t, "kb-c"))
	m := f.mount(nil)
	b := f.byName["kb-b"]
	b.NormalizedOrigin()
	if _, err := b.Contains(); err != nil {
		t.Fatal(err)
	}
	// kb-b's declaration memo expires and git no longer answers.
	b.relMemo.mu.Lock()
	b.relMemo.checkedAt = time.Time{}
	b.relMemo.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(b.Root, ".git")); err != nil {
		t.Fatal(err)
	}
	l, err := Descendants(DescendantEnv{RelationEnv: RelationEnv{Mounts: m}}, f.byName["kb-a"])
	if err == nil || l != nil {
		t.Fatalf("expected an error and no list, got %+v, %v", l, err)
	}
}

// AC-subtree-search-6
func TestDescendantsNoGitPerCall(t *testing.T) {
	// Not parallel: it reads the process-wide git read counter.
	old := relationsMaxAge
	relationsMaxAge = time.Hour
	t.Cleanup(func() { relationsMaxAge = old })
	f := newFleet()
	f.add("kb-a", con(t, "kb-a", "kb-b"))
	f.add("kb-b", con(t, "kb-b", "kb-c"))
	f.add("kb-c", con(t, "kb-c"))
	m := f.mount(nil)
	env := DescendantEnv{RelationEnv: RelationEnv{Mounts: m}}
	if _, err := Descendants(env, f.byName["kb-a"]); err != nil {
		t.Fatal(err)
	}
	reads := RelationsGitReads()
	for i := 0; i < 1000; i++ {
		if _, err := Descendants(env, f.byName["kb-a"]); err != nil {
			t.Fatal(err)
		}
	}
	if got := RelationsGitReads(); got != reads {
		t.Fatalf("git reads moved from %d to %d", reads, got)
	}
}

// The walk stops at the same cap as the lint walk.
func TestDescendantsCappedLikeTheLintWalk(t *testing.T) {
	t.Parallel()
	f := newFleet()
	var kids []string
	for i := 0; i < relationNodeCap+5; i++ {
		c := fmt.Sprintf("kb-%03d", i)
		kids = append(kids, c)
		f.add(c, con(t, c))
	}
	f.add("top", con(t, "top", kids...))
	got := descendantsOf(t, f.mount(nil), f.byName["top"], nil, nil)
	if len(got) != relationNodeCap {
		t.Fatalf("len = %d, want %d", len(got), relationNodeCap)
	}
}

// #2754: a contained KB that cannot be read is left out, with nothing under it;
// its healthy siblings and theirs stay.
func TestDescendantsSkipsAChildThatCannotBeRead(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("top", con(t, "top", "good", "bad"))
	f.add("good", con(t, "good", "leaf"))
	f.add("leaf", con(t, "leaf"))
	f.add("bad", con(t, "bad", "under"))
	f.add("under", con(t, "under"))
	bad := f.byName["bad"].Root
	if err := os.Rename(filepath.Join(bad, ".git"), filepath.Join(bad, ".git-away")); err != nil {
		t.Fatal(err)
	}
	got := descSummary(descendantsOf(t, f.mount(nil), f.byName["top"], nil, nil))
	want := [][2]any{{"good", 1}, {"leaf", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
