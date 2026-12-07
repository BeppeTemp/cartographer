package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// instructionCommand matches a command the generated text tells an agent to
// run: a backtick span that starts with `cartographer <sub>` and, optionally,
// a second word (`cartographer kb reauthor <kb>`, `cartographer docs
// graph_context query=...`).
var instructionCommand = regexp.MustCompile("`cartographer ([a-z][a-z-]*)(?: ([a-z][a-z_-]*))?")

// instructionCommands returns the commands the managed block and the
// handshake guide name, as "sub" or "sub word".
func instructionCommands(t *testing.T) []string {
	t.Helper()
	texts := []string{
		provisioning.SharedOperationalSection(""),
		provisioning.SharedOperationalSection("custom"),
		provisioning.SharedOperationalSection("off"),
	}
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "data", "notes", "a.md"), "# a\n")
	writeTestFile(t, filepath.Join(root, "skills", "alpha", "SKILL.md"), "---\nname: alpha\ndescription: Use when testing alpha.\n---\nBody.\n")
	for _, routed := range []bool{false, true} {
		m, err := contract.BuildManifest(nil, map[string]string{"kb-a": root}, contract.BuildOptions{RoutedMount: routed})
		if err != nil {
			t.Fatalf("BuildManifest: %v", err)
		}
		for _, a := range m.Artifacts {
			if a.Kind == "instructions" && len(a.Files) > 0 {
				texts = append(texts, string(a.Files[0].Content))
			}
		}
		for _, mode := range []string{"", "custom", "off"} {
			texts = append(texts, contract.RenderGuide(
				[]contract.GuideKB{{Name: "kb-a", Archives: []string{"notes"}}},
				contract.GuideOptions{Routed: routed, Feedback: mode}))
		}
	}
	seen := map[string]bool{}
	for _, text := range texts {
		for _, m := range instructionCommand.FindAllStringSubmatch(text, -1) {
			seen[strings.TrimSpace(m[1]+" "+m[2])] = true
		}
	}
	var out []string
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// TestInstructionCommandsResolve: every `cartographer <sub> [<sub>]` the
// generated instructions name is a command of the CLI: the first word is in the
// command table, and the command's own usage lists the second one.
func TestInstructionCommandsResolve(t *testing.T) {
	table := map[string]bool{}
	for _, c := range subcommands {
		table[c.name] = true
	}
	cmds := instructionCommands(t)
	have := map[string]bool{}
	for _, c := range cmds {
		have[c] = true
	}
	for _, want := range []string{"kb reauthor", "update check", "docs graph_context"} {
		if !have[want] {
			t.Errorf("the generated text no longer names %q (names %v): the extraction may have broken", want, cmds)
		}
	}
	for _, c := range cmds {
		first, second, _ := strings.Cut(c, " ")
		if !table[first] {
			t.Errorf("the generated text names `cartographer %s`, but %q is not a command", c, first)
			continue
		}
		if second == "" {
			continue
		}
		var usage string
		stdout := withStdout(t, func() {
			usage = withStderr(t, func() { run([]string{first, "--help"}) })
		})
		if !strings.Contains(stdout+usage, "cartographer "+first+" "+second) {
			t.Errorf("the generated text names `cartographer %s`, which the usage of %q does not list", c, first)
		}
	}
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
