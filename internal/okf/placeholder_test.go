package okf

import (
	"reflect"
	"testing"
)

func TestPlaceholders(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string
	}{
		{"none", "no placeholder here", nil},
		{"sorted and unique", "{{repo:b}} then {{path:a}} and again {{repo:b}}", []string{"path:a", "repo:b"}},
		{"escaped excluded", "write {{\\repo:x}} to cite a repo", nil},
		{"metasyntax excluded", "{{repo:<name>}} {{path:...}} {{repo:…}}", nil},
		{"mixed", "{{\\path:doc}} {{path:real}} {{repo:<k>}}", []string{"path:real"}},
		{"other kinds ignored", "{{env:HOME}} {{repo:}}", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Placeholders(c.text); !reflect.DeepEqual(got, c.want) {
				t.Errorf("Placeholders(%q) = %v, want %v", c.text, got, c.want)
			}
		})
	}
}

func TestIsPlaceholderMetasyntax(t *testing.T) {
	for _, k := range []string{"...", "…", "<name>", "<nome>"} {
		if !IsPlaceholderMetasyntax(k) {
			t.Errorf("%q should be metasyntax", k)
		}
	}
	for _, k := range []string{"cartographer", "github.com/o/r", "a..b"} {
		if IsPlaceholderMetasyntax(k) {
			t.Errorf("%q should not be metasyntax", k)
		}
	}
}

func TestParseAndSplitPlaceholder(t *testing.T) {
	p, ok := ParsePlaceholder([]byte(`{{\repo:x}}`))
	if !ok || !p.Escaped || p.Kind != "repo" || p.Key != "x" || p.ID() != "repo:x" {
		t.Errorf("ParsePlaceholder = %+v, %v", p, ok)
	}
	if _, ok := ParsePlaceholder([]byte("plain")); ok {
		t.Error("ParsePlaceholder accepted a non-placeholder")
	}
	if kind, key, ok := SplitPlaceholderID("path:a:b"); !ok || kind != "path" || key != "a:b" {
		t.Errorf("SplitPlaceholderID = %q %q %v", kind, key, ok)
	}
	for _, bad := range []string{"env:x", "repo:", "nokind"} {
		if _, _, ok := SplitPlaceholderID(bad); ok {
			t.Errorf("SplitPlaceholderID(%q) accepted", bad)
		}
	}
}

// The key predicate is the grammar of PlaceholderRe's key group, so a key it
// accepts is read back whole by the parser (#2484).
func TestValidPlaceholderKey(t *testing.T) {
	for key, want := range map[string]bool{
		"claude-home": true, "shared_drive": true, "Mixed Case": true,
		"example.com/team/tool": true, "": false, "a{b": false, "a}b": false, "{{x}}": false,
		"a\nb": false, "a\tb": false, "a`b": false, "a|b": false, "a\u00a0b": false, "a\u2028b": false, "a\rb": false, "a\u0085b": false, "a\u2029b": false, "a\x00b": false, "Claude_Home": true,
	} {
		if got := ValidPlaceholderKey(key); got != want {
			t.Errorf("ValidPlaceholderKey(%q) = %v, want %v", key, got, want)
		}
		if !want {
			continue
		}
		p, ok := ParsePlaceholder([]byte("{{path:" + key + "}}"))
		if !ok || p.Key != key {
			t.Errorf("parser read %q as %+v, %v", key, p, ok)
		}
	}
}
