package lint

import (
	"fmt"
	"testing"
)

// AC-write-cost-graph-cache-1: the write-time lint of an unlinked page reads as
// many files in a KB of 50 pages as in one of 5. Counters, never timings.
func TestScopedCheck_UnlinkedPageReadsNoOtherPage(t *testing.T) {
	t.Parallel()
	reads := func(pages int) int {
		k := tempKB(t)
		writeFile(t, k.DataRoot(), "ops/_map.md", "---\ntype: Map\n---\n")
		writeFile(t, k.DataRoot(), "notes/deep/x.md", noteHead+"---\nBody.\n")
		// A second live concept: a lone one is exempt from orphan (D1099).
		writeFile(t, k.DataRoot(), "notes/deep/z.md", noteHead+"---\nBody.\n")
		for i := 2; i < pages; i++ {
			writeFile(t, k.DataRoot(), fmt.Sprintf("ops/p%02d.md", i), noteHead+"---\nBody.\n")
		}
		before := k.RawReads() - k.GraphFileReads()
		if got := ScopedCheck(k, ids("notes/deep/x")); !hasCheck(got, "notes/deep/x.md", "orphan") {
			t.Fatalf("%d pages: want orphan: %v", pages, got)
		}
		return k.RawReads() - k.GraphFileReads() - before
	}
	if small, large := reads(5), reads(50); small != large {
		t.Errorf("%d files read in a KB of 5 pages, %d in one of 50", small, large)
	}
}
