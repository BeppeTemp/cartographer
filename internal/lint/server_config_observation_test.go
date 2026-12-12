package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/execbit"
)

func serverConfigHits(t *testing.T, files map[string]string) []ReviewItem {
	t.Helper()
	k := tempKB(t)
	writeFile(t, k.Root, "skills/s/SKILL.md", skillMD("s", "S", "# S\nRun it.\n"))
	for n, c := range files {
		writeFile(t, k.Root, "skills/s/"+n, c)
	}
	var out []ReviewItem
	for _, it := range itemsOf(review(t, k), ReviewObservation) {
		if it.Check == "skill_reads_server_config" {
			out = append(out, it)
		}
	}
	return out
}

// AC-secrets-discovery-18: a skill script naming the credentials directory or
// reading a key under the server's directory yields one observation in
// kb_review naming the file and the pattern, and none in lint.
func TestSkillReadsServerConfig_Positive(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ script, pattern string }{
		"env":      {"#!/bin/sh\nls \"$CARTOGRAPHER_CREDENTIALS_DIR\"\n", "credentials_dir"},
		"key":      {"cat \"$CARTOGRAPHER_CREDENTIALS_DIR/kb-a.age\"\n", "credentials_dir"},
		"home":     {"x=$(cat $HOME/.config/cartographer/credentials/kb-a.age)\n", "server_dir"},
		"cfgvar":   {"echo $CARTOGRAPHER_CONFIG\n", "server_config"},
		"serve":    {"cartographer serve --config /etc/cartographer/config.yaml\n", "server_config"},
		"agekey":   {"cat keys/kb-a.age\n", "age_key_read"},
		"pyopen":   {"data = open('keys/kb-a.age').read()\n", "age_key_read"},
		"varlib":   {"cp /var/lib/cartographer/tokens /tmp\n", "server_dir"},
		"localshr": {"less ~/.local/share/cartographer/config.yaml\n", "server_dir"},
	} {
		file := "run.sh"
		if name == "pyopen" {
			file = "run.py"
		}
		got := serverConfigHits(t, map[string]string{file: c.script})
		if len(got) != 1 || got[0].Artifact != "skills/s/"+file || !strings.Contains(got[0].Evidence, c.pattern) {
			t.Errorf("%s: items = %+v, want one on %s naming %s", name, got, file, c.pattern)
		}
	}
	// Never a lint finding.
	k := tempKB(t)
	writeFile(t, k.Root, "skills/s/SKILL.md", skillMD("s", "S", "# S\n"))
	writeFile(t, k.Root, "skills/s/run.sh", "echo $CARTOGRAPHER_CREDENTIALS_DIR\n")
	findings, err := Run(k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Check == "skill_reads_server_config" {
			t.Errorf("lint carries the observation: %+v", f)
		}
	}
}

// AC-secrets-discovery-19: comments, prose, a binary file, another tool's
// --config and a script reading its own config.yaml yield none.
func TestSkillReadsServerConfig_Negative(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]string{
		"comment":   {"run.sh": "# set credentials_dir in your config\n// CARTOGRAPHER_CONFIG\n"},
		"flag":      {"run.sh": "mytool --config ./settings.yaml\n"},
		"cache":     {"run.sh": "ls $HOME/.config/cartographer/skills-cache/\n"},
		"readmd":    {"run.sh": "cat notes/page.md\n"},
		"ownconf":   {"run.sh": "cat ./config.yaml\n"},
		"agent":     {"run.sh": "cat docs/agent-notes.agent\n"},
		"binary":    {"run.sh": "\x00\x01 CARTOGRAPHER_CREDENTIALS_DIR\n"},
		"notscript": {"notes.txt": "CARTOGRAPHER_CREDENTIALS_DIR\n"},
		"bigfile":   {"run.sh": "echo ok\n" + strings.Repeat("# x\n", 70000) + "echo $CARTOGRAPHER_CREDENTIALS_DIR\n"},
	}
	for name, files := range cases {
		if got := serverConfigHits(t, files); len(got) != 0 {
			t.Errorf("%s: unexpected items %+v", name, got)
		}
	}
	// Prose and the client's own file in SKILL.md; only fenced code is read.
	k := tempKB(t)
	writeFile(t, k.Root, "skills/s/SKILL.md", skillMD("s", "S", "# S\nThe doctor reads CARTOGRAPHER_CREDENTIALS_DIR and `credentials_dir`.\n```sh\ncat .cartographer.yaml\n# CARTOGRAPHER_CONFIG\n```\n"))
	for _, it := range itemsOf(review(t, k), ReviewObservation) {
		if it.Check == "skill_reads_server_config" {
			t.Errorf("unexpected: %+v", it)
		}
	}
}

// A fenced block of SKILL.md is code; an exec-bit file without an extension is
// a script.
func TestSkillReadsServerConfig_FencedAndExecBit(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	writeFile(t, k.Root, "skills/s/SKILL.md", skillMD("s", "S", "# S\n```sh\ncat \"$CARTOGRAPHER_CREDENTIALS_DIR/kb-a.age\"\n```\n"))
	writeFile(t, k.Root, "skills/s/bin/go", "echo $CARTOGRAPHER_CONFIG\n")
	if err := os.Chmod(filepath.Join(k.Root, "skills/s/bin/go"), 0o755); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, it := range itemsOf(review(t, k), ReviewObservation) {
		if it.Check == "skill_reads_server_config" {
			paths = append(paths, it.Artifact)
		}
	}
	// Without the POSIX exec bit (Windows) bin/go is not a script: only SKILL.md is seen.
	want := 1
	if execbit.Supported {
		want = 2
	}
	if len(paths) != want || paths[0] != "skills/s/SKILL.md" && paths[len(paths)-1] != "skills/s/SKILL.md" {
		t.Errorf("items on %v, want %d including skills/s/SKILL.md", paths, want)
	}
}
