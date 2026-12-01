package lint

import (
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// stale_claim and reviewSuspended read the same review_after date. Both judge
// it by UTC day: the review day itself is neither past nor suspended-over, the
// claim goes stale the day after.
func TestReviewAfterDayGranularity(t *testing.T) {
	const today = "2026-10-16"
	plus2 := time.FixedZone("UTC+2", 2*60*60)
	minus5 := time.FixedZone("UTC-5", -5*60*60)

	instants := []struct {
		name string
		now  time.Time
	}{
		{"start of day", time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)},
		{"midday", time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)},
		{"end of day", time.Date(2026, 10, 16, 23, 59, 59, 0, time.UTC)},
		// 00:30 on the 17th at UTC+2 is still the 16th in UTC.
		{"local date ahead of UTC", time.Date(2026, 10, 17, 0, 30, 0, 0, plus2)},
		// 21:00 on the 15th at UTC-5 is already the 16th in UTC.
		{"local date behind UTC", time.Date(2026, 10, 15, 21, 0, 0, 0, minus5)},
	}
	reviews := []struct {
		name      string
		date      string
		wantStale bool
	}{
		{"yesterday", "2026-10-15", true},
		{"today", today, false},
		{"tomorrow", "2026-10-17", false},
	}

	k := tempKB(t)
	prev := Now
	t.Cleanup(func() { Now = prev })

	for _, at := range instants {
		for _, r := range reviews {
			t.Run(at.name+"/"+r.name, func(t *testing.T) {
				Now = func() time.Time { return at.now }
				content := "---\ntype: Note\ntitle: Page\nreview_after: " + r.date + "\n---\n# Page\n"

				if got := hasCheck(CheckConcept(k, "notes/page", content), "notes/page.md", "stale_claim"); got != r.wantStale {
					t.Errorf("stale_claim at %s with review_after %s = %v, want %v", at.now.Format(time.RFC3339), r.date, got, r.wantStale)
				}

				fm, err := okf.ParseFrontmatter("type: Note\nreview_after: " + r.date + "\n")
				if err != nil {
					t.Fatalf("ParseFrontmatter: %v", err)
				}
				if got := reviewSuspended(fm); got != !r.wantStale {
					t.Errorf("reviewSuspended at %s with review_after %s = %v, want %v", at.now.Format(time.RFC3339), r.date, got, !r.wantStale)
				}
			})
		}
	}
}

// Every reader of review_after parses it the same way: a plain date, an RFC 3339
// timestamp (its UTC day) and an unparseable value, in stale_claim, wait_undated,
// the suspension of stale_open and the review reason of work_list.
func TestReviewAfterOneReader(t *testing.T) {
	withNow(t, "2026-06-01")
	cases := []struct {
		name, value string
		past, date  bool
	}{
		{"plain past", "2026-05-20", true, true},
		{"rfc past", "2026-05-20T09:00:00Z", true, true},
		{"rfc offset past", "2026-05-20T01:00:00+05:00", true, true},
		// 2026-05-31T20:00Z: the UTC day is yesterday, the local one is today.
		{"rfc offset utc day", "2026-06-01T01:00:00+05:00", true, true},
		{"zone-less timestamp", "2026-05-20T09:00:00", false, false},
		{"space timestamp", "2026-05-20 09:00", false, false},
		{"rfc future", "2026-06-02T09:00:00Z", false, true},
		{"rfc today", "2026-06-01T09:00:00Z", false, true},
		{"garbage", "soon", false, false},
		{"trailing text", "2026-05-20 later", false, false},
	}
	k := tempKB(t)
	writeFile(t, k.DataRoot(), "m/_map.md", "---\ntype: Map\ntitle: M\nkind: journal\nopen_statuses: [open, in-progress, blocked]\n---\n")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ReviewAfterPast(c.value); got != c.past {
				t.Errorf("ReviewAfterPast = %v, want %v", got, c.past)
			}
			if _, ok := ParseReviewAfter(c.value); ok != c.date {
				t.Errorf("ParseReviewAfter ok = %v, want %v", ok, c.date)
			}
			fm, err := okf.ParseFrontmatter("type: Topic\nstatus: active\nreview_after: \"" + c.value + "\"\n")
			if err != nil {
				t.Fatal(err)
			}
			if got := workReason(fm, nil) == WorkReasonReview; got != c.past {
				t.Errorf("work review reason = %v, want %v", got, c.past)
			}
			if got := reviewSuspended(fm); got != (c.date && !c.past) {
				t.Errorf("reviewSuspended = %v, want %v", got, c.date && !c.past)
			}
			if _, ok := reviewAfterDate(fm); ok != c.date {
				t.Errorf("reviewAfterDate ok = %v, want %v", ok, c.date)
			}
			writeFile(t, k.DataRoot(), "m/w.md", "---\ntype: Topic\ntitle: W\nstatus: blocked\ntimestamp: 2026-05-31\nwaiting_on: someone\nreview_after: \""+c.value+"\"\n---\n# W\n")
			f, _ := Run(k, "", false)
			if got := hasCheck(f, "m/w.md", "stale_claim"); got != c.past {
				t.Errorf("stale_claim = %v, want %v", got, c.past)
			}
			if got := hasCheck(f, "m/w.md", "wait_undated"); got == c.date {
				t.Errorf("wait_undated = %v, want %v", got, !c.date)
			}
		})
	}
}
