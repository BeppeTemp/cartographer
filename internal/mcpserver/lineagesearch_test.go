package mcpserver

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// lineageRig is kb-c -> kb-b -> kb-a.
func lineageRig(t *testing.T) *relFixture {
	t.Helper()
	return newRelFixture(t, []string{"kb-a", "kb-b", "kb-c"}, map[string][][2]string{
		"kb-c": {{"kb-b", "kb-b"}},
		"kb-b": {{"kb-a", "kb-a"}},
	})
}

func lineageAdmin() context.Context {
	return auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "adm", Policy: auth.Policy{Admin: true}})
}

// AC-lineage-search-7
func TestLineageForTable(t *testing.T) {
	f := lineageRig(t)
	c := f.byName["kb-c"]
	rd := func(n string) auth.Permission { return auth.Permission{KB: n} }
	cases := []struct {
		name       string
		ctx        context.Context
		searched   []string
		outOfScope []string
	}{
		{"admin", lineageAdmin(), []string{"kb-c", "kb-b", "kb-a"}, nil},
		{"reads all whole", principal(rd("kb-a"), rd("kb-b"), rd("kb-c")), []string{"kb-c", "kb-b", "kb-a"}, nil},
		{"b by one map", principal(rd("kb-a"), auth.Permission{KB: "kb-b", Maps: []string{"ops"}}, rd("kb-c")), []string{"kb-c", "kb-b", "kb-a"}, nil},
		{"c and a, no grant on b", principal(rd("kb-a"), rd("kb-c")), []string{"kb-c"}, nil},
		{"c only", principal(rd("kb-c")), []string{"kb-c"}, nil},
		{"c by one map", principal(auth.Permission{KB: "kb-c", Maps: []string{"ops"}}, rd("kb-b"), rd("kb-a")), []string{"kb-c"}, nil},
		{"zero principal", context.Background(), []string{"kb-c"}, nil},
		{"routed set with a", withRoutedSet(lineageAdmin(), []string{"kb-c", "kb-b", "kb-a"}), []string{"kb-c", "kb-b", "kb-a"}, nil},
		{"routed set without a", withRoutedSet(lineageAdmin(), []string{"kb-c", "kb-b"}), []string{"kb-c", "kb-b"}, []string{"kb-a"}},
		{"routed set without a, no grant on a", withRoutedSet(principal(rd("kb-b"), rd("kb-c")), []string{"kb-c", "kb-b"}), []string{"kb-c", "kb-b"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := lineageFor(tc.ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			want := lineagePlan{Searched: tc.searched, OutOfScope: tc.outOfScope}
			if want.OutOfScope == nil {
				want.OutOfScope = []string{}
			}
			if !reflect.DeepEqual(p, want) {
				t.Fatalf("plan = %+v, want %+v", p, want)
			}
		})
	}
}

// AC-lineage-search-8
func TestLineageForUnreadableEqualsAbsent(t *testing.T) {
	ctx := principal(auth.Permission{KB: "kb-a"}, auth.Permission{KB: "kb-c"})
	unreadable := lineageRig(t) // kb-b mounted, the caller has no grant on it
	notMounted := newRelFixture(t, []string{"kb-a", "kb-c"}, map[string][][2]string{
		"kb-c": {{"kb-b", "kb-b"}},
	})
	notDeclared := newRelFixture(t, []string{"kb-a", "kb-b", "kb-c"}, nil)
	var plans []lineagePlan
	for _, f := range []*relFixture{unreadable, notMounted, notDeclared} {
		p, err := lineageFor(ctx, f.byName["kb-c"])
		if err != nil {
			t.Fatal(err)
		}
		plans = append(plans, p)
	}
	if !reflect.DeepEqual(plans[0], plans[1]) || !reflect.DeepEqual(plans[0], plans[2]) {
		t.Fatalf("plans differ: %+v", plans)
	}
}

// AC-lineage-search-9
func TestLineageForPartialReader(t *testing.T) {
	ctx := principal(auth.Permission{KB: "kb-c", Maps: []string{"ops"}}, auth.Permission{KB: "kb-b"}, auth.Permission{KB: "kb-a"})
	declares := lineageRig(t)
	nothing := newRelFixture(t, []string{"kb-a", "kb-b", "kb-c"}, nil)
	// A settings.yaml that does not read: the plan is the same.
	broken := lineageRig(t)
	relGit(t, broken.byName["kb-c"], "update-ref", "-d", "refs/remotes/origin/HEAD")
	var plans []lineagePlan
	for _, f := range []*relFixture{declares, nothing, broken} {
		p, err := lineageFor(ctx, f.byName["kb-c"])
		if err != nil {
			t.Fatal(err)
		}
		plans = append(plans, p)
	}
	if !reflect.DeepEqual(plans[0], plans[1]) || !reflect.DeepEqual(plans[0], plans[2]) {
		t.Fatalf("plans differ: %+v", plans)
	}
	if want := []string{"kb-c"}; !reflect.DeepEqual(plans[0].Searched, want) || plans[0].Unavailable {
		t.Fatalf("plan = %+v", plans[0])
	}
}

// A lineage that cannot be read is Unavailable, never an empty lineage alone;
// a cap leaves the farthest out; a bare KB with no mounts has itself only.
func TestLineageForUnavailableTruncatedAndNoMounts(t *testing.T) {
	f := lineageRig(t)
	relGit(t, f.byName["kb-c"], "update-ref", "-d", "refs/remotes/origin/HEAD")
	p, err := lineageFor(lineageAdmin(), f.byName["kb-c"])
	if err != nil {
		t.Fatal(err)
	}
	if !p.Unavailable || !reflect.DeepEqual(p.Searched, []string{"kb-c"}) {
		t.Fatalf("unreadable relations: %+v", p)
	}

	n := lineageSearchMaxKBs + 3
	names := make([]string, 0, n)
	deps := map[string][][2]string{}
	for i := 0; i < n; i++ {
		names = append(names, fmt.Sprintf("kb-%02d", i))
		if i > 0 {
			deps[names[i-1]] = [][2]string{{names[i], names[i]}}
		}
	}
	long := newRelFixture(t, names, deps)
	p, err = lineageFor(lineageAdmin(), long.byName["kb-00"])
	if err != nil {
		t.Fatal(err)
	}
	if !p.Truncated || len(p.Searched) != lineageSearchMaxKBs || p.Searched[lineageSearchMaxKBs-1] != fmt.Sprintf("kb-%02d", lineageSearchMaxKBs-1) {
		t.Fatalf("cap: truncated=%v searched=%v", p.Truncated, p.Searched)
	}

	// out_of_scope does not depend on where the cap falls: the last KB, past
	// the cap, is still named when the connection does not reach it.
	last := names[n-1]
	var set []string
	for _, nm := range names {
		if nm != last {
			set = append(set, nm)
		}
	}
	p, err = lineageFor(withRoutedSet(lineageAdmin(), set), long.byName["kb-00"])
	if err != nil {
		t.Fatal(err)
	}
	if !p.Truncated || len(p.Searched) != lineageSearchMaxKBs || !reflect.DeepEqual(p.OutOfScope, []string{last}) {
		t.Fatalf("past the cap: truncated=%v searched=%d out_of_scope=%v", p.Truncated, len(p.Searched), p.OutOfScope)
	}

	bare := newSearchPassRig(t).a
	bare.SetMounts(nil)
	bare.AuthName = "solo"
	p, err = lineageFor(lineageAdmin(), bare)
	if err != nil || p.Unavailable || !reflect.DeepEqual(p.Searched, []string{"solo"}) {
		t.Fatalf("no mounts: %+v %v", p, err)
	}
}

// AC-lineage-search-10
func TestLineageForNoGitPerCall(t *testing.T) {
	f := lineageRig(t)
	c := f.byName["kb-c"]
	if _, err := lineageFor(lineageAdmin(), c); err != nil {
		t.Fatal(err)
	}
	reads := kb.RelationsGitReads()
	for i := 0; i < 1000; i++ {
		if _, err := lineageFor(lineageAdmin(), c); err != nil {
			t.Fatal(err)
		}
	}
	if got := kb.RelationsGitReads(); got != reads {
		t.Fatalf("git reads moved from %d to %d within relationsMaxAge", reads, got)
	}
}
