package mcpserver

import (
	"fmt"
	"testing"
)

// AC-write-cost-graph-cache-2: a batch of 10 new pages reads as many files in a
// KB of 50 pages as in one of 5. Counters, never timings.
func TestWriteCost_BatchReadsDoNotGrowWithTheKB(t *testing.T) {
	t.Parallel()
	reads := func(pages int) int {
		files := map[string]string{}
		for i := 0; i < pages; i++ {
			files[fmt.Sprintf("hidden/p%02d.md", i)] = "Walrus text.\n"
		}
		s, k := graphToolKBWithKB(t, files)
		// The first nine are unlinked when written; the last links them all, so
		// the write gate, which refuses a new orphan, accepts the batch.
		var ops []string
		links := "# Hub\n"
		for i := 0; i < 9; i++ {
			ops = append(ops, gateWrite(fmt.Sprintf("ops/new%02d", i), "New", "# New\n", true, ""))
			links += fmt.Sprintf("\n[new](new%02d.md)\n", i)
		}
		ops = append(ops, gateWrite("ops/hub", "Hub", links, true, ""))
		before := k.RawReads() - k.GraphFileReads()
		callOK(t, s, "concept_batch", gateBatch(ops...))
		return k.RawReads() - k.GraphFileReads() - before
	}
	if small, large := reads(5), reads(50); small != large {
		t.Errorf("concept_batch read %d files in a KB of 5 pages, %d in one of 50", small, large)
	}
}
