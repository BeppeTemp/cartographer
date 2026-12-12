package lint

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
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
