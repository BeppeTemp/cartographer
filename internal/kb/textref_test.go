package kb

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// textRefCases is the table both ExtractTextRefs and RewriteTextRef answer to:
// the texts the extractor must list, in order, for a body.
var textRefCases = []struct {
	name, body string
	want       []string
}{
	{"plain", "See kb-a:ops/runbook for it.", []string{"kb-a:ops/runbook"}},
	{"line start", "kb-a:ops/runbook is the one.", []string{"kb-a:ops/runbook"}},
	{"list item", "- kb-a:ops/runbook\n- kb-b:x", []string{"kb-a:ops/runbook", "kb-b:x"}},
	{"after punctuation", "(see kb-a:ops/x), then \"kb-b:y\" and [kb-a:z", []string{"kb-a:ops/x", "kb-b:y", "kb-a:z"}},
	{"trailing punctuation", "See kb-a:ops/x. Or kb-a:ops/y, kb-a:ops/z; kb-a:ops/w: ok (kb-a:ops/v).", []string{"kb-a:ops/x", "kb-a:ops/y", "kb-a:ops/z", "kb-a:ops/w", "kb-a:ops/v"}},
	{"md suffix", "See kb-a:ops/x.md now.", []string{"kb-a:ops/x.md"}},
	{"duplicates once", "kb-a:x and kb-a:x and kb-a:y and kb-a:x", []string{"kb-a:x", "kb-a:y"}},
	{"code span", "Run `kb-a:ops/x` here.", nil},
	{"fence", "```\nkb-a:ops/x\n```\nkb-a:y", []string{"kb-a:y"}},
	{"wiki-link cross", "[[kb:kb-a/x]]", nil},
	{"wiki-link scheme-less", "[[kb-a:x]] and [[kb-a:x|label kb-a:y]]", nil},
	{"markdown link target", "[t](kb-a:x)", nil},
	{"markdown link text", "[see kb-a:x](other.md)", nil},
	{"url", "https://kb-a:80/x and http://example.com/a", nil},
	{"longer name is its own name", "foo-kb-a:x", []string{"foo-kb-a:x"}},
	{"longer token", "a/kb-a:x and e-mail@kb-a:x and x.kb-a:y and kb:kb-a:z", nil},
	{"invalid id", "kb-a:/abs and kb-a:../x and kb-a: and kb-a:// and :x", nil},
	{"scheme name", "kb:ops/x", nil},
	{"non ascii before", "é" + "kb-a:x", nil},
}

// AC-text-refs-to-links-1
func TestExtractTextRefs(t *testing.T) {
	t.Parallel()
	for _, c := range textRefCases {
		var got []string
		for _, r := range ExtractTextRefs(c.body) {
			got = append(got, r.Text)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	got := ExtractTextRefs("See kb-a:ops/x.md.")
	if len(got) != 1 || got[0].KB != "kb-a" || got[0].ID != "ops/x" {
		t.Errorf("name and id of a .md token: %+v", got)
	}
}

// AC-text-refs-to-links-2
func TestRewriteTextRef(t *testing.T) {
	t.Parallel()
	for _, c := range textRefCases {
		for _, text := range c.want {
			link := "[[kb:" + strings.Replace(strings.TrimSuffix(text, ".md"), ":", "/", 1) + "]]"
			out := RewriteTextRef(c.body, text, link)
			if out == c.body {
				t.Errorf("%s: %q was listed and not rewritten", c.name, text)
			}
			// The rewrite touches exactly what the extractor listed: the rest of the
			// body is byte for byte the same, and the same text is gone.
			rest := strings.NewReplacer(link, text).Replace(out)
			if rest != c.body {
				t.Errorf("%s: other bytes changed:\n%q\n%q", c.name, rest, c.body)
			}
			for _, r := range ExtractTextRefs(out) {
				if r.Text == text {
					t.Errorf("%s: %q still found after the rewrite", c.name, text)
				}
			}
			if again := RewriteTextRef(out, text, link); again != out {
				t.Errorf("%s: not idempotent: %q", c.name, again)
			}
		}
		// A text the extractor does not list is never rewritten.
		if out := RewriteTextRef(c.body, "kb-a:nothing-here", "[[kb:kb-a/nothing-here]]"); out != c.body {
			t.Errorf("%s: unlisted text rewritten", c.name)
		}
	}
	// Code, fences and links are left alone, the token outside them is not.
	body := "`kb-a:x` and kb-a:x\n```\nkb-a:x\n```\n[t](kb-a:x) [[kb-a:x]]\n"
	want := "`kb-a:x` and [[kb:kb-a/x]]\n```\nkb-a:x\n```\n[t](kb-a:x) [[kb-a:x]]\n"
	if got := RewriteTextRef(body, "kb-a:x", "[[kb:kb-a/x]]"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

// A large body is scanned in linear time: the skip ranges are searched, not
// walked per colon (a 400 KB body with thousands of links took seconds).
func TestScanTextRefsIsLinear(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for i := 0; b.Len() < 400_000; i++ {
		b.WriteString("a [[note-" + strconv.Itoa(i) + "]] and [t](x.md) and kb-a:ops/p" + strconv.Itoa(i) + " here.\n")
	}
	start := time.Now()
	refs := ExtractTextRefs(b.String())
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("scanning %d bytes took %v", b.Len(), d)
	}
	if len(refs) < 1000 {
		t.Errorf("found %d references", len(refs))
	}
}
