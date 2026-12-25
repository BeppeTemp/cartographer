package kb

import (
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

func TestExtractLinks(t *testing.T) {
	t.Parallel()
	body := `# Overview

See [runbook](runbook.md) for details.
Also check [cert rotation](../certs/rotation.md) and [external](https://example.com).
Reference to [section only](#section) and [anchor link](other.md#heading).
`
	links := ExtractLinks(body, "arch/overview.md")

	want := map[string]bool{
		"arch/runbook":   true,
		"certs/rotation": true,
		"arch/other":     true,
	}

	got := map[string]bool{}
	for _, l := range links {
		got[string(l)] = true
	}

	for w := range want {
		if !got[w] {
			t.Errorf("missing expected link %q, got %v", w, got)
		}
	}
	for g := range got {
		if !want[g] {
			t.Errorf("unexpected link %q", g)
		}
	}
}

func TestExtractLinks_NoExtension(t *testing.T) {
	t.Parallel()
	body := `Link to [concept](sibling) without .md extension.`
	links := ExtractLinks(body, "arch/source.md")

	if len(links) != 1 {
		t.Fatalf("expected 1 link, got %d: %v", len(links), links)
	}
	if string(links[0]) != "arch/sibling" {
		t.Errorf("got %q, want arch/sibling", links[0])
	}
}

func TestExtractLinks_AssetTargetsAreNotConcepts(t *testing.T) {
	t.Parallel()
	body := `[csv](report.csv) [png](evidence/screen.png) [concept](sibling.md)`
	links := ExtractLinks(body, "map/owner/index.md")
	if len(links) != 1 || links[0] != "map/owner/sibling" {
		t.Fatalf("asset paths became concept links: %v", links)
	}
	assets := ExtractAssetLinks(body, "map/owner/index.md")
	if len(assets) != 2 || assets[0] != "map/owner/report.csv" || assets[1] != "map/owner/evidence/screen.png" {
		t.Fatalf("asset links: %v", assets)
	}
}

// Query and fragment are cut from the destination before it is percent-decoded,
// so an encoded "#" or "?" stays part of the file name (#1346).
func TestExtractAssetLinks_DecodesAfterStrippingFragment(t *testing.T) {
	t.Parallel()
	isAsset := func(rel string) bool { return rel == "map/owner/report" }
	cases := []struct {
		name, body string
		want       []string
		notWant    []string
	}{
		{"encoded hash", "[a](a%23b.xlsx)", []string{"map/owner/a#b.xlsx"}, []string{"map/owner/a"}},
		{"encoded question mark", "[a](a%3Fb.xlsx)", []string{"map/owner/a?b.xlsx"}, []string{"map/owner/a"}},
		{"encoded hash is not a cut to an extensionless asset", "[a](report%23x.xlsx)", []string{"map/owner/report#x.xlsx"}, []string{"map/owner/report"}},
		{"real fragment still cut", "[a](a%20b.xlsx#page)", []string{"map/owner/a b.xlsx"}, []string{"map/owner/a b.xlsx#page"}},
		{"angle brackets with title", `[a](<a b.xlsx> "title")`, []string{"map/owner/a b.xlsx"}, nil},
		{"encoded parent escape", "[a](..%2Fx.xlsx)", nil, []string{"../x.xlsx", "x.xlsx"}},
	}
	for _, tc := range cases {
		got := ExtractAssetLinks(tc.body, "map/owner/index.md", isAsset)
		has := func(want string) bool {
			for _, g := range got {
				if g == want {
					return true
				}
			}
			return false
		}
		for _, w := range tc.want {
			if !has(w) {
				t.Errorf("%s: %q missing from %v", tc.name, w, got)
			}
		}
		for _, w := range tc.notWant {
			if has(w) {
				t.Errorf("%s: %q must not be cited, got %v", tc.name, w, got)
			}
		}
	}
}

func TestExtractLinks_SkipAbsolute(t *testing.T) {
	t.Parallel()
	body := `[abs](https://example.com) and [mail](mailto:a@b.com)`
	links := ExtractLinks(body, "a.md")
	if len(links) != 0 {
		t.Errorf("expected 0 links, got %v", links)
	}
}

// Any URI scheme is no concept id (an id cannot hold a colon): tel:, sms: and
// data: links were graph edges and broken_link findings.
func TestExtractLinks_SkipsEveryURIScheme(t *testing.T) {
	t.Parallel()
	for _, href := range []string{
		"tel:+3906123", "sms:+3906123", "data:image/png;base64,AAAA", "ftp:x", "javascript:void", "kb:other/x",
		"HTTPS:x", "git+ssh:repo", "tel:+3906123#frag",
	} {
		if links := ExtractLinks("[l]("+href+")", "a.md"); len(links) != 0 {
			t.Errorf("%q read as concept links %v", href, links)
		}
	}
	// A colon that is not at the start of a scheme stays a path.
	for href, want := range map[string]string{"ops/kb:x": "ops/kb:x", "./x.md": "x"} {
		links := ExtractLinks("[l]("+href+")", "a.md")
		if len(links) != 1 || string(links[0]) != want {
			t.Errorf("%q = %v, want [%s]", href, links, want)
		}
	}
}

func TestExtractLinks_WikiLinkSimple(t *testing.T) {
	t.Parallel()
	body := `See [[entities/smart-home/otbr]] for details.`
	links := ExtractLinks(body, "topics/infra/overview.md")

	if len(links) != 1 || string(links[0]) != "entities/smart-home/otbr" {
		t.Fatalf("got %v, want [entities/smart-home/otbr]", links)
	}
}

func TestExtractLinks_WikiLinkWithAnchor(t *testing.T) {
	t.Parallel()
	body := `See [[entities/smart-home/otbr#Firmware]] for details.`
	links := ExtractLinks(body, "topics/infra/overview.md")

	if len(links) != 1 || string(links[0]) != "entities/smart-home/otbr" {
		t.Fatalf("got %v, want [entities/smart-home/otbr]", links)
	}
}

func TestExtractLinks_WikiLinkRootRelativeFromNested(t *testing.T) {
	t.Parallel()
	// basePath is a deeply nested concept; the wiki-link target must stay
	// root-relative (unaffected by basePath's directory), unlike markdown links.
	body := `[[entities/infra/dossier/other]]`
	links := ExtractLinks(body, "topics/smart-home-protocols/dossier/deep/concept.md")

	if len(links) != 1 || string(links[0]) != "entities/infra/dossier/other" {
		t.Fatalf("got %v, want [entities/infra/dossier/other]", links)
	}
}

func TestExtractLinks_DedupMarkdownAndWiki(t *testing.T) {
	t.Parallel()
	body := `See [runbook](../arch/runbook.md) and also [[arch/runbook]].`
	links := ExtractLinks(body, "topics/x.md")

	if len(links) != 1 || string(links[0]) != "arch/runbook" {
		t.Fatalf("expected dedup to a single 'arch/runbook', got %v", links)
	}
}

// The alias form is now extracted, with the label discarded (D150): a wiki-link
// is the only base-independent form (D149), and choosing it used to cost the
// human-readable label.
func TestExtractLinks_WikiLinkAliasIsExtracted(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"[[entities/infra/otbr|OTBR gateway]]":        "entities/infra/otbr",
		"[[entities/infra/otbr#Schema|OTBR gateway]]": "entities/infra/otbr",
		"[[entities/infra/otbr|a|b]]":                 "entities/infra/otbr",
	}
	for body, want := range cases {
		links := ExtractLinks(body, "topics/x.md")
		if len(links) != 1 || string(links[0]) != want {
			t.Errorf("ExtractLinks(%q) = %v, want [%s]", body, links, want)
		}
	}

	// An empty ID is not a link.
	if links := ExtractLinks(`[[|just a label]]`, "topics/x.md"); len(links) != 0 {
		t.Errorf("empty-ID alias should not be extracted, got %v", links)
	}
}

func TestExtractLinks_MarkdownLinksUnaffectedByWikiSupport(t *testing.T) {
	t.Parallel()
	body := `See [runbook](runbook.md) and [[entities/infra/otbr]].`
	links := ExtractLinks(body, "arch/overview.md")

	want := map[string]bool{"arch/runbook": true, "entities/infra/otbr": true}
	got := map[string]bool{}
	for _, l := range links {
		got[string(l)] = true
	}
	for w := range want {
		if !got[w] {
			t.Errorf("missing expected link %q, got %v", w, got)
		}
	}
	for g := range got {
		if !want[g] {
			t.Errorf("unexpected link %q", g)
		}
	}
}

func TestGraphNeighbors(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)

	os.MkdirAll(filepath.Join(k.DataRoot(), "arch"), 0o755)
	write := func(rel, content string) {
		os.WriteFile(filepath.Join(k.DataRoot(), rel), []byte(content), 0o644)
	}

	write("arch/a.md", "---\ntype: Note\n---\nLinks to [b](b.md) and [c](c.md).\n")
	write("arch/b.md", "---\ntype: Note\n---\nLinks to [c](c.md).\n")
	write("arch/c.md", "---\ntype: Note\n---\nNo outgoing links.\n")

	neighbors, err := k.GraphNeighbors(okf.ConceptID("arch/a"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(neighbors) != 2 {
		t.Fatalf("depth 1: expected 2 neighbors, got %d: %v", len(neighbors), neighbors)
	}
	if neighbors["arch/b"] != 1 || neighbors["arch/c"] != 1 {
		t.Errorf("depth 1: unexpected distances: %v", neighbors)
	}

	neighbors2, err := k.GraphNeighbors(okf.ConceptID("arch/a"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if neighbors2["arch/b"] != 1 {
		t.Errorf("depth 2: arch/b distance should be 1, got %d", neighbors2["arch/b"])
	}
	if neighbors2["arch/c"] != 1 {
		t.Errorf("depth 2: arch/c distance should be 1 (found at depth 1), got %d", neighbors2["arch/c"])
	}
}

func TestGraphNeighbors_DirectionsAndExpandedPhysicalPath(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	write := func(rel, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(k.DataRoot(), rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(k.DataRoot(), rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("map/a.md", "---\ntype: Note\n---\n[[map/owner]]\n")
	write("map/b.md", "---\ntype: Note\n---\n[a](a.md) and [missing](missing.md)\n")
	write("map/owner/index.md", "---\ntype: Note\n---\n[child](child.md)\n")
	write("map/owner/child.md", "---\ntype: Note\n---\n[leaf](../leaf.md)\n")
	write("map/leaf.md", "---\ntype: Note\n---\n[a](a.md)\n")
	write("map/no-backlinks.md", "---\ntype: Note\n---\n")

	out, err := k.GraphNeighbors("map/owner", 2, "out")
	if err != nil {
		t.Fatal(err)
	}
	if out["map/owner/child"] != 1 || out["map/leaf"] != 2 {
		t.Fatalf("expanded outbound links use wrong physical path: %v", out)
	}

	in, err := k.GraphNeighbors("map/owner", 2, "in")
	if err != nil {
		t.Fatal(err)
	}
	if in["map/a"] != 1 || in["map/b"] != 2 {
		t.Fatalf("inbound depth traversal: %v", in)
	}

	both, err := k.GraphNeighbors("map/a", 3, "both")
	if err != nil {
		t.Fatal(err)
	}
	if both["map/owner"] != 1 || both["map/b"] != 1 || both["map/owner/child"] != 2 || both["map/leaf"] != 1 {
		t.Fatalf("both direction/minimum distance: %v", both)
	}
	// leaf is reachable outbound in three hops and inbound in one, so both
	// must retain the minimum distance.
	if both["map/leaf"] != 1 {
		t.Fatalf("both direction must retain minimum distance: %v", both)
	}

	missing, err := k.GraphNeighbors("map/missing", 1, "in")
	if err != nil {
		t.Fatal(err)
	}
	if missing["map/b"] != 1 {
		t.Fatalf("missing target should retain inbound backlinks: %v", missing)
	}

	noBacklinks, err := k.GraphNeighbors("map/no-backlinks", 1, "in")
	if err != nil {
		t.Fatal(err)
	}
	if len(noBacklinks) != 0 {
		t.Fatalf("concept without backlinks should return empty without error: %v", noBacklinks)
	}
}

func TestWalkConcepts(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	dir := k.Root

	os.MkdirAll(filepath.Join(k.DataRoot(), "arch"), 0o755)
	os.WriteFile(filepath.Join(k.DataRoot(), "arch", "concept.md"), []byte("---\ntype: Note\n---\nbody\n"), 0o644)
	os.WriteFile(filepath.Join(k.DataRoot(), "arch", "_archive.md"), []byte("---\ntype: Archive\n---\n"), 0o644)
	// raw/ is a sibling of data/ and must be excluded from the walk.
	os.MkdirAll(filepath.Join(dir, "raw"), 0o755)
	os.WriteFile(filepath.Join(dir, "raw", "source.md"), []byte("raw data"), 0o644)
	// services/ concepts are included in the walk.
	os.MkdirAll(filepath.Join(dir, "services"), 0o755)
	os.WriteFile(filepath.Join(dir, "services", "keycloak.md"), []byte("---\ntype: Service\n---\nsvc\n"), 0o644)

	var ids []string
	err := k.WalkConcepts(func(id okf.ConceptID, content string) error {
		ids = append(ids, string(id))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(ids) != 2 {
		t.Fatalf("expected 2 concepts, got %d: %v", len(ids), ids)
	}
	found := map[string]bool{}
	for _, id := range ids {
		found[id] = true
	}
	if !found["arch/concept"] {
		t.Errorf("expected 'arch/concept' in %v", ids)
	}
	if !found["services/keycloak"] {
		t.Errorf("expected 'services/keycloak' in %v", ids)
	}
}

// --- D150: what counts as a link ---

// Two constructs that are normal in any KB documenting commands or drawing
// diagrams used to become link targets, and in the field every surviving
// broken_link finding had this root cause.
func TestExtractLinks_SkipsCodeSpans(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want int
	}{
		{"mermaid subroutine node", "```mermaid\nflowchart LR\n  N1[[\"a label\"]]\n```\n", 0},
		{"posix character class", "```sh\ngrep -nE \"listen[[:space:]]\"\n```\n", 0},
		{"markdown link inside a fence", "```md\n[label](path.md)\n```\n", 0},
		{"inline code span", "See `[x](y.md)` for the syntax.\n", 0},
		{"tilde fence", "~~~\n[x](y.md)\n~~~\n", 0},
		{"longer fence", "````\n[x](y.md)\n````\n", 0},
		{"unclosed fence masks the rest", "```\n[x](y.md)\n[z](w.md)\n", 0},
		{"link after a closed fence survives", "```\n[x](y.md)\n```\n[real](real.md)\n", 1},
		{"indented block is not code", "    [x](y.md)\n", 1},
		{"wiki-link inside a fence", "```\n[[m/c]]\n```\n", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractLinks(tc.body, "m/a.md"); len(got) != tc.want {
				t.Errorf("ExtractLinks = %v (%d), want %d links", got, len(got), tc.want)
			}
		})
	}
}

// MaskCodeSpans must not change offsets or line count: lint's machine_path
// check already reasons about spans over the same body.
func TestMaskCodeSpans_PreservesLengthAndLines(t *testing.T) {
	t.Parallel()
	body := "before\n```sh\ngrep x\n```\nafter `code` end\n"
	masked := MaskCodeSpans(body)
	if len(masked) != len(body) {
		t.Errorf("length %d, want %d", len(masked), len(body))
	}
	if strings.Count(masked, "\n") != strings.Count(body, "\n") {
		t.Errorf("line count changed")
	}
	if !strings.Contains(masked, "before") || !strings.Contains(masked, "after") {
		t.Errorf("prose outside code spans was masked: %q", masked)
	}
	if strings.Contains(masked, "grep") || strings.Contains(masked, "code") {
		t.Errorf("code was not masked: %q", masked)
	}
}

// Citing an extensionless asset — a Dockerfile, a Makefile, a LICENSE — used to
// produce a link to a nonexistent concept and leave the asset orphan forever.
func TestExtractLinks_ExtensionlessAssetIsNotAConcept(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "m", "c"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "m", "c", "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	body := "- [Dockerfile](Dockerfile)\n- [sibling](sibling)\n"
	got := ExtractLinks(body, "m/c/index.md", k.AssetExists)
	if len(got) != 1 || string(got[0]) != "m/c/sibling" {
		t.Errorf("ExtractLinks = %v, want only the concept shorthand m/c/sibling", got)
	}

	// Without a resolver the shorthand behaviour is unchanged.
	if got := ExtractLinks(body, "m/c/index.md"); len(got) != 2 {
		t.Errorf("without a resolver ExtractLinks = %v, want both treated as concepts", got)
	}
}

// A move must not rewrite what ExtractLinks says is not a link: fenced blocks
// and inline code are examples, not references (D150, D248).
func TestRewriteLinks_SkipsCodeSpans(t *testing.T) {
	t.Parallel()
	body := "real [a](a.md) and [[m/a]]\n\n```\n[a](a.md) [[m/a]]\n```\n\nsee `[a](a.md)` and `[[m/a|x]]`\n"
	got, n := RewriteLinks(body, "m/x.md", map[string]string{"m/a": "m/b"})
	want := "real [a](b.md) and [[m/b]]\n\n```\n[a](a.md) [[m/a]]\n```\n\nsee `[a](a.md)` and `[[m/a|x]]`\n"
	if got != want || n != 2 {
		t.Errorf("RewriteLinks = %q (%d), want %q (2)", got, n, want)
	}
	// RewriteOutboundLinks leaves code spans alone for the same reason.
	out, n := RewriteOutboundLinks("[a](a.md)\n`[b](b.md)`\n", "m/x.md", "m/deep/x.md", nil)
	if out != "[a](../a.md)\n`[b](b.md)`\n" || n != 1 {
		t.Errorf("RewriteOutboundLinks = %q (%d)", out, n)
	}
}

// An extensionless href naming an existing asset is not a concept link, so a
// move of the same-named concept id does not touch it (D150, D248).
func TestRewriteLinks_ExtensionlessAssetIsNotAConcept(t *testing.T) {
	t.Parallel()
	isAsset := func(rel string) bool { return rel == "m/c/Dockerfile" }
	body := "[df](Dockerfile) [s](sibling)\n"
	moveMap := map[string]string{"m/c/Dockerfile": "m/c/moved", "m/c/sibling": "m/c/sib2"}
	got, n := RewriteLinks(body, "m/c/index.md", moveMap, isAsset)
	if got != "[df](Dockerfile) [s](sib2.md)\n" || n != 1 {
		t.Errorf("RewriteLinks = %q (%d)", got, n)
	}
	// A non-Markdown extension is never a concept either.
	if got, n := RewriteLinks("[r](report.csv)\n", "m/a.md", map[string]string{"m/report.csv": "m/x"}); n != 0 {
		t.Errorf("RewriteLinks rewrote an asset link: %q", got)
	}
}

// TestRewriteLinks_MatchesExtractLinks pins the D248 trap: over generated
// bodies, RewriteLinks changes a target exactly when ExtractLinks reports it.
// concept_move reads only the pages the graph (built by ExtractLinks) says link
// to a moved id, so any divergence is a stale link or a stray rewrite.
func TestRewriteLinks_MatchesExtractLinks(t *testing.T) {
	t.Parallel()
	isAsset := func(rel string) bool { return rel == "m/c/Dockerfile" || rel == "m/Makefile" }
	pieces := []string{
		"[a](a.md)", "[a](a)", "[a](a.md#s)", "[up](../other/x.md)", "[s](sibling)",
		"[df](Dockerfile)", "[mk](Makefile)", "[r](report.csv)", "[u](https://e.com/a.md)",
		"[h](#top)", "[m](mailto:x@y)", "[esc](../../../out.md)", "[c](c/index.md)",
		"[r](/m/a.md)", "[r](/other/x#s)", "[r](/m/Makefile)", "[p](//example.com/m/a.md)", "[root](/)",
		"[[m/a]]", "[[m/a#sec]]", "[[m/a|label]]", "[[m/a.md]]", "[[other/x#s|lbl]]", "[[m/c/sibling]]",
		"[[kb:kb-b/m/a]]", "[[kb:kb-b/m/a|label]]", "[x](kb:kb-b/m/a)", "[[m/kb:a]]",
		"`[a](a.md)`", "``[[m/a]]``", "plain text", "\n", "\n\n",
		"\n```\n[a](a.md) [[m/a]]\n```\n", "\n~~~~\n[[other/x]]\n~~~~\n", "\n```mermaid\nN1[[\"x\"]]\n```\n",
	}
	pool := []string{"m/a", "m/c/a", "other/x", "m/c/sibling", "m/sibling", "m/c/Dockerfile", "m/Makefile",
		"m/report.csv", "m/c/c/index", "m/c/index", "m/c", "out"}
	bases := []string{"m/x.md", "m/c/index.md", "top.md"}
	rng := rand.New(rand.NewSource(248))
	for i := 0; i < 2000; i++ {
		var b strings.Builder
		for j, n := 0, 1+rng.Intn(10); j < n; j++ {
			b.WriteString(pieces[rng.Intn(len(pieces))])
			b.WriteString(" ")
		}
		body := b.String()
		base := bases[rng.Intn(len(bases))]
		linked := map[string]bool{}
		for _, id := range ExtractLinks(body, base, isAsset) {
			linked[string(id)] = true
		}
		full := map[string]string{}
		for k, old := range pool {
			newID := "moved/n" + string(rune('a'+k))
			full[old] = newID
			_, n := RewriteLinks(body, base, map[string]string{old: newID}, isAsset)
			if (n > 0) != linked[old] {
				t.Fatalf("body %q base %s: RewriteLinks changed %s = %v, ExtractLinks reports it = %v", body, base, old, n > 0, linked[old])
			}
		}
		// All at once: no old target survives, every linked one lands at its new id.
		rewritten, _ := RewriteLinks(body, base, full, isAsset)
		after := map[string]bool{}
		for _, id := range ExtractLinks(rewritten, base, isAsset) {
			after[string(id)] = true
		}
		for old, newID := range full {
			if after[old] {
				t.Fatalf("body %q base %s: %s still linked after the rewrite: %q", body, base, old, rewritten)
			}
			if linked[old] && !after[newID] {
				t.Fatalf("body %q base %s: %s not linked at %s after the rewrite: %q", body, base, old, newID, rewritten)
			}
		}
	}
}

// TestWalkConceptsLinkingTo_ReadsOnlyCandidates proves the D248 invariant: a
// concept that does not link to a moved id is not read.
func TestWalkConceptsLinkingTo_ReadsOnlyCandidates(t *testing.T) {
	k := newTestKB(t)
	files := map[string]string{
		"m/a.md":       "---\ntype: Note\n---\nsee [[m/target]]\n",
		"m/b.md":       "---\ntype: Note\n---\nunrelated [[m/a]]\n",
		"m/c/index.md": "---\ntype: Note\n---\n[t](../target.md)\n",
		"m/d.md":       "---\ntype: Note\nsuperseded_by: m/target\n---\nold\n",
		"m/e.md":       "---\ntype: Note\n---\nonly an example: `[[m/target]]`\n",
		"m/moved.md":   "---\ntype: Note\n---\nno links\n",
		"m/target.md":  "---\ntype: Note\n---\ntarget\n",
		"other/far.md": "---\ntype: Note\n---\n[[m/b]]\n",
	}
	past := time.Now().Add(-time.Hour)
	for rel, content := range files {
		abs := filepath.Join(k.DataRoot(), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		// Outside the racy window, so the warm validation reuses every entry.
		if err := os.Chtimes(abs, past, past); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := k.Links(); err != nil { // warm the cache
		t.Fatal(err)
	}

	var reads []string
	restore := SetReadRawHook(func(rel string) { reads = append(reads, rel) })
	defer restore()
	var visited []string
	err := k.WalkConceptsLinkingTo([]okf.ConceptID{"m/target"}, []okf.ConceptID{"m/moved"}, func(id okf.ConceptID, rel, _ string) error {
		visited = append(visited, string(id)+"@"+rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantReads := []string{"m/a.md", "m/c/index.md", "m/d.md", "m/moved.md"}
	if strings.Join(reads, ",") != strings.Join(wantReads, ",") {
		t.Errorf("reads = %v, want exactly %v", reads, wantReads)
	}
	wantVisited := "m/a@m/a.md,m/c@m/c/index.md,m/d@m/d.md,m/moved@m/moved.md"
	if strings.Join(visited, ",") != wantVisited {
		t.Errorf("visited = %v, want %s", visited, wantVisited)
	}
}

// TestRetargetLinksToKB: links to a page that moved to another KB become cross
// links, resolved as UnlinkTargets resolves them.
// AC-transfer-keeps-links-1
// AC-transfer-keeps-links-2
func TestRetargetLinksToKB(t *testing.T) {
	t.Parallel()
	moves := map[string]string{"x/a": "wiki/b"}
	for _, c := range []struct {
		name, body, want string
		n                int
	}{
		{"markdown with section", "[a](a.md#sec)", "[[kb:kb-b/wiki/b#sec|a]]", 1},
		{"markdown with title", `[a](a.md "T")`, "[[kb:kb-b/wiki/b|a]]", 1},
		{"markdown without label", "[](a.md)", "[[kb:kb-b/wiki/b]]", 1},
		{"bare wiki-link", "[[x/a]]", "[[kb:kb-b/wiki/b]]", 1},
		{"wiki-link with section", "[[x/a#s]]", "[[kb:kb-b/wiki/b#s]]", 1},
		{"wiki-link with section and label", "[[x/a#s|alias]]", "[[kb:kb-b/wiki/b#s|alias]]", 1},
		{"wiki-link with .md", "[[x/a.md]]", "[[kb:kb-b/wiki/b]]", 1},
		{"image", "![alt](a.md)", "alt", 1},
		{"code span and fence", "`[[x/a]]`\n```\n[a](a.md)\n```\n", "`[[x/a]]`\n```\n[a](a.md)\n```\n", 0},
		{"label with a bracket", "[a [1]](a.md)", "a [1]", 1},
		{"label with a pipe", "[a|b](a.md)", "a|b", 1},
		{"fragment with a pipe", "[a](a.md#s|t)", "a", 1},
		{"label with a newline", "[a\nb](a.md)", "a\nb", 1},
		{"another page", "[o](other.md) [[x/other]]", "[o](other.md) [[x/other]]", 0},
	} {
		got, n := RetargetLinksToKB(c.body, "x/page.md", "kb-b", moves)
		if got != c.want || n != c.n {
			t.Errorf("%s: got %q (%d), want %q (%d)", c.name, got, n, c.want, c.n)
		}
		if again, n := RetargetLinksToKB(got, "x/page.md", "kb-b", moves); again != got || n != 0 {
			t.Errorf("%s: second run changed %q (%d)", c.name, again, n)
		}
		for _, l := range ExtractLinks(got, "x/page.md") {
			if l == "x/a" {
				t.Errorf("%s: %q still links the moved page", c.name, got)
			}
		}
	}

	got, _ := RetargetLinksToKB("[a](a.md) [[x/a]] [[x/c]]", "x/page.md", "kb-b", map[string]string{"x/a": "wiki/b", "x/c": "wiki/d"})
	cross := ExtractCrossLinks(got)
	if len(cross) != 2 || cross[0].ID != "wiki/b" || cross[1].ID != "wiki/d" || cross[0].KB != "kb-b" {
		t.Errorf("cross links of %q = %+v", got, cross)
	}
	if got, n := RetargetLinksToKB("[[x/a|l]] [a](a.md)", "x/page.md", "bad name", moves); got != "l a" || n != 2 {
		t.Errorf("a KB name no cross link can hold: %q (%d)", got, n)
	}
}

// TestUnlinkTargets: links to a leaving concept become their label (D760), the
// code-span masking is the one ExtractLinks uses, other targets stay.
func TestUnlinkTargets(t *testing.T) {
	t.Parallel()
	body := "A [link](a.md#sec), a [[x/a#s|alias]], a [[x/a]], an ![img](a.md), `[code](a.md)`, [other](b.md).\n```\n[[x/a]]\n```\n"
	got, n := UnlinkTargets(body, "x/page.md", map[string]bool{"x/a": true})
	want := "A link, a alias, a x/a, an img, `[code](a.md)`, [other](b.md).\n```\n[[x/a]]\n```\n"
	if got != want || n != 4 {
		t.Errorf("got (%d)\n%q\nwant\n%q", n, got, want)
	}
	if again, n := UnlinkTargets(got, "x/page.md", map[string]bool{"x/a": true}); again != got || n != 0 {
		t.Errorf("not idempotent: %q %d", again, n)
	}
	// Whatever UnlinkTargets removes, ExtractLinks must have reported.
	for _, id := range ExtractLinks(got, "x/page.md") {
		if id == "x/a" {
			t.Errorf("a link to x/a survived")
		}
	}
}

// A markdown link may carry a title after its destination: it is a link, a
// rewrite changes the destination only, and an unlink keeps the label.
func TestLinks_TitledDestination(t *testing.T) {
	t.Parallel()
	body := "See [other](other.md \"The other page\"), [b](b.md), [c](<c.md> 'T') and [d](d.md (T)).\n"
	got := ExtractLinks(body, "m/p.md")
	if len(got) != 4 || got[0] != "m/other" || got[1] != "m/b" || got[2] != "m/c" || got[3] != "m/d" {
		t.Fatalf("ExtractLinks = %v", got)
	}
	out, n := RewriteLinks(body, "m/p.md", map[string]string{"m/other": "n/other", "m/c": "n/c"})
	want := "See [other](../n/other.md \"The other page\"), [b](b.md), [c](<../n/c.md> 'T') and [d](d.md (T)).\n"
	if n != 2 || out != want {
		t.Errorf("RewriteLinks = %q (%d), want %q", out, n, want)
	}
	out, n = UnlinkTargets(body, "m/p.md", map[string]bool{"m/other": true})
	if n != 1 || !strings.HasPrefix(out, "See other, [b](b.md)") {
		t.Errorf("UnlinkTargets = %q (%d)", out, n)
	}
}

// A destination with spaces and no title stays whole.
func TestLinks_SpacedDestinationIsNotATitle(t *testing.T) {
	t.Parallel()
	got := ExtractLinks("[x](My page.md) [y](My page.md \"T\")", "m/p.md")
	if len(got) != 1 || got[0] != "m/My page" {
		t.Errorf("ExtractLinks = %v", got)
	}
}

// mdLinkRe stops at the first ")", so a title holding one arrives cut short.
func TestLinks_TitleWithParenthesis(t *testing.T) {
	t.Parallel()
	body := "[x](a.md \"see (b)\") and [y](c.md 'it (d)')\n"
	got := ExtractLinks(body, "m/p.md")
	if len(got) != 2 || got[0] != "m/a" || got[1] != "m/c" {
		t.Errorf("ExtractLinks = %v", got)
	}
}

// The walk expands a level only while the previous one reached a node it had
// not seen: its cost is bounded by the graph, never by depth.
func TestNeighborsWithinStopsOnAnEmptyFrontier(t *testing.T) {
	t.Parallel()
	edges := func(pairs ...[2]okf.ConceptID) Links {
		g := Links{
			Out:    map[okf.ConceptID]map[okf.ConceptID]struct{}{},
			In:     map[okf.ConceptID]map[okf.ConceptID]struct{}{},
			Exists: map[okf.ConceptID]struct{}{},
		}
		add := func(m map[okf.ConceptID]map[okf.ConceptID]struct{}, from, to okf.ConceptID) {
			if m[from] == nil {
				m[from] = map[okf.ConceptID]struct{}{}
			}
			m[from][to] = struct{}{}
		}
		for _, e := range pairs {
			add(g.Out, e[0], e[1])
			add(g.In, e[1], e[0])
			g.Exists[e[0]], g.Exists[e[1]] = struct{}{}, struct{}{}
		}
		return g
	}
	chain := edges([2]okf.ConceptID{"m/a", "m/b"}, [2]okf.ConceptID{"m/b", "m/c"})
	cycle := edges([2]okf.ConceptID{"m/a", "m/b"}, [2]okf.ConceptID{"m/b", "m/c"}, [2]okf.ConceptID{"m/c", "m/a"})

	for _, tc := range []struct {
		name       string
		g          Links
		start      okf.ConceptID
		direction  string
		depth      int
		wantLevels int
		wantFound  int
	}{
		{"chain, depth far past its end", chain, "m/a", "out", 1_000_000, 3, 2},
		{"cycle returns to the start", cycle, "m/a", "both", 1_000_000, 2, 2},
		{"a node with no edge", chain, "m/z", "both", 1_000_000, 1, 0},
		{"depth still bounds a long walk", chain, "m/a", "out", 1, 1, 1},
	} {
		got, levels, err := tc.g.neighborsWithin(tc.start, tc.depth, tc.direction, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if levels != tc.wantLevels || len(got) != tc.wantFound {
			t.Errorf("%s: expanded %d levels (want %d), found %d (want %d): %v", tc.name, levels, tc.wantLevels, len(got), tc.wantFound, got)
		}
	}
}

// The largest depth ends with the graph, not with the counter.
func TestNeighborsWithinLargestDepthReturns(t *testing.T) {
	t.Parallel()
	g := Links{
		Out: map[okf.ConceptID]map[okf.ConceptID]struct{}{
			"m/a": {"m/b": {}},
			"m/b": {"m/a": {}},
		},
		In: map[okf.ConceptID]map[okf.ConceptID]struct{}{
			"m/a": {"m/b": {}},
			"m/b": {"m/a": {}},
		},
	}
	done := make(chan map[string]int, 1)
	go func() {
		got, _ := g.NeighborsWithin("m/a", int(^uint(0)>>1), "both", nil)
		done <- got
	}()
	select {
	case got := <-done:
		if len(got) != 1 || got["m/b"] != 1 {
			t.Fatalf("neighbors = %v", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("NeighborsWithin(largest depth) did not return")
	}
}

// A concept whose read fails for a reason other than "gone" (load, a sharing
// violation) must not silently leave the graph (#2016): the build fails, the
// cache is not poisoned, and the next call sees the concept again. A concept
// truly deleted is still dropped. The failure is injected by turning the file
// into a directory just before ReadRaw opens it. Not parallel: the hook is
// package-global.
func TestGraphView_TransientReadErrorDoesNotDropConcept(t *testing.T) {
	k := newTestKB(t)
	write := func(name, body string) string {
		p := filepath.Join(k.DataRoot(), name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("keep.md", "---\ntype: Note\n---\n[[victim]]\n")
	victim := write("victim.md", "---\ntype: Note\n---\nbody\n")
	gone := write("gone.md", "---\ntype: Note\n---\nbody\n")

	nodes := func() int {
		t.Helper()
		s, err := k.GraphSnapshot(GraphSnapshotOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return s.TotalNodes
	}
	if n := nodes(); n != 3 {
		t.Fatalf("baseline: %d nodes, want 3", n)
	}

	// Change the victim so the cache must re-read it, and make that read fail.
	later := time.Now().Add(time.Hour)
	if err := os.WriteFile(victim, []byte("---\ntype: Note\n---\nchanged body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(victim, later, later); err != nil {
		t.Fatal(err)
	}
	saved, _ := os.ReadFile(victim)
	restore := SetReadRawHook(func(rel string) {
		if rel == "victim.md" {
			_ = os.Remove(victim)
			_ = os.Mkdir(victim, 0o755)
		}
	})
	_, err := k.GraphSnapshot(GraphSnapshotOptions{})
	restore()
	if err == nil {
		t.Fatal("a transient read failure was swallowed: the graph was built without the concept")
	}

	// The failure was transient: the file is back, and nothing was lost.
	if err := os.Remove(victim); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, saved, 0o644); err != nil {
		t.Fatal(err)
	}
	if n := nodes(); n != 3 {
		t.Fatalf("after recovery: %d nodes, want 3", n)
	}

	// A concept truly gone is dropped, not an error.
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if n := nodes(); n != 2 {
		t.Fatalf("after delete: %d nodes, want 2", n)
	}
}

// A link to another KB ("kb:" prefix) is no concept id of this one: it is
// reported by no reader and left byte-identical by both rewrites.
func TestKBSchemeLinksAreNotConceptLinks(t *testing.T) {
	t.Parallel()
	body := "[[kb:kb-b/ops/x]] [[kb:kb-b/ops/x|label]] [label](kb:kb-b/ops/x) [[ops/kb:x]]\n"
	got := ExtractLinks(body, "m/p.md")
	if len(got) != 1 || got[0] != "ops/kb:x" {
		t.Fatalf("ExtractLinks = %v, want only ops/kb:x", got)
	}
	only := "[[kb:kb-b/ops/x]] [[kb:kb-b/ops/x|label]] [label](kb:kb-b/ops/x)\n"
	moves := map[string]string{"kb:kb-b/ops/x": "n/y", "m/kb:kb-b/ops/x": "n/y", "kb:kb-b/ops/x.md": "n/y"}
	if out, n := RewriteLinks(only, "m/p.md", moves); out != only || n != 0 {
		t.Fatalf("RewriteLinks changed %q (%d)", out, n)
	}
	if out, n := UnlinkTargets(only, "m/p.md", map[string]bool{"kb:kb-b/ops/x": true, "m/kb:kb-b/ops/x": true}); out != only || n != 0 {
		t.Fatalf("UnlinkTargets changed %q (%d)", out, n)
	}
}
