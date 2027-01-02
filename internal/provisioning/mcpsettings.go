// mcpsettings.go (D69, WP3/WP4) — merges a third-party MCP server
// (mcp/<name>.json in a KB) into each provider's native config file, with
// per-name markers/ownership so multiple MCP servers (and Cartographer's own
// entry, written by `cartographer connect` via internal/configurator) coexist
// in the same file without stepping on each other.
//
// Mirror of hooksettings.go: claude/opencode/kiro are a JSON merge (via
// loadJSONObject/saveJSONObject and configurator.MergeMCPEmission, which knows
// the shape each provider reads); codex is a per-name marker-delimited TOML
// block (blocktext), distinct from the un-named "cartographer:mcp:begin/end"
// block internal/configurator writes for the Cartographer server itself via
// `cartographer connect` — no collision, different text.

package provisioning

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// mcpServerMarkers returns the begin/end comment markers that delimit name's
// own managed block in Codex's config.toml — distinct per server name, so
// registering/removing one KB-sourced MCP server never disturbs another's
// block or the un-named "cartographer:mcp:begin/end" block internal/configurator
// writes for Cartographer's own entry via `cartographer connect`.
func mcpServerMarkers(name string) (begin, end string) {
	return "# cartographer:mcp:" + name + ":begin", "# cartographer:mcp:" + name + ":end"
}

// registerMCPServer emits name/spec for provider (configurator.EmitServer) and
// merges it into provider's native config file at baseDir, returning the path
// (relative to baseDir) of the file touched — the same shared file
// `cartographer connect` itself writes Cartographer's own "cartographer" entry
// into (see DestDir(kind:"mcp", ...)) — plus any non-fatal warnings from
// EmitServer (e.g. a header codex cannot represent, D69 WP3).
func registerMCPServer(baseDir, name string, spec configurator.ServerSpec, provider configurator.Provider, scope contract.Scope, openCodeMajor int) (relPath string, warnings []string, err error) {
	return registerMCPServerOwned(baseDir, name, spec, provider, scope, openCodeMajor, true, mcpSameTarget(Lock{}, contract.Artifact{}, "", false, new(string)))
}

// registerMCPServerOwned is registerMCPServer for a caller that knows whether
// the lockfile records name for this client. An entry of the client's config
// under that name that the lock does not record is the user's: it is never
// replaced, adopted or later pruned, and the call refuses with
// ErrForeignDestination before anything is written; same is mcpSameTarget.
func registerMCPServerOwned(baseDir, name string, spec configurator.ServerSpec, provider configurator.Provider, scope contract.Scope, openCodeMajor int, owned bool, same func(found, wanted string) bool) (relPath string, warnings []string, err error) {
	r, err := configurator.EmitServer(name, spec, provider, configurator.ForOpenCodeMajor(openCodeMajor))
	if err != nil {
		return "", nil, err
	}
	// The emitter knows the global file only. In a workspace the entry goes to
	// the project cell of the destination matrix (D363: Crush's .crush.json).
	if scope == contract.ScopeProject {
		if dest := contract.DestDirScoped("mcp", "", provider, scope); dest != "" {
			r.FilePath = dest
		}
	}

	if filepath.Ext(r.FilePath) == ".toml" {
		begin, end := mcpServerMarkers(name)
		path := filepath.Join(baseDir, r.FilePath)
		var check func() error
		if !owned {
			check = func() error {
				err := foreignMCPEntryAt(baseDir, r.FilePath, name, provider)
				afterCodexCheck()
				return err
			}
		}
		warnings := r.Warnings
		// Codex moves tables: a lone marker goes, the table is taken by key (D99, D2474),
		// and a table of another server inside the block moves out before the rewrite (D126).
		res, err := configurator.WriteCodexBlock(baseDir, path, configurator.CodexBlockWrite{
			Begin: begin, End: end, Body: string(r.Content),
			RepairLoneMarker: provider == configurator.ProviderCodex,
			EvictForeign:     provider == configurator.ProviderCodex,
			Check:            check,
			CheckSyntax:      true,
			SameTarget:       same,
		})
		if err != nil {
			return "", nil, fmt.Errorf("provisioning: write mcp %s into %s: %w", name, r.FilePath, err)
		}
		if res.Repaired {
			warnings = append(warnings, fmt.Sprintf(
				"codex: removed a lone marker line of the cartographer:mcp:%s block left by Codex's own config.toml rewrite", name))
		}
		for _, key := range res.Evicted {
			warnings = append(warnings, fmt.Sprintf(
				"codex: moved a Codex-owned [%s] table out of the managed block so it would not be lost on rewrite", key))
		}
		fate := "took the [%s] table that Codex's own config.toml rewrite left outside the managed block back into the block"
		if res.Reset {
			fate = "removed the [%s] table outside the managed block: the server points elsewhere, so its entry starts as new"
		}
		for _, key := range res.Adopted {
			warnings = append(warnings, fmt.Sprintf("codex: "+fate, key))
		}
		return r.FilePath, warnings, nil
	}

	return guarded(filepath.Join(baseDir, r.FilePath), func() (string, []string, error) {
		return mergeMCPJSON(baseDir, name, provider, r, owned, same)
	})
}

var afterCodexCheck = func() {} // test seam: the client saves after the check

func mergeMCPJSON(baseDir, name string, provider configurator.Provider, r *configurator.EmitResult, owned bool, same func(found, wanted string) bool) (string, []string, error) {
	settingsPath := filepath.Join(baseDir, r.FilePath)
	_, statErr := os.Lstat(settingsPath)
	createdFile := errors.Is(statErr, os.ErrNotExist)
	settings, layout, err := loadOrderedJSONObject(settingsPath)
	if err != nil {
		return "", nil, err
	}
	if !owned && configurator.ServerNamesIn(settings, provider)[name] {
		return "", nil, foreignMCPEntry(name, r.FilePath)
	}
	if !createdFile {
		// A ledger entry whose owners are gone from the file is stale: this
		// file is somebody else's now (configurator.ReconcileCreated).
		names := configurator.ServerNamesIn(settings, provider)
		if err := configurator.ReconcileCreated(baseDir, r.FilePath, func(o string) bool { return names[o] }); err != nil {
			return "", nil, err
		}
	}
	var incoming map[string]interface{}
	if err := json.Unmarshal(r.Content, &incoming); err != nil {
		return "", nil, fmt.Errorf("provisioning: decode mcp emission %s: %w", name, err)
	}

	// The shape is settled first, while the old entry still says which it is.
	at := r.MCPServerPath
	if r.MCPShapeUnknown && len(at) > 0 {
		at = configurator.AdaptUnknownShape(settings, incoming, provider, at)
	}
	old, had := configurator.MCPServerEntry(settings, provider, name)
	want, _ := configurator.MCPServerEntry(incoming, provider, name)
	if !same(configurator.MCPEntryTarget(old), configurator.MCPEntryTarget(want)) && had {
		configurator.RemoveMCPServer(settings, provider, name)
	}

	// One merge, in every shape the provider reads: an entry of another shape
	// with the same name is removed, or it would shadow the one just written
	// (D2056).
	if err := configurator.MergeMCPEmissionShaped(settings, incoming, provider, at, false); err != nil {
		return "", nil, fmt.Errorf("provisioning: mcp %s in %s: %w", name, r.FilePath, err)
	}
	// OpenCode's "$schema" hint (see configurator's emitOpenCodeServer): keep
	// whatever is already there, only add it if this is a brand-new file.
	if schema, ok := incoming["$schema"]; ok {
		if _, has := settings["$schema"]; !has {
			settings["$schema"] = schema
		}
	}

	if err := saveOrderedJSONObject(baseDir, settingsPath, settings, layout); err != nil {
		return "", nil, err
	}
	if d, ok := configurator.Lookup(provider); ok && d.DeleteOnlyIfCreated {
		if err := configurator.NoteOwner(baseDir, r.FilePath, name, createdFile); err != nil {
			return "", nil, err
		}
	}
	return r.FilePath, r.Warnings, nil
}

// removeMCPServer is the inverse of registerMCPServer, called from
// PruneManaged's prune path: strips name's entry (JSON providers) or
// marker-delimited block (codex) from provider's native config file. No-op if
// the file, key, or block is absent.
//
// JSON providers: mirrors configurator.Remove's own D63 file-level cleanup —
// kiro/opencode's config files exist purely to hold MCP server entries, so if
// stripping name's entry leaves nothing behind but an (already emptied)
// server-map key (and, for opencode, the "$schema" hint), the file itself is
// removed instead of left as an empty shell; claude.json goes only when it is
// left as `{}` (it is Claude Code's own shared state file: any other key keeps
// it, #1269).
func removeMCPServer(baseDir, name string, provider configurator.Provider, filePath string, roots *[]string) error {
	if filePath == "" {
		return nil
	}
	fullPath := filepath.Join(baseDir, filePath)

	if filepath.Ext(fullPath) == ".toml" {
		begin, end := mcpServerMarkers(name)
		if err := configurator.CheckCodexBlockSyntax(fullPath, begin, end); err != nil {
			return err
		}
		// The register path's repair, so a lone marker never makes prune
		// refuse (doctor tells the user sync fixes it): the lone line goes,
		// then the server's table it stood for, by its key (D99); there is no
		// block left to remove (D2474).
		if provider == configurator.ProviderCodex {
			dropped, err := configurator.DropCodexLoneMarkerAndTables(baseDir, fullPath, begin, end, func(key []string, _ string) bool {
				return len(key) >= 2 && key[0] == "mcp_servers" && key[1] == name
			})
			if err != nil || dropped {
				return err
			}
		}
		// The block holds this server alone: a table of another server inside it moves out first (D126).
		_, err := configurator.RemoveCodexBlock(baseDir, fullPath, begin, end, func(server string) bool { return server == name }, false)
		return configurator.ChangedRefusal(fullPath, err)
	}

	return configurator.GuardedEdit(fullPath, func() error {
		return dropMCPJSON(baseDir, name, provider, filePath, roots)
	})
}

func dropMCPJSON(baseDir, name string, provider configurator.Provider, filePath string, roots *[]string) error {
	fullPath := filepath.Join(baseDir, filePath)

	if _, err := os.Lstat(fullPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	settings, layout, err := loadOrderedJSONObject(fullPath)
	if err != nil {
		return err
	}

	// Any shape the provider reads: a native entry left by the client itself
	// would otherwise stay registered after its artifact is gone (D2056).
	if !configurator.RemoveMCPServer(settings, provider, name) {
		return nil
	}

	if d, ok := configurator.Lookup(provider); ok && configurator.MayDeleteEmpty(d, baseDir, filePath) && isEmptyMCPProviderShell(settings) {
		if err := safewrite.RemoveIfUnchanged(baseDir, fullPath, layout.base); err != nil {
			return fmt.Errorf("provisioning: remove %s: %w", fullPath, err)
		}
		if err := configurator.ForgetCreated(baseDir, filePath); err != nil {
			return err
		}
		noteRoots(roots, pruneEmptyDirs(baseDir, filePath))
		return nil
	}
	if err := saveOrderedJSONObject(baseDir, fullPath, settings, layout); err != nil {
		return err
	}
	return configurator.DropOwner(baseDir, filePath, name)
}

// isEmptyMCPProviderShell reports whether settings has nothing left worth
// keeping — no keys at all, or, for OpenCode, only its "$schema" hint — mirrors
// configurator's own (unexported) isEmptyProviderShell, duplicated here because
// provisioning must not decide a file's fate from a value the configurator does
// not export.
func isEmptyMCPProviderShell(settings map[string]interface{}) bool {
	for k := range settings {
		if k == "$schema" {
			continue
		}
		return false
	}
	return true
}

// mcpProviderFromPath infers which provider a "mcp" kind ManagedFile was
// materialized for from its Path (DestDir gives each provider its own shared
// config file — ".claude.json", ".codex/config.toml", ".config/opencode/opencode.json",
// ".kiro/settings/mcp.json"), so PruneManaged can strip the matching
// provider-native registration without needing its own provider parameter
// (same pattern as hookProviderFromPath).
func mcpProviderFromPath(path string) configurator.Provider {
	slash := filepath.ToSlash(path)
	// Project cells whose file differs from the global one (workspacescope.go).
	switch slash {
	case ".mcp.json":
		return configurator.ProviderClaudeCode
	case crushProjectConfigRel:
		return configurator.ProviderCrush
	case ".agents/mcp_config.json":
		return configurator.ProviderAntigravity
	case "opencode.json":
		// OpenCode's project cell, and its global cell before #1172: a lock
		// entry recorded there is pruned from it when the entry relocates.
		return configurator.ProviderOpenCode
	}
	// Registered plugin providers too: one with its own MCP file keeps its entry there.
	for _, d := range configurator.AllProviders() {
		if d.MCPConfigPath != "" && slash == d.MCPConfigPath {
			return d.Provider
		}
	}
	return ""
}

// PruneServerEntry removes the client-owned Cartographer entry a pre-D737
// workspace projection wrote into the provider's project mcp cell (D717), and
// the lock record of it. Since D737 the tool scope is the stdio bridge and
// nothing is written into a workspace for it, so the only job left is to clean
// up what an older client left in a repository: it runs on every project
// projection, and is a no-op once the entry is gone.
func PruneServerEntry(baseDir string, provider configurator.Provider, lock Lock, dryRun bool) (Lock, []string, error) {
	cell := contract.DestDirScoped("mcp", "", provider, contract.ScopeProject)
	if cell == "" {
		return lock, nil, nil
	}
	var roots []string
	kept := make([]ManagedFile, 0, len(lock.Managed))
	for _, mf := range lock.Managed {
		if mf.Kind == "mcp" && mf.Source == SourceClient {
			if !dryRun {
				// A root recorded by a later run can be climbed here: the roots it
				// removes are returned for the caller to announce.
				if err := removeMCPServer(baseDir, mf.Name, provider, filepath.ToSlash(mf.Path), &roots); err != nil {
					return lock, roots, fmt.Errorf("provisioning: remove workspace entry %s: %w", mf.Name, err)
				}
			}
			continue
		}
		kept = append(kept, mf)
	}
	lock.Managed = kept
	return lock, roots, nil
}

// MCPConfigFileExists reports whether provider's own MCP config file is on disk
// (Lstat). A caller that removes the entries compares it before and after, to know
// the removal deleted the file.
func MCPConfigFileExists(baseDir string, provider configurator.Provider) bool {
	d, ok := configurator.Lookup(provider)
	if !ok || d.MCPConfigPath == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(baseDir, d.ConfigPath()))
	return err == nil
}

// PruneConfigFileParents climbs from provider's MCP config file after a removal
// deleted it, removing the levels it left empty and, as the prune does, a
// provisioning root the ledger lists as created and that is now empty. It returns
// the roots it removed, for the caller to announce: the configurator itself never
// removes a root. The ledger decides what goes, not whether the file was there: a
// directory it lists (a root Cartographer made, such as .codex in a workspace Codex
// does not trust, where no config.toml was ever written) goes once empty, and one it
// does not list, such as the user's own empty directory, stays. A config file still
// on disk, or a provider without one, does nothing.
func PruneConfigFileParents(baseDir string, provider configurator.Provider) []string {
	d, ok := configurator.Lookup(provider)
	if !ok || d.MCPConfigPath == "" || MCPConfigFileExists(baseDir, provider) {
		return nil
	}
	_ = configurator.ReconcileCreatedDirs(baseDir)
	return pruneEmptyDirs(baseDir, d.ConfigPath())
}
