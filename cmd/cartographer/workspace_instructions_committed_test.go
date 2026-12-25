package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

func writeIn(t *testing.T, repo, rel, content string) {
	t.Helper()
	path := filepath.Join(repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A file the person commits after a `local` binding wrote it is not edited by
// the syncs that follow: nobody re-bound.
func TestSync_CommittedAfterLocalSyncStays(t *testing.T) {
	for _, c := range []struct{ name, provider, file, own string }{
		{"codex own file", "codex", "AGENTS.md", ""},
		{"codex person's text", "codex", "AGENTS.md", "mine\n"},
		{"claude own file", "claude", "CLAUDE.local.md", ""},
		{"claude person's text", "claude", "CLAUDE.local.md", "mine\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := cloneOf(t, "example.com/owner/r")
			if c.own != "" {
				writeIn(t, repo, c.file, c.own)
			}
			e := newInstrEnv(t, c.provider, clientconfig.InstructionsLocal, repo)
			e.sync()
			gitIn(t, repo, "add", "-f", c.file)
			gitIn(t, repo, "commit", "-qm", "commit the file")
			before := e.read(c.file)
			if !e.hasBlock(c.file) {
				t.Fatalf("no block: %q", before)
			}
			for range 2 {
				out := e.sync()
				if got := e.read(c.file); got != before {
					t.Fatalf("%s edited: %q", c.file, got)
				}
				if n := strings.Count(out, "instructions not written: "+c.file+" is tracked by git"); n != 1 {
					t.Errorf("want one line, got:\n%s", out)
				}
				if strings.Contains(out, "pruned") {
					t.Errorf("a kept block reported as pruned:\n%s", out)
				}
			}
			assertCleanTree(t, repo)
		})
	}
}

// A block written under `tracked` still leaves at the sync after the re-bind.
func TestSync_RebindToLocalTakesTheBlockOut(t *testing.T) {
	e := newInstrEnv(t, "codex", "", cloneOf(t, "example.com/owner/r", "AGENTS.md"))
	e.sync()
	e.bind(clientconfig.InstructionsLocal)
	e.sync()
	if got := e.read("AGENTS.md"); e.hasBlock("AGENTS.md") || strings.TrimSpace(got) != strings.TrimSpace(teamRules) {
		t.Errorf("AGENTS.md = %q", got)
	}
}

// An older client drops the mode and writes the standard file: the block it
// left in the local file goes, the person's text stays.
func TestSync_LocalFileCleanedAfterOlderClient(t *testing.T) {
	for _, c := range []struct{ provider, std, local string }{
		{"claude", "CLAUDE.md", provisioning.ClaudeLocalInstructions},
		{"antigravity", "AGENTS.md", provisioning.AntigravityLocalInstructions},
	} {
		for _, step := range []string{"", clientconfig.InstructionsNone, "unbind"} {
			t.Run(c.provider+" "+step, func(t *testing.T) {
				repo := cloneOf(t, "example.com/owner/r", c.std)
				e := newInstrEnv(t, c.provider, clientconfig.InstructionsLocal, repo)
				e.sync()
				leftover := e.read(c.local) + "\nmine\n"
				e.bind("")
				e.sync() // the lock now names the standard file only
				writeIn(t, repo, c.local, leftover)
				switch step {
				case "unbind":
					if err := e.cfg.UnbindWorkspace(c.provider, repo); err != nil {
						t.Fatal(err)
					}
				default:
					e.bind(step)
				}
				e.sync()
				if got := e.read(c.local); e.hasBlock(c.local) || !strings.Contains(got, "mine") {
					t.Errorf("%s = %q", c.local, got)
				}
			})
		}
	}
}

// A linked worktree whose branch tracks the file says so too.
func TestSync_WorktreeTrackedFileIsSaid(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/r")
	wt := filepath.Join(t.TempDir(), "wt")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "other", wt)
	writeIn(t, wt, "AGENTS.md", teamRules)
	gitIn(t, wt, "add", "AGENTS.md")
	gitIn(t, wt, "commit", "-qm", "rules")
	e := newInstrEnv(t, "codex", "", repo)
	if err := e.cfg.BindWorkspaceWith("codex", repo, []string{"kb-a"}, clientconfig.BindOptions{Worktrees: true, Instructions: clientconfig.InstructionsLocal}); err != nil {
		t.Fatal(err)
	}
	out := e.sync()
	if strings.Count(out, "instructions not written: AGENTS.md is tracked by git") != 1 || !strings.Contains(out, "wt]") {
		t.Errorf("output:\n%s", out)
	}
}

func TestInstructionsBindLines_Words(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/r", provisioning.ClaudeLocalInstructions)
	got := strings.Join(instructionsBindLines("claude", repo, "local", clientconfig.WorkspaceBinding{}, false), "\n")
	if !strings.Contains(got, "writes the block into CLAUDE.md") {
		t.Errorf("tracked local file: %q", got)
	}
	got = strings.Join(instructionsBindLines("codex", repo, "local", clientconfig.WorkspaceBinding{}, false), "\n")
	if !strings.Contains(got, "(AGENTS.md, kept out of git") {
		t.Errorf("standard file in local: %q", got)
	}
}
