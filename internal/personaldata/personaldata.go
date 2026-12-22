// Package personaldata finds personal data in text: email addresses, IBANs and
// Italian fiscal codes, by kind and line, never the value. It is a leaf, importable by a client
// package like secretscan: a caller learns what was found and on which line,
// and nothing it could echo or log.
//
// Trap: Match has no byte span and no text on purpose, so no caller can leak
// the value it found (a test pins the two fields); a new kind is one row in
// detectors, never a branch in Find.
package personaldata

import (
	"regexp"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// Kinds a Match carries.
const (
	KindEmail      = "Email"
	KindIBAN       = "IBAN"
	KindFiscalCode = "Italian fiscal code"
)

// Match is one occurrence: its kind and its 1-based line. Never add the value,
// a span or an offset to it (see the package doc).
type Match struct {
	Kind string
	Line int
}

// detector finds the candidates of one kind in a line and returns how many of
// them pass their validation.
type detector struct {
	kind  string
	count func(line string) int
}

// detectors in the order the matches of one line come out. A new kind is one row.
var detectors = []detector{
	{KindEmail, countEmails},
	{KindIBAN, countIBANs},
	{KindFiscalCode, countFiscalCodes},
}

// BuiltinKinds are the kinds Find knows without an Extra.
func BuiltinKinds() []string { return []string{KindEmail, KindIBAN, KindFiscalCode} }

// Extra is one more kind a caller supplies (a plugin's pattern): a name and a
// compiled expression. Go's regexp is RE2, which runs in time linear in the
// text whatever the pattern, so a supplied expression cannot make a scan
// explode; the caller still bounds its size. A match of Re counts once per
// occurrence, and the pattern must not match the empty string (the caller's
// loader refuses one).
type Extra struct {
	Kind string
	Re   *regexp.Regexp
}

// Find scans a markdown body line by line and returns one Match per occurrence,
// in line then table order. Lines of fenced code blocks (the one fence rule,
// okf.FenceKinds, an unterminated fence runs to the end) are skipped: they hold
// logs, configuration and examples, the main source of synthetic and
// third-party values. Inline code spans are scanned.
func Find(text string, extra ...Extra) []Match {
	lines := strings.Split(text, "\n")
	return scan(lines, okf.FenceKindsOf(lines), extra)
}

// FindRaw is Find without the fence rule, for a text that is not markdown
// (a frontmatter block has no fence).
func FindRaw(text string, extra ...Extra) []Match {
	return scan(strings.Split(text, "\n"), nil, extra)
}

func scan(lines []string, kinds []okf.LineKind, extra []Extra) []Match {
	var out []Match
	for i, line := range lines {
		if kinds != nil && kinds[i] != okf.LineText {
			continue
		}
		line = strings.TrimSuffix(line, "\r")
		for _, d := range detectors {
			for n := d.count(line); n > 0; n-- {
				out = append(out, Match{d.kind, i + 1})
			}
		}
		for _, x := range extra {
			if x.Re == nil {
				continue
			}
			for range x.Re.FindAllStringIndex(line, -1) {
				out = append(out, Match{x.Kind, i + 1})
			}
		}
	}
	return out
}

// ---- email

var emailRE = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9](?:[A-Za-z0-9\-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9\-]*[A-Za-z0-9])?)+`)

// reservedSuffixes are the domains RFC 2606 and 6761 keep for documentation and
// tests; example.com, .net and .org are reserved with their subdomains.
var reservedSuffixes = []string{"example.com", "example.net", "example.org", "example", "invalid", "test", "localhost"}

func reservedEmailDomain(domain string) bool {
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	for _, r := range reservedSuffixes {
		if domain == r || strings.HasSuffix(domain, "."+r) {
			return true
		}
	}
	return false
}

func countEmails(line string) int {
	if !strings.Contains(line, "@") {
		return 0
	}
	n := 0
	// The whitespace-delimited word a candidate sits in is tracked forward
	// across the candidates (they come in increasing order and never overlap),
	// so the scan of a line is linear: a per-candidate search back to the start
	// of the line is quadratic on a long line with no whitespace.
	pos, wordStart, scheme := 0, 0, false
	for _, loc := range emailRE.FindAllStringIndex(line, -1) {
		tok := line[loc[0]:loc[1]]
		domain := tok[strings.LastIndexByte(tok, '@')+1:]
		if reservedEmailDomain(domain) || !alphaTLD(domain) || systemdUnit(domain) {
			continue
		}
		// An SSH login (ssh -T git@host, a Host block, `git@host:` closing a
		// line or followed by a space) is not a person's address, whatever
		// follows it: the scp check below sees only one shape of it.
		if tok[:strings.LastIndexByte(tok, '@')] == "git" {
			continue
		}
		// URL userinfo (https://user@host/): the word holds a scheme
		// separator before the match.
		for ; pos < loc[0]; pos++ {
			switch c := line[pos]; {
			case c == ' ' || c == '\t':
				wordStart, scheme = pos+1, false
			case c == '/' && pos >= wordStart+2 && line[pos-1] == '/' && line[pos-2] == ':':
				scheme = true
			}
		}
		if scheme {
			continue
		}
		// scp-like repository syntax (git@host:org/repo.git).
		if rest := line[loc[1]:]; len(rest) > 1 && rest[0] == ':' && rest[1] != ' ' && rest[1] != '\t' {
			continue
		}
		n++
	}
	return n
}

// systemdUnitSuffixes are the unit types of systemd, lower case as systemd writes
// them. A template instance such as user@1000.service or getty@tty1.service names a
// unit, not a mailbox. ".target" is left out: it is a real top-level domain.
var systemdUnitSuffixes = []string{".service", ".socket", ".timer", ".mount", ".automount", ".path", ".slice", ".scope", ".device", ".swap"}

func systemdUnit(domain string) bool {
	for _, s := range systemdUnitSuffixes {
		if strings.HasSuffix(domain, s) {
			return true
		}
	}
	return false
}

// alphaTLD: the last label is two or more letters (a version like a@1.2.3 is not an address).
func alphaTLD(domain string) bool {
	tld := domain[strings.LastIndexByte(domain, '.')+1:]
	if len(tld) < 2 {
		return false
	}
	for _, c := range tld {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// ---- IBAN

var alnumRunRE = regexp.MustCompile(`[A-Za-z0-9]+`)

// ibanLengths is the registry length of the IBAN of each country.
var ibanLengths = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28, "BA": 20, "BE": 16, "BG": 22, "BH": 22, "BR": 29,
	"BY": 28, "CH": 21, "CR": 22, "CY": 28, "CZ": 24, "DE": 22, "DK": 18, "DO": 28, "EE": 20, "EG": 29,
	"ES": 24, "FI": 18, "FO": 18, "FR": 27, "GB": 22, "GE": 22, "GI": 23, "GL": 18, "GR": 27, "GT": 28,
	"HR": 21, "HU": 28, "IE": 22, "IL": 23, "IQ": 23, "IS": 26, "IT": 27, "JO": 30, "KW": 30, "KZ": 20,
	"LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21, "MC": 27, "MD": 24, "ME": 22, "MK": 19,
	"MR": 27, "MT": 31, "MU": 30, "NL": 18, "NO": 15, "PK": 24, "PL": 28, "PS": 29, "PT": 25, "QA": 29,
	"RO": 24, "RS": 22, "SA": 24, "SC": 31, "SE": 24, "SI": 19, "SK": 24, "SM": 27, "TL": 23, "TN": 24,
	"TR": 26, "UA": 29, "VA": 22, "VG": 24, "XK": 20,
}

// ibanValid: country length and mod 97 equal to 1, on an upper-case compact IBAN.
func ibanValid(s string) bool {
	if len(s) < 4 || len(s) != ibanLengths[s[:2]] {
		return false
	}
	rem := 0
	for _, c := range s[4:] + s[:4] {
		switch {
		case c >= '0' && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			rem = (rem*100 + int(c-'A') + 10) % 97
		default:
			return false
		}
	}
	return rem == 1
}

func isAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// countIBANs starts at every alphanumeric run that opens with two capitals and
// two digits, reads the country's length of characters (a single space allowed
// between groups of four) and requires that no alphanumeric follows.
func countIBANs(line string) int {
	n := 0
	for _, loc := range alnumRunRE.FindAllStringIndex(line, -1) {
		start := loc[0]
		if loc[1]-start < 4 {
			continue
		}
		head := line[start : start+4]
		want := ibanLengths[head[:2]]
		if want == 0 || !isUpper(head[:2]) || !isDigits(head[2:]) {
			continue
		}
		var b strings.Builder
		i := start
		for i < len(line) && b.Len() < want {
			switch {
			case isAlnum(line[i]):
				b.WriteByte(line[i])
			case line[i] == ' ' && b.Len()%4 == 0 && b.Len() > 0 && i+1 < len(line) && isAlnum(line[i+1]):
			default:
				i = len(line) + 1
				continue
			}
			i++
		}
		if i > len(line) || b.Len() != want || (i < len(line) && isAlnum(line[i])) {
			continue
		}
		if ibanValid(b.String()) {
			n++
		}
	}
	return n
}

func isUpper(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ---- Italian fiscal code

// fiscalOdd is the value of a character in an odd position (1-based) for the
// check character, A..Z; a digit 0..9 takes the value of the letter A..J.
var fiscalOdd = [26]int{1, 0, 5, 7, 9, 13, 15, 17, 19, 21, 2, 4, 18, 20, 11, 3, 6, 8, 12, 14, 16, 10, 22, 25, 24, 23}

func fiscalValue(c byte) int {
	if c >= '0' && c <= '9' {
		return int(c - '0')
	}
	return int(c - 'A')
}

// fiscalCheckChar is the sixteenth character of the first fifteen.
func fiscalCheckChar(s string) byte {
	sum := 0
	for i := 0; i < 15; i++ {
		v := fiscalValue(s[i])
		if i%2 == 0 {
			sum += fiscalOdd[v]
		} else {
			sum += v
		}
	}
	return byte('A' + sum%26)
}

// omocodia letters stand for the digits 0..9 in the seven numeric positions.
const omocodia = "LMNPQRSTUV"

func digitOrOmocodia(c byte) bool {
	return c >= '0' && c <= '9' || strings.IndexByte(omocodia, c) >= 0
}

// fiscalCodeValid: 16 upper-case characters, the structure (six letters, year,
// month letter, day, a letter and three digits, a check letter) with omocodia
// accepted in the numeric positions, and a correct check character.
func fiscalCodeValid(s string) bool {
	if len(s) != 16 {
		return false
	}
	for i := 0; i < 16; i++ {
		c := s[i]
		switch i {
		case 0, 1, 2, 3, 4, 5, 11, 15:
			if c < 'A' || c > 'Z' {
				return false
			}
		case 8:
			if strings.IndexByte("ABCDEHLMPRST", c) < 0 {
				return false
			}
		default:
			if !digitOrOmocodia(c) {
				return false
			}
		}
	}
	return fiscalCheckChar(s) == s[15]
}

func countFiscalCodes(line string) int {
	n := 0
	for _, loc := range alnumRunRE.FindAllStringIndex(line, -1) {
		if loc[1]-loc[0] == 16 && fiscalCodeValid(line[loc[0]:loc[1]]) {
			n++
		}
	}
	return n
}
