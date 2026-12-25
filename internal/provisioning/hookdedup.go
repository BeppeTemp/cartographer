package provisioning

import (
	"fmt"
	"path/filepath"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// repairHookRegistrations leaves one entry per installed Claude Code or Codex
// hook (#2919): a registration is otherwise rewritten only when the hook's
// files change, so the copies an earlier version appended would stay, and a
// hook waiting for approval that lost its entry would stay lost. It registers
// the hook.json on disk, and only when the hook's files are still the ones the
// lockfile records, so nothing unapproved is registered. Entries are counted
// and replaced by hookStrictOwner: anything doubtful is the user's. A hook this
// pass wrote is registered already.
func repairHookRegistrations(m contract.Manifest, opts ApplyOptions, managed []ManagedFile, claudeStrip []string, result *AppliedResult) {
	if opts.Provider != configurator.ProviderClaudeCode && opts.Provider != configurator.ProviderCodex {
		return
	}
	done := map[string]bool{}
	for _, mf := range result.Written {
		if mf.Kind == "hook" {
			done[mf.Name] = true
		}
	}
	for _, mf := range managed {
		if mf.Kind != "hook" || done[mf.Name] || contract.ReservedHookNames[mf.Name] {
			continue
		}
		done[mf.Name] = true
		repairHookRegistration(m, opts, mf.Name, claudeStrip, result)
	}
}

func repairHookRegistration(m contract.Manifest, opts ApplyOptions, name string, claudeStrip []string, result *AppliedResult) {
	entry, ok := hookLockEntry(opts.Lock.Managed, name)
	destRel := contract.DestDirScoped("hook", name, opts.Provider, opts.Scope)
	if !ok || destRel == "" {
		return
	}
	dir := filepath.Join(opts.BaseDir, destRel)
	spec, err := loadHookSpec(dir)
	if err != nil || !hookRegistrationExpected(opts.Provider, dir) {
		return
	}

	// targets[0] is the file the hook is registered in, the others only lose
	// their entry; all are the files any entry of this projection can be in.
	marker, targets := codexHookOwnershipMarker(name), []string{".codex/hooks.json"}
	all := targets
	if opts.Provider == configurator.ProviderClaudeCode {
		marker, all = hookOwnershipMarker(name), claudeSettingsFiles
		switch {
		case claudeStrip != nil:
			targets = claudeStrip
		default:
			targets = claudeSettingsFiles[:1:1]
			if tracked, err := gitTracksFile(opts.BaseDir, ClaudeLocalSettings); err == nil && !tracked {
				targets = claudeSettingsFiles
			}
		}
	}
	owns := hookStrictOwner(opts.BaseDir, marker, expectedHookCommand(opts.Provider, name, spec, dir))
	count := func(rels []string) (n int, ok bool) {
		for _, rel := range rels {
			path := filepath.Join(opts.BaseDir, filepath.FromSlash(rel))
			if !fileExists(path) {
				continue
			}
			settings, err := loadJSONObject(path)
			if err != nil {
				return 0, false // `doctor` reports it
			}
			for _, command := range ownedHookCommands(settings, "") {
				if owns(command) {
					n++
				}
			}
		}
		return n, true
	}
	// A tracked settings.json that registers the hook is never edited for a
	// derived binding, and nothing is written beside it.
	if len(claudeStrip) == 1 && claudeHookRegisteredIn(opts.BaseDir, claudeSettingsFiles[0], name) {
		return
	}
	here, ok := count(targets)
	if !ok {
		return
	}
	restore := false
	if here <= 1 {
		// Nowhere is judged loosely: beside a command of the user's that runs
		// our script (a wrapper, a variable) a second entry would fire twice.
		if namesHook(opts.BaseDir, all, marker) || opts.NoHeal || !hookMayBeRestored(m, opts, name) {
			return
		}
		if opts.Provider == configurator.ProviderCodex {
			// Still registered in config.toml, by a version before D230.
			if _, stray, err := HookRegistrations(opts.BaseDir, opts.Provider, name); err != nil || stray > 0 {
				return
			}
		}
		restore = true
	}
	full := filepath.Join(opts.BaseDir, destRel)
	onDisk, err := contentHashDirManaged(entry, full, ownedPaths(opts.Lock.Managed, entry, destRel))
	if err != nil || entry.MaterializedHash == "" || onDisk != entry.MaterializedHash {
		return
	}

	if !opts.DryRun {
		var warning string
		var registered bool
		if opts.Provider == configurator.ProviderCodex {
			warning, registered, err = registerCodexHookOwned(opts.BaseDir, name, dir, true)
		} else {
			// A file that will refuse the strip refuses the repair as a whole.
			for _, rel := range targets[1:] {
				if n, _ := count([]string{rel}); n > 0 && err == nil {
					err = safewrite.CheckPath(opts.BaseDir, filepath.Join(opts.BaseDir, filepath.FromSlash(rel)))
				}
			}
			// Register first, strip after: a refused write loses nothing.
			if err == nil {
				warning, registered, err = registerHookSettingsOwned(opts.BaseDir, targets[0], name, dir, true)
			}
			if err == nil && registered && len(targets) > 1 {
				err = removeHookEntriesOwned(opts.BaseDir, name, owns, targets[1:]...)
			}
		}
		if err != nil {
			if configurator.ConfigChanged(err) {
				result.ChangedFile = configurator.UnusableConfigPath(err)
			}
			result.Warnings = append(result.Warnings, fmt.Sprintf("hook %q: its registration could not be repaired: %v", name, err))
			return
		}
		if warning != "" {
			result.Warnings = append(result.Warnings, warning)
		}
		if !registered {
			return
		}
	}
	if restore {
		result.Reregistered = append(result.Reregistered, entry)
	} else {
		result.Deduplicated = append(result.Deduplicated, entry)
	}
}

// namesHook reports whether a command in one of the files names the hook of
// this projection (commandOwnedIn). An unreadable file counts as naming it.
func namesHook(baseDir string, rels []string, marker string) bool {
	for _, rel := range rels {
		path := filepath.Join(baseDir, filepath.FromSlash(rel))
		if !fileExists(path) {
			continue
		}
		settings, err := loadJSONObject(path)
		if err != nil || countOwnedIn(settings, marker, baseDir) > 0 {
			return true
		}
	}
	return false
}

// hookLockEntry is the lockfile's entry for the hook name, preferring the one
// that carries a materialized hash.
func hookLockEntry(managed []ManagedFile, name string) (ManagedFile, bool) {
	for _, mf := range managed {
		if mf.Kind == "hook" && mf.Name == name && mf.MaterializedHash != "" {
			return mf, true
		}
	}
	return ManagedFile{}, false
}

// hookMayBeRestored reports whether an installed hook that is registered
// nowhere may be registered again: the manifest still carries it (one on its
// way out does not come back), and it is not the installed content whose
// approval was withdrawn.
func hookMayBeRestored(m contract.Manifest, opts ApplyOptions, name string) bool {
	entry, ok := hookLockEntry(opts.Lock.Managed, name)
	if !ok {
		return false
	}
	for _, a := range m.Artifacts {
		if a.Kind == "hook" && a.Name == name {
			return a.ContentHash != entry.ContentHash || artifactAuthorized(a, opts)
		}
	}
	return false
}
