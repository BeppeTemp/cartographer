package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// subtreeEnv is a workspace-scoped claude with one explicit binding of
// client-kb that opted into subtree; desc-kb and more-kb are mounted.
func subtreeEnv(t *testing.T) (*lineageEnv, string) {
	t.Helper()
	repo := cloneOf(t, "example.com/owner/worked-on")
	srv := newLineageServer(t, "client-kb", "desc-kb", "more-kb")
	srv.instructions = true
	srv.relations["client-kb"] = closureOf()
	srv.descendants = map[string]*contract.Descendants{"client-kb": {Names: []string{"desc-kb"}}}
	srv.noDesc = map[string]bool{}
	e := newLineageEnv(t, srv, claudeBound("client-kb"))
	e.cfg.Workspaces = map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: repo, KBs: []string{"client-kb"}, Subtree: true}}}
	if err := e.cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(e.dir, e.cfg); err != nil {
		t.Fatal(err)
	}
	return e, repo
}

func (e *lineageEnv) subtree() map[string][]string { return clientconfig.LoadDerived(e.dir).Subtree }

// AC-kb-reach-16 and AC-kb-reach-19: sync stores the descendants, the next
// bridge resolution reads them from the stored state with no server call, and
// no subtree KB is pulled, installed or named in the instructions.
func TestSyncStoresSubtreeAndPullsNothingOfIt(t *testing.T) {
	e, repo := subtreeEnv(t)
	out, _, err := e.syncOut(t, syncOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := e.subtree(); !reflect.DeepEqual(got, map[string][]string{"client-kb": {"desc-kb"}}) {
		t.Fatalf("stored subtree = %v", got)
	}
	if !strings.Contains(out, "read-only by subtree: desc-kb (from client-kb) in "+repo) {
		t.Errorf("no subtree line:\n%s", out)
	}
	if !strings.Contains(out, "1 KB(s) served read-only by subtree") {
		t.Errorf("no closing count:\n%s", out)
	}
	cfg, err := clientconfig.Load(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	pulls := e.srv.pulls["desc-kb"]
	if got := cfg.WorkspaceBindings("claude")[0].SubtreeKBs; !reflect.DeepEqual(got, []string{"desc-kb"}) {
		t.Errorf("effective SubtreeKBs = %v", got)
	}
	if e.srv.pulls["desc-kb"] != pulls {
		t.Error("reading the binding called the server")
	}
	if pulls != 0 || repoSkill(repo, "desc-kb") {
		t.Errorf("a subtree KB was pulled (%d) or installed (%v)", pulls, repoSkill(repo, "desc-kb"))
	}
	// The instructions never get a region or a section for it; since
	// compact-reach the one reach line may name it (an untracked file).
	in := readFileT(t, repo+"/CLAUDE.md") + readFileT(t, repo+"/AGENTS.md")
	if strings.Contains(in, "cartographer:kb:desc-kb") || strings.Contains(in, "desc-kb section") {
		t.Errorf("an instructions file carries a region of the subtree KB:\n%s", in)
	}
	if strings.Contains(in, "desc-kb") && !strings.Contains(in, `1 KB is readable here, read-only, with no routing paragraph: "desc-kb".`) {
		t.Errorf("the subtree KB is named outside the reach line:\n%s", in)
	}
}

// A hand-edited isolated binding that also says subtree seeds nothing: sync
// asks the server for no descendants and stores none.
func TestSyncIgnoresSubtreeOfAnIsolatedBinding(t *testing.T) {
	e, _ := subtreeEnv(t)
	e.cfg.Workspaces["claude"][0].Isolated = true
	if err := clientconfig.Save(e.dir, e.cfg); err != nil {
		t.Fatal(err)
	}
	if seeds := subtreeSeedsOf(e.cfg); len(seeds) != 0 {
		t.Fatalf("seeds = %v, want none", seeds)
	}
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := e.subtree(); len(got) != 0 {
		t.Fatalf("stored subtree = %v, want none", got)
	}
}

// AC-kb-reach-17: a descendant that appears later is printed and kept in
// last_change with via: subtree.
func TestSyncReportsNewSubtreeKB(t *testing.T) {
	e, repo := subtreeEnv(t)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	e.srv.set(func(s *lineageServer) {
		s.descendants["client-kb"] = &contract.Descendants{Names: []string{"desc-kb", "more-kb"}}
	})
	out, _, err := e.syncOut(t, syncOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "read-only by subtree: more-kb (from client-kb) in "+repo) || strings.Contains(out, "subtree: desc-kb") {
		t.Errorf("only the new descendant is announced:\n%s", out)
	}
	lc := clientconfig.LoadDerived(e.dir).LastChange
	want := clientconfig.DerivedChangeItem{KB: "more-kb", Path: repo, Via: clientconfig.LastChangeViaSubtree, From: "client-kb"}
	if lc == nil || !reflect.DeepEqual(lc.Added, []clientconfig.DerivedChangeItem{want}) {
		t.Fatalf("last_change = %+v", lc)
	}
}

// AC-kb-reach-18: a failed, unavailable or older-server answer keeps the stored
// entry and says so; only an answered empty list removes it.
func TestSyncSubtreeKeepsOnAbsenceAndRemovesOnEmpty(t *testing.T) {
	keep := map[string][]string{"client-kb": {"desc-kb"}}
	cases := []struct {
		name string
		set  func(*lineageServer)
		note string
	}{
		{"unavailable", func(s *lineageServer) { s.noDesc["client-kb"] = true }, "subtree of client-kb unavailable on the server"},
		{"field absent", func(s *lineageServer) { delete(s.descendants, "client-kb") }, ""},
		{"older server", func(s *lineageServer) { s.refuseDesc = true }, "server predates --subtree"},
		{"pull failed", func(s *lineageServer) { s.errKB["client-kb"] = true }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := subtreeEnv(t)
			if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
				t.Fatal(err)
			}
			e.srv.set(tc.set)
			_, stderr, _ := e.syncOut(t, syncOptions{})
			if got := e.subtree(); !reflect.DeepEqual(got, keep) {
				t.Errorf("stored subtree = %v, want it kept", got)
			}
			if tc.note != "" && strings.Count(stderr, tc.note) != 1 {
				t.Errorf("want the note %q once:\n%s", tc.note, stderr)
			}
		})
	}
	e, _ := subtreeEnv(t)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	e.srv.set(func(s *lineageServer) { s.descendants["client-kb"] = &contract.Descendants{Names: []string{}} })
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := e.subtree(); len(got) != 0 {
		t.Errorf("an answered empty list must remove the entry: %v", got)
	}
}

// computeSubtree treats what the server sends as untrusted.
func TestComputeSubtreeValidatesNames(t *testing.T) {
	cfg := &clientconfig.Config{KnownKBs: []string{"seed-kb", "ok-kb"}, Agents: []string{"claude"},
		Workspaces: map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: t.TempDir(), KBs: []string{"seed-kb"}, Subtree: true}}}}
	cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace)
	pre := &prefetched{cs: candidateSet{
		Named:       map[string][]contract.Artifact{"seed-kb": nil},
		Descendants: map[string]contract.Descendants{"seed-kb": {Names: []string{"../evil", "seed-kb", "unmounted-kb", "ok-kb", "ok-kb"}}},
	}, kbs: map[string]bool{"seed-kb": true}}
	var next clientconfig.DerivedState
	computeSubtree(cfg, pre, &next)
	if !reflect.DeepEqual(next.Subtree, map[string][]string{"seed-kb": {"ok-kb"}}) {
		t.Fatalf("subtree = %v", next.Subtree)
	}
}

// status lists the stored subtree of a workspace with the own KB it came from
// (`subtree` in the JSON), and the last change names it `subtree of <seed>`.
func TestStatusShowsSubtree(t *testing.T) {
	e, repo := subtreeEnv(t)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	var found map[string][]string
	for _, w := range workspaceStatuses(cfg, "claude", e.dir) {
		if w.Path == repo {
			found = w.Subtree
		}
	}
	if !reflect.DeepEqual(found, map[string][]string{"desc-kb": {"client-kb"}}) {
		t.Fatalf("status subtree = %v", found)
	}
	line := lastChangeLine(cfg.Derived().LastChange)
	if !strings.Contains(line, "+ desc-kb in "+repo+" (subtree of client-kb)") {
		t.Errorf("last change line = %q", line)
	}
}

// A seed the token no longer reads loses its stored entry; a seed whose pull
// merely failed keeps it (TestSyncSubtreeKeepsOnAbsenceAndRemovesOnEmpty).
func TestComputeSubtreeDropsTheEntryOfAnUnreadableSeed(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  string
		keep bool
	}{
		{"denied", "kb=seed-kb: sync_pull: forbidden: needs_whole_kb: scoped", false},
		{"not mounted for the token", "sync_pull (kb=seed-kb): unknown kb \"seed-kb\"", false},
		{"a broken call", "kb=seed-kb: sync_pull: connection reset", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &clientconfig.Config{KnownKBs: []string{"seed-kb", "ok-kb"}, Agents: []string{"claude"},
				Workspaces: map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: t.TempDir(), KBs: []string{"seed-kb"}, Subtree: true}}}}
			cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace)
			cfg.SetDerived(clientconfig.DerivedState{Subtree: map[string][]string{"seed-kb": {"ok-kb"}}})
			pre := &prefetched{failed: []kbPullFailure{{KB: "seed-kb", Err: errors.New(tc.err)}}, kbs: map[string]bool{"seed-kb": true}}
			var next clientconfig.DerivedState
			computeSubtree(cfg, pre, &next)
			if got := len(next.Subtree) > 0; got != tc.keep {
				t.Errorf("stored subtree = %v, want kept=%v", next.Subtree, tc.keep)
			}
		})
	}
}

// An older server that refuses the argument is told once even with nothing
// stored; a bare missing field with nothing stored says nothing.
func TestSyncSubtreeNotesTheRefusalOnlyWhereItMatters(t *testing.T) {
	const note = "server predates --subtree"
	e, _ := subtreeEnv(t)
	e.srv.set(func(s *lineageServer) { s.refuseDesc = true })
	_, stderr, _ := e.syncOut(t, syncOptions{})
	if strings.Count(stderr, note) != 1 {
		t.Errorf("want the note once with nothing stored:\n%s", stderr)
	}
	e, _ = subtreeEnv(t)
	e.srv.set(func(s *lineageServer) { delete(s.descendants, "client-kb") })
	_, stderr, _ = e.syncOut(t, syncOptions{})
	if strings.Contains(stderr, note) {
		t.Errorf("a missing field with nothing stored must not print the note:\n%s", stderr)
	}
}

// A subtree binding of a provider that derives nothing (its scope changed back
// after the bind) is told once: nothing fills it.
func TestSyncNotesASubtreeBindingOfAProviderThatDerivesNothing(t *testing.T) {
	e, _ := subtreeEnv(t)
	if err := e.cfg.SetWorkspaceScope("claude", clientconfig.ScopeProvider); err != nil {
		t.Fatal(err)
	}
	if e.cfg.DerivesBindings("claude") {
		t.Skip("claude derives bindings whatever its scope")
	}
	if err := clientconfig.Save(e.dir, e.cfg); err != nil {
		t.Fatal(err)
	}
	_, stderr, _ := e.syncOut(t, syncOptions{})
	if strings.Count(stderr, "filled only for providers that derive bindings") != 1 || !strings.Contains(stderr, "claude does not") {
		t.Errorf("want one note naming claude:\n%s", stderr)
	}
}

// The change record names the seed the descendant came from, not the
// descendant itself, whichever of the two sorts first.
func TestSubtreeChangeNamesTheSeed(t *testing.T) {
	ws := t.TempDir()
	cfg := &clientconfig.Config{KnownKBs: []string{"team-kb", "client-kb"}, Agents: []string{"claude"},
		Workspaces: map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: ws, KBs: []string{"team-kb"}, Subtree: true}}}}
	cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace)
	cfg.SetDerived(clientconfig.DerivedState{Subtree: map[string][]string{"team-kb": {"client-kb"}}})
	snap := bindingSnapshot(cfg, []string{"claude"})
	var got []clientconfig.DerivedChangeItem
	for it := range snap {
		if it.Via == clientconfig.LastChangeViaSubtree {
			got = append(got, it)
		}
	}
	if len(got) != 1 || got[0].KB != "client-kb" || got[0].From != "team-kb" {
		t.Fatalf("subtree changes = %+v, want client-kb from team-kb", got)
	}
}

// The older-server note is printed on the first sync only, until the server
// answers the argument again.
func TestSyncSubtreePredatesNoteIsSaidOnce(t *testing.T) {
	const note = "server predates --subtree"
	e, _ := subtreeEnv(t)
	e.srv.set(func(s *lineageServer) { s.refuseDesc = true })
	_, first, _ := e.syncOut(t, syncOptions{})
	_, second, _ := e.syncOut(t, syncOptions{})
	if strings.Count(first, note) != 1 || strings.Contains(second, note) {
		t.Errorf("first:\n%s\nsecond:\n%s", first, second)
	}
}

// A run that did not ask the server (no prefetch) neither says the older-server
// note nor counts as the server answering the argument: the remembered note
// stays; a seed answered with descendants is what clears it.
func TestComputeSubtreeAnsweredOnlyWhenTheServerAnswered(t *testing.T) {
	cfg := &clientconfig.Config{KnownKBs: []string{"seed-kb", "ok-kb"}, Agents: []string{"claude"},
		Workspaces: map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: t.TempDir(), KBs: []string{"seed-kb"}, Subtree: true}}}}
	cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace)
	var next clientconfig.DerivedState
	if n := computeSubtree(cfg, nil, &next); n.Answered || n.Predates {
		t.Errorf("a run that asked nothing: %+v", n)
	}
	pre := &prefetched{cs: candidateSet{
		Named:       map[string][]contract.Artifact{"seed-kb": nil},
		Descendants: map[string]contract.Descendants{"seed-kb": {Names: []string{"ok-kb"}}},
	}, kbs: map[string]bool{"seed-kb": true}}
	if n := computeSubtree(cfg, pre, &next); !n.Answered {
		t.Errorf("an answered seed: %+v", n)
	}
}
