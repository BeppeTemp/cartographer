package feedback

import (
	"strings"
	"testing"
)

// Tokens are assembled at runtime (D259, D1202): never a literal in source.
func tok() string { return "ghp_" + strings.Repeat("a1B2", 9) }

// known is the fixture: placeholder-style values only (D259).
func known() Known {
	return Known{
		KBNames:     []string{"team-kb", "docs-kb"},
		ServerHosts: []string{"meridian.example.com:8443", "git.example.net"},
		User:        "alice",
		Home:        "/home/alice",
		Workspaces:  []string{"/home/alice/work/app", "/home/alice/work"},
		ConceptIDs:  []string{"ops/runbook-db", "dev/design-notes"},
	}
}

func TestRedactClasses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, in, want string }{
		{"secretscan", "token " + tok() + " end", "token [removed] end"},
		{"jwt", "got eyJhbGciOi.eyJzdWIiOiIx.c2ln here", "got [removed] here"},
		{"bearer", "got Bearer abcdEFGH1234", "got Bearer [removed]"},
		{"authorization header", "Authorization: Bearer abcdEFGH1234", "Authorization: [removed]"},
		{"authorization token", "Authorization: token abcd", "Authorization: [removed]"},
		{"password key", "password: hunter2hunter2 ok", "password: [removed]"},
		{"password phrase", "password: correct horse battery", "password: [removed]"},
		{"password quoted phrase", "password = 'my secret phrase here' next", "password = '[removed]' next"},
		{"url userinfo host", "https://user:pw@git.company.es/x", "https://example.com"},
		{"url single label", "https://user:pw@nas/x", "https://example.com"},
		{"url ipv6", "https://[fd00::5]:8080/x", "https://example.com"},
		{"url ipv6 userinfo", "http://u:p@[fd00::5]/x", "http://example.com"},
		{"country hosts", "nas.se and gitlab.corp.ru, svc_a.corp.lan", "example.com and example.org, example.net"},
		{"file names kept", "see main.go, config.yaml and v1.2.3", "see main.go, config.yaml and v1.2.3"},
		{"quoted env", `API_TOKEN="abc"`, `API_TOKEN="[removed]"`},
		{"email", "mail alice@corp.example.com now", "mail user@example.com now"},
		{"scp remote", "git clone git@gitlab.corp.example.com:team/repo.git", "git clone user@example.com:path"},
		{"bare fqdn", "ping db1.corp.example.org and main.go", "ping example.com and main.go"},
		{"allowed host", "docs at beppetemp.github.io and github.com", "docs at beppetemp.github.io and github.com"},
		{"own url with userinfo", "https://alice@github.com/" + Repo + "/issues", "https://example.com"},
		{"own url with port", "https://github.com:444/" + Repo, "https://example.com"},
		{"own pages lookalike", "https://beppetemp.github.io/cartographer-evil/x", "https://example.com"},
		{"own pages", "https://beppetemp.github.io/cartographer/x", "https://beppetemp.github.io/cartographer/x"},
		{"long run", "id " + strings.Repeat("0a", 20) + " x", "id [removed] x"},
		{"long run letters only is kept", "id " + strings.Repeat("a", 40), "id " + strings.Repeat("a", 40)},
		{"userinfo", "ssh bob:hunter2@host", "ssh [removed]@host"},
		{"query", "GET /x?api_key=abc123&page=2", "GET /x?api_key=[removed]&page=2"},
		{"url", "see https://other.example.org/a/b?q=1#f", "see https://example.com"},
		{"own url kept", "see https://github.com/" + Repo + "/issues/1", "see https://github.com/" + Repo + "/issues/1"},
		{"own url case", "see https://github.com/beppetemp/cartographer/issues", "see https://github.com/beppetemp/cartographer/issues"},
		{"lookalike repo", "https://github.com/" + Repo + "-fork/x", "https://example.com"},
		{"server host bare", "dial meridian.example.com:8443 and git.example.net.", "dial example.com and example.org."},
		{"two hosts distinct", "https://a.example.org/x https://b.example.org/y https://a.example.org/z", "https://example.com https://example.org https://example.com"},
		{"ipv4", "to 10.0.0.7 failed", "to example.com failed"},
		{"workspace", "in /home/alice/work/app/cmd and /home/alice/work/x", "in $HOME/project/cmd and $HOME/project-2/x"},
		{"home", "cfg /home/alice/.config/x", "cfg $HOME/.config/x"},
		{"windows home", `C:\Users\Alice\x`, `C:\Users\Alice\x`},
		{"user token", "hello alice, alice@host", "hello user, user@host"},
		{"user is a prefix only", "alicia", "alicia"},
		{"concept id", "see [[ops/runbook-db]] and dev/design-notes.md and ops/runbook-db", "see [[area/page-1]] and area/page-2 and area/page-1"},
		{"kb names", "in team-kb and docs-kb, not team-kb-2", "in kb-a and kb-b, not team-kb-2"},
		{"kb names any case", "in TEAM-KB, Team-Kb and DOCS-kb, not TEAM-KB-2", "in kb-a, kb-a and kb-b, not TEAM-KB-2"},
		{"concept id stays case-sensitive", "see OPS/RUNBOOK-DB and ops/runbook-db", "see OPS/RUNBOOK-DB and area/page-1"},
	} {
		k := known()
		if c.name == "windows home" {
			k.Home = `C:\Users\Alice`
			c.want = `$HOME\x`
		}
		got, _ := Redact(c.in, k)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// A bare IPv6 address is replaced as an IPv4 one is; loopback, the documentation
// range, the times, MACs and the "a::b" shape of code stay.
func TestRedactBareIPv6(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, in, want string }{
		{"dial error", "dial tcp [fd00::5]:8080: connect: connection refused", "dial tcp [example.com]:8080: connect: connection refused"},
		{"lookup", "lookup kb.example.com on fd00::53: no such host", "lookup example.org on example.com: no such host"},
		{"zone", "peer fe80::1%eth0 seen", "peer example.com seen"},
		{"zone with a dot", "peer fe80::1%en0.1 seen", "peer example.com seen"},
		{"label ipv6:", "ipv6:fd00::5", "ipv6:example.com"},
		{"label inet6:", "inet6:fd00::5", "inet6:example.com"},
		{"label ip_", "ip_fd00::5", "example.org"},
		{"label addr:", "addr:fd00::5", "addr:example.com"},
		{"label ipv6: with eight groups", "ipv6:fd00:0:0:0:0:0:0:5", "ipv6:example.com"},
		{"label with eight groups and a digit", "ipv6:fd00:1:2:3:4:5:6:7", "ipv6:example.com"},
		{"all eight groups", "peer fd00:1:2:3:4:5:6:7 seen", "peer example.com seen"},
		{"two groups", "peer cafe::babe seen", "peer example.com seen"},
		{"leading ::", "peer ::dead:beef seen", "peer example.com seen"},
		{"digit groups", "peer 1::1 seen", "peer example.com seen"},
		{"three groups", "peer 3:4::5:6 seen", "peer example.com seen"},
		{"face::bad is replaced", "peer face::bad seen", "peer example.com seen"},
		{"dead::beef is replaced", "peer dead::beef seen", "peer example.com seen"},
		{"zone then a full stop", "peer fe80::1%en0.1. seen", "peer example.com. seen"},
		{"kept", "loopback ::1 and 2001:db8::7 stay", "loopback ::1 and 2001:db8::7 stay"},
		{"not addresses", "at 12:34:56 mac 00:1a:2b:3c:4d:5e, a::b and std::string", "at 12:34:56 mac 00:1a:2b:3c:4d:5e, a::b and std::string"},
		{"code word", "cafe::Foo in code", "cafe::Foo in code"},
		{"mapped", "peer ::ffff:1.2.3.4 seen", "peer example.com seen"},
		{"glued name keeps no group", "ip_fd00:1::5", "example.org"},
		{"name glued to the left", "hostfd00:1::5", "example.org"},
		{"name glued, long group", "ip6fd00::5", "example.org"},
		{"underscore ends the address", "fd00::5_eth0", "example.com_eth0"},
		{"port without brackets", "fd00::5:39273", "example.com:39273"},
		{"label with port", "ipv6:fd00::5:39273", "ipv6:example.com:39273"},
		{"eight groups and a port", "fd00:1:2:3:4:5:6:7:443", "example.com:443"},
		{"zone with eight groups", "fe80:0:0:0:0:0:0:1%eth0", "example.com"},
		{"six groups and an IPv4 tail", "fd00:0:0:0:0:0:10.0.0.7", "example.com"},
		{"six groups and an IPv4 tail after a label", "ipv6:fd00:0:0:0:0:0:10.0.0.7", "ipv6:example.com"},
		{"six groups, an IPv4 tail and a zone", "fd00:0:0:0:0:0:10.0.0.7%eth0", "example.com"},
		{"bracketed six groups and an IPv4 tail", "[fd00:0:0:0:0:0:10.0.0.7]:8080", "[example.com]:8080"},
		{"a letter after the address stays", "fd00::5x", "fd00::5x"},
		{"digits and colons are not an address", "12:34:56 and 1:2:3", "12:34:56 and 1:2:3"},
	} {
		got, _ := Redact(c.in, known())
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		// A second pass changes nothing.
		again, _ := Redact(got, known())
		if again != got {
			t.Errorf("%s: second pass changed %q to %q", c.name, got, again)
		}
	}
}

// A KB named like its own placeholder (kb-x shape) is skipped in any case: the
// guard folds like the match, so a second pass still replaces nothing.
func TestRedactPlaceholderShapedKBName(t *testing.T) {
	t.Parallel()
	k := Known{KBNames: []string{"KB-A", "Kb-b"}}
	got, sum := Redact("in kb-a, KB-A and Kb-B", k)
	if got != "in kb-a, KB-A and Kb-B" || sum.KBNames != 0 {
		t.Errorf("got %q, %+v", got, sum)
	}
}

func TestRedactShortUser(t *testing.T) {
	t.Parallel()
	k := Known{User: "al"}
	got, _ := Redact("al@host, /home/al/x, C:\\Users\\al\\x, also al and all", k)
	if want := "user@host, /home/user/x, C:\\Users\\user\\x, also al and all"; got != want {
		t.Errorf("got %q", got)
	}
}

func TestRedactIdempotentAndSummary(t *testing.T) {
	t.Parallel()
	in := strings.Join([]string{
		"team-kb at meridian.example.com:8443 by alice in /home/alice/work/app", "https://other.example.org/p?token=zz9",
		"[[ops/runbook-db]] ops/runbook-db.md", tok(), "Bearer abcdEFGH1234", "10.1.2.3", "bob:pw@host", "bob@corp.example.com git@git2.example.net:t/r.git db1.corp.example.org", "password: x1x1x1 Authorization: token abcd",
	}, "\n")
	once, sum := Redact(in, known())
	twice, sum2 := Redact(once, known())
	if once != twice {
		t.Errorf("not idempotent:\n%q\n%q", once, twice)
	}
	if sum.Total() == 0 || sum2.Total() != 0 || sum.Secrets < 4 || sum.KBNames != 1 || sum.ConceptIDs != 2 || sum.Users != 1 {
		t.Errorf("summary %+v then %+v", sum, sum2)
	}
}

// A draft that cites every known value in several shapes must come out with
// none of them.
func TestRedactNoKnownValueSurvives(t *testing.T) {
	t.Parallel()
	k := known()
	values := []string{"team-kb", "docs-kb", "meridian.example.com:8443", "git.example.net", "alice", "/home/alice/work/app", "ops/runbook-db", "dev/design-notes"}
	for _, shape := range []string{
		"plain %s end", "https://%s/x", `"%s"`, "[link](%s)", "[[%s]]", "(%s)", "%s.md", "path:%s;", "x=%s,", "`%s`", "%s:", "/%s/", "**%s**",
	} {
		for _, v := range values {
			in := strings.ReplaceAll(shape, "%s", v)
			out, _ := Redact(in, k)
			if strings.Contains(strings.ToLower(out), strings.ToLower(v)) {
				t.Errorf("%q -> %q still holds %q", in, out, v)
			}
		}
		// KB names also in upper and mixed case; concept IDs are case-sensitive paths.
		for _, v := range []string{"team-kb", "docs-kb"} {
			for _, w := range []string{strings.ToUpper(v), strings.ToUpper(v[:1]) + v[1:], v[:len(v)-1] + "B"} {
				in := strings.ReplaceAll(shape, "%s", w)
				out, _ := Redact(in, k)
				if strings.Contains(strings.ToLower(out), v) {
					t.Errorf("%q -> %q still holds %q", in, out, w)
				}
			}
		}
	}
}

func TestFixtureUsesPlaceholdersOnly(t *testing.T) {
	t.Parallel()
	k := known()
	for _, h := range k.ServerHosts {
		if host := hostOnly(h); !strings.HasSuffix(host, ".example.com") && !strings.HasSuffix(host, ".example.net") {
			t.Errorf("fixture host %q is not a placeholder", h)
		}
	}
	if k.User != "alice" || !strings.HasPrefix(k.Home, "/home/alice") {
		t.Errorf("fixture user/home %q %q", k.User, k.Home)
	}
}

func TestRedactSecretKindsInEitherOrder(t *testing.T) {
	t.Parallel()
	gh := tok()
	aws := "AKIA" + strings.Repeat("AB23", 4)
	sk := "sk-" + strings.Repeat("aB3d", 12)
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("MIIEowIBAAKCAQEA", 2) + "\n-----END RSA PRIVATE KEY-----"
	for _, in := range []string{
		aws + " " + gh, gh + " " + aws, sk + " " + gh, gh + " " + sk, gh + "," + aws + "," + sk,
		pem + "\n" + gh, gh + "\n" + pem + "\n" + aws, "x " + gh + " " + pem,
	} {
		out, sum := Redact(in, Known{})
		for _, secret := range []string{gh, aws, sk, "MIIEow"} {
			if strings.Contains(out, secret) {
				t.Errorf("%q leaks %q", in, secret[:6])
			}
		}
		if sum.Secrets == 0 || strings.Contains(out, "PRIVATE KEY") && strings.Contains(in, "MIIEow") && strings.Contains(out, "AKIA") {
			t.Errorf("%q -> %q (%+v)", in, out, sum)
		}
	}
}

// The account name and the paths also leak glued to "-" or "_" (an agent
// client's per-project folder), percent-encoded and JSON-escaped (#2097).
func TestRedactEncodedPathForms(t *testing.T) {
	t.Parallel()
	posix := Known{User: "alice", Home: "/Users/alice", Workspaces: []string{"/Users/alice/work/app"}}
	win := Known{User: "alice", Home: `C:\Users\alice`, Workspaces: []string{`C:\Users\alice\work\app`}}
	domain := Known{User: `EXAMPLE-PC\alice`, Home: `C:\Users\alice`}
	short := Known{User: "al", Home: "/home/al"}
	for _, c := range []struct {
		name, in, want string
		k              Known
	}{
		{"user in a dash path", "dir /x/-Users-alice-Documents/y", "dir /x/-$HOME-Documents/y", posix},
		{"user before underscore", "name:alice_x", "name:user_x", posix},
		{"workspace dash form with a tail", "~/.claude/projects/-Users-alice-work-app-sub/a.txt", "~/.claude/projects/-$HOME/project-sub/a.txt", posix},
		{"windows dash form", "C--Users-alice-work-app", "$HOME/project", win},
		{"underscore form", "_Users_alice_work_app", "_$HOME/project", posix},
		{"percent", "file%3A%2F%2F%2FUsers%2Falice%2Fx and %2fusers%2fALICE%2f", "file%3A%2F%2F$HOME%2Fx and $HOME%2f", posix},
		{"percent with dash tail", "%2FUsers%2Falice-Documents%2Fx", "$HOME-Documents%2Fx", posix},
		{"percent user with underscore tail", "%2Fhome%2Falice_x", "%2Fhome%2Fuser_x", Known{User: "alice", Home: "/srv/other"}},
		{"percent short user", "%2Fhome%2Fal-x", "%2Fhome%2Fuser-x", Known{User: "al"}},
		{"empty name after the domain", `a@b /Users/x EXAMPLE-PC\`, `a@b /Users/x EXAMPLE-PC\`, Known{User: `EXAMPLE-PC\`}},
		{"placeholder name after the domain", "user alice", "user alice", Known{User: `EXAMPLE-PC\user`}},
		{"json backslashes", `{"p":"C:\\Users\\alice\\x"}`, `{"p":"$HOME\\x"}`, win},
		{"domain user", "owner alice on EXAMPLE-PC", "owner user on EXAMPLE-PC", domain},
		{"short user", "-home-al-x", "-$HOME-x", short},
		{"no false positive", "malice alicex Users-bob", "malice alicex Users-bob", posix},
		{"single component has no dash form", "run as root, --root", "run as root, --root", Known{User: "bob", Home: "/root"}},
	} {
		got, _ := Redact(c.in, c.k)
		if got != c.want {
			t.Errorf("%s: %q -> %q, want %q", c.name, c.in, got, c.want)
		}
		if again, _ := Redact(got, c.k); again != got {
			t.Errorf("%s: not idempotent: %q -> %q", c.name, got, again)
		}
	}
}

// A systemd template unit instance is not an address (#2908): it stays as
// written and is not counted.
func TestRedactKeepsSystemdUnits(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"systemctl --user status user@1000.service",
		"user@1000.service: Failed with result 'exit-code'.",
		"cgroup /app/user@1000.service/x",
		"a@1.service a@1.socket a@1.timer a@1.target a@1.mount a@1.automount",
		"a@1.swap a@1.path a@1.slice a@1.scope (a@1.device)",
		"see user@1000.service.",
	} {
		got, sum := Redact(in, known())
		if got != in || sum.Total() != 0 {
			t.Errorf("%q:\n got %q (%+v)", in, got, sum)
		}
	}
}

// Anything that could be a host or an address is still replaced.
func TestRedactNearSystemdUnits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, in, want string }{
		{"longer domain", "a@1000.service.example.com", "user@example.com"},
		{"longer domain after _", "a@1000.service_x.corp.com", "user@example.com"},
		{"longer domain after ..", "a@1000.service..corp.com", "user@example.com..example.com"},
		{"non-ASCII label after", "a@1000.service.é", "user@example.com.é"},
		{"drop-in directory", "user@1000.service.d", "user@example.com"},
		{"letter in the instance", "a@10a0.service", "user@example.com"},
		{"named instance", "getty@tty1.service", "user@example.com"},
		{"IP address", "a@10.0.0.7", "user@example.com"},
		{"dotted instance", "a@10.0.service", "user@example.com"},
		{"unknown unit type", "a@1000.services", "user@example.com"},
		{"upper-case suffix", "a@1000.Service", "user@example.com"},
		{"dotted name", "jane.doe@1.service", "user@example.com"},
		{"tagged name", "jane+x@1.service", "user@example.com"},
		{"non-ASCII name", "jöhn@1.service", "jöuser@example.com"},
		{"two @", "jane@corp@1.service", "jane@user@example.com"},
		{"no name", "see @1000.service", "see @example.com"},
		{"scp remote", "user@1000.service:team/repo", "user@example.com:path"},
		{"URL authority", "https://a@1000.service/x", "https://example.com"},
		{"userinfo with password", "a:hunter2@1.service", "[removed]@example.com"},
		{"host without @", "ping 1000.service", "ping example.com"},
		{"host beside a unit", "a@1.service on db.corp.org", "a@1.service on example.com"},
		{"address beside a unit", "a@1.service jane@corp.org", "a@1.service user@example.com"},
		{"the user as unit name", "alice@1.service", "user@1.service"},
		{"a KB as unit name", "team-kb@1.service", "kb-a@1.service"},
	} {
		if got, _ := Redact(c.in, known()); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// An IPv4 address with a name attached to it has no word boundary there (#2976).
func TestRedactIPv4AttachedToAName(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in, want string
		hosts    int
	}{
		// AC-ipv4-attached-to-a-name-1: attached before or after.
		{"host_10.0.0.1", "example.org", 2},
		{"ip10.0.0.1", "example.org", 2},
		{"rack12192.168.0.1", "example.org", 2},
		{"é10.0.0.1", "éexample.com", 1},
		{"10.0.0.1_eth0", "example.com_eth0", 1},
		{"10.0.0.1x", "example.org", 2},
		{"v0.28.1.2", "example.org", 2},
		{"team_10.0.0.1:8080 team_10.0.0.2:8080 team_10.0.0.1:8080", "example.net:8080 example-4.com:8080 example.net:8080", 6},
		// AC-ipv4-attached-to-a-name-2: an IPv4-mapped address stays one address.
		{"peer ::ffff:10.0.0.7 and ip_10.0.0.8", "peer example.com and example.net", 3},
		// AC-ipv4-attached-to-a-name-3: replaced as before.
		{"addr 10.0.0.1", "addr example.com", 1},
		{"10.0.0.1:8080", "example.com:8080", 1},
		{"10.0.0.1/24", "example.com/24", 1},
		// AC-client-rc-fixes-5: five or more groups are no address.
		{"1.2.3.4.5", "1.2.3.4.5", 0},
		{"v1.2.3.4.5", "v1.2.3.4.5", 0},
		{"build 1.2.3.4.5.6.7.8.9.", "build 1.2.3.4.5.6.7.8.9.", 0},
		{"v34.0.1.2.9", "v34.0.1.2.9", 0},
		// Four digits or more after an address are no octet: it is replaced.
		{"access-10.0.0.7.20241228.log", "access-example.com.20241228.log", 1},
		{"connect to 10.0.0.7.52344 refused", "connect to example.com.52344 refused", 1},
		// Nor is such a group before an address, undotted from it or not.
		{"log-20241228.10.0.0.7.gz", "log-20241228.example.com.gz", 1},
		{"access.20241228.10.0.0.7.log", "access.20241228.example.com.log", 1},
		{"52344.10.0.0.7", "example.org", 2},
		{"2024.10.0.0.7", "example.org", 2},
		{"IP 52344.10.0.0.1.443 > x", "IP 52344.example.com.443 > x", 1},
		{"2024.10.0.0.7.8", "2024.10.0.0.7.8", 0},
		{"10.0.0.7", "example.com", 1},
		{"10.0.0.7:80", "example.com:80", 1},
		{"10.0.0.0/8", "example.com/8", 1},
		{"http://10.0.0.7/x", "http://example.com", 1},
		{"at 10.0.0.7.Then", "at example.org", 2},
		{"IP 10.0.0.1.51234 > 10.0.0.2.443", "IP example.com.51234 > example.org.443", 2},
		{"10.0.0.1.443 -> 10.0.0.2.5000", "example.com.443 -> example.org.5000", 2},
		{"tcp4 0 0 10.0.0.1.52344 10.0.0.2.443 ESTABLISHED", "tcp4 0 0 example.com.52344 example.org.443 ESTABLISHED", 2},
		{"udp4 0 0 10.0.0.1.123 *.*", "udp4 0 0 example.com.123 *.*", 1},
		{"tcp build 1.2.3.4.5.6", "tcp build 1.2.3.4.5.6", 0},
		{"tcp\nbuild 1.2.3.4.5", "tcp\nbuild 1.2.3.4.5", 0},
		// AC-ipv4-attached-to-a-name-4: versions stay.
		{"1.2.3", "1.2.3", 0},
		{"v1.2.3", "v1.2.3", 0},
		{"10.0.26100.2314", "10.0.26100.2314", 0},
		{"1.2.3.4567", "1.2.3.4567", 0},
		// The long last group is skipped whole: no match starts inside it.
		{"1.2.3.4567.10.0.0.1", "example.org", 2},
	} {
		got, sum := Redact(c.in, Known{})
		if got != c.want || sum.Hosts != c.hosts {
			t.Errorf("%q:\n got %q (%d hosts)\nwant %q (%d hosts)", c.in, got, sum.Hosts, c.want, c.hosts)
		}
		// AC-ipv4-attached-to-a-name-5: a second pass changes nothing.
		if again, s := Redact(got, Known{}); again != got || s.Total() != 0 {
			t.Errorf("%q: second pass %q (%+v)", c.in, again, s)
		}
	}
}

// An address inside a value the caller knows goes with the whole value: replaced
// on its own first, the value would no longer be found and its names would stay.
// AC-ipv4-attached-to-a-name-3
func TestRedactIPv4InsideAKnownValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		k        Known
		in, want string
	}{
		{Known{Workspaces: []string{"/work/acme/app-v1.2.3.4"}}, "in /work/acme/app-v1.2.3.4/x", "in $HOME/project/x"},
		{Known{Workspaces: []string{"/work/acme/app-1.2.3.4"}}, "in -work-acme-app-1-2-3-4 and %2Fwork%2Facme%2Fapp-1.2.3.4", "in -$HOME/project and $HOME/project"},
		{Known{Home: "/home/acme_10.0.0.1"}, "in /home/acme_10.0.0.1/x", "in $HOME/x"},
		{Known{ConceptIDs: []string{"clients/acme/v1.2.3.4"}}, "see clients/acme/v1.2.3.4.md", "see area/page-1"},
		{Known{KBNames: []string{"acme_10.0.0.1"}}, "kb acme_10.0.0.1", "kb kb-a"},
		// A longer name is not the known value: the address still goes.
		{Known{Workspaces: []string{"/work/app_10.0.0.1"}}, "/work/app_10.0.0.1x", "/work/example.org"},
		// A host name in the value is rewritten first, so the value is not found
		// later: the address must not be left to it.
		{Known{Workspaces: []string{"/work/acme.io/app_10.0.0.1"}}, "/work/acme.io/app_10.0.0.1", "/work/example.com/example.net"},
		// The same when only the text around the value makes it a host name.
		{Known{Workspaces: []string{"/srv/10.0.0.1/app"}}, "/srv/10.0.0.1/app.old", "/srv/example.org/example.com"},
		// An earlier pass rewrites part of the value, so it is not found later.
		{Known{User: "alice", ConceptIDs: []string{"hosts/alice-10.0.0.1"}}, "hosts/alice-10.0.0.1", "hosts/example.org"},
		// A value that is a piece of the address would break it apart.
		{Known{User: "168", ConceptIDs: []string{"hosts/a-192.168.0.1"}}, "hosts/a-192.168.0.1", "hosts/example.org"},
		// Not so when the whole value is replaced by an earlier pass than the piece.
		{Known{User: "168", Workspaces: []string{"/work/acme/v192.168.0.1"}}, "/work/acme/v192.168.0.1", "$HOME/project"},
		// A value that only crosses an edge of the address breaks it apart too.
		{Known{User: "app-10", ConceptIDs: []string{"hosts/app-10.0.0.1"}}, "hosts/app-10.0.0.1", "hosts/example.org"},
	} {
		got, _ := Redact(c.in, c.k)
		if got != c.want {
			t.Errorf("Redact(%q) = %q, want %q", c.in, got, c.want)
		}
		if again, _ := Redact(got, c.k); again != got {
			t.Errorf("Redact(%q) a second time = %q", got, again)
		}
	}
}
