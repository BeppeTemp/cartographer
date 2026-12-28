package lint

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/skill"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
	"github.com/BeppeTemp/cartographer/internal/sops"
)

// Artifact checks (D316): lint covers what a KB ships next to its concepts —
// skills, agents, instructions.md — and the junk files committed with them,
// not only the concepts and hooks. Every check here is deterministic: the
// artifact is already in the KB, and the fix is its author's.

// Options carries the inputs lint cannot read from the KB itself.
type Options struct {
	// CrossKBRoots maps sibling KB names to their absolute roots. Populated
	// by the server when it mounts more than one KB (kb.KB.SiblingRoots); nil
	// for a single-KB server. checkCrossKBPaths uses it to detect hard-coded
	// cross-KB references in artifacts.
	CrossKBRoots map[string]string
}

// missingInstructionsThreshold is the concept count above which a KB with no
// instructions.md is reported: below it sit the demo and freshly-created KBs,
// for which the generated routing sentence is enough. Not configurable.
const missingInstructionsThreshold = 10

// artifactMaxScanBytes bounds the text read from one artifact file: a skill
// may ship a large data file, and a lint pass must not read it into memory.
const artifactMaxScanBytes = 1 << 20

// legacyToolNameRe matches a pre-D288 prefixed tool name ("kb_a__search"): the
// double underscore was the separator, and no current tool name contains one,
// so a single-segment name with an underscore ("concept_read") never matches.
var legacyToolNameRe = regexp.MustCompile(`\b[a-z][a-z0-9_]*__[a-z_]+\b`)

// mcpToolNameRe matches a whole mcp__<server>__<tool> token: how Claude Code
// and Codex name any MCP server's tool, Cartographer's included. A server or
// tool name may carry hyphens, dots, digits and capitals
// (mcp__claude-in-chrome__navigate), where legacyToolNameRe stops: the token
// is blanked before that scan, else its tail ("chrome__navigate") reads as a
// pre-D288 prefixed name.
var mcpToolNameRe = regexp.MustCompile(`\bmcp__[A-Za-z0-9_.-]+`)

// legacyToolNameExts are the files scanned for legacy tool names: prose and
// scripts an agent reads or runs. Stylesheets and markup are left out because
// a BEM class ("artifacts__list") has exactly the same shape.
var legacyToolNameExts = map[string]bool{
	".md": true, ".txt": true, ".sh": true, ".bash": true, ".zsh": true, ".ps1": true,
	".py": true, ".json": true, ".yaml": true, ".yml": true, ".toml": true,
}

// gitMutationRe matches a git subcommand that writes to a clone. clone, log,
// status and diff are reads and stay silent.
var gitMutationRe = regexp.MustCompile(`\bgit\s+(add|commit|push|pull|merge|rebase|reset|checkout|stash)\b`)

// skillRefRe matches a KB-relative path a skill's code may run or read.
var skillRefRe = regexp.MustCompile(`(?:tools|scripts|skills)/[A-Za-z0-9_.\-/]+`)

// mcpMethods are the MCP JSON-RPC methods skillRefRe would read as a path: a
// skill about an MCP server names them ("do not re-read `tools/list`"), and
// they are protocol, not files.
var mcpMethods = map[string]bool{"tools/list": true, "tools/call": true}

// sopsCommandRe finds a sops invocation; the rest of its pipeline is read by
// hand, because RE2 has no negative lookahead for "without --output-type json".
var sopsCommandRe = regexp.MustCompile(`\bsops\b`)

// sopsDecryptRe tells a decrypting sops call from any other subcommand.
var sopsDecryptRe = regexp.MustCompile(`(?:^|\s)(?:decrypt|-d|--decrypt)(?:\s|$)`)

// sopsJSONOutRe is the flag that makes sops emit JSON.
var sopsJSONOutRe = regexp.MustCompile(`--output-type[=\s]+json\b`)

// jsonConsumerRe is a pipeline stage that only reads JSON.
var jsonConsumerRe = regexp.MustCompile(`^\s*(?:jq\b|python3?\s.*json\.load)`)

// sopsValueFlags are the sops flags that take a value, so the token after
// them is not the file being decrypted.
var sopsValueFlags = map[string]bool{
	"--output-type": true, "--input-type": true, "--extract": true, "--config": true,
}

// kbInstructions is what lint reads from instructions.md's frontmatter.
type kbInstructions struct {
	exists      bool
	perimeter   string
	legacyPaths []legacyPath // longest prefix first
	// legacyAccept: the frontmatter still carries lint_accept (D332), which
	// D907 removed; contract_legacy_key reports it and the repair drops it.
	legacyAccept bool
}

// legacyPath is one declared prefix rewrite (WP13).
type legacyPath struct{ from, to string }

// readInstructions reads instructions.md once per lint run. A missing file, or
// one with no frontmatter, declares nothing.
func readInstructions(k *kb.KB) kbInstructions {
	data, ok := readKBArtifactFile(k, "instructions.md")
	if !ok {
		return kbInstructions{}
	}
	out := kbInstructions{exists: true}
	fmRaw, _, hasFM := okf.SplitFrontmatter(string(data))
	if !hasFM {
		return out
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil || fm == nil {
		return out
	}
	if v, ok := fm.Get("perimeter"); ok {
		if s, ok := v.(string); ok {
			out.perimeter = strings.TrimSpace(s)
		}
	}
	if v, ok := fm.Get("legacy_paths"); ok {
		if b, ok := v.(okf.Block); ok {
			out.legacyPaths = parseLegacyPaths(string(b))
		}
	}
	_, out.legacyAccept = fm.Get("lint_accept")
	return out
}

// parseLegacyPaths reads the indented `"old/": "new/"` lines of the
// legacy_paths mapping. The order is longest prefix first, so "wiki/ops/"
// is rewritten before "wiki/" could claim the same text.
func parseLegacyPaths(block string) []legacyPath {
	var out []legacyPath
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, rest, ok := splitYAMLKey(line)
		if !ok || key == "" {
			continue
		}
		out = append(out, legacyPath{from: key, to: unquote(strings.TrimSpace(rest))})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i].from) != len(out[j].from) {
			return len(out[i].from) > len(out[j].from)
		}
		return out[i].from < out[j].from
	})
	return out
}

// splitYAMLKey splits `key: value`, honouring a quoted key that contains a
// colon or a slash.
func splitYAMLKey(line string) (key, value string, ok bool) {
	if line[0] == '"' || line[0] == '\'' {
		end := strings.IndexByte(line[1:], line[0])
		if end < 0 {
			return "", "", false
		}
		key = line[1 : end+1]
		rest := strings.TrimSpace(line[end+2:])
		if !strings.HasPrefix(rest, ":") {
			return "", "", false
		}
		return key, rest[1:], true
	}
	i := strings.Index(line, ":")
	if i < 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:i]), line[i+1:], true
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// artifactText is one text file of a KB-root artifact, KB-root-relative.
type artifactText struct {
	rel     string
	content string
}

// checkArtifacts runs every artifact check of an unscoped lint. The caller
// loads the skills once (loadSkills) and they are handed to each check that
// needs them: LoadAllSkills walks the filesystem.
func checkArtifacts(k *kb.KB, opts Options, instr kbInstructions, conceptCount int, hasSecretsDir bool, skills []skill.Skill, missing []string) []Finding {
	files, _ := artifactTextFiles(k)

	var findings []Finding
	findings = append(findings, checkSkills(skills, missing)...)
	findings = append(findings, checkLegacySkillNames(k)...)
	findings = append(findings, checkLegacyToolNames(files, mountedKBNames(k, opts))...)
	findings = append(findings, checkSkillInternalRefs(k, skills)...)
	findings = append(findings, checkInstructions(instr, conceptCount)...)
	findings = append(findings, checkSkillGitCommands(skills)...)
	for _, s := range skills {
		findings = append(findings, sopsFindings(s.Body, skillFile(s), k.Root, hasSecretsDir)...)
	}
	findings = append(findings, checkCrossKBPaths(files, opts.CrossKBRoots)...)
	findings = append(findings, checkRequires(k, files)...)
	findings = append(findings, checkDegradedNameCollision(k)...)
	findings = append(findings, checkSkillMissingPerimeter(skills, instr.perimeter)...)
	findings = append(findings, checkArtifactPrefix(k, skills)...)
	if instr.legacyAccept {
		findings = append(findings, legacyAcceptFinding())
	}
	for i := range findings {
		if findings[i].Path != "" {
			findings[i].Artifact = true
		}
	}
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Check < findings[j].Check
	})
	return findings
}

// legacyAcceptFinding reports the lint_accept key of instructions.md, removed
// in D907 with every other way to switch a check off: the repair drops it.
func legacyAcceptFinding() Finding {
	return newFinding("contract_legacy_key", Finding{
		Path:    "instructions.md",
		Message: "lint_accept was removed (D907): no setting switches a check off, so the key does nothing — the repair drops it; fix the artifact each entry named instead",
		Fix:     &Fix{Kind: FixRewriteContract, Field: "lint_accept"},
	})
}

func skillFile(s skill.Skill) string { return s.DirPath + "/SKILL.md" }

// loadSkillsCalls counts the loads, for the test that pins one per lint run.
var loadSkillsCalls atomic.Int64

// loadSkills returns the KB's loadable skills and the skill directories that
// have no SKILL.md, KB-root-relative. A KB with no skills/ has neither.
func loadSkills(k *kb.KB) (skills []skill.Skill, missing []string) {
	loadSkillsCalls.Add(1)
	entries, err := os.ReadDir(filepath.Join(k.Root, "skills"))
	if err != nil {
		return nil, nil
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || kb.IsJunkPath(e.Name()+"/x") {
			continue
		}
		if _, statErr := os.Stat(filepath.Join(k.Root, "skills", e.Name(), "SKILL.md")); statErr != nil {
			missing = append(missing, "skills/"+e.Name())
		}
	}
	skills, _ = skill.LoadAllSkills(k.Root) // the errors are the missing SKILL.md above
	return skills, missing
}

// checkLegacySkillNames reports a KB copy of a bundled skill under the name it
// had before D958 (kb-create, now cartographer-kb-create). Left alone the copy
// and the bundled skill reach the same agent twice under two names, with
// instructions that drift apart; the repair moves the copy to the new name.
func checkLegacySkillNames(k *kb.KB) []Finding {
	entries, err := os.ReadDir(filepath.Join(k.Root, "skills"))
	if err != nil {
		return nil
	}
	var findings []Finding
	for _, e := range entries {
		current, ok := skillbundle.Renamed(e.Name())
		if !ok || !e.IsDir() {
			continue
		}
		msg := fmt.Sprintf("skill %q was renamed %q (D958): the KB copy reaches agents next to the bundled skill under a second name — the repair moves it to the new name", e.Name(), current)
		if _, err := os.Lstat(filepath.Join(k.Root, "skills", current)); err == nil {
			msg = fmt.Sprintf("skill %q was renamed %q (D958) and the KB holds both copies: merge them by hand, the repair leaves both untouched", e.Name(), current)
		}
		findings = append(findings, newFinding("legacy_skill_name", Finding{
			Path:    "skills/" + e.Name(),
			Message: msg,
			Fix:     &Fix{Kind: FixMoveSkill, Field: "skills/" + e.Name(), To: "skills/" + current},
		}))
	}
	return findings
}

// checkSkills surfaces skill.Validate in lint (WP1), the same way checkHooks
// surfaces ValidateHookJSON: errors as skill_invalid, warnings as
// skill_warning.
func checkSkills(skills []skill.Skill, missing []string) []Finding {
	var findings []Finding
	for _, dir := range missing {
		findings = append(findings, newFinding("skill_invalid", Finding{
			Path:    dir,
			Message: fmt.Sprintf("skill directory %s has no SKILL.md: no client can catalogue it", dir),
		}))
	}
	for i := range skills {
		s := &skills[i]
		for _, issue := range skill.Validate(s) {
			check := "skill_invalid"
			if issue.Warning {
				check = "skill_warning"
			}
			findings = append(findings, newFinding(check, Finding{Path: skillFile(*s), Message: issue.Message}))
		}
	}
	return findings
}

// ArtifactFile is one text file of a KB-root artifact, KB-root-relative.
type ArtifactFile struct {
	Path    string
	Content string
}

// ArtifactTextFiles is the one list of artifact text files (skills/**,
// agents/*.md, instructions.md) that the lint scans and that concept_move
// scans for mentions of a moved ID, sorted by path.
func ArtifactTextFiles(k *kb.KB) []ArtifactFile {
	out, _ := ArtifactTextFilesErr(k)
	return out
}

// ArtifactTextFilesErr is ArtifactTextFiles that also reports a scan which did
// not finish (a directory that could not be read, other than one that does not
// exist): the files returned are the ones it reached, so a caller that must not
// read a partial list as a complete one (mentions, moved_id_cited) checks it.
func ArtifactTextFilesErr(k *kb.KB) ([]ArtifactFile, error) {
	files, err := artifactTextFiles(k)
	out := make([]ArtifactFile, len(files))
	for i, f := range files {
		out[i] = ArtifactFile{Path: f.rel, Content: f.content}
	}
	return out, err
}

// artifactTextFiles reads the text files of skills/**, agents/*.md and
// instructions.md. Symlinks, junk, binaries and oversized files are skipped.
func artifactTextFiles(k *kb.KB) ([]artifactText, error) {
	var out []artifactText
	var walkErr error // the first read failure; a missing directory is not one
	read := func(rel string) {
		abs := filepath.Join(k.Root, filepath.FromSlash(rel))
		fi, err := os.Lstat(abs)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > artifactMaxScanBytes {
			return
		}
		data, err := os.ReadFile(abs)
		if err != nil || !utf8.Valid(data) {
			return
		}
		out = append(out, artifactText{rel: rel, content: string(data)})
	}
	_ = filepath.WalkDir(filepath.Join(k.Root, "skills"), func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			if walkErr == nil && !errors.Is(err, fs.ErrNotExist) {
				walkErr = err
			}
			return nil
		}
		rel, relErr := filepath.Rel(k.Root, abs)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if kb.IsJunkPath(rel+"/x") || (strings.HasPrefix(d.Name(), ".") && rel != "skills") {
				return filepath.SkipDir
			}
			return nil
		}
		if !kb.IsJunkPath(rel) {
			read(rel)
		}
		return nil
	})
	if entries, err := os.ReadDir(filepath.Join(k.Root, "agents")); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
				read("agents/" + e.Name())
			}
		}
	} else if walkErr == nil && !errors.Is(err, fs.ErrNotExist) {
		walkErr = err
	}
	read("instructions.md")
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out, walkErr
}

// mountedKBNames is every KB name this server mounts: the KB itself and its
// siblings.
func mountedKBNames(k *kb.KB, opts Options) []string {
	var names []string
	if k.AuthName != "" {
		names = append(names, k.AuthName)
	}
	for n := range opts.CrossKBRoots {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// checkLegacyToolNames reports every distinct pre-D288 prefixed tool name in
// an artifact file (WP2). The fix strips the prefix; the message names the KB
// the prefix most likely meant — the mounted KB whose name, "-" read as "_",
// equals it — because the call also needs kb: "<name>", which a mechanical
// fix must not invent.
func checkLegacyToolNames(files []artifactText, kbNames []string) []Finding {
	var findings []Finding
	for _, f := range files {
		if !legacyToolNameExts[strings.ToLower(filepath.Ext(f.rel))] {
			continue
		}
		seen := map[string]bool{}
		// mcp__<server>__<tool> is a client's current name for an MCP tool
		// (mcp__homeassistant__ha_get_state), not a Cartographer prefix:
		// stripping any part of it would break every agent that lists it.
		content := mcpToolNameRe.ReplaceAllStringFunc(f.content, func(t string) string {
			return strings.Repeat(" ", len(t))
		})
		for _, m := range legacyToolNameRe.FindAllString(content, -1) {
			if seen[m] {
				continue
			}
			seen[m] = true
			prefix, bare, _ := strings.Cut(m, "__")
			kbArg := "the `kb` argument"
			for _, n := range kbNames {
				if strings.ReplaceAll(n, "-", "_") == prefix {
					kbArg = fmt.Sprintf("kb: %q", n)
					break
				}
			}
			findings = append(findings, newFinding("legacy_tool_name", Finding{
				Path:    f.rel,
				Message: fmt.Sprintf("references pre-D288 prefixed tool name %q; the prefix no longer exists — use the bare tool name with %s", m, kbArg),
				Fix:     &Fix{Kind: FixStripToolPrefix, Field: m, To: bare},
			}))
		}
	}
	return findings
}

// codeSpans returns the text of every fenced code block and every inline code
// span of a Markdown body: the places a skill shows a command to run. Prose is
// left out on purpose — scanning it for paths and commands produced too many
// false positives.
func codeSpans(body string) []string {
	var spans []string
	var fence []string
	inFence := false
	lines := strings.Split(body, "\n")
	kinds := kb.FenceKinds(body)
	for i, line := range lines {
		switch kinds[i] {
		case kb.LineFenceOpen:
			fence, inFence = nil, true
		case kb.LineFenceBody:
			fence = append(fence, line)
		case kb.LineFenceClose:
			spans = append(spans, strings.Join(fence, "\n"))
			fence, inFence = nil, false
		default:
			spans = append(spans, inlineCode(line)...)
		}
	}
	if inFence {
		spans = append(spans, strings.Join(fence, "\n"))
	}
	return spans
}

// inlineCode returns the inline code spans of one line.
func inlineCode(line string) []string {
	var out []string
	for {
		start := strings.IndexByte(line, '`')
		if start < 0 {
			return out
		}
		n := 1
		for start+n < len(line) && line[start+n] == '`' {
			n++
		}
		delim := line[start : start+n]
		rest := line[start+n:]
		end := strings.Index(rest, delim)
		if end < 0 {
			return out
		}
		out = append(out, rest[:end])
		line = rest[end+n:]
	}
}

// checkSkillInternalRefs reports a path in a skill's code that exists neither
// under the KB root nor under the skill's own directory (WP3): a script a
// skill tells the agent to run and that is not there.
func checkSkillInternalRefs(k *kb.KB, skills []skill.Skill) []Finding {
	var findings []Finding
	for _, s := range skills {
		seen := map[string]bool{}
		for _, span := range codeSpans(s.Body) {
			for _, idx := range skillRefRe.FindAllStringIndex(span, -1) {
				// A match inside a longer path (/opt/tools/x, ./x/scripts/y)
				// names something else.
				if idx[0] > 0 && strings.ContainsAny(span[idx[0]-1:idx[0]], "/.~$-_") {
					continue
				}
				ref := strings.TrimRight(span[idx[0]:idx[1]], ".,:;")
				if seen[ref] || strings.HasSuffix(ref, "/") || mcpMethods[ref] {
					continue
				}
				seen[ref] = true
				if refExists(k.Root, ref) || refExists(filepath.Join(k.Root, filepath.FromSlash(s.DirPath)), ref) {
					continue
				}
				findings = append(findings, newFinding("skill_broken_ref", Finding{
					Path:    skillFile(s),
					Message: fmt.Sprintf("references %s, which exists neither under the KB root nor in the skill's directory", ref),
				}))
			}
		}
	}
	return findings
}

func refExists(base, ref string) bool {
	local := filepath.FromSlash(ref)
	if !filepath.IsLocal(local) {
		return true // not a KB path: nothing to say about it
	}
	_, err := os.Stat(filepath.Join(base, local))
	return err == nil
}

// checkInstructions reports a KB past the demo size with no instructions.md
// (WP4): its agents receive the generated routing sentence and nothing else.
func checkInstructions(instr kbInstructions, conceptCount int) []Finding {
	if instr.exists || conceptCount <= missingInstructionsThreshold {
		return nil
	}
	return []Finding{newFinding("missing_instructions", Finding{
		Path:    "",
		Message: fmt.Sprintf("this KB has %d concepts but no instructions.md — agents receive no routing or field rules", conceptCount),
	})}
}

// checkSkillGitCommands reports a skill whose code runs a git mutation (WP6):
// the KB is written only through MCP tools, and an agent's own git in the
// clone is how a KB forks on its remote (D264). Info: the command may target
// another repository, which only the author can tell; `git -C <repo> <verb>`
// names it, and is not matched (nothing accepts the finding, D907).
func checkSkillGitCommands(skills []skill.Skill) []Finding {
	var findings []Finding
	for _, s := range skills {
		seen := map[string]bool{}
		for _, span := range codeSpans(s.Body) {
			for _, m := range gitMutationRe.FindAllStringSubmatch(span, -1) {
				if seen[m[1]] {
					continue
				}
				seen[m[1]] = true
				findings = append(findings, newFinding("skill_git_command", Finding{
					Path:    skillFile(s),
					Message: fmt.Sprintf("skill instructs git %s — if it targets the KB clone, write through the MCP tools instead; if it targets another repository, write it as `git -C <that repository> %s` so the step names it", m[1], m[1]),
				}))
			}
		}
	}
	return findings
}

// sopsFindings checks the sops pipelines in body's code (WP9): one piped into
// jq or json.load without --output-type json (sops prints YAML by default),
// and — only when the KB has a secrets/ directory — a cited secrets/ file
// that does not exist. Nothing is decrypted or read.
func sopsFindings(body, path, kbRoot string, hasSecretsDir bool) []Finding {
	if !strings.Contains(body, "sops") {
		return nil
	}
	var findings []Finding
	mismatch := false
	missing := map[string]bool{}
	for _, span := range codeSpans(body) {
		for _, line := range strings.Split(span, "\n") {
			for _, loc := range sopsCommandRe.FindAllStringIndex(line, -1) {
				cmd, after, piped := strings.Cut(line[loc[1]:], "|")
				if !sopsDecryptRe.MatchString(cmd) {
					continue
				}
				if piped && !mismatch && !sopsJSONOutRe.MatchString(cmd) && jsonConsumerRe.MatchString(after) {
					mismatch = true
					findings = append(findings, newFinding("sops_format_mismatch", Finding{
						Path:    path,
						Message: "sops decrypt piped to jq/json.load without --output-type json — the default output is YAML",
					}))
				}
				if !hasSecretsDir {
					continue
				}
				if file := sopsFileArg(cmd); file != "" && !missing[file] {
					if _, err := os.Stat(filepath.Join(kbRoot, filepath.FromSlash(file))); err != nil {
						missing[file] = true
						findings = append(findings, newFinding("sops_missing_file", Finding{
							Path:    path,
							Message: fmt.Sprintf("sops decrypt cites %q, which does not exist under secrets/", file),
						}))
					}
				}
			}
		}
	}
	return findings
}

// sopsFileArg returns the secrets/ file a sops command decrypts, or "" when it
// names none this check can resolve (a variable, a placeholder, a path
// outside secrets/).
func sopsFileArg(cmd string) string {
	fields := strings.Fields(cmd)
	for i := 0; i < len(fields); i++ {
		f := strings.Trim(fields[i], `"'`)
		if strings.HasPrefix(f, "-") {
			if sopsValueFlags[f] {
				i++
			}
			continue
		}
		if f == "decrypt" {
			continue
		}
		if !sops.InSecretsDir(f) || strings.ContainsAny(f, "$<>{}*`") {
			return ""
		}
		return f
	}
	return ""
}

// legacyPathFindings reports, once per declared prefix, a concept body that
// still carries a path instructions.md maps to a new one (WP13). The fix is
// that prefix's rewrite.
func legacyPathFindings(body, path string, mapping []legacyPath) []Finding {
	var findings []Finding
	for _, lp := range mapping {
		if len(FindPathPrefixes(body, []string{lp.from})) == 0 {
			continue
		}
		findings = append(findings, newFinding("legacy_path", Finding{
			Path:    path,
			Message: fmt.Sprintf("body contains legacy path prefix %q — declare the mapping in instructions.md and run kb_repair legacy_path", lp.from),
			Fix:     &Fix{Kind: FixReplacePrefix, Field: lp.from, To: lp.to},
		}))
	}
	return findings
}

// checkCrossKBPaths reports an artifact that hard-codes a sibling KB's local
// root (WP10): the path breaks on every other machine and couples one KB to
// another's layout. The KB's own root is machine_path's business, not this.
func checkCrossKBPaths(files []artifactText, siblings map[string]string) []Finding {
	if len(siblings) == 0 {
		return nil
	}
	names := make([]string, 0, len(siblings))
	for n := range siblings {
		names = append(names, n)
	}
	sort.Strings(names)
	const boundary = `(?:[/\\\s"'` + "`" + `)\]]|$)`
	res := make(map[string]*regexp.Regexp, len(names))
	for _, n := range names {
		alts := []string{regexp.QuoteMeta("~/cartographer-data/" + n)}
		if root := filepath.Clean(siblings[n]); root != "" && root != "." && root != "/" {
			alts = append(alts, regexp.QuoteMeta(filepath.ToSlash(root)))
		}
		res[n] = regexp.MustCompile(`(?:` + strings.Join(alts, "|") + `)` + boundary)
	}
	var findings []Finding
	for _, f := range files {
		urlSpans := urlRe.FindAllStringIndex(f.content, -1)
		for _, n := range names {
			for _, span := range res[n].FindAllStringIndex(f.content, -1) {
				if withinAnySpan(span, urlSpans) {
					continue
				}
				findings = append(findings, newFinding("cross_kb_path", Finding{
					Path:    f.rel,
					Message: fmt.Sprintf("references KB %q's local root %s — use a {{repo:…}} or {{path:…}} placeholder, or move this artifact to that KB", n, siblings[n]),
				}))
				break // one finding per sibling per file
			}
		}
	}
	return findings
}

// checkSkillMissingPerimeter reports a skill whose description does not name
// the perimeter instructions.md declares (WP11). Case-insensitive substring on
// purpose: "ops" matches "DevOps operations", because for an info finding a
// false negative costs more than a false positive. No perimeter, no finding.
func checkSkillMissingPerimeter(skills []skill.Skill, perimeter string) []Finding {
	if perimeter == "" {
		return nil
	}
	want := strings.ToLower(perimeter)
	var findings []Finding
	for _, s := range skills {
		if strings.Contains(strings.ToLower(s.Description), want) {
			continue
		}
		findings = append(findings, newFinding("skill_missing_perimeter", Finding{
			Path:    skillFile(s),
			Message: fmt.Sprintf("skill description does not mention the KB's perimeter %q — agents on other KBs may activate it by mistake", perimeter),
		}))
	}
	return findings
}

// checkJunkFiles reports every junk file git tracks, or would track at the
// next commit, outside the assets the expanded-concept pass already reported
// as junk_asset (WP5).
func checkJunkFiles(k *kb.KB, junkAssets map[string]bool) []Finding {
	files, err := gitx.ListFiles(k.Root)
	if err != nil {
		files = walkFiles(k.Root) // not a git repository: every file would be added
	}
	return junkFindings(files, junkAssets)
}

// junkFindings is checkJunkFiles over a given list of KB-root-relative files.
func junkFindings(files []string, junkAssets map[string]bool) []Finding {
	var findings []Finding
	for _, rel := range files {
		if !kb.IsJunkPath(rel) {
			continue
		}
		if dataRel, ok := strings.CutPrefix(rel, "data/"); ok && junkAssets[dataRel] {
			continue
		}
		findings = append(findings, newFinding("junk_file", Finding{
			Path:     rel,
			Message:  "junk file tracked in git; remove it with git rm",
			Artifact: true,
			Fix:      &Fix{Kind: FixUntrack, Field: rel},
		}))
	}
	sort.Slice(findings, func(i, j int) bool { return findings[i].Path < findings[j].Path })
	return findings
}

// checkSymlinkedPaths reports every symlink under data/ and services/ (D1025).
// Concept and asset paths never follow one, so the operator needs to see why a
// concept or asset "does not exist". It walks the disk, not git: a link that
// is not committed yet is refused just the same.
func checkSymlinkedPaths(k *kb.KB) []Finding {
	var findings []Finding
	for _, top := range []string{"data", "services"} {
		start := filepath.Join(k.Root, top)
		// data/ itself may be a mount point; walk through it.
		if resolved, err := filepath.EvalSymlinks(start); err == nil {
			start = resolved
		} else {
			continue
		}
		_ = filepath.WalkDir(start, func(abs string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.Type()&fs.ModeSymlink == 0 {
				return nil
			}
			rel, relErr := filepath.Rel(start, abs)
			if relErr != nil {
				return nil
			}
			findings = append(findings, newFinding("symlinked_path", Finding{
				Path:     top + "/" + filepath.ToSlash(rel),
				Message:  "symlink in the KB; concepts and assets never follow it, remove it with git rm",
				Artifact: true,
			}))
			return nil
		})
	}
	sort.Slice(findings, func(i, j int) bool { return findings[i].Path < findings[j].Path })
	return findings
}

// walkFiles lists every regular file under root, slash-relative, outside .git
// and the server's own .cartographer state.
func walkFiles(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".cartographer") {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if rel, relErr := filepath.Rel(root, abs); relErr == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

// Usage states of a skill or agent, as UsageState reports them.
const (
	UsageNever   = "never"   // no client reported it
	UsageCatalog = "catalog" // only a catalogue load: available, not seen used
	UsageStale   = "stale"   // last activated more than the threshold ago
	UsageActive  = "active"
)

// UsageState classifies one artifact against the usage reports. seen is false
// for an artifact absent from them. kb_status counts by it and
// the Artifacts panel reports by it, so the two cannot disagree.
func UsageState(u kb.UsageSummary, seen bool, staleDays int, now time.Time) string {
	switch {
	case !seen || u.LastUsed.IsZero():
		return UsageNever
	case u.Count == 0:
		return UsageCatalog
	case int(now.Sub(u.LastUsed).Hours()/24) > staleDays:
		return UsageStale
	}
	return UsageActive
}

// UsageArtifact is a skill or agent the KB ships, as usage tracking sees it.
type UsageArtifact struct {
	Kind, Name string
	// Path is the file findings point at, KB-root-relative.
	Path string
}

// UsageArtifacts lists the KB's skills and agents. Bundled skills are not
// among them: they ship with the binary and are not the KB's to retire.
func UsageArtifacts(k *kb.KB) []UsageArtifact {
	skills, _ := loadSkills(k)
	return usageArtifacts(k, skills)
}

func usageArtifacts(k *kb.KB, skills []skill.Skill) []UsageArtifact {
	var items []UsageArtifact
	for _, s := range skills {
		items = append(items, UsageArtifact{"skill", s.Name, skillFile(s)})
	}
	if entries, err := os.ReadDir(filepath.Join(k.Root, "agents")); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
				items = append(items, UsageArtifact{"agent", strings.TrimSuffix(e.Name(), ".md"), "agents/" + e.Name()})
			}
		}
	}
	return items
}

// checkArtifactPrefix reports each skill and agent whose name does not start
// with the KB's artifact_prefix plus a hyphen. An unset prefix reports nothing.
// There is no repair kind on purpose: a rename moves the directory or file,
// changes the name field, orphans the artifact's usage history (keyed by name,
// kb.UsageKey) and breaks every requires or prose reference to it, so it is a
// person's, like artifact_unused. A skill that failed to load is skill_invalid's
// alone: it is not among the usage artifacts.
func checkArtifactPrefix(k *kb.KB, skills []skill.Skill) []Finding {
	prefix := k.Policy().ArtifactPrefix
	if prefix == "" {
		return nil
	}
	want := prefix + "-"
	var findings []Finding
	for _, a := range usageArtifacts(k, skills) {
		if strings.HasPrefix(a.Name, want) {
			continue
		}
		var msg string
		if a.Kind == "skill" {
			msg = fmt.Sprintf("skill %s does not start with the KB's artifact_prefix %q: rename the directory skills/%s to skills/%s%s and set name: %s%s",
				a.Name, want, a.Name, want, a.Name, want, a.Name)
		} else {
			msg = fmt.Sprintf("agent %s does not start with the KB's artifact_prefix %q: rename the file agents/%s.md to agents/%s%s.md and set its name: field (it must equal the file name) to %s%s",
				a.Name, want, a.Name, want, a.Name, want, a.Name)
		}
		findings = append(findings, newFinding("artifact_unprefixed", Finding{Path: a.Path, Message: msg, Artifact: true}))
	}
	return findings
}

// checkArtifactsUnused reports the skills and agents nobody uses (D1043): never
// invoked since they were added, or not invoked for longer than the threshold.
// Three guards keep it honest. A KB whose usage store is empty reports nothing
// (no client scans usage there, so everything would be "never used"). A
// catalogue load is not a use, as kb_status counts it. An artifact is never
// "never used" before it is UsageStale days old: its birth is the commit that
// added its file, and one with no history is skipped.
func checkArtifactsUnused(k *kb.KB, skills []skill.Skill) []Finding {
	entries, err := k.LoadUsage()
	if err != nil || len(entries) == 0 {
		return nil
	}
	items := usageArtifacts(k, skills)
	if len(items) == 0 {
		return nil
	}
	usage := kb.SummarizeUsage(entries)
	staleDays := k.Policy().UsageStale()
	now := Now()
	var births map[string]time.Time
	var findings []Finding
	for _, a := range items {
		u, seen := usage[kb.UsageKey(a.Kind, a.Name)]
		var msg string
		switch UsageState(u, seen, staleDays, now) {
		case UsageNever, UsageCatalog:
			if births == nil {
				births = artifactBirths(k)
			}
			born, ok := births[a.Path]
			if !ok || int(now.Sub(born).Hours()/24) <= staleDays {
				continue
			}
			msg = fmt.Sprintf("%s %s was never invoked since it was added on %s", a.Kind, a.Name, born.UTC().Format("2006-01-02"))
		case UsageStale:
			msg = fmt.Sprintf("%s %s was last used %d days ago by %s (threshold %d days)", a.Kind, a.Name, int(now.Sub(u.LastUsed).Hours()/24), u.Provider, staleDays)
		default:
			continue
		}
		msg += ": delete it, or fix its description so a client selects it"
		findings = append(findings, newFinding("artifact_unused", Finding{Path: a.Path, Message: msg, Artifact: true}))
	}
	return findings
}

// artifactBirths is when each file of the KB first entered its repository, one
// git call for all of them. A KB that is not a repository has none.
//
// `git log --name-status` from the epoch grows with the history, and a KB
// where each write is a commit reads it on every lint run that finds an
// artifact never used. The births of a repository only change when HEAD does
// (history is append-only; a rewrite moves HEAD), so the answer is kept per
// root and HEAD sha. The map is shared and read-only.
func artifactBirths(k *kb.KB) map[string]time.Time {
	// Never nil: the caller treats nil as "not computed yet" and would run
	// this again for every unused artifact of a KB with no history.
	head, err := gitx.HeadSHA(k.Root)
	if err != nil {
		return map[string]time.Time{}
	}
	birthsMu.Lock()
	e, ok := birthsMemo[k.Root]
	birthsMu.Unlock()
	if ok && e.head == head {
		return e.births
	}
	commits, err := logNameStatus(k.Root, time.Unix(0, 0))
	if err != nil {
		return map[string]time.Time{}
	}
	births := gitx.Births(commits, func(path string) (string, bool) { return path, true })
	birthsMu.Lock()
	birthsMemo[k.Root] = birthsEntry{head: head, births: births}
	birthsMu.Unlock()
	return births
}

type birthsEntry struct {
	head   string
	births map[string]time.Time
}

var (
	// birthsMemo keeps one entry per root (a new HEAD replaces it), so it is
	// bounded by the number of KB roots the process has served: a handful.
	birthsMu   sync.Mutex
	birthsMemo = map[string]birthsEntry{}
	// logNameStatus is gitx.LogNameStatus; a test swaps it to count the runs.
	logNameStatus = gitx.LogNameStatus
)
