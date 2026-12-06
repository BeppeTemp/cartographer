package provisioning

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// Copilot CLI and VS Code Copilot-harness hooks (D676). Probed on copilot 1.0.94
// and, same payload, on VS Code 1.145.2: a file
// ~/.copilot/hooks/<file>.json, {"version":1,"hooks":{"<event>":[{"type":
// "command","bash":…,"powershell":…}]}}, fires. Cartographer owns one such file
// per hook ("cartographer-<hook>.json") and never edits ~/.copilot/settings.json,
// which also accepts inline hooks but carries the user's own configuration.
//
// Copilot has no matcher: a hook fires for every tool. A KB hook that declares
// one is therefore not registered, because registering it would change what it
// means (the write-findings hook declares none for Copilot and filters by tool
// name in its command, cmd/cartographer/hook.go).

// Copilot parses every *.json below ~/.copilot/hooks/, subdirectories included,
// so only registrations live there; the hooks' own files are materialized under
// copilotFilesPrefix (the destinationMatrix hook cell). A trusted workspace has
// the same split under .github (projectDestinationMatrix). VS Code 1.145.2
// fires .github/hooks/*.json beside the global files, so a hook registered in
// both scopes runs twice, as it does for the other providers (docs/sync.md).
const (
	copilotHooksPrefix        = ".copilot/hooks/"
	copilotFilesPrefix        = ".copilot/cartographer-hooks/"
	copilotProjectHooksPrefix = ".github/hooks/"
	copilotProjectFilesPrefix = ".github/cartographer-hooks/"
)

// copilotHookEvents maps the hook.json vocabulary to Copilot's event names.
// Only the three events that were probed to fire are claimed (HookEventReach).
var copilotHookEvents = map[string]string{
	"SessionStart": "sessionStart",
	"PreToolUse":   "preToolUse",
	"PostToolUse":  "postToolUse",
}

// copilotHookRelPath is the registration file, relative to the base dir. Slash
// form: it is recorded in the lockfile beside every other destination.
func copilotHookRelPath(hookName string, scope contract.Scope) string {
	prefix := copilotHooksPrefix
	if scope == contract.ScopeProject {
		prefix = copilotProjectHooksPrefix
	}
	return prefix + "cartographer-" + hookName + ".json"
}

// copilotHookScope is the scope of the hook whose files are at hookRel (a path
// relative to the base dir): the workspace layer when they sit under .github.
func copilotHookScope(hookRel string) contract.Scope {
	if strings.HasPrefix(filepath.ToSlash(hookRel), copilotProjectFilesPrefix) {
		return contract.ScopeProject
	}
	return contract.ScopeGlobal
}

// registerCopilotHook writes hookName's registration file and returns its
// relative path (empty when nothing was written) and a non-fatal warning.
func registerCopilotHook(baseDir, hookName, fullDestDir string) (relPath, warning string, registered bool, err error) {
	spec, specErr := loadHookSpec(fullDestDir)
	if specErr != nil {
		return "", hookSpecWarning(hookName, configurator.ProviderCopilot, specErr), false, nil
	}
	if w, skip := hookEventWarning(hookName, configurator.ProviderCopilot, spec.Event); skip {
		return "", w, false, nil
	}
	event, ok := copilotHookEvents[spec.Event]
	if !ok {
		return "", fmt.Sprintf("hook %q: copilot: event %q has no Copilot equivalent; files were installed but the hook was not registered", hookName, spec.Event), false, nil
	}
	if strings.TrimSpace(spec.Matcher) != "" {
		return "", fmt.Sprintf("hook %q: copilot: Copilot has no matcher, so a hook with matcher %q would fire for every tool; files were installed but the hook was not registered", hookName, spec.Matcher), false, nil
	}

	command := resolveHookCommand(spec.Command, fullDestDir)
	// bash runs through a POSIX shell on Windows too (backslashes would be
	// eaten, D267); powershell keeps the host's spelling and needs the call
	// operator in front of a quoted executable.
	powershell := command
	if strings.HasPrefix(powershell, `'`) {
		// A POSIX-quoted executable: PowerShell quotes an apostrophe by doubling
		// it, not with '\''.
		bin, rest, hasRest := contract.SplitHookCommand(powershell)
		powershell = "& '" + strings.ReplaceAll(contract.UnquoteHookToken(bin), `'`, `''`) + "'"
		if hasRest {
			powershell += " " + rest
		}
	} else if strings.HasPrefix(powershell, `"`) {
		powershell = "& " + powershell
	}
	content, err := json.MarshalIndent(map[string]any{
		"version": 1,
		"hooks": map[string]any{
			event: []any{map[string]any{
				"type":       "command",
				"bash":       posixShellHookCommand(command, hookHostWindows),
				"powershell": powershell,
			}},
		},
	}, "", "  ")
	if err != nil {
		return "", "", false, err
	}

	rel := copilotHookRelPath(hookName, copilotHookScope(crushHookRel(baseDir, fullDestDir)))
	fullPath := filepath.Join(baseDir, filepath.FromSlash(rel))
	if err := mkdirAllNoFollow(baseDir, filepath.Dir(fullPath), 0o755); err != nil {
		return "", "", false, fmt.Errorf("provisioning: mkdir %s: %w", filepath.Dir(fullPath), err)
	}
	if err := writeFileAtomicNoFollow(baseDir, fullPath, append(content, '\n'), 0o644); err != nil {
		return "", "", false, fmt.Errorf("provisioning: write copilot hook file %s: %w", fullPath, err)
	}
	return rel, "", true, nil
}

// removeCopilotHookAt deletes hookName's registration file in the scope of
// hookRel (the managed path of one of its files); absent is fine (an
// unregistered event or matcher never wrote one).
func removeCopilotHookAt(baseDir, hookName, hookRel string) error {
	fullPath := filepath.Join(baseDir, filepath.FromSlash(copilotHookRelPath(hookName, copilotHookScope(hookRel))))
	if err := safewrite.Remove(baseDir, fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
