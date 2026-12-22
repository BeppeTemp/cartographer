// bootstrap.go (D60) — the "cartographer-bootstrap" hook: a synthetic artifact,
// generated entirely by the client (not by the server/KB manifest), that at
// session start silently runs `cartographer sync` so the LLM agent
// always starts aligned with the server, without the user having to run `sync`
// by hand. See D60, docs/sync.md §Layer 1.
//
// EnsureBootstrapHook reuses exactly the D57 (Claude settings.json), D58 (Codex
// config.toml) and D59 (OpenCode plugin) registration primitives used by Apply
// for KB hooks — same hook.json schema + script in a dedicated directory, same
// idempotence. The only difference is that here the directory is not populated
// by reading files from the KB (copyArtifactFiles) but by writing the two
// generated files directly (bootstrapHookJSON, bootstrapScriptContent).

package provisioning

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// bootstrapScriptName and bootstrapScriptContent are platform-dependent, in
// bootstrapscript_unix.go and bootstrapscript_windows.go: a POSIX shell script
// is not executable on Windows in any sense the operating system recognises.

// bootstrapHookJSON renders the hook.json content the bootstrap hook's directory
// is materialized with — same shape KB hooks use (readHookSpec/HookSpec), so
// registerHookSettings/registerCodexHook/registerOpenCodePlugin work on it
// completely unmodified. SessionStart has no matcher semantics in any of the three
// engines, so Matcher is left empty.
func bootstrapHookJSON() []byte {
	data, err := json.Marshal(contract.HookSpec{Event: "SessionStart", Command: "./" + bootstrapScriptName})
	if err != nil {
		// HookSpec is a plain struct of strings: Marshal cannot fail on it.
		panic(err)
	}
	return data
}

// EnsureBootstrapHook materializes and registers the cartographer-bootstrap hook
// (D60) for provider under baseDir, and returns lock with its ManagedFile entries
// refreshed (any previous bootstrap entries replaced — idempotent, safe to call on
// every `connect`/`sync`). Independent of any server manifest: this is what lets
// the hook install even when the server is unreachable at connect time, and what
// lets a later session self-heal once it comes back.
//
// A provider that cannot run a hook at session start is a no-op here, lock
// returned unchanged: one with no hook cell
// (DestDir("hook", _, p) == ""), and crush, which has one but no
// session-start event (noSessionStartEvent). They sync on the scheduled trigger instead
// (D140). Kiro gets the hook, which fires only in some of its sessions
// (SessionHookLimit, D300).
//
// dryRun performs no I/O and simulates the resulting paths (mirrors Apply's own
// DryRun contract) — used by `connect --dry-run`/`sync --dry-run`.
//
// The returned Lock is meant to be persisted by the caller (merged into the v2
// LockFile) — from then on PruneManaged/`cartographer disconnect` remove the
// bootstrap hook's files and provider-native registration exactly like any
// KB-provided hook, no new removal code needed (see ComputeDiff/Apply for how the
// reserved name is protected from being flagged as a server-driven orphan in the
// meantime).
func EnsureBootstrapHook(baseDir string, provider configurator.Provider, lock Lock, dryRun bool) (Lock, error) {
	if !SupportsSessionHook(provider) {
		return lock, nil
	}
	return ensureSyntheticHook(baseDir, provider, lock, bootstrapHookFor(provider), dryRun)
}

// syntheticHook is a hook generated entirely by the client (bootstrap, D60;
// write-findings, D353): its two files are constants, not read from a KB.
// ensureSyntheticHook is the one code path that materializes them, so both go
// through the same no-follow writers, registration and lock bookkeeping.
type syntheticHook struct {
	name          string
	hookJSON      func() []byte
	scriptName    string
	scriptContent string
	contentHash   string
	// warningBlocks makes a non-fatal registration warning fatal when the
	// provider's mechanism says so (warningBlocksBootstrap): true for the
	// bootstrap hook only, whose event is always mapped.
	warningBlocks bool
}

func bootstrapHookFor(provider configurator.Provider) syntheticHook {
	content := bootstrapScriptContentFor(provider)
	return syntheticHook{
		name:          contract.BootstrapHookName,
		hookJSON:      bootstrapHookJSON,
		scriptName:    bootstrapScriptName,
		scriptContent: content,
		contentHash:   contentHashBytes(append(bootstrapHookJSON(), []byte(content)...)),
		warningBlocks: true,
	}
}

func ensureSyntheticHook(baseDir string, provider configurator.Provider, lock Lock, h syntheticHook, dryRun bool) (Lock, error) {
	destRel := contract.DestDir("hook", h.name, provider)
	if !dryRun && provider == configurator.ProviderClaudeCode {
		if err := adoptCreatedSettings(baseDir, lock.Managed); err != nil {
			return Lock{}, err
		}
	}

	var relPaths []string
	if dryRun {
		relPaths = []string{
			filepath.Join(destRel, "hook.json"),
			filepath.Join(destRel, h.scriptName),
		}
		if pluginRel := HookPluginRelPath(provider, h.name, contract.ScopeGlobal); pluginRel != "" {
			relPaths = append(relPaths, pluginRel)
		}
	} else {
		fullDestDir := filepath.Join(baseDir, destRel)
		if err := mkdirAllNoFollow(baseDir, fullDestDir, 0o755); err != nil {
			return Lock{}, fmt.Errorf("provisioning: mkdir %s: %w", fullDestDir, err)
		}
		hookJSONPath := filepath.Join(fullDestDir, "hook.json")
		if err := writeFileAtomicNoFollow(baseDir, hookJSONPath, h.hookJSON(), 0o644); err != nil {
			return Lock{}, fmt.Errorf("provisioning: write %s: %w", hookJSONPath, err)
		}
		scriptPath := filepath.Join(fullDestDir, h.scriptName)
		if err := writeFileAtomicNoFollow(baseDir, scriptPath, []byte(h.scriptContent), 0o755); err != nil {
			return Lock{}, fmt.Errorf("provisioning: write %s: %w", scriptPath, err)
		}
		// WriteFile applies the mode only on creation: a pre-existing
		// script (e.g. written 0600 by an earlier version) would stay
		// non-executable → Permission denied on every run.
		//
		// Guarded on the one place that knows whether this filesystem has an
		// execute bit (internal/execbit). Where it has none, os.Chmod only
		// toggles the read-only attribute and returns nil: keeping the call
		// would be a line that claims to grant something it cannot, and the
		// error it could return would be about a permission that does not exist.
		// The atomic writer keeps an existing file's mode and writes nothing
		// when the bytes are the same, so chmod only when the mode is wrong:
		// an untouched file keeps its mtime (a client's watcher stays asleep).
		if execbit.Supported {
			if info, err := os.Stat(scriptPath); err != nil || info.Mode().Perm() != 0o755 {
				if err := os.Chmod(scriptPath, 0o755); err != nil {
					return Lock{}, fmt.Errorf("provisioning: chmod %s: %w", scriptPath, err)
				}
			}
		}
		relPaths = []string{
			filepath.Join(destRel, "hook.json"),
			filepath.Join(destRel, h.scriptName),
		}

		// Register in the provider's native mechanism, reusing exactly the
		// D57/D58/D59 primitives — the very same code Apply uses for KB
		// hooks, with the hook.json just written above acting as the bridge.
		if mechanism, ok := mechanismFor(provider); ok {
			pluginRel, warning, _, err := mechanism.register(baseDir, h.name, fullDestDir, contract.ScopeGlobal)
			if err != nil {
				return Lock{}, err
			}
			if warning != "" && h.warningBlocks && mechanism.warningBlocksBootstrap && !strings.Contains(warning, openCodeVersionUnreadableMarker) {
				return Lock{}, fmt.Errorf("provisioning: %s hook: %s", h.name, warning)
			}
			if pluginRel != "" {
				relPaths = append(relPaths, pluginRel)
			}
		}
	}

	// The hash of what is on disk (D138), so on-disk verification (D139) and
	// `cartographer doctor` (D143) cover the hook like any other managed
	// artifact instead of reporting it as unverifiable forever. It is
	// computed from the same constants written above, never read back, and a
	// dry run records nothing: there is nothing on disk to describe.
	materializedHash := ""
	if !dryRun {
		materializedHash = contract.HashArtifactFiles([]contract.ArtifactFile{
			{Path: "hook.json", Content: h.hookJSON()},
			{Path: h.scriptName, Content: []byte(h.scriptContent), Executable: true},
		})
	}

	managed := make([]ManagedFile, 0, len(relPaths))
	for _, rp := range relPaths {
		managed = append(managed, ManagedFile{
			Kind:             "hook",
			Name:             h.name,
			Path:             filepath.ToSlash(rp), // lock keys are slash form on every host
			ContentHash:      h.contentHash,
			MaterializedHash: materializedHash,
			// The one file hashed as executable above. Recorded like any other
			// artifact's, so a client whose filesystem has no execute bit can
			// still reproduce this hash (ManagedFile.ExecutablePaths).
			ExecutablePaths: []string{h.scriptName},
		})
	}

	// The hook's entries replace the old ones where the first of them sat, and
	// are appended only the first time: Apply keeps its client-owned entries in
	// place, so moving them to the end here would reorder the lockfile on the
	// sync after any rewrite, with nothing recorded having changed (#1235).
	newManaged := make([]ManagedFile, 0, len(lock.Managed)+len(managed))
	placed := false
	for _, mf := range lock.Managed {
		if mf.Kind == "hook" && mf.Name == h.name {
			if !placed {
				newManaged = append(newManaged, managed...)
				placed = true
			}
			continue
		}
		newManaged = append(newManaged, mf)
	}
	if !placed {
		newManaged = append(newManaged, managed...)
	}
	lock.Managed = newManaged
	return lock, nil
}

// hookMechanism describes how a provider registers a materialized hook in its
// own configuration (D137): claude patches settings.json (D57), codex its
// hooks.json (D230), opencode generates a plugin JS
// file that *is* the registration (D59), kiro its own standalone hook file
// (D300). A provider absent from hookMechanisms has no hook mechanism at all,
// and its "hook" cell in destinationMatrix is unsupported, so nothing reaches
// here for it.
type hookMechanism struct {
	// settingsFile is the provider-native file the registration is written
	// into, relative to the base dir. Empty when the registration is a
	// generated artifact of its own (opencode).
	settingsFile []string
	// pluginPath derives that generated artifact's path, relative to the base
	// dir. Nil when the provider has none.
	pluginPath func(name string, scope contract.Scope) string
	// noSessionStartEvent marks a provider whose hook engine has no event
	// firing once at session start. It registers KB hooks normally, but the
	// bootstrap hook (D60) cannot exist for it: its trigger is the scheduled
	// timer instead (D140). True for crush (only PreToolUse fires, D363): its six
	// events other than PreToolUse do not fire, so there is no session-start event.
	// Antigravity gained SessionStart in D1007.
	noSessionStartEvent bool
	// warningBlocksBootstrap makes a non-fatal warning fatal for the
	// bootstrap hook specifically. True for providers whose SessionStart is
	// always mapped (openCodeHookEvents, antigravityHookEvents, pi, cline): a
	// warning there means the mapping regressed or hook metadata broke, and
	// silently leaving the bootstrap hook unregistered is worse than failing.
	// Codex's warning is a D99 repair notice, informational.
	warningBlocksBootstrap bool
	// sessionHookLimit names the only sessions the bootstrap hook fires in,
	// when the client has session modes that run no hooks at all; empty when
	// it fires in every session. A provider with a limit still has its
	// bootstrap hook installed, and the scheduled timer is still advised for
	// it (SessionHookLimit), because a sync that runs only in some sessions
	// is not a trigger an operator can rely on (D300).
	sessionHookLimit string
	// sharedDispatcher marks a mechanism whose registration is a dispatcher
	// shared by every client of the family, which reads the hooks of every root
	// it is given (Cline, clinedispatch.go). Only such a base lets a plugin provider
	// contribute a hook directory: the generator takes no directory of its own.
	sharedDispatcher bool
	// writeFindingsHook marks a provider whose PostToolUse feedback channel
	// was verified, so the write-findings hook (D353) is installed for it. The
	// channel is per provider (writeFindingsCommandArgs): exit 2 + stderr for
	// Claude Code, additionalContext on stdout for Codex (D361). Declared,
	// never inferred: a client is added by a probe of its payload, matcher and
	// feedback semantics.
	writeFindingsHook bool
	// register performs the registration, returning the relative path of any
	// generated artifact (so it is tracked as a managed file) plus any
	// non-fatal warning for the caller to surface. registered is false when
	// the registrar skipped the hook (no usable hook.json, an event the client
	// never fires): nothing was written, so a registration left by an earlier
	// version of the hook is stale and the caller strips it.
	register func(baseDir, name, fullDestDir string, scope contract.Scope) (relPath, warning string, registered bool, err error)
}

// claudeHookRegistrar registers a Claude Code hook in the settings file
// settingsRel names ("" for settings.json; see registerHookSettings).
func claudeHookRegistrar(settingsRel string) func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
	file := settingsRel
	if file == "" {
		file = "settings.json"
	}
	return func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
		warning, registered, err := registerHookSettings(baseDir, settingsRel, name, fullDestDir)
		if err != nil {
			return "", "", false, fmt.Errorf("provisioning: register hook %s in %s: %w", name, file, err)
		}
		return "", warning, registered, nil
	}
}

// claudeMovingRegistrar is the registrar of a derived Claude Code projection
// (#1198): it registers the hook in strip[0], then strips it from the other
// settings files it may edit (strip[1:], an untracked settings.json), in that
// order, so a refused write or a process that dies between them leaves the hook
// registered (#2919). A hook a tracked settings.json still registers is left
// there, with a warning, and not registered twice.
func claudeMovingRegistrar(strip []string) func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
	register := claudeHookRegistrar(strip[0])
	return func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
		if len(strip) == 1 && claudeHookRegisteredIn(baseDir, claudeSettingsFiles[0], name) {
			return "", fmt.Sprintf("hook %q: still registered in the tracked %s by an earlier version, so not registered in %s; remove that entry (`cartographer doctor`)", name, claudeSettingsFiles[0], strip[0]), true, nil
		}
		// A file that will refuse the strip refuses the move as a whole, or
		// the hook would fire from both.
		for _, rel := range strip[1:] {
			if claudeHookRegisteredIn(baseDir, rel, name) {
				if err := safewrite.CheckPath(baseDir, filepath.Join(baseDir, filepath.FromSlash(rel))); err != nil {
					return "", "", false, err
				}
			}
		}
		rel, warning, registered, err := register(baseDir, name, fullDestDir, scope)
		if err != nil || !registered || len(strip) == 1 {
			return rel, warning, registered, err
		}
		if err := removeHookEntries(baseDir, name, strip[1:]...); err != nil {
			return "", "", false, err
		}
		return rel, warning, registered, nil
	}
}

var hookMechanisms = map[configurator.Provider]hookMechanism{
	configurator.ProviderClaudeCode: {
		settingsFile:      []string{".claude", "settings.json"},
		writeFindingsHook: true,
		register:          claudeHookRegistrar(""),
	},
	configurator.ProviderCodex: {
		settingsFile: []string{".codex", "hooks.json"},
		// Trap (D361): Codex must NOT get the Claude channel. On exit 2 it
		// replaces the tool result the model sees with the stderr text, and the
		// agent, reading a failed call, repeats the write and loses its
		// content_hash. The hook uses `--channel context` (additionalContext).
		writeFindingsHook: true,
		register: func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
			warning, registered, err := registerCodexHook(baseDir, name, fullDestDir)
			if err != nil {
				return "", "", false, fmt.Errorf("provisioning: register hook %s in hooks.json: %w", name, err)
			}
			return "", warning, registered, nil
		},
	},
	configurator.ProviderOpenCode: {
		pluginPath:             openCodePluginRelPath,
		warningBlocksBootstrap: true,
		// writeFindingsHook stays false: support depends on the installed major
		// (SupportsWriteFindingsHook, D362) and the hook is a dedicated plugin.
		register: func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
			// Unlike claude/codex (patching an existing shared file), here the
			// registration produces a NEW dedicated file (the generated
			// plugin, D59) — the caller appends it to the managed files so it
			// is pruned like any other, not left as a silent side effect.
			//
			// openCodePluginRelPath prefixes with "cartographer-"
			// unconditionally (same helper every KB hook uses) — for
			// BootstrapHookName ("cartographer-bootstrap") that yields a
			// double-prefixed file name. Documented, deliberate (D60):
			// reusing the shared helper verbatim keeps registration and
			// removal (removeOpenCodePlugin, driven by PruneManaged/mf.Name)
			// on the exact same path-derivation logic.
			pluginRel, warning, registered, err := registerOpenCodePlugin(baseDir, name, fullDestDir, scope)
			if err != nil {
				return "", "", false, fmt.Errorf("provisioning: register hook %s as opencode plugin: %w", name, err)
			}
			return pluginRel, warning, registered, nil
		},
	},
	configurator.ProviderAntigravity: {
		settingsFile:           []string{".gemini", "config", "hooks.json"},
		warningBlocksBootstrap: true,
		register: func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
			warning, registered, err := registerAntigravityHook(baseDir, name, fullDestDir)
			if err != nil {
				return "", "", false, fmt.Errorf("provisioning: register hook %s in Antigravity hooks.json: %w", name, err)
			}
			return "", warning, registered, nil
		},
	},
	configurator.ProviderCrush: {
		settingsFile: []string{".config", "crush", "crush.json"},
		// Probed on v0.98.0 (D363): of six events only PreToolUse fires, so there
		// is no session-start event, and no PostToolUse for the write-findings hook.
		noSessionStartEvent: true,
		register: func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
			warning, registered, err := registerCrushHook(baseDir, name, fullDestDir)
			if err != nil {
				return "", "", false, fmt.Errorf("provisioning: register hook %s in crush.json: %w", name, err)
			}
			return "", warning, registered, nil
		},
	},
	configurator.ProviderCopilot: {
		// A dedicated file of our own, never ~/.copilot/settings.json (D676).
		// It is returned as a managed file, so it is pruned like OpenCode's
		// generated plugin.
		pluginPath:        copilotHookRelPath,
		writeFindingsHook: true,
		register: func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
			rel, warning, registered, err := registerCopilotHook(baseDir, name, fullDestDir)
			if err != nil {
				return "", "", false, fmt.Errorf("provisioning: register hook %s as a Copilot hook file: %w", name, err)
			}
			return rel, warning, registered, nil
		},
	},
	configurator.ProviderPi: {
		// A generated extension of our own per hook, returned as a managed
		// file so it is pruned (probed on Pi 1.5.0: session_start fires in
		// every session, -p included, so no timer is advised). SessionStart is
		// always mapped: a warning for the bootstrap hook would be a regression.
		pluginPath:             func(name string, _ contract.Scope) string { return piExtensionRelPath(name) },
		writeFindingsHook:      true,
		warningBlocksBootstrap: true,
		register: func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
			rel, warning, registered, err := registerPiHook(baseDir, name, fullDestDir)
			if err != nil {
				return "", "", false, fmt.Errorf("provisioning: register hook %s as a Pi extension: %w", name, err)
			}
			return rel, warning, registered, nil
		},
	},
	configurator.ProviderCline: {
		warningBlocksBootstrap: true,
		sharedDispatcher:       true,
		// No generated file per hook and no shared settings file: the
		// registration is the per-event dispatcher in Documents/Cline/Hooks,
		// derived from the hooks on disk (registerClineHook), so there is no
		// pluginPath and no settingsFile. warningBlocksBootstrap is true: SessionStart
		// is always mapped, so a warning for the bootstrap hook (a user's own
		// TaskStart file, cartographer not on PATH) means it will never run, and
		// the bootstrap must fail instead of recording it as installed.
		// writeFindingsHook stays false until probe P2 shows that
		// postToolUse.result carries the response text.
		register: func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
			rel, warning, registered, err := registerClineHook(baseDir, name, fullDestDir)
			if err != nil {
				return "", "", false, fmt.Errorf("provisioning: register hook %s as a Cline dispatcher: %w", name, err)
			}
			return rel, warning, registered, nil
		},
	},
	configurator.ProviderKiro: {
		settingsFile: kiroHooksRelPath,
		// Probed on 2.26.1 and 2.27.0: the standalone hook files load only
		// in the V3 TUI. Plain `kiro-cli chat` (whose interactive UI is the
		// new TUI since 2.27.0, over the v2 engine) and every
		// --no-interactive run never build the hook cache.
		sessionHookLimit: "kiro-cli chat --v3 --tui",
		register: func(baseDir, name, fullDestDir string, scope contract.Scope) (string, string, bool, error) {
			warning, registered, err := registerKiroHook(baseDir, name, fullDestDir)
			if err != nil {
				return "", "", false, fmt.Errorf("provisioning: register hook %s in Kiro cartographer.json: %w", name, err)
			}
			return "", warning, registered, nil
		},
	},
}

// checkHookRegistrationTarget refuses, before anything is written for a hook,
// a registration target (the provider's shared settings file, or its generated
// plugin file) that sits behind a symlink or any other non-plain path, with the
// ErrSymlinkDestination the registrar itself would return. destRel is the
// hook's destination directory: a workspace hook registers elsewhere than a
// global one (Antigravity's .agents/hooks.json, Crush's .crush.json), and the
// registrars pick the file from that same path. A provider with no mechanism
// has nothing to check.
func checkHookRegistrationTarget(baseDir string, provider configurator.Provider, name, destRel string, scope contract.Scope) error {
	if _, ok := mechanismFor(provider); !ok {
		return nil
	}
	if contract.NativeProvider(provider) == configurator.ProviderCline {
		// The dispatchers live in the Documents folder, which may sit outside the
		// base dir (a redirected Windows folder) or be a link of the user's own:
		// the walk is rooted there, so Documents itself is exempt and a link at
		// Cline or Cline/Hooks is refused before any hook file is written.
		docs := clineDocumentsDir(baseDir)
		if err := safewrite.CheckPath(docs, clineHooksDir(baseDir)); err != nil {
			return fmt.Errorf("provisioning: register hook %s: %w", name, err)
		}
	}
	for _, full := range hookRegistrationTargets(baseDir, provider, name, destRel, scope) {
		if err := safewrite.CheckPath(baseDir, full); err != nil {
			return fmt.Errorf("provisioning: register hook %s: %w", name, err)
		}
	}
	return nil
}

// hookRegistrationTargets lists the files a hook's registration writes under
// baseDir (the settings file, the generated plugin file), for the guard above
// and for a dry run's "would write through symlink" notes.
func hookRegistrationTargets(baseDir string, provider configurator.Provider, name, destRel string, scope contract.Scope) []string {
	m, ok := mechanismFor(provider)
	if !ok {
		return nil
	}
	var targets []string
	switch {
	case provider == configurator.ProviderAntigravity:
		targets = append(targets, antigravityHooksPath(baseDir, destRel))
	case provider == configurator.ProviderCrush:
		targets = append(targets, crushSettingsPath(baseDir, destRel))
	case len(m.settingsFile) > 0:
		targets = append(targets, filepath.Join(baseDir, filepath.Join(m.settingsFile...)))
	}
	if m.pluginPath != nil {
		targets = append(targets, filepath.Join(baseDir, filepath.FromSlash(m.pluginPath(name, scope))))
	}
	return targets
}

// hookInLock reports whether the previous lock owns a file of the hook name.
func hookInLock(managed []ManagedFile, name string) bool {
	for _, mf := range managed {
		if mf.Kind == "hook" && mf.Name == name {
			return true
		}
	}
	return false
}

// SupportsSessionHook reports whether the bootstrap hook (D60) can run at
// session start for this provider: it needs both a destination for the hook's
// files and a native registration mechanism. A provider without one syncs
// only on demand, or on the scheduled trigger (D140,
// `cartographer service sync-timer install`).
func SupportsSessionHook(provider configurator.Provider) bool {
	if contract.DestDir("hook", contract.BootstrapHookName, provider) == "" {
		return false
	}
	m, ok := mechanismFor(provider)
	return ok && !m.noSessionStartEvent
}

// SessionHookLimit names the only sessions in which provider's bootstrap hook
// fires, or "" when it fires in every session (or the provider has none — see
// SupportsSessionHook). A non-empty limit means the hook is installed and the
// scheduled timer is still needed for every other session (D300).
func SessionHookLimit(provider configurator.Provider) string {
	if !SupportsSessionHook(provider) {
		return ""
	}
	m, _ := mechanismFor(provider)
	return m.sessionHookLimit
}

// HookRegistrationFile returns the provider-native file a hook registration is
// written into, relative to the client base dir, or "" when the provider
// registers through a generated artifact instead (or has no hook mechanism).
// Exported for the client's own output: `cartographer sync` reports where a
// hook was registered.
func HookRegistrationFile(provider configurator.Provider) string {
	m, ok := mechanismFor(provider)
	if !ok || len(m.settingsFile) == 0 {
		return ""
	}
	return filepath.Join(m.settingsFile...)
}

// HookRegistrationFileScoped is HookRegistrationFile with the scope axis: a
// project-scope Antigravity hook registers in .agents/hooks.json rather than
// .gemini/config/hooks.json. Other providers delegate to HookRegistrationFile.
func HookRegistrationFileScoped(provider configurator.Provider, scope contract.Scope) string {
	if provider == configurator.ProviderAntigravity && scope == contract.ScopeProject {
		return filepath.FromSlash(antigravityProjectHooksRel)
	}
	return HookRegistrationFile(provider)
}

// HookPluginRelPath returns the path, relative to the client base dir, of the
// dedicated registration artifact this provider generates for hook name — or
// "" when it registers into a shared settings file instead.
func HookPluginRelPath(provider configurator.Provider, name string, scope contract.Scope) string {
	m, ok := mechanismFor(provider)
	if !ok || m.pluginPath == nil {
		return ""
	}
	return m.pluginPath(name, scope)
}

// SyntheticHookDryRunNotes lists, for a dry run, the "would write through
// symlink X -> Y" notes of the bootstrap and write-findings hooks of provider:
// their files and their registration targets (providers.<provider>.allow_symlinks).
func SyntheticHookDryRunNotes(baseDir string, provider configurator.Provider) []string {
	hooks := []syntheticHook{bootstrapHookFor(provider)}
	if SupportsWriteFindingsHook(provider) {
		hooks = append(hooks, writeFindingsSyntheticFor(provider))
	}
	var notes []string
	for _, h := range hooks {
		destRel := contract.DestDir("hook", h.name, provider)
		paths := hookRegistrationTargets(baseDir, provider, h.name, destRel, contract.ScopeGlobal)
		paths = append(paths, filepath.Join(baseDir, destRel, "hook.json"), filepath.Join(baseDir, destRel, h.scriptName))
		for _, p := range paths {
			notes = appendFollowedLinkNotes(notes, baseDir, p)
		}
	}
	return notes
}
