package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// #2189: a concept at the admitted size limit must not make a search run for
// minutes, on either backend: one megabyte of one repeated character, and
// ordinary words with the match everywhere.
func TestSearchLargeConceptAnswersInBoundedTime(t *testing.T) {
	t.Parallel()
	freshnessBackends(t, func(t *testing.T, k *kb.KB, s *Server) {
		dir := filepath.Join(k.DataRoot(), "manutenzione")
		words := strings.Repeat("lorem ipsum dolor needle sit amet ", 30000)[:900000]
		for name, body := range map[string]string{"big-x": strings.Repeat("x", 1<<20), "big-words": words} {
			doc := "---\ntype: Note\n---\n" + body + "\n"
			if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(doc), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// The bound scales with the runner: a search of a small concept, timed
		// here, is the baseline (a hosted Windows runner measured 12.6s for a
		// whole run that takes 0.3s on a quiet one, #2657). The failure this
		// pins took minutes, so the floor stays far above a stalled runner.
		start := time.Now()
		searchText(t, s, "manutenzione")
		bound := max(30*time.Second, 200*time.Since(start))
		for _, q := range []string{"xxxx", "needle"} {
			done := make(chan string, 1)
			go func() { done <- searchText(t, s, q) }()
			select {
			case out := <-done:
				// The in-memory index matches whole words: only "needle" is found there.
				if q == "needle" && !strings.Contains(out, "big-words") {
					t.Fatalf("%q: %s", q, out)
				}
			case <-time.After(bound):
				t.Fatalf("search %q: no answer in %v", q, bound)
			}
		}
	})
}

// A request whose context is already cancelled does no search work.
func TestSearchHonoursCancelledContext(t *testing.T) {
	t.Parallel()
	freshnessBackends(t, func(t *testing.T, k *kb.KB, s *Server) {
		ctx, cancel := context.WithCancel(authLocalContext())
		cancel()
		args, _ := json.Marshal(map[string]string{"query": "needle"})
		start := time.Now()
		tr := s.callTool(ctx, "search", args)
		if time.Since(start) > 5*time.Second {
			t.Fatalf("cancelled search took %v", time.Since(start))
		}
		if !tr.IsError {
			t.Fatalf("a cancelled search answered: %+v", tr.Content)
		}
	})
}
