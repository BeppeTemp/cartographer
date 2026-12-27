package gitx

import (
	"strings"
	"testing"
)

func TestRedactRemoteURLTable(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"https://bot:ghp_X@git.example.com/x.git", "https://git.example.com/x.git"},
		{"https://ghp_X@git.example.com/x.git", "https://git.example.com/x.git"},
		{"https://user:pa%ss@host/r.git", "https://host/r.git"},
		{"https://user:pa/ss@host/r.git", "https://host/r.git"},
		{"https://user:p#ss@host/r.git", "https://host/r.git"},
		{" https://user:pass@host/r.git", "https://host/r.git"},
		{"https://user:pass@[::1/r.git", "https://[::1/r.git"},
		{"git+https://TOKEN@host/r.git", "git+https://host/r.git"},
		{"https://host/r.git?access_token=abc&ref=main", "https://host/r.git"},
		{"https://host/r.git?private_token=abc", "https://host/r.git"},
		{"https://host/r.git?API_KEY=abc&Password=x&a=b", "https://host/r.git"},
		{"https://user:p@ss/word@host/r.git", "https://host/r.git"},
		{"//user:pass@host/r.git", "//host/r.git"},
		{"https:user:pass@host/r.git", "https:host/r.git"},
		{"https:///user:pass@host/r.git", "https://host/r.git"},
		{"https://host/r.git?sig=1&pwd=2&auth=3&access=4&ok=5", "https://host/r.git"},
		{"https://host/r.git#frag", "https://host/r.git"},
		{"https://user:p#ss@host/r.git#frag", "https://host/r.git"},
		{"C:\\dir@x\\r", "C:\\dir@x\\r"},
		{"ssh://git@host/r.git", "ssh://git@host/r.git"},
		{"ssh://git:pw@host/r.git", "ssh://git@host/r.git"},
		{"https://host/r.git?passwd=x&pass=y&pat=z&jwt=a&bearer=b&credential=c", "https://host/r.git"},
		{"https://host/r.git?a=1;private_token=zzz", "https://host/r.git"},
		{"https://host/r.git?x=1#f", "https://host/r.git"},
		{"bot:ghp_x@github.com:o/r.git", "github.com:o/r.git"},
		{"bot:ghp_x@github.com:o/r.git?pat=q", "github.com:o/r.git"},
		{"ext::https://bot:pw@h/r", "ext::https://h/r"},
		{"ext::https://h/r?token=pw", "ext::https://h/r"},
		{"git@host:owner/r.git", "git@host:owner/r.git"},
		{"git@host:o/r.git", "git@host:o/r.git"},
		{"/srv/repos/r.git", "/srv/repos/r.git"},
		{"https://host/r.git", "https://host/r.git"},
	}
	for _, c := range cases {
		if got := RedactRemoteURL(c.in); got != c.want {
			t.Errorf("RedactRemoteURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// AC-three-small-guards-1: a remote whose password has no clear end is not
// shown; "#", "/" and "%" inside a password leave the host only.
func TestRedactRemoteURLNotShown(t *testing.T) {
	t.Parallel()
	for _, in := range notShownRemotes {
		if got := RedactRemoteURL(in.remote); got != "[remote not shown]" {
			t.Errorf("RedactRemoteURL(%q) = %q, want not shown", in.remote, got)
		}
	}
	for in, want := range map[string]string{
		"bot:pa#ss@host:team/kb.git":     "host:team/kb.git",
		"bot:pa/ss@host:team/kb.git":     "host:team/kb.git",
		"bot:pa%ss@host:team/kb.git":     "host:team/kb.git",
		"https://bot:pa#ss@host/kb.git":  "https://host/kb.git",
		"https://bot:pa/ss@host/kb.git":  "https://host/kb.git",
		"https://bot:12/ss@host/kb.git":  "https://host/kb.git",
		"https://bot:pa%ss@host/kb.git":  "https://host/kb.git",
		"ext::https://bot:pa#ss@host/kb": "ext::https://host/kb",
	} {
		if got := RedactRemoteURL(in); got != want {
			t.Errorf("RedactRemoteURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// notShownRemotes are remotes that are not shown, each with the parts of its
// password of 4 characters or more.
var notShownRemotes = []struct {
	remote string
	parts  []string
}{
	{"bot:pass?word@host:team/kb.git", []string{"pass?word", "pass", "word"}},
	{"bot:pa?ss@host:team/kb.git", []string{"pa?ss"}},
	{"bot:p@a?ss@host:team/kb.git", []string{"p@a?ss", "a?ss"}},
	{"//bot:pa?ss@host/x", []string{"pa?ss"}},
	{"https:bot:pa?ss@host/x", []string{"pa?ss"}},
	{"https://bot:pa?ss@host/kb.git", []string{"pa?ss"}},
	{"https://bot:12?ss@host/kb.git", []string{"12?ss"}},
	{"https://bot:12#ss@host/kb.git", []string{"12#ss"}},
	{"https://bot:12/ss?x@host/kb.git", []string{"12/ss?x", "12/ss", "ss?x"}},
	{"https://bot:s3cr?t-w0rd@host/kb.git", []string{"s3cr?t-w0rd", "s3cr", "t-w0rd"}},
	{"https://tok?en@host/kb.git", []string{"tok?en"}},
	{"https://tok3n?w0rd@host/kb.git", []string{"tok3n?w0rd", "tok3n", "w0rd"}},
	{"ssh://bot:12?ss@host/kb.git", []string{"12?ss"}},
	{"ext::https://bot:12?ss@host/x", []string{"12?ss"}},
	{"https://host/kb.git?mail=a@b", nil},
}

// AC-three-small-guards-2: no form of a remote that is not shown, and no part of
// its password, survives in a text.
func TestRedactRemoteTextNotShown(t *testing.T) {
	t.Parallel()
	for _, c := range notShownRemotes {
		cut := c.remote
		if i := strings.IndexAny(cut, "?#"); i >= 0 {
			cut = cut[:i]
		}
		forms := append([]string{c.remote, cut}, c.parts...)
		text := "fatal: '" + strings.Join(forms, "' and '") + "'"
		got := RedactRemoteText(text, c.remote)
		for _, f := range forms {
			if strings.Contains(got, f) {
				t.Errorf("RedactRemoteText(%q, %q) = %q, still holds %q", text, c.remote, got, f)
			}
		}
	}
}

func TestRedactRemoteURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"https with user and token", "https://user:ghp_secret@gitlab.com/o/wiki.git", "https://gitlab.com/o/wiki.git"},
		{"https with token only", "https://ghp_secret@github.com/o/wiki.git", "https://github.com/o/wiki.git"},
		{"https without credentials", "https://github.com/o/wiki.git", "https://github.com/o/wiki.git"},
		{"ssh keeps the username", "ssh://git@github.com/o/wiki.git", "ssh://git@github.com/o/wiki.git"},
		{"ssh drops the password", "ssh://git:secret@github.com/o/wiki.git", "ssh://git@github.com/o/wiki.git"},
		{"scp-style is left alone", "git@github.com:o/wiki.git", "git@github.com:o/wiki.git"},
		{"local path is left alone", "/srv/wiki.git", "/srv/wiki.git"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactRemoteURL(tc.in); got != tc.want {
				t.Errorf("RedactRemoteURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if strings.Contains(RedactRemoteURL(tc.in), "secret") {
				t.Errorf("RedactRemoteURL(%q) leaked credential material", tc.in)
			}
		})
	}
}
