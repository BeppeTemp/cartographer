package feedback

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/secretscan"
)

// Known is what a caller knows about the installation: every value that must
// not reach a public issue. The redactor fails closed: it looks for token
// shapes it was not told about, and for each of these in any ASCII case except
// the concept IDs, which are case-sensitive paths and match only as written.
type Known struct {
	KBNames     []string
	ServerHosts []string // hosts and host:port of the server URL and of any KB remote
	User        string
	Home        string
	Workspaces  []string
	ConceptIDs  []string
}

// Summary counts what was replaced per class, never the values.
type Summary struct{ Secrets, Hosts, Paths, Users, ConceptIDs, KBNames int }

// Total is the number of replacements.
func (s Summary) Total() int {
	return s.Secrets + s.Hosts + s.Paths + s.Users + s.ConceptIDs + s.KBNames
}

const removed = "[removed]"

var (
	jwtRE      = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`)
	bearerRE   = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	longRunRE  = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
	userinfoRE = regexp.MustCompile(`[A-Za-z0-9._~%-]+:[^\s:@/\[\]]+@`)
	// A credential-named key followed by : or = and a value: quoted up to the
	// closing quote, else one word (an optional scheme word, "token abc", is part
	// of it); [ is excluded for idempotence. After password, passwd or secret an
	// unquoted value runs to the end of the line: a passphrase has several words.
	keyValueRE = regexp.MustCompile(`(?i)\b([A-Za-z0-9_]*(?:token|api[_-]?key|authorization)["']?\s*[:=]\s*)("[^"\n]*"|'[^'\n]*'|(?:(?:Bearer|Basic|token)\s+)?[^\s"',;&\[\]]+)`)
	phraseRE   = regexp.MustCompile(`(?i)\b([A-Za-z0-9_]*(?:password|passwd|secret)["']?\s*[:=]\s*)("[^"\n]*"|'[^'\n]*'|[^\s\[][^\n]*)`)
	// scp-style remotes (git@host:path), e-mail addresses and bare host names.
	scpRE   = regexp.MustCompile(`\b[A-Za-z0-9._-]+@([A-Za-z0-9][A-Za-z0-9.-]*):[A-Za-z0-9._~/-]+`)
	emailRE = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	// The domain of a systemd template unit instance (user@1000.service): a
	// numeric instance and a unit type, read right after the "@". Narrower than
	// the rule of the personal_data lint check, which this must not share: a
	// report is public, so whatever could be a host is replaced.
	unitDomainRE = regexp.MustCompile(`^[0-9]+\.(?:service|socket|timer|target|mount|automount|swap|path|slice|scope|device)`)
	// What, after a unit, makes it the start of a longer name.
	unitMoreRE = regexp.MustCompile(`^\.*[\pL\pN_@%-]`)
	// The unit's name, ending at the "@": no ".", "+" or "%", which a mailbox
	// (first.last) has.
	unitNameRE = regexp.MustCompile(`(?:^|[^\pL\pM\pN_.%+@-])[A-Za-z0-9_-]+$`)
	// Fail closed: a dotted name of two or more labels is a host unless its last
	// label is not alphabetic or is a file extension (see fileExts).
	fqdnRE = regexp.MustCompile(`\b[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)+\b`)
	tldRE  = regexp.MustCompile(`^[A-Za-z]{2,24}$`)
	// The value of a secret-looking query or assignment key; [ is excluded so
	// "[removed]" is not matched again (idempotence).
	queryRE = regexp.MustCompile(`(?i)\b([A-Za-z0-9_]*(?:token|key|secret|password|sig|signature|auth|code))=([^&\s#"')>\[\]]+)`)
	urlRE   = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*)://((?:\[[0-9A-Za-z:.%]*\]|[^\s/?#"'<>()\[\]])*)[^\s"'<>()\[\]]*`)
	ipv4RE  = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){2}\.\d+`)
	portRE  = regexp.MustCompile(`^\.\d{1,5}`)
	// What marks a line as a connection listing or a packet capture.
	networkLineRE = regexp.MustCompile(`\b(?:IP|(?i:tcp[46]{0,2}|udp[46]{0,2})|ESTABLISHED|LISTEN|TIME_WAIT|CLOSE_WAIT|SYN_SENT|SYN_RCVD|FIN_WAIT_?[12]|LAST_ACK)\b|\*\.\*| -> | > | < `)
	// A candidate: a compressed form (with "::", an optional zone) or eight or more groups.
	// Validated by netip, and bounded by the names around it (see ipv6).
	// The eight-group form takes an IPv4 tail too: the leftmost match in "ipv6:fd00:0:0:0:0:0:10.0.0.7"
	// would otherwise start at the "6" of the label and stop before ".0.0.7".
	ipv6RE = regexp.MustCompile(`[0-9A-Fa-f:.]*::[0-9A-Fa-f:.]*(?:%[0-9A-Za-z_.-]+)?|[0-9A-Fa-f]{1,4}(?::[0-9A-Fa-f]{1,4}){7,}(?:\.[0-9]{1,3}(?:\.[0-9]{1,3}){2})?(?:%[0-9A-Za-z_.-]+)?|(?:[0-9A-Fa-f]{1,4}:){6}[0-9]{1,3}(?:\.[0-9]{1,3}){3}(?:%[0-9A-Za-z_.-]+)?`)
	// The label before an address that is part of its text: "ipv6:", "ip6:", "inet6:".
	ipv6LabelRE = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])(?:ipv|ip|inet)6$`)
	// The only compressed form that reads as code and stays: a letter, "::", a
	// hex group ("a::b", "a::1"). Every other compressed address is replaced.
	ipv6CodeRE = regexp.MustCompile(`^[A-Fa-f]::[0-9A-Fa-f]{1,4}$`)
	ipv6Doc    = netip.MustParsePrefix("2001:db8::/32") // RFC 3849 documentation range
	// The placeholder hosts; a host that is one is kept, so a second pass is a no-op.
	placeholderIDRE   = regexp.MustCompile(`^area/page-\d+$`)
	placeholderHostRE = regexp.MustCompile(`^example(?:-\d+)?\.(?:com|org|net)$`)
)

type redactor struct {
	k     Known
	sum   Summary
	hosts map[string]string
	// probe makes tokenB record in found what it would replace, and replace
	// nothing (see knownSpans).
	probe bool
	found [][2]int
}

// Redact removes secrets and every value of k from text, in a fixed order
// (secrets, hosts, paths, user, concept IDs, KB names). It is deterministic
// and idempotent: Redact(Redact(x)) == Redact(x).
func Redact(text string, k Known) (string, Summary) {
	r := &redactor{k: k, hosts: map[string]string{}}
	text = r.urls(text) // first: its authority may hold userinfo or an IPv6 literal
	text = r.secrets(text)
	text = r.scpAndEmail(text)
	text = r.bareHosts(text)
	text = r.fqdns(text)
	text = r.paths(text)
	text = r.user(text)
	text = r.conceptIDs(text)
	text = r.kbNames(text)
	// bareHosts left the addresses inside known values to the passes above. One
	// still here was in a value they did not find after all: an earlier pass
	// rewrote a part of it. fqdns runs again for "name_<placeholder>".
	if left := r.ipv4(text, nil); left != text {
		text = r.fqdns(left)
	}
	return text, r.sum
}

func (r *redactor) secrets(s string) string {
	// Find orders by line then pattern, not by offset: sort the spans, merge
	// the overlapping ones, then replace right to left (earlier offsets stay valid).
	ms := secretscan.Find(s)
	sort.SliceStable(ms, func(a, b int) bool { return ms[a].Start < ms[b].Start })
	var spans [][2]int
	for _, m := range ms {
		if n := len(spans); n > 0 && m.Start <= spans[n-1][1] {
			spans[n-1][1] = max(spans[n-1][1], m.End)
		} else {
			spans = append(spans, [2]int{m.Start, m.End})
		}
	}
	for i := len(spans) - 1; i >= 0; i-- {
		s = s[:spans[i][0]] + removed + s[spans[i][1]:]
		r.sum.Secrets++
	}
	count := func(re *regexp.Regexp, repl func(string) string) {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			if x := repl(m); x != m {
				r.sum.Secrets++
				return x
			}
			return m
		})
	}
	count(jwtRE, func(string) string { return removed })
	count(phraseRE, func(m string) string { return keepQuote(phraseRE, m) })
	count(keyValueRE, func(m string) string { return keepQuote(keyValueRE, m) })
	count(bearerRE, func(m string) string { return strings.Fields(m)[0] + " " + removed })
	count(userinfoRE, func(string) string { return removed + "@" })
	count(queryRE, func(m string) string { k, _, _ := strings.Cut(m, "="); return k + "=" + removed })
	count(longRunRE, func(m string) string { // heuristic: a long run with letters and digits
		if strings.IndexFunc(m, unicode.IsLetter) >= 0 && strings.IndexFunc(m, unicode.IsDigit) >= 0 {
			return removed
		}
		return m
	})
	return s
}

// keepQuote replaces the value of a key=value match, keeping its quotes.
func keepQuote(re *regexp.Regexp, m string) string {
	sub := re.FindStringSubmatch(m)
	v := sub[2]
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return sub[1] + v[:1] + removed + v[len(v)-1:]
	}
	return sub[1] + removed
}

// host maps a real host to a stable placeholder: example.com, example.org,
// example.net, then example-4.com...; two hosts stay distinguishable.
func (r *redactor) host(h string) string {
	h = strings.ToLower(h)
	if p, ok := r.hosts[h]; ok {
		return p
	}
	n := len(r.hosts)
	p := fmt.Sprintf("example-%d.com", n+1)
	if n < 3 {
		p = "example." + []string{"com", "org", "net"}[n]
	}
	r.hosts[h] = p
	return p
}

// hostOnly drops userinfo and port: "[removed]@host:8080" -> "host".
func hostOnly(authority string) string {
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	if i := strings.LastIndex(authority, ":"); i >= 0 && !strings.HasSuffix(authority, "]") {
		authority = authority[:i]
	}
	return strings.ToLower(authority)
}

// urls keeps this project's own URLs and reduces every other to scheme://example.com.
func (r *redactor) urls(s string) string {
	repo := strings.ToLower(Repo)
	return urlRE.ReplaceAllStringFunc(s, func(m string) string {
		sub := urlRE.FindStringSubmatch(m)
		h := hostOnly(sub[2])
		rest := strings.ToLower(m[len(sub[1])+3+len(sub[2]):])
		switch {
		case placeholderHostRE.MatchString(h) && rest == "":
			return m
		case sub[2] == "" || strings.ToLower(sub[2]) != h: // userinfo or a port: never ours
		case h == "github.com" && underPath(rest, "/"+repo), h == "beppetemp.github.io" && underPath(rest, "/cartographer"):
			return m
		}
		if !placeholderHostRE.MatchString(h) {
			h = r.host(h)
		}
		r.sum.Hosts++
		return sub[1] + "://" + h
	})
}

// underPath reports whether rest is prefix itself or something below it, so
// "/cartographer-evil" is not under "/cartographer".
func underPath(rest, prefix string) bool {
	prefix = strings.ToLower(prefix)
	return strings.HasPrefix(rest, prefix) && (len(rest) == len(prefix) || strings.ContainsRune("/?#", rune(rest[len(prefix)])))
}

// fileExts are the last labels that name a file, not a host: the explicit
// exceptions of the fail-closed host rule.
var fileExts = map[string]bool{}

func init() {
	for _, e := range strings.Fields(`go md yaml yml json sh py js ts tsx jsx mjs cjs txt toml mod sum star html css lock log env
		rs c h cc cpp java rb xml sql ini cfg conf csv tsv png jpg jpeg gif svg pdf zip gz tgz tar bak tmp out diff patch pid sock
		key pem crt cer exe dll so dylib bin vue map`) {
		fileExts[e] = true
	}
}

// allowedHosts are the public hosts a report may name without redaction.
var allowedHosts = map[string]bool{"github.com": true, "beppetemp.github.io": true}

// scpAndEmail turns "git@host:path" into "user@<placeholder host>:path" and an
// e-mail address into user@example.com.
func (r *redactor) scpAndEmail(s string) string {
	s = scpRE.ReplaceAllStringFunc(s, func(m string) string {
		h := strings.ToLower(scpRE.FindStringSubmatch(m)[1])
		if !placeholderHostRE.MatchString(h) {
			h = r.host(h)
		}
		if x := "user@" + h + ":path"; x != m {
			r.sum.Hosts++
			return x
		}
		return m
	})
	return replaceAt(emailRE, s, func(at int, m string) string {
		if m == "user@example.com" || systemdUnit(s, at+strings.IndexByte(m, '@')) {
			return m
		}
		r.sum.Hosts++
		return "user@example.com"
	})
}

// systemdUnit reports whether the "@" at s[at] belongs to a systemd template
// unit instance, which names no host and stays as written. A private name
// before the "@" is left to the user and KB name rules.
func systemdUnit(s string, at int) bool {
	rest := s[at+1:]
	d := unitDomainRE.FindString(rest)
	return d != "" && !unitMoreRE.MatchString(rest[len(d):]) && unitNameRE.MatchString(s[:at])
}

// replaceAt is ReplaceAllStringFunc whose callback also gets the match's offset.
func replaceAt(re *regexp.Regexp, s string, repl func(at int, m string) string) string {
	var b strings.Builder
	last := 0
	for _, loc := range re.FindAllStringIndex(s, -1) {
		b.WriteString(s[last:loc[0]] + repl(loc[0], s[loc[0]:loc[1]]))
		last = loc[1]
	}
	return b.String() + s[last:]
}

// fqdns replaces every remaining dotted name that looks like a host and is not
// a placeholder or an allow-listed public host.
func (r *redactor) fqdns(s string) string {
	return replaceAt(fqdnRE, s, func(at int, m string) string {
		h := strings.ToLower(m)
		last := h[strings.LastIndex(h, ".")+1:]
		if allowedHosts[h] || placeholderHostRE.MatchString(h) || !tldRE.MatchString(last) || fileExts[last] ||
			at > 0 && s[at-1] == '@' && systemdUnit(s, at-1) {
			return m
		}
		r.sum.Hosts++
		return r.host(m)
	})
}

// bareHosts replaces the server hosts the caller knows, and any IPv4 address.
func (r *redactor) bareHosts(s string) string {
	var needles []string
	for _, h := range r.k.ServerHosts {
		if h = strings.TrimSpace(h); h != "" {
			needles = append(needles, h)
			if o := hostOnly(h); o != strings.ToLower(h) && o != "" {
				needles = append(needles, o)
			}
		}
	}
	for _, n := range longestFirst(needles) {
		s = r.token(s, n, true, "", func(string) string { r.sum.Hosts++; return r.host(hostOnly(n)) })
	}
	// IPv6 first: "::ffff:1.2.3.4" is one address, not an IPv4 address behind a prefix.
	s = r.ipv6(s)
	return r.ipv4(s, r.knownSpans(s))
}

// ipv4 replaces every IPv4 address, whatever is attached to it. ipv4RE has no
// word boundary: there is none between a letter or "_" and a digit, so it would
// miss "host_10.0.0.1" and "10.0.0.1_eth0". Its last group takes every digit:
// four or more are no octet but a build number ("1.2.3.4567"), skipped whole so
// that no match starts inside it.
// Five or more dotted groups are a version or an identifier, not an address: a
// match with a group of one to three digits next to it, on either side, is
// skipped, unless it is an address.port in network output (see addressPort).
// A match that starts inside a long group and has a group after it took that
// group for an octet ("20241228.10.0.0.7"): the search restarts after it.
// An address inside one of the known spans stays. known is in pass order: if a
// span that only overlaps the address comes first, its pass would break the
// address apart, so it is replaced now.
func (r *redactor) ipv4(s string, known [][2]int) string {
	var b strings.Builder
	last := 0
	replace := func(at, end int) string {
		m := s[at:end]
		if len(m)-strings.LastIndexByte(m, '.') > 4 {
			return m
		}
		longer := octetBefore(s[:at]) || octetAfter(s[end:])
		if longer && !addressPort(s, at, end) {
			return m
		}
		i := slices.IndexFunc(known, func(k [2]int) bool { return k[0] < end && at < k[1] })
		if i >= 0 && known[i][0] <= at && end <= known[i][1] {
			return m
		}
		r.sum.Hosts++
		return r.host(m)
	}
	for pos := 0; ; {
		loc := ipv4RE.FindStringIndex(s[pos:])
		if loc == nil {
			return b.String() + s[last:]
		}
		at, end := pos+loc[0], pos+loc[1]
		if at > 0 && isDigits(s[at-1:at]) && octetAfter(s[end:]) {
			pos = at + strings.IndexByte(s[at:end], '.') + 1
			continue
		}
		b.WriteString(s[last:at] + replace(at, end))
		last, pos = end, end
	}
}

// octetBefore reports whether s ends in a group of one to three digits and a
// dot. A longer group is no octet but a build number, and hides no address.
func octetBefore(s string) bool {
	s, dot := strings.CutSuffix(s, ".")
	digits := len(s) - len(strings.TrimRight(s, "0123456789"))
	return dot && digits >= 1 && digits <= 3
}

// octetAfter is octetBefore on the other side: s starts with a dot and a group
// of one to three digits. A longer group is a port, a date or a build number
// after an address.
func octetAfter(s string) bool {
	s, dot := strings.CutPrefix(s, ".")
	digits := len(s) - len(strings.TrimLeft(s, "0123456789"))
	return dot && digits >= 1 && digits <= 3
}

// addressPort reports whether s[at:end] and the group after it are an address
// and a port, as tcpdump and BSD netstat write them: exactly five groups, on a
// line that reads as network output. Elsewhere five groups are a version.
func addressPort(s string, at, end int) bool {
	port := portRE.FindString(s[end:])
	if port == "" || octetBefore(s[:at]) {
		return false
	}
	after := s[end+len(port):]
	if after != "" && isDigits(after[:1]) || len(after) > 1 && after[0] == '.' && isDigits(after[1:2]) {
		return false
	}
	line := s[strings.LastIndexByte(s[:at], '\n')+1:]
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	return networkLineRE.MatchString(line)
}

// knownSpans is where the passes after bareHosts would find, in s, a value the
// caller knows. They search for it literally, so an address replaced inside one
// would leave the rest of the value in the draft. It is only a forecast, as each
// of those passes reads what the one before wrote: Redact ends with a second
// ipv4 pass for what it gets wrong.
func (r *redactor) knownSpans(s string) [][2]int {
	p := &redactor{k: r.k, probe: true}
	p.paths(s)
	p.user(s)
	p.conceptIDs(s)
	p.kbNames(s)
	return p.found
}

// ipv6 replaces a bare IPv6 address, with or without brackets, port or zone, as
// an IPv4 one is. Loopback, the unspecified address and the documentation range
// stay; so does the one compressed shape that reads as code, "a::b" or "a::1".
func (r *redactor) ipv6(s string) string {
	return replaceAt(ipv6RE, s, func(at int, m string) string {
		lo, hi := 0, len(m)
		for hi > lo && (m[hi-1] == '.' || m[hi-1] == ':') && !strings.HasSuffix(m[lo:hi], "::") {
			hi--
		}
		for lo < hi && (m[lo] == '.' || m[lo] == ':') && !strings.HasPrefix(m[lo:hi], "::") {
			lo++
		}
		// A label is not part of the address: in "ipv6:fd00::5" the candidate is
		// "6:fd00::5", so the group before a single colon goes, but only after
		// "ipv6", "ip6" or "inet6" and only when what is left is an address.
		// Any other group belongs to the address ("ip_fd00:1::5").
		if i := strings.IndexByte(m[lo:hi], ':'); i > 0 && !strings.HasPrefix(m[lo+i:hi], "::") && ipv6LabelRE.MatchString(s[:at+lo+i]) {
			if _, _, ok := ipv6Core(m[lo+i+1 : hi]); ok {
				lo += i + 1
			}
		}
		// A name glued to the front: "ip6fd00::5" leaves "fd00::5" when the first
		// group is longer than four digits.
		if _, _, ok := ipv6Core(m[lo:hi]); !ok {
			if i := strings.IndexByte(m[lo:hi], ':'); i > 4 {
				lo += i - 4
			}
		}
		addr, n, ok := ipv6Core(m[lo:hi])
		if !ok || !addr.Is6() {
			return m
		}
		hi = lo + n
		core := m[lo:hi]
		// A letter or a digit continues the candidate on the right: "cafe::Foo",
		// "std::string". An underscore ends an address: "fd00::5_eth0".
		if end := at + hi; end < len(s) && isAlnum(s[end]) {
			return m
		}
		if ipv6CodeRE.MatchString(core) {
			return m
		}
		plain := addr.WithZone("")
		if plain.IsLoopback() || plain.IsUnspecified() || ipv6Doc.Contains(plain) {
			return m
		}
		r.sum.Hosts++
		return m[:lo] + r.host(core) + m[hi:]
	})
}

// ipv6Core parses the address at the start of c: c itself, or c without a port
// of up to five digits after its last colon. n is the length of the address.
func ipv6Core(c string) (addr netip.Addr, n int, ok bool) {
	if a, err := netip.ParseAddr(c); err == nil {
		return a, len(c), true
	}
	if j := strings.LastIndexByte(c, ':'); j > 0 && len(c)-j-1 <= 5 && isDigits(c[j+1:]) {
		if a, err := netip.ParseAddr(c[:j]); err == nil {
			return a, j, true
		}
	}
	return netip.Addr{}, 0, false
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// paths turns each workspace into $HOME/project[-N], then the home into $HOME.
func (r *redactor) paths(s string) string {
	i := 0
	for _, w := range longestFirst(r.k.Workspaces) {
		if w = strings.TrimRight(strings.TrimSpace(w), `/\`); len(w) < 2 {
			continue
		}
		i++
		to := "$HOME/project"
		if i > 1 {
			to += fmt.Sprintf("-%d", i)
		}
		s = r.pathForms(s, w, to)
	}
	if h := strings.TrimRight(strings.TrimSpace(r.k.Home), `/\`); len(h) >= 2 {
		s = r.pathForms(s, h, "$HOME")
	}
	return s
}

func (r *redactor) pathForms(s, p, to string) string {
	fold := len(p) > 1 && (p[1] == ':' || strings.HasPrefix(p, `\\`)) // a Windows path
	fwd, back := strings.ReplaceAll(p, `\`, "/"), strings.ReplaceAll(p, "/", `\`)
	count := func(string) string { r.sum.Paths++; return to }
	for _, form := range []string{p, fwd, back} {
		s = r.token(s, form, fold, "", count)
	}
	// Encodings of the same path that glue it to other text.
	pct := strings.NewReplacer("/", "%2F", `\`, "%5C", ":", "%3A")
	for _, form := range []string{pct.Replace(fwd), pct.Replace(back), strings.ReplaceAll(back, `\`, `\\`)} {
		if form != p && form != fwd && form != back {
			s = r.tokenB(s, form, true, "", isAlnum, count)
		}
	}
	// Agent clients name a project folder after its path: every character that
	// is not a letter or a digit becomes "-" (or "_"): -Users-alice-work-app.
	for _, sep := range []byte{'-', '_'} {
		if enc := dashForm(p, sep); enc != "" {
			s = r.tokenB(s, enc, true, "", isAlnum, count)
		}
	}
	return s
}

// dashForm is p with every non-alphanumeric byte replaced by sep and the
// leading separators dropped; "" when fewer than two components remain, which
// would match ordinary words ("root").
func dashForm(p string, sep byte) string {
	b := []byte(p)
	for i, c := range b {
		if !isAlnum(c) {
			b[i] = sep
		}
	}
	e := strings.TrimLeft(string(b), string(sep))
	if !strings.ContainsRune(strings.Trim(e, string(sep)), rune(sep)) {
		return ""
	}
	return e
}

// user replaces the account name: whole-token from 3 characters, otherwise only
// in "name@" and in the home-directory forms of the three platforms.
func (r *redactor) user(s string) string {
	u := strings.TrimSpace(r.k.User)
	if i := strings.LastIndex(u, `\`); i >= 0 { // DOMAIN\name, as Windows reports it
		u = strings.TrimSpace(u[i+1:])
	}
	if u == "" || u == "user" {
		return s
	}
	if len(u) >= 3 {
		// A percent-encoded separator ("%2Falice-x") ends in a letter: it is a boundary too.
		for _, sep := range []string{"%2F", "%5C", "%3A"} {
			s = r.tokenB(s, sep+u, true, "", isAlnum, func(m string) string { r.sum.Users++; return m[:3] + "user" })
		}
		return r.tokenB(s, u, true, "", isAlnum, func(string) string { r.sum.Users++; return "user" })
	}
	for _, f := range []string{u + "@", "/Users/" + u, "/home/" + u, `\Users\` + u, "-Users-" + u, "-home-" + u,
		"%2FUsers%2F" + u, "%2Fhome%2F" + u, "%5CUsers%5C" + u} {
		keep := len(f) - len(u)
		if f[len(f)-1] == '@' {
			keep = 0
		}
		s = r.tokenB(s, f, true, "", isAlnum, func(string) string {
			r.sum.Users++
			if f[len(f)-1] == '@' {
				return "user@"
			}
			return f[:keep] + "user"
		})
	}
	return s
}

func (r *redactor) conceptIDs(s string) string {
	var ids []string
	for _, id := range r.k.ConceptIDs {
		if id = strings.TrimSpace(id); strings.Contains(id, "/") && !placeholderIDRE.MatchString(id) {
			ids = append(ids, id)
		}
	}
	// Numbered in order of first appearance, so find the positions first.
	ids = longestFirst(ids)
	type hit struct{ pos, id int }
	var hits []hit
	for i, id := range ids {
		for from := 0; ; {
			j := strings.Index(s[from:], id)
			if j < 0 {
				break
			}
			hits = append(hits, hit{from + j, i})
			from += j + len(id)
		}
	}
	sort.SliceStable(hits, func(a, b int) bool { return hits[a].pos < hits[b].pos })
	n := map[int]int{}
	for _, h := range hits {
		if _, ok := n[h.id]; !ok {
			n[h.id] = len(n) + 1
		}
	}
	for i, id := range ids {
		if num, ok := n[i]; ok {
			s = r.token(s, id, false, ".md", func(string) string { r.sum.ConceptIDs++; return fmt.Sprintf("area/page-%d", num) })
		}
	}
	return s
}

func (r *redactor) kbNames(s string) string {
	for i, name := range r.k.KBNames {
		to := fmt.Sprintf("kb-%d", i+1)
		if i < 26 {
			to = "kb-" + string(rune('a'+i))
		}
		// Names match in any ASCII case, so the placeholder guard compares folded.
		low := asciiLower(name)
		if len(name) < 3 || low == to || strings.HasPrefix(low, "kb-") && len(name) == 4 {
			continue
		}
		s = r.token(s, name, true, "", func(string) string { r.sum.KBNames++; return to })
	}
	return s
}

func longestFirst(in []string) []string {
	out := append([]string(nil), in...)
	sort.SliceStable(out, func(a, b int) bool { return len(out[a]) > len(out[b]) })
	return out
}

// token replaces whole-token occurrences of needle (ASCII case-insensitive when
// fold): not touching an alphanumeric, _ or - on either side, "." and every
// other byte counting as a boundary (fail closed: "alice.example" is redacted).
// A needle that starts or ends in a non-word byte ("ab@", "/home/ab") needs no
// boundary on that side. A suffix (".md") right after a match is consumed.
func (r *redactor) token(s, needle string, fold bool, suffix string, repl func(string) string) string {
	return r.tokenB(s, needle, fold, suffix, isWord, repl)
}

// tokenB is token with the bytes that continue a name given by word.
func (r *redactor) tokenB(s, needle string, fold bool, suffix string, word func(byte) bool, repl func(string) string) string {
	if needle == "" {
		return s
	}
	hay, nd := s, needle
	if fold {
		hay, nd = asciiLower(s), asciiLower(needle)
	}
	var b strings.Builder
	last := 0
	for from := 0; ; {
		j := strings.Index(hay[from:], nd)
		if j < 0 {
			break
		}
		i, e := from+j, from+j+len(nd)
		from = i + 1
		m := e
		if suffix != "" && strings.HasPrefix(s[e:], suffix) {
			m += len(suffix)
		}
		if i < last || word(nd[0]) && i > 0 && word(s[i-1]) || word(nd[len(nd)-1]) && m < len(s) && word(s[m]) {
			continue
		}
		if r.probe {
			r.found = append(r.found, [2]int{i, m})
			from = m
			continue
		}
		b.WriteString(s[last:i] + repl(s[i:e]))
		last, from = m, m
	}
	b.WriteString(s[last:])
	return b.String()
}

// isWord reports a byte that continues a name: ASCII alphanumeric, _ or -.
func isWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-'
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}
