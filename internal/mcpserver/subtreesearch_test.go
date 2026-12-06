package mcpserver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
)

// newTreeFixture mounts the KBs of names, each with origin
// git.example.com/org/<name>, declaring the `contains` and `depends_on`
// entries of the two maps (parent -> children names).
func newTreeFixture(t *testing.T, names []string, contains, deps map[string][]string) *relFixture {
	t.Helper()
	return newTreeFixtureWith(t, func() Deps { return Deps{BundleFS: fstest.MapFS{}} }, names, contains, deps)
}

// newTreeFixtureWith is newTreeFixture with the Deps of each KB (a backend).
func newTreeFixtureWith(t testing.TB, mk func() Deps, names []string, contains, deps map[string][]string) *relFixture {
	t.Helper()
	f := &relFixture{byName: map[string]*kb.KB{}, srv: map[string]*Server{}}
	for _, n := range names {
		k := kbtest.New(t)
		t.Cleanup(func() { waitReadRefresh(k) })
		k.AuthName = n
		relGit(t, k, "remote", "add", "origin", "https://git.example.com/org/"+n+".git")
		var b strings.Builder
		for _, key := range []struct {
			name string
			m    map[string][]string
		}{{"contains", contains}, {"depends_on", deps}} {
			if len(key.m[n]) == 0 {
				continue
			}
			b.WriteString(key.name + ":\n")
			for _, c := range key.m[n] {
				fmt.Fprintf(&b, "  - {name: %s, remote: git.example.com/org/%s}\n", c, c)
			}
		}
		if b.Len() > 0 {
			if err := os.WriteFile(filepath.Join(k.Root, kb.SettingsFile), []byte(b.String()), 0o644); err != nil {
				t.Fatal(err)
			}
			relGit(t, k, "add", kb.SettingsFile)
			relGit(t, k, "commit", "-q", "-m", "relations")
		}
		relGit(t, k, "update-ref", "refs/remotes/origin/main", "HEAD")
		relGit(t, k, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
		f.byName[n] = k
	}
	m := kb.NewMounts(f.byName, names, nil)
	for _, n := range names {
		f.byName[n].SetMounts(m)
		// Registering the tools is what gives a KB its search state.
		s := New("test")
		RegisterKBTools(s, f.byName[n], mk())
		f.srv[n] = s
	}
	return f
}

// subtreeRig is kb-a contains kb-b contains kb-c, and kb-a depends on kb-z.
func subtreeRig(t *testing.T) *relFixture {
	t.Helper()
	return newTreeFixture(t, []string{"kb-a", "kb-b", "kb-c", "kb-z"},
		map[string][]string{"kb-a": {"kb-b"}, "kb-b": {"kb-c"}},
		map[string][]string{"kb-a": {"kb-z"}})
}

func rd(n string) auth.Permission { return auth.Permission{KB: n} }
func oneMap(n string) auth.Permission {
	return auth.Permission{KB: n, Maps: []string{"ops"}}
}

// AC-subtree-search-7
func TestSubtreeForTable(t *testing.T) {
	f := subtreeRig(t)
	a := f.byName["kb-a"]
	cases := []struct {
		name       string
		ctx        context.Context
		searched   []string
		outOfScope []string
	}{
		{"admin", lineageAdmin(), []string{"kb-a", "kb-b", "kb-c"}, nil},
		{"reads all whole", principal(rd("kb-a"), rd("kb-b"), rd("kb-c"), rd("kb-z")), []string{"kb-a", "kb-b", "kb-c"}, nil},
		{"b by one map: searched, groups nothing", principal(rd("kb-a"), oneMap("kb-b"), rd("kb-c")), []string{"kb-a", "kb-b"}, nil},
		{"a by one map", principal(oneMap("kb-a"), rd("kb-b"), rd("kb-c")), []string{"kb-a"}, nil},
		{"no grant on b", principal(rd("kb-a"), rd("kb-c")), []string{"kb-a"}, nil},
		{"zero principal", context.Background(), []string{"kb-a"}, nil},
		{"routed set with c", withRoutedSet(lineageAdmin(), []string{"kb-a", "kb-b", "kb-c"}), []string{"kb-a", "kb-b", "kb-c"}, nil},
		{"routed set without c", withRoutedSet(lineageAdmin(), []string{"kb-a", "kb-b"}), []string{"kb-a", "kb-b"}, []string{"kb-c"}},
		{"routed set without b: the walk goes through it", withRoutedSet(lineageAdmin(), []string{"kb-a", "kb-c"}), []string{"kb-a", "kb-c"}, []string{"kb-b"}},
		{"routed set without c, no grant on c", withRoutedSet(principal(rd("kb-a"), rd("kb-b")), []string{"kb-a", "kb-b"}), []string{"kb-a", "kb-b"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := subtreeFor(tc.ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			want := lineagePlan{Searched: tc.searched, OutOfScope: tc.outOfScope}
			if want.OutOfScope == nil {
				want.OutOfScope = []string{}
			}
			p.Descendants = nil // checked by TestSearchSubtreeMergeOrder
			if !reflect.DeepEqual(p, want) {
				t.Fatalf("plan = %+v, want %+v", p, want)
			}
		})
	}
	// The unavailable case: a declaration that cannot be read is flagged, and
	// the named KB alone is searched.
	// (a fresh fixture: the declaration read above is memoized)
	broken := subtreeRig(t)
	relGit(t, broken.byName["kb-a"], "update-ref", "-d", "refs/remotes/origin/HEAD")
	p, err := subtreeFor(lineageAdmin(), broken.byName["kb-a"])
	if err != nil {
		t.Fatal(err)
	}
	if !p.Unavailable || !reflect.DeepEqual(p.Searched, []string{"kb-a"}) {
		t.Fatalf("unreadable declaration: %+v", p)
	}
}

// AC-subtree-search-8
func TestSubtreeForUnreadableEqualsAbsent(t *testing.T) {
	ctx := principal(rd("kb-a"), rd("kb-c"))
	names := []string{"kb-a", "kb-b", "kb-c"}
	unreadable := newTreeFixture(t, names, map[string][]string{"kb-a": {"kb-b"}, "kb-b": {"kb-c"}}, nil)
	notMounted := newTreeFixture(t, []string{"kb-a", "kb-c"}, map[string][]string{"kb-a": {"kb-b"}}, nil)
	notDeclared := newTreeFixture(t, names, nil, nil)
	var plans []lineagePlan
	for _, f := range []*relFixture{unreadable, notMounted, notDeclared} {
		p, err := subtreeFor(ctx, f.byName["kb-a"])
		if err != nil {
			t.Fatal(err)
		}
		plans = append(plans, p)
	}
	if !reflect.DeepEqual(plans[0], plans[1]) || !reflect.DeepEqual(plans[0], plans[2]) {
		t.Fatalf("plans differ: %+v", plans)
	}
	if want := []string{"kb-a"}; !reflect.DeepEqual(plans[0].Searched, want) || plans[0].Unavailable {
		t.Fatalf("plan = %+v", plans[0])
	}
}

// AC-subtree-search-9
func TestSubtreeForPartialReader(t *testing.T) {
	declared := subtreeRig(t)
	bare := newTreeFixture(t, []string{"kb-a", "kb-b", "kb-c", "kb-z"}, nil, nil)
	ctx := principal(oneMap("kb-a"), rd("kb-b"), rd("kb-c"))
	var plans []lineagePlan
	for _, f := range []*relFixture{declared, bare} {
		p, err := subtreeFor(ctx, f.byName["kb-a"])
		if err != nil {
			t.Fatal(err)
		}
		plans = append(plans, p)
	}
	if !reflect.DeepEqual(plans[0], plans[1]) {
		t.Fatalf("a KB read in part differs from one that groups nothing: %+v vs %+v", plans[0], plans[1])
	}
	if want := []string{"kb-a"}; !reflect.DeepEqual(plans[0].Searched, want) || plans[0].Unavailable || plans[0].Truncated {
		t.Fatalf("plan = %+v", plans[0])
	}
	// Even a declaration that cannot be read says nothing to this caller.
	relGit(t, declared.byName["kb-a"], "update-ref", "-d", "refs/remotes/origin/HEAD")
	if p, _ := subtreeFor(ctx, declared.byName["kb-a"]); !reflect.DeepEqual(p, plans[1]) {
		t.Fatalf("unreadable declaration leaks to a partial reader: %+v", p)
	}
	// kb-b read by one map: searched, its own children neither searched nor listed.
	f := subtreeRig(t)
	p, err := subtreeFor(principal(rd("kb-a"), oneMap("kb-b"), rd("kb-c")), f.byName["kb-a"])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"kb-a", "kb-b"}; !reflect.DeepEqual(p.Searched, want) || len(p.OutOfScope) != 0 {
		t.Fatalf("plan = %+v", p)
	}
	p, err = subtreeFor(withRoutedSet(principal(rd("kb-a"), oneMap("kb-b"), rd("kb-c")), []string{"kb-a", "kb-b"}), f.byName["kb-a"])
	if err != nil || len(p.OutOfScope) != 0 {
		t.Fatalf("a child's children listed: %+v, %v", p, err)
	}
}

// AC-subtree-search-10
func TestReachForOrderAndDedup(t *testing.T) {
	names := []string{"kb-m", "kb-anc", "kb-both", "kb-desc", "kb-x", "kb-top", "kb-deep"}
	f := newTreeFixture(t, names,
		map[string][]string{"kb-m": {"kb-x", "kb-both", "kb-desc"}, "kb-x": {"kb-deep"}},
		map[string][]string{"kb-m": {"kb-both", "kb-anc"}, "kb-anc": {"kb-top"}})
	m := f.byName["kb-m"]
	p, err := reachFor(lineageAdmin(), m, true, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"kb-m", "kb-anc", "kb-both", "kb-desc", "kb-x", "kb-top", "kb-deep"}
	if !reflect.DeepEqual(p.Searched, want) || p.Truncated || p.Unavailable {
		t.Fatalf("both: %+v", p)
	}
	// One side alone is the plan of that side.
	for _, c := range []struct {
		up, down bool
		want     []string
	}{
		{true, false, []string{"kb-m", "kb-anc", "kb-both", "kb-top"}},
		{false, true, []string{"kb-m", "kb-desc", "kb-both", "kb-x", "kb-deep"}},
	} {
		p, err := reachFor(lineageAdmin(), m, c.up, c.down)
		if err != nil {
			t.Fatal(err)
		}
		if len(c.want) == 5 {
			// descendants: distance then name
			c.want = []string{"kb-m", "kb-both", "kb-desc", "kb-x", "kb-deep"}
		}
		if !reflect.DeepEqual(p.Searched, c.want) {
			t.Fatalf("up=%v down=%v: %v, want %v", c.up, c.down, p.Searched, c.want)
		}
	}

	// The cap cuts the last of the order and flags it only when a KB the caller
	// may search was left out.
	n := lineageSearchMaxKBs + 4
	kids := make([]string, 0, n)
	all := []string{"kb-hub", "kb-up"}
	for i := 0; i < n; i++ {
		kids = append(kids, fmt.Sprintf("kb-c%02d", i))
	}
	all = append(all, kids...)
	big := newTreeFixture(t, all, map[string][]string{"kb-hub": kids}, map[string][]string{"kb-hub": {"kb-up"}})
	p, err = reachFor(lineageAdmin(), big.byName["kb-hub"], true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Truncated || len(p.Searched) != lineageSearchMaxKBs || p.Searched[1] != "kb-up" || p.Searched[lineageSearchMaxKBs-1] != "kb-c13" {
		t.Fatalf("cap: truncated=%v searched=%v", p.Truncated, p.Searched)
	}
	// Seen by a caller who reads only 5 of the children, nothing is cut and
	// nothing says that others exist.
	perms := []auth.Permission{rd("kb-hub"), rd("kb-up")}
	for _, c := range kids[:5] {
		perms = append(perms, rd(c))
	}
	p, err = reachFor(principal(perms...), big.byName["kb-hub"], true, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.Truncated || len(p.Searched) != 7 {
		t.Fatalf("partial roster: truncated=%v searched=%v", p.Truncated, p.Searched)
	}
}

func reachRig(t *testing.T) *relFixture {
	t.Helper()
	return newTreeFixture(t, []string{"kb-m", "kb-anc", "kb-top", "kb-x", "kb-deep"},
		map[string][]string{"kb-m": {"kb-x"}, "kb-x": {"kb-deep"}},
		map[string][]string{"kb-m": {"kb-anc"}, "kb-anc": {"kb-top"}})
}

// reachFor with both directions keeps the KBs of the side that could be read
// and sets Unavailable when the other side failed (and the same the other way).
func TestReachForKeepsTheHealthySide(t *testing.T) {
	// The descendants walk enters kb-x, whose declaration cannot be read; the
	// ancestors walk never does.
	f := reachRig(t)
	relGit(t, f.byName["kb-x"], "update-ref", "-d", "refs/remotes/origin/HEAD")
	p, err := reachFor(lineageAdmin(), f.byName["kb-m"], true, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"kb-m", "kb-anc", "kb-top"}; !reflect.DeepEqual(p.Searched, want) || !p.Unavailable {
		t.Fatalf("descendants broken: %+v", p)
	}
	// The ancestors walk enters kb-anc, whose relations cannot be read; the
	// descendants walk never does.
	f = reachRig(t)
	relGit(t, f.byName["kb-anc"], "update-ref", "-d", "refs/remotes/origin/HEAD")
	p, err = reachFor(lineageAdmin(), f.byName["kb-m"], true, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"kb-m", "kb-x", "kb-deep"}; !reflect.DeepEqual(p.Searched, want) || !p.Unavailable {
		t.Fatalf("ancestors broken: %+v", p)
	}
}

// reachFor with both directions names the out-of-scope KBs of both, sorted.
func TestReachForOutOfScopeUnion(t *testing.T) {
	f := reachRig(t)
	ctx := withRoutedSet(lineageAdmin(), []string{"kb-m", "kb-anc", "kb-x"})
	p, err := reachFor(ctx, f.byName["kb-m"], true, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"kb-deep", "kb-top"}; !reflect.DeepEqual(p.OutOfScope, want) {
		t.Fatalf("out of scope = %v, want %v", p.OutOfScope, want)
	}
	if want := []string{"kb-m", "kb-anc", "kb-x"}; !reflect.DeepEqual(p.Searched, want) {
		t.Fatalf("searched = %v, want %v", p.Searched, want)
	}
}
