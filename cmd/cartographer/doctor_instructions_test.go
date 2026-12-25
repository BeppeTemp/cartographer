package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// AC-client-respects-project-17, AC-client-respects-project-18,
// AC-client-respects-project-19
func TestDoctor_TrackedInstructionBlock(t *testing.T) {
	e := newInstrEnv(t, "claude", "", cloneOf(t, "example.com/owner/r", "CLAUDE.md"))
	check := func() []doctorFinding { return checkTrackedInstructionBlocks(e.target, e.cfg, []string{"claude"}) }
	if got := check(); len(got) != 0 {
		t.Fatalf("no block yet: %+v", got)
	}
	e.sync()
	got := check()
	if len(got) != 1 || got[0].Check != "instructions_tracked" || got[0].Severity != doctorInfo ||
		got[0].Path != filepath.Join(e.repo, "CLAUDE.md") || !strings.Contains(got[0].Message, "predates") ||
		!strings.Contains(got[0].Fix, "workspace bind claude "+e.repo+" --kb kb-a --instructions local && cartographer sync") {
		t.Fatalf("legacy binding: %+v", got)
	}
	if b, err := json.Marshal(got); err != nil || !strings.Contains(string(b), `"instructions_tracked"`) {
		t.Errorf("JSON: %s %v", b, err)
	}
	e.bind(clientconfig.InstructionsTracked)
	if got := check(); len(got) != 1 || got[0].Severity != doctorInfo {
		t.Errorf("explicit tracked must not be a warning: %+v", got)
	}
	e.bind(clientconfig.InstructionsLocal)
	if got := check(); len(got) != 1 || got[0].Severity != doctorWarning {
		t.Errorf("leftover under local: %+v", got)
	}
	e.sync()
	if got := check(); len(got) != 0 {
		t.Errorf("after the fix: %+v", got)
	}
}

func TestDoctor_TrackedInstructionBlock_Silent(t *testing.T) {
	// Untracked file, and a folder in no repository.
	for _, repo := range []string{cloneOf(t, "example.com/owner/r"), t.TempDir()} {
		e := newInstrEnv(t, "claude", "", repo)
		e.sync()
		if _, err := os.Stat(filepath.Join(repo, "CLAUDE.md")); err != nil {
			t.Fatal(err)
		}
		if got := checkTrackedInstructionBlocks(e.target, e.cfg, []string{"claude"}); len(got) != 0 {
			t.Errorf("%s: %+v", repo, got)
		}
	}
}

// A derived binding's sync keeps a tracked block: the fix is by hand.
func TestDoctor_TrackedInstructionBlock_Derived(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/r", "CLAUDE.md")
	block := teamRules + "<!-- cartographer:instructions:begin -->\nx\n<!-- cartographer:instructions:end -->\n"
	if err := os.WriteFile(filepath.Join(repo, "CLAUDE.md"), []byte(block), 0o644); err != nil {
		t.Fatal(err)
	}
	w := clientconfig.WorkspaceBinding{Path: repo, KBs: []string{"kb-a"}, Derived: true}
	f := trackedBlockFinding("claude", filepath.Join(repo, "CLAUDE.md"), w, w.InstructionsMode(), false, false)
	if f.Severity != doctorWarning || strings.Contains(f.Fix, "workspace bind") || !strings.Contains(f.Fix, "by hand") || strings.Contains(f.Message, "removes") {
		t.Errorf("%+v", f)
	}
}

// A `tracked` binding does not write the local file: a block committed there is
// left over, and no re-bind clears it.
func TestDoctor_TrackedInstructionBlock_LocalFileUnderTracked(t *testing.T) {
	const local = provisioning.ClaudeLocalInstructions
	repo := cloneOf(t, "example.com/owner/r")
	writeIn(t, repo, local, "<!-- cartographer:instructions:begin -->\nx\n<!-- cartographer:instructions:end -->\n")
	gitIn(t, repo, "add", "-f", local)
	gitIn(t, repo, "commit", "-qm", "commit the file")
	e := newInstrEnv(t, "claude", clientconfig.InstructionsTracked, repo)
	e.sync()
	for _, f := range checkTrackedInstructionBlocks(e.target, e.cfg, []string{"claude"}) {
		if f.Path != filepath.Join(repo, local) {
			continue
		}
		if f.Severity != doctorWarning || strings.Contains(f.Fix, "workspace bind") || !strings.Contains(f.Fix, "rm --cached "+local) {
			t.Errorf("%+v", f)
		}
		return
	}
	t.Error("no finding for the local file")
}
