package lint

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// withNow pins the package-level Now for the rest of the test. Never call it from
// a parallel test or from a fixture one runs: every parallel test that lints
// reads Now, and would see the pinned day mid-run.
func withNow(t *testing.T, day string) {
	t.Helper()
	prev := Now
	d, _ := time.Parse("2006-01-02", day)
	Now = func() time.Time { return d }
	t.Cleanup(func() { Now = prev })
}

func TestStaleOpen(t *testing.T) {
	withNow(t, "2026-10-01")
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.DataRoot(), "c/_map.md", "---\ntype: Map\ntitle: C\nkind: journal\nopen_statuses: [doing]\nstale_after: 10\n---\n")
	page := func(rel, status, ts string) {
		writeFile(t, k.DataRoot(), rel, fmt.Sprintf("---\ntype: Task\ntitle: T\nstatus: %s\ntimestamp: %s\n---\n# T\n", status, ts))
	}
	writeFile(t, k.DataRoot(), "a/_map.md", "---\ntype: Map\ntitle: A\nkind: journal\nopen_statuses: [active, in-progress]\n---\n")
	page("a/old-active.md", "active", "2026-06-01")
	page("j/old-active.md", "active", "2026-06-01")
	page("j/old-done.md", "done", "2026-06-01")
	page("j/recent.md", "in-progress", "2026-09-20")
	page("m/old-active.md", "active", "2026-01-01")
	page("c/doing.md", "doing", "2026-09-01")
	page("c/active.md", "active", "2026-01-01")
	f, _ := Run(k, "", false)
	for rel, want := range map[string]bool{"a/old-active.md": true, "j/old-active.md": false, "j/old-done.md": false, "j/recent.md": false, "m/old-active.md": false, "c/doing.md": true, "c/active.md": false} {
		if got := hasCheck(f, rel, "stale_open"); got != want {
			t.Errorf("%s: stale_open = %v, want %v", rel, got, want)
		}
	}
}

// D321: a future review_after suspends stale_open; a past one does not.
func TestStaleOpenSuspendedByReviewAfter(t *testing.T) {
	withNow(t, "2026-10-01")
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\nopen_statuses: [open, in-progress, blocked]\n---\n")
	page := func(rel, extra string) {
		writeFile(t, k.DataRoot(), rel, "---\ntype: Task\ntitle: T\nstatus: in-progress\ntimestamp: 2026-07-03\n"+extra+"---\n# T\n")
	}
	page("j/future.md", "waiting_on: vendor\nreview_after: 2026-10-31\n")
	page("j/today.md", "review_after: 2026-10-01\n")
	page("j/past.md", "review_after: 2026-09-01\n")
	page("j/none.md", "")
	f, _ := Run(k, "", false)
	for rel, want := range map[string]bool{"j/future.md": false, "j/today.md": false, "j/past.md": true, "j/none.md": true} {
		if got := hasCheck(f, rel, "stale_open"); got != want {
			t.Errorf("%s: stale_open = %v, want %v", rel, got, want)
		}
	}
	if hasCheck(f, "j/future.md", "nonstandard_field") {
		t.Error("waiting_on flagged")
	}
	entries, _ := Work(k)
	for _, e := range entries {
		if e.ID == "j/future" && (!e.OpenPhase || e.Stale) {
			t.Errorf("suspended work must stay open, not stale: %+v", e)
		}
		if e.ID == "j/past" && !e.Stale {
			t.Errorf("past review_after must not suspend: %+v", e)
		}
	}
}

// D321: active in a journal that does not list it open gets status_semantics.
func TestStatusSemantics(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
	writeFile(t, k.DataRoot(), "o/_map.md", "---\ntype: Map\ntitle: O\nkind: journal\nopen_statuses: [active]\n---\n")
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	page := func(rel, status string) {
		writeFile(t, k.DataRoot(), rel, "---\ntype: Note\ntitle: T\nstatus: "+status+"\n---\n# T\n")
	}
	page("j/a.md", "active")
	page("o/a.md", "active")
	page("j/b.md", "in-progress")
	page("m/a.md", "active")
	f, _ := Run(k, "", false)
	for rel, want := range map[string]bool{"j/a.md": true, "o/a.md": false, "j/b.md": false, "m/a.md": false} {
		if got := hasCheck(f, rel, "status_semantics"); got != want {
			t.Errorf("%s: status_semantics = %v, want %v", rel, got, want)
		}
	}
}

func TestClosedWithOpenItems(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
	writeFile(t, k.DataRoot(), "j/a.md", "---\ntype: Task\ntitle: A\nstatus: completato\n---\n# A\n\n- [x] one\n- [ ] two\n")
	writeFile(t, k.DataRoot(), "j/b.md", "---\ntype: Task\ntitle: B\nstatus: done\n---\n# B\n\n```\n- [ ] in code\n```\n")
	f, _ := Run(k, "", false)
	if !hasCheck(f, "j/a.md", "closed_with_open_items") || hasCheck(f, "j/b.md", "closed_with_open_items") {
		t.Fatalf("%+v", f)
	}
}

// D313: checkboxes under a procedure heading are a reusable checklist.
func TestClosedWithOpenItems_ProcedureExempt(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "r/_map.md", "---\ntype: Map\ntitle: R\nprocedure_headings: [Procedura]\n---\n")
	writeFile(t, k.DataRoot(), "r/a.md", "---\ntype: Task\ntitle: A\nstatus: done\n---\n# A\n\n## Procedura\n\n- [ ] step one\n- [ ] step two\n")
	writeFile(t, k.DataRoot(), "r/b.md", "---\ntype: Task\ntitle: B\nstatus: done\n---\n# B\n\n## Procedura\n\n- [ ] step one\n\n## Follow-up\n\n- [ ] real leftover\n")
	f, _ := Run(k, "", false)
	if hasCheck(f, "r/a.md", "closed_with_open_items") {
		t.Fatalf("procedure checklist fired: %+v", f)
	}
	got := findingFor(f, "r/b.md", "closed_with_open_items")
	if got == nil || !contains(got.Message, "1 unchecked") {
		t.Fatalf("leftover outside the procedure must fire once: %+v", got)
	}
}

func TestTemplateSectionMissing(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.Root, "templates/service.md", "---\ntype: Service\ntitle: \"{{title}}\"\n---\n# {{title}}\n\n## Endpoint\n\n## Source of truth\n\n## Città\n")
	writeFile(t, k.DataRoot(), "s/_map.md", "---\ntype: Map\ntitle: S\ntemplates: [service]\n---\n")
	writeFile(t, k.DataRoot(), "o/_map.md", "---\ntype: Map\ntitle: O\n---\n")
	writeFile(t, k.DataRoot(), "s/a.md", "---\ntype: Service\ntitle: A\n---\n# A\n\n## endpoint\n\n## Citta\n")
	writeFile(t, k.DataRoot(), "o/a.md", "---\ntype: Service\ntitle: A\n---\n# A\n")
	writeFile(t, k.DataRoot(), "s/n.md", "---\ntype: Note\ntitle: N\n---\n# N\n")
	f, _ := Run(k, "", false)
	got := findingFor(f, "s/a.md", "template_section_missing")
	if got == nil || !contains(got.Message, "Source of truth") || contains(got.Message, "Endpoint,") {
		t.Fatalf("s/a: %+v", got)
	}
	if hasCheck(f, "o/a.md", "template_section_missing") || hasCheck(f, "s/n.md", "template_section_missing") {
		t.Fatal("only a map that declares templates, and only for types with a template")
	}
}

func TestOpenMarker(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.DataRoot(), "l/_map.md", "---\ntype: Map\ntitle: L\nopen_markers: [da verificare]\n---\n")
	writeFile(t, k.DataRoot(), "m/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n\nTODO: check. Also TBD.\n\n`TODO in code`\n\nTODOLIST is not one.\n\n3. ~~A TODO that was cancelled~~ — dropped.\n")
	writeFile(t, k.DataRoot(), "l/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n\nQuesto è Da Verificare.\nTODO here is not a marker in this map.\n")
	f, _ := Run(k, "", false)
	if got := findingFor(f, "m/a.md", "open_marker"); got == nil || got.Count != 2 {
		t.Fatalf("m/a: %+v", got)
	}
	if got := findingFor(f, "l/a.md", "open_marker"); got == nil || got.Count != 1 {
		t.Fatalf("l/a: %+v", got)
	}
	// The message names the markers in force (#837), the map's own when it
	// declares them, and the table-row rule.
	if got := findingFor(f, "m/a.md", "open_marker"); !strings.Contains(got.Message, "TODO, TBD, FIXME") ||
		!strings.Contains(got.Message, "table rows are exempt only while the page is open") {
		t.Fatalf("m/a message: %q", got.Message)
	}
	if got := findingFor(f, "l/a.md", "open_marker"); !strings.Contains(got.Message, "markers counted: da verificare") ||
		strings.Contains(got.Message, "TODO") {
		t.Fatalf("l/a message: %q", got.Message)
	}
}

// D313: headings are section names, table rows of an open concept are tracked.
func TestOpenMarker_HeadingAndOpenTableExempt(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
	writeFile(t, k.DataRoot(), "j/h.md", "---\ntype: Note\ntitle: H\n---\n# H\n\n## TODO list\n\n- [x] done\n")
	writeFile(t, k.DataRoot(), "j/open.md", "---\ntype: Task\ntitle: O\nstatus: in-progress\n---\n# O\n\n| item | state |\n|---|---|\n| TBD | pending |\n")
	writeFile(t, k.DataRoot(), "j/closed.md", "---\ntype: Task\ntitle: C\nstatus: done\n---\n# C\n\n| item | state |\n|---|---|\n| TBD | pending |\n")
	f, _ := Run(k, "", false)
	if hasCheck(f, "j/h.md", "open_marker") || hasCheck(f, "j/open.md", "open_marker") {
		t.Fatalf("heading / open-concept table marker fired: %+v", f)
	}
	if got := findingFor(f, "j/closed.md", "open_marker"); got == nil || got.Count != 1 {
		t.Fatalf("a TBD in a closed concept's table must count: %+v", got)
	}
}

func TestFacetSprawl(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for i := 0; i < 40; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C\ntags: [common, t%d]\n---\n# C\n", i))
	}
	f := observed(t, k)
	if !hasCheck(f, "m/_map.md", "facet_sprawl") {
		t.Fatal("facet_sprawl not reported")
	}
}

// sprawlKB writes a map whose tags are a sprawl: the cluster fixture of D1197.
func sprawlKB(t *testing.T, order []int, contract string) *kb.KB {
	t.Helper()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n"+contract+"---\n")
	pages := [][]string{
		{"Foo-Bar"}, {"Foo-Bar"}, {"foo_bar"}, {"foobar"}, {"foobars"},
		{"alpha"}, {"alpha"}, {"alpha"},
		{"glass"}, {"glasss"}, // "ss" is not a plural: two clusters
		{"ab"}, {"abs"}, // a short stem is not de-pluralised: "abs" stays alone
		{"pair1", "pair-1"}, // two singletons that normalise together
	}
	for i := 1; i <= 30; i++ {
		pages = append(pages, []string{fmt.Sprintf("x%d", i)})
	}
	for _, i := range order {
		if i >= len(pages) {
			continue
		}
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), "---\ntype: Note\ntitle: C\ntags: ["+strings.Join(pages[i], ", ")+"]\n---\n# C\n")
	}
	return k
}

func sprawlOrder(reverse bool) []int {
	var o []int
	for i := 0; i < 43; i++ {
		if reverse {
			o = append(o, 42-i)
		} else {
			o = append(o, i)
		}
	}
	return o
}

func sprawlItem(t *testing.T, k *kb.KB) *Finding {
	t.Helper()
	got := findingFor(observed(t, k), "m/_map.md", "facet_sprawl")
	if got == nil {
		t.Fatal("facet_sprawl not reported")
	}
	return got
}

func TestFacetSprawlProposal(t *testing.T) {
	t.Parallel()
	p := sprawlItem(t, sprawlKB(t, sprawlOrder(false), "")).Proposal
	if p == nil || p.Key != "field_values.tags" || p.Field != "tags" || p.Type != "" {
		t.Fatalf("proposal = %+v", p)
	}
	// "glass"/"glasss" keep their "ss": two clusters of one use, both dropped.
	// "pair1"/"pair-1" are singletons that normalise together: a value, named
	// by the shorter spelling.
	wantValues := []string{"Foo-Bar", "alpha", "pair1"}
	if strings.Join(p.Values, ",") != strings.Join(wantValues, ",") {
		t.Errorf("values = %v, want %v", p.Values, wantValues)
	}
	wantMap := map[string]string{"foo_bar": "Foo-Bar", "foobar": "Foo-Bar", "foobars": "Foo-Bar", "pair-1": "pair1"}
	if fmt.Sprint(p.Mapping) != fmt.Sprint(wantMap) {
		t.Errorf("mapping = %v, want %v", p.Mapping, wantMap)
	}
	// "ab"/"abs": a short stem is not de-pluralised. Every lone singleton is
	// dropped, and the list is sorted.
	if !sort.StringsAreSorted(p.Drop) || len(p.Drop) != 34 || p.Drop[0] != "ab" || p.Drop[1] != "abs" {
		t.Errorf("drop = %v", p.Drop)
	}
}

func TestFacetSprawlProposalIsDeterministic(t *testing.T) {
	t.Parallel()
	a := sprawlItem(t, sprawlKB(t, sprawlOrder(false), ""))
	b := sprawlItem(t, sprawlKB(t, sprawlOrder(true), ""))
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatalf("the proposal depends on the write order:\n%s\n%s", ja, jb)
	}
}

func TestFacetSprawlNoProposalWhenTagsAreDeclared(t *testing.T) {
	t.Parallel()
	for name, contract := range map[string]string{
		"map-wide": "field_values.*.tags: [alpha]\n",
		"by type":  "field_values.Note.tags: [alpha]\n",
	} {
		f := sprawlItem(t, sprawlKB(t, sprawlOrder(false), contract))
		if f.Proposal != nil || !strings.Contains(f.Message, "kb_repair invalid_field_value") {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func TestFacetSprawlNoProposalWhenAllTagsAreUnique(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for i := 0; i < 40; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C\ntags: [u%d]\n---\n# C\n", i))
	}
	if f := sprawlItem(t, k); f.Proposal != nil {
		t.Fatalf("proposal = %+v", f.Proposal)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestTemplateSectionsFromFencedSample(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.Root, "templates/repo.md", "---\ntype: repo\ntitle: x\n---\nIntro.\n\n```markdown\n# <name>\n\n## One\n## Two\nRules.\n\n```markdown\n## Other\n```\n")
	if got := k.TemplateCatalog()["repo"].Sections; len(got) != 2 || got[0] != "One" || got[1] != "Two" {
		t.Fatalf("got %v", got)
	}
}

// D1069: a waiting_on with no date to come back to is a finding; a past date
// is stale_claim's, a closed or retired page has nothing to wait for.
func TestWaitUndated(t *testing.T) {
	withNow(t, "2026-10-01")
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\nopen_statuses: [open, in-progress, blocked]\n---\n")
	page := func(rel, status, extra string) {
		writeFile(t, k.DataRoot(), rel, "---\ntype: Task\ntitle: T\nstatus: "+status+"\ntimestamp: 2026-09-30\nwaiting_on: vendor\n"+extra+"---\n# T\n")
	}
	page("j/none.md", "blocked", "")
	page("j/empty.md", "blocked", "review_after: \"\"\n")
	page("j/garbage.md", "blocked", "review_after: soon\n")
	page("j/future.md", "blocked", "review_after: 2026-10-31\n")
	page("j/today.md", "blocked", "review_after: 2026-10-01\n")
	page("j/past.md", "blocked", "review_after: 2026-09-01\n")
	page("j/done.md", "done", "")
	page("j/archived.md", "archived", "")
	page("j/deprecated.md", "deprecated", "")
	f, _ := Run(k, "", false)
	for rel, want := range map[string]bool{"j/none.md": true, "j/empty.md": true, "j/garbage.md": true, "j/future.md": false, "j/today.md": false, "j/past.md": false, "j/done.md": false, "j/archived.md": false, "j/deprecated.md": false} {
		if got := hasCheck(f, rel, "wait_undated"); got != want {
			t.Errorf("%s: wait_undated = %v, want %v", rel, got, want)
		}
	}
	if !hasCheck(f, "j/past.md", "stale_claim") {
		t.Error("a past review_after stays stale_claim's")
	}
	m := findingsOf(f, "wait_undated")[0].Message
	if !strings.Contains(m, "set review_after") || !strings.Contains(m, "drop waiting_on") {
		t.Errorf("message must name both closings: %s", m)
	}
	// #2497: the message names both forms ParseReviewAfter reads, not only the date.
	if !strings.Contains(m, "YYYY-MM-DD") || !strings.Contains(m, "RFC 3339") {
		t.Errorf("message must name both accepted forms: %s", m)
	}
}

// #1273: the evidence counts the variants the proposal folds, not only the
// distinct values: 4 mapped spellings here, matching the proposal's mapping.
func TestFacetSprawlEvidenceCountsFoldedVariants(t *testing.T) {
	t.Parallel()
	f := sprawlItem(t, sprawlKB(t, sprawlOrder(false), ""))
	if !strings.Contains(f.Message, "4 of them are variants that fold onto another value, 3 values kept, 34 dropped") {
		t.Errorf("message = %q", f.Message)
	}
}

// #2187: a Contradiction or gap is closed by resolution_status (open,
// resolved, wontfix); a made-up value or a `status: done` beside an open one is flagged.
func TestContradictionStatus(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "c/_map.md", "---\ntype: Map\ntitle: C\n---\n")
	page := func(rel, extra string) {
		writeFile(t, k.DataRoot(), rel, "---\ntype: Contradiction\ntitle: T\ncontradiction_kind: open_question\n"+extra+"---\n# T\n")
	}
	page("c/ok-open.md", "resolution_status: open\n")
	page("c/ok-none.md", "")
	page("c/ok-resolved.md", "resolution_status: resolved\nstatus: done\n")
	page("c/ok-wontfix.md", "resolution_status: wontfix\n")
	page("c/bad-done.md", "resolution_status: done\n")
	page("c/bad-case.md", "resolution_status: Resolved\n")
	page("c/bad-status.md", "resolution_status: open\nstatus: done\n")
	page("c/bad-status-only.md", "status: resolved\n")
	f, _ := Run(k, "", false)
	for rel, want := range map[string]bool{"c/ok-open.md": false, "c/ok-none.md": false, "c/ok-resolved.md": false, "c/ok-wontfix.md": false,
		"c/bad-done.md": true, "c/bad-case.md": true, "c/bad-status.md": true, "c/bad-status-only.md": true} {
		if got := hasCheck(f, rel, "contradiction_status"); got != want {
			t.Errorf("%s: contradiction_status = %v, want %v", rel, got, want)
		}
	}
	if got := CheckConcept(k, "c/w", "---\ntype: Contradiction\ntitle: T\nresolution_status: done\n---\n# T\n"); !func() bool {
		for _, x := range got {
			if x.Check == "contradiction_status" {
				return true
			}
		}
		return false
	}() {
		t.Errorf("the write path must report it: %+v", got)
	}
}

// A tags list with a comment between items is kept as a block by the parser
// (D-new-frontmatter-round-trip); the typed readers still see its items.
func TestFacetSprawlSeesACommentedTagsList(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for i := 0; i < 40; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C\ntags:\n  - common\n  # why\n  - t%d\n---\n# C\n", i))
	}
	if !hasCheck(observed(t, k), "m/_map.md", "facet_sprawl") {
		t.Fatal("facet_sprawl not reported for commented tags lists")
	}
}
