package sqlindex

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// BenchmarkBestSection is the cost of one BestSection call over a KB of 5000
// concepts of seven sections each: `go test ./internal/sqlindex -run '^$'
// -bench BestSection`. A search pays it once per hit shown. "rare" matches
// twenty concepts, "common" a term every section carries.
func BenchmarkBestSection(b *testing.B) {
	ix, err := Open(filepath.Join(b.TempDir(), "index.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer ix.Close()
	filler := strings.Repeat("Lorem ipsum dolor sit amet consectetur adipiscing elit. ", 12)
	w := ix.Batch()
	for i := 0; i < 5000; i++ {
		var body strings.Builder
		fmt.Fprintf(&body, "# Page %d\n\nAbout zeppelins and rotation.\n", i)
		for s := 0; s < 6; s++ {
			fmt.Fprintf(&body, "\n## Section %d\n\n%s", s, filler)
			if i%250 == 0 && s == 3 {
				body.WriteString(" marker-term")
			}
		}
		if err := w.Upsert(fmt.Sprintf("ops/c%04d", i), "h", body.String(), ""); err != nil {
			b.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		b.Fatal(err)
	}
	for _, q := range []struct{ name, query string }{{"rare", "marker-term"}, {"common", "lorem"}} {
		b.Run(q.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, _, ok, err := ix.BestSection(fmt.Sprintf("ops/c%04d", (i%20)*250), q.query); err != nil || !ok {
					b.Fatal(ok, err)
				}
			}
		})
	}
}
