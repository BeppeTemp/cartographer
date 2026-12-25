package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// checkTrackedInstructionBlocks names each tracked file of a bound folder that
// holds an instructions block, with the command that moves it. One finding per
// file (providers share AGENTS.md): a `tracked` binding settles it as info, and
// its fix re-binds every provider whose mode writes there.
func checkTrackedInstructionBlocks(dir string, cfg *clientconfig.Config, providers []string) []doctorFinding {
	lockFile, _ := provisioning.ReadLockFile(lockFilePath(dir))
	var out []doctorFinding
	at := map[string]int{}
	binds := map[string][]string{}
	for _, provider := range providers {
		if cfg.WorkspaceScope(provider) != clientconfig.ScopeWorkspace {
			continue
		}
		std := provisioning.ProjectDestination("instructions", "", configurator.Provider(provider))
		if std == "" {
			continue
		}
		for _, w := range cfg.WorkspaceBindings(provider) {
			tracked, err := provisioning.TrackedPaths(w.Path)
			if err != nil || len(tracked) == 0 {
				continue
			}
			mode := w.InstructionsMode()
			dest, skipped := localInstructions(provider, w.Path, mode, w.Derived)
			if dest == "" && skipped == "" {
				dest = std
			}
			files := []string{dest, std}
			switch configurator.Provider(provider) {
			case configurator.ProviderClaudeCode:
				files = append(files, provisioning.ClaudeLocalInstructions)
			case configurator.ProviderAntigravity:
				files = append(files, provisioning.AntigravityLocalInstructions)
			}
			lock := lockFile.ForProjection(provisioning.Projection{Provider: provider, Workspace: w.Path})
			seenRel := map[string]bool{}
			for _, rel := range files {
				if rel == "" || !tracked[rel] || seenRel[rel] {
					continue
				}
				seenRel[rel] = true
				path := filepath.Join(w.Path, filepath.FromSlash(rel))
				begins, _, err := provisioning.InstructionsBlockMarkers(path)
				if err != nil || begins == 0 {
					continue
				}
				recorded, local := provisioning.RecordsBlock(configurator.Provider(provider), lock, rel)
				syncRemoves := recorded && (mode == clientconfig.InstructionsNone || !local)
				// A `tracked` binding writes dest alone: a block elsewhere is left over.
				leftover := mode == clientconfig.InstructionsTracked && rel != dest
				f := trackedBlockFinding(provider, path, w, mode, syncRemoves, leftover)
				if mode == clientconfig.InstructionsTracked && !w.Derived && rel == dest {
					binds[path] = append(binds[path], localBindCommand(provider, w))
				}
				switch i, seen := at[path]; {
				case !seen:
					at[path] = len(out)
					out = append(out, f)
				case out[i].Severity == doctorWarning && f.Severity == doctorInfo:
					out[i] = f
				}
			}
		}
	}
	for path, cmds := range binds {
		out[at[path]].Fix = strings.Join(append(cmds, "cartographer sync"), " && ")
	}
	return out
}

// localBindCommand re-binds w in `local` mode, repeating its other options: a
// rebind resets them.
func localBindCommand(provider string, w clientconfig.WorkspaceBinding) string {
	opt := w
	opt.Instructions = clientconfig.InstructionsLocal
	opt.Derived = false
	cmd := bindCommand(provider, w.Path, opt)
	if w.Worktrees && !w.Derived {
		cmd += " --worktrees"
	}
	return cmd + " --instructions " + clientconfig.InstructionsLocal
}

// trackedBlockFinding is the finding of one file and the binding it is under.
// syncRemoves: the next sync takes the block out of it. leftover: the binding
// does not write there.
func trackedBlockFinding(provider, path string, w clientconfig.WorkspaceBinding, mode string, syncRemoves, leftover bool) doctorFinding {
	f := doctorFinding{Check: "instructions_tracked", Severity: doctorInfo, Path: path, Fix: localBindCommand(provider, w) + " && cartographer sync"}
	byHand := "delete the lines from `<!-- cartographer:instructions:begin` to `<!-- cartographer:instructions:end -->` by hand"
	switch {
	case w.Derived:
		// Its sync keeps a tracked block the lock forgot: no command moves it.
		f.Severity = doctorWarning
		f.Fix = byHand
		f.Message = fmt.Sprintf("%s: git tracks this file and it holds an instructions block; a binding derived from a KB never edits a tracked file, so `cartographer sync` leaves it", provider)
		return f
	case mode != clientconfig.InstructionsTracked || leftover:
		f.Severity = doctorWarning
		if syncRemoves {
			f.Fix = "cartographer sync"
			f.Message = fmt.Sprintf("%s: git tracks this file and it holds an instructions block left over from before the %s mode: `cartographer sync` removes it", provider, mode)
			return f
		}
		f.Fix = byHand + ", or, if the file is only Cartographer's, `git -C " + shellPath(w.Path) + " rm --cached " + shellPath(gitRel(w.Path, path)) + "`"
		f.Message = fmt.Sprintf("%s: git tracks this file and it holds an instructions block; `cartographer sync` does not edit this tracked file, so it stays", provider)
		return f
	case w.Instructions == "":
		f.Message = fmt.Sprintf("%s: git tracks this file and it holds the instructions block; the binding predates `--instructions`", provider)
	default:
		f.Message = fmt.Sprintf("%s: git tracks this file and it holds the instructions block, as the binding asks (--instructions tracked)", provider)
	}
	if _, skipped := localInstructions(provider, w.Path, clientconfig.InstructionsLocal, false); skipped != "" {
		f.Message += "; the fix removes the block, and this client then gets no instructions there"
	} else {
		f.Message += "; the fix moves the block out of it"
	}
	return f
}

// gitRel is path as git names it under root.
func gitRel(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}
