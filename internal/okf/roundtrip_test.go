package okf

import (
	"reflect"
	"strings"
	"testing"
)

// An unrelated write (Set of another key) regenerates every key line, so what
// the parser misread was baked into the file (D-new-frontmatter-round-trip).
// Each case parses raw, checks the value read, writes an unrelated key and
// checks the output (want) and that it reads back to the same values.
func TestFrontmatterRoundTripOnUnrelatedWrite(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		key   string
		value interface{}
		want  string // exact Serialize output after Set("zz", "1")
	}{
		{
			name:  "block list with a comment between items stays whole",
			raw:   "tags:\n  - a\n  # note\n  - b",
			key:   "tags",
			value: []string{"a", "b"},
			want:  "tags:\n  - a\n  # note\n  - b\nzz: \"1\"",
		},
		{
			name:  "block list of maps stays whole",
			raw:   "links:\n  - url: x\n    title: y",
			key:   "links",
			value: Block("  - url: x\n    title: y"),
			want:  "links:\n  - url: x\n    title: y\nzz: \"1\"",
		},
		{
			name:  "plain block list is still a list",
			raw:   "tags:\n  - a\n  - b",
			key:   "tags",
			value: []string{"a", "b"},
			want:  "tags: [a, b]\nzz: \"1\"",
		},
		{
			name:  "unindented block list is still a list",
			raw:   "tags:\n- a\n- b\nnext: x",
			key:   "tags",
			value: []string{"a", "b"},
			want:  "tags: [a, b]\nnext: x\nzz: \"1\"",
		},
		{
			name:  "text after a flow list is a scalar",
			raw:   "title: [WIP] Fix sync",
			key:   "title",
			value: "[WIP] Fix sync",
			want:  "title: \"[WIP] Fix sync\"\nzz: \"1\"",
		},
		{
			name:  "comment after a flow list stays a comment",
			raw:   "tags: [a, b] # why",
			key:   "tags",
			value: []string{"a", "b"},
			want:  "tags: [a, b] # why\nzz: \"1\"",
		},
		{
			name:  "double-quoted scalar spanning lines is joined",
			raw:   "description: \"first\n  second\n\n  third\"\nnext: x",
			key:   "description",
			value: "first second\nthird",
			want:  "description: \"first second\\nthird\"\nnext: x\nzz: \"1\"",
		},
		{
			name:  "multi-line quoted scalar keeps its trailing comment",
			raw:   "description: \"a\n  b\" # why",
			key:   "description",
			value: "a b",
			want:  "description: \"a b\" # why\nzz: \"1\"",
		},
		{
			name:  "single-quoted scalar spanning lines is joined",
			raw:   "description: 'it''s\n  ok'",
			key:   "description",
			value: "it's ok",
			want:  "description: \"it's ok\"\nzz: \"1\"",
		},
		{
			name:  "quoted version stays a string",
			raw:   "version: \"1.0\"",
			key:   "version",
			value: "1.0",
			want:  "version: \"1.0\"\nzz: \"1\"",
		},
		{
			name:  "quoted boolean word stays quoted",
			raw:   "flag: 'true'",
			key:   "flag",
			value: "true",
			want:  "flag: \"true\"\nzz: \"1\"",
		},
		{
			name:  "quoted zip keeps its leading zeros quoted",
			raw:   "zip: \"00123\"",
			key:   "zip",
			value: "00123",
			want:  "zip: \"00123\"\nzz: \"1\"",
		},
		{
			name:  "unquoted scalar stays unquoted",
			raw:   "version: 1.0",
			key:   "version",
			value: "1.0",
			want:  "version: 1.0\nzz: \"1\"",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fm := mustParse(t, c.raw)
			if got, _ := fm.Get(c.key); !reflect.DeepEqual(got, c.value) {
				t.Fatalf("read %#v, want %#v", got, c.value)
			}
			fm.Set("zz", "1")
			out := fm.Serialize()
			if out != c.want {
				t.Fatalf("Serialize =\n%q\nwant\n%q", out, c.want)
			}
			back := mustParse(t, out)
			if got, _ := back.Get(c.key); !reflect.DeepEqual(got, c.value) {
				t.Fatalf("reread %#v, want %#v", got, c.value)
			}
		})
	}
}

// A quote is remembered only while the value is unchanged. When the value
// changes, the new value is written according to the serializer's rules: a
// string that looks like a number is quoted.
func TestFrontmatterQuotedFlagEndsWithTheValue(t *testing.T) {
	fm := mustParse(t, "version: \"1.0\"")
	fm.Set("version", "2.0")
	if got := fm.Serialize(); got != "version: \"2.0\"" {
		t.Fatalf("Serialize = %q", got)
	}
}

// An unterminated quote keeps the one-line reading: it never swallows the
// keys after it.
func TestFrontmatterUnterminatedQuoteDoesNotSwallowKeys(t *testing.T) {
	fm := mustParse(t, "a: \"open\nb: x")
	if got, want := fm.Keys(), []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}

func TestSplitFrontmatterEmptyBlock(t *testing.T) {
	for _, c := range []struct{ in, body string }{
		{"---\n---\nbody", "body"},
		{"---\n---\n", ""},
		{"---\n---", ""},
	} {
		fm, body, ok := SplitFrontmatter(c.in)
		if !ok || fm != "" || body != c.body {
			t.Errorf("SplitFrontmatter(%q) = %q, %q, %v; want empty frontmatter, body %q", c.in, fm, body, ok, c.body)
		}
	}
	if _, body, ok := SplitFrontmatter("---\na: b\n---\n---\nx"); !ok || body != "---\nx" {
		t.Errorf("a rule in the body: body %q ok %v", body, ok)
	}
	// And the empty block parses to no keys.
	if fm := mustParse(t, ""); len(fm.Keys()) != 0 || strings.Contains(fm.Serialize(), "-") {
		t.Errorf("empty frontmatter: %v", fm.Keys())
	}
}

func TestFrontmatterUnclosedQuoteKeepsNextKeys(t *testing.T) {
	fm := mustParse(t, "title: '90s Playlist\ndescription: don't stop\ntype: note")
	if got, want := fm.Keys(), []string{"title", "description", "type"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if v, _ := fm.Get("description"); v != "don't stop" {
		t.Fatalf("description = %#v", v)
	}
}

func TestFrontmatterCommentedListChangedValueIsNormal(t *testing.T) {
	fm := mustParse(t, "tags:\n  - a\n\n  # note\n  - b\nn: x")
	if out := fm.Serialize(); out != "tags:\n  - a\n\n  # note\n  - b\nn: x" {
		t.Fatalf("unchanged write is not byte-exact: %q", out)
	}
	fm.Set("tags", []string{"a", "b", "c"})
	if out := fm.Serialize(); out != "tags: [a, b, c]\nn: x" {
		t.Fatalf("changed list = %q", out)
	}
}

func TestFrontmatterSingleMapItemIsABlock(t *testing.T) {
	for _, raw := range []string{"l:\n  - url: x\n  # c\n  - b", "l:\n  - a\n  - b: y\n    z: 1"} {
		if v, _ := mustParse(t, raw).Get("l"); reflect.TypeOf(v) != reflect.TypeOf(Block("")) {
			t.Errorf("%q read as %T", raw, v)
		}
	}
}

// Only a value that is one whole quoted scalar is remembered as quoted.
func TestFrontmatterQuotedFlagNegative(t *testing.T) {
	for _, raw := range []string{`a: "a" b`, `a: "x", "y"`, `a: 'p' 'q'`} {
		fm := mustParse(t, raw)
		if fm.entries[0].quoted {
			t.Errorf("%q marked quoted", raw)
		}
	}
	if !mustParse(t, `a: 'it''s'`).entries[0].quoted {
		t.Error("a whole single-quoted scalar is not marked quoted")
	}
}

func TestFrontmatterCommentedListShapes(t *testing.T) {
	cases := []struct {
		name, raw string
		want      []string
	}{
		{"opens with comment", "types:\n  # strict\n  - note\n  - decision\nn: x", []string{"note", "decision"}},
		{"column-0 comment between", "types:\n- a\n# c\n- b\nn: x", []string{"a", "b"}},
		{"column-0 comment first", "types:\n# c\n- a\n- b\nn: x", []string{"a", "b"}},
		{"column-0 blank between", "types:\n- a\n\n- b\nn: x", []string{"a", "b"}},
		{"trailing comment is not the list's", "types:\n- a\n# c\n- b\n# end\nn: x", []string{"a", "b"}},
	}
	for _, c := range cases {
		fm := mustParse(t, c.raw)
		v, _ := fm.Get("types")
		if got, ok := v.([]string); !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v, want %v", c.name, v, c.want)
		}
		if out := fm.Serialize(); out != c.raw {
			t.Errorf("%s: not byte-exact: %q", c.name, out)
		}
		if n, ok := fm.Get("n"); !ok || n != "x" {
			t.Errorf("%s: next key lost: %#v", c.name, n)
		}
	}
}

func TestFrontmatterListEditedInPlaceIsNotLost(t *testing.T) {
	fm := mustParse(t, "tags:\n  # c\n  - a\n  - b")
	v, _ := fm.Get("tags")
	v.([]string)[0] = "z"
	if out := fm.Serialize(); out != "tags: [z, b]" {
		t.Fatalf("in-place edit lost: %q", out)
	}
}
