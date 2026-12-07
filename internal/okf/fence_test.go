package okf

import (
	"reflect"
	"strings"
	"testing"
)

// Inside a four-backtick block a three-backtick line is content, so the "#"
// line after it is a comment of the code and no heading: ListHeadings,
// ExtractSection and SectionHashes agree with FenceKinds, which link masking
// and the lint checks use.
func TestFourBacktickFenceHidesHeadings(t *testing.T) {
	body := "# T\n\n## Real\n\n````md\n```\n# not a heading\n```\n## nor this\n````\n\n## After\ntext\n"

	var titles []string
	for _, h := range ListHeadings(body) {
		titles = append(titles, h.Title)
	}
	if want := []string{"T", "Real", "After"}; !reflect.DeepEqual(titles, want) {
		t.Fatalf("ListHeadings = %v, want %v", titles, want)
	}
	sec, ok := ExtractSection(body, "## Real")
	if !ok || !strings.Contains(sec, "# not a heading") || !strings.Contains(sec, "## nor this") {
		t.Fatalf("section Real = %q, %v: the code block belongs to it", sec, ok)
	}
	if _, ok := ExtractSection(body, "## nor this"); ok {
		t.Fatal("a line inside the fence is a section")
	}
	if _, has := SectionHashes(body)["## nor this"]; has {
		t.Fatal("SectionHashes lists a heading inside a fence")
	}
}

func TestFenceKindsRule(t *testing.T) {
	lines := strings.Split("a\n````\n```\nb\n~~~~\n````\n~~~\nc\n~~~~\nd", "\n")
	got := FenceKindsOf(lines)
	want := []LineKind{
		LineText, LineFenceOpen, LineFenceBody, LineFenceBody, LineFenceBody, LineFenceClose,
		LineFenceOpen, LineFenceBody, LineFenceClose, LineText,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FenceKindsOf = %v, want %v", got, want)
	}
}
