package repodocs

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The role bodies of the repository's subagents live only in `.claude/agents/`
// (D2323). What matters in a body's frontmatter is that each one pins a
// Claude model, so a coordinator never hands a mandate to whatever the session
// default is, and that the reviewers, the readers and the auditors cannot edit.
var claudeModelID = regexp.MustCompile(`^claude-[a-z]+-\d+-\d+$`)

// readOnlyAgents are the agents that must not change the working copy.
var readOnlyAgents = map[string]bool{
	"cartographer-contract-reviewer": true,
	"cartographer-docs-auditor":      true,
	"cartographer-investigator":      true,
	"cartographer-plan-writer":       true,
	"cartographer-security-reviewer": true,
	"cartographer-source-reader":     true,
}

// The agents that write code carry an explicit list too: an agent without one
// gets every tool, the skill listing and the MCP tools, and starts each turn
// ~22k tokens heavier (38k against 16k, measured on Claude Code 2.1.347). They
// read their skill as a file, so they need no Skill tool; Monitor and TaskStop
// cover their background commands.
const writerTools = "Read, Edit, Write, Bash, Grep, Glob, Monitor, TaskStop"

var writerAgents = map[string]bool{
	"cartographer-advisory-fixer":   true,
	"cartographer-fix-implementer":  true,
	"cartographer-live-implementer": true,
	"cartographer-plan-implementer": true,
}

func TestClaudeSubagentsPinAModelAndReadOnlyOnesCannotEdit(t *testing.T) {
	root := repoRoot(t)
	mds, err := filepath.Glob(filepath.Join(root, ".claude", "agents", "*.md"))
	if err != nil || len(mds) == 0 {
		t.Fatalf("no .claude/agents/*.md: the check is not doing anything (%v)", err)
	}
	seen := map[string]bool{}
	for _, md := range mds {
		name := strings.TrimSuffix(filepath.Base(md), ".md")
		seen[name] = true
		raw, err := os.ReadFile(md)
		if err != nil {
			t.Error(err)
			continue
		}
		parts := strings.SplitN(string(raw), "---\n", 3)
		if len(parts) != 3 || parts[0] != "" {
			t.Errorf(".claude/agents/%s.md: no frontmatter", name)
			continue
		}
		var fm struct {
			Name  string `yaml:"name"`
			Model string `yaml:"model"`
			Tools string `yaml:"tools"`
		}
		if err := yaml.Unmarshal([]byte(parts[1]), &fm); err != nil {
			t.Errorf(".claude/agents/%s.md: the frontmatter is not valid YAML: %v", name, err)
			continue
		}
		if fm.Name != name {
			t.Errorf(".claude/agents/%s.md: `name` is %q, want the file name", name, fm.Name)
		}
		if !claudeModelID.MatchString(fm.Model) {
			t.Errorf(".claude/agents/%s.md: `model` is %q, want a pinned `claude-<family>-<major>-<minor>` id", name, fm.Model)
		}
		if readOnlyAgents[name] && fm.Tools != "Read, Grep, Glob, Bash" {
			t.Errorf(".claude/agents/%s.md: `tools` is %q, want `Read, Grep, Glob, Bash` (no Edit, no Write)", name, fm.Tools)
		}
		if writerAgents[name] && fm.Tools != writerTools {
			t.Errorf(".claude/agents/%s.md: `tools` is %q, want `%s`: without a list Claude Code loads every tool, the skill listing and the MCP tools, ~22k tokens re-read on every turn of the agent", name, fm.Tools, writerTools)
		}
		if !readOnlyAgents[name] && !writerAgents[name] && fm.Tools == "" {
			t.Errorf(".claude/agents/%s.md: no `tools`: an agent without a list loads every tool; give it one and add it to readOnlyAgents or writerAgents", name)
		}
	}
	for name := range writerAgents {
		if !seen[name] {
			t.Errorf(".claude/agents/%s.md is missing", name)
		}
	}
	for name := range readOnlyAgents {
		if !seen[name] {
			t.Errorf(".claude/agents/%s.md is missing", name)
		}
	}
}

// AC-P7-2: an implementer never runs the hosted check; the coordinator starts
// one on the tip beside the review (D-new-fast-review-loop).
func TestImplementerAgentsNeverRunCheckHosted(t *testing.T) {
	root := repoRoot(t)
	for _, name := range []string{"cartographer-plan-implementer", "cartographer-fix-implementer", "cartographer-live-implementer"} {
		raw, err := os.ReadFile(filepath.Join(root, ".claude", "agents", name+".md"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if !strings.Contains(strings.ToLower(text), "never `make check-hosted`") {
			t.Errorf(".claude/agents/%s.md: it must say the implementer never runs `make check-hosted`", name)
		}
		// Whatever is left once the "never" sentence and the description of what
		// the Windows leg runs are removed must not name the hosted check at all.
		rest := regexp.MustCompile("(?i)never `make check-hosted`").ReplaceAllString(text, "")
		rest = strings.ReplaceAll(rest, "the Windows leg of `make check-hosted` runs the test", "")
		if strings.Contains(rest, "check-hosted") {
			t.Errorf(".claude/agents/%s.md: `check-hosted` appears outside the \"never\" sentence: an implementer is not told to run it", name)
		}
	}
}

// Anyone can comment on a public issue, and anyone can write its body: an
// agent definition or skill that reads an issue's or a PR's text through `gh`
// must keep only the maintainer associations, or a stranger's text reaches the
// agent as the maintainer's decision. A read of non-text fields only (state,
// labels, the author association itself) is free.
func TestGhIssueCommentReadsFilterByAuthorAssociation(t *testing.T) {
	root := repoRoot(t)
	var files []string
	for _, pat := range []string{
		filepath.Join(".claude", "agents", "*.md"),
		filepath.Join(".claude", "skills", "*", "SKILL.md"),
		filepath.Join(".claude", "skills", "*", "references", "*.md"),
	} {
		m, _ := filepath.Glob(filepath.Join(root, pat))
		files = append(files, m...)
	}
	if len(files) == 0 {
		t.Fatal("no agent definition or skill found")
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range unguardedGhReads(string(raw)) {
			t.Errorf("%s: `%s` reads issue or PR text without a select on the OWNER, MEMBER and COLLABORATOR association (IN(...)) that guards .body", f, m)
		}
	}
}

// ghReadCommands returns every `gh issue view`, `gh pr view` and `gh api`
// command of a Markdown file as one line: the inline code spans (wrapped over
// lines or not) and the commands of fenced blocks (backslash continuations
// joined).
func ghReadCommands(md string) []string {
	start := regexp.MustCompile(`gh (?:issue view|pr view|api)\b`)
	var out []string
	var prose []string
	flush := func() {
		text := strings.Join(prose, " ")
		prose = nil
		for _, sp := range regexp.MustCompile("`([^`]*)`").FindAllStringSubmatch(text, -1) {
			if loc := start.FindStringIndex(sp[1]); loc != nil {
				out = append(out, strings.Join(strings.Fields(sp[1][loc[0]:]), " "))
			}
		}
	}
	lines := strings.Split(md, "\n")
	fence := ""
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			if fence == "" {
				fence = t[:3]
			} else if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		if fence != "" {
			for i+1 < len(lines) && (strings.HasSuffix(l, "\\") || strings.HasSuffix(strings.TrimSpace(l), "|")) {
				i++
				l = strings.TrimSuffix(l, "\\") + " " + lines[i]
			}
			if loc := start.FindStringIndex(l); loc != nil {
				out = append(out, strings.Join(strings.Fields(l[loc[0]:]), " "))
			}
			continue
		}
		if strings.TrimSpace(l) == "" {
			flush()
			continue
		}
		prose = append(prose, l)
	}
	flush()
	return out
}

func TestGhReadCommandsFindsWrappedAndFenced(t *testing.T) {
	md := "text `gh issue view 1\n--json comments` more\n\n```sh\ngh api graphql \\\n  -f q=x\n```\n"
	got := ghReadCommands(md)
	if len(got) != 2 || got[0] != "gh issue view 1 --json comments" || got[1] != "gh api graphql -f q=x" {
		t.Fatalf("got %q", got)
	}
}

// The workflows open their `bug` and `ci-red` issues as github-actions[bot],
// which GitHub reports as a Bot with the association CONTRIBUTOR (checked on a
// real one), so the association filter alone would drop the body of every such
// issue: an agent that reads an issue's body keeps the bot's by its login.
func TestIssueBodyReadKeepsTheWorkflowBot(t *testing.T) {
	root := repoRoot(t)
	for _, name := range []string{"cartographer-fix-implementer.md", "cartographer-plan-writer.md"} {
		raw, err := os.ReadFile(filepath.Join(root, ".claude", "agents", name))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range ghReadCommands(string(raw)) {
			if strings.HasPrefix(m, "gh api") && strings.Contains(m, "author_association") && strings.Contains(m, ".body") {
				found = true
				if !strings.Contains(m, `.user.login == "github-actions[bot]"`) {
					t.Errorf("%s: the issue body read %q does not keep the body of github-actions[bot]", name, m)
				}
			}
		}
		if !found {
			t.Errorf("%s: no issue body read through gh api found", name)
		}
	}
}

func TestWorkflowBotAssociationIsNotInTheGuard(t *testing.T) {
	if strings.Contains(inList, workflowBotAssociation) {
		t.Fatalf("the guard list admits %s: the login exemption would be moot", workflowBotAssociation)
	}
}

func TestGhReadGuardRejectsWeakForms(t *testing.T) {
	const sel = `select(.author_association | IN("OWNER","MEMBER","COLLABORATOR")) | .body`
	bad := []string{
		"`gh api -H X repos/o/r/issues/1`",
		"`gh api --paginate repos/o/r/issues/1/comments`",
		"`gh api repos/o/r/issues`",
		"`gh api repos/o/r/pulls?state=all`",
		"`gh api repos/o/r/issues/1 --jq '.comments[].body, (.x | select(.author_association | IN(\"OWNER\",\"MEMBER\",\"COLLABORATOR\")) | .body)'`",
		"`gh api repos/o/r/issues/1 --jq 'select(true or (.author_association | IN(\"OWNER\",\"MEMBER\",\"COLLABORATOR\"))) | .body'`",
		"~~~sh\ngh issue view 1 --json body\n~~~\n",
		"```sh\ngh issue view 1 --json comments --jq '.comments[]' |\n  jq .body\n```\n",
		"```sh\ngh pr view 1 \\\n --json reviews\n```\n",
	}
	for _, md := range bad {
		if len(unguardedGhReads(md)) == 0 {
			t.Errorf("not rejected: %q", md)
		}
	}
	good := []string{
		"`gh api -H X repos/o/r/issues/1 --jq '.comments[] | " + sel + "'`",
		"~~~sh\ngh issue view 1 --json comments --jq '.comments[] |\n " + sel + "'\n~~~\n",
		"`gh api repos/o/r/issues/1 --jq '.title, (select(.user.login == \"github-actions[bot]\" or (.author_association | IN(\"OWNER\",\"MEMBER\",\"COLLABORATOR\"))) | .body)'`",
	}
	for _, md := range good {
		if g := unguardedGhReads(md); len(g) != 0 {
			t.Errorf("rejected %q: %q", md, g)
		}
	}
}

var apiText = regexp.MustCompile(`^gh api\b.*(?:\bgraphql\b|/(?:issues|pulls)(?:[/?\s'"]|$))`)

// A select on the maintainer associations that is followed by `.body`: the
// `IN(` form, the three associations and the body behind the guard (the bot
// the workflows run as, github-actions[bot], is the one allowed addition).
const inList = `IN\(\s*"OWNER"\s*,\s*"MEMBER"\s*,\s*"COLLABORATOR"\s*\)`
const field = `\.(?:authorAssociation|author_association)\s*\|\s*`

var assoc = regexp.MustCompile(`select\(\s*` + field + inList + `\s*\)\s*\|\s*\.body\b|` +
	`select\(\s*\.user\.login\s*==\s*"github-actions\[bot\]"\s*or\s*\(\s*` + field + inList + `\s*\)\s*\)\s*\|\s*\.body\b`)
var bodyRead = regexp.MustCompile(`\.body\b`)

// workflowBotAssociation is what GitHub reports for github-actions[bot], the
// author of the workflows' `bug` and `ci-red` issues (checked on a real one;
// a unit test cannot read it live). It is not in the guard's list, so the bot
// must be kept by its login: the test below pins that the list excludes it.
const workflowBotAssociation = "CONTRIBUTOR"

var readsText = func(m string) bool {
	if strings.HasPrefix(m, "gh api") {
		if !apiText.MatchString(m) {
			return false
		}
		if strings.HasPrefix(m, "gh api graphql") {
			return true
		}
		// `--jq .author_association`: a non-text field, no select needed.
		if strings.Contains(m, "--jq") && !strings.Contains(m, "body") && !strings.Contains(m, "/comments") {
			return false
		}
		return true
	}
	i := strings.Index(m, "--json")
	if i < 0 {
		return true // a bare `gh issue view` prints the body
	}
	fields := m[i:]
	for _, w := range []string{"body", "comments", "reviews", "latestReviews"} {
		if strings.Contains(fields, w) {
			return true
		}
	}
	return false
}

// unguardedGhReads returns the gh commands of a Markdown file that read issue
// or PR text without the association guard.
func unguardedGhReads(md string) []string {
	var out []string
	for _, m := range ghReadCommands(md) {
		// Every `.body` must sit behind a guarded select: one guarded select
		// elsewhere in the command does not cover an unguarded read.
		if readsText(m) && (!assoc.MatchString(m) || bodyRead.MatchString(assoc.ReplaceAllString(m, ""))) {
			out = append(out, m)
		}
	}
	return out
}
