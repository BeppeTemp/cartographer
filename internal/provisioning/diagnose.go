package provisioning

// Read-only inspectors for `cartographer doctor` (D143). Every function here
// answers a question about what is on disk and writes NOTHING — no lockfile
// migration, no cache refresh, no directory creation. They live in this package
// because the answers depend on marker spellings, destination paths and
// ownership rules that belong to provisioning, not to a command.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// LockFileFormat is the on-disk format of a lockfile: v2 multi-provider, the
// v1 single-provider format ReadLockFile migrates in memory (the file itself
// stays v1 until something rewrites it), or absent.
type LockFileFormat int

const (
	LockFileAbsent LockFileFormat = iota
	LockFileV1
	LockFileV2
)

// InspectLockFile reports the format of the lockfile at path without rewriting
// it. An unreadable or malformed file is an error, never a silent v1.
func InspectLockFile(path string) (LockFileFormat, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return LockFileAbsent, nil
	}
	if err != nil {
		return LockFileAbsent, err
	}
	var probe struct {
		Providers map[string]json.RawMessage `json:"providers"`
		Provider  string                     `json:"provider"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return LockFileAbsent, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	if probe.Providers != nil {
		return LockFileV2, nil
	}
	return LockFileV1, nil
}

// InstructionsFile returns the provider's instructions file, relative to its
// base dir, or "" for a provider with no instructions destination.
func InstructionsFile(provider configurator.Provider) string {
	return contract.DestDir("instructions", "", provider)
}

// InstructionsBlockMarkers counts the managed instructions block's begin and
// end markers in the file at path. The begin marker is recognized by PREFIX,
// like everywhere else: a block written by an older version carries different
// display text after the em dash and must still be counted, or the diagnosis
// would report a missing block that is right there.
//
// A file that does not exist is (0, 0, nil): absence is the caller's finding to
// make, not an error here.
func InstructionsBlockMarkers(path string) (begins, ends int, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	content := string(data)
	return strings.Count(content, instructionsBlockBeginPrefix), strings.Count(content, instructionsBlockEnd), nil
}

// UnmanagedInstructionsText returns the bytes of the instructions file at path
// that lie OUTSIDE every managed instructions block — the operator's own
// steering text, which sync never rewrites and so can keep a superseded
// topology's tool names forever (D320). An unterminated block drops the rest of
// the file: what follows its begin marker is not known to be the operator's,
// and checkInstructionsBlock already reports the broken block. A missing file
// is ("", nil).
func UnmanagedInstructionsText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	content := string(data)
	var out strings.Builder
	for {
		i := strings.Index(content, instructionsBlockBeginPrefix)
		if i < 0 {
			out.WriteString(content)
			break
		}
		out.WriteString(content[:i])
		j := strings.Index(content[i:], instructionsBlockEnd)
		if j < 0 {
			break
		}
		content = content[i+j+len(instructionsBlockEnd):]
	}
	return out.String(), nil
}

// codexMCPTableHeader matches an [mcp_servers.<name>] table header in Codex's
// config.toml, capturing the server name.
var codexMCPTableHeader = regexp.MustCompile(`(?m)^\s*\[mcp_servers\.([^\[\]]+)\]\s*$`)

// codexMCPServerMarker matches a marker line of a KB-sourced MCP server's own
// block in Codex's config.toml (mcpServerMarkers), capturing the server name.
var codexMCPServerMarker = regexp.MustCompile(`(?m)^# cartographer:mcp:(\S+):(?:begin|end)[ \t\r]*$`)

// CorruptedMCPBlock is a KB-sourced MCP server's block in Codex's config.toml
// that is not exactly one begin line then one end line: Name is the server,
// Lone is true when only one marker line is left, the shape sync repairs
// (D2474); any other shape stays a hand fix.
type CorruptedMCPBlock struct {
	Name string
	Lone bool
}

// CorruptedCodexMCPServerBlocks lists the per-name MCP blocks of the Codex
// config.toml at path that sync would refuse or repair, sorted by name; nil
// when the file is absent or every block is sound. Read-only, for doctor.
func CorruptedCodexMCPServerBlocks(path string) ([]CorruptedMCPBlock, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	content := string(data)
	seen := map[string]bool{}
	var out []CorruptedMCPBlock
	for _, m := range codexMCPServerMarker.FindAllStringSubmatch(content, -1) {
		name := m[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		begin, end := mcpServerMarkers(name)
		if _, _, o := blocktext.BlockRange(content, begin, end); o != blocktext.Corrupted {
			continue
		}
		_, _, lone := blocktext.LoneMarker(content, begin, end)
		out = append(out, CorruptedMCPBlock{Name: name, Lone: lone})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// MCPServerEntryNames lists every MCP server declared in provider's native
// config file under baseDir, sorted. The caller decides which of them
// Cartographer owns: enumerating is the only way to see an entry for a KB the
// server no longer mounts, since such a KB has already dropped out of the
// client's own recorded list.
//
// For a TOML provider it reads the table headers rather than the block markers:
// `connect` writes its entries inside one shared managed block, and Codex's own
// rewrites drop every comment — markers included — while keeping the tables
// (D99), so the table is the durable identity.
func MCPServerEntryNames(baseDir string, provider configurator.Provider) ([]string, error) {
	d, ok := configurator.Lookup(provider)
	if !ok || d.MCPConfigPath == "" {
		// No literal file: a cli or none provider has no entry, and a provider
		// whose file is a pattern (MCPConfigGlob) has no single one to read.
		return nil, nil
	}
	full := filepath.Join(baseDir, d.ConfigPath())

	if d.MCPFormat == configurator.FormatTOMLBlock {
		data, err := os.ReadFile(full)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var names []string
		for _, m := range codexMCPTableHeader.FindAllStringSubmatch(string(data), -1) {
			names = append(names, strings.Trim(strings.TrimSpace(m[1]), `"`))
		}
		sort.Strings(names)
		return names, nil
	}

	settings, err := loadJSONObject(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("parse %s: %w", d.ConfigPath(), err)
	}
	names := configurator.MCPServerNames(settings, provider)
	if len(names) == 0 {
		return nil, nil
	}
	return names, nil
}

// HookRegistrations counts the provider-native registrations of hookName under
// baseDir for the global scope: managed is how many Cartographer owns and
// expects (exactly one when the hook is registered), stray is how many live
// outside the mechanism's managed span — for Codex, any registration of it
// still in config.toml (a pre-D230 block, or the marker-less copy of D99),
// which fires alongside the hooks.json entry. For a project-scope Antigravity
// hook (.agents/hooks.json), call HookRegistrationsScoped.
//
// Only the providers with a native registration file are inspected;
// OpenCode registers through a generated plugin, which is a managed file and is
// therefore already covered by on-disk verification (D139).
func HookRegistrations(baseDir string, provider configurator.Provider, hookName string) (managed, stray int, err error) {
	return HookRegistrationsScoped(baseDir, provider, contract.ScopeGlobal, hookName)
}

// HookRegistrationsScoped is HookRegistrations with an explicit scope, so
// Antigravity inspects .agents/hooks.json in ScopeProject and
// .gemini/config/hooks.json in ScopeGlobal. Other providers behave the same in
// both scopes.
func HookRegistrationsScoped(baseDir string, provider configurator.Provider, scope contract.Scope, hookName string) (managed, stray int, err error) {
	switch provider {
	case configurator.ProviderAntigravity:
		rel := HookRegistrationFileScoped(provider, scope)
		settings, err := loadJSONObject(filepath.Join(baseDir, rel))
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil
		}
		if err != nil {
			return 0, 0, fmt.Errorf("parse %s: %w", filepath.ToSlash(rel), err)
		}
		if _, ok := settings[antigravityHookKey(hookName)]; ok {
			return 1, 0, nil
		}
		return 0, 0, nil
	case configurator.ProviderClaudeCode:
		files, err := loadClaudeSettings(baseDir)
		if err != nil {
			return 0, 0, fmt.Errorf("parse %s: %w", HookRegistrationFile(provider), err)
		}
		// One flat JSON array per event: there is no "outside", so a second
		// entry is a duplicate, not a stray — also one in settings.local.json
		// beside settings.json (#1198): Claude Code runs both.
		return countRegistrations(files, hookOwnershipMarker(hookName), baseDir), 0, nil
	case configurator.ProviderCodex:
		settings, err := loadJSONObject(codexHooksPath(baseDir))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, 0, fmt.Errorf("parse %s: %w", HookRegistrationFile(provider), err)
		}
		if err == nil {
			managed = countRegistrations([]map[string]interface{}{settings}, codexHookOwnershipMarker(hookName), baseDir)
		}
		// A registration still in config.toml is a stray (D230): the block a
		// pre-D230 client wrote, or a marker-less copy Codex's rewrite left
		// (D99). Either fires alongside the hooks.json entry until the next
		// sync migrates it. Only the path-fragment identity is used: an inline
		// one-liner's command lives in the materialized hook.json and is not
		// known here (D127). [hooks.state."…"] is Codex's bookkeeping.
		path := codexConfigTOMLPath(baseDir)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return managed, 0, nil
		}
		if err != nil {
			return managed, 0, err
		}
		begin, _ := codexHookMarkers(hookName)
		if strings.Contains(string(data), begin) {
			stray = 1
		}
		marker := codexHookOwnershipMarker(hookName)
		orphans, err := configurator.CodexOrphanTables(path, func(key []string, body string) bool {
			if len(key) < 2 || key[0] != "hooks" || key[1] == "state" {
				return false
			}
			return codexTableOwnedBy(body, marker, baseDir)
		})
		if err != nil {
			return managed, stray, err
		}
		return managed, stray + len(orphans), nil
	case configurator.ProviderKiro:
		// One flat list in a file Cartographer owns whole (D300): a second
		// entry of the same name is a duplicate, and there is no outside.
		managed, err := countKiroHookEntries(baseDir, hookName)
		if err != nil {
			return 0, 0, fmt.Errorf("parse %s: %w", HookRegistrationFile(provider), err)
		}
		return managed, 0, nil
	}
	return 0, 0, nil
}

// countRegistrations counts the entries of this projection's hook across files,
// so a user's own hook of the same name in another directory is no duplicate.
// With none of its own, a loose match still says the hook is registered (a
// spelling of the base dir the ownership rule does not read).
func countRegistrations(files []map[string]interface{}, marker, baseDir string) int {
	own, loose := 0, 0
	for _, settings := range files {
		own += countOwnedIn(settings, marker, baseDir)
		loose += countClaudeHookEntries(settings, marker)
	}
	if own == 0 {
		return min(loose, 1)
	}
	return own
}

// countClaudeHookEntries counts the entries in settings["hooks"] whose command
// carries marker — the same ownership rule stripHookEntries applies, read-only.
func countClaudeHookEntries(settings map[string]interface{}, marker string) int {
	return len(ownedHookCommands(settings, marker))
}

// ownedHookCommands returns the command of every entry in settings["hooks"]
// owned by marker (commandOwnedBy), read-only.
func ownedHookCommands(settings map[string]interface{}, marker string) []string {
	hooksMap, ok := settings["hooks"].(map[string]interface{})
	if !ok {
		return nil
	}
	var commands []string
	for _, groupsRaw := range hooksMap {
		groups, ok := groupsRaw.([]interface{})
		if !ok {
			continue
		}
		for _, groupRaw := range groups {
			group, ok := groupRaw.(map[string]interface{})
			if !ok {
				continue
			}
			entries, ok := group["hooks"].([]interface{})
			if !ok {
				continue
			}
			for _, entryRaw := range entries {
				entry, ok := entryRaw.(map[string]interface{})
				if !ok {
					continue
				}
				if command, ok := entry["command"].(string); ok && commandOwnedBy(command, marker) {
					commands = append(commands, command)
				}
			}
		}
	}
	return commands
}
