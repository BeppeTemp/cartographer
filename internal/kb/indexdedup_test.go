package kb

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// reconcileIndex has the remote and k edit data/m/index.md from the same base
// and returns the index after k's pull reconciled the two.
func reconcileIndex(t *testing.T, base, remote, local string) string {
	t.Helper()
	k, bare := remoteWithDefault(t)
	other := filepath.Join(t.TempDir(), "other")
	gitIn(t, filepath.Dir(other), "clone", "-q", bare, other)
	commit := func(dir, content string) {
		abs := filepath.Join(dir, "data", "m", "index.md")
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, dir, "add", "-A")
		gitIn(t, dir, "-c", "user.name=user", "-c", "user.email=user@example.com", "commit", "-q", "-m", "edit")
	}
	pull := func() {
		if err := gitx.Fetch(k.Root, "origin"); err != nil {
			t.Fatal(err)
		}
		if err := k.pullRebase("origin", "main"); err != nil {
			t.Fatalf("pullRebase: %v", err)
		}
	}
	commit(other, base)
	gitIn(t, other, "push", "-q", "origin", "main")
	pull()
	commit(other, remote)
	gitIn(t, other, "push", "-q", "origin", "main")
	commit(k.Root, local)
	pull()
	return readRel(t, k.Root, "data/m/index.md")
}

// A page both sides list, or whose line both edit, keeps one line, the same
// one whichever side reconciles (#2939).
func TestPullRebase_CuratedIndexOneLinePerPage(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	const head = "# M\n\n"
	for name, c := range map[string]struct{ base, a, b, want string }{
		"both add": {
			head, head + "- [A](a.md) — short\n", head + "- [A](a.md) — the longer words\n",
			head + "- [A](a.md) — the longer words\n",
		},
		"both edit": {
			head + "- [A](a.md)\n", head + "- [A](a.md) — one\n", head + "- [A](a.md) — three\n",
			head + "- [A](a.md) — three\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, sides := range [][2]string{{c.a, c.b}, {c.b, c.a}} {
				if got := reconcileIndex(t, c.base, sides[0], sides[1]); got != c.want {
					t.Errorf("index = %q, want %q", got, c.want)
				}
			}
		})
	}
}

// Only the entries the union doubled leave: everything else is as it wrote it.
func TestOneLinePerPage(t *testing.T) {
	t.Parallel()
	k := &KB{Root: t.TempDir()}
	lines := func(l ...string) string { return strings.Join(l, "\n") + "\n" }
	for name, c := range map[string]struct {
		base, ours, theirs, union, want string
		left                            []string
	}{
		"two headings by the merge, the other link forms": {
			ours:   lines("## One", "* [[m/a|A]]"),
			theirs: lines("## Two", "- [A](a.md) — words"),
			union:  lines("## One", "* [[m/a|A]]", "## Two", "- [A](a.md) — words"),
			want:   lines("## One", "## Two", "- [A](a.md) — words"),
			left:   []string{"* [[m/a|A]]"},
		},
		"listed twice by one side": {
			ours:   lines("## One", "- [A](a.md) — new", "## Two", "- [A](a.md)"),
			theirs: lines("- [A](a.md)"),
			union:  lines("## One", "- [A](a.md) — new", "- [A](a.md)", "## Two", "- [A](a.md)"),
		},
		"commented out": {
			union: lines("- [A](a.md) x", "<!-- - [A](a.md)", "- [A](a.md) longer", "-->",
				"<!--", "- [B](b.md)", "- [B](b.md) y"),
		},
		"wrapped after a blank line": {
			union: lines("- [A](a.md) x", "- [A](a.md) y", "", "  more"),
		},
		"wrapped unindented": {
			union: lines("- [A](a.md) x", "- [A](a.md) y", "more"),
		},
		"trailing blanks, one side": {
			union: "- [A](a.md)\r\n- [A](a.md)\n", want: "- [A](a.md)\n",
		},
		"trailing blanks, the other": {
			union: "- [A](a.md)\n- [A](a.md)\r\n", want: "- [A](a.md)\n",
		},
		"not entries": {
			union: lines("---", "see:", "- [[m/a]]", "- [[m/a]]", "---",
				"# [A](a.md)", "# [A](a.md)", "Read [A](a.md).", "Read [A](a.md).",
				"- see [A](a.md)", "- see [A](a.md)",
				"- [A](a.md) and [B](b.md)", "- [A](a.md) and [B](b.md) too",
				"- [[kb:other/m/a]]", "- [[kb:other/m/a]] again",
				"- [A](a.md#one)", "- [A](a.md#two)",
				"```", "- [C](c.md)", "- [C](c.md)", "```",
				"- [D](d.md) x", "- [D](d.md) y", "  wrapped"),
		},
		"CRLF": {
			ours:   "- [A](a.md) one\r\n",
			theirs: "- [A](a.md) three\r\n",
			union:  "# M\r\n- [A](a.md) one\r\n- [A](a.md) three\r\n",
			want:   "# M\r\n- [A](a.md) three\r\n",
			left:   []string{"- [A](a.md) one"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := c.want
			if want == "" {
				want = c.union
			}
			got, left := k.oneLinePerPage(c.union, c.base, c.ours, c.theirs, "m/index.md")
			if got != want || !slices.Equal(left, c.left) {
				t.Errorf("got %q, left %q; want %q, left %q", got, left, want, c.left)
			}
		})
	}
}

// A page the base lists in two places keeps both listings, whatever the union
// did to the lines around them; only the pages listed once lose a line.
func TestOneLinePerPageKeepsEveryListing(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k := &KB{Root: t.TempDir()}
	for name, base := range map[string]string{
		"list groups": "- Ops\n  - [A](a.md)\n  - [B](b.md)\n- Dev\n  - [C](c.md)\n  - [A](a.md)\n",
		"bold groups": "**Ops**\n\n- [A](a.md)\n- [B](b.md)\n\n**Dev**\n\n- [C](c.md)\n- [A](a.md)\n",
		"same subheading": "## X\n\n### Links\n\n- [A](a.md)\n- [B](b.md)\n\n" +
			"## Y\n\n### Links\n\n- [C](c.md)\n- [A](a.md)\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ours := strings.Replace(base, "[A](a.md)", "[A](a.md) ours", 1)
			theirs := strings.Replace(base, "[B](b.md)", "[B](b.md) theirs", 1)
			union, err := gitx.MergeFileUnion(base, ours, theirs)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := k.oneLinePerPage(union, base, ours, theirs, "m/index.md")
			if a := strings.Count(got, "[A](a.md)"); a != strings.Count(union, "[A](a.md)") {
				t.Errorf("a listing of A was lost:\n%s", got)
			}
			if b := strings.Count(got, "[B](b.md)"); b != 1 {
				t.Errorf("B is listed %d times:\n%s", b, got)
			}
		})
	}
}
