package okf

import (
	"strings"
	"testing"
)

// F3: a block list keeps the per-item form of a flow list: the items the page
// wrote as bare numbers or booleans stay bare when a write changes the list,
// and an unrelated write leaves the list as it was. Only the flow-list branch
// of the parser recorded per-item marks, so a plain block list went out quoted
// ("2024") on any write that touched the page.
func TestFrontmatterBlockListKeepsBareItems(t *testing.T) {
	t.Run("plain block list, unrelated write", func(t *testing.T) {
		fm, err := ParseFrontmatter("title: t\nyears:\n  - 2024\n  - 2025\n")
		if err != nil {
			t.Fatal(err)
		}
		fm.Set("title", "t2")
		got := fm.Serialize()
		if !strings.Contains(got, "years: [2024, 2025]") {
			t.Errorf("the block list items lost their bare form:\n%s", got)
		}
	})
	t.Run("commented block list, changed value", func(t *testing.T) {
		fm, err := ParseFrontmatter("years:\n  # the years\n  - 2024\n  - 2025\n")
		if err != nil {
			t.Fatal(err)
		}
		// Unchanged, the run is kept verbatim; the marks matter once the value
		// changes and the list goes through the flow-list writer.
		fm.Set("years", []string{"2024", "2025", "draft"})
		got := fm.Serialize()
		if !strings.Contains(got, "years: [2024, 2025, draft]") {
			t.Errorf("the changed block list lost the bare form of its items:\n%s", got)
		}
	})
	t.Run("booleans in a block list", func(t *testing.T) {
		fm, err := ParseFrontmatter("title: t\nflags:\n  - true\n  - draft\n")
		if err != nil {
			t.Fatal(err)
		}
		fm.Set("title", "t2")
		got := fm.Serialize()
		if !strings.Contains(got, "flags: [true, draft]") {
			t.Errorf("the boolean item lost its bare form:\n%s", got)
		}
	})
}

// F6: a value the page wrote in quotes stays quoted while its value is
// unchanged — on the patch path, where Set replaces a parsed page's value, and
// on the concept_write path, where a fresh frontmatter takes the writing form
// from the old page. A date reads back bare without the quotes, which is the
// loss the docs forbid.
func TestFrontmatterQuotedValueSurvivesAnUnchangedWrite(t *testing.T) {
	t.Run("Set with the same value", func(t *testing.T) {
		fm, err := ParseFrontmatter("when: \"2024-01-15\"\ntitle: t")
		if err != nil {
			t.Fatal(err)
		}
		fm.Set("when", "2024-01-15")
		got := fm.Serialize()
		if !strings.Contains(got, "when: \"2024-01-15\"") {
			t.Errorf("the quoted value lost its quotes on an unchanged write:\n%s", got)
		}
	})
	t.Run("a changed value follows the writing rules", func(t *testing.T) {
		fm, err := ParseFrontmatter("when: \"2024-01-15\"")
		if err != nil {
			t.Fatal(err)
		}
		fm.Set("when", "2025-06-01")
		got := fm.Serialize()
		if !strings.Contains(got, "when: 2025-06-01") || strings.Contains(got, "when: \"2025-06-01\"") {
			t.Errorf("a changed value kept the old quoting or was written wrong:\n%s", got)
		}
	})
	t.Run("CarryWritingFormFrom carries the quotes", func(t *testing.T) {
		old, err := ParseFrontmatter("when: \"2024-01-15\"\npriority: 3")
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := ParseFrontmatter("")
		if err != nil {
			t.Fatal(err)
		}
		fresh.Set("when", "2024-01-15")
		fresh.Set("priority", "3")
		fresh.CarryWritingFormFrom(old)
		got := fresh.Serialize()
		if !strings.Contains(got, "when: \"2024-01-15\"") {
			t.Errorf("the carry lost the quoted form of an unchanged value:\n%s", got)
		}
		if !strings.Contains(got, "priority: 3") || strings.Contains(got, "priority: \"3\"") {
			t.Errorf("the carry lost the unquoted number:\n%s", got)
		}
	})
}

// F7: the per-item list marks follow the item they were read from, not the
// place it stood: a patch that replaces or drops items marks the item the page
// wrote bare and not whatever happens to stand in that place.
func TestFrontmatterListMarksFollowTheirItem(t *testing.T) {
	t.Run("replaced list", func(t *testing.T) {
		fm, err := ParseFrontmatter("years: [2024, draft]")
		if err != nil {
			t.Fatal(err)
		}
		fm.Set("years", []string{"0123", "2024"})
		got := fm.Serialize()
		if !strings.Contains(got, "years: [\"0123\", 2024]") {
			t.Errorf("the marks followed the place, not the item:\n%s", got)
		}
	})
	t.Run("removed item", func(t *testing.T) {
		fm, err := ParseFrontmatter("nums: [1, \"2\", 3]")
		if err != nil {
			t.Fatal(err)
		}
		fm.Set("nums", []string{"2", "3"})
		got := fm.Serialize()
		if !strings.Contains(got, "nums: [\"2\", 3]") {
			t.Errorf("removing an item unquoted or re-quoted the wrong items:\n%s", got)
		}
	})
}

// A write that sends a number or a boolean decides the form: the value is
// written bare even where the page had it in quotes — on the patch path, where
// Set marks the key unquoted, and on the concept_write path, where the carry
// must not put the page's quotes back over the write's mark.
func TestFrontmatterNumberOverQuotedValueIsWrittenBare(t *testing.T) {
	t.Run("Set and MarkUnquoted", func(t *testing.T) {
		fm, err := ParseFrontmatter("count: \"3\"")
		if err != nil {
			t.Fatal(err)
		}
		fm.Set("count", "3")
		fm.MarkUnquoted("count")
		got := fm.Serialize()
		if strings.Contains(got, `count: "3"`) || !strings.Contains(got, "count: 3") {
			t.Errorf("the number kept the page's quotes:\n%s", got)
		}
	})
	t.Run("CarryWritingFormFrom keeps the write's mark", func(t *testing.T) {
		old, err := ParseFrontmatter("count: \"3\"")
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := ParseFrontmatter("")
		if err != nil {
			t.Fatal(err)
		}
		fresh.Set("count", "3")
		fresh.MarkUnquoted("count")
		fresh.CarryWritingFormFrom(old)
		got := fresh.Serialize()
		if strings.Contains(got, `count: "3"`) || !strings.Contains(got, "count: 3") {
			t.Errorf("the carry put the page's quotes back on the number:\n%s", got)
		}
	})
}

// The carry follows a list mark by value, the way Set does: an item the page
// wrote bare stays bare when the write sends it back at another place.
func TestFrontmatterCarryListMarksFollowTheirItem(t *testing.T) {
	old, err := ParseFrontmatter("years: [2024, 2025]")
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := ParseFrontmatter("")
	if err != nil {
		t.Fatal(err)
	}
	fresh.Set("years", []string{"2025"})
	fresh.CarryWritingFormFrom(old)
	got := fresh.Serialize()
	if strings.Contains(got, `years: ["2025"]`) || !strings.Contains(got, "years: [2025]") {
		t.Errorf("the carry marked the list by place, not by value:\n%s", got)
	}
}
