package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// BenchmarkSearchLargeKB puts a number on one warm `search` (SQLite backend,
// the related block on) over a generated KB of 5000 linked, multi-section
// concepts: `go test ./internal/mcpserver -run '^$' -bench SearchLargeKB
// -benchtime=20x`. "idle" is a search with nothing changed on disk since the
// previous one, the common case a running server pays on every call.
func BenchmarkSearchLargeKB(b *testing.B) {
	const n = 5000
	k := setupTestKB(b)
	k.AuthName = "docs"
	if err := k.CreateMap("ops", "ops", "map", nil); err != nil {
		b.Fatal(err)
	}
	filler := strings.Repeat("Lorem ipsum dolor sit amet consectetur adipiscing elit. ", 12)
	for i := 0; i < n; i++ {
		var body strings.Builder
		fmt.Fprintf(&body, "---\ntype: Note\ntitle: Page %d\n---\n# Page %d\n\nAbout zeppelins and rotation. [a](c%04d.md) [b](c%04d.md) [c](c%04d.md)\n", i, i, (i+1)%n, (i*7+3)%n, (i*31+11)%n)
		for s := 0; s < 6; s++ {
			fmt.Fprintf(&body, "\n## Section %d\n\n%s", s, filler)
			if i%250 == 0 && s == 3 {
				body.WriteString(" marker-term")
			}
		}
		p := filepath.Join(k.DataRoot(), "ops", fmt.Sprintf("c%04d.md", i))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body.String()), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	ix, err := sqlindex.Open(filepath.Join(b.TempDir(), "index.db"))
	if err != nil {
		b.Skipf("sqlindex.Open: %v", err)
	}
	defer ix.Close()
	s := New("bench")
	RegisterKBTools(s, k, Deps{SQLIndex: ix})
	// Selective query: twenty pages carry the marker.
	const args = `{"query":"marker-term","limit":10}`
	search := func() {
		if res := s.callTool(adminCtx, "search", json.RawMessage(args)); res.IsError {
			b.Fatal(res.Content[0].Text)
		}
	}
	search() // cold: builds the index, the graph and the persisted rows
	search()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		search()
	}
}
