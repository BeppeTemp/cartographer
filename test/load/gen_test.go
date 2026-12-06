package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func testConfig(root string, kbs int) GenConfig {
	c := DefaultGenConfig()
	c.Root, c.KBs, c.ConceptsMin, c.ConceptsMax, c.Seed = root, kbs, 10, 30, 7
	return c
}

// treeDigest hashes every file of a KB outside .git, by relative path.
func treeDigest(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		h.Write([]byte(filepath.ToSlash(rel) + "\x00"))
		h.Write(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, gitEnv(t.TempDir())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func conceptCount(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	for _, m := range mapNames {
		es, err := os.ReadDir(filepath.Join(dir, "data", m))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			if e.Name() != "index.md" && e.Name() != "_map.md" {
				n++
			}
		}
	}
	return n
}

// AC-load-harness-1: N git repositories named kb-0001... with the requested
// concept count each, a config of the data dir and one token, and the same
// seed writes byte-identical content.
func TestGenerate_NamesCountsConfigAndDeterminism(t *testing.T) {
	a, err := Generate(testConfig(filepath.Join(t.TempDir(), "a"), 6))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(testConfig(filepath.Join(t.TempDir(), "b"), 6))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.KBs) != 6 {
		t.Fatalf("got %d KBs", len(a.KBs))
	}
	for i, kb := range a.KBs {
		if want := "kb-" + strings.Repeat("0", 3) + strconv.Itoa(i+1); kb.Name != want || filepath.Base(kb.Dir) != want {
			t.Errorf("KB %d named %q at %q, want %q", i, kb.Name, kb.Dir, want)
		}
		if got := gitOut(t, kb.Dir, "rev-list", "--count", "HEAD"); got != "1" {
			t.Errorf("%s has %s commits, want 1", kb.Name, got)
		}
		if got := conceptCount(t, kb.Dir); got != kb.Concepts || got < 10 || got > 30 {
			t.Errorf("%s has %d concepts, planned %d, range 10-30", kb.Name, got, kb.Concepts)
		}
		if treeDigest(t, kb.Dir) != treeDigest(t, b.KBs[i].Dir) {
			t.Errorf("%s differs between two runs of the same seed", kb.Name)
		}
	}
	raw, err := os.ReadFile(a.Config)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		HTTP string `yaml:"http"`
		Data string `yaml:"data"`
		Auth struct {
			Mode   string `yaml:"mode"`
			Tokens []struct {
				Token string `yaml:"token"`
			} `yaml:"tokens"`
		} `yaml:"auth"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Data != a.Data || doc.HTTP != a.Addr || len(doc.Auth.Tokens) != 1 || doc.Auth.Tokens[0].Token != a.Token || a.Token == "" {
		t.Errorf("config does not name the data dir, address and one token: %+v", doc)
	}
	if strings.HasSuffix(doc.HTTP, ":39273") {
		t.Errorf("config listens on the default port %s", doc.HTTP)
	}
}

// The fractions with a remote and with an instructions.md are respected, and
// an instructions.md weighs 1-4 KiB.
func TestGenerate_Fractions(t *testing.T) {
	cfg := testConfig(t.TempDir(), 10)
	cfg.RemoteShare, cfg.InstructionsShare = 0.3, 0.2
	l, err := Generate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	remotes, instr := 0, 0
	for _, kb := range l.KBs {
		if kb.Remote != "" {
			remotes++
			if got := gitOut(t, kb.Dir, "config", "remote.origin.url"); got != kb.Remote {
				t.Errorf("%s origin %q, want %q", kb.Name, got, kb.Remote)
			}
		} else if out := gitOut(t, kb.Dir, "remote"); out != "" {
			t.Errorf("%s has a remote %q, plan says none", kb.Name, out)
		}
		b, err := os.ReadFile(filepath.Join(kb.Dir, "instructions.md"))
		if err == nil {
			instr++
			if len(b) < 1024 || len(b) > 4096 || len(b) != kb.Instructions {
				t.Errorf("%s instructions.md is %d bytes, planned %d", kb.Name, len(b), kb.Instructions)
			}
		}
	}
	if remotes != 3 || instr != 2 {
		t.Errorf("%d with a remote and %d with instructions, want 3 and 2", remotes, instr)
	}
}

// AC-load-harness-2: no generated file, remote URL or config value names
// anything but the placeholders, and no KB has a network remote.
func TestGenerate_OnlyPlaceholderNames(t *testing.T) {
	cfg := testConfig(t.TempDir(), 5)
	cfg.RemoteShare = 1
	l, err := Generate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	kbName := regexp.MustCompile(`^kb-\d{4}$`)
	email := regexp.MustCompile(`[\w.+-]+@([\w.-]+)`)
	var names []string
	for _, kb := range l.KBs {
		names = append(names, kb.Name)
		if !kbName.MatchString(filepath.Base(kb.Dir)) {
			t.Errorf("KB dir %q is not kb-NNNN", kb.Dir)
		}
		if !strings.HasPrefix(kb.Remote, l.Root+string(filepath.Separator)) || strings.Contains(kb.Remote, "://") || strings.Contains(kb.Remote, "@") {
			t.Errorf("%s remote %q is not a local path under the root", kb.Name, kb.Remote)
		}
		for _, line := range strings.Split(gitOut(t, kb.Dir, "config", "--list"), "\n") {
			if v, ok := strings.CutPrefix(line, "remote.origin.url="); ok && v != kb.Remote {
				t.Errorf("%s origin url %q is not the local bare repository", kb.Name, v)
			}
		}
		_ = filepath.WalkDir(kb.Dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || (d.IsDir() && d.Name() == ".git") {
				return fs.SkipDir
			}
			if d.IsDir() {
				return nil
			}
			b, _ := os.ReadFile(p)
			s := string(b)
			if strings.Contains(s, l.Root) || strings.Contains(s, "/Users/") || strings.Contains(s, "/home/") {
				t.Errorf("%s names a path", p)
			}
			for _, m := range email.FindAllStringSubmatch(s, -1) {
				if m[1] != "example.com" {
					t.Errorf("%s names address %s", p, m[0])
				}
			}
			return nil
		})
		if got := gitOut(t, kb.Dir, "log", "-1", "--format=%an <%ae>"); got != "Load Harness <load@example.com>" {
			t.Errorf("%s commit author %q", kb.Name, got)
		}
	}
	sort.Strings(names)
	if got, err := os.ReadDir(l.Data); err != nil || len(got) != len(names) {
		t.Errorf("data dir holds %d entries, want %d (%v)", len(got), len(names), err)
	}
	var doc map[string]any
	raw, _ := os.ReadFile(l.Config)
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["kbs"]; ok {
		t.Error("config mounts KBs explicitly: discovery is the case under test")
	}
	if !strings.HasPrefix(doc["http"].(string), "127.0.0.1:") {
		t.Errorf("config listens on %v, not on loopback", doc["http"])
	}
}

func TestGenerate_RejectsBadInput(t *testing.T) {
	for _, mut := range []func(*GenConfig){
		func(c *GenConfig) { c.KBs = 0 },
		func(c *GenConfig) { c.ConceptsMin = 2 },
		func(c *GenConfig) { c.ConceptsMax = c.ConceptsMin - 1 },
		func(c *GenConfig) { c.RemoteShare = 1.5 },
	} {
		c := testConfig(t.TempDir(), 2)
		mut(&c)
		if _, err := Generate(c); err == nil {
			t.Errorf("config %+v accepted", c)
		}
	}
}
