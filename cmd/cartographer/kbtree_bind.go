package main

// Binding the agents to a tree in one folder (`kb clone --tree --workspace`):
// the root as any bound KB, what it contains read-only.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// kbTreeSync is the sync that follows the bindings. A variable so a test has no
// server to reach.
var kbTreeSync = func() int { return cmdSync(nil) }

// treeAgents are the connected agents, split into those that can be bound to a
// folder and the reason each other one cannot.
func treeAgents() (cfg *clientconfig.Config, bindable []string, refused []string, err error) {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return nil, nil, nil, err
	}
	if cfg, err = clientconfig.Load(dir); err != nil {
		return nil, nil, nil, err
	}
	for _, agent := range cfg.Agents {
		p := configurator.Provider(agent)
		switch {
		case !provisioning.SupportsProjectScope(p):
			refused = append(refused, fmt.Sprintf("%s cannot be scoped to a folder: %s", show(agent), provisioning.ProjectScopeUnsupportedReason(p)))
		case cfg.Clients[agent].Access != "":
			refused = append(refused, show(agent)+" has the read-only profile, which a folder binding does not carry")
		default:
			bindable = append(bindable, agent)
		}
	}
	return cfg, bindable, refused, nil
}

func treeBindCommand(agent, folder, root string) string {
	if folder != "<folder>" {
		folder = gitx.ShellQuote(folder)
	}
	return fmt.Sprintf("cartographer workspace bind %s %s --kb %s --subtree", agent, folder, root)
}

// askTreeFolder asks where agents should work with the tree; "" is nowhere.
func askTreeFolder(prompter setupPrompter, root string) string {
	cfg, bindable, _, err := treeAgents()
	if err != nil || len(bindable) == 0 {
		return ""
	}
	var moving []string
	for _, agent := range bindable {
		if cfg.WorkspaceScope(agent) != clientconfig.ScopeWorkspace {
			moving = append(moving, show(agent))
		}
	}
	question := "In which folder should agents work with this tree? Blank: none; your home folder means everywhere."
	if len(moving) > 0 {
		question += fmt.Sprintf(" %s will move to workspace scope: sessions outside bound folders become read-only and get no KB artifacts.", strings.Join(moving, ", "))
	}
	folder := prompter.ask(question, "")
	if folder == "" {
		for _, agent := range bindable {
			fmt.Println("To bind a folder later:", treeBindCommand(agent, "<folder>", root))
		}
	}
	return folder
}

// bindTreeFolder binds every connected agent that can be to root in folder,
// with its subtree, and syncs once. It reports false when something failed.
// Approvals are neither used nor changed.
func bindTreeFolder(folder, root string) bool {
	// An answer typed at a prompt was not expanded by a shell.
	if folder == "~" || strings.HasPrefix(folder, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			folder = filepath.Join(home, strings.TrimPrefix(folder, "~"))
		}
	}
	cfg, bindable, refused, err := treeAgents()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return false
	}
	for _, line := range refused {
		fmt.Println(line)
	}
	if len(cfg.Agents) == 0 {
		fmt.Println("No agent is connected: after cartographer connect, run", treeBindCommand("<agent>", folder, root))
	}
	ok, bound := true, 0
	for _, agent := range bindable {
		// A bind replaces the folder's binding: an existing one is the person's.
		if _, exists := cfg.StoredWorkspace(agent, folder); exists {
			fmt.Printf("%s already has a binding for this folder, left as it is; to replace it: %s\n", show(agent), treeBindCommand(agent, folder, root))
			continue
		}
		if cmdWorkspaceBind([]string{agent, folder, "--kb", root, "--subtree"}) != 0 {
			ok = false
			continue
		}
		bound++
	}
	if bound > 0 && kbTreeSync() != 0 {
		ok = false
	}
	return ok
}
