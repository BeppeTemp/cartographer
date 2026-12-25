package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// The status an edit body ends with, by the one it carries and the ones of the
// two committed versions ("" is no status).
// AC-conflict-resolution-finishes-6
func TestWithoutMarker(t *testing.T) {
	t.Parallel()
	page := func(status string) string {
		if status != "" {
			status = "status: " + status + "\n"
		}
		return "---\ntype: Note\ntitle: P\n" + status + "---\ntext\n"
	}
	for name, tc := range map[string]struct {
		local, remote, body, want string
	}{
		"the local status":                 {"active", "draft", "degraded", "active"},
		"the remote's when local has none": {"", "draft", "degraded", "draft"},
		"none when neither has one":        {"", "", "degraded", ""},
		"degraded in the local version":    {"degraded", "active", "degraded", "degraded"},
		"degraded in the remote version":   {"active", "degraded", "degraded", "degraded"},
		"another status from the agent":    {"active", "active", "archived", "archived"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newTestKB(t)
			commit := func(content string) string {
				t.Helper()
				writeRaw(t, k, "p.md", content)
				if _, err := k.CommitOpAs("page", "", ""); err != nil {
					t.Fatal(err)
				}
				sha, err := gitx.HeadSHA(k.Root)
				if err != nil {
					t.Fatal(err)
				}
				return sha
			}
			c := Conflict{ConceptID: "p", Path: "data/p.md", ResolutionBody: page(tc.body)}
			c.LocalSHA = commit(page(tc.local))
			c.RemoteSHA = commit(page(tc.remote))
			if got := k.withoutMarker(c); strings.TrimSpace(got) != strings.TrimSpace(page(tc.want)) {
				t.Fatalf("withoutMarker = %q, want %q", got, page(tc.want))
			}
		})
	}
}

// A side that holds a renamed page under its old name still gives its status.
// AC-conflict-resolution-finishes-6
func TestWithoutMarker_ARenamedPageIsReadUnderItsOldName(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("a line both names of the page keep\n", 10)
	old := "---\ntype: Note\ntitle: P\nstatus: degraded\n---\n" + text
	renamed := "---\ntype: Note\ntitle: P\n---\n" + text
	for _, side := range []string{"local", "remote"} {
		t.Run(side+" renamed", func(t *testing.T) {
			t.Parallel()
			k := newTestKB(t)
			commit := func() string {
				t.Helper()
				if _, err := k.CommitOpAs("page", "", ""); err != nil {
					t.Fatal(err)
				}
				sha, err := gitx.HeadSHA(k.Root)
				if err != nil {
					t.Fatal(err)
				}
				return sha
			}
			writeRaw(t, k, "old.md", old)
			before := commit()
			if err := os.Remove(filepath.Join(k.Root, "data", "old.md")); err != nil {
				t.Fatal(err)
			}
			writeRaw(t, k, "p.md", renamed)
			after := commit()
			c := Conflict{ConceptID: "p", Path: "data/p.md", ResolutionBody: old, LocalSHA: after, RemoteSHA: before}
			if side == "remote" {
				c.LocalSHA, c.RemoteSHA = before, after
			}
			if got := k.withoutMarker(c); got != old {
				t.Fatalf("withoutMarker = %q, want the author's degraded kept", got)
			}
		})
	}
}
