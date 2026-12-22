package personaldata

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// ibanWith builds a valid IBAN of a country from a synthetic BBAN by computing
// the two check digits (98 - mod97 of bban+country+"00").
func ibanWith(country, bban string) string {
	rearranged := bban + country + "00"
	rem := 0
	for _, c := range rearranged {
		if c >= '0' && c <= '9' {
			rem = (rem*10 + int(c-'0')) % 97
		} else {
			rem = (rem*100 + int(c-'A') + 10) % 97
		}
	}
	return fmt.Sprintf("%s%02d%s", country, 98-rem, bban)
}

// fiscalWith completes fifteen synthetic characters with their check character.
func fiscalWith(first15 string) string { return first15 + string(fiscalCheckChar(first15+"A")) }

// groups4 puts a space between groups of four characters.
func groups4(s string) string {
	var parts []string
	for len(s) > 4 {
		parts = append(parts, s[:4])
		s = s[4:]
	}
	return strings.Join(append(parts, s), " ")
}

// wrongDigit changes the last character of s to another of the same class.
func wrongDigit(s string) string {
	last := s[len(s)-1]
	switch {
	case last >= '0' && last <= '8':
		last++
	case last == '9':
		last = '0'
	case last == 'Z':
		last = 'A'
	default:
		last++
	}
	return s[:len(s)-1] + string(last)
}

func kinds(ms []Match) []string {
	var out []string
	for _, m := range ms {
		out = append(out, fmt.Sprintf("%s@%d", m.Kind, m.Line))
	}
	return out
}

func TestFindByKind(t *testing.T) {
	iban := ibanWith("DE", "370400440532013000")
	fiscal := fiscalWith("BNCLRA85T10A562")
	omo := fiscalWith("BNCLRA85T10A56M") // last digit replaced by an omocodia letter
	badFiscal := wrongDigit(fiscal)
	lowerFiscal := strings.ToLower(fiscal)
	cases := []struct {
		name string
		text string
		want []string
	}{
		{"empty", "", nil},
		{"published IBAN", "IT60X0542811101000000123456", []string{"IBAN@1"}},
		{"computed IBAN", "pay to " + iban + " today", []string{"IBAN@1"}},
		{"spaced IBAN", "pay to " + groups4(iban) + ".", []string{"IBAN@1"}},
		{"IBAN wrong check digit", wrongDigit(iban), nil},
		{"IBAN wrong country length", iban + "0", nil},
		{"IBAN too short", iban[:len(iban)-1], nil},
		{"IBAN glued to a longer run", "X" + iban, nil},
		{"IBAN glued after", iban + "X", nil},
		{"IBAN lowercase", strings.ToLower(iban), nil},
		{"IBAN spaces not in groups of four", "DE89 37 0400440532013000", nil},
		{"fiscal code", "code " + fiscal, []string{"Italian fiscal code@1"}},
		{"published-style fiscal code", "RSSMRA80A01H501U", []string{"Italian fiscal code@1"}},
		{"omocodia", omo, []string{"Italian fiscal code@1"}},
		{"fiscal wrong check", badFiscal, nil},
		{"fiscal lowercase", lowerFiscal, nil},
		{"fiscal glued", fiscal + "A", nil},
		{"fiscal bad month letter", fiscalWith("BNCLRA85F10A562"), nil},
		{"email", "write to jane.doe@corp.example.it now", []string{"Email@1"}},
		{"noreply is kept", "noreply@mail.corp.it", []string{"Email@1"}},
		{"reserved example.com", "a@example.com b@mail.example.org c@x.example d@x.invalid e@x.test f@x.localhost", nil},
		{"scp-like repository", "git clone git@host.corp.it:org/repo.git", nil},
		{"git login, no colon", "ssh -T git@host.corp.it", nil},
		{"git scp in backticks", "clone `git@host.corp.it:org/repo.git`", nil},
		{"git scp in markdown link", "[repo](git@host.corp.it:org/repo.git) and (git@host.corp.it:org/r.git).", nil},
		{"git scp with port path", "git@host.corp.it:22/org/repo.git", nil},
		{"git scp tilde", "git@host.corp.it:~user/repo.git", nil},
		{"git scp colon at line end", "remote is git@host.corp.it:\nnext", nil},
		{"git scp colon then space", "remote git@host.corp.it: origin", nil},
		{"git login beside a real address", "ssh -T git@host.corp.it, ask jane@corp.it", []string{"Email@1"}},
		{"git is a suffix of a longer local part", "mail jane.git@corp.it", []string{"Email@1"}},
		{"URL userinfo", "see https://user@host.corp.it/path and https://user:pw@host.corp.it/", nil},
		{"version is not an address", "pin a@1.2.3", nil},
		{"systemd unit instance is not an address", "systemctl --user status user@1000.service", nil},
		{"every other systemd unit type", "getty@tty1.service, backup@home.timer and app@1.socket.", nil},
		{"an address beside a systemd unit", "user@1000.service jane@corp.it", []string{"Email@1"}},
		{"target is a real top-level domain", "jane@corp.target", []string{"Email@1"}},
		{"a missing space is not a unit suffix", "ask jane@corp.it.Service starts at nine", []string{"Email@1"}},
		{"email at end of sentence", "mail me at jane@corp.it.", []string{"Email@1"}},
		{"colon followed by space", "jane@corp.it: hello", []string{"Email@1"}},
		{"two lines, table order", "x@corp.it " + iban + "\n" + fiscal, []string{"Email@1", "IBAN@1", "Italian fiscal code@2"}},
		{"two emails on a line", "a@corp.it b@corp.it", []string{"Email@1", "Email@1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := kinds(Find(c.text))
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("Find = %v, want %v", got, c.want)
			}
		})
	}
}

func TestFenceRule(t *testing.T) {
	val := "jane@corp.it"
	cases := []struct {
		name, text string
		want       int
	}{
		{"prose", "see " + val, 1},
		{"inline code span", "see `" + val + "`", 1},
		{"fenced", "```\n" + val + "\n```", 0},
		{"tilde fence", "~~~sh\n" + val + "\n~~~", 0},
		{"after the fence closes", "```\nx\n```\n" + val, 1},
		{"unterminated fence runs to the end", "intro\n```\n" + val + "\nmore", 0},
		{"before an unterminated fence", val + "\n```\nx", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := len(Find(c.text)); got != c.want {
				t.Errorf("Find = %d, want %d", got, c.want)
			}
		})
	}
	if got := len(FindRaw("```\n" + val + "\n```")); got != 1 {
		t.Errorf("FindRaw skips nothing: %d matches, want 1", got)
	}
}

// AC-pii-net-1: a page with one valid value of each kind yields each once; the
// same values invalid, reserved or fenced yield none.
func TestFindPageOfEachKind(t *testing.T) {
	iban := ibanWith("FR", "20041010050500013M02606")
	fiscal := fiscalWith("BNCLRA85T10A562")
	email := "jane.doe@corp.it"
	page := "# Customer\n\nEmail " + email + ", account " + iban + ", code " + fiscal + ".\n"
	got := Find(page)
	count := map[string]int{}
	for _, m := range got {
		count[m.Kind]++
	}
	want := map[string]int{KindEmail: 1, KindIBAN: 1, KindFiscalCode: 1}
	if !reflect.DeepEqual(count, want) {
		t.Fatalf("matches = %v, want one of each", count)
	}
	bad := "# Customer\n\nEmail jane.doe@example.com, account " + wrongDigit(iban) + ", code " + wrongDigit(fiscal) + ".\n"
	if got := Find(bad); len(got) != 0 {
		t.Errorf("invalid values matched: %v", got)
	}
	fenced := "```\n" + page + "```\n"
	if got := Find(fenced); len(got) != 0 {
		t.Errorf("fenced values matched: %v", got)
	}
	// The value is nowhere in what a caller can print.
	out := fmt.Sprintf("%v %+v %#v", got, Find(page), Find(page))
	for _, v := range []string{email, iban, fiscal, "doe", "corp.it"} {
		if strings.Contains(out, v) {
			t.Errorf("printed matches contain %q: %s", v, out)
		}
	}
}

// AC-pii-net-2: Match has exactly Kind and Line, so no caller can echo a value.
func TestMatchHasNoValueField(t *testing.T) {
	ty := reflect.TypeOf(Match{})
	var names []string
	for i := 0; i < ty.NumField(); i++ {
		names = append(names, ty.Field(i).Name)
	}
	if !reflect.DeepEqual(names, []string{"Kind", "Line"}) {
		t.Fatalf("Match fields = %v, want [Kind Line]", names)
	}
}

func TestIBANValid(t *testing.T) {
	if !ibanValid("IT60X0542811101000000123456") || !ibanValid("DE89370400440532013000") {
		t.Error("published example IBANs rejected")
	}
	if ibanValid("IT61X0542811101000000123456") || ibanValid("ZZ60X0542811101000000123456") || ibanValid("") {
		t.Error("invalid IBAN accepted")
	}
	for cc, n := range ibanLengths {
		if n < 15 || n > 32 {
			t.Errorf("country %s: length %d out of the IBAN range", cc, n)
		}
	}
}

func TestFiscalCodeValid(t *testing.T) {
	if !fiscalCodeValid("RSSMRA80A01H501U") {
		t.Error("valid code rejected")
	}
	if fiscalCodeValid("RSSMRA80A01H501X") || fiscalCodeValid("RSSMRA80A01H501") || fiscalCodeValid("") {
		t.Error("invalid code accepted")
	}
}

func FuzzFind(f *testing.F) {
	for _, s := range []string{"", "a@b.it", "IT60X0542811101000000123456", "IT60 X054 2811", "```\n", "RSSMRA80A01H501U", "@", "x@", "DE89 3704 0044 0532 0130 00\r\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, m := range Find(s) {
			if m.Line < 1 {
				t.Fatalf("line %d", m.Line)
			}
		}
		FindRaw(s)
	})
}

func TestFindExtra(t *testing.T) {
	re := regexp.MustCompile(`(?i)tkt-[0-9]+`)
	x := Extra{Kind: "plug/Ticket", Re: re}
	got := kinds(Find("see TKT-12 and tkt-7\n```\ntkt-9\n```\nx@corp.it tkt-1", x))
	want := []string{"plug/Ticket@1", "plug/Ticket@1", "Email@5", "plug/Ticket@5"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Find = %v, want %v", got, want)
	}
	if got := Find("tkt-1", Extra{Kind: "nil"}); len(got) != 0 {
		t.Errorf("an Extra without an expression matched: %v", got)
	}
	if got := len(FindRaw("tkt-1", x)); got != 1 {
		t.Errorf("FindRaw with an extra = %d", got)
	}
}

// A line with no whitespace and many candidates scanned in linear time: the
// word a candidate sits in is tracked forward, not searched back to the start
// of the line per candidate. The quadratic form took 25 s on 1 MiB; the check
// compares against the same text with spaces, so a slow runner does not flake.
func TestFindEmailsOnOneLongLineIsLinear(t *testing.T) {
	const n = 60000
	dense := strings.Repeat("a@bc.it,", n)
	spaced := strings.Repeat("a@bc.it ", n)
	timeOf := func(s string) (time.Duration, int) {
		start := time.Now()
		got := len(Find(s))
		return time.Since(start), got
	}
	spacedDur, spacedN := timeOf(spaced)
	denseDur, denseN := timeOf(dense)
	if spacedN != n || denseN != n {
		t.Fatalf("matches = %d (spaced), %d (dense), want %d", spacedN, denseN, n)
	}
	if denseDur > 10*spacedDur+time.Second {
		t.Errorf("no-whitespace line took %v, the spaced one %v: the scan is not linear", denseDur, spacedDur)
	}
	// The URL rule still sees a scheme earlier in the same word, and forgets it after whitespace.
	for text, want := range map[string]int{
		"https://u@host.corp.it,v@host.corp.it": 0,
		"https://u@host.corp.it v@host.corp.it": 1,
		"x@corp.it:/y a@corp.it":                1,
	} {
		if got := len(Find(text)); got != want {
			t.Errorf("Find(%q) = %d, want %d", text, got, want)
		}
	}
}
