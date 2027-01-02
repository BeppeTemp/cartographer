package mcpserver

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// A frontmatter number keeps the text it was sent with: no float64 rounding
// (9007199254740993), no trailing-zero loss (1.10), no expansion (1e21).
const numbersFM = `{"ticket": 9007199254740993, "version": 1.10, "big": 1e21}`

func wantNumbers(t *testing.T, raw string) {
	t.Helper()
	for _, want := range []string{"ticket: 9007199254740993\n", "version: 1.10\n", "big: 1e21\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("missing %q in\n%s", want, raw)
		}
	}
}

func TestFrontmatterNumbersKeepTheirText(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	fm := strings.TrimSuffix(numbersFM, "}") + `, "type": "Note", "title": "T"}`
	text, isErr := callJSON(t, s, adminCtx, "concept_write", `{"id":"notes/num","frontmatter":`+fm+`,"body":"# T\n"}`)
	if isErr {
		t.Fatal(text)
	}
	raw, err := k.ReadRaw("notes/num.md")
	if err != nil {
		t.Fatal(err)
	}
	wantNumbers(t, raw)

	text, isErr = callJSON(t, s, adminCtx, "concept_patch", `{"id":"notes/num","if_match":"`+okf.ContentHash(raw)+`","frontmatter":{"ticket": 9007199254740995, "n": 3}}`)
	if isErr {
		t.Fatal(text)
	}
	raw, _ = k.ReadRaw("notes/num.md")
	if !strings.Contains(raw, "ticket: 9007199254740995\n") || !strings.Contains(raw, "n: 3\n") {
		t.Errorf("patch:\n%s", raw)
	}

	text, isErr = callJSON(t, s, adminCtx, "concept_batch", `{"operations":[{"op":"write","id":"notes/numb","frontmatter":`+fm+`,"body":"# T\n\n[n](num.md)\n"}]}`)
	if isErr {
		t.Fatal(text)
	}
	raw, err = k.ReadRaw("notes/numb.md")
	if err != nil {
		t.Fatal(err)
	}
	wantNumbers(t, raw)
}

// AC-no-lost-data-18: a value sent as JSON text is written quoted, a value
// sent as a JSON number is written unquoted, through concept_write,
// concept_patch and concept_batch; a key the page wrote as an unquoted number
// keeps that form when a string patches it, and a key the page never wrote
// takes the form the patch sends it in.
func TestFrontmatterJSONStringAndNumberForms(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	fm := `{"type":"Note","title":"T","s":"123","n":123,"p":3}`
	text, isErr := callJSON(t, s, adminCtx, "concept_write", `{"id":"notes/ac18w","frontmatter":`+fm+`,"body":"# T\n"}`)
	if isErr {
		t.Fatal(text)
	}
	raw, err := k.ReadRaw("notes/ac18w.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"s: \"123\"\n", "n: 123\n", "p: 3\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("concept_write missing %q in\n%s", want, raw)
		}
	}

	// A key the page wrote as the unquoted number 3, patched with the string
	// "4", is written 4: the page wrote the key unquoted, and Set keeps that.
	text, isErr = callJSON(t, s, adminCtx, "concept_patch", `{"id":"notes/ac18w","if_match":"`+okf.ContentHash(raw)+`","frontmatter":{"p":"4"}}`)
	if isErr {
		t.Fatal(text)
	}
	raw, err = k.ReadRaw("notes/ac18w.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "p: 4\n") || strings.Contains(raw, `p: "4"`) {
		t.Errorf("the patch lost the key's unquoted form:\n%s", raw)
	}
	for _, want := range []string{"s: \"123\"\n", "n: 123\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("the patch changed another key, missing %q in\n%s", want, raw)
		}
	}

	// Keys the page never wrote take the form the patch sends them in: the
	// string "123" quoted, the number 123 bare.
	text, isErr = callJSON(t, s, adminCtx, "concept_patch", `{"id":"notes/ac18w","if_match":"`+okf.ContentHash(raw)+`","frontmatter":{"q":"123","r":123}}`)
	if isErr {
		t.Fatal(text)
	}
	raw, err = k.ReadRaw("notes/ac18w.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"q: \"123\"\n", "r: 123\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("the patch lost a new key's form, missing %q in\n%s", want, raw)
		}
	}

	// The batch write takes both forms the same way; its page links the first,
	// as the write gate asks of a page after an archive's first.
	text, isErr = callJSON(t, s, adminCtx, "concept_batch", `{"operations":[{"op":"write","id":"notes/ac18b","frontmatter":`+fm+`,"body":"# T\n\n[w](ac18w.md)\n"}]}`)
	if isErr {
		t.Fatal(text)
	}
	raw, err = k.ReadRaw("notes/ac18b.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"s: \"123\"\n", "n: 123\n", "p: 3\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("concept_batch missing %q in\n%s", want, raw)
		}
	}
}

func TestUnmarshalKeepNumbersRejectsTrailingData(t *testing.T) {
	t.Parallel()
	var v map[string]interface{}
	for _, bad := range []string{`{"a":1}}`, `{"a":1} x`, `{"a":1}{"b":2}`} {
		if err := unmarshalKeepNumbers([]byte(bad), &v); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := unmarshalKeepNumbers([]byte(" {\"a\":1}\n"), &v); err != nil {
		t.Errorf("trailing whitespace refused: %v", err)
	}
}
