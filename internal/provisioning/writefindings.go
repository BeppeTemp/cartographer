// writefindings.go (D353) — the "cartographer-write-findings" hook: a second
// synthetic, client-generated hook (same family as the D60 bootstrap hook) that
// turns the `findings` of a write response into feedback the agent must act on.
// The hook only shells out to `cartographer hook write-findings`, which holds
// the logic (cmd/cartographer/hook.go): parsing JSON in sh/cmd would need jq.
//
// It goes through ensureSyntheticHook, the same no-follow writers and the same
// registration primitives as the bootstrap hook; its name is in
// ReservedHookNames, so a KB hook of the same name is ignored and the hook is
// never an orphan in ComputeDiff.

package provisioning

import (
	"encoding/json"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// WriteFindingsTools are the MCP tools whose response carries `findings`
// (D312). A test in internal/mcpserver checks this list against the handlers
// that assign them, so a new write tool cannot be forgotten.
var WriteFindingsTools = []string{
	"concept_write", "concept_new", "concept_patch", "concept_batch",
	"concept_move", "concept_archive", "supersede", "index_patch", "cross_link_rewrite",
	"git_conflict_resolve",
}

// writeFindingsMatcher is the Claude Code PostToolUse matcher (a regex): the
// middle segment is the configured server_name, so it is a wildcard.
func writeFindingsMatcher() string {
	return "mcp__.*__(" + strings.Join(WriteFindingsTools, "|") + ")$"
}

// writeFindingsCommandArgs is the per-provider argument line the hook command
// carries after the shim (D361): the feedback channel differs by client. Absent
// means the default (stderr + exit 2, Claude Code). A new client is one more
// entry here.
var writeFindingsCommandArgs = map[configurator.Provider]string{
	configurator.ProviderCodex:   "--channel context",
	configurator.ProviderCopilot: "--channel copilot",
}

func writeFindingsHookJSON(provider configurator.Provider) []byte {
	command := "./" + writeFindingsScriptName
	if args := writeFindingsCommandArgs[provider]; args != "" {
		command += " " + args
	}
	matcher := writeFindingsMatcher()
	if provider == configurator.ProviderCopilot {
		// Copilot has no matcher: the hook fires for every tool and the
		// command filters on the tool name itself (D676).
		matcher = ""
	}
	data, err := json.Marshal(contract.HookSpec{
		Event:   "PostToolUse",
		Matcher: matcher,
		Command: command,
	})
	if err != nil {
		// HookSpec is a plain struct of strings: Marshal cannot fail on it.
		panic(err)
	}
	return data
}

// writeFindingsSyntheticFor is the hook definition for provider: same shim, a
// provider-specific hook.json (and so content hash).
func writeFindingsSyntheticFor(provider configurator.Provider) syntheticHook {
	hookJSON := writeFindingsHookJSON(provider)
	return syntheticHook{
		name:          contract.WriteFindingsHookName,
		hookJSON:      func() []byte { return hookJSON },
		scriptName:    writeFindingsScriptName,
		scriptContent: writeFindingsScriptContent,
		contentHash:   contentHashBytes(append(append([]byte{}, hookJSON...), []byte(writeFindingsScriptContent)...)),
	}
}

// SupportsWriteFindingsHook reports whether the write-findings hook (D353) is
// installed for provider: only clients whose PostToolUse payload and feedback
// channel were verified (claude, codex, and OpenCode 2.x, D362). OpenCode 1.x
// was never probed, so it gets nothing, and neither does an unreadable version.
func SupportsWriteFindingsHook(provider configurator.Provider) bool {
	if provider == configurator.ProviderOpenCode {
		return openCodeMajor() >= 2
	}
	m, _ := mechanismFor(provider)
	return m.writeFindingsHook
}

// SourceClient marks a lock entry the client generates itself rather than
// takes from a KB manifest (D717): ComputeDiff never lists it as removed and
// Apply carries it forward, like a reserved hook.
const SourceClient = "client"

func isClientOwned(mf ManagedFile) bool {
	return contract.IsReservedHook(mf.Kind, mf.Name) || mf.Source == SourceClient
}

// EnsureWriteFindingsHook materializes and registers the write-findings hook
// for provider and returns lock with its ManagedFile entries refreshed
// (idempotent). A provider without the verified feedback channel gets none and
// loses a previously installed one.
// enabled=false removes a previously installed hook through PruneManaged, the path `disconnect` uses;
// idempotent when absent. dryRun performs no I/O.
func EnsureWriteFindingsHook(baseDir string, provider configurator.Provider, lock Lock, enabled, dryRun bool) (Lock, error) {
	// The removed roots are dropped here: this wrapper is for callers that print
	// nothing (tests); a sync uses EnsureWriteFindingsHookNote and announces them.
	lock, _, _, err := EnsureWriteFindingsHookNote(baseDir, provider, lock, enabled, dryRun)
	return lock, err
}

// EnsureWriteFindingsHookNote is EnsureWriteFindingsHook plus a warning for
// the one case that is neither installed nor removed: an OpenCode whose version
// cannot be read (`opencode` not on PATH, as in a timer's short PATH) keeps an
// already installed plugin, because "unknown" is not "older than 2" and only a
// version actually read as < 2 removes it (D362).
//
// It also returns the provisioning roots the removal took out (a dry run: would
// take out), for the caller to announce.
func EnsureWriteFindingsHookNote(baseDir string, provider configurator.Provider, lock Lock, enabled, dryRun bool) (Lock, string, []string, error) {
	if enabled && provider == configurator.ProviderOpenCode && openCodeMajor() == 0 {
		for _, mf := range lock.Managed {
			if mf.Kind == "hook" && mf.Name == contract.WriteFindingsHookName {
				return lock, "opencode: `opencode` not on PATH: kept the installed write-findings plugin; run `cartographer sync` once it is on PATH", nil, nil
			}
		}
	}
	l, roots, err := ensureWriteFindingsHook(baseDir, provider, lock, enabled, dryRun)
	return l, "", roots, err
}

func ensureWriteFindingsHook(baseDir string, provider configurator.Provider, lock Lock, enabled, dryRun bool) (Lock, []string, error) {
	// An unsupported client is pruned like an opt-out: OpenCode downgraded to
	// 1.x (or unreadable) must not keep a 2.x-only plugin (D362). Absent entry:
	// a no-op for every other provider.
	if enabled && SupportsWriteFindingsHook(provider) {
		l, err := ensureSyntheticHook(baseDir, provider, lock, writeFindingsSyntheticFor(provider), dryRun)
		return l, nil, err
	}
	var drop, keep []ManagedFile
	for _, mf := range lock.Managed {
		if mf.Kind == "hook" && mf.Name == contract.WriteFindingsHookName {
			drop = append(drop, mf)
		} else {
			keep = append(keep, mf)
		}
	}
	if len(drop) == 0 {
		return lock, nil, nil
	}
	rep, err := PruneManagedReport(drop, baseDir, dryRun)
	if err != nil {
		return Lock{}, rep.RemovedRoots, err
	}
	if !dryRun {
		lock.Managed = keep
	}
	return lock, rep.RemovedRoots, nil
}
