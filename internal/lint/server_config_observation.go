package lint

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/skill"
)

// skill_reads_server_config (R176c): a skill runs on the user's machine, where
// the server's config and credentials are not and should not be. The detection
// is a fixed list of patterns, each one sentence, with no heuristic on a generic
// word such as "config"; only code is read (the lines of a script, the fenced
// blocks of SKILL.md), never prose or a comment. It is an observation: kb_review
// only, a person decides.

// serverConfigPattern is one thing a skill's code may name that belongs to the
// server.
type serverConfigPattern struct {
	name string
	re   *regexp.Regexp
}

// serverConfigPatterns is the fixed list. The client's `.cartographer.yaml` and
// a KB's own `secrets/` files are deliberately not in it.
var serverConfigPatterns = []serverConfigPattern{
	// The credentials directory, by its variable or its config key.
	{"credentials_dir", regexp.MustCompile(`\bCARTOGRAPHER_CREDENTIALS_DIR\b|\bcredentials_dir\b`)},
	// The server's config file: its variable, or `serve --config` (another
	// tool's --config is not it).
	{"server_config", regexp.MustCompile(`\bCARTOGRAPHER_CONFIG\b|\bserve\b.*--config\b`)},
	// A file under one of the server's data or config directories.
	{"server_dir", regexp.MustCompile(`/\.config/cartographer/(?:config\.yaml|credentials|tokens|[A-Za-z0-9._-]+\.age\b)|/\.local/share/cartographer/(?:config\.yaml|credentials|tokens|[A-Za-z0-9._-]+\.age\b)|/etc/cartographer/(?:config\.yaml|credentials|tokens|[A-Za-z0-9._-]+\.age\b)|/var/lib/cartographer/(?:config\.yaml|credentials|tokens|[A-Za-z0-9._-]+\.age\b)`)},
	// A read verb on an age key file.
	{"age_key_read", regexp.MustCompile(`\b(?:cat|less|head|tail|grep|cp|source)\s+(?:-\S+\s+)*\S*\.age\b|\bopen\(\s*['"]?[^)'"]*\.age\b`)},
}

const (
	serverConfigMaxFile = 256 << 10
	serverConfigScripts = ".sh .bash .zsh .py .js .mjs .ts .rb .ps1 .cmd .bat"
)

func isScriptFile(name string, mode fs.FileMode) bool {
	if mode&0o111 != 0 {
		return true
	}
	ext := strings.ToLower(path.Ext(name))
	for _, e := range strings.Fields(serverConfigScripts) {
		if ext == e {
			return true
		}
	}
	return false
}

// codeLines returns the lines a detector reads: every line of a script, the
// lines inside fenced blocks of a Markdown file; comment lines are dropped.
func codeLines(content string, markdown bool) []string {
	var out []string
	fenced := false
	for _, l := range strings.Split(content, "\n") {
		t := strings.TrimSpace(l)
		if markdown {
			if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
				fenced = !fenced
				continue
			}
			if !fenced {
				continue
			}
		}
		if strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// serverConfigPatternsIn names the patterns the code lines match, in list order.
func serverConfigPatternsIn(lines []string) []string {
	var hit []string
	for _, p := range serverConfigPatterns {
		for _, l := range lines {
			if p.re.MatchString(l) {
				hit = append(hit, p.name)
				break
			}
		}
	}
	return hit
}

// skillReadsServerConfig runs the detector over every skill folder of the KB:
// one observation per file, naming the patterns it matches.
func skillReadsServerConfig(k *kb.KB, skills []skill.Skill) []Finding {
	var found []Finding
	for _, s := range skills {
		root := filepath.Join(k.Root, filepath.FromSlash(s.DirPath))
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.Type()&fs.ModeSymlink != 0 {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() > serverConfigMaxFile {
				return nil
			}
			md := d.Name() == "SKILL.md" && filepath.Dir(p) == root
			if !md && !isScriptFile(d.Name(), info.Mode()) {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil || bytes.IndexByte(data, 0) >= 0 {
				return nil
			}
			hit := serverConfigPatternsIn(codeLines(string(data), md))
			if len(hit) == 0 {
				return nil
			}
			rel, err := filepath.Rel(k.Root, p)
			if err != nil {
				return nil
			}
			found = append(found, newObservation("skill_reads_server_config", Finding{
				Path:     filepath.ToSlash(rel),
				Message:  fmt.Sprintf("the code reads the server's config or credentials (%s): a skill runs where those files are not", strings.Join(hit, ", ")),
				Artifact: true,
			}))
			return nil
		})
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	return found
}
