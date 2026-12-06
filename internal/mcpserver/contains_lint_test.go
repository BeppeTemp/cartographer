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
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// commitContains appends a `contains` list (names, each also its repo) to the
// committed settings.yaml of name and moves the default branch to it.
func (f *relFixture) commitContains(t *testing.T, name string, names ...string) {
	t.Helper()
	k := f.byName[name]
	p := filepath.Join(k.Root, kb.SettingsFile)
	text, _ := os.ReadFile(p)
	b := string(text) + "contains:\n"
	for _, n := range names {
		b += "  - {name: " + n + ", remote: git.example.com/org/" + n + "}\n"
	}
	if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	relGit(t, k, "add", kb.SettingsFile)
	relGit(t, k, "commit", "-q", "-m", "contains")
	relGit(t, k, "update-ref", "refs/remotes/origin/main", "HEAD")
}

func (f *relFixture) containsCycleCount(t *testing.T, ctx context.Context, name string) int {
	t.Helper()
	text, isErr := callJSON(t, f.srv[name], ctx, "lint", `{}`)
	if isErr {
		t.Fatalf("lint: %s", text)
	}
	var out struct {
		CountsByCheck map[string]int `json:"counts_by_check"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out.CountsByCheck["kb_contains_cycle"]
}

// AC-kb-contains-7: a contains cycle a -> b -> c -> a is shown only to a caller
// who reads every KB on the path.
func TestContainsCycleHiddenFromACallerMissingAMember(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"a-kb", "b-kb", "c-kb"}, nil)
	f.commitContains(t, "a-kb", "b-kb")
	f.commitContains(t, "b-kb", "c-kb")
	f.commitContains(t, "c-kb", "a-kb")
	for who, tc := range map[string]struct {
		ctx  context.Context
		want int
	}{
		"reads a and b only": {readsOnly("a-kb", "b-kb"), 0},
		"reads a and c only": {readsOnly("a-kb", "c-kb"), 0},
		"reads all three":    {readsOnly("a-kb", "b-kb", "c-kb"), 1},
	} {
		if got := f.containsCycleCount(t, tc.ctx, "a-kb"); got != tc.want {
			t.Errorf("%s: kb_contains_cycle = %d, want %d", who, got, tc.want)
		}
	}
}

// AC-kb-contains-7: the finding blocks no write, enters no gate, repair or
// history, and a KB under two parents or a contained KB nobody mounts has none.
func TestContainsCycleStaysOutOfGatesAndHistory(t *testing.T) {
	t.Parallel()
	f := newRelFixture(t, []string{"a-kb", "b-kb", "p-kb", "q-kb"}, nil)
	f.commitContains(t, "a-kb", "b-kb")
	f.commitContains(t, "b-kb", "a-kb")
	f.commitContains(t, "p-kb", "a-kb", "unmounted-kb") // a-kb sits under two parents
	f.commitContains(t, "q-kb", "a-kb")
	admin := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "adm", Policy: auth.Policy{Admin: true}})
	if got := f.containsCycleCount(t, admin, "a-kb"); got != 1 {
		t.Fatalf("the cycle must be shown, got %d", got)
	}
	if got := f.containsCycleCount(t, admin, "p-kb"); got != 0 {
		t.Errorf("a KB under two parents and an unmounted child is no finding, got %d", got)
	}
	srv, c := f.srv["a-kb"], f.byName["a-kb"]
	if text, isErr := callJSON(t, srv, admin, "concept_write",
		`{"id":"notes/first","frontmatter":{"type":"Note","title":"First"},"body":"A note.\n"}`); isErr {
		t.Fatalf("a write is refused while a contains finding exists: %s", text)
	}
	for _, tool := range []string{"gate_check", "commit_gate"} {
		if text, _ := callJSON(t, srv, admin, tool, `{}`); strings.Contains(text, "kb_contains") {
			t.Errorf("%s carries a contains finding: %s", tool, text)
		}
	}
	if text, _ := callJSON(t, srv, admin, "kb_repair", `{"check":"*"}`); strings.Contains(text, "kb_contains") {
		t.Errorf("kb_repair lists a contains finding: %s", text)
	}
	all, err := srv.conformance.lintFindings(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range all {
		if fd.Check == "kb_contains_cycle" {
			t.Errorf("the cached run, history and nudge carry %+v", fd)
		}
	}
	if conformanceChecks["kb_contains_cycle"] {
		t.Error("kb_contains_cycle counts as conformance debt")
	}
}

// AC-kb-contains-8: contains is no part of what a client binds from: sync_pull's
// relations are byte-identical with and without a declaration.
func TestSyncPullRelationsIgnoreContains(t *testing.T) {
	t.Parallel()
	deps := map[string][][2]string{"client-kb-1": {{"core-kb", "core-kb"}}}
	plain := newRelFixture(t, []string{"client-kb-1", "core-kb", "other-kb"}, deps)
	grouped := newRelFixture(t, []string{"client-kb-1", "core-kb", "other-kb"}, deps)
	grouped.commitContains(t, "client-kb-1", "other-kb", "core-kb", "gone-kb")
	ctx := readsOnly("client-kb-1", "core-kb", "other-kb")
	a, text, isErr := plain.pullRelations(t, ctx, "client-kb-1")
	if isErr {
		t.Fatal(text)
	}
	b, text, isErr := grouped.pullRelations(t, ctx, "client-kb-1")
	if isErr {
		t.Fatal(text)
	}
	if string(a) != string(b) {
		t.Errorf("contains changed sync_pull's relations:\n%s\n%s", a, b)
	}
	if strings.Contains(string(b), "other-kb") || strings.Contains(string(b), "gone-kb") {
		t.Errorf("a contained KB reached the relations: %s", b)
	}
}

func overviewContainsCycle(t *testing.T, h http.Handler, token string) int {
	t.Helper()
	rr := getUI(t, h, UIAPIPrefix+"/kbs/a-kb/overview", token)
	if rr.Code != http.StatusOK {
		t.Fatalf("overview as %s: %d %s", token, rr.Code, rr.Body.String())
	}
	var out struct {
		Lint struct {
			ByCheck map[string]int `json:"by_check"`
		} `json:"lint"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Lint.ByCheck["kb_contains_cycle"]
}

// AC-kb-contains-7: the cycle finding sits in the cached whole-KB body, so the
// cache key covers the KBs on the cycle: a caller who cannot read one of them is
// never served the body of one who can, in either order, and an edit of another
// KB's contains refreshes the body.
func TestContainsCycleOverviewCache(t *testing.T) {
	// Not parallel: it reads the lint-run stamp of a shared helper.
	for _, order := range [][]string{{"reads-all", "no-c"}, {"no-c", "reads-all"}} {
		f := newRelFixture(t, []string{"a-kb", "b-kb", "c-kb"}, nil)
		f.commitContains(t, "a-kb", "b-kb")
		f.commitContains(t, "b-kb", "c-kb")
		f.commitContains(t, "c-kb", "a-kb")
		h := relOverviewHandler(f, map[string][]string{
			"reads-all": {"a-kb", "b-kb", "c-kb"},
			"no-c":      {"a-kb", "b-kb"},
		})
		want := map[string]int{"reads-all": 1, "no-c": 0}
		for _, who := range order {
			if got := overviewContainsCycle(t, h, who); got != want[who] {
				t.Errorf("order %v: %s sees %d cycle findings, want %d", order, who, got, want[who])
			}
		}
		// c-kb stops containing a-kb: a-kb's own files did not move, its body must.
		c := f.byName["c-kb"]
		if err := os.WriteFile(filepath.Join(c.Root, kb.SettingsFile), []byte("contains: []\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		relGit(t, c, "add", kb.SettingsFile)
		relGit(t, c, "commit", "-q", "-m", "contains nothing")
		relGit(t, c, "update-ref", "refs/remotes/origin/main", "HEAD")
		if err := c.WithGitLock(func() error { return nil }); err != nil { // a write forgets the memo
			t.Fatal(err)
		}
		if err := f.byName["a-kb"].WithGitLock(func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		if got := overviewContainsCycle(t, h, "reads-all"); got != 0 {
			t.Errorf("order %v: the body kept the cycle after another KB's contains changed: %d", order, got)
		}
	}
}
