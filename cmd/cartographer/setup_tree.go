package main

// What `setup` does about a first KB that groups others: offer its tree, and
// run `kb clone --tree` as its KB step.

import (
	"context"
	"path/filepath"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

// setupReadContains is how many KBs the KB at remote groups, read as `--tree`
// reads it; 0 when it cannot say, since the KB step reports the failure. A
// variable so a test has no remote to reach.
var setupReadContains = func(ctx context.Context, remote string) int {
	if remoteCredentialProblem(remote) != "" {
		return 0
	}
	if _, err := kbregistry.RemoteKey(remote); err != nil {
		return 0
	}
	n := &treeNode{tries: []string{remote}}
	readTreeKB(ctx, n, setupProbeTimeout)
	if n.state != treeToMount {
		return 0
	}
	return len(n.items)
}

// treeRecorded says whether the KB of remote is mounted and its tree was
// already listed.
func treeRecorded(f setupFacts, remote string) bool {
	for _, row := range f.KBs {
		if row.IsKB && row.Origin != "" && sameRemote(row.Origin, remote) {
			record, err := gitx.LocalConfig(filepath.Join(f.DataDir, row.Name), treeRecordKey)
			return err == nil && record != ""
		}
	}
	return false
}

// treeCommand is the command that lists and mounts the tree of the KB at
// remote, "" when it cannot be pasted safely.
func treeCommand(remote string) string {
	if cloneCommand(remote, "kb") == "" {
		return ""
	}
	return "cartographer kb clone " + gitx.ShellQuote(remote) + " --tree"
}

// setupTreeStep runs `kb clone --tree` for the plan. Without anybody to ask it
// gets no terminal, whatever stdin is, and the folder is left to setup.
func setupTreeStep(p setupPlan, restart []string) int {
	args := append([]string{p.Remote, p.KBName, "--tree"}, restart...)
	if p.TreeYes {
		args = append(args, "--yes")
	}
	asks, prompter := kbTreeAsksFolder, kbTreePrompter
	defer func() { kbTreeAsksFolder, kbTreePrompter = asks, prompter }()
	kbTreeAsksFolder = false
	restarts := kbTreeRestarts
	defer func() { kbTreeRestarts = restarts }()
	// A terminal answer restarts without --restart.
	kbTreeRestarts, kbTreeMounted = !p.ServerUnmanaged, nil
	if !p.AskPlugins { // a --no-input run, or no terminal
		kbTreePrompter = func() (setupPrompter, bool) { return setupPrompter{}, false }
	}
	return setupKBClone(args)
}

// agentsWithoutFolder are those of agents with no binding of folder.
func agentsWithoutFolder(agents []string, folder string) []string {
	var cfg *clientconfig.Config
	if dir, err := clientconfig.TargetDir(); err == nil {
		cfg, _ = clientconfig.Load(dir)
	}
	var out []string
	for _, agent := range agents {
		if cfg != nil {
			if _, exists := cfg.StoredWorkspace(agent, folder); exists {
				continue
			}
		}
		out = append(out, agent)
	}
	return out
}
