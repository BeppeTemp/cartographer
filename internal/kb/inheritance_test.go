package kb

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// descentKB is relKB whose settings.yaml also carries `descent: <descent>`,
// committed and visible on the default branch.
func descentKB(t *testing.T, name, descent string, deps ...[2]string) *KB {
	t.Helper()
	k := relKB(t, name, deps...)
	var b strings.Builder
	if len(deps) > 0 {
		b.WriteString("depends_on:\n")
		for _, d := range deps {
			fmt.Fprintf(&b, "  - {name: %s, remote: git.example.com/org/%s}\n", d[0], d[1])
		}
	}
	fmt.Fprintf(&b, "descent: %s\n", descent)
	commitSettingsHere(t, k, b.String())
	gitHere(t, k.Root, "update-ref", "refs/remotes/origin/main", "HEAD")
	return k
}

func chainOf(t *testing.T, m Mounts, k *KB, readable func(string) bool) Chain {
	t.Helper()
	for _, n := range m.Names() { // a request reads an unreadable KB from memory
		if x, ok := m.Lookup(n); ok {
			x.WarmRelations()
			t.Cleanup(x.WaitRelationsRefresh) // none outlives the test's directory
		}
	}
	c, err := AncestorChain(ChainEnv{Mounts: m, Readable: readable}, k)
	if err != nil {
		t.Fatalf("AncestorChain: %v", err)
	}
	return c
}

func names(c Chain) []string { return append([]string{}, c.Visited()...) }

func readsOnlyNames(ns ...string) func(string) bool {
	return func(n string) bool {
		for _, x := range ns {
			if x == n {
				return true
			}
		}
		return false
	}
}

// AC-kb-inheritance-3
func TestChainOrderAndDominance(t *testing.T) {
	t.Parallel()
	// A line: c -> b -> a.
	f := newFleet()
	f.add("c", relKB(t, "c", [2]string{"b", "b"}))
	f.add("b", relKB(t, "b", [2]string{"a", "a"}))
	f.add("a", relKB(t, "a"))
	m := f.mount(nil)
	line := chainOf(t, m, f.byName["c"], nil)
	if got := names(line); !reflect.DeepEqual(got, []string{"b", "a"}) {
		t.Fatalf("line order: %v", got)
	}
	if !line.Dominates("c", "b") || !line.Dominates("c", "a") || !line.Dominates("b", "a") {
		t.Fatalf("a nearer KB must dominate the ones above it: %+v", line)
	}
	if line.Dominates("a", "b") || line.Dominates("b", "c") || line.Dominates("a", "a") {
		t.Fatalf("an ancestor never dominates a descendant: %+v", line)
	}

	// A diamond: top -> x, y; x -> z; y -> z. x and y are siblings.
	d := newFleet()
	d.add("top", relKB(t, "top", [2]string{"y", "y"}, [2]string{"x", "x"}))
	d.add("x", relKB(t, "x", [2]string{"z", "z"}))
	d.add("y", relKB(t, "y", [2]string{"z", "z"}))
	d.add("z", relKB(t, "z"))
	dc := chainOf(t, d.mount(nil), d.byName["top"], nil)
	if got := names(dc); !reflect.DeepEqual(got, []string{"x", "y", "z"}) {
		t.Fatalf("diamond order: %v", got)
	}
	if e, _ := dc.Entry("z"); !reflect.DeepEqual(e.Parents, []string{"x", "y"}) || e.Depth != 2 {
		t.Fatalf("z: %+v", e)
	}
	if dc.Dominates("x", "y") || dc.Dominates("y", "x") {
		t.Fatalf("siblings must not dominate each other")
	}
	if !dc.Dominates("x", "z") || !dc.Dominates("y", "z") || !dc.Dominates("top", "x") || dc.Dominates("z", "x") {
		t.Fatalf("diamond dominance: %+v", dc)
	}
	if dc.Dominates("x", "ghost") || dc.Dominates("ghost", "z") {
		t.Fatalf("a name outside the chain dominates nothing")
	}

	// A cycle: p -> q -> p ends, with no loop.
	cy := newFleet()
	cy.add("p", relKB(t, "p", [2]string{"q", "q"}))
	cy.add("q", relKB(t, "q", [2]string{"p", "p"}))
	cc := chainOf(t, cy.mount(nil), cy.byName["p"], nil)
	var wantCycle []string
	for _, a := range lineageOf(t, cy.mount(nil), cy.byName["p"], nil) {
		wantCycle = append(wantCycle, a.Name)
	}
	if got := names(cc); !reflect.DeepEqual(got, append([]string{}, wantCycle...)) && len(got)+len(wantCycle) > 0 {
		t.Fatalf("cycle: chain %v, lineage %v", got, wantCycle)
	}
}

// AC-kb-inheritance-4
func TestChainFullEqualsClosure(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-c", relKB(t, "kb-c", [2]string{"kb-b", "kb-b"}))
	f.add("kb-b", relKB(t, "kb-b", [2]string{"kb-a", "kb-a"}))
	f.add("kb-a", relKB(t, "kb-a"))
	m := f.mount(nil)
	for who, readable := range map[string]func(string) bool{
		"admin":       nil,
		"all":         readsOnlyNames("kb-a", "kb-b", "kb-c"),
		"child only":  readsOnlyNames("kb-c"),
		"no relation": readsOnlyNames("kb-c", "kb-a"),
	} {
		v := resolve(t, m, f.byName["kb-c"], readable)
		var full []string
		for _, e := range chainOf(t, m, f.byName["kb-c"], readable).Ancestors {
			if e.Mode == ModeFull {
				full = append(full, e.Name)
			}
		}
		want := append([]string{}, v.Closure...)
		sort.Strings(full)
		sort.Strings(want)
		if len(full) != len(want) || (len(want) > 0 && !reflect.DeepEqual(full, want)) {
			t.Errorf("%s: full %v, closure %v", who, full, want)
		}
	}
}

// AC-kb-inheritance-5
func TestChainUnreadableNotProjectedEqualsAbsent(t *testing.T) {
	t.Parallel()
	build := func(withA, projectedC bool) []byte {
		f := newFleet()
		f.add("kb-self", relKB(t, "kb-self", [2]string{"kb-b", "kb-b"}))
		f.add("kb-b", relKB(t, "kb-b", [2]string{"kb-a", "kb-a"}))
		if withA {
			if projectedC {
				f.add("kb-a", descentKB(t, "kb-a", "full", [2]string{"kb-c", "kb-c"}))
				f.add("kb-c", descentKB(t, "kb-c", "projected"))
			} else {
				f.add("kb-a", descentKB(t, "kb-a", "full"))
			}
		}
		m := f.mount(nil)
		c := chainOf(t, m, f.byName["kb-self"], readsOnlyNames("kb-self", "kb-b"))
		out, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	absent := build(false, false)
	if present := build(true, false); string(present) != string(absent) {
		t.Fatalf("an unreadable full KB shows: %s vs %s", present, absent)
	}
	if above := build(true, true); string(above) != string(absent) {
		t.Fatalf("a projected KB above an unreadable full one shows: %s vs %s", above, absent)
	}
}

// AC-kb-inheritance-6
func TestChainProjection(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-self", relKB(t, "kb-self", [2]string{"kb-b", "kb-b"}))
	f.add("kb-b", relKB(t, "kb-b", [2]string{"kb-a", "kb-a"}))
	f.add("kb-a", descentKB(t, "kb-a", "projected", [2]string{"kb-c", "kb-c"}))
	f.add("kb-c", descentKB(t, "kb-c", "full"))
	m := f.mount(nil)
	c := chainOf(t, m, f.byName["kb-self"], readsOnlyNames("kb-self", "kb-b", "kb-c"))
	modes := map[string]Mode{}
	for _, e := range c.Ancestors {
		modes[e.Name] = e.Mode
	}
	want := map[string]Mode{"kb-b": ModeFull, "kb-a": ModeProjected, "kb-c": ModeProjected}
	if !reflect.DeepEqual(modes, want) {
		t.Fatalf("modes: %v, want %v", modes, want)
	}
	if got := names(c); !reflect.DeepEqual(got, []string{"kb-b", "kb-a", "kb-c"}) {
		t.Fatalf("order: %v", got)
	}
	if e, _ := c.Entry("kb-c"); e.Depth != 3 || !reflect.DeepEqual(e.Parents, []string{"kb-a"}) {
		t.Fatalf("kb-c: %+v", e)
	}
	// An unreadable KB above a projected one that does not project stays out.
	f2 := newFleet()
	f2.add("kb-self", relKB(t, "kb-self", [2]string{"kb-a", "kb-a"}))
	f2.add("kb-a", descentKB(t, "kb-a", "projected", [2]string{"kb-c", "kb-c"}))
	f2.add("kb-c", descentKB(t, "kb-c", "full"))
	c2 := chainOf(t, f2.mount(nil), f2.byName["kb-self"], readsOnlyNames("kb-self"))
	if got := names(c2); !reflect.DeepEqual(got, []string{"kb-a"}) {
		t.Fatalf("kb-c is unreadable and consented to nothing: %v", got)
	}

	// A git failure reading the descent of a KB the caller cannot read leaves
	// that KB out: it is not told (AC-kb-inheritance-5's rule).
	boom := errors.New("git did not answer")
	c3, err := AncestorChain(ChainEnv{Mounts: m, Readable: readsOnlyNames("kb-self", "kb-b"),
		DescentOf: func(*KB) (Descent, error) { return "", boom }}, f.byName["kb-self"])
	if err != nil || !reflect.DeepEqual(names(c3), []string{"kb-b"}) {
		t.Fatalf("an unreadable KB whose descent fails: %v, %v", names(c3), err)
	}
	// A KB the caller reads that fails is an error, never an empty chain.
	f.byName["kb-b"].forgetRelationsValidation() // the memo would answer without git
	if err := os.Rename(filepath.Join(f.byName["kb-b"].Root, ".git"), filepath.Join(f.byName["kb-b"].Root, ".git-away")); err != nil {
		t.Fatal(err)
	}
	if got, err := AncestorChain(ChainEnv{Mounts: m, Readable: readsOnlyNames("kb-self", "kb-b")}, f.byName["kb-self"]); err == nil {
		t.Fatalf("a broken repository of a readable KB was read as a chain: %v", got)
	}
}

// An unreadable ancestor whose git does not answer, or that has no origin HEAD
// yet, gives the chain of the ancestor absent (a review finding on the chain).
func TestChainUnreadableFailureIsAbsent(t *testing.T) {
	t.Parallel()
	build := func(mode string) []byte {
		f := newFleet()
		f.add("kb-self", relKB(t, "kb-self", [2]string{"kb-b", "kb-b"}))
		f.add("kb-b", relKB(t, "kb-b", [2]string{"kb-a", "kb-a"}))
		if mode != "absent" {
			a := descentKB(t, "kb-a", "projected")
			f.add("kb-a", a)
			switch mode {
			case "no-origin-head":
				gitHere(t, a.Root, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
			case "broken":
				if err := os.Rename(filepath.Join(a.Root, ".git"), filepath.Join(a.Root, ".git-away")); err != nil {
					t.Fatal(err)
				}
			}
		}
		m := f.mount(nil)
		c, err := AncestorChain(ChainEnv{Mounts: m, Readable: readsOnlyNames("kb-self", "kb-b")}, f.byName["kb-self"])
		if err != nil {
			t.Fatalf("%s: an unreadable KB's failure reached the caller: %v", mode, err)
		}
		out, _ := json.Marshal(c)
		return out
	}
	absent := build("absent")
	for _, mode := range []string{"no-origin-head", "broken"} {
		if got := build(mode); string(got) != string(absent) {
			t.Errorf("%s: %s, absent: %s", mode, got, absent)
		}
	}
}

// chainWithoutGit runs AncestorChain with every git read of the KBs in held
// blocked (their memo mutex is held): a request that reads any of them, however
// it is memoized, hangs, and the test fails on the timeout.
func chainWithoutGit(t *testing.T, env ChainEnv, self *KB, held ...*KB) (Chain, error) {
	t.Helper()
	for _, k := range held {
		k.relMemo.mu.Lock()
	}
	defer func() {
		for _, k := range held {
			k.relMemo.mu.Unlock()
		}
	}()
	type res struct {
		c   Chain
		err error
	}
	done := make(chan res, 1)
	go func() {
		c, err := AncestorChain(env, self)
		done <- res{c, err}
	}()
	select {
	case r := <-done:
		return r.c, r.err
	case <-time.After(5 * time.Second):
		t.Fatal("the request path waited for a git read of a KB the caller cannot read")
		return Chain{}, nil
	}
}

// For a KB the caller cannot read the request path decides from memory: no git
// read, warm or cold. A warm projected KB is projected; a cold one does not
// consent for that request.
func TestChainUnreadableDecidedFromMemory(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-self", relKB(t, "kb-self", [2]string{"kb-a", "kb-a"}))
	a := descentKB(t, "kb-a", "projected")
	f.add("kb-a", a)
	env := ChainEnv{Mounts: f.mount(nil), Readable: readsOnlyNames("kb-self")}
	f.warm()
	t.Cleanup(a.WaitRelationsRefresh)
	if !env.candidate(env.Readable)("kb-a") {
		t.Fatal("candidate decides from the name alone")
	}
	// Warm: projected.
	c, err := chainWithoutGit(t, env, f.byName["kb-self"], a)
	if err != nil || !reflect.DeepEqual(names(c), []string{"kb-a"}) {
		t.Fatalf("warm: %v, %v", names(c), err)
	}
	// Cold: nothing in memory, so no consent for this request, and no error.
	a.relSnap.mu.Lock()
	a.relSnap.haveRead, a.relSnap.haveOrigin = false, false
	a.relSnap.mu.Unlock()
	c, err = chainWithoutGit(t, env, f.byName["kb-self"], a)
	if err != nil || len(c.Ancestors) != 0 {
		t.Fatalf("cold: %v, %v", names(c), err)
	}
}

// A KB with a snapshot is projected whatever the age of the snapshot: age only
// starts a refresh, it never makes the KB unknown.
func TestChainUnreadableOldSnapshotStillProjects(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-self", relKB(t, "kb-self", [2]string{"kb-a", "kb-a"}))
	a := descentKB(t, "kb-a", "projected")
	f.add("kb-a", a)
	env := ChainEnv{Mounts: f.mount(nil), Readable: readsOnlyNames("kb-self")}
	f.warm()
	t.Cleanup(a.WaitRelationsRefresh)
	old := time.Now().Add(-time.Hour)
	a.relSnap.mu.Lock()
	a.relSnap.readAt, a.relSnap.originAt = old, old
	a.relSnap.mu.Unlock()
	for i := 0; i < 2; i++ {
		c, err := chainWithoutGit(t, env, f.byName["kb-self"], a)
		if err != nil || !reflect.DeepEqual(names(c), []string{"kb-a"}) {
			t.Fatalf("round %d: %v, %v", i, names(c), err)
		}
	}
}

// A descent revoked by a write is honoured by the very next request: the write
// refreshes the snapshot, the caller who names the KB never does.
func TestChainUnreadableRevokedDescentIsHonouredAfterTheWrite(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-self", relKB(t, "kb-self", [2]string{"kb-a", "kb-a"}))
	a := descentKB(t, "kb-a", "projected")
	f.add("kb-a", a)
	env := ChainEnv{Mounts: f.mount(nil), Readable: readsOnlyNames("kb-self")}
	f.warm()
	t.Cleanup(a.WaitRelationsRefresh)
	if c, err := AncestorChain(env, f.byName["kb-self"]); err != nil || len(c.Ancestors) != 1 {
		t.Fatalf("before: %v, %v", names(c), err)
	}
	commitSettingsHere(t, a, "descent: full\n")
	gitHere(t, a.Root, "update-ref", "refs/remotes/origin/main", "HEAD")
	if err := a.WithGitLock(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	c, err := chainWithoutGit(t, env, f.byName["kb-self"], a)
	if err != nil || len(c.Ancestors) != 0 {
		t.Fatalf("after the write: %v, %v", names(c), err)
	}
}

// A KB the caller cannot read whose git stops answering keeps its last good
// snapshot through one failed read, and is left out, with no error, after
// relationsSnapFailures consecutive ones.
func TestChainUnreadableBrokenIsLeftOut(t *testing.T) {
	t.Parallel()
	f := newFleet()
	f.add("kb-self", relKB(t, "kb-self", [2]string{"kb-a", "kb-a"}))
	a := descentKB(t, "kb-a", "projected")
	f.add("kb-a", a)
	env := ChainEnv{Mounts: f.mount(nil), Readable: readsOnlyNames("kb-self")}
	f.warm()
	t.Cleanup(a.WaitRelationsRefresh)
	if err := os.Rename(filepath.Join(a.Root, ".git"), filepath.Join(a.Root, ".git-away")); err != nil {
		t.Fatal(err)
	}
	// First failure, on the writer's path: the last good snapshot stands.
	if err := a.WithGitLock(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	c, err := AncestorChain(env, f.byName["kb-self"])
	if err != nil || !reflect.DeepEqual(names(c), []string{"kb-a"}) {
		t.Fatalf("one failure: %v, %v", names(c), err)
	}
	// Second one, on the refresh the age of the snapshot starts.
	a.relSnap.mu.Lock()
	old := time.Now().Add(-time.Hour)
	a.relSnap.readAt, a.relSnap.originAt = old, old
	a.relSnap.readFailAt, a.relSnap.originFailAt = old, old // the next failure is a new one
	a.relSnap.mu.Unlock()
	if _, err := AncestorChain(env, f.byName["kb-self"]); err != nil {
		t.Fatal(err)
	}
	a.WaitRelationsRefresh()
	c, err = AncestorChain(env, f.byName["kb-self"])
	if err != nil || len(c.Ancestors) != 0 {
		t.Fatalf("two failures: %v, %v", names(c), err)
	}
}
