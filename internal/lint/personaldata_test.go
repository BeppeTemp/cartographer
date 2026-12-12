package lint

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/personaldata"
)

// Synthetic samples: a documentation IBAN, a made-up address on a made-up
// domain. A finding must never hold either.
const (
	pdEmail = "jane.doe@acme-sample.it"
	pdIBAN  = "IT60X0542811101000000123456"
)

func personalFindings(t *testing.T, content string) []Finding {
	t.Helper()
	k := tempKB(t)
	return findingsOf(CheckConcept(k, okf.ConceptID("arch/p"), content), "personal_data")
}

func pdPage(fm, body string) string {
	return "---\ntype: Note\ntitle: P\n" + fm + "---\n# P\n\n" + body + "\n"
}

func TestPersonalData_Locations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, content, head string
		count               int
		detail              string
	}{
		{"body", pdPage("", "mail "+pdEmail+" and again "+pdEmail), "personal data: Email in body", 2, "2 found, body line 3"},
		{"body lines", pdPage("", "a "+pdEmail+"\n\nb "+pdEmail), "personal data: Email in body", 2, "2 found, body lines 3, 5"},
		{"frontmatter field", pdPage("contact: "+pdEmail+"\n", "clean"), `personal data: Email in frontmatter field "contact"`, 1, "1 found"},
		{"nested block", pdPage("owner:\n  mail: "+pdEmail+"\n", "clean"), `personal data: Email in frontmatter field "owner"`, 1, "1 found"},
		{"list item", pdPage("contacts:\n  - "+pdEmail+"\n", "clean"), `personal data: Email in frontmatter field "contacts"`, 1, "1 found"},
		{"raw comment line", pdPage("# "+pdEmail+"\n", "clean"), "personal data: Email in frontmatter line 3", 1, "1 found"},
		{"address as a key", pdPage(pdEmail+": x\n", "clean"), "personal data: Email in frontmatter line 3", 1, "1 found"},
		{"unsafe key name", pdPage("Mixed-Key: "+pdEmail+"\n", "clean"), "personal data: Email in frontmatter line 3", 1, "1 found"},
		{"iban", pdPage("", "pay "+pdIBAN), "personal data: IBAN in body", 1, "1 found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs := personalFindings(t, c.content)
			if len(fs) != 1 {
				t.Fatalf("findings = %+v", fs)
			}
			f := fs[0]
			if PersonalDataHead(f.Message) != c.head || f.Count != c.count || !strings.Contains(f.Message, PersonalDataDetailMark+c.detail) {
				t.Errorf("message %q count %d, want head %q count %d detail %q", f.Message, f.Count, c.head, c.count, c.detail)
			}
			if f.Fix != nil {
				t.Errorf("fix = %+v, want none", f.Fix)
			}
		})
	}
}

// AC-pii-net-8 (lint side): with personal_data: off the check is evaluated
// nowhere, in Run and in CheckConcept; absent or warn reports it.
func TestPersonalData_OffEvaluatesNothing(t *testing.T) {
	t.Parallel()
	page := pdPage("", "mail "+pdEmail)
	for _, c := range []struct {
		name, settings string
		want           int
	}{{"absent", "", 1}, {"warn", "personal_data: warn\n", 1}, {"block", "personal_data: block\n", 1}, {"off", "personal_data: off\n", 0}, {"unknown value is warn", "personal_data: no\n", 1}} {
		k := tempKB(t)
		if c.settings != "" {
			writeFile(t, k.Root, "settings.yaml", c.settings)
		}
		writeFile(t, k.DataRoot(), "arch/p.md", page)
		if got := len(findingsOf(CheckConcept(k, okf.ConceptID("arch/p"), page), "personal_data")); got != c.want {
			t.Errorf("%s: CheckConcept gave %d findings, want %d", c.name, got, c.want)
		}
		all, err := Run(k, "", false)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(findingsOf(all, "personal_data")); got != c.want {
			t.Errorf("%s: Run gave %d findings, want %d", c.name, got, c.want)
		}
	}
}

func TestPersonalData_FencedAndClean(t *testing.T) {
	t.Parallel()
	if fs := personalFindings(t, pdPage("", "```\n"+pdEmail+"\n"+pdIBAN+"\n```")); len(fs) != 0 {
		t.Errorf("fenced values reported: %+v", fs)
	}
	if fs := personalFindings(t, pdPage("", "write to a@example.com")); len(fs) != 0 {
		t.Errorf("reserved domain reported: %+v", fs)
	}
	if fs := personalFindings(t, pdPage("origin: external\n", "mail "+pdEmail)); len(fs) != 1 {
		t.Errorf("an origin: external page is scanned too: %+v", fs)
	}
}

func TestPersonalData_HeadIgnoresDetail(t *testing.T) {
	t.Parallel()
	a := personalFindings(t, pdPage("", "mail "+pdEmail))[0]
	b := personalFindings(t, pdPage("", "intro\n\nmail "+pdEmail))[0]
	if a.Message == b.Message || PersonalDataHead(a.Message) != PersonalDataHead(b.Message) {
		t.Errorf("a shifted line must change the detail only: %q / %q", a.Message, b.Message)
	}
}

// AC-pii-net-4: no field of a finding, once marshalled, holds a sample value,
// for the body, a field, a raw line and an address used as a key.
func TestPersonalData_NeverEchoed(t *testing.T) {
	t.Parallel()
	pages := []string{
		pdPage("", "mail "+pdEmail+" iban "+pdIBAN),
		pdPage("contact: "+pdEmail+"\naccount: "+pdIBAN+"\n", "clean"),
		pdPage("# "+pdEmail+"\n", "clean"),
		pdPage(pdEmail+": x\n", "clean"),
	}
	for i, content := range pages {
		fs := personalFindings(t, content)
		if len(fs) == 0 {
			t.Fatalf("page %d: no finding", i)
		}
		b, _ := json.Marshal(fs)
		out := string(b)
		for _, v := range []string{pdEmail, pdIBAN, "jane.doe", "acme-sample", "0542811101"} {
			if strings.Contains(out, v) {
				t.Errorf("page %d: finding holds %q: %s", i, v, out)
			}
		}
	}
	// A key that is an address is reported by line: the key is not echoed.
	for _, f := range personalFindings(t, pdPage(pdEmail+": x\n", "clean")) {
		if !strings.Contains(f.Message, "frontmatter line") {
			t.Errorf("address key not reported by line: %q", f.Message)
		}
	}
}

// Extra kinds installed by the server (a plugin's patterns) are findings of the
// same check, reported without the value, and obey the KB's mode. Not
// parallel: the installed set is process-wide.
func TestPersonalData_InstalledExtraKinds(t *testing.T) {
	const sample = "BDG-" + "123456"
	SetExtraPersonalData([]personaldata.Extra{{Kind: "team-data/Badge number", Re: regexp.MustCompile(`BDG-[0-9]{6}`)}})
	t.Cleanup(func() { SetExtraPersonalData(nil) })

	fs := personalFindings(t, pdPage("badge: "+sample+"\n", "see "+sample+" and "+sample))
	if len(fs) != 2 {
		t.Fatalf("findings = %+v", fs)
	}
	heads := []string{PersonalDataHead(fs[0].Message), PersonalDataHead(fs[1].Message)}
	if !(slices.Contains(heads, "personal data: team-data/Badge number in body") && slices.Contains(heads, `personal data: team-data/Badge number in frontmatter field "badge"`)) {
		t.Errorf("heads = %q", heads)
	}
	b, _ := json.Marshal(fs)
	if strings.Contains(string(b), "123456") || strings.Contains(string(b), sample) {
		t.Errorf("a finding holds the value: %s", b)
	}

	k := tempKB(t)
	writeFile(t, k.Root, "settings.yaml", "personal_data: off\n")
	if got := findingsOf(CheckConcept(k, okf.ConceptID("arch/p"), pdPage("", "see "+sample)), "personal_data"); len(got) != 0 {
		t.Errorf("off still reports an extra kind: %+v", got)
	}
	SetExtraPersonalData(nil)
	if got := personalFindings(t, pdPage("", "see "+sample)); len(got) != 0 {
		t.Errorf("a removed extra still matches: %+v", got)
	}
}

// A value under a frontmatter key that is not a plain name is located by line,
// so a line added above it changes the location: the write gate, in block mode,
// reads that as a new finding (docs/lint.md). Pinned so a change to the rule is
// deliberate.
func TestPersonalData_UnsafeKeyLocationMovesWithTheLine(t *testing.T) {
	t.Parallel()
	before := personalFindings(t, pdPage("Mixed-Key: "+pdEmail+"\n", "clean"))
	after := personalFindings(t, pdPage("note: x\nMixed-Key: "+pdEmail+"\n", "clean"))
	if len(before) != 1 || len(after) != 1 || PersonalDataHead(before[0].Message) == PersonalDataHead(after[0].Message) {
		t.Fatalf("findings %+v / %+v: a line added above must move the location", before, after)
	}
	// A plain key keeps its location whatever lies above.
	a := personalFindings(t, pdPage("contact: "+pdEmail+"\n", "clean"))
	b := personalFindings(t, pdPage("note: x\ncontact: "+pdEmail+"\n", "clean"))
	if PersonalDataHead(a[0].Message) != PersonalDataHead(b[0].Message) {
		t.Errorf("plain key moved: %q / %q", a[0].Message, b[0].Message)
	}
}
