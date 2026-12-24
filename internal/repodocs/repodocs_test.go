package repodocs

import (
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

var update = flag.Bool("update", false, "rewrite the generated blocks instead of checking them")

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := Root()
	if err != nil {
		t.Fatalf("locating the repository root: %v", err)
	}
	return root
}

func readFile(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(data)
}

// checkGeneratedBlock compares one generated block against what the generator
// produces now, or rewrites it when -update is passed. The comparison is on the
// block's exact body, obtained via BlockBody, which insists on exactly one marker
// pair: a substring match would accept a second, stale copy of the block sitting
// elsewhere in the file.
func checkGeneratedBlock(t *testing.T, root, rel, begin, end, body, fixCmd string) {
	t.Helper()

	path := filepath.Join(root, rel)
	current := readFile(t, root, rel)
	want := "\n" + strings.TrimRight(body, "\n") + "\n"

	if *update {
		next, ok := blocktext.ReplaceBetween(current, begin, end,
			begin+want+end+"\n")
		if !ok {
			t.Fatalf("%s does not contain the generated block markers:\n  %s\n  %s", rel, begin, end)
		}
		if err := os.WriteFile(path, []byte(next), 0o644); err != nil {
			t.Fatalf("writing %s: %v", rel, err)
		}
		t.Logf("regenerated the block in %s", rel)
		return
	}

	got, err := BlockBody(current, begin, end)
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	if got != want {
		t.Errorf("the generated block in %s is stale. Run `%s` and commit the result.", rel, fixCmd)
	}
}

// The index is generated. This test is both the check and, with -update, the
// generator: `make decisions-index` is exactly this test with that flag, so the
// tool that writes the file and the tool that verifies it can never disagree.
func TestDecisionIndexIsUpToDate(t *testing.T) {
	root := repoRoot(t)

	decisions, err := LoadDecisions(root)
	if err != nil {
		t.Fatalf("loading the decisions: %v", err)
	}
	if unknown := UnknownTopics(decisions); len(unknown) > 0 {
		t.Fatalf("topics used by a decision but missing from TopicOrder: %v\n"+
			"add them to TopicOrder (with the reading position you want) — they are not dropped silently",
			unknown)
	}

	// The index is checked only where it is regenerated (D328): on the
	// release PR, whose CI sets the variable, and by -update itself. A feature
	// PR adds a decision file and leaves the index alone, so parallel PRs no
	// longer conflict on it or fail on each other's entries.
	if !*update && os.Getenv("CARTOGRAPHER_STRICT_DECISION_INDEX") != "1" {
		t.Skip("decision index staleness is checked on the release PR (D328); set CARTOGRAPHER_STRICT_DECISION_INDEX=1 to check it here")
	}
	checkGeneratedBlock(t, root, "docs/decisions.md",
		IndexBegin, IndexEnd, RenderIndex(decisions), "make decisions-index")
}

func TestNoDecisionNumberIsUsedTwice(t *testing.T) {
	decisions, err := LoadDecisions(repoRoot(t))
	if err != nil {
		t.Fatalf("loading the decisions: %v", err)
	}
	seen := map[int]string{}
	var historical []string
	for _, d := range decisions {
		if d.Pending {
			continue // numbered by the lander, never on main
		}
		if d.Num == 0 {
			// The thirteen original ADs are one historical file with no
			// individual bodies. A second one would mean two files claiming the
			// same unnumbered slot, which the numeric check below cannot see.
			historical = append(historical, d.File)
			continue
		}
		if prev, dup := seen[d.Num]; dup {
			t.Errorf("D%d is claimed by two files: %s and %s", d.Num, prev, d.File)
			continue
		}
		seen[d.Num] = d.File
	}
	if len(historical) > 1 {
		t.Errorf("more than one unnumbered AD file: %v — they are a single historical record",
			historical)
	}
}

// A half-written decision still indexes, and `<title>` renders as an HTML tag, so
// the entry appears blank on GitHub and on the site. `make decisions-new` cannot
// prevent it (it deliberately only reserves the file), so this does.
func TestNoDecisionFileKeepsATemplatePlaceholder(t *testing.T) {
	root := repoRoot(t)

	decisions, err := LoadDecisions(root)
	if err != nil {
		t.Fatalf("loading the decisions: %v", err)
	}
	for _, d := range decisions {
		text := readFile(t, root, filepath.Join("docs", "decisions", d.File))
		for _, ph := range TemplatePlaceholders {
			if strings.Contains(text, ph) {
				t.Errorf("docs/decisions/%s still contains the template placeholder %q: "+
					"finish the record (or delete the file) before committing it", d.File, ph)
			}
		}
	}
}

// A record that replaces or changes an older one says so in both frontmatters,
// and a current-state file that cites a superseded record names its successor
// (`supersedes`/`superseded_by`, `amends`/`amended_by`). No guard against finding no
// relation: a tree with none is valid, and the fixtures of
// internal/repodocs/landertest/decision_relations_test.go prove the check bites.
// AC-plugin-page-calls-11: it accepts D-new-atlas-page-tools and the amended_by mirror on D226.
func TestDecisionRelationsHold(t *testing.T) {
	root := repoRoot(t)
	decisions, err := LoadDecisions(root)
	if err != nil {
		t.Fatalf("loading the decisions: %v", err)
	}
	for _, p := range RelationProblems(decisions) {
		t.Error(p)
	}
	stale, err := SupersededCitations(root, decisions)
	if err != nil {
		t.Fatalf("scanning the repository: %v", err)
	}
	for _, s := range stale {
		t.Error(s)
	}
}

// The budgets no client reports on. See the constants for what enforces each.
//
// Lines are measured on the hand-written text and characters on the whole file,
// on purpose: the character budget is what a client loads, while the line budget
// is a proxy for how much prose a reader will actually follow, and the generated
// code map is neither prose nor something an author trims by moving a section.
func TestContextFileBudgets(t *testing.T) {
	root := repoRoot(t)
	text := readFile(t, root, "AGENTS.md")

	handWritten := StripGeneratedBlocks(text)
	if lines := strings.Count(handWritten, "\n") + 1; lines > MaxRootLines {
		t.Errorf("the hand-written part of AGENTS.md is %d lines, over the %d-line budget: move a "+
			"section to the page that owns it and leave one line of pointer", lines, MaxRootLines)
	}
	if chars := len([]rune(text)); chars > MaxRootChars {
		t.Errorf("AGENTS.md is %d characters, over the %d this repository allows for a file a "+
			"client loads whole (see MaxRootChars)", chars, MaxRootChars)
	}
}

// The code map in AGENTS.md is generated from the package doc comments, so it
// cannot describe a layout the code no longer has. With -update this is
// `make codemap`.
func TestCodeMapIsUpToDate(t *testing.T) {
	root := repoRoot(t)

	pkgs, err := Packages(root)
	if err != nil {
		t.Fatalf("listing the packages: %v", err)
	}
	if len(pkgs) == 0 {
		t.Fatal("no package found: the code map is not doing anything")
	}

	var undocumented []string
	for _, p := range pkgs {
		if p.Synopsis == "" {
			undocumented = append(undocumented, p.Path)
		}
	}
	if len(undocumented) > 0 {
		t.Errorf("these packages have no doc comment, so the generated code map has nothing to "+
			"say about them — add one whose first sentence states what the package owns:\n  %s",
			strings.Join(undocumented, "\n  "))
	}

	checkGeneratedBlock(t, root, "AGENTS.md",
		CodeMapBegin, CodeMapEnd, RenderCodeMap(pkgs), "make codemap")
}

// The code map skips test helpers and generator commands by a rule, not a list,
// so a new helper package costs no line of the AGENTS.md budget (#1918).
func TestCodeMapSkipsHelperPackages(t *testing.T) {
	for path, want := range map[string]bool{
		"internal/gitx/gitxtest":                 true,
		"internal/kbtest":                        true,
		"internal/surveyor/surveyortest":         true,
		"internal/testtree":                      true,
		"internal/testkbs":                       true,
		"internal/testkbs/gen":                   true,
		"internal/plugin/starcore/internal/seam": true,
		"internal/changelog/gen":                 true,
		"cmd/cartographer":                       false,
		"internal/kb":                            false,
		"internal/gitx":                          false,
		"internal/search":                        false,
	} {
		if got := IsHelperPackage(path); got != want {
			t.Errorf("IsHelperPackage(%q) = %v, want %v", path, got, want)
		}
	}
	pkgs, err := Packages(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		if IsHelperPackage(p.Path) {
			t.Errorf("Packages kept the helper package %s", p.Path)
		}
	}
}

// A `D<n>` in a comment is this repository's reference convention: no path, so it
// survives a reworded title and costs almost nothing to write. The price is that
// nothing about it is checked by the compiler, so this checks it — over every
// tracked text file, not only the Go sources. The reference that motivated the
// gate lived in Go comments *and* in docs/sync.md, and the first version of the
// gate only read the former; the one it missed, D130, was in three decision
// records citing each other.
func TestEveryDecisionCitedResolves(t *testing.T) {
	root := repoRoot(t)

	decisions, err := LoadDecisions(root)
	if err != nil {
		t.Fatalf("loading the decisions: %v", err)
	}
	exists := map[int]bool{}
	for _, d := range decisions {
		if d.Num > 0 {
			exists[d.Num] = true
		}
	}

	cited, err := CitedDecisions(root)
	if err != nil {
		t.Fatalf("scanning the repository: %v", err)
	}
	if len(cited) == 0 {
		t.Fatal("no D<n> reference found: the check is not doing anything")
	}

	for _, num := range sortedKeys(cited) {
		where := cited[num]
		switch {
		case exists[num]:
			continue
		case GapDecisions[num] != "":
			continue // deliberately has no record
		case ReservedDecisions[num] != "":
			continue // an open plan holds the number until it lands
		}
		t.Errorf("D%d is cited in %s but there is no docs/decisions/D%d-*.md.\n"+
			"Write the record (`make decisions-new N=%d …`), fix the reference, or — if the number "+
			"is deliberately empty — declare it in GapDecisions/ReservedDecisions with the reason. "+
			"A number that resolves to nothing is worse than no reference at all.",
			num, strings.Join(capped(where, 4), ", "), num, num)
	}

	// Both directions. A declared gap that acquires a file is how a number
	// silently comes back meaning something else; a reserved number whose plan
	// has landed is a stale entry, and an allow-list nobody prunes is how a gate
	// quietly stops meaning anything (D206).
	for num, reason := range GapDecisions {
		if exists[num] {
			t.Errorf("D%d is declared a gap (%s) but docs/decisions/D%d-*.md now exists: "+
				"the number must not be reused — rename the record, or remove the GapDecisions "+
				"entry if reusing it is a deliberate, recorded choice", num, reason, num)
		}
	}
	for num, plan := range ReservedDecisions {
		if exists[num] {
			t.Errorf("D%d is reserved by %s but its record now exists: remove the "+
				"ReservedDecisions entry", num, plan)
		}
	}
}

// A page rename leaves every pointer to it dangling, and the ones in Go and shell
// comments are reported by nothing: not by the compiler, not by the markdown link
// check, not by mkdocs. Splitting the ten thematic decision registers into one
// file each left nineteen of them behind in nine packages and three e2e scripts.
func TestEveryCitedDocumentationPathExists(t *testing.T) {
	root := repoRoot(t)

	cited, err := CitedDocPaths(root)
	if err != nil {
		t.Fatalf("scanning the repository: %v", err)
	}
	if len(cited) == 0 {
		t.Fatal("no documentation path cited anywhere: the check is not doing anything")
	}

	var paths []string
	for p := range cited {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil {
			continue
		}
		t.Errorf("%q is cited in %s but does not exist.\n"+
			"If the page moved, point at where it went; if the reference is to a decision, the "+
			"convention is the bare `D<n>` with no path, which survives the next move.",
			p, strings.Join(capped(cited[p], 4), ", "))
	}
}

func sortedKeys(m map[int][]string) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

func capped(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	return append(append([]string{}, items[:n]...), fmt.Sprintf("… and %d more", len(items)-n))
}

// Claude Code is the only client that will not read AGENTS.md, at any depth: it
// loads a nested CLAUDE.md when it first reads a file in that directory, so every
// directory with an AGENTS.md needs one (D213). It is a one-line import rather
// than a symlink, because a public repository does not choose the operating
// system of the people who clone it and git does not materialize symlinks on a
// Windows checkout without Developer Mode.
func TestEveryAgentsMdHasAClaudeImport(t *testing.T) {
	root := repoRoot(t)
	dirs, err := InstructionDirs(root)
	if err != nil {
		t.Fatalf("listing the instruction directories: %v", err)
	}
	if len(dirs) == 0 {
		t.Fatal("no AGENTS.md found: the check is not doing anything")
	}
	for _, dir := range dirs {
		rel := filepath.Join(dir, "CLAUDE.md")
		fi, err := os.Lstat(filepath.Join(root, rel))
		switch {
		case err != nil:
			t.Errorf("%s is missing: Claude Code does not read AGENTS.md, so without it the "+
				"rules in %s never reach Claude — add a file containing exactly `@AGENTS.md`",
				rel, filepath.Join(dir, "AGENTS.md"))
			continue
		case fi.Mode()&os.ModeSymlink != 0:
			t.Errorf("%s is a symlink: a Windows checkout without Developer Mode turns it into "+
				"a text file and Claude loads nothing — make it a file containing `@AGENTS.md`", rel)
			continue
		}
		if got := strings.TrimSpace(readFile(t, root, rel)); got != "@AGENTS.md" {
			t.Errorf("%s should contain exactly `@AGENTS.md` and nothing else, got %q.\n"+
				"Instructions live in AGENTS.md, which Kiro, OpenCode and Copilot CLI read natively.", rel, got)
		}
	}
}

// Written to Kiro's rules, the strictest of the clients that read
// agentskills.io files, so the same file is valid on every client — and parsed with the same YAML parser a client uses, because
// the defect that actually loses a skill is a frontmatter no strict parser
// accepts, and a lenient reader of our own cannot see it.
func TestSkillFrontmatterMatchesTheStrictestClient(t *testing.T) {
	root := repoRoot(t)
	kebab := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

	dirs, err := os.ReadDir(filepath.Join(root, SkillDir))
	if err != nil {
		t.Fatalf("reading %s: %v", SkillDir, err)
	}

	checked := 0
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		name := d.Name()
		fm, err := ParseSkillFrontmatter(filepath.Join(root, SkillDir, name, "SKILL.md"))
		if err != nil {
			t.Errorf("%s/%s: %v", SkillDir, name, err)
			continue
		}
		checked++

		switch got := fm.Name; {
		case got == "":
			t.Errorf("%s: `name` is missing; Kiro requires it", name)
		case got != name:
			t.Errorf("%s: `name` is %q but the directory is %q; Kiro requires them equal", name, got, name)
		case !kebab.MatchString(got):
			t.Errorf("%s: `name` %q must be lowercase alphanumeric with single hyphens", name, got)
		case len(got) > MaxSkillNameChars:
			t.Errorf("%s: `name` is %d characters, over %d", name, len(got), MaxSkillNameChars)
		}

		if fm.Description == "" {
			t.Errorf("%s: `description` is missing; it is what every client matches on", name)
		} else if n := len([]rune(fm.Description)); n > MaxSkillDescriptionChars {
			t.Errorf("%s: `description` is %d characters, over %d", name, n, MaxSkillDescriptionChars)
		}
	}
	if checked == 0 {
		t.Fatalf("no SKILL.md parsed under %s: the check is not doing anything", SkillDir)
	}
}

// A moved page does not report its inbound links, so this does. Code — fenced
// blocks and inline spans — is stripped first: the documentation is full of
// markdown link *examples* describing the KB's own link format, and they are
// illustrations, not links (the same distinction the KB linter draws, D150).
//
// The corpus is every tracked markdown file, not a hand-kept list of globs: the
// list had already missed the nested AGENTS.md files and the issue template.
func TestEveryRelativeDocLinkResolves(t *testing.T) {
	root := repoRoot(t)
	link := regexp.MustCompile(`\[[^\]]*\]\(([^)\s]+)\)`)

	files, err := MarkdownFiles(root)
	if err != nil {
		t.Fatalf("collecting the markdown files: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no markdown file collected: the link check is not doing anything")
	}

	pages := map[string]string{} // markdown read so far, for the fragment check
	for _, rel := range files {
		text := stripCode(readFile(t, root, rel))
		for _, m := range link.FindAllStringSubmatch(text, -1) {
			target := m[1]
			switch {
			case strings.HasPrefix(target, "http://"), strings.HasPrefix(target, "https://"),
				strings.HasPrefix(target, "mailto:"):
				continue
			}
			// A link to a heading must name an anchor the page has (D1124).
			if msg := fragmentProblem(root, rel, target, pages); msg != "" {
				t.Error(msg)
			}
			if i := strings.IndexByte(target, '#'); i >= 0 {
				target = target[:i]
			}
			if target == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(root, filepath.Dir(rel), target)); err != nil {
				t.Errorf("%s links to %q, which does not exist", rel, m[1])
			}
		}
	}
}

// stripCode blanks out fenced code blocks and inline code spans, preserving line
// structure so reported positions stay meaningful.
//
// An unpaired backtick leaves the rest of its line intact. The obvious
// implementation — split on the delimiter, keep the even segments — silently
// drops everything after an odd delimiter, which means a broken link can hide
// behind a stray backtick in the same line.
func stripCode(text string) string {
	var b strings.Builder
	b.Grow(len(text))

	inFence := false
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "```") ||
			strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		b.WriteString(stripInlineCode(line))
	}
	return b.String()
}

// stripInlineCode removes closed inline code spans from one line, longest
// delimiter first, and leaves an unclosed one — and everything after it — as is.
func stripInlineCode(line string) string {
	for _, delim := range []string{"``", "`"} {
		var b strings.Builder
		rest := line
		for {
			open := strings.Index(rest, delim)
			if open < 0 {
				b.WriteString(rest)
				break
			}
			close := strings.Index(rest[open+len(delim):], delim)
			if close < 0 { // unclosed: keep the remainder verbatim
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:open])
			rest = rest[open+len(delim)+close+len(delim):]
		}
		line = b.String()
	}
	return line
}

// No link may point at a decision through the old thematic register plus an
// anchor: those registers no longer exist, and an anchor-shaped reference is the
// shape that silently survives a split.
func TestNoLinkUsesTheOldDecisionAnchors(t *testing.T) {
	root := repoRoot(t)
	stale := regexp.MustCompile(`\]\([^)]*#d\d+[^)]*\)`)

	files, err := MarkdownFiles(root)
	if err != nil {
		t.Fatalf("collecting the markdown files: %v", err)
	}

	var offenders []string
	for _, rel := range files {
		if found := stale.FindAllString(readFile(t, root, rel), -1); found != nil {
			offenders = append(offenders, fmt.Sprintf("%s: %s", rel, strings.Join(found, ", ")))
		}
	}
	if len(offenders) > 0 {
		t.Errorf("links still use a `#d<n>` anchor into a thematic register; one decision is one "+
			"file now, so the link is `decisions/D<n>-<slug>.md`:\n  %s",
			strings.Join(offenders, "\n  "))
	}
}

// A merge or rebase resolved by hand can leave its markers behind in a text
// file that nothing compiles: docs/control-plane.md carried two
// "||||||| parent of" blocks and three copies of a table row through a
// release. A Go file would fail to build; a document fails here.
func TestNoTextFileKeepsConflictMarkers(t *testing.T) {
	root := repoRoot(t)
	marker := regexp.MustCompile(`(?m)^(<<<<<<<|\|\|\|\|\|\|\||>>>>>>>)( |$)`)

	files, err := TextFiles(root)
	if err != nil {
		t.Fatalf("collecting the text files: %v", err)
	}

	var offenders []string
	for _, rel := range files {
		text := readFile(t, root, rel)
		for _, loc := range marker.FindAllStringIndex(text, -1) {
			line := 1 + strings.Count(text[:loc[0]], "\n")
			offenders = append(offenders, fmt.Sprintf("%s:%d", rel, line))
		}
	}
	if len(offenders) > 0 {
		t.Errorf("conflict markers left in the tree; keep the resolved text and drop the rest:\n  %s",
			strings.Join(offenders, "\n  "))
	}
}

// The corpus definitions are load-bearing for four gates, and their failure mode
// is to quietly scan nothing. These assertions are cheap and they are what makes
// "the check is not doing anything" impossible to reach unnoticed.
func TestReferenceCorpusIsSane(t *testing.T) {
	root := repoRoot(t)

	files, err := TextFiles(root)
	if err != nil {
		t.Fatalf("collecting the text files: %v", err)
	}

	index := map[string]bool{}
	for _, f := range files {
		index[f] = true
	}
	for _, want := range []string{
		"AGENTS.md",
		"CONTRIBUTING.md",
		"docs/index.md",
		"docs/decisions/D206-d163-was-a-copied-off-by-one-not-a-missing-record.md",
		"internal/mcpserver/AGENTS.md",
		"internal/provisioning/provisioning.go",
		".claude/skills/cartographer-implement-plan/SKILL.md",
		"test/e2e/scenarios/03_config_opencode.sh",
		"config.example.yaml",
	} {
		if !index[want] {
			t.Errorf("%s is missing from the reference corpus: a gate that does not read it "+
				"cannot report anything about it", want)
		}
	}
	for _, unwanted := range []string{
		"CHANGELOG.md",
		"test/e2e/fixtures/kb-homelab-lite/AGENTS.md",
	} {
		if index[unwanted] {
			t.Errorf("%s is in the reference corpus but must not be: see skipFile/skipDir for why",
				unwanted)
		}
	}
}

// docs/harnesses.md is the ledger the cartographer-audit-clients skill reads as its baseline
// (D292). It has one `## <provider-id>` section per client, so adding a client to
// the registry without a ledger entry — and therefore without anyone ever being
// told to re-align with it — fails here, and so does a section for a client the
// registry no longer has.
func TestHarnessLedgerCoversEveryProvider(t *testing.T) {
	ledger := readFile(t, repoRoot(t), "docs/harnesses.md")

	sections := map[string]bool{}
	for _, line := range strings.Split(ledger, "\n") {
		if id, ok := strings.CutPrefix(line, "## "); ok {
			sections[strings.TrimSpace(id)] = true
		}
	}

	known := map[string]bool{}
	for _, d := range configurator.Providers() {
		id := string(d.Provider)
		known[id] = true
		if !sections[id] {
			t.Errorf("docs/harnesses.md has no `## %s` section: add one (Aligned with, Sources, "+
				"Depends on, Watch items, Probe notes) — write `unknown` where no version was ever recorded", id)
		}
	}
	for id := range sections {
		if !known[id] {
			t.Errorf("docs/harnesses.md has a `## %s` section, but configurator.Providers() has no such provider", id)
		}
	}
}

// ledgerCapabilities parses the fenced `capabilities` block of each provider section of
// docs/harnesses.md: "<scope> <id> <status> [<date> <recipe>]" per line. The key of a cell
// is "<provider> <scope> <id>"; a malformed or repeated line is reported through errf.
func ledgerCapabilities(ledger, probes string, errf func(format string, args ...any)) map[string]string {
	cells := map[string]string{}
	provider, inBlock := "", false
	date := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	for _, line := range strings.Split(ledger, "\n") {
		if id, ok := strings.CutPrefix(line, "## "); ok {
			provider, inBlock = strings.TrimSpace(id), false
			continue
		}
		switch {
		case strings.TrimSpace(line) == "```capabilities":
			inBlock = true
			cells[provider+" block"] = "present"
			continue
		case inBlock && strings.TrimSpace(line) == "```":
			inBlock = false
			continue
		case !inBlock:
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 {
			errf("docs/harnesses.md %s: capability line %q is not `<scope> <id> <status>`", provider, line)
			continue
		}
		switch contract.CapStatus(f[2]) {
		case contract.CapVerified:
			if len(f) != 5 || !date.MatchString(f[3]) {
				errf("docs/harnesses.md %s: verified line %q needs `<YYYY-MM-DD> <probes.md recipe>`", provider, line)
			} else if !strings.Contains(probes, f[4]) {
				errf("docs/harnesses.md %s: verified line %q names recipe %q, which does not appear in probes.md", provider, line, f[4])
			}
		case contract.CapUnverified, contract.CapAbsent:
			if len(f) != 3 {
				errf("docs/harnesses.md %s: capability line %q takes no date or recipe", provider, line)
			}
		default:
			errf("docs/harnesses.md %s: capability line %q has status %q, not verified, unverified or absent", provider, line, f[2])
		}
		key := provider + " " + f[0] + " " + f[1]
		if _, dup := cells[key]; dup {
			errf("docs/harnesses.md %s: capability line %q is repeated", provider, line)
		}
		cells[key] = f[2]
	}
	return cells
}

// A verified line must name a recipe that exists in probes.md and carry a date.
func TestLedgerCapabilitiesRejectsBadVerifiedLines(t *testing.T) {
	const probes = "## Pi\nrecipe pi-agent-delegate: ...\n"
	cases := []struct {
		line    string
		wantErr bool
	}{
		{"global skill verified 2026-11-05 pi-agent-delegate", false},
		{"global skill verified 2026-11-05 no-such-recipe", true},
		{"global skill verified pi-agent-delegate", true},
		{"global skill verified 2026-11 pi-agent-delegate", true},
		{"global skill unverified", false},
	}
	for _, c := range cases {
		var errs []string
		ledger := "## pi\n```capabilities\n" + c.line + "\n```\n"
		ledgerCapabilities(ledger, probes, func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) })
		if (len(errs) > 0) != c.wantErr {
			t.Errorf("line %q: errors %v, want error=%v", c.line, errs, c.wantErr)
		}
	}
}

// The capability table (internal/provisioning/capabilities.go) is data and its ledger is the
// fenced `capabilities` block of each provider section of docs/harnesses.md: a difference in
// either direction, a provider without a block, or a verified cell without a probe date and
// recipe fails here. The table itself is tied to the destination matrix by the provisioning
// tests, so a ledger cell contradicting the matrix cannot match the table.
func TestCapabilityTableMatchesLedger(t *testing.T) {
	cells := ledgerCapabilities(readFile(t, repoRoot(t), "docs/harnesses.md"),
		readFile(t, repoRoot(t), ".claude/skills/cartographer-audit-clients/references/probes.md"), t.Errorf)

	want := map[string]bool{}
	for _, d := range configurator.Providers() {
		if cells[string(d.Provider)+" block"] == "" {
			t.Errorf("docs/harnesses.md `## %s` has no fenced `capabilities` block", d.Provider)
		}
	}
	for _, c := range provisioning.CapabilityCells() {
		key := string(c.Provider) + " " + provisioning.ScopeName(c.Scope) + " " + string(c.ID)
		want[key] = true
		got, ok := cells[key]
		switch {
		case !ok:
			t.Errorf("ledger has no line for %q (table: %s)", key, c.Status)
		case got != string(c.Status):
			t.Errorf("ledger says %q is %s, the table says %s: change both in the same PR", key, got, c.Status)
		}
	}
	for key := range cells {
		if !strings.HasSuffix(key, " block") && !want[key] {
			t.Errorf("ledger line %q matches no cell of the table", key)
		}
	}
}

const (
	lintCatalogueBegin = "<!-- lint:catalogue:begin — generated from internal/lint/registry.go; run `go test ./internal/repodocs -run TestLintCatalogueIsUpToDate -args -update` -->"
	lintCatalogueEnd   = "<!-- lint:catalogue:end -->"
)

// renderLintCatalogue is the table of every registered check (D354). The
// registry is the source of truth, so the table is generated, not maintained.
func renderLintCatalogue() string {
	yes := func(b bool) string {
		if b {
			return "yes"
		}
		return "-"
	}
	var b strings.Builder
	b.WriteString("| Check | Level | Avoidable at write | Fix | Auto-repair safe | On write |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, c := range lint.Checks() {
		fix := "-"
		if len(c.FixKinds) > 0 {
			fix = "`" + strings.Join(c.FixKinds, "`, `") + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s |\n",
			c.Name, c.Level, yes(c.AvoidableAtWrite), fix, yes(c.AutoRepairSafe), yes(c.OnWrite))
	}
	return b.String()
}

const (
	lintObservationsBegin = "<!-- lint:observations:begin — generated from internal/lint/observations.go; run `go test ./internal/repodocs -run TestLintObservationsAreUpToDate -args -update` -->"
	lintObservationsEnd   = "<!-- lint:observations:end -->"
)

// renderLintObservations is the table of every observation (D947): the states
// of a KB that only kb_review lists. Generated, like the catalogue.
func renderLintObservations() string {
	var b strings.Builder
	b.WriteString("| Observation | Category | Whole KB only | Why it is not a problem | The item closes when |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, o := range lint.Observations() {
		whole := "-"
		if o.WholeGraph {
			whole = "yes"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", o.Name, o.Category, whole, o.Why, o.Closes)
	}
	return b.String()
}

// The observation table in docs/lint.md is generated from the list in
// internal/lint/observations.go, and no name in it is also a lint check (D947):
// a state is a problem to fix or an observation to decide, never both.
// AC-rules-on-demand-5: the table holds the instructions_binding_on_demand row.
// AC-personal-sources-6: the table is up to date with the locator_personal row.
func TestLintObservationsAreUpToDate(t *testing.T) {
	root := repoRoot(t)
	checkGeneratedBlock(t, root, "docs/lint.md",
		lintObservationsBegin, lintObservationsEnd, renderLintObservations(),
		"go test ./internal/repodocs -run TestLintObservationsAreUpToDate -args -update")
	for _, o := range lint.Observations() {
		if _, ok := lint.Spec(o.Name); ok {
			t.Errorf("%q is an observation and a lint check", o.Name)
		}
	}
}

// The check catalogue in docs/lint.md is generated from the registry, so
// a registered check cannot be missing from it and a name in it cannot be
// unregistered (D354). The second half re-reads the table the way a person
// would, so a hand edit that survives -update by accident still fails.
func TestLintCatalogueIsUpToDate(t *testing.T) {
	root := repoRoot(t)
	checkGeneratedBlock(t, root, "docs/lint.md",
		lintCatalogueBegin, lintCatalogueEnd, renderLintCatalogue(),
		"go test ./internal/repodocs -run TestLintCatalogueIsUpToDate -args -update")

	body, err := BlockBody(readFile(t, root, "docs/lint.md"), lintCatalogueBegin, lintCatalogueEnd)
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		if cells := strings.Split(line, "|"); len(cells) > 2 && strings.HasPrefix(strings.TrimSpace(cells[1]), "`") {
			documented[strings.Trim(strings.TrimSpace(cells[1]), "`")] = true
		}
	}
	for _, c := range lint.Checks() {
		if !documented[c.Name] {
			t.Errorf("check %q is registered but not in the docs/lint.md catalogue", c.Name)
		}
		delete(documented, c.Name)
	}
	for name := range documented {
		t.Errorf("docs/lint.md catalogue lists %q, which is not registered", name)
	}
}

// unavoidableTableLead opens the docs/lint.md table of the checks no
// write can avoid, one row per reason.
const unavoidableTableLead = "these are the checks it is false for, grouped by why no write can avoid them:"

// AvoidableAtWrite defaults to false, which the write gate reads as "no write
// could avoid this". A check is only false on purpose when the table says why
// (D907), so a new check left unclassified fails here until it is classified:
// true in the registry, or a row with its reason.
func TestUnavoidableChecksSayWhy(t *testing.T) {
	doc := readFile(t, repoRoot(t), "docs/lint.md")
	i := strings.Index(doc, unavoidableTableLead)
	if i < 0 {
		t.Fatalf("docs/lint.md: the table of unavoidable checks (%q) is missing", unavoidableTableLead)
	}
	documented := map[string]bool{}
	for _, line := range strings.Split(doc[i+len(unavoidableTableLead):], "\n")[1:] {
		if !strings.HasPrefix(line, "|") {
			if len(documented) > 0 || strings.TrimSpace(line) != "" {
				break
			}
			continue
		}
		if cells := strings.Split(line, "|"); len(cells) > 3 {
			for _, m := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(cells[2], -1) {
				documented[m[1]] = true
			}
		}
	}
	for _, c := range lint.Checks() {
		if !c.AvoidableAtWrite && !documented[c.Name] {
			t.Errorf("check %q is not AvoidableAtWrite and the docs/lint.md table does not say why no write can avoid it", c.Name)
		}
	}
	for name := range documented {
		c, ok := lint.Spec(name)
		switch {
		case !ok:
			t.Errorf("the docs/lint.md table of unavoidable checks lists %q, which is not registered", name)
		case c.AvoidableAtWrite:
			t.Errorf("the docs/lint.md table lists %q as unavoidable, but the registry marks it AvoidableAtWrite", name)
		}
	}
}

// The fixture packages are test support (D812): a production file importing one
// would ship test scaffolding in the binary, and kbtest reaches for t.Fatalf on
// a failure no caller could handle.
func TestProductionCodeDoesNotImportTestSupport(t *testing.T) {
	root := repoRoot(t)
	files, err := TextFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	const module = "github.com/BeppeTemp/cartographer/"
	support := map[string]bool{module + "internal/kbtest": true, module + "internal/testtree": true}
	fset := token.NewFileSet()
	for _, rel := range files {
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") ||
			strings.HasPrefix(rel, "internal/kbtest/") || strings.HasPrefix(rel, "internal/testtree/") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parsing %s: %v", rel, err)
			continue
		}
		for _, imp := range f.Imports {
			if path := strings.Trim(imp.Path.Value, `"`); support[path] {
				t.Errorf("%s imports %s: test-support packages are for _test.go files only", rel, path)
			}
		}
	}
}

// decisionRef reads a number of any length: most records are numbered above 999,
// and a pattern capped at three digits let every one of their citations go
// unchecked. Pending ids and tokens that merely contain a D are not citations.
func TestCitedDecisionsReadsEveryLength(t *testing.T) {
	root := t.TempDir()
	ids := []int{7, 999, 1000, 12345, 2040}
	body := fmt.Sprintf("D%d D%d D%d D%d (D%d).\n", ids[0], ids[1], ids[2], ids[3], ids[4]) +
		"pending D-new-some-slug is not a number; nor is AD1234, D12x or a hex ad1234D5.\n"
	if err := os.WriteFile(filepath.Join(root, "a.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cited, err := CitedDecisions(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cited) != 5 {
		t.Errorf("want exactly %v, got %v", ids, cited)
	}
	for _, n := range ids {
		if len(cited[n]) != 1 {
			t.Errorf("D%d not read: %v", n, cited)
		}
	}
}
