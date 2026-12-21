package lint

import (
	"fmt"
	"math/rand"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

func review(t *testing.T, k *kb.KB) []ReviewItem {
	t.Helper()
	f, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	items, err := Review(k, f)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func itemsOf(items []ReviewItem, kind string) []ReviewItem {
	var out []ReviewItem
	for _, it := range items {
		if it.Kind == kind {
			out = append(out, it)
		}
	}
	return out
}

func names(items []ReviewItem, id string) bool {
	for _, it := range items {
		if it.Artifact == id {
			return true
		}
		for _, c := range it.Concepts {
			if c == id {
				return true
			}
		}
	}
	return false
}

// sharedFact is a prose line long enough to count as a fact (D301).
const sharedFact = "The backup job runs nightly at 02:00 and keeps fourteen copies."

// reviewFixtures build, per kind, a KB with one positive item and name the
// concept it is about. The trap test iterates ReviewKinds over this map, so a
// new kind without a fixture fails.
var reviewFixtures = map[string]func(t *testing.T) (*kb.KB, string){
	ReviewDuplicate: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
		writeFile(t, k.DataRoot(), "m/a.md", "---\ntype: Service\ntitle: Alpha gateway\nresource: https://example.com/x\n---\n# A\n")
		writeFile(t, k.DataRoot(), "m/b.md", "---\ntype: Service\ntitle: Beta gateway\nresource: https://example.com/x\n---\n# B\n")
		return k, "m/a"
	},
	ReviewZombie: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "b/_map.md", "---\ntype: Map\ntitle: B\n---\n")
		writeFile(t, k.DataRoot(), "b/old.md", "---\ntype: Service\ntitle: Old\nstatus: deprecated\n---\n# Old\n")
		writeFile(t, k.DataRoot(), "b/task.md", "---\ntype: Task\ntitle: Task\nstatus: open\n---\n# Task\n\n## Origin\n\nSee [old](old.md).\n")
		return k, "b/task"
	},
	ReviewPromotion: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "p/_map.md", "---\ntype: Map\ntitle: P\n---\n")
		writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\npromote_to: p\n---\n")
		writeFile(t, k.DataRoot(), "j/e1.md", "---\ntype: Note\ntitle: E1\n---\n# E1\n\n1. one\n2. two\n\n   detail\n3. three\n4. four\n5. five\n")
		return k, "j/e1"
	},
	ReviewGlossary: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
		for i := 0; i < glossaryMinConcepts; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%02d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C%d\n---\n# C\n\nThe ZFS pool.\n", i))
		}
		return k, "m/c00"
	},
	ReviewRepeatedFact: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
		for i := 0; i < repeatedFactMinConcepts; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/r%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: R%d\n---\n# R\n\n%s\n", i, sharedFact))
		}
		return k, "m/r0"
	},
	ReviewReadHotspot: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
		writeFile(t, k.DataRoot(), "m/hub.md", "---\ntype: Note\ntitle: Hub\n---\n# Hub\n\n"+strings.Repeat("word ", hotspotMinBytes/5+1)+"\n")
		for i := 0; i < hotspotMinInDegree; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/l%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: L%d\n---\n# L\n\n[hub](hub.md)\n", i))
		}
		return k, "m/hub"
	},
	ReviewScatteredWork: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "backlog/_map.md", "---\ntype: Map\ntitle: Backlog\n---\n")
		writeFile(t, k.DataRoot(), "ref/_map.md", "---\ntype: Map\ntitle: Ref\nwork_map: backlog\n---\n")
		writeFile(t, k.DataRoot(), "ref/page.md", "---\ntype: Topic\ntitle: Page\n---\n# Page\n\n## Follow-up\n\n- [ ] migrate the host\n")
		return k, "ref/page"
	},
	// Dated from the real clock, not withNow: parallel tests run these fixtures.
	ReviewHarvestCandidate: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
		writeFile(t, k.DataRoot(), "j/e.md", "---\ntype: Note\ntitle: E\nstatus: done\ntimestamp: "+agoDays(92).Format("2006-01-02")+"\n---\n# E\n")
		return k, "j/e"
	},
	ReviewLessonUnpromoted: func(t *testing.T) (*kb.KB, string) {
		return lessonKB(t, "---\ntype: Note\ntitle: E\nstatus: archived\ntimestamp: 2026-07-01\n---\n# E\n"), "j/e"
	},
	ReviewIndexUnclassified: func(t *testing.T) (*kb.KB, string) {
		return indexKB(t, "- [A](a.md)\n- [B](b.md)\n"), "m/a"
	},
	ReviewStatusReclassify: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
		writeFile(t, k.DataRoot(), "j/e.md", "---\ntype: Note\ntitle: E\nstatus: active\n---\n# E\n")
		return k, "j/e"
	},
	ReviewMapNaming: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "a/_map.md", "---\ntype: Map\ntitle: Alpha — first notes\n---\n")
		writeFile(t, k.DataRoot(), "b/_map.md", "---\ntype: Map\ntitle: Beta\n---\n")
		writeFile(t, k.DataRoot(), "c/_map.md", "---\ntype: Map\ntitle: Gamma\n---\n")
		return k, "a/_map"
	},
	ReviewTemplateProposal: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
		for _, n := range []string{"a", "b", "c"} {
			writeFile(t, k.DataRoot(), "m/"+n+".md", "---\ntype: Note\ntitle: "+n+"\n---\n# "+n+"\n\n## Purpose\n\ntext\n")
		}
		return k, "m/_map"
	},
	ReviewLintJudgement: func(t *testing.T) (*kb.KB, string) {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
		writeFile(t, k.DataRoot(), "m/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n\nSee [gone](gone.md).\n")
		return k, "m/a"
	},
	// One page over the size threshold; the other observations have their own
	// fixtures and closers in observations_test.go.
	ReviewObservation: func(t *testing.T) (*kb.KB, string) { return obsFixtures["concept_oversize"](t) },
}

// TestReviewKindsHaveFixture is the D298 trap: every review kind has a
// fixture, and the fixture yields an item of that kind naming its concept.
func TestReviewKindsHaveFixture(t *testing.T) {
	for _, kind := range ReviewKinds {
		t.Run(kind, func(t *testing.T) {
			fixture, ok := reviewFixtures[kind]
			if !ok {
				t.Fatalf("no review fixture for %s", kind)
			}
			k, id := fixture(t)
			if got := itemsOf(review(t, k), kind); !names(got, id) {
				t.Fatalf("fixture produced no %s item naming %s: %+v", kind, id, got)
			}
		})
	}
}

// reviewClosers write, per kind, the page state that closes its fixture's
// item (D907, docs/lint.md §Review keys): nothing
// dismisses an item, so each kind needs a state the pages can express. The
// trap test iterates ReviewKinds over this map, so a new kind without one
// fails.
var reviewClosers = map[string]func(t *testing.T, k *kb.KB){
	// Link each page to the other (D854).
	ReviewDuplicate: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "m/a.md", "---\ntype: Service\ntitle: Alpha gateway\nresource: https://example.com/x\n---\n# A\n\nThe public one; [Beta](b.md) is internal.\n")
		writeFile(t, k.DataRoot(), "m/b.md", "---\ntype: Service\ntitle: Beta gateway\nresource: https://example.com/x\n---\n# B\n\nThe internal one; [Alpha](a.md) is public.\n")
	},
	// Close the page.
	ReviewZombie: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "b/task.md", "---\ntype: Task\ntitle: Task\nstatus: done\n---\n# Task\n\n## Origin\n\nSee [old](old.md).\n")
	},
	// Create the procedure in promote_to and link it.
	ReviewPromotion: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "p/steps.md", "---\ntype: Procedure\ntitle: Steps\n---\n# Steps\n\n1. one\n2. two\n3. three\n4. four\n5. five\n")
		writeFile(t, k.DataRoot(), "j/e1.md", "---\ntype: Note\ntitle: E1\n---\n# E1\n\nFollowed [the procedure](../p/steps.md).\n")
	},
	// Define the term in glossary.yaml.
	ReviewGlossary: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.Root, "glossary.yaml", "terms:\n  - canonical: ZFS\n")
	},
	// Keep the fact in one concept and link to it.
	ReviewRepeatedFact: func(t *testing.T, k *kb.KB) {
		for i := 1; i < repeatedFactMinConcepts; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/r%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: R%d\n---\n# R\n\nBackups: see [R0](r0.md).\n", i))
		}
	},
	// Split the page: the hub keeps a short summary.
	ReviewReadHotspot: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "m/hub.md", "---\ntype: Note\ntitle: Hub\n---\n# Hub\n\nA short summary.\n")
	},
	// Create the concept in the work_map and link the page to it.
	ReviewScatteredWork: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "backlog/migrate-host.md", "---\ntype: Task\ntitle: Migrate the host\nstatus: open\n---\n# Migrate the host\n\nFrom [Page](../ref/page.md).\n")
		writeFile(t, k.DataRoot(), "ref/page.md", "---\ntype: Topic\ntitle: Page\n---\n# Page\n\n## Follow-up\n\nTracked in [Migrate the host](../backlog/migrate-host.md).\n")
	},
	// Harvest the entry, then archive it (D322).
	ReviewHarvestCandidate: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "j/e.md", "---\ntype: Note\ntitle: E\nstatus: archived\ntimestamp: 2026-07-01\n---\n# E\n")
	},
	// A live page of another map links the entry (carry the lesson).
	ReviewLessonUnpromoted: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "ref/page.md", "---\ntype: Topic\ntitle: Page\n---\n# Page\n\n- fact ([2026-07-01 - E](../j/e.md))\n")
	},
	// File the entries under another section.
	ReviewIndexUnclassified: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "m/index.md", "# M\n\n## Services\n\n- [A](a.md)\n- [B](b.md)\n")
	},
	// Set the status the item proposes.
	ReviewStatusReclassify: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "j/e.md", "---\ntype: Note\ntitle: E\nstatus: done\n---\n# E\n")
	},
	// Give the maps' titles one shape.
	ReviewMapNaming: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "a/_map.md", "---\ntype: Map\ntitle: Alpha\n---\n")
	},
	// Declare the template in the map.
	ReviewTemplateProposal: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.Root, "templates/note.md", "---\ntype: Note\ntitle: \"{{title}}\"\n---\n# {{title}}\n\n## Purpose\n")
		writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\ntemplates: [note]\n---\n")
	},
	// Fix the page until the check no longer reports it.
	ReviewLintJudgement: func(t *testing.T, k *kb.KB) {
		writeFile(t, k.DataRoot(), "m/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n\nThe link was dropped.\n")
	},
	// Split the page (the others: observations_test.go).
	ReviewObservation: func(t *testing.T, k *kb.KB) { obsClosers["concept_oversize"](t, k) },
}

// TestReviewKindsCloseOnPageState is the D907 trap: every review kind's
// fixture item disappears once its closing state is written, with nothing kept
// outside the pages.
func TestReviewKindsCloseOnPageState(t *testing.T) {
	for _, kind := range ReviewKinds {
		t.Run(kind, func(t *testing.T) {
			closer, ok := reviewClosers[kind]
			if !ok {
				t.Fatalf("no closing page state for %s", kind)
			}
			k, id := reviewFixtures[kind](t)
			if !names(itemsOf(review(t, k), kind), id) {
				t.Fatalf("fixture produced no %s item naming %s", kind, id)
			}
			closer(t, k)
			if got := itemsOf(review(t, k), kind); len(got) != 0 {
				t.Fatalf("%s still listed after its closing state: %+v", kind, got)
			}
		})
	}
}

func TestReviewDuplicateCandidate(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.DataRoot(), "n/_map.md", "---\ntype: Map\ntitle: N\n---\n")
	// Same resource, same type → item; same resource, different type → none.
	writeFile(t, k.DataRoot(), "m/svc-a.md", "---\ntype: Service\ntitle: Gateway one\nresource: https://example.com/gw\n---\n")
	writeFile(t, k.DataRoot(), "n/svc-b.md", "---\ntype: Service\ntitle: Gateway two\nresource: https://example.com/gw\n---\n")
	writeFile(t, k.DataRoot(), "n/note-c.md", "---\ntype: Note\ntitle: Gateway notes\nresource: https://example.com/gw\n---\n")
	// Near-identical titles in one map → item; one shared word → none;
	// identical titles in two maps → none.
	writeFile(t, k.DataRoot(), "m/backup-restore.md", "---\ntype: Note\ntitle: Backup restore procedure\n---\n")
	writeFile(t, k.DataRoot(), "m/restore-backup.md", "---\ntype: Note\ntitle: The restore of a backup procedure\n---\n")
	writeFile(t, k.DataRoot(), "m/grafana-alerts.md", "---\ntype: Note\ntitle: Grafana alerting\n---\n")
	writeFile(t, k.DataRoot(), "m/grafana-dash.md", "---\ntype: Note\ntitle: Grafana dashboards\n---\n")
	writeFile(t, k.DataRoot(), "n/backup-restore.md", "---\ntype: Note\ntitle: Backup restore procedure\n---\n")

	dups := itemsOf(review(t, k), ReviewDuplicate)
	want := map[string]bool{"m/svc-a|n/svc-b": true, "m/backup-restore|m/restore-backup": true}
	got := map[string]bool{}
	for _, it := range dups {
		got[strings.Join(it.Concepts, "|")] = true
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate items = %v, want %v", got, want)
	}
	if dups[0].Concepts[0] != "m/svc-a" {
		t.Fatalf("resource duplicate must rank first: %+v", dups)
	}
}

// D313: the same resource with unrelated titles is not a duplicate.
func TestReviewDuplicateCandidate_ResourceNeedsSimilarTitle(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for name, title := range map[string]string{"a": "Rotate certificates", "b": "Upgrade storage nodes", "c": "Tune ingress limits"} {
		writeFile(t, k.DataRoot(), "m/"+name+".md", "---\ntype: Task\ntitle: "+title+"\nresource: https://example.com/cluster\n---\n")
	}
	if dups := itemsOf(review(t, k), ReviewDuplicate); len(dups) != 0 {
		t.Fatalf("unrelated titles on one resource: %+v", dups)
	}
	writeFile(t, k.DataRoot(), "m/d.md", "---\ntype: Task\ntitle: Rotate the certificates\nresource: https://example.com/cluster\n---\n")
	if dups := itemsOf(review(t, k), ReviewDuplicate); len(dups) == 0 {
		t.Fatal("similar titles on one resource must be a candidate")
	}
}

func TestReviewDuplicateActionSatellite(t *testing.T) {
	t.Parallel()
	if got := duplicateAction(idsOf("m/x", "m/x/y"), false); !strings.Contains(got, "concept_merge m/x/y into its parent m/x") || strings.Contains(got, "link each") || !strings.Contains(got, "concept_move") || !strings.Contains(got, "only when the KB's maintainers choose it") || !strings.Contains(got, "delete the child") {
		t.Fatalf("satellite pair: %q", got)
	}
	if got := duplicateAction(idsOf("m/x", "m/z"), false); strings.Contains(got, "concept_merge") {
		t.Fatalf("sibling pair: %q", got)
	}
}

// D1101: a suggested action reaches every connection, so it names no
// `cartographer <command>` and none of the operator/assisted-session wordings
// of a provisioned client; the items come from the review fixtures.
// A fixture that pins the clock (withNow) changes the package-level Now under
// every parallel test that reads it; the fixtures must leave it alone.
func TestReviewFixturesDoNotPinTheClock(t *testing.T) {
	before := reflect.ValueOf(Now).Pointer()
	for _, kind := range ReviewKinds {
		reviewFixtures[kind](t)
		if reflect.ValueOf(Now).Pointer() != before {
			t.Fatalf("the %s fixture replaces lint.Now: date it from the real clock (agoDays) instead", kind)
		}
	}
}

func TestReviewSuggestedActionsAreNeutral(t *testing.T) {
	t.Parallel()
	old := []string{"assisted session only", "the operator decides", "with the operator:", "after the operator's choice", "harvest and archive)"}
	cli := regexp.MustCompile(`cartographer (serve|setup|kb|sync|doctor|connect|client|workspace|service|config)\b|kb repair|kb reauthor`)
	for _, kind := range ReviewKinds {
		k, _ := reviewFixtures[kind](t)
		for _, it := range review(t, k) {
			if m := cli.FindString(it.SuggestedAction); m != "" {
				t.Errorf("%s: suggested action names %q: %s", it.Kind, m, it.SuggestedAction)
			}
			for _, o := range old {
				if strings.Contains(it.SuggestedAction, o) {
					t.Errorf("%s: suggested action keeps %q: %s", it.Kind, o, it.SuggestedAction)
				}
			}
		}
	}
}

// #837: every item of every kind ends with the closing suffix exactly once,
// the action comes first, and nothing suggests a dismissal.
func TestReviewEveryActionEndsWithTheClosingSuffix(t *testing.T) {
	t.Parallel()
	for _, kind := range ReviewKinds {
		k, _ := reviewFixtures[kind](t)
		items := itemsOf(review(t, k), kind)
		if len(items) == 0 {
			t.Errorf("%s: fixture produced no item", kind)
		}
		for _, it := range items {
			a := it.SuggestedAction
			suffix := closingSuffix
			if kind == ReviewObservation {
				suffix = observationClosingSuffix
			}
			if !strings.HasSuffix(a, suffix) || strings.Count(a, "Nothing dismisses an item") != 1 {
				t.Errorf("%s: action does not end with its suffix exactly once: %q", kind, a)
			}
			if kind != ReviewObservation && strings.Contains(a, observationClosingSuffix) {
				t.Errorf("%s: action carries the observation variant: %q", kind, a)
			}
			if strings.TrimSuffix(a, suffix) == "" {
				t.Errorf("%s: the suffix is the whole action", kind)
			}
			if strings.Contains(a, "lint_ignore") {
				t.Errorf("%s: action suggests lint_ignore: %q", kind, a)
			}
		}
	}
}

// The kinds' own text no longer carries a closing clause of its own.
func TestReviewKindsDropTheirOwnClosingClause(t *testing.T) {
	t.Parallel()
	if got := suggestedLintAction("broken_link"); got != "fix it on the page" {
		t.Fatalf("lint_judgement action = %q", got)
	}
	k, _ := reviewFixtures[ReviewZombie](t)
	for _, it := range itemsOf(review(t, k), ReviewZombie) {
		if strings.Contains(it.SuggestedAction, "the item closes when") {
			t.Fatalf("zombie_work keeps its own closing clause: %q", it.SuggestedAction)
		}
	}
	k, _ = reviewFixtures[ReviewLintJudgement](t)
	for _, it := range itemsOf(review(t, k), ReviewLintJudgement) {
		if strings.Contains(it.SuggestedAction, "no longer reports it") {
			t.Fatalf("lint_judgement keeps its own closing clause: %q", it.SuggestedAction)
		}
	}
}

func TestReviewZombieWork(t *testing.T) {
	t.Parallel()
	k, _ := reviewFixtures[ReviewZombie](t)
	writeFile(t, k.DataRoot(), "b/closed.md", "---\ntype: Task\ntitle: Closed\nstatus: done\n---\n# Closed\n\n## Origin\n\nSee [old](old.md).\n")
	items := itemsOf(review(t, k), ReviewZombie)
	if !names(items, "b/task") || names(items, "b/closed") {
		t.Fatalf("zombie items: %+v", items)
	}
}

func TestReviewPromotionCandidate(t *testing.T) {
	t.Parallel()
	k, _ := reviewFixtures[ReviewPromotion](t)
	writeFile(t, k.DataRoot(), "p/x.md", "---\ntype: Procedure\ntitle: X\n---\n# X\n")
	writeFile(t, k.DataRoot(), "j/linked.md", "---\ntype: Note\ntitle: L\n---\n# L\n\n1. a\n2. b\n3. c\n4. d\n5. e\n\nNow in [x](../p/x.md).\n")
	writeFile(t, k.DataRoot(), "j/heading.md", "---\ntype: Note\ntitle: H\n---\n# H\n\n## How to restart the gateway\n\nText.\n")
	writeFile(t, k.DataRoot(), "j/short.md", "---\ntype: Note\ntitle: S\n---\n# S\n\n1. a\n2. b\n3. c\n4. d\n")
	writeFile(t, k.DataRoot(), "j/broken-run.md", "---\ntype: Note\ntitle: B\n---\n# B\n\n1. a\n2. b\n3. c\nProse.\n4. d\n5. e\n")
	writeFile(t, k.DataRoot(), "j/code.md", "---\ntype: Note\ntitle: C\n---\n# C\n\n```\n1. a\n2. b\n3. c\n4. d\n5. e\n```\n")
	// A journal without promote_to is never a promotion source.
	writeFile(t, k.DataRoot(), "q/_map.md", "---\ntype: Map\ntitle: Q\nkind: journal\n---\n")
	writeFile(t, k.DataRoot(), "q/e.md", "---\ntype: Note\ntitle: E\n---\n# E\n\n1. a\n2. b\n3. c\n4. d\n5. e\n")
	items := itemsOf(review(t, k), ReviewPromotion)
	for id, want := range map[string]bool{"j/e1": true, "j/heading": true, "j/linked": false, "j/short": false, "j/broken-run": false, "j/code": false, "q/e": false} {
		if got := names(items, id); got != want {
			t.Errorf("%s: promotion = %v, want %v", id, got, want)
		}
	}

	// A KB-declared heading replaces the English default.
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\npromote_to: p\nprocedure_headings: [Procedura]\n---\n")
	writeFile(t, k.DataRoot(), "j/it.md", "---\ntype: Note\ntitle: I\n---\n# I\n\n## Procedùra di ripristino\n")
	items = itemsOf(review(t, k), ReviewPromotion)
	if !names(items, "j/it") || names(items, "j/heading") {
		t.Fatalf("procedure_headings: %+v", items)
	}
}

func TestReviewGlossaryGap(t *testing.T) {
	t.Parallel()
	k, _ := reviewFixtures[ReviewGlossary](t)
	for i := 0; i < glossaryMinConcepts; i++ {
		// API and JSON are common terms; NON is "non" shouted (D307); HA,
		// two letters, stays a term even though "ha" is an ordinary word.
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/d%02d.md", i), "---\ntype: Note\ntitle: D\n---\n# D\n\nCPU and PostgreSQL and TODO, `NAS` in code. NFS mount. API, JSON. NON farlo: non serve. HA ha.\n")
	}
	// NFS is used in 10 concepts but one glossary-map page defines it.
	writeFile(t, k.DataRoot(), "g/_map.md", "---\ntype: Map\ntitle: G\nglossary: true\n---\n")
	writeFile(t, k.DataRoot(), "g/nfs.md", "---\ntype: Term\ntitle: NFS\n---\n# NFS\n\nNFS is a protocol.\n")
	writeFile(t, k.Root, "glossary.yaml", "terms:\n  - canonical: CPU\n    aliases: [processor]\n")
	items := itemsOf(review(t, k), ReviewGlossary)
	terms := map[string]int{}
	for _, it := range items {
		terms[it.Term] = len(it.Concepts)
	}
	if !reflect.DeepEqual(terms, map[string]int{"ZFS": glossaryMinConcepts, "PostgreSQL": glossaryMinConcepts, "HA": glossaryMinConcepts}) {
		t.Fatalf("glossary terms = %v", terms)
	}
}

// TestReviewGlossaryGapMultiWordTerm: candidates are single words, so a
// multi-word canonical or alias in glossary.yaml covers its own words; a
// forbidden multi-word form does not (#1863).
func TestReviewGlossaryGapMultiWordTerm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, glossary string
		want           map[string]int
	}{
		{"none", "", map[string]int{"ACME": glossaryMinConcepts, "DATA": glossaryMinConcepts}},
		{"canonical", "terms:\n  - canonical: ACME DATA\n", map[string]int{}},
		{"alias", "terms:\n  - canonical: Acme Data\n    aliases: [ACME DATA]\n", map[string]int{}},
		{"forbidden", "terms:\n  - canonical: Initech Systems\n    forbidden: [ACME DATA]\n", map[string]int{"ACME": glossaryMinConcepts, "DATA": glossaryMinConcepts}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := tempKB(t)
			writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
			for i := 0; i < glossaryMinConcepts; i++ {
				writeFile(t, k.DataRoot(), fmt.Sprintf("m/d%02d.md", i), "---\ntype: Note\ntitle: D\n---\n# D\n\nThe ACME DATA team owns it.\n")
			}
			if tc.glossary != "" {
				writeFile(t, k.Root, "glossary.yaml", tc.glossary)
			}
			terms := map[string]int{}
			for _, it := range itemsOf(review(t, k), ReviewGlossary) {
				terms[it.Term] = len(it.Concepts)
			}
			if !reflect.DeepEqual(terms, tc.want) {
				t.Fatalf("glossary terms = %v, want %v", terms, tc.want)
			}
		})
	}
}

// TestReviewGlossaryGapHTTPMethods: an endpoint table masks its paths, not its
// methods, and the HTTP methods are HTTP's own vocabulary, so a service page
// does not make them terms, in a table or in prose (#855). A KB's own
// all-caps value next to them still is one.
func TestReviewGlossaryGapHTTPMethods(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "api/_map.md", "---\ntype: Map\ntitle: API\n---\n")
	page := strings.Join([]string{
		"# Service",
		"",
		"| Method | Path | Purpose |",
		"|---|---|---|",
		"| GET | `/resources/{id}` | Read one |",
		"| POST | `/resources` | Create one |",
		"| PUT | `/resources/{id}` | Replace one |",
		"| PATCH | `/resources/{id}` | Change some fields |",
		"| DELETE | `/resources/{id}` | Remove one |",
		"| HEAD | `/resources/{id}` | Check it exists |",
		"| OPTIONS | `/resources` | Allowed methods |",
		"",
		"A POST on a PENDING tenant returns 409; TRACE and CONNECT are refused at the gateway.",
	}, "\n")
	for i := 0; i < glossaryMinConcepts; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("api/s%02d.md", i), "---\ntype: Service\ntitle: S\n---\n"+page+"\n")
	}
	terms := map[string]int{}
	for _, it := range itemsOf(review(t, k), ReviewGlossary) {
		terms[it.Term] = len(it.Concepts)
	}
	if want := map[string]int{"PENDING": glossaryMinConcepts}; !reflect.DeepEqual(terms, want) {
		t.Fatalf("glossary terms = %v, want %v", terms, want)
	}
}

func TestReviewLintJudgement(t *testing.T) {
	t.Parallel()
	k, _ := reviewFixtures[ReviewLintJudgement](t)
	items := itemsOf(review(t, k), ReviewLintJudgement)
	if len(items) != 1 || items[0].Check != "broken_link" || items[0].Concepts[0] != "m/a" {
		t.Fatalf("lint_judgement items: %+v", items)
	}
	// orphan is not a judgement the doctor works from this list.
	for _, it := range items {
		if it.Check == "orphan" {
			t.Fatalf("orphan reported: %+v", it)
		}
	}
}

// TestReviewOrderStable pins the ranking: kind priority, then weight, then
// IDs, whatever order the generators emitted.
func TestReviewOrderStable(t *testing.T) {
	t.Parallel()
	items := []ReviewItem{
		{Kind: ReviewLintJudgement, Concepts: []string{"m/a"}, Weight: 1},
		{Kind: ReviewGlossary, Concepts: []string{"m/b"}, Weight: 12},
		{Kind: ReviewGlossary, Concepts: []string{"m/a"}, Weight: 30},
		{Kind: ReviewDuplicate, Concepts: []string{"m/c", "m/d"}, Weight: 70},
		{Kind: ReviewDuplicate, Concepts: []string{"m/a", "m/b"}, Weight: 70},
		{Kind: ReviewZombie, Concepts: []string{"m/z"}, Weight: 1},
	}
	want := []string{"m/a|m/b", "m/c|m/d", "m/z", "m/a", "m/b", "m/a"}
	for i := 0; i < 20; i++ {
		shuffled := append([]ReviewItem(nil), items...)
		rand.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		SortReview(shuffled)
		var got []string
		for _, it := range shuffled {
			got = append(got, strings.Join(it.Concepts, "|"))
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestFilterReviewVisibility(t *testing.T) {
	t.Parallel()
	var many []string
	for i := 0; i < glossaryMinConcepts+1; i++ {
		many = append(many, fmt.Sprintf("m/c%02d", i))
	}
	items := []ReviewItem{
		{Kind: ReviewDuplicate, Concepts: []string{"m/a", "h/b"}},
		{Kind: ReviewDuplicate, Concepts: []string{"m/a", "m/b"}},
		{Kind: ReviewZombie, Concepts: []string{"m/z"}, wholeGraph: true},
		{Kind: ReviewGlossary, Term: "ZFS", Concepts: append([]string{"h/x"}, many...)},
		{Kind: ReviewGlossary, Term: "NAS", Concepts: append([]string{"h/x", "h/y"}, many[:glossaryMinConcepts-1]...)},
	}
	visible := func(id string) bool { return strings.HasPrefix(id, "m/") }
	got := FilterReview(items, visible, false)
	if len(got) != 2 || got[0].Concepts[1] != "m/b" || got[1].Term != "ZFS" {
		t.Fatalf("filtered = %+v", got)
	}
	if len(got[1].Concepts) != glossaryMinConcepts+1 || strings.Contains(got[1].Evidence, "12") {
		t.Fatalf("glossary not recounted: %+v", got[1])
	}
	if all := FilterReview(items, func(string) bool { return true }, true); len(all) != len(items) {
		t.Fatalf("whole caller lost items: %d", len(all))
	}
}

func TestTitleJaccardThreshold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Backup restore procedure", "Restore backup procedure", true},
		{"Grafana", "Grafana", true},
		{"Grafana", "Grafana alerting", false},
		{"Grafana alerting", "Grafana dashboards", false},
		{"NAS backup", "NAS backup schedule", true},
	} {
		if got := Jaccard(TitleTokens(c.a), TitleTokens(c.b)) >= TitleJaccardMin; got != c.want {
			t.Errorf("%q vs %q: %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func idsOf(ids ...string) []okf.ConceptID {
	out := make([]okf.ConceptID, len(ids))
	for i, id := range ids {
		out[i] = okf.ConceptID(id)
	}
	return out
}

// TestReviewRepeatedFact pins what is and is not a repeated fact (D301).
func TestReviewRepeatedFact(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.Root, "templates/note.md", "---\ntype: Note\n---\n> Fill in the details of this note before saving it anywhere.\n")
	row := "| backup-host | nightly at 02:00 | fourteen copies kept |"
	body := strings.Join([]string{
		"# Title that is a heading and long enough to count otherwise",
		"> Fill in the details of this note before saving it anywhere.",
		"- [[m/target-of-a-link-only-list-item-long-enough]]",
		// A wrapped citation (#1864): only links and punctuation, over the floor
		// because of the URL, in a list item or not.
		"([call](../journal/2026-01-01-meeting-with-the-whole-team.md)).",
		"([[m/target-of-a-wiki-link-long-enough-to-pass-the-floor]]), [x](y/z-long-enough-to-pass-the-floor-too.md).",
		"- ([call](../journal/2026-01-01-meeting-with-the-whole-team.md)).",
		"`an inline code span that is long enough to be a fact line`",
		"```",
		"a fenced code line that is also long enough to be a fact",
		"```",
		"| Host name of the machine | Schedule | Retention policy |",
		"| --- | --- | --- |",
		row,
	}, "\n")
	for i := 0; i < 3; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C%d\n---\n%s\n", i, body))
	}
	// A line in only two concepts is not an item.
	for i := 0; i < 2; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/d%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: D%d\n---\n%s\n", i, sharedFact))
	}
	got := itemsOf(review(t, k), ReviewRepeatedFact)
	if len(got) != 1 || !strings.Contains(got[0].Evidence, "backup-host | nightly at 02:00") || got[0].Weight != 3 {
		t.Fatalf("want only the table row: %+v", got)
	}
}

// #1864: a prose line that carries a link and words is still a fact.
func TestReviewRepeatedFactLinkWithWords(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	line := "The nightly job is described in [the runbook](../ops/runbook.md) too."
	for i := 0; i < 3; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C%d\n---\n%s\n", i, line))
	}
	got := itemsOf(review(t, k), ReviewRepeatedFact)
	if len(got) != 1 || !strings.Contains(got[0].Evidence, "The nightly job is described") {
		t.Fatalf("want the prose line with a link: %+v", got)
	}
}

// #1864: a code span is content, so a line holding one next to a citation
// is a fact, not a link-only line.
func TestReviewRepeatedFactCodeSpanWithCitation(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	line := "`kubectl rollout restart deployment/api -n prod` ([runbook](../ops/runbooks/restart-the-api-deployment.md))."
	for i := 0; i < 3; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C%d\n---\n%s\n", i, line))
	}
	got := itemsOf(review(t, k), ReviewRepeatedFact)
	if len(got) != 1 || !strings.Contains(got[0].Evidence, "kubectl rollout restart deployment/api") || got[0].Weight != 3 {
		t.Fatalf("want the code span + citation line: %+v", got)
	}
}

// TestReviewReadHotspot: both conditions are needed (D301).
func TestReviewReadHotspot(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	big := strings.Repeat("word ", hotspotMinBytes/5+10)
	// A hub of 60 small pages is not a hotspot.
	writeFile(t, k.DataRoot(), "m/hub.md", "---\ntype: Note\ntitle: Hub\n---\n# Hub\n")
	// A 20 KB page with 10 inbound links is not one either.
	writeFile(t, k.DataRoot(), "m/big.md", "---\ntype: Note\ntitle: Big\n---\n"+big+"\n")
	// A 20 KB page with 60 inbound links is.
	writeFile(t, k.DataRoot(), "m/hot.md", "---\ntype: Note\ntitle: Hot\n---\n"+big+"\n")
	for i := 0; i < 60; i++ {
		extra := ""
		if i < 10 {
			extra = " [big](big.md)"
		}
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/p%02d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: P%d\n---\n[hub](hub.md) [hot](hot.md)%s\n", i, extra))
	}
	items := review(t, k)
	got := itemsOf(items, ReviewReadHotspot)
	if len(got) != 1 || got[0].Concepts[0] != "m/hot" {
		t.Fatalf("hotspots: %+v", got)
	}
	if vis := FilterReview(got, func(string) bool { return true }, false); len(vis) != 0 {
		t.Fatal("a whole-graph item reached a narrowed caller")
	}
}

// #837: the suggestion never names a call that fails: concept_expand needs a
// direct two-segment id, and a page at the depth limit has no children.
func TestReviewReadHotspotActionByShape(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	big := strings.Repeat("word ", hotspotMinBytes/5+10)
	writeFile(t, k.DataRoot(), "m/direct.md", "---\ntype: Note\ntitle: Direct\n---\n"+big+"\n")
	writeFile(t, k.DataRoot(), "m/expanded/index.md", "---\ntype: Note\ntitle: Expanded\n---\n"+big+"\n")
	writeFile(t, k.DataRoot(), "m/expanded/part.md", "---\ntype: Note\ntitle: Part\n---\n# Part\n")
	writeFile(t, k.DataRoot(), "m/expanded/deep.md", "---\ntype: Note\ntitle: Deep\n---\n"+big+"\n")
	for i := 0; i < 60; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/p%02d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: P%d\n---\n[a](direct.md) [b](expanded/index.md) [c](expanded/deep.md)\n", i))
	}
	got := map[string]string{}
	for _, it := range itemsOf(review(t, k), ReviewReadHotspot) {
		got[it.Concepts[0]] = it.SuggestedAction
	}
	if a := got["m/direct"]; !strings.Contains(a, "concept_expand") {
		t.Errorf("direct 2-segment page: %q", a)
	}
	if a := got["m/expanded"]; a == "" || strings.Contains(a, "concept_expand") || !strings.Contains(a, "child pages") {
		t.Errorf("expanded 2-segment page: %q", a)
	}
	if a := got["m/expanded/deep"]; a == "" || strings.Contains(a, "concept_expand") || strings.Contains(a, "child") || !strings.Contains(a, "sibling") {
		t.Errorf("page at the depth limit: %q", a)
	}
}

// TestReciprocalLinkItem (D301): only a link-only item whose target links
// back; an item with prose is kept; a duplicate_link is not reported twice.
func TestReciprocalLinkItem(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.DataRoot(), "m/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n\nUses [[m/d]].\n\n## Links\n\n- [[m/b]]\n- [[m/c]] — why it matters\n- [[m/d]]\n- [[m/e]]\n")
	for _, id := range []string{"b", "c", "d"} {
		writeFile(t, k.DataRoot(), "m/"+id+".md", "---\ntype: Note\ntitle: "+id+"\n---\nBack to [[m/a]].\n")
	}
	writeFile(t, k.DataRoot(), "m/e.md", "---\ntype: Note\ntitle: e\n---\nNo link back.\n")
	f, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range f {
		if x.Check == "reciprocal_link_item" {
			got = append(got, x.Fix.Field)
		}
	}
	if len(got) != 1 || got[0] != "- [[m/b]]" {
		t.Fatalf("reciprocal items: %v", got)
	}
	if countCheck(f, "m/a.md", "duplicate_link") != 1 {
		t.Fatalf("duplicate_link lost: %+v", f)
	}
}

// TestReviewScatteredWork (D302): no item without work_map; an item for a
// reference page with an unchecked item; none once it links into work_map.
func TestReviewScatteredWork(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "backlog/_map.md", "---\ntype: Map\ntitle: Backlog\n---\n")
	writeFile(t, k.DataRoot(), "backlog/t.md", "---\ntype: Task\ntitle: T\nstatus: open\n---\n# T\n")
	writeFile(t, k.DataRoot(), "ref/_map.md", "---\ntype: Map\ntitle: Ref\n---\n")
	writeFile(t, k.DataRoot(), "ref/page.md", "---\ntype: Topic\ntitle: Page\n---\n# Page\n\n## Follow-up\n\n- [ ] one\n- [ ] two\n")
	if got := itemsOf(review(t, k), ReviewScatteredWork); len(got) != 0 {
		t.Fatalf("no work_map, yet: %+v", got)
	}
	writeFile(t, k.DataRoot(), "ref/_map.md", "---\ntype: Map\ntitle: Ref\nwork_map: backlog\n---\n")
	got := itemsOf(review(t, k), ReviewScatteredWork)
	if len(got) != 1 || got[0].Weight != 2 || !strings.Contains(got[0].Evidence, `"Follow-up"`) {
		t.Fatalf("scattered work: %+v", got)
	}
	writeFile(t, k.DataRoot(), "ref/page.md", "---\ntype: Topic\ntitle: Page\n---\n# Page\n\nTracked in [[backlog/t]].\n\n- [ ] one\n")
	if got := itemsOf(review(t, k), ReviewScatteredWork); len(got) != 0 {
		t.Fatalf("linked into work_map, yet: %+v", got)
	}
	// A work_map that names no map is malformed.
	writeFile(t, k.DataRoot(), "ref/_map.md", "---\ntype: Map\ntitle: Ref\nwork_map: nowhere\n---\n")
	f, _ := Run(k, "", false)
	if !hasCheck(f, "ref/_map.md", "contract_malformed") {
		t.Fatal("work_map naming no map is not contract_malformed")
	}
}

// TestReviewMapNaming (D304): one item for a set of map titles that mixes
// shapes or capitalisation, naming every map; none for a consistent set, nor
// below three maps, and never for a caller who cannot see the whole KB.
func TestReviewMapNaming(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		titles []string
		want   string
	}{
		"consistent":    {[]string{"Infrastructure", "Smart Home", "Dev Tools"}, ""},
		"two maps":      {[]string{"Infra — the cluster", "Notes"}, ""},
		"subtitle mix":  {[]string{"Infra — the cluster", "Notes", "Clients"}, "1 with a subtitle and 2 without"},
		"case mix":      {[]string{"Smart Home", "Operational backlog", "Clients"}, "1 in Title Case and 1 in sentence case"},
		"acronyms skip": {[]string{"AI Tools", "DNS and VPN", "Home Lab"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			k := tempKB(t)
			// Folders follow the titles (D315 flags a title its folder does not echo).
			folders := make([]string, len(tc.titles))
			for i, title := range tc.titles {
				folders[i] = slugOf(subtitleSep.Split(title, 2)[0])
			}
			for i, title := range tc.titles {
				writeFile(t, k.DataRoot(), folders[i]+"/_map.md", "---\ntype: Map\ntitle: "+title+"\n---\n")
			}
			got := itemsOf(review(t, k), ReviewMapNaming)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected: %+v", got)
				}
				return
			}
			if len(got) != 1 || len(got[0].Concepts) != len(tc.titles) || !slices.Contains(got[0].Concepts, folders[0]+"/_map") ||
				!strings.Contains(got[0].Evidence, tc.want) || !strings.Contains(got[0].Evidence, fmt.Sprintf("%q", tc.titles[0])) {
				t.Fatalf("item: %+v", got)
			}
			if vis := FilterReview(got, func(string) bool { return true }, false); len(vis) != 0 {
				t.Fatalf("a restricted caller sees map titles: %+v", vis)
			}
		})
	}
}

// TestReviewMapNamingIndividual (D315): a map title poor on its own is
// flagged even when the set is consistent, with the reason in the evidence.
func TestReviewMapNamingIndividual(t *testing.T) {
	t.Parallel()
	long := "Everything we know about the cluster and its nodes"
	for name, tc := range map[string]struct {
		folders, titles []string
		want            string
	}{
		"clean":          {[]string{"infra", "clients", "notes"}, []string{"Infra", "Clients", "Notes"}, ""},
		"long title":     {[]string{"infra", "clients", "notes"}, []string{"Infra", "Clients", long}, "50 characters; map titles are 1-3 words"},
		"long subtitles": {[]string{"infra", "clients", "notes"}, []string{"Infra — the cluster and its nodes", "Clients — who we work for here", "Notes — whatever comes to mind"}, "subtitle is a description, not a qualifier"},
		// A title its folder does not echo is the write's warning only
		// (MapTitleIssues): no page state could close it (D907).
		"folder mismatch": {[]string{"infra", "clients", "notes"}, []string{"Infra", "Clients", "Ricerche"}, ""},
		"folder prefix":   {[]string{"managed-services", "clients", "notes"}, []string{"Managed", "Clients", "Notes"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			k := tempKB(t)
			for i, title := range tc.titles {
				writeFile(t, k.DataRoot(), tc.folders[i]+"/_map.md", "---\ntype: Map\ntitle: "+title+"\n---\n")
			}
			got := itemsOf(review(t, k), ReviewMapNaming)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected: %+v", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0].Evidence, tc.want) {
				t.Fatalf("item: %+v", got)
			}
		})
	}
}

// TestReviewZombieSharedOrigin: a retired concept three open ones link is
// their origin. They get one item naming it first, while a concept's own
// retired subject still gets its own item.
func TestReviewZombieSharedOrigin(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "b/_map.md", "---\ntype: Map\ntitle: B\n---\n")
	writeFile(t, k.DataRoot(), "b/oldlist.md", "---\ntype: Topic\ntitle: Old list\nstatus: deprecated\n---\n# Old list\n")
	writeFile(t, k.DataRoot(), "b/gone.md", "---\ntype: Service\ntitle: Gone\nstatus: deprecated\n---\n# Gone\n")
	for _, n := range []string{"t1", "t2", "t3"} {
		extra := ""
		if n == "t1" {
			extra = " About [gone](gone.md)."
		}
		writeFile(t, k.DataRoot(), "b/"+n+".md", "---\ntype: Task\ntitle: "+n+"\nstatus: open\n---\n# "+n+"\n\n## Origin\n\nFrom [the old list](oldlist.md)."+extra+"\n")
	}
	got := itemsOf(review(t, k), ReviewZombie)
	if len(got) != 2 {
		t.Fatalf("want one shared item and one own item: %+v", got)
	}
	var shared, own ReviewItem
	for _, it := range got {
		if it.Concepts[0] == "b/oldlist" {
			shared = it
		} else {
			own = it
		}
	}
	if len(shared.Concepts) != 4 || shared.Weight != 3 {
		t.Fatalf("shared origin item: %+v", shared)
	}
	if own.Concepts[0] != "b/t1" || !strings.Contains(own.Evidence, "b/gone") || strings.Contains(own.Evidence, "oldlist") {
		t.Fatalf("own subject item: %+v", own)
	}
}

// TestReviewDuplicateSkipsNamedSatellite: a satellite titled "<parent> — part"
// is the split concept_expand made, not a duplicate of its parent.
func TestReviewDuplicateSkipsNamedSatellite(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.DataRoot(), "m/plan/index.md", "---\ntype: Topic\ntitle: Operational evolution plan\n---\n# Plan\n")
	writeFile(t, k.DataRoot(), "m/plan/phases.md", "---\ntype: Topic\ntitle: Operational evolution plan — Phases\n---\n# Phases\n")
	if got := itemsOf(review(t, k), ReviewDuplicate); len(got) != 0 {
		t.Fatalf("satellite named after its parent: %+v", got)
	}
}

// D314: a template's table row is boilerplate, and the evidence keeps the
// code spans the comparison key masks.
func TestRepeatedFact_TemplateTableRowExempt(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.Root, "templates/svc.md", "---\ntype: Note\n---\n| Header one of it | Header two of it |\n| --- | --- |\n| image | on the registry (see the template note) |\n")
	for i := 0; i < 3; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C%d\n---\n| Header one of it | Header two of it |\n| --- | --- |\n| image | on the registry (see the template note) |\n| backup-host | nightly at 02:00 and kept fourteen days |\n", i))
	}
	got := itemsOf(review(t, k), ReviewRepeatedFact)
	if len(got) != 1 || !strings.Contains(got[0].Evidence, "backup-host") {
		t.Fatalf("want only the non-template row: %+v", got)
	}
}

func TestRepeatedFact_EvidencePreservesCodeSpans(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for i := 0; i < 3; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C%d\n---\n| image | pulled on the shared registry host `nexus.example.com` |\n| other | row |\n", i))
	}
	got := itemsOf(review(t, k), ReviewRepeatedFact)
	if len(got) != 1 || !strings.Contains(got[0].Evidence, "nexus.example.com") {
		t.Fatalf("evidence lost the code span: %+v", got)
	}
}

// TestRepeatedFact_CodeSpansDistinguishLines (#1406): lines that differ only in
// their inline code are different facts; the identical full line still is one.
func TestRepeatedFact_CodeSpansDistinguishLines(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for i := 0; i < 3; i++ {
		differ := fmt.Sprintf("**Release observed:** backend `v%d.0` through `v%d.5`, as seen on the host.\n", i, i)
		same := "**Rollout noted:** backend `v9.0` through `v9.5`, as seen on the host.\n"
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/c%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: C%d\n---\n%s%s", i, differ, same))
	}
	got := itemsOf(review(t, k), ReviewRepeatedFact)
	if len(got) != 1 || !strings.Contains(got[0].Evidence, "Rollout noted") || got[0].Weight != 3 {
		t.Fatalf("want only the identical line: %+v", got)
	}
}

// TestStatusReclassify (D321): a proposal per active journal entry, from
// deterministic signals; none where the journal declares active open.
func TestStatusReclassify(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
	writeFile(t, k.DataRoot(), "o/_map.md", "---\ntype: Map\ntitle: O\nkind: journal\nopen_statuses: [active]\n---\n")
	page := func(rel, typ, body string) {
		writeFile(t, k.DataRoot(), rel, "---\ntype: "+typ+"\ntitle: T\nstatus: active\n---\n# T\n\n"+body)
	}
	page("j/assess.md", "Assessment", "text\n")
	page("j/closed.md", "Note", "## Esito\n\nfatto\n")
	page("j/todo.md", "Note", "- [ ] open item\n")
	page("j/wait.md", "Note", "Siamo in attesa di una risposta.\n")
	page("j/none.md", "Note", "nothing\n")
	page("o/a.md", "Note", "- [ ] open item\n")
	got := itemsOf(review(t, k), ReviewStatusReclassify)
	want := map[string]string{
		"j/assess": "set status to reference", "j/closed": "set status to done", "j/todo": "set status to in-progress",
		"j/wait": "set status to blocked", "j/none": "no deterministic signal",
	}
	if len(got) != len(want) {
		t.Fatalf("items: %+v", got)
	}
	for _, it := range got {
		w, ok := want[it.Concepts[0]]
		if !ok || !strings.HasPrefix(it.SuggestedAction, w) {
			t.Errorf("%s: %q, want prefix %q", it.Concepts[0], it.SuggestedAction, w)
		}
	}
}

// D345: a precedent cited in prose is history, not a dependency.
func TestReviewZombieOnlyOriginSections(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "b/_map.md", "---\ntype: Map\ntitle: B\n---\n")
	writeFile(t, k.DataRoot(), "b/old.md", "---\ntype: Topic\ntitle: Old\nstatus: deprecated\n---\n# Old\n")
	open := func(name, body string) {
		writeFile(t, k.DataRoot(), "b/"+name+".md", "---\ntype: Task\ntitle: "+name+"\nstatus: open\n---\n# "+name+"\n\n"+body)
	}
	open("prose", "Same pattern as [old](old.md).\n")
	open("english", "## Depends on (draft)\n\n[old](old.md)\n")
	open("italian", "## Origine\n\n[old](old.md)\n\n### Nota\n\nx\n")
	open("fenced", "## Origin\n\n```\n[old](old.md)\n```\n")
	open("after", "## Origin\n\nnone\n\n## Notes\n\n[old](old.md)\n")
	open("both", "See [old](old.md).\n\n## Blocked by\n\n[old](old.md)\n")
	items := itemsOf(review(t, k), ReviewZombie)
	for id, want := range map[string]bool{"b/prose": false, "b/english": true, "b/italian": true, "b/fenced": false, "b/after": false, "b/both": true} {
		if got := names(items, id); got != want {
			t.Errorf("%s: zombie = %v, want %v (%+v)", id, got, want, items)
		}
	}
}

func TestReviewZombieSharedOriginNeedsOriginSections(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "b/_map.md", "---\ntype: Map\ntitle: B\n---\n")
	writeFile(t, k.DataRoot(), "b/old.md", "---\ntype: Topic\ntitle: Old\nstatus: deprecated\n---\n# Old\n")
	for _, n := range []string{"t1", "t2", "t3"} {
		writeFile(t, k.DataRoot(), "b/"+n+".md", "---\ntype: Task\ntitle: "+n+"\nstatus: open\n---\n# "+n+"\n\nFrom [old](old.md).\n")
	}
	if got := itemsOf(review(t, k), ReviewZombie); len(got) != 0 {
		t.Fatalf("prose links must not group: %+v", got)
	}
}

func TestReviewDuplicateSkipsSeriesPages(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for id, title := range map[string]string{
		"archive-2026-q2": "Archived incidents — 2026 Q2", "archive-2026-q3": "Archived incidents — 2026 Q3",
		"2026-08": "Journal 2026-08", "2026-09": "Journal 2026-09",
		"spec-v1": "Gateway spec v1", "spec-v2": "Gateway spec v2",
		"x-a": "Network backup plan", "y-b": "Network backup plan",
		"notes-a": "Backup plan 2026 Q2", "other-b": "Backup plan 2026 Q3",
		"word-a": "Disk image 2026 Q2", "word-b": "Disk image 2026 Q3 draft",
	} {
		writeFile(t, k.DataRoot(), "m/"+id+".md", "---\ntype: Note\ntitle: "+title+"\n---\n")
	}
	got := map[string]bool{}
	for _, it := range itemsOf(review(t, k), ReviewDuplicate) {
		got[strings.Join(it.Concepts, "|")] = true
	}
	want := map[string]bool{"m/x-a|m/y-b": true, "m/notes-a|m/other-b": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate items = %v, want %v", got, want)
	}
}

func TestSeriesSiblings(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ta, ia, tb, ib string
		want           bool
	}{
		{"Archive 2026 Q2", "j/archive-2026-q2", "Archive 2026 Q3", "j/archive-2026-q3", true},
		{"Spec v1", "m/spec-v1", "Spec v2", "m/spec_v2", true},
		{"Archive 2026 Q2", "j/a", "Archive 2026 Q3", "j/b", false},
		{"Archive 2026 Q2", "j/x-q2", "Archive 2026 Q2", "j/y-q2", false},
		{"Plan", "m/plan", "Plan", "m/plan2", false},
		{"Archive Q2", "j/archive-q2", "Archive Q3 draft", "j/archive-q3", false},
		{"Archive Q2", "j/archive-q2", "Archive Q3", "j/archive-q3-x", false},
		{"", "a-1", "", "a-2", false},
		{"Archive Q2", "", "Archive Q3", "", false},
	} {
		if got := SeriesSiblings(c.ta, c.ia, c.tb, c.ib); got != c.want {
			t.Errorf("SeriesSiblings(%q,%q,%q,%q) = %v, want %v", c.ta, c.ia, c.tb, c.ib, got, c.want)
		}
	}
}

func TestQualifierSiblings(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ta, ia, tb, ib string
		want           bool
	}{
		{"Weakness w-100 Python", "w/w-100/python", "Weakness w-100 Rust", "w/w-100/rust", true},
		{"Weakness w-100 Python", "w/w-100/lang_python", "Weakness w-100 Rust", "w/w-100/lang-rust", true},
		{"Weakness w-100 Python", "w/w-100/python", "Weakness w-100 mitigation Rust", "w/w-100/rust", false},
		{"Weakness w-100 Python", "w/w-100/python", "Weakness w-100 Rust", "w/w-200/rust", false},
		{"Weakness Python", "w/python", "Weakness Python", "w/python", false},
		{"Weakness Python", "python", "Weakness Rust", "rust", false},
		{"Foo Sync", "m/foo-sync", "Foo Group Sync", "m/foo-group-sync", false},
		{"Weakness Python", "w/python", "Weakness Python", "w/rust", false},
	} {
		if got := QualifierSiblings(c.ta, c.ia, c.tb, c.ib); got != c.want {
			t.Errorf("QualifierSiblings(%q,%q,%q,%q) = %v, want %v", c.ta, c.ia, c.tb, c.ib, got, c.want)
		}
	}
}

func TestReviewDuplicateSkipsQualifierSiblings(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for id, title := range map[string]string{
		"weak/w-100/python": "Weakness w-100 injection Python", "weak/w-100/rust": "Weakness w-100 injection Rust",
		"two/a/python": "Weakness w-100 injection Python", "two/b/rust": "Weakness w-100 injection Rust",
	} {
		writeFile(t, k.DataRoot(), "m/"+id+".md", "---\ntype: Note\ntitle: "+title+"\n---\n")
	}
	got := map[string]bool{}
	for _, it := range itemsOf(review(t, k), ReviewDuplicate) {
		got[strings.Join(it.Concepts, "|")] = true
	}
	for pair := range got {
		if strings.HasPrefix(pair, "m/weak/") {
			t.Errorf("qualifier siblings listed: %s", pair)
		}
	}
	if !got["m/two/a/python|m/two/b/rust"] {
		t.Errorf("pages of different parents must stay candidates: %v", got)
	}
}

func TestMapTitleIssues(t *testing.T) {
	t.Parallel()
	if got := MapTitleIssues("infra", "Infra"); len(got) != 0 {
		t.Fatalf("short matching title flagged: %v", got)
	}
	if got := MapTitleIssues("infra", "Infrastructure and everything that runs on the cluster"); len(got) == 0 {
		t.Fatal("long title not flagged")
	}
	if got := MapTitleIssues("infra", "Cooking"); len(got) != 1 {
		t.Fatalf("folder mismatch = %v", got)
	}
}

// The hand-written word scanner answers exactly what the regexps it replaces
// answer (glossaryItems).
func TestASCIIWordsMatchRegexps(t *testing.T) {
	t.Parallel()
	texts := []string{
		"", "plain words only", "9abc a9b X Y2K HTTPS2 ABCDEFGHI KubeCtl Kubectl kubeCtl",
		"àèì naïve Straße — DevOps, GitOps; mTLS IPv6 OAuth2 iOS A B1 Z_9 x__y",
		"https://example.com/a?b=c ArgoCD's `code` MongoDB.\nNEWLINE\tTAB",
	}
	for _, text := range texts {
		got, want := asciiWords(text), wordRe.FindAllString(text, -1)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("asciiWords(%q) = %q, want %q", text, got, want)
		}
		for _, w := range want {
			if isAcronym(w) != acronymRe.MatchString(w) {
				t.Errorf("isAcronym(%q) = %v", w, isAcronym(w))
			}
			if isMixedCase(w) != mixedCaseRe.MatchString(w) {
				t.Errorf("isMixedCase(%q) = %v", w, isMixedCase(w))
			}
		}
	}
}

// D854: a pair each page links the other is closed; every exclusion is
// pinned by its own case.
func TestReviewDuplicateLinkedPair(t *testing.T) {
	t.Parallel()
	const mapFile = "---\ntype: Map\ntitle: M\n---\n"
	page := func(title, body string) string {
		return "---\ntype: Note\ntitle: " + title + "\n---\n# " + title + "\n\n" + body + "\n"
	}
	res := func(title, body string) string {
		return "---\ntype: Service\ntitle: " + title + "\nresource: https://example.com/gw\n---\n# " + title + "\n\n" + body + "\n"
	}
	cases := []struct {
		name    string
		files   map[string]string
		want    string // joined ids of the expected item, "" for none
		action  string // substring of suggested_action
		noMatch string // substring the action must not have
	}{
		{"unlinked", map[string]string{
			"m/foo-sync.md": page("Foo Sync", "Plain."), "m/foo-group-sync.md": page("Foo Group Sync", "Plain."),
		}, "m/foo-group-sync|m/foo-sync", "link each to the other", ""},
		{"linked both ways", map[string]string{
			"m/foo-sync.md":       page("Foo Sync", "See [group](foo-group-sync.md)."),
			"m/foo-group-sync.md": page("Foo Group Sync", "See [sync](foo-sync.md)."),
		}, "", "", ""},
		{"one way", map[string]string{
			"m/foo-sync.md":       page("Foo Sync", "See [group](foo-group-sync.md)."),
			"m/foo-group-sync.md": page("Foo Group Sync", "Plain."),
		}, "m/foo-group-sync|m/foo-sync", "link each to the other", ""},
		{"listed only by the map index", map[string]string{
			"m/foo-sync.md": page("Foo Sync", "Plain."), "m/foo-group-sync.md": page("Foo Group Sync", "Plain."),
			"m/index.md": "# M\n\n- [Foo Sync](foo-sync.md)\n- [Foo Group Sync](foo-group-sync.md)\n",
		}, "m/foo-group-sync|m/foo-sync", "link each to the other", ""},
		{"links inside code fences", map[string]string{
			"m/foo-sync.md":       page("Foo Sync", "```\n[group](foo-group-sync.md)\n```"),
			"m/foo-group-sync.md": page("Foo Group Sync", "```\n[sync](foo-sync.md)\n```"),
		}, "m/foo-group-sync|m/foo-sync", "link each to the other", ""},
		{"expanded concept through its index", map[string]string{
			"m/foo-sync.md":               page("Foo Sync", "See [group](foo-group-sync/index.md)."),
			"m/foo-group-sync/index.md":   page("Foo Group Sync", "See [sync](../foo-sync.md)."),
			"m/foo-group-sync/details.md": page("Rollout checklist", "Unrelated."),
		}, "", "", ""},
		{"same words, linked both ways", map[string]string{
			"m/backup-restore.md": page("Backup restore procedure", "See [other](restore-backup.md)."),
			"m/restore-backup.md": page("The restore of a backup procedure", "See [other](backup-restore.md)."),
		}, "m/backup-restore|m/restore-backup", "retitle one", ""},
		{"parent and satellite linked both ways", map[string]string{
			"m/x.md":   page("Alpha beta gamma", "See [part](x/y.md)."),
			"m/x/y.md": page("Gamma beta alpha delta", "See [whole](../x.md)."),
		}, "m/x|m/x/y", "concept_merge m/x/y into its parent m/x", ""},
		{"resource group of two, linked", map[string]string{
			"m/gw-one.md": res("Gateway one", "See [two](gw-two.md)."),
			"m/gw-two.md": res("Gateway two", "See [one](gw-one.md)."),
		}, "", "", ""},
		{"resource group of three, one pair linked", map[string]string{
			"m/gw-one.md":   res("Gateway one", "See [two](gw-two.md)."),
			"m/gw-two.md":   res("Gateway two", "See [one](gw-one.md)."),
			"m/gw-three.md": res("Gateway three", "Plain."),
		}, "m/gw-one|m/gw-three|m/gw-two", "link each to the other", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := tempKB(t)
			writeFile(t, k.DataRoot(), "m/_map.md", mapFile)
			for p, body := range tc.files {
				writeFile(t, k.DataRoot(), p, body)
			}
			dups := itemsOf(review(t, k), ReviewDuplicate)
			if tc.want == "" {
				if len(dups) != 0 {
					t.Fatalf("want no item: %+v", dups)
				}
				return
			}
			if len(dups) != 1 || strings.Join(dups[0].Concepts, "|") != tc.want {
				t.Fatalf("want one item %q: %+v", tc.want, dups)
			}
			if !strings.Contains(dups[0].SuggestedAction, tc.action) || (tc.noMatch != "" && strings.Contains(dups[0].SuggestedAction, tc.noMatch)) {
				t.Fatalf("action %q, want %q", dups[0].SuggestedAction, tc.action)
			}
		})
	}
}

// lessonKB is a journal j holding the archived entry j/e (content given) and a
// map ref for the live pages that may link it.
func lessonKB(t *testing.T, entry string) *kb.KB {
	t.Helper()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
	writeFile(t, k.DataRoot(), "ref/_map.md", "---\ntype: Map\ntitle: Ref\n---\n")
	writeFile(t, k.DataRoot(), "j/e.md", entry)
	return k
}

const archivedEntry = "---\ntype: Note\ntitle: E\nstatus: archived\ntimestamp: 2026-07-01\n---\n# E\n"

func TestReviewLessonUnpromoted(t *testing.T) {
	t.Parallel()
	link := "\nSee [E](../j/e.md).\n"
	cases := []struct {
		name  string
		entry string
		extra map[string]string
		want  bool
	}{
		{"no inbound link", archivedEntry, nil, true},
		{"live topic of another map", archivedEntry, map[string]string{"ref/p.md": "---\ntype: Topic\ntitle: P\n---\n# P\n" + link}, false},
		{"only another journal entry", archivedEntry, map[string]string{"j/f.md": "---\ntype: Note\ntitle: F\n---\n# F\n\nSee [E](e.md).\n"}, true},
		{"only a digest", archivedEntry, map[string]string{"ref/d.md": "---\ntype: digest\ntitle: D\n---\n# D\n" + link}, true},
		{"only a deprecated page", archivedEntry, map[string]string{"ref/p.md": "---\ntype: Topic\ntitle: P\nstatus: deprecated\n---\n# P\n" + link}, true},
		{"no durable lessons header", "---\ntype: Note\ntitle: E\nstatus: archived\ntimestamp: 2026-07-01\n---\n> Archived 2026-07-01: No Durable Lessons.\n\n# E\n", nil, false},
		{"header only in a code span", "---\ntype: Note\ntitle: E\nstatus: archived\ntimestamp: 2026-07-01\n---\n# E\n\n```\n> Archived 2026-07-01: no durable lessons.\n```\n", nil, true},
		{"closed, not archived", "---\ntype: Note\ntitle: E\nstatus: done\ntimestamp: 2026-07-01\n---\n# E\n", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k := lessonKB(t, tc.entry)
			for p, c := range tc.extra {
				writeFile(t, k.DataRoot(), p, c)
			}
			got := names(itemsOf(review(t, k), ReviewLessonUnpromoted), "j/e")
			if got != tc.want {
				t.Fatalf("lesson_unpromoted for j/e = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("archived page of a non-journal map", func(t *testing.T) {
		k := lessonKB(t, archivedEntry)
		writeFile(t, k.DataRoot(), "ref/old.md", archivedEntry)
		if got := itemsOf(review(t, k), ReviewLessonUnpromoted); names(got, "ref/old") {
			t.Fatalf("non-journal archived page listed: %+v", got)
		}
	})
	t.Run("deterministic and filtered", func(t *testing.T) {
		k := lessonKB(t, archivedEntry)
		a := itemsOf(review(t, k), ReviewLessonUnpromoted)
		b := itemsOf(review(t, k), ReviewLessonUnpromoted)
		if len(a) != 1 || !reflect.DeepEqual(a, b) {
			t.Fatalf("not byte-identical: %+v vs %+v", a, b)
		}
		if a[0].Weight <= 0 {
			t.Fatalf("weight should be the age in days: %+v", a[0])
		}
		if got := FilterReview(a, func(string) bool { return false }, true); len(got) != 0 {
			t.Fatalf("hidden entry still listed: %+v", got)
		}
	})
}

// indexKB is a map m with pages a and b whose curated index carries the given
// text under "## New pages".
func indexKB(t *testing.T, entries string) *kb.KB {
	t.Helper()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.DataRoot(), "m/a.md", "---\ntype: Note\ntitle: A\n---\n# A\n")
	writeFile(t, k.DataRoot(), "m/b.md", "---\ntype: Note\ntitle: B\n---\n# B\n")
	writeFile(t, k.DataRoot(), "m/index.md", "# M\n\n## Services\n\n- [Old](a.md)\n\n"+kb.NewPagesHeading+"\n\n"+entries)
	return k
}

func TestReviewIndexUnclassified(t *testing.T) {
	t.Parallel()
	t.Run("two entries, one item", func(t *testing.T) {
		got := itemsOf(review(t, indexKB(t, "- [A](a.md)\n- [B](b.md)\n")), ReviewIndexUnclassified)
		if len(got) != 1 || !reflect.DeepEqual(got[0].Concepts, []string{"m/a", "m/b"}) || !strings.Contains(got[0].Evidence, "2 entries") || got[0].Weight != 2 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("one moved, other still listed", func(t *testing.T) {
		k := indexKB(t, "- [B](b.md)\n")
		got := itemsOf(review(t, k), ReviewIndexUnclassified)
		if len(got) != 1 || !reflect.DeepEqual(got[0].Concepts, []string{"m/b"}) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("both moved", func(t *testing.T) {
		k := indexKB(t, "")
		writeFile(t, k.DataRoot(), "m/index.md", "# M\n\n## Services\n\n- [A](a.md)\n- [B](b.md)\n")
		if got := itemsOf(review(t, k), ReviewIndexUnclassified); len(got) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("generated index", func(t *testing.T) {
		k := indexKB(t, "- [A](a.md)\n")
		writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\nindex: generated\n---\n")
		if got := itemsOf(review(t, k), ReviewIndexUnclassified); len(got) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("dead link not listed", func(t *testing.T) {
		got := itemsOf(review(t, indexKB(t, "- [A](a.md)\n- [Gone](gone.md)\n")), ReviewIndexUnclassified)
		if len(got) != 1 || !reflect.DeepEqual(got[0].Concepts, []string{"m/a"}) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("another heading after the section ends it", func(t *testing.T) {
		k := indexKB(t, "- [A](a.md)\n\n## Later\n\n- [B](b.md)\n")
		got := itemsOf(review(t, k), ReviewIndexUnclassified)
		if len(got) != 1 || !reflect.DeepEqual(got[0].Concepts, []string{"m/a"}) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("capped at 20, total in the evidence", func(t *testing.T) {
		k := indexKB(t, "")
		var sb strings.Builder
		for i := 0; i < 25; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/p%02d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: P%d\n---\n# P\n", i))
			fmt.Fprintf(&sb, "- [P%d](p%02d.md)\n", i, i)
		}
		writeFile(t, k.DataRoot(), "m/index.md", "# M\n\n"+kb.NewPagesHeading+"\n\n"+sb.String())
		got := itemsOf(review(t, k), ReviewIndexUnclassified)
		if len(got) != 1 || len(got[0].Concepts) != 20 || !strings.Contains(got[0].Evidence, "25 entries") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("filter keeps the visible entries and recounts", func(t *testing.T) {
		items := itemsOf(review(t, indexKB(t, "- [A](a.md)\n- [B](b.md)\n")), ReviewIndexUnclassified)
		got := FilterReview(items, func(id string) bool { return id != "m/b" }, true)
		if len(got) != 1 || !reflect.DeepEqual(got[0].Concepts, []string{"m/a"}) || got[0].Weight != 1 || !strings.Contains(got[0].Evidence, "1 entry") {
			t.Fatalf("got %+v", got)
		}
		if got := FilterReview(items, func(string) bool { return false }, true); len(got) != 0 {
			t.Fatalf("no visible entry, item kept: %+v", got)
		}
	})
	t.Run("filter does not leak a hidden entry past the cap", func(t *testing.T) {
		k := indexKB(t, "")
		var sb strings.Builder
		for i := 0; i < 25; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/p%02d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: P%d\n---\n# P\n", i))
			fmt.Fprintf(&sb, "- [P%d](p%02d.md)\n", i, i)
		}
		writeFile(t, k.DataRoot(), "m/index.md", "# M\n\n"+kb.NewPagesHeading+"\n\n"+sb.String())
		items := itemsOf(review(t, k), ReviewIndexUnclassified)
		got := FilterReview(items, func(id string) bool { return id != "m/p24" }, true)
		if len(got) != 1 || len(got[0].Concepts) != 20 || !strings.Contains(got[0].Evidence, "24 entries") || strings.Contains(got[0].Evidence, "25") || got[0].Weight != 24 {
			t.Fatalf("got %+v", got)
		}
	})
}

// #1194: the banner the harvest writes on an archived entry is a status line,
// not a repeated fact; the same line on live pages still is one.
func TestRepeatedFact_ArchivalBannerExempt(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	banner := "> Archived 2026-10-01: no durable lessons."
	for i := 0; i < 3; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("j/e%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: E%d\nstatus: archived\n---\n%s\n\n# E%d\n\nBody %d.\n", i, banner, i, i))
	}
	if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 0 {
		t.Fatalf("the archival banner of archived entries is not a repeated fact: %+v", got)
	}
	// #2072: the leading blockquote is the page's status line whatever the status.
	for i := 0; i < 3; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/p%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: P%d\n---\n%s\n", i, banner))
	}
	if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 0 {
		t.Fatalf("a leading banner on live pages is not a repeated fact: %+v", got)
	}
	// Below an H2 the same line is a fact again.
	for i := 0; i < 3; i++ {
		writeFile(t, k.DataRoot(), fmt.Sprintf("m/p%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: P%d\n---\n## Notes\n\n%s\n", i, banner))
	}
	got := itemsOf(review(t, k), ReviewRepeatedFact)
	if len(got) != 1 || strings.Join(got[0].Concepts, ",") != "m/p0,m/p1,m/p2" {
		t.Fatalf("the line after an H2 on three pages is still a repeated fact: %+v", got)
	}
}

// #2072: a finished page's first paragraph line above the first H2 records its
// outcome; the same line mid-body, or on live pages, is still a fact.
func TestRepeatedFact_OutcomeLineExempt(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	line := "Closed without running it on 2026-01-02 by the user's decision."
	put := func(status, body string) {
		for i := 0; i < 3; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/t%d.md", i), fmt.Sprintf("---\ntype: Task\ntitle: T%d\nstatus: %s\n---\n%s", i, status, body))
		}
	}
	for _, st := range []string{"done", "superseded", "archived", "cancelled", "rejected", "merged", "dismesso"} {
		put(st, "# T\n\n"+line+"\n\n## Notes\n\nBody.\n")
		if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 0 {
			t.Fatalf("status %s: the outcome line is not a repeated fact: %+v", st, got)
		}
	}
	put("done", "# T\n\n## Notes\n\n"+line+"\n")
	if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 1 {
		t.Fatalf("the line after an H2 is still a repeated fact: %+v", got)
	}
	put("done", "# T\n\n- "+line+"\n")
	if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 1 {
		t.Fatalf("a list item is not an outcome line, it is still a fact: %+v", got)
	}
	put("open", "# T\n\n"+line+"\n")
	if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 1 {
		t.Fatalf("on an open page the first line is a fact: %+v", got)
	}
}

// TestRepeatedFact_JournalPagesDoNotCount (#1406): a line shared by journal and
// non-journal pages is reported only if enough concepts outside journals carry it.
func TestRepeatedFact_JournalPagesDoNotCount(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	writeFile(t, k.DataRoot(), "j/_map.md", "---\ntype: Map\ntitle: J\nkind: journal\n---\n")
	line := "The nightly job runs at 02:00 and copies the data to the backup host.\n"
	put := func(id string) {
		writeFile(t, k.DataRoot(), id+".md", "---\ntype: Note\ntitle: T\n---\n"+line)
	}
	for _, id := range []string{"j/a", "j/b", "j/c", "m/a", "m/b"} {
		put(id)
	}
	if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 0 {
		t.Fatalf("two non-journal owners are under the threshold: %+v", got)
	}
	put("m/c")
	got := itemsOf(review(t, k), ReviewRepeatedFact)
	if len(got) != 1 || got[0].Weight != 3 || strings.Contains(strings.Join(got[0].Concepts, ","), "j/") {
		t.Fatalf("want three non-journal owners only: %+v", got)
	}
}

func TestQualifiedSatellite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		a, b okf.ConceptID
		ta   string
		tb   string
		want bool
	}{
		{"variant", "m/vuln-1", "m/vuln-1/lang-a-vuln-1", "Vulnerability 1", "Lang-A Vulnerability 1", true},
		{"variant segment carries word", "m/vuln-1", "m/vuln-1/lang-vulnerability-1", "Vulnerability 1", "Lang Vulnerability 1", true},
		{"multi-word addition", "m/vuln-1", "m/vuln-1/lang-a-vulnerability-1", "Vulnerability 1", "Lang A Vulnerability 1", true},
		{"one word outside", "m/vuln-1", "m/vuln-1/lang-vulnerability-1", "Vulnerability 1", "Lang Extra Vulnerability 1", false},
		{"same words", "m/vuln-1", "m/vuln-1/vulnerability-1", "Vulnerability 1", "Vulnerability 1", false},
		{"parent tokens not contained", "m/vuln-1", "m/vuln-1/lang-other", "Vulnerability 1", "Lang Other", false},
		{"siblings", "m/a", "m/b", "Vulnerability 1", "Lang Vulnerability 1", false},
		{"three-level child", "m/vuln-1", "m/vuln-1/x/lang-vulnerability-1", "Vulnerability 1", "Lang Vulnerability 1", false},
	}
	for _, c := range cases {
		titles := map[okf.ConceptID]string{c.a: c.ta, c.b: c.tb}
		if got := qualifiedSatellite(c.a, c.b, titles); got != c.want {
			t.Errorf("%s: qualifiedSatellite = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestReviewDuplicateSkipsQualifiedSatellite(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	for id, title := range map[string]string{
		"vuln-1":                        "Vulnerability 1",
		"vuln-1/lang-a-vulnerability-1": "Lang-A Vulnerability 1",
		"secrets":                       "Secrets and Credential Management",
		"secrets/management":            "Secrets Management",
	} {
		writeFile(t, k.DataRoot(), "m/"+id+".md", "---\ntype: Task\ntitle: "+title+"\n---\n")
	}
	var got []string
	for _, it := range itemsOf(review(t, k), ReviewDuplicate) {
		got = append(got, strings.Join(it.Concepts, "|"))
	}
	if want := []string{"m/secrets|m/secrets/management"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate items = %v, want %v", got, want)
	}
}

// TestRepeatedFact_DatedListItemExempt (#2565): a list item that opens with an
// ISO date is the page's own history line; the same words without the date, a
// table row and a mid-line date still count.
func TestRepeatedFact_DatedListItemExempt(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	put := func(line string) {
		for i := 0; i < 3; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/t%d.md", i), fmt.Sprintf("---\ntype: Task\ntitle: T%d\nstatus: open\n---\n# T\n\n## History\n\n%s\n", i, line))
		}
	}
	const tail = "tag removed ([[decisions/d-1-example]])"
	for _, line := range []string{"- 2026-12-03: " + tail, "1. 2026-12-03: " + tail, "*   2026-12-03 " + tail} {
		put(line)
		if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 0 {
			t.Fatalf("%q: a dated list item is not a repeated fact: %+v", line, got)
		}
		if got, _ := AddedRepeatedFacts(k, "m/t0", "", line, 20, allLookup(t, k, nil)); len(got) != 0 {
			t.Fatalf("%q: no write-time finding either: %+v", line, got)
		}
	}
	for _, line := range []string{"- " + tail + " on every page", "| 2026-12-03 | " + tail + " |", "- see 2026-12-03: " + tail} {
		put(line)
		if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != 1 {
			t.Fatalf("%q: still a repeated fact: %+v", line, got)
		}
	}
}

// TestRepeatedFact_LabelledWikiLinkExempt (#2895): a label of one or two words
// ahead of wiki-links is the link the advice asks for; words beyond the label,
// a long or spaceless sentence and a code span keep the line a fact.
func TestRepeatedFact_LabelledWikiLinkExempt(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\n---\n")
	const link = "[[area/hub-of-the-whole-release-process]]"
	const alias = "[[area/hub|The page: how a release is cut and shipped]]"
	lookup := func(string) []okf.ConceptID { return []okf.ConceptID{"m/t1", "m/t2"} }
	check := func(line string, want int) {
		t.Helper()
		if len(line) < repeatedFactMinBytes {
			t.Fatalf("%q is under repeatedFactMinBytes: the case proves nothing", line)
		}
		for i := 0; i < 20; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("m/t%d.md", i), fmt.Sprintf("---\ntype: Note\ntitle: T%d\n---\n# T\n\n%s\n", i, line))
		}
		if got := itemsOf(review(t, k), ReviewRepeatedFact); len(got) != want {
			t.Errorf("%q: review items %d, want %d", line, len(got), want)
		}
		if got, _ := AddedRepeatedFacts(k, "m/t0", "", line, 20, lookup); len(got) != want {
			t.Errorf("%q: write-time findings %d, want %d", line, len(got), want)
		}
	}
	for _, line := range []string{
		"Release: " + link,
		"- Release: " + alias,
		"* Vedi anche: " + link + ", " + alias + ".",
		"**Release:** " + link,
		"**Release**: " + link,
		"1. Unit\u00e0 responsabile: " + link,
		"Unita\u0300 responsabile: " + link, // decomposed accent
		"D\u00e9cision li\u00e9e\u00a0: " + link,
		"\u0421\u043c. \u0442\u0430\u043a\u0436\u0435: " + link, // Cyrillic
		"\u30ea\u30ea\u30fc\u30b9\u624b\u9806\uff1a" + link,     // Japanese, full-width colon
		"Release: [[area/hub-of-the-release|`make release` guide]]",
	} {
		check(line, 0)
	}
	for _, line := range []string{
		"Release: " + link + " is frozen for the audit",
		"Release: 0.33 " + link,
		"Release: `make release` " + link,
		"[[services/payments-gateway]] depends on: [[infra/cluster-east]]",
		"[[services/payments-gateway-production]] is deprecated:",
		"The release process lives: " + link,
		"Release " + link + " and nothing else",
		"Configurazione dell'infrastruttura: " + link,
		strings.Repeat("\u672c", linkLabelMaxRunes+1) + "\uff1a" + link,
	} {
		check(line, 1)
	}
}
