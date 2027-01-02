package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// AC-kb-tree-clone-22
func TestKBTreeStatusNamesAnAddedKB(t *testing.T) {
	f := newTreeForge(t)
	threeLevels(f)
	old := doctorServerDirsFn
	doctorServerDirsFn = func() (string, string) { return f.data, "" }
	defer func() { doctorServerDirsFn = old }()
	if code, out := f.tree(teamURL+"root-kb", "", "--yes"); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	if got := treeAdditions(); got != nil {
		t.Fatalf("nothing is new: %+v", got)
	}

	// add publishes kb-a again with one child more, and fetches it as a sync does.
	children := []string{"kb-c", teamURL + "sub/kb-c"}
	add := func(name string) {
		f.kbRepo("team/" + name)
		children = append(children, name, teamURL+name)
		work := filepath.Join(t.TempDir(), "kb-a")
		s := "contains:\n"
		for i := 0; i < len(children); i += 2 {
			s += "  - name: " + children[i] + "\n    remote: \"" + children[i+1] + "\"\n"
		}
		bare := filepath.Join(f.dir, "team", "kb-a")
		for _, args := range [][]string{{"clone", "-q", bare, work}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
		writeFile(t, filepath.Join(work, "settings.yaml"), s)
		for _, args := range [][]string{
			{"-C", work, "commit", "-q", "-am", "add"},
			{"-C", work, "push", "-q"},
			{"-C", filepath.Join(f.data, "kb-a"), "fetch", "-q"},
		} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
	}
	newNames := func() []string {
		var out []string
		for _, a := range treeAdditions() {
			out = append(out, a.KBs...)
		}
		return out
	}

	add("kb-d")
	got := treeAdditions()
	if len(got) != 1 || got[0].Root != "root-kb" || !slices.Equal(got[0].KBs, []string{"kb-d"}) {
		t.Fatalf("additions %+v", got)
	}
	wantOutput(t, got[0].line(), "1 KB(s) added below root-kb", "kb-d", "cartographer kb clone", "--tree")
	if slices.Contains(f.mounted(), "kb-d") {
		t.Fatal("naming a KB mounted it")
	}
	// Declined: recorded, so not named again.
	if code, out := f.tree(teamURL+"root-kb", "n"); code != 1 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	if names := newNames(); names != nil {
		t.Errorf("a declined KB is named again: %v", names)
	}
	add("kb-e")
	if names := newNames(); !slices.Equal(names, []string{"kb-e"}) {
		t.Fatalf("new: %v", names)
	}
	if code, out := f.tree(teamURL+"root-kb", "", "--yes"); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	if names := newNames(); names != nil || !slices.Contains(f.mounted(), "kb-e") {
		t.Errorf("after mounting: new %v, mounted %v", names, f.mounted())
	}
}

// AC-kb-tree-clone-21
func TestRunSetupOffersTheTree(t *testing.T) {
	const remote = "https://git.example.com/team/root-kb"
	run := func(grouped int, answers string, interactive bool, o setupOptions) (string, []string) {
		calls := stubSetup(t, setupFacts{Service: service.Status{Installed: true, Running: true}, RemoteHasRefs: true})
		setupReadContains = func(context.Context, string) int { return grouped }
		ask := noPrompt()
		ask.in.Reset(strings.NewReader(answers))
		var out strings.Builder
		ask.out = &out
		o.Remote = remote
		o.Agents = []string{"claude"}
		var code int
		captureTree(t, func() { code = runSetup(o, interactive, false, false, ask) })
		if code != 0 {
			t.Fatalf("code %d:\n%s", code, out.String())
		}
		return out.String(), *calls
	}
	step := func(calls []string) string {
		for _, c := range calls {
			if strings.HasPrefix(c, "kb clone ") {
				return c
			}
		}
		return ""
	}

	today := "kb clone " + remote + " root-kb --restart"
	out, calls := run(0, "y\n", true, setupOptions{})
	if strings.Contains(out, "groups") || step(calls) != today {
		t.Errorf("no contains: %q\n%s", step(calls), out)
	}
	out, calls = run(2, "y\ny\n", true, setupOptions{})
	if step(calls) != "kb clone "+remote+" root-kb --tree --restart" {
		t.Errorf("accepted: %q", step(calls))
	}
	wantOutput(t, out, "groups 2 other KB(s); look for them?", "listed and asked at the KB step")
	out, calls = run(2, "n\ny\n", true, setupOptions{})
	if strings.Contains(out, "KB tree") || step(calls) != today {
		t.Errorf("declined: %q\n%s", step(calls), out)
	}
	out, calls = run(2, "", false, setupOptions{})
	wantOutput(t, out, "cartographer kb clone", "--tree")
	if step(calls) != today {
		t.Errorf("no terminal, no flag: %q", step(calls))
	}
	_, calls = run(2, "", false, setupOptions{Tree: true})
	if step(calls) != "kb clone "+remote+" root-kb --tree --restart --yes" {
		t.Errorf("--tree with no terminal: %q", step(calls))
	}
}

// `setup --tree --workspace` binds the agents it was given and no other, also
// one that keeps its KBs; and a server it cannot restart is not restarted.
func TestRunSetupPlanTreeFolder(t *testing.T) {
	stubSetup(t, setupFacts{Service: service.Status{Installed: true, Running: true}})
	home, ws := subtreeHome(t)
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents = []string{"codex", "claude"}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	old := kbTreeSync
	kbTreeSync = func() int { return 0 }
	defer func() { kbTreeSync = old }()
	// What connect does for an agent given --workspace and no --kb.
	setupConnect = func(a []string) int {
		if !slices.Contains(a, "codex") {
			return 0
		}
		c, err := clientconfig.Load(home)
		if err == nil {
			err = c.BindWorkspaceWith("codex", ws, nil, clientconfig.BindOptions{})
		}
		if err == nil {
			err = clientconfig.Save(home, c)
		}
		if err != nil {
			t.Error(err)
		}
		return 0
	}
	restarts := true
	setupKBClone = func([]string) int { restarts = kbTreeRestarts; return 0 }

	plan := setupPlan{Service: serviceKeep, ServerUnmanaged: true, Tree: true, KB: kbAlreadyThere, KBName: "client-kb",
		Agents: []string{"codex"}, KeepAgents: []string{"codex"}, Workspace: ws}
	var code int
	out := captureTree(t, func() { code = runSetupPlan(plan) })
	_, w := loadBinding(t, home, ws)
	if code != 0 || restarts || !slices.Contains(w.KBs, "client-kb") || !w.Subtree {
		t.Fatalf("code %d, restarts %v, binding %+v:\n%s", code, restarts, w, out)
	}
	cfg, err = clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, bound := cfg.StoredWorkspace("claude", ws); bound {
		t.Errorf("an agent that was not asked for was bound:\n%s", out)
	}
}
