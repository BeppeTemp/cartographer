// Package provisioning manages the synchronization of artifacts (skill, agent,
// hook — D48; instructions — D56; mcp, third-party MCP servers from KBs — D69)
// between the Cartographer server and the LLM client (CLI or MCP tool).
//
// Three objects drive the mechanism:
//   - Manifest: server-side source of truth (bundle + KB).
//   - Lock: client-side applied state (written in base-dir).
//   - Diff: difference between Manifest and Lock, basis for Add/Update/Prune.
//
// The model is extensible to new Kinds by adding a new emitter in
// BuildManifest and a case in DestDir — Manifest, Lock and diff logic don't change.
package provisioning

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/artifactsig"
	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
	"gopkg.in/yaml.v3"
)

// ManagedFile records a single file materialized by provisioning in the client's base-dir.
// Prune uses this list to remove only what Cartographer created.
type ManagedFile struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Path        string `json:"path"`         // relative to base-dir
	ContentHash string `json:"content_hash"` // hash of the manifest artifact this came from
	// MaterializedHash is the hash of what was actually written to disk:
	// after placeholder expansion, provenance stamping and any per-provider
	// translation (D138). ContentHash is what ComputeDiff compares against the
	// manifest, so the two must not be conflated — before D138 the expanded
	// hash was stored in ContentHash, and any artifact carrying a placeholder
	// compared unequal on every sync, reporting permanent drift.
	// Empty means "unknown": lockfiles written before D138, and entries with
	// no materialized file of their own (kind "mcp", dry runs).
	MaterializedHash string `json:"materialized_hash,omitempty"`
	// AdoptedAt marks an entry whose MaterializedHash was backfilled from the
	// bytes on disk by `doctor --repair-hashes` (D157) rather than recorded when
	// the file was written. It is *adopted*, not *verified*: nothing was compared
	// against the server, so drift is detectable only from the next server-side
	// change onward. RFC3339, empty for a normally-recorded entry.
	AdoptedAt string `json:"adopted_at,omitempty"`
	// Source is the artifact's provenance ("kb:<name>", "plugin:<name>" or "bundle"), recorded so
	// `status` can attribute a materialized file to the KB it came from and
	// `doctor` can spot one left behind by a KB that is no longer bound (D170).
	// Empty means "unknown": every lockfile written before D170. That is not
	// drift and never triggers re-materialization — ComputeDiff compares the
	// recorded Source only when it is non-empty (sourceChanged) — so no
	// migration runs.
	Source string `json:"source,omitempty"`
	// DerivedFrom is "agent/<name>" for a skill derived from an agent on a
	// client with no subagents, so status, doctor and prune can tell it from a
	// real skill. Empty for every other entry; an old lockfile is unchanged.
	DerivedFrom string `json:"derived_from,omitempty"`
	// ExecutablePaths are the artifact-relative, slash-normalised paths this
	// artifact's files were written executable at — the writer's *declared*
	// intent, recorded because on a filesystem with no execute bit
	// (internal/execbit) it cannot be read back. It is the only state that
	// makes MaterializedHash reproducible there for a kind whose flag comes
	// from the KB rather than from the kind itself (a skill shipping a helper
	// script); for a hook the flag is a pure function of kind and path, so the
	// entry is redundant but recorded anyway rather than special-cased.
	//
	// Empty means "nothing was executable" and is indistinguishable from a
	// lockfile written before this field existed — deliberately, because both
	// answer the same way: readManagedFiles falls back to
	// EffectiveExecutable(kind, path, false), which is exact for a hook and is
	// what every pre-existing lockfile already meant for every other kind. No
	// migration runs.
	ExecutablePaths []string `json:"executable_paths,omitempty"`
	// UpgradedHash is, for a Kiro agent only, the hash of the file as Kiro CLI
	// 3.x upgraded it in place, recorded the first time a sync accepts that
	// upgrade (#1717, kiroupgrade.go). While it is set the file is not drift
	// only if it still hashes to it; any later edit is DriftModified. Empty for
	// every other entry and before the first acceptance: a lockfile written
	// without it reads as it always did.
	UpgradedHash string `json:"upgraded_hash,omitempty"`
	// MCPTarget (kind "mcp") hashes the descriptor's url, command and args,
	// MCPEntry those of the entry as written (D100039).
	MCPTarget string `json:"mcp_target,omitempty"`
	MCPEntry  string `json:"mcp_entry,omitempty"`
}

// Lock is the client's lockfile: applied revision + managed files.
// Written to <base-dir>/.cartographer-sync.lock.json.
type Lock struct {
	AppliedRevision string        `json:"applied_revision"`
	Provider        string        `json:"provider"`
	Managed         []ManagedFile `json:"managed"`
	// BaseDir is the directory the Path of every ManagedFile above is
	// relative to, recorded only for a workspace projection (D193: the
	// repository). Empty — a global projection, and every lockfile written
	// before D141 — means "the lockfile's own directory", so nothing migrates.
	// A lockfile written for a client since removed (D898) can carry it for a
	// global section too: the section is skipped, never resolved (clientconfig). Read it through
	// LockBaseDir, never directly: pruning or verifying against the wrong base
	// dir deletes the wrong files or silently finds nothing.
	BaseDir string `json:"base_dir,omitempty"`
	// ServerVersion is the version of the Cartographer server this state was
	// materialized against (D142). Empty means "unknown" — every lockfile
	// written before D142, and any sync that could not reach /health — and
	// never triggers the "the server changed" report: the first sync after an
	// upgrade must not tell every user something it cannot actually know.
	ServerVersion string `json:"server_version,omitempty"`
	// ProjectScope marks a lock whose managed paths were resolved through the
	// project-local half of the destination matrix (D193). Absent — every
	// lockfile written before D193, and every global projection — means the
	// global half. It is persisted rather than derived, because verifying or
	// pruning through the wrong matrix looks for the wrong paths: it would
	// report a correctly materialized workspace as missing, and leave real
	// files behind on a prune.
	ProjectScope bool `json:"project_scope,omitempty"`
	// Worktree marks a workspace projection written into a linked worktree of
	// a `--worktrees` binding (not into the bound folder). Only such a record
	// is dropped silently when its directory is gone (pruneOrphanProjections);
	// an undeclared record of any other workspace (an unmounted volume, a moved
	// clone) is not, because its files may still exist. Absent means false.
	Worktree bool `json:"worktree,omitempty"`

	// The placeholder state of the last client-side Apply (D262), overwritten
	// by every Apply — never merged, so a key that stopped being cited or got
	// fixed disappears on the next sync. All three are keyed "kind:key".
	// Absent — every lockfile written before D262, every server-side Apply —
	// means "nothing recorded", which `status` and `paths` read as zero
	// unresolved: not knowing is not a failure, and no migration runs.
	//
	// ResolvedPlaceholders maps a key to the local path it resolved to;
	// UnresolvedPlaceholders maps a key to why it did not resolve;
	// PlaceholderSources maps a key to the KBs citing it (empty for a key only
	// a bundled artifact or an unnamed endpoint cites).
	ResolvedPlaceholders   map[string]string   `json:"resolved_placeholders,omitempty"`
	UnresolvedPlaceholders map[string]string   `json:"unresolved_placeholders,omitempty"`
	PlaceholderSources     map[string][]string `json:"placeholder_sources,omitempty"`
	// PlaceholderDecls maps a recorded key to the declaration its KB made in
	// paths.yaml (D263), so `paths list` and the connect step can show what a
	// key points at, and pre-fill its default, without a network call.
	// Absent — an older lockfile, a KB with no registry — means "nothing
	// declared", which is what those files meant.
	PlaceholderDecls map[string]contract.PathDecl `json:"placeholder_decls,omitempty"`
	// PlaceholderDeclaredBy maps a recorded key that has a declaration to the
	// KBs whose paths.yaml declare it, which are not always the KBs citing it
	// (PlaceholderSources): `paths list` names them beside the default.
	PlaceholderDeclaredBy map[string][]string `json:"placeholder_declared_by,omitempty"`
	// InstalledBindings records, per gated artifact (source, kind, name), the
	// contract.PlaceholderBinding its installed files were expanded under, so a
	// sync rewrites an artifact whose approved resolutions moved to another
	// approved value. Absent means no placeholder was resolved.
	InstalledBindings map[string]string `json:"installed_bindings,omitempty"`
	// PathsSectionHash is the hash of the placeholder section last written
	// into the instructions block (paragraph + "Local paths" table, D262). A
	// mismatch rewrites the block even when no artifact changed — the table
	// depends on concepts and on the local `paths:` map, neither of which
	// enters the manifest diff. Empty (older lockfile) triggers one rewrite,
	// which is what puts the paragraph into an existing block.
	PathsSectionHash string `json:"paths_section_hash,omitempty"`
	// InstructionsPath: file of a block with no managed entry; empty: standard.
	InstructionsPath string `json:"instructions_path,omitempty"`
	// InstructionsMode: "local" when a hand-made `local` binding wrote the
	// block; absent: written as `tracked` (every older lockfile).
	InstructionsMode string `json:"instructions_mode,omitempty"`
	// SessionHookLimitAcked records that `connect`/`reconnect` has shown this
	// provider's SessionHookLimit (D300) to the operator, so `status` stops
	// repeating it on every run (D320). Absent — an older lockfile — means
	// "not shown yet", which keeps printing it, as before. Carried over by
	// every sync (clientsync), set only by connect; doctor still reports the
	// limitation every run.
	SessionHookLimitAcked bool `json:"session_hook_limit_acked,omitempty"`
	// Plugin names the plugin that declares the provider this section belongs
	// to, recorded at every sync so `plugin remove` and `status` can attribute
	// the section when the plugin's tree cannot be read (#2136). Empty — a
	// built-in provider, and every lockfile written before it — means "no
	// plugin recorded": nothing migrates, and such a section is never retired
	// by a plugin's removal.
	Plugin string `json:"plugin,omitempty"`
}

// Scope returns the destination-matrix half this lock's paths were resolved
// through.
func (l Lock) ScopeOf() contract.Scope {
	if l.ProjectScope {
		return contract.ScopeProject
	}
	return contract.ScopeGlobal
}

// LockBaseDir returns the directory lock's managed paths are relative to:
// lock.BaseDir when it records one (a workspace projection), defaultDir — the
// directory holding the lockfile — otherwise.
func LockBaseDir(lock Lock, defaultDir string) string {
	if lock.BaseDir != "" {
		return lock.BaseDir
	}
	return defaultDir
}

// Diff is the result of comparing Manifest ↔ Lock.
type Diff struct {
	Added   []contract.Artifact
	Updated []contract.Artifact
	Removed []ManagedFile
	InSync  bool
	// Refused: skills and hooks Apply refuses for a file path the client
	// refuses, set aside by SetAsideRefused so that status does not count
	// them as pending: a sync cannot install them (#2540). Empty from
	// ComputeDiff.
	Refused []contract.Artifact
	// Foreign: artifacts Apply leaves out because what is in the way is the
	// user's (SetAsideForeign), with the reason and the remedy.
	Foreign []ForeignHold
}

// SetAsideRefused moves out of Added and Updated every skill or hook whose file
// path the client refuses (what copyArtifactFiles refuses at Apply) into
// Refused, and judges InSync again without them: sync changes nothing for such
// an artifact, so it is no drift. revisionApplied says the manifest revision
// is the one the lock recorded. An artifact Apply would stop at before it looks
// at the path (not authorized: it waits for an approval; an invalid name) is
// left where it is: that refusal comes first. What status cannot know, a
// symlinked destination, stays unsaid: Refused names the file-path reason.
// authorized says whether an artifact is installable without a pending approval.
func SetAsideRefused(d Diff, revisionApplied bool, authorized func(contract.Artifact) bool) Diff {
	moved := false
	keep := func(arts []contract.Artifact) []contract.Artifact {
		var out []contract.Artifact
		for _, a := range arts {
			if (a.Kind == "skill" || a.Kind == "hook") && contract.ValidArtifactName(a.Name) && (authorized == nil || authorized(a)) && CheckArtifactFilePaths(a.Files) != nil {
				d.Refused = append(d.Refused, a)
				moved = true
				continue
			}
			out = append(out, a)
		}
		return out
	}
	d.Added, d.Updated = keep(d.Added), keep(d.Updated)
	if moved {
		d.InSync = revisionApplied && len(d.Added) == 0 && len(d.Updated) == 0 && len(d.Removed) == 0
	}
	return d
}

// ApplyOptions collects the parameters for Apply.
type ApplyOptions struct {
	BundleFS fs.FS                 // FS with the bundled skills (paths: "bundled/<name>/…")
	KBRoots  map[string]string     // KB name → absolute path on disk
	Provider configurator.Provider // destination provider
	BaseDir  string                // base directory where artifacts are materialized
	DryRun   bool                  // if true, writes nothing
	// ApprovedMCP holds exact local approvals keyed as "kb:<source>\x00<ApprovalName>":
	// MCP descriptors, hooks and executable artifacts (D1141).
	// It is authorization, not verification; Signed is never mutated by it.
	// Next to each hash it carries the stored placeholder binding of the same
	// approval (binding.go).
	ApprovedMCP map[string]string
	// bindingHeld marks the gated artifacts whose approval stands by hash but
	// whose placeholders resolve differently from what was approved (id -> the
	// changes); set by withBindingChecks, never by a caller.
	bindingHeld map[string][]string
	Lock        Lock // current lockfile
	// MCPLauncher is the absolute path of the cartographer command a client
	// starts as `<launcher> mcp exec <kb>/<slug>` for a descriptor that holds a
	// ${secret:...} or ${keychain:...} reference or needs headers the client cannot carry; empty
	// when none was found, and such a descriptor is then skipped. MCPLauncherEnv
	// are the variables a client that filters its environment (Codex) passes on:
	// the token variable of the client configuration.
	MCPLauncher    string
	MCPLauncherEnv []string
	// MCPTokenEnv is the variable the client configuration reads the
	// Cartographer token from: no descriptor may reference it (the launcher
	// refuses it too). MCPReservedNames are the entry names Cartographer's own
	// server owns in a client's config ("cartographer" is always reserved).
	MCPTokenEnv      string
	MCPTokenEnvs     []string // the other servers' token variables, refused too
	MCPReservedNames []string
	// OpenCodeMajor is the installed OpenCode's major version, 0 when the caller
	// did not read it (D2056). The MCP section a KB descriptor is written in
	// depends on it: 2 and later read the native "mcp"."servers", 1.x the V1
	// flat "mcp", and 0 writes the newest shape. Only the client
	// (cmd/cartographer) sets it; an internal caller keeps the native shape.
	OpenCodeMajor int

	// Unplaced are the KB skills and agents this projection has no file for
	// (UnplacedArtifacts, computed by the caller on the manifest before
	// ProjectManifest drops them): the instructions block names them and how to
	// read them through MCP (D1700). Client-side only.
	Unplaced []contract.Artifact

	// ActivePlugins are the plugins whose artifacts may be installed: approved,
	// enabled and read back from the store at the approved digest. Filled by
	// the caller; a plugin artifact whose plugin is absent installs nothing.
	ActivePlugins map[string]bool

	// Scope selects which half of the destination matrix this apply writes
	// through (D193). The zero value is ScopeGlobal, so every existing caller
	// keeps the destinations it had; ScopeProject materializes into a bound
	// workspace's own project-local directories, with BaseDir set to that
	// workspace. Nothing else about Apply changes: the diff, the trust chain,
	// the placeholder expansion and the safepath refusals are the same.
	Scope contract.Scope
	// BackupDir is the client directory's BackupDirName folder: a skill, agent
	// or hook whose files differ from what was recorded is copied there before
	// it is rewritten (D100040), and the copies of the
	// artifacts that left the lock are removed. Empty keeps no copy.
	// BackupScope is "global" or the workspace's canonical path.
	BackupDir, BackupScope string
	// CoOwnedPaths are managed paths (slash form) that another projection of
	// the same workspace still records (LockFile.CoOwnedPaths, D364). Apply
	// never prunes them: the file stays for the projection that owns it too.
	CoOwnedPaths map[string]bool
	// InstructionsMerged, when set, is the block content of every provider of
	// this run that resolves to the same physical instructions file (#2449, D-new
	// shared-instructions-file): this Apply writes it in place of its own body, so
	// the sharers converge on one block. Built by MergeInstructionsParts from the
	// parts a dry run of each sharer reports.
	InstructionsMerged *InstructionsParts

	// SkipLockWrite, if true, computes AppliedResult.NewLock but does not persist
	// it to <BaseDir>/LockFileName. Used by the multi-provider clients
	// (cartographer connect/sync) that write a v2 LockFile (see
	// ReadLockFile/WriteLockFile) with the Locks of several providers in the
	// same file.
	SkipLockWrite bool

	// ExpandPlaceholders, SearchRoots and Paths drive the client-side expansion
	// of {{repo:<key>}}/{{path:<name>}} (D75 WP3) at materialization time. Set
	// ONLY by client callers (cmd/cartographer); internal/mcpserver never sets
	// them — the MCP server never expands anything (D75): only the client knows
	// its own local filesystem.
	ExpandPlaceholders bool
	SearchRoots        []string
	Paths              map[string]string
	// Placeholders are the keys to pre-resolve before anything is expanded,
	// "kind:key" -> the KBs citing it (D262): the ones the server listed for
	// the KBs bound to this projection, concept-only keys included. Apply
	// adds the keys found in the manifest's own artifacts, so the "Local
	// paths" table covers the whole KB and not only the artifacts this Apply
	// rewrites. Only read when ExpandPlaceholders is set.
	Placeholders map[string][]string
	// FeedbackMode is the server's feedback.destination mode ("github",
	// "custom", "off"; "" is github), from sync_pull. It selects the feedback
	// bullet of the shared operational section, so it is part of the block's
	// client-owned hash through that text.
	FeedbackMode string
	// PathRegistries are the bound KBs' declared placeholder vocabularies
	// (D263), KB name -> registry. Merged in KBOrder (first KB wins on a
	// conflicting default or remote, with a warning); a declared remote is
	// what a repo key is looked up by, and a declared default is the fallback
	// after `paths:` and the repo index, used only if it exists. Only read
	// when ExpandPlaceholders is set.
	PathRegistries map[string]contract.PathRegistry

	// NoHeal reports on-disk divergence (AppliedResult.Divergent) instead of
	// restoring it (D139). The escape hatch for someone deliberately
	// iterating on a materialized copy; off by default, because the default
	// must match what the D138 provenance stamp promises the reader.
	NoHeal bool

	// KBOrder, when non-empty, is the KB names in the order this provider's
	// explicit binding declares them (clientconfig.ClientBinding.KBs, D170) —
	// D182: the "instructions" block's per-KB sections follow this order
	// instead of alphabetical. A KB present in the manifest but absent from
	// KBOrder sorts alphabetically after the declared ones, so a section is
	// never dropped by an ordering change. Empty (no explicit binding, the
	// default meaning "every known KB") keeps the alphabetical fallback.
	KBOrder []string

	// Ancestors is Manifest.Ancestors read off the projection's manifest before
	// the filter, which does not carry it: a KB's region follows its ancestors'
	// whatever KBOrder says (OrderSections).
	Ancestors map[string][]string

	// HeldKBs are the KBs the server was told to serve and could not mount now:
	// their region of the instructions block is carried from the block on disk
	// (heldKBSections) and never rebuilt, and the client carries their lock
	// entries. Set for the global projection of a provider that follows the
	// server, by the sync and by status alike.
	HeldKBs []string

	// InstructionsRel, when non-empty, is the project-scope file the
	// "instructions" block goes into, instead of the matrix cell (D1019): a
	// derived or `local` binding must not edit a tracked CLAUDE.md (D1019).
	// Only read for ScopeProject. A block recorded elsewhere is removed.
	InstructionsRel string

	// NoInstructionsBlock: this projection writes no block. Only one the lock
	// records there is removed: another one in that file is a teammate's.
	NoInstructionsBlock bool

	// HeldBlockPaths: files of the held KBs' entries, taken out of Lock.
	HeldBlockPaths []string

	// KeepTrackedBlocks leaves a block in a tracked file (derived bindings).
	KeepTrackedBlocks bool

	// LocalMode (hand-made `local`): a block it wrote stays once git tracks the
	// file; nobody re-bound.
	LocalMode bool

	// DropLocalBlock (`tracked`, `none`): our block leaves the local
	// instructions file whatever the lock says (an older client drops the mode).
	DropLocalBlock bool

	// WithholdLocalPaths keeps this machine's absolute paths out of the
	// instructions block (#1897): the "Local paths" table has no rows, and the
	// {{repo:<key>}}/{{path:<name>}} placeholders in the KB's own instruction
	// text stay as written instead of being expanded; the paragraph that closes
	// the block points to `cartographer resolve`. The client sets it, from
	// InstructionsDestTracked, when the project-scope file the block goes into
	// is tracked by git (or lands outside the workspace): a file everyone who
	// clones the repository shares. Skills, agents and the other kinds are
	// written to their own files and are expanded as usual. It is part of what
	// Apply and the status diff both judge the recorded PathsSectionHash with,
	// so the two callers set it from the same answer.
	WithholdLocalPaths bool

	// WithholdKBs are KBs the instructions block must not name: a lineage KB
	// (not bound by hand) whose instructions the client left out of a block
	// written into a file git tracks. The environment lines (subagents
	// installed, agents as skills, not installed, hooks that never fire,
	// skills and agents with no file) skip its artifacts too, so the tracked
	// file learns neither the KB's name nor its artifacts'; they still
	// install. The client sets it from the same answer as WithholdLocalPaths,
	// for Apply and the status diff alike.
	WithholdKBs []string

	// ReachKBs are the KBs the folder only reaches read-only (its subtree, trade
	// and transversal KBs it does not bind), sorted: the block names them on one
	// line after its KB regions (contract.ReachSentence), never as a region. The
	// client sets it from one function (reachKBs of the projection) for Apply and
	// the status diff alike, and never for the user-level block or a file git
	// tracks. It is client-owned text: it enters the recorded PathsSectionHash
	// only when present, so a block without it keeps its hash.
	ReachKBs []string

	// FolderOverride is the one line at the top of the folder's instructions
	// block that takes precedence over the user-level instructions (the client
	// builds it with ExcludeOverrideLine, "" for none). Client-owned text of the
	// block: it enters the recorded PathsSectionHash, so Apply and the status
	// diff, which both receive it from the same function, agree on it, and a
	// block that holds nothing else is this line alone.
	FolderOverride string

	// HookSettingsRel, when non-empty, is the project-scope settings file
	// Claude Code hooks are registered in, instead of .claude/settings.json:
	// a derived workspace binding never edits a settings.json git tracks, so
	// it registers in ClaudeLocalSettings (#1198). Only read for ScopeProject
	// and the claude provider.
	HookSettingsRel string

	// Skipped are the artifacts the resolver left out of this projection
	// (ProjectionResult.Notes through ReportNotes). They are not in the projected
	// manifest, so the client environment section takes them from here.
	Skipped []SkippedNote
}

// claudeHookSettings is, for an Apply with HookSettingsRel, the settings
// files it strips Claude Code hooks from: HookSettingsRel, where it registers
// them, then settings.json unless git tracks it (or cannot say), so an entry an
// earlier version left there moves. nil for the default (registerHookSettings,
// removeHookEntries).
func claudeHookSettings(opts ApplyOptions) []string {
	if opts.Provider != configurator.ProviderClaudeCode || opts.Scope != contract.ScopeProject || opts.HookSettingsRel == "" {
		return nil
	}
	if tracked, err := gitTracksFile(opts.BaseDir, claudeSettingsFiles[0]); err == nil && !tracked {
		return []string{opts.HookSettingsRel, claudeSettingsFiles[0]}
	}
	return []string{opts.HookSettingsRel}
}

// instructionsDest is the file, relative to opts.BaseDir, the instructions
// block of this Apply lives in.
func instructionsDest(opts ApplyOptions) string {
	if opts.Scope == contract.ScopeProject && opts.InstructionsRel != "" {
		return opts.InstructionsRel
	}
	return contract.DestDirScoped("instructions", "", opts.Provider, opts.Scope)
}

// InstructionsDestRel is the instructions file of opts, relative to its base dir.
func InstructionsDestRel(opts ApplyOptions) string { return instructionsDest(opts) }

// InstructionsRealPath is the physical file the instructions block of opts
// lives in, every link resolved (a CLAUDE.md that links to AGENTS.md names
// AGENTS.md), or "" when the provider has no instructions destination. A file
// that does not exist yet resolves its directory only. Read-only (#2449).
func InstructionsRealPath(opts ApplyOptions) string {
	rel := instructionsDest(opts)
	if rel == "" {
		return ""
	}
	full := filepath.Join(opts.BaseDir, rel)
	if real, err := filepath.EvalSymlinks(full); err == nil {
		return real
	}
	if real, err := filepath.EvalSymlinks(filepath.Dir(full)); err == nil {
		return filepath.Join(real, filepath.Base(full))
	}
	return full
}

// AppliedResult is the result of Apply.
type AppliedResult struct {
	// InstructionsParts is what this provider's instructions block is made of,
	// nil when it has none (also set on a dry run: the merge of providers that
	// share one file reads it).
	InstructionsParts *InstructionsParts
	NewLock           Lock
	Written           []ManagedFile
	Pruned            []ManagedFile
	// PrunedRoots are the provisioning roots (slash paths relative to the base
	// dir) this run removed because Cartographer created them and the prune left
	// them empty; the caller announces them.
	PrunedRoots []string
	// UnknownRoots (dry run only): recorded roots the prediction could not read.
	UnknownRoots  []string
	NeedsApproval []contract.Artifact
	// ResolutionHeld says, for the NeedsApproval artifacts that were approved
	// for their content, which placeholders now resolve differently from what
	// the approval bound ("kind:key: old -> new"): what is installed stays.
	ResolutionHeld []ResolutionHold
	// HeldKBsWithoutSection are the ApplyOptions.HeldKBs whose region is not in
	// the block on disk: nothing is carried for them, so the client drops their
	// instructions lock entry instead of holding it.
	HeldKBsWithoutSection []string
	// HeldSectionsPath is where the carried held regions are now ("" if none).
	HeldSectionsPath string
	// blockPath is where the block is after this Apply (Lock.InstructionsPath).
	blockPath string
	// blockMode is Lock.InstructionsMode after this Apply.
	blockMode string
	// Unsupported: artifacts whose kind has no known destination for the
	// provider (DestDir == ""). Distinct from NeedsApproval: no approval
	// unblocks them — the provider simply doesn't support them.
	Unsupported []contract.Artifact
	// MCPSkipped: stdio descriptors Apply did not write because a placeholder
	// they cite does not resolve on this machine; installed entries stay. Not
	// Unsupported: the provider supports them, and the fix is a path here.
	MCPSkipped []MCPSkip
	// MCPOnlyUnresolved: the unresolved keys ("kind:key") cited by nothing but
	// the MCPSkipped descriptors, which are skipped, not left verbatim.
	MCPOnlyUnresolved []string
	// Refused: artifacts not materialized because their destination, or a
	// directory component of it, is a symlink (D148). Distinct from
	// Unsupported and NeedsApproval: the provider supports the kind and the
	// artifact is authorized, but writing would land outside the client — see
	// safepath.go. They are not recorded in the lockfile, so the next sync
	// retries and reports again, which is right for a condition only the
	// operator can clear.
	Refused []contract.Artifact
	// Foreign: artifacts left out because of a ForeignError (see
	// ErrForeignDestination). Not Refused: no symlink is involved, the sync is
	// not left half-wired, and the lock keeps whatever it already records.
	Foreign []contract.Artifact
	// RefusedInvalid is the subset of Refused that was refused for its own
	// content (a file path or an MCP/prompt-file spec the client refuses, an
	// invalid name), not for its destination: no symlink is involved, and the
	// fix is in the KB, not on the client (#2531).
	RefusedInvalid []contract.Artifact
	// RefusedCopy and RefusedLink are the subsets of Refused whose cause is
	// known: the copy of the edited files failed (ErrBackupFailed), or the
	// destination is a link. A refusal in neither, nor in RefusedInvalid or
	// RefusedChanged, gets no advice from the final line of a sync.
	RefusedCopy, RefusedLink []contract.Artifact
	// RefusedRemovals: managed artifacts that could not be removed because
	// they, or their registration, sit behind a symlink (D148). Kept apart from
	// Refused on purpose: a refused write leaves the provider unwired, a
	// refused removal leaves something stale behind a provider that works, so
	// only Refused counts as a skipped part of a connect (#1693), which only
	// warns about a removal. A sync warns too, and exits 3 when the removal was
	// refused over a changed file (ChangedFile). They stay in the lockfile and
	// the next sync retries.
	RefusedRemovals []contract.Artifact
	// RefusedChanged: refused over the client's file, changed twice (ChangedFile,
	// also from a removal or repair) or an invalid MCP config (InvalidFile).
	RefusedChanged           []contract.Artifact
	ChangedFile, InvalidFile string
	// Healed: artifacts restored because their files on disk had diverged
	// from what the lockfile recorded (D139). Reported separately from
	// Written: a restore means someone's local change was discarded, which
	// must be visible rather than folded into "3 updated".
	Healed []ManagedFile
	// EditedCopies: the copies kept of edited artifacts before they were
	// rewritten (Planned on a dry run).
	EditedCopies []EditedCopy
	// Reregistered: artifacts whose files were intact but whose registration in
	// a shared file (a hook in settings.json, an entry in config.toml) was gone
	// or could not run: Apply registered them again. Distinct from Healed:
	// nothing local was discarded.
	Reregistered []ManagedFile
	// Deduplicated: installed hooks registered more than once, registered
	// again so that one entry is left (#2919). One per hook.
	Deduplicated []ManagedFile
	// Relocated: artifacts rewritten at the provider's current destination
	// because the lockfile recorded them elsewhere (D360); their old files
	// are in Pruned. Distinct from Healed: nothing local was discarded.
	Relocated []ManagedFile
	// Divergent: on-disk divergence detected but NOT restored, because
	// opts.NoHeal was set.
	Divergent []DriftFinding
	// Warnings: non-fatal messages about individual aspects of materialization
	// that stay partial without failing Apply — today the only case is an
	// OpenCode hook whose KB event has no equivalent in OpenCode's plugin
	// engine (D59, see registerOpenCodePlugin in hooksettings.go): the hook's
	// files are materialized anyway, but no plugin is generated.
	Warnings []string
	// RegistryWarnings: two bound KBs declaring one placeholder key with a
	// different default or remote (D263). Kept apart from Warnings because
	// every projection bound to both KBs reports the same conflict, and the
	// caller prints each one once per sync, not once per provider.
	RegistryWarnings []string
	// PriorUnresolved: the keys the lock this Apply started from already
	// recorded as unresolved (D282). A sync reports in full only the keys
	// that are not here — new since the last sync — and summarizes the rest.
	PriorUnresolved []string
	// HookSettings: the settings file Claude Code hooks were registered in
	// when it is not the default settings.json (the untracked settings.local.json
	// of a derived binding, D1198); empty otherwise. It lets the one-line
	// confirmation name the file actually written (#1275).
	HookSettings string
	// Degraded and Skipped are the resolver's decisions for this projection
	// (D1656): agents installed as skills, and artifacts left out because a
	// requirement is not met. Apply does not decide them (it receives the
	// projected manifest); the caller fills them from ProjectionResult.Notes with
	// ReportNotes. Neither is drift nor pending (D50).
	Degraded []DegradedNote
	Skipped  []SkippedNote
	// Unverified: capabilities an installed artifact depends on while the
	// capability table says `unverified` (see unverifiedCapabilities).
	Unverified []contract.Capability
}

// LockFileName is the lockfile's name, relative to base-dir.
const LockFileName = ".cartographer-sync.lock.json"

// --- Hash ---

// ContentHashDirOS computes the hash of a folder on the real filesystem.
// Reuses ContentHashDir via os.DirFS to avoid code duplication.
func ContentHashDirOS(dirPath string) (string, error) {
	return contract.ContentHashDir(os.DirFS(dirPath), ".")
}

// ContentHashFiles computes the canonical artifact hash for transport-received
// files. It is the counterpart of ContentHashDir and includes paths and modes.
func ContentHashFiles(files []contract.ArtifactFile) string { return contract.HashArtifactFiles(files) }

// shellSafeKBName is the KB name rule (kb.ValidMountName, a package this one
// does not link): only such a name is a bare shell word in a suggested command.
var shellSafeKBName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// keyIDPattern is what a genuine key ID looks like: a SHA-256, lowercase hex.
var keyIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// printableKeyID returns the server-sent key ID as is when it is 64 lowercase
// hexadecimal characters, else quoted and escaped: the message sits beside a
// command meant to be pasted, and the ID is not trusted text.
func printableKeyID(id string) string {
	if keyIDPattern.MatchString(id) {
		return id
	}
	// %q leaves a backtick as is: escape it too, the message holds a code span.
	return strings.ReplaceAll(fmt.Sprintf("%q", id), "`", `\x60`)
}

// VerifyArtifactSignature verifies a KB artifact against the pinned key matching
// its signature key ID. A missing signature is deliberately unsigned, not an error.
func VerifyArtifactSignature(a contract.Artifact, keys map[string]ed25519.PublicKey) error {
	if a.Signature == nil {
		return nil
	}
	if !strings.HasPrefix(a.Source, "kb:") {
		return fmt.Errorf("provisioning: signature on non-KB artifact %s/%s", a.Kind, a.Name)
	}
	key, ok := keys[a.Signature.KeyID]
	if !ok {
		// The key ID is a SHA-256 of the public key, which --pin-key does not
		// take: the message says so and names the flag that fixes it (#2497).
		// The name comes from the server and the command is meant to be pasted.
		// It names a provider: with none, connect targets every detected agent.
		kbName := strings.TrimPrefix(a.Source, "kb:")
		pinName := kbName
		if !shellSafeKBName.MatchString(pinName) {
			pinName = "<kb>"
		}
		return fmt.Errorf("provisioning: unknown signing key for KB %q (key ID %s, the SHA-256 of the signer's public key, not the key itself): pin the KB's Ed25519 public key, 64 hexadecimal characters from the KB's operator, with `cartographer connect <provider> --pin-key %s=<public key>`, naming an agent already connected as <provider> (with none named, connect targets every detected agent): %w", kbName, printableKeyID(a.Signature.KeyID), pinName, ErrSignature)
	}
	if err := artifactsig.Verify(key, artifactsig.Identity{Source: a.Source, Kind: a.Kind, Name: a.Name, Version: a.Version, ContentHash: a.ContentHash}, a.Signature); err != nil {
		return fmt.Errorf("provisioning: verify %s/%s: %w: %w", a.Kind, a.Name, err, ErrSignature)
	}
	return nil
}

// ErrSignature is wrapped by every error that says an artifact's signature does
// not check out against the pinned keys (no pin for its key, or a pin that does
// not verify): the server answered, the pin is what is wrong, which a caller
// must not report as an unreachable server (#1282).
var ErrSignature = errors.New("signature check failed")

// VerifiedManifest returns a copy whose Signed flags are cryptographic
// verification results only. Server-provided Signed values are never trusted.
func VerifiedManifest(m contract.Manifest, pins map[string][]ed25519.PublicKey) (contract.Manifest, error) {
	artifacts := make([]contract.Artifact, 0, len(m.Artifacts))
	var skipped []string
	for _, orig := range m.Artifacts {
		artifacts = append(artifacts, orig)
		a := &artifacts[len(artifacts)-1]
		a.Signed = false
		a.BuiltIn = false
		if a.Source == "bundle" {
			// Built-in means "embedded in this binary", verified locally: the
			// server's source label alone proves nothing. A mismatch is normal
			// version skew or a foreign artifact: skipped, not a failed sync.
			if a.Signature != nil {
				// A signature belongs to a KB artifact: this is a relabelled
				// one, and stays a hard failure as it always was.
				return contract.Manifest{}, fmt.Errorf("provisioning: signature source mismatch for %s/%s", a.Kind, a.Name)
			}
			if !matchesEmbeddedBundle(*a) {
				// Version skew: a bundled skill this client also embeds is
				// replaced by the client's own copy, so it is not pruned.
				if own, ok := embeddedBundleArtifact(a.Kind, a.Name); ok {
					*a = own
					a.BuiltIn = true
					skipped = append(skipped, fmt.Sprintf("bundled skill %s: server and client bundles differ, installing this client's version", a.Name))
					continue
				}
				skipped = append(skipped, fmt.Sprintf("bundle artifact %s/%s from the server does not match this client's embedded bundle: skipped", a.Kind, a.Name))
				artifacts = artifacts[:len(artifacts)-1]
				continue
			}
			// Even on a match the files installed are this client's own, never
			// the ones the server carried (or fetches later).
			own, _ := embeddedBundleArtifact(a.Kind, a.Name)
			*a = own
			a.BuiltIn = true
			continue
		}
		if contract.IsPluginSource(a.Source) {
			// A plugin artifact is built on this client from an approved tree:
			// nothing signs it, so a signature is a forged source label. It
			// stays unsigned and unpinned; its gate is ActivePlugins.
			if a.Signature != nil {
				return contract.Manifest{}, fmt.Errorf("provisioning: signature on plugin artifact %s/%s", a.Kind, a.Name)
			}
			continue
		}
		if a.Signature == nil {
			// A pinned KB signs every artifact it ships (BuildManifest signs each
			// kb: artifact, instructions and mcp included), so an unsigned one
			// under a pin is a stripped signature, not a legacy artifact: fail
			// closed (D906).
			if strings.HasPrefix(a.Source, "kb:") && len(pins[strings.TrimPrefix(a.Source, "kb:")]) > 0 {
				pinned := strings.TrimPrefix(a.Source, "kb:")
				return contract.Manifest{}, &UnsignedPinError{KB: pinned, Unpin: pinned, Artifact: a.Kind + "/" + a.Name}
			}
			continue
		}
		kbName := strings.TrimPrefix(a.Source, "kb:")
		if !strings.HasPrefix(a.Source, "kb:") {
			return contract.Manifest{}, fmt.Errorf("provisioning: signature source mismatch for %s/%s", a.Kind, a.Name)
		}
		keys := make(map[string]ed25519.PublicKey, len(pins[kbName]))
		for _, key := range pins[kbName] {
			id := artifactsig.KeyID(key)
			if _, exists := keys[id]; exists {
				return contract.Manifest{}, fmt.Errorf("provisioning: duplicate signing key ID for KB %q", kbName)
			}
			keys[id] = key
		}
		if err := VerifyArtifactSignature(*a, keys); err != nil {
			return contract.Manifest{}, err
		}
		a.Signed = true
	}
	return contract.Manifest{Revision: m.Revision, GeneratedAt: m.GeneratedAt, Artifacts: artifacts, Skipped: skipped}, nil
}

// UnsignedPinError refuses an unsigned artifact of a KB with a pinned key.
// Unpin is the name --unpin-key takes: a caller that verifies under another
// name than the one the pin is stored under sets it.
type UnsignedPinError struct{ KB, Unpin, Artifact string }

func (e *UnsignedPinError) Error() string {
	return fmt.Sprintf("provisioning: KB %q has a pinned signing key but %s carries no signature: %v; if its server does not sign, remove the pin with `cartographer connect --unpin-key %s` (docs/configurator.md, signing_keys)", e.KB, e.Artifact, ErrSignature, e.Unpin)
}

func (e *UnsignedPinError) Unwrap() error { return ErrSignature }

var (
	embeddedBundleOnce      sync.Once
	embeddedBundleArtifacts map[string]contract.Artifact
)

// embeddedBundleArtifact returns this client's own artifact for a bundled
// skill, built by BuildManifest from the embedded bundle (files included).
// The set includes the CLI skill: it is embedded whatever a server lists, and
// the per-provider choice is the client's filter (withoutCLISkill), after this
// verification. Without it VerifiedManifest dropped the skill with a warning
// and a cli provider never received it (#1774).
func embeddedBundleArtifact(kind, name string) (contract.Artifact, bool) {
	embeddedBundleOnce.Do(func() {
		embeddedBundleArtifacts = map[string]contract.Artifact{}
		m, err := contract.BuildManifest(skillbundle.FS, nil, contract.BuildOptions{IncludeCLISkill: true})
		if err != nil {
			return
		}
		for _, a := range m.Artifacts {
			if a.Source != "bundle" {
				continue
			}
			files, err := contract.ReadArtifactFiles(a, skillbundle.FS, nil)
			if err != nil {
				continue
			}
			a.Files = files
			embeddedBundleArtifacts[a.Kind+"\x00"+a.Name] = a
		}
	})
	a, ok := embeddedBundleArtifacts[kind+"\x00"+name]
	return a, ok
}

// IsBundledArtifact reports whether the binary embeds a bundled artifact of
// this kind and name, compared ignoring case: what a plugin must not shadow.
func IsBundledArtifact(kind, name string) bool {
	if _, ok := embeddedBundleArtifact(kind, name); ok {
		return true
	}
	// Filesystems that fold case would make "Name" the bundled directory.
	for k := range embeddedBundleArtifacts {
		if configurator.SameSegment(k, kind+"\x00"+name) {
			return true
		}
	}
	return false
}

// matchesEmbeddedBundle reports whether an artifact labelled "bundle" is this
// client's embedded artifact: same kind, name and content hash, and, when files
// are carried, files that hash to it.
func matchesEmbeddedBundle(a contract.Artifact) bool {
	own, ok := embeddedBundleArtifact(a.Kind, a.Name)
	if !ok || own.ContentHash != a.ContentHash {
		return false
	}
	return len(a.Files) == 0 || ContentHashFiles(a.Files) == a.ContentHash
}

// ContentHashDirOSForKind is contentHashDirOS exported for callers that must
// reproduce a materialized artifact's hash — the client's own status check
// and its tests (D139). It derives the executable flag from the kind and the
// filesystem alone: on a filesystem with no execute bit that is exact for a
// hook and blind for every other kind, so a caller verifying a *lockfile* entry
// there wants contentHashDirManaged instead, which reads the recorded intent.
func ContentHashDirOSForKind(dirPath, kind string) (string, error) {
	return contentHashDirOS(dirPath, kind)
}

func contentHashDirOS(dirPath, kind string) (string, error) {
	return contract.ContentHashDirWith(os.DirFS(dirPath), ".", func(path string, executable bool) bool {
		return contract.EffectiveExecutable(kind, path, executable)
	}, nil, 0)
}

// contentHashDirManaged is contentHashDirOS for a directory that a lockfile
// entry describes: the executable flag is resolved through mf, so it survives a
// filesystem that cannot report one (see ManagedFile.executableOnDisk). owned,
// when not empty, restricts the hash to the files the lockfile records (the
// materialized hash covers exactly those, so a foreign file must not change it).
func contentHashDirManaged(mf ManagedFile, dirPath string, owned map[string]bool) (string, error) {
	var include func(string) bool
	if len(owned) > 0 {
		include = func(rel string) bool { return owned[rel] }
	}
	return contract.ContentHashDirWith(os.DirFS(dirPath), ".", func(path string, executable bool) bool {
		return mf.executableOnDisk(path, executable)
	}, include, 0)
}

// ValidArtifactName is ValidArtifactName for the client's sync_pull decode.
func ValidArtifactName(name string) bool { return contract.ValidArtifactName(name) }

// ValidArtifactFilePath is contract.ValidArtifactFilePath for the client's sync_pull decode.
func ValidArtifactFilePath(p string) bool { return contract.ValidArtifactFilePath(p) }

// ErrInvalidArtifactFile is the refusal for an artifact whose file paths are
// not ValidArtifactFilePath or collide: that artifact is skipped, the sync goes on.
var ErrInvalidArtifactFile = errors.New("invalid artifact file")

// ErrForeignDestination matches a ForeignError: a skill, agent or hook whose
// destination already exists and the lockfile does not record (it is the
// user's, so it is neither overwritten nor later pruned), an MCP entry of the
// client's own config the lock does not record, a name Cartographer keeps for
// its own entry, or a descriptor that reads the token variable. It is not an
// IsRefusal: the artifact is left out with a warning and listed in
// AppliedResult.Foreign, which no exit code counts.
var ErrForeignDestination = errors.New("destination not created by Cartographer")

// CheckArtifactFilePaths refuses an artifact whose files carry a path that is
// not ValidArtifactFilePath, or two files that name the same path
// (case-insensitively: the filesystems a client runs on may fold case).
func CheckArtifactFilePaths(files []contract.ArtifactFile) error {
	_, err := RefusedFilePath(files)
	return err
}

// RefusedFilePath is CheckArtifactFilePaths that also names the path the client
// refuses ("" when none): the duplicate one for a duplicate.
func RefusedFilePath(files []contract.ArtifactFile) (string, error) {
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		if !ValidArtifactFilePath(f.Path) {
			return f.Path, fmt.Errorf("%w: invalid file path %q", ErrInvalidArtifactFile, f.Path)
		}
		k := strings.ToLower(f.Path)
		if seen[k] {
			return f.Path, fmt.Errorf("%w: duplicate file path %q", ErrInvalidArtifactFile, f.Path)
		}
		seen[k] = true
	}
	return "", nil
}

// --- Manifest ---

// contentHashBytes computes a deterministic sha256 hex of raw data, with no
// filename prefix — used for artifacts whose content is generated in memory
// instead of read from a file with its own name (kind "instructions", D56).
func contentHashBytes(data []byte) string {
	h := sha256.Sum256(data)
	return fmt.Sprintf("%x", h)
}

// directiveRe matches a session-global directive declaration line (D183):
// "<!-- cartographer:directive:<key>:<value> -->", matched as a full line
// (after trimming) so a KB can document the syntax in its own prose without
// declaring anything — the same defensive shape as preambleNoneRe and D182's
// "cartographer:kb:<name>:begin/end" markers, and the same D162 metasyntax
// trap both of those had to account for. Unlike preambleNoneRe, a directive
// may appear anywhere in the curated body, not only the first line.
//
// <key> and <value> are each required to be non-empty and to contain no ':',
// so the split stays unambiguous — a line with an extra ':' inside either
// part, or an empty key/value, is simply not recognised: strict rather than
// clever. <key> additionally excludes whitespace (it names a machine token,
// like "language" or "timezone"); <value> may contain internal spaces.
var directiveRe = regexp.MustCompile(`(?i)^<!--\s*cartographer:\s*directive:\s*([^:\s]+):([^:]+?)\s*-->\s*$`)

// directiveFenceMarkers are the code-fence delimiters extractDirectives
// recognises (pragmatic CommonMark subset) — the same pair
// okf.headingEligibleLines uses for the identical "documenting the syntax"
// concern with markdown headings. Kept local rather than exported from okf:
// this is the only caller, and the two scanners have no other reason to
// share code.
var directiveFenceMarkers = [...]string{"```", "~~~"}

// directiveFenceOpenMarker returns the fence marker ("```" or "~~~") if the
// trimmed line opens a code fence, or "" otherwise.
func directiveFenceOpenMarker(trimmed string) string {
	for _, m := range directiveFenceMarkers {
		if strings.HasPrefix(trimmed, m) {
			return m
		}
	}
	return ""
}

// extractDirectives scans every line of content — the generated content of a
// KB's "instructions" artifact, curated body included — for directive
// declarations and returns the key→value pairs found. Only the curated body
// can ever match: the generated wrapper text around it (the routing
// sentence, the operational bullets, the D182 scope sentence) is fixed,
// hardcoded English prose that never takes the "<!-- cartographer:...-->"
// shape, so scanning the whole artifact content is equivalent to scanning
// only the curated section.
//
// Lines inside a fenced code block are never eligible: an operator
// documenting the marker's syntax with a worked example — the marker alone
// on its own line inside a ``` fence, the natural way to show it — must not
// declare anything either. Full-line matching alone only protects a marker
// embedded mid-paragraph (D162's metasyntax trap); a standalone example line
// inside a fence needs this additional check.
//
// A key declared twice within the SAME content keeps its LAST value,
// silently: there is only one author to ask, so there is nothing to
// adjudicate the way there is between two KBs (DetectDirectiveCollisions).
func extractDirectives(content string) map[string]string {
	var out map[string]string
	walkDirectives(content, func(_ int, key, value string) {
		if out == nil {
			out = make(map[string]string)
		}
		out[key] = value
	})
	return out
}

// walkDirectives calls fn for every directive declaration of content, with the
// index of its line: the one scan extractDirectives and removeDirectiveLines
// share, so what is read as a directive and what is removed as one never differ.
func walkDirectives(content string, fn func(line int, key, value string)) {
	inFence := false
	fenceMarker := ""
	for i, l := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(l)
		if inFence {
			if strings.HasPrefix(trimmed, fenceMarker) {
				inFence = false
			}
			continue
		}
		if marker := directiveFenceOpenMarker(trimmed); marker != "" {
			inFence = true
			fenceMarker = marker
			continue
		}
		m := directiveRe.FindStringSubmatch(trimmed)
		if m == nil {
			continue
		}
		key, value := m[1], strings.TrimSpace(m[2])
		if key == "" || value == "" {
			continue
		}
		fn(i, key, value)
	}
}

// Collision is one kind+name claimed by two or more KBs (D171). Sources are the
// full source strings ("kb:<name>"), sorted, so a report is deterministic.
type Collision struct {
	Kind    string
	Name    string
	Sources []string
}

// DetectCollisions reports every kind+name claimed by two or more distinct KBs.
//
// The bundle never participates: a kind+name held by one KB and by the bundle is
// the deliberate override MergeArtifacts resolves in the KB's favour, and the
// bundle is single, so that choice is unambiguous. Two KBs are a different
// matter — preferArtifact picks the alphabetically first source, silently, and
// nothing downstream records that the other copy ever existed. Worse, the choice
// is unstable: unmounting the winning KB makes the losing one appear, changing
// what an agent reads with nothing announcing it.
//
// The same source appearing twice is not a collision. That is the ordinary
// shape of the client's merge, where every per-KB sync_pull response carries the
// same bundled artifacts.
func DetectCollisions(artifacts []contract.Artifact) []Collision {
	sourcesByKey := make(map[string]map[string]bool)
	for _, a := range artifacts {
		if !strings.HasPrefix(a.Source, "kb:") {
			continue
		}
		k := a.Kind + "\x00" + a.Name
		if sourcesByKey[k] == nil {
			sourcesByKey[k] = make(map[string]bool)
		}
		sourcesByKey[k][a.Source] = true
	}

	var out []Collision
	for key, sources := range sourcesByKey {
		if len(sources) < 2 {
			continue
		}
		kind, name, _ := strings.Cut(key, "\x00")
		names := make([]string, 0, len(sources))
		for source := range sources {
			names = append(names, source)
		}
		sort.Strings(names)
		out = append(out, Collision{Kind: kind, Name: name, Sources: names})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// DirectiveValue pairs one declared value of a session-global directive with
// the KB source that declared it ("kb:<name>").
type DirectiveValue struct {
	Value  string
	Source string
}

// DirectiveCollision is one session-global directive key (D183, the
// "<!-- cartographer:directive:<key>:<value> -->" marker recognised by
// directiveRe) declared with two or more different values among the KBs
// compared. Values are sorted by Source, so a report is deterministic.
type DirectiveCollision struct {
	Key    string
	Values []DirectiveValue
}

// DetectDirectiveCollisions reports every session-global directive key
// declared with two or more different values among the given artifacts'
// kind "instructions" entries.
//
// Scoped the same way DetectCollisions is: it inspects exactly the artifacts
// it is given, and every caller already narrows that slice to one provider's
// bound KBs before calling MergeArtifactsStrict (D170/D171) — two KBs that
// never reach the same client cannot collide on a directive either, for the
// same reason they cannot collide on kind+name.
//
// Same key + same value across two (or more) KBs is not reported: they
// agree, there is nothing to adjudicate. Same key + different value is —
// consistent with D171's "error, not warning" stance for the structural
// kind+name collision.
func DetectDirectiveCollisions(artifacts []contract.Artifact) []DirectiveCollision {
	// key -> source -> value
	bySource := make(map[string]map[string]string)
	for _, a := range artifacts {
		if a.Kind != "instructions" || !strings.HasPrefix(a.Source, "kb:") || len(a.Files) == 0 {
			continue
		}
		for key, value := range extractDirectives(string(a.Files[0].Content)) {
			if bySource[key] == nil {
				bySource[key] = make(map[string]string)
			}
			bySource[key][a.Source] = value
		}
	}

	var out []DirectiveCollision
	for key, bySrc := range bySource {
		values := make(map[string]bool, len(bySrc))
		for _, v := range bySrc {
			values[v] = true
		}
		if len(values) < 2 {
			continue
		}
		dvs := make([]DirectiveValue, 0, len(bySrc))
		for source, value := range bySrc {
			dvs = append(dvs, DirectiveValue{Value: value, Source: source})
		}
		sort.Slice(dvs, func(i, j int) bool { return dvs[i].Source < dvs[j].Source })
		out = append(out, DirectiveCollision{Key: key, Values: dvs})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// CollisionError reports the collisions that stopped a merge — structural
// (kind+name, D171) and/or directive (key+value, D183). It renders as a
// multi-line report rather than one line: a caller printing "Error: <err>" must
// still produce something an operator can act on without a second command.
type CollisionError struct {
	Collisions []Collision
	Directives []DirectiveCollision
	// Locked are keyed directives of a KB whose rules are locked that a KB
	// depending on it declares with another value (kb-inheritance).
	Locked []LockedViolation
}

func (e *CollisionError) Error() string {
	var sb strings.Builder
	if len(e.Collisions) > 0 {
		sb.WriteString("the same artifact is claimed by more than one KB:\n")
		for _, c := range e.Collisions {
			fmt.Fprintf(&sb, "  %s/%s: claimed by %s\n", c.Kind, c.Name, strings.Join(c.Sources, ", "))
		}
		sb.WriteString("rename the artifact in all but one of those KBs, or stop binding them to the same client\n")
	}
	if len(e.Directives) > 0 {
		sb.WriteString("the same session-global directive key is declared with different values by more than one KB:\n")
		for _, d := range e.Directives {
			parts := make([]string, len(d.Values))
			for i, v := range d.Values {
				parts[i] = fmt.Sprintf("%s=%q by %s", d.Key, v.Value, v.Source)
			}
			fmt.Fprintf(&sb, "  %s: %s\n", d.Key, strings.Join(parts, ", "))
		}
		sb.WriteString("change the directive's value to agree in all but one of those KBs, or stop binding them to the same client\n")
	}
	if len(e.Locked) > 0 {
		sb.WriteString("a directive of a KB whose rules are locked is declared with another value by a KB that depends on it:\n")
		for _, l := range e.Locked {
			fmt.Fprintf(&sb, "  %s: %q is locked by %s and declared %q by %s\n", l.Key, l.LockedValue, l.LockedBy, l.OtherValue, l.Other)
		}
		sb.WriteString("remove the directive from the descendant or give it the locked value\n")
	}
	return strings.TrimRight(sb.String(), "\n")
}

// MergeArtifactsStrict is MergeArtifacts with the KB↔KB collision — structural
// (kind+name, D171) or directive (key+value, D183) — turned into an error
// instead of an alphabetical coin flip or a silently unresolved disagreement.
// It is what the client uses: a warning about an artifact or a directive the
// agent then actually reads is worse than a failed sync, because at that
// point the wrong answer is silent.
//
// BuildManifest keeps using MergeArtifacts: server-side a manifest is built for
// one KB plus the bundle, where a KB↔KB collision cannot arise by construction.
func MergeArtifactsStrict(artifacts []contract.Artifact) (contract.Manifest, error) {
	collisions := DetectCollisions(artifacts)
	directives := DetectDirectiveCollisions(artifacts)
	if len(collisions) > 0 || len(directives) > 0 {
		return contract.Manifest{}, &CollisionError{Collisions: collisions, Directives: directives}
	}
	return contract.MergeArtifacts(artifacts), nil
}

// --- Lockfile ---

// ReadLock reads the JSON lockfile from the given path.
// If the file doesn't exist, returns Lock{} without error (first run).
func ReadLock(path string) (Lock, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Lock{}, nil
	}
	if err != nil {
		return Lock{}, fmt.Errorf("provisioning: read lock %s: %w", path, err)
	}
	var lock Lock
	if err := json.Unmarshal(data, &lock); err != nil {
		return Lock{}, fmt.Errorf("provisioning: parse lock %s: %w", path, err)
	}
	// Read as untrusted like ReadLockFile (#1824): the client prunes from it.
	lock, _ = sanitizeLock(lock.Provider, "", filepath.Dir(path), lock)
	return lock, nil
}

// WriteLock serializes and writes the lockfile to the given path.
// Creates the parent directories if needed.
func WriteLock(path string, lock Lock) error {
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return fmt.Errorf("provisioning: serialize lock: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("provisioning: mkdir lock dir: %w", err)
	}
	if err := writeFileAtomicNoFollow(filepath.Dir(path), path, data, 0o644); err != nil {
		return fmt.Errorf("provisioning: write lock %s: %w", path, err)
	}
	return nil
}

// --- Lockfile v2 (multi-provider) ---

// LockFile is the v2 format of the lockfile written by the multi-provider CLI
// client (cartographer connect/sync): one Lock per connected provider, indexed by
// provider name, in the same .cartographer-sync.lock.json file (LockFileName).
//
// Backward compatibility: v1 lockfiles (written by the removed `sync_apply` MCP tool or the
// old cartographer-configure, a single provider with a top-level "provider"
// field) are automatically migrated on read by ReadLockFile.
type LockFile struct {
	Providers map[string]Lock `json:"providers"`
	// Workspaces holds the per-workspace applied state (D193), keyed by the
	// workspace's canonical path. It is a SEPARATE namespace from Providers on
	// purpose: prune deletes every managed file its lock names, so a key that
	// could resolve to the wrong projection would delete another workspace's
	// files. Two maps make that mistake unrepresentable rather than unlikely.
	// Absent — every lockfile written before D193 — means "no workspace
	// projection", and the global one is untouched.
	Workspaces map[string]WorkspaceLocks `json:"workspaces,omitempty"`

	// Dropped lists the managed entries ReadLockFile left out because their
	// path does not stay inside the client directory (#1824). It is a report
	// of one read, never persisted.
	Dropped []DroppedEntry `json:"-"`
}

// DroppedEntry is a lockfile entry ReadLockFile ignored: its Path was empty,
// absolute or left the base dir. Workspace is empty for a global projection.
type DroppedEntry struct {
	Provider, Workspace, Kind, Name, Path string
	// Misplaced: inside the client directory, not where that artifact goes.
	Misplaced bool
}

// lockedArtifact reports whether p is where Cartographer puts that skill, agent
// or hook, in either scope; folder is its directory, the agent's file, or "" for
// a hook companion. A client that is not built in is judged by the path's shape.
func lockedArtifact(provider, kind, name, p string) (folder string, ok bool) {
	if kind != "skill" && kind != "agent" && kind != "hook" ||
		name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", false
	}
	p = path.Clean(filepath.ToSlash(p))
	scopes := []contract.Scope{contract.ScopeGlobal, contract.ScopeProject}
	builtin := isBuiltinProvider(provider)
	if kind == "hook" {
		companionOf := []configurator.Provider{configurator.Provider(provider)}
		if !builtin {
			for _, d := range configurator.Providers() {
				companionOf = append(companionOf, d.Provider)
			}
		}
		for _, c := range companionOf {
			for _, scope := range scopes {
				if rel := HookPluginRelPath(c, name, scope); rel != "" && p == rel {
					return "", true
				}
			}
		}
	}
	// A plugin client's cell comes first: the shape below cannot tell a parent
	// folder named like the artifact from the artifact's own.
	for _, scope := range scopes {
		dest := contract.DestDirScoped(kind, name, configurator.Provider(provider), scope)
		if dest != "" && (kind == "agent" && p == dest || kind != "agent" && strings.HasPrefix(p, dest+"/")) {
			return dest, true
		}
	}
	parts := strings.Split(p, "/")
	if builtin || len(parts) < 2 {
		return "", false
	}
	if kind == "agent" {
		if ext, found := strings.CutPrefix(parts[len(parts)-1], name+"."); found && ext != "" {
			return p, true
		}
		return "", false
	}
	if i := slices.Index(parts[:len(parts)-1], name); i >= 0 {
		return strings.Join(parts[:i+1], "/"), true
	}
	return "", false
}

// lockedFolder is lockedArtifact's folder of a lock row of provider.
func lockedFolder(provider configurator.Provider) func(ManagedFile) string {
	return func(mf ManagedFile) string {
		folder, _ := lockedArtifact(string(provider), mf.Kind, mf.Name, mf.Path)
		return folder
	}
}

// lockPathLocal reports whether a recorded managed path (slash form) stays
// inside the directory it is relative to. The lockfile is read as untrusted
// (#1824): prune and verify join this path to the base dir and act on it.
func lockPathLocal(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return false
	}
	// Spelled the same on every OS: a lockfile is data, and a Windows spelling
	// (a ".." segment behind a backslash, a drive letter) is not local anywhere.
	if len(p) >= 2 && p[1] == ':' && (p[0]|0x20) >= 'a' && (p[0]|0x20) <= 'z' {
		return false
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return false
		}
	}
	native := filepath.FromSlash(p)
	if filepath.IsAbs(native) || filepath.Clean(native) == "." {
		return false
	}
	return filepath.IsLocal(native)
}

// lockBaseOK reports whether lock.BaseDir may be trusted for the projection it
// is stored under: empty (the lockfile's own directory), or absolute and clean,
// and for a workspace projection equal to the workspace key (SetProjection
// always writes it so). A global projection records none (sync writes one only
// when the base dir is not the lockfile's own directory, which for a global
// projection it never is), so a recorded one must be home, the directory holding
// the lockfile, when known. A planted base_dir would move every managed path
// onto another directory.
func lockBaseOK(workspace, home string, lock Lock) bool {
	if workspace != "" {
		return lock.BaseDir == workspace && filepath.IsAbs(workspace) && filepath.Clean(workspace) == workspace
	}
	if lock.BaseDir == "" {
		return true
	}
	if !filepath.IsAbs(lock.BaseDir) || filepath.Clean(lock.BaseDir) != lock.BaseDir {
		return false
	}
	if home == "" {
		return true
	}
	if abs, err := filepath.Abs(home); err == nil {
		home = abs
	}
	return lock.BaseDir == filepath.Clean(home)
}

// sanitizeLock drops from lock the entries ReadLockFile and ReadLock refuse to
// hand out (#1824): all of them when the base dir is not trusted, otherwise
// those whose path is not local or is not where Cartographer puts that
// artifact. Kept entries keep their order.
func sanitizeLock(provider, workspace, home string, lock Lock) (Lock, []DroppedEntry) {
	var dropped []DroppedEntry
	// A section of a provider no longer registered (D898) is never resolved to a
	// directory, so its recorded base_dir is data only.
	if _, known := configurator.Lookup(configurator.Provider(provider)); !known && workspace == "" {
		home = ""
	}
	baseOK := lockBaseOK(workspace, home, lock)
	kept := lock.Managed[:0:0]
	for _, mf := range lock.Managed {
		local := baseOK && lockPathLocal(mf.Path)
		ok := local
		// mcp and instructions: a removal takes one entry or block of a shared file.
		if ok && mf.Kind != "mcp" && mf.Kind != "instructions" {
			_, ok = lockedArtifact(provider, mf.Kind, mf.Name, mf.Path)
		}
		if ok {
			kept = append(kept, mf)
			continue
		}
		dropped = append(dropped, DroppedEntry{provider, workspace, mf.Kind, mf.Name, mf.Path, local})
	}
	if len(dropped) > 0 {
		lock.Managed = kept
	}
	return lock, dropped
}

// dropNonLocal sanitizes every Lock of lf and records what it dropped in
// lf.Dropped.
func (lf *LockFile) dropNonLocal(home string) {
	clean := func(workspace string, locks map[string]Lock) {
		providers := make([]string, 0, len(locks))
		for provider := range locks {
			providers = append(providers, provider)
		}
		sort.Strings(providers)
		for _, provider := range providers {
			lock, dropped := sanitizeLock(provider, workspace, home, locks[provider])
			if len(dropped) > 0 {
				locks[provider] = lock
				lf.Dropped = append(lf.Dropped, dropped...)
			}
		}
	}
	clean("", lf.Providers)
	workspaces := make([]string, 0, len(lf.Workspaces))
	for ws := range lf.Workspaces {
		workspaces = append(workspaces, ws)
	}
	sort.Strings(workspaces)
	for _, ws := range workspaces {
		clean(ws, lf.Workspaces[ws].Providers)
	}
}

// ReadLockFile reads the multi-provider lockfile at the given path. If the file
// doesn't exist, returns an empty LockFile (first run) without error. If the file is
// in the legacy v1 format (non-empty top-level "provider" field), migrates it in
// memory to v2.
func ReadLockFile(path string) (LockFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return LockFile{Providers: map[string]Lock{}}, nil
	}
	if err != nil {
		return LockFile{}, fmt.Errorf("provisioning: read lockfile %s: %w", path, err)
	}

	var probe struct {
		Provider string `json:"provider"`
	}
	_ = json.Unmarshal(data, &probe)
	if probe.Provider != "" {
		var v1 Lock
		if err := json.Unmarshal(data, &v1); err != nil {
			return LockFile{}, fmt.Errorf("provisioning: parse legacy lockfile %s: %w", path, err)
		}
		lf := LockFile{Providers: map[string]Lock{v1.Provider: v1}}
		lf.dropNonLocal(filepath.Dir(path))
		return lf, nil
	}

	var lf LockFile
	if err := json.Unmarshal(data, &lf); err != nil {
		return LockFile{}, fmt.Errorf("provisioning: parse lockfile %s: %w", path, err)
	}
	if lf.Providers == nil {
		lf.Providers = map[string]Lock{}
	}
	lf.dropNonLocal(filepath.Dir(path))
	return lf, nil
}

// WriteLockFile serializes and writes the v2 lockfile to the given path.
func WriteLockFile(path string, lf LockFile) error {
	data, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return fmt.Errorf("provisioning: serialize lockfile: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("provisioning: mkdir lockfile dir: %w", err)
	}
	if err := writeFileAtomicNoFollow(filepath.Dir(path), path, data, 0o644); err != nil {
		return fmt.Errorf("provisioning: write lockfile %s: %w", path, err)
	}
	return nil
}

// ForProvider returns the given provider's Lock (zero value if absent).
func (lf LockFile) ForProvider(provider string) Lock {
	if lf.Providers == nil {
		return Lock{}
	}
	return lf.Providers[provider]
}

// SetProvider updates (or adds) the given provider's Lock.
func (lf *LockFile) SetProvider(provider string, lock Lock) {
	if lf.Providers == nil {
		lf.Providers = map[string]Lock{}
	}
	lock.Provider = provider
	lf.Providers[provider] = lock
}

// --- Diff ---

// sourceChanged reports whether the KB (or plugin) an artifact comes from is
// not the one its lock entry recorded. The provenance footer names the source
// KB, so a renamed KB whose content did not change still needs a rewrite
// (#2479). An empty recorded source is an older lockfile: not drift.
func sourceChanged(mf ManagedFile, a contract.Artifact) bool {
	return mf.Source != "" && mf.Source != a.Source
}

// ComputeDiff compares the Manifest with the Lock and returns the Diff.
//
//   - Added: artifacts in the manifest not present in the lock (by kind+name).
//   - Updated: present in both but with a different content_hash, or whose
//     lock entry recorded a non-empty source that differs from the manifest's
//     (sourceChanged); an empty recorded source (a lockfile written before
//     D170) is never drift.
//   - Removed: ManagedFile in the lock no longer present in the manifest.
//   - InSync: identical revisions AND no material difference. Comparing only
//     the revision would lie: Apply marks the revision as applied even when
//     unsigned artifacts remain in NeedsApproval, and those would show up as
//     Added with InSync=true ("in-sync" with missing stuff).
func ComputeDiff(m contract.Manifest, lock Lock) Diff {
	// Map managed files by kind+name (matching key).
	managedByKey := make(map[string]ManagedFile, len(lock.Managed))
	for _, mf := range lock.Managed {
		k := mf.Kind + "\x00" + mf.Name
		// If there are several files for the same artifact, take the first for the hash comparison.
		if _, exists := managedByKey[k]; !exists {
			managedByKey[k] = mf
		}
	}

	var d Diff

	// Map manifest artifacts to detect stale managed entries.
	manifestKeys := make(map[string]bool, len(m.Artifacts))
	for _, a := range m.Artifacts {
		k := a.Kind + "\x00" + a.Name
		manifestKeys[k] = true

		mf, exists := managedByKey[k]
		if !exists {
			d.Added = append(d.Added, a)
		} else if mf.ContentHash != a.ContentHash || sourceChanged(mf, a) {
			d.Updated = append(d.Updated, a)
		}
	}

	// Removed: managed files no longer in the manifest. The bootstrap hook (D60,
	// BootstrapHookName, and the write-findings hook of D353) is excluded: it's a client-side artifact, never present in
	// the server manifest by construction — treating it as "removed" would make
	// it disappear on every sync instead of staying stable between one
	// EnsureBootstrapHook and the next (see also the twin carry-forward in Apply).
	for _, mf := range lock.Managed {
		if isClientOwned(mf) {
			continue
		}
		k := mf.Kind + "\x00" + mf.Name
		if !manifestKeys[k] {
			d.Removed = append(d.Removed, mf)
		}
	}

	d.InSync = m.Revision == lock.AppliedRevision &&
		len(d.Added) == 0 && len(d.Updated) == 0 && len(d.Removed) == 0

	return d
}

// FilterForProvider returns a copy of m with only the artifacts that have a
// known destination for the provider (DestDir != ""). Used by status
// for honest per-provider counts and diffs: a kind the provider can't
// materialize isn't "missing", it simply doesn't apply (e.g. hook
// exists only for Claude Code — D48; agent for Claude Code and OpenCode — D55).
// It never degrades an agent to a skill: kept for API stability, the sync and
// status paths use ProjectManifest.
func FilterForProvider(m contract.Manifest, provider configurator.Provider) contract.Manifest {
	var out contract.Manifest
	for _, a := range m.Artifacts {
		if contract.DestDir(a.Kind, a.Name, provider) != "" && !contract.AgentSkipped(a, provider) {
			out.Artifacts = append(out.Artifacts, a)
		}
	}
	// The revision describes the artifacts, so it must be recomputed rather
	// than inherited (D170). Two providers receiving different sets under one
	// revision string make ComputeDiff.InSync lie, and — once bindings decide
	// those sets — changing a binding would not change the revision, so no
	// drift would ever be detected. Filtering preserves relative order, and m
	// arrives sorted from MergeArtifacts, so ComputeRevision's precondition
	// still holds.
	out.Revision = contract.ComputeRevision(out.Artifacts)
	// Skipped carries the warnings VerifiedManifest left for Apply to
	// print; a real sync applies the filtered manifest, so they must survive.
	out.Skipped = m.Skipped
	return out
}

// SelectForSources keeps the artifacts a provider bound to `allowed` may
// receive (D170).
//
// It must be applied to the per-KB sync_pull responses, BEFORE the merge, and
// callers must pass only the responses of the allowed KBs. Filtering the merged
// manifest instead is wrong: MergeArtifacts has already discarded candidates,
// so if `kb-A` overrides a bundled skill and the provider is bound only to
// `kb-B`, the merge keeps `kb-A`'s copy and a source filter then deletes it —
// the provider loses the skill instead of receiving the bundled one. The server
// performs the same KB-over-bundle merge inside each single-KB pull, so a
// candidate the client never received cannot be reconstructed.
//
// Given that, the check here is a local guarantee rather than the load-bearing
// one: a bundled artifact reaching this function arrived in an allowed KB's
// response by construction, and a `kb:` artifact from outside `allowed` would
// mean the server answered for a KB that was not asked for.
//
// `allowed` is always explicit — nil is "no KBs", never a wildcard. Callers
// resolve the default through clientconfig.Config.BoundKBs.
func SelectForSources(candidates []contract.Artifact, allowed []string) []contract.Artifact {
	permitted := make(map[string]bool, len(allowed))
	for _, kb := range allowed {
		permitted["kb:"+kb] = true
	}
	out := make([]contract.Artifact, 0, len(candidates))
	for _, a := range candidates {
		if a.Source == "bundle" || permitted[a.Source] {
			out = append(out, a)
		}
	}
	return out
}

// KindCount is the installed-vs-total count of provisioning artifacts of a given
// kind, for one provider. Installed counts ManagedFile entries whose ContentHash
// still matches the manifest (i.e. not stale/pending an update).
type KindCount struct {
	Installed, Total int
}

// KindCounts aggregates per-kind counts of m's artifacts (Total) against lock's
// managed files (Installed), keyed by Kind ("skill", "agent", "hook", ...). Used by
// `cartographer status` to render a compact per-kind summary
// (e.g. "skill 4/5 · agent 2/2 · hook 1/1") alongside the overall drift status.
func KindCounts(m contract.Manifest, lock Lock) map[string]KindCount {
	managedByKey := make(map[string]ManagedFile, len(lock.Managed))
	for _, mf := range lock.Managed {
		k := mf.Kind + "\x00" + mf.Name
		if _, exists := managedByKey[k]; !exists {
			managedByKey[k] = mf
		}
	}

	counts := make(map[string]KindCount)
	for _, a := range m.Artifacts {
		c := counts[a.Kind]
		c.Total++
		if mf, ok := managedByKey[a.Kind+"\x00"+a.Name]; ok && mf.ContentHash == a.ContentHash {
			c.Installed++
		}
		counts[a.Kind] = c
	}
	return counts
}

// --- Apply ---

// Apply materializes built-in and KB artifacts into BaseDir, prunes stale managed
// entries and writes the updated lockfile.
//
// Safety rules:
//   - BuiltIn:true or a KB-sourced artifact, signed or not → copy/update into
//     BaseDir for the given provider (D906: the client has no trust switch; what
//     a KB ships is installed, after the pull's signature and path checks).
//   - an MCP descriptor → only with a local approval bound to its content hash
//     (ApprovedMCP), signed or not; otherwise NeedsApproval.
//   - a KB hook, or any KB artifact shipping an executable file (D1141) → the
//     same approval, and a signature does not count, pinned key or not (it
//     proves the origin, never consent); otherwise NeedsApproval and what is
//     installed stays untouched.
//
// Providers supported for direct materialization:
//   - claude: skill in .claude/skills/<name>/, agent in .claude/agents/<name>.md,
//     hook in .claude/hooks/<name>/ — and registered/updated in
//     .claude/settings.json (D57, see registerHookSettings)
//   - opencode: skill in .config/opencode/skills/<name>/, agent in .config/opencode/agents/<name>.md
//     (D55 — translated content, see translateAgentForProvider, not verbatim);
//     hook in .opencode/hooks/<name>/ — and, if the event has an equivalent in
//     OpenCode's plugin engine, a generated JS plugin in
//     .config/opencode/plugins/cartographer-<name>.js (D59, see
//     registerOpenCodePlugin/generateOpenCodePlugin in hooksettings.go).
//   - codex: skill in .codex/skills/<name>/; agent in .codex/agents/<name>.toml
//     (D58 — content translated into Codex's subagent schema, see
//     translateAgentForProvider); hook in .codex/hooks/<name>/ — and registered
//     in .codex/hooks.json (D230, see registerCodexHook in hooksettings.go).
//   - kiro: skill materialized as today; agent/hook not supported (no known
//     destination for this provider) → Unsupported.
//     To extend: add a case in DestDir for the new kind×provider.
//
// Managed-only prune: removes from BaseDir ONLY the paths in opts.Lock.Managed no
// longer in the manifest. Never touches files not managed by Cartographer.
//
// Idempotent: two Apply calls on the same revision = no-op.
// DryRun: computes everything but writes nothing (neither files nor lockfile).
func Apply(m contract.Manifest, opts ApplyOptions) (AppliedResult, error) {
	if err := PreflightStdioMCP(m, opts); err != nil {
		return AppliedResult{}, err
	}
	diff := ComputeDiff(m, opts.Lock)
	if !opts.DryRun {
		// A recorded root whose directory is gone (or was replaced) is the user's now.
		_ = configurator.ReconcileCreatedDirs(opts.BaseDir)
		if opts.Provider == configurator.ProviderClaudeCode {
			if err := adoptCreatedSettings(opts.BaseDir, opts.Lock.Managed); err != nil {
				return AppliedResult{}, err
			}
		}
	}

	var result AppliedResult
	if opts.Provider == configurator.ProviderClaudeCode && opts.Scope == contract.ScopeProject {
		result.HookSettings = opts.HookSettingsRel
	}
	tracker := newExpansionTracker()
	// Every key the bound KBs cite is resolved up front (D262), through one
	// resolver that walks the search roots at most once, so the "Local paths"
	// table covers concept-only keys and artifacts that are not rewritten in
	// this run.
	var sources map[string][]string
	var declaredBy map[string][]string
	if opts.ExpandPlaceholders {
		var conflicts []string
		tracker.decls, declaredBy, conflicts = MergePathRegistries(opts.KBOrder, opts.PathRegistries)
		result.RegistryWarnings = conflicts
		sources = placeholderSources(m, opts)
		ids := make([]string, 0, len(sources))
		for id := range sources {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		tracker.preResolve(ids, opts)
		tracker.resolveDeclared(sources, declaredBy, opts)
		// What an approval bound (binding.go): an artifact whose placeholders now
		// resolve elsewhere is not authorized until it is approved again.
		opts = opts.withBindingChecks(m, tracker)
	}

	// Artifacts to update (add + update).
	toWrite := append(diff.Added, diff.Updated...)
	toWriteKeys := make(map[string]bool, len(toWrite))
	for _, a := range toWrite {
		toWriteKeys[a.Kind+"\x00"+a.Name] = true
	}
	// On-disk verification (D139): the manifest↔lockfile comparison above says
	// nothing about what is actually on disk. An artifact whose files were
	// edited, deleted, or whose managed key/block was removed from a shared
	// file is rewritten from the server's version — the server is the source
	// of truth and sync restores, no merge and no backup copy. This also
	// covers executable-mode drift, which is part of the materialized hash:
	// a chmod alone is a modified artifact.
	// Relocation (D360): an artifact still in the manifest whose recorded files
	// sit outside the provider's current destination (the destination moved in
	// a release) is rewritten at the new one; the old files leave through the
	// orphan path below. Decided before the heal loop so a moved skill is not
	// also reported as "missing" at its new path.
	relocated := make(map[string]bool)
	for _, a := range m.Artifacts {
		key := a.Kind + "\x00" + a.Name
		if !artifactAuthorized(a, opts) {
			continue
		}
		destRel := contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope)
		if len(movedArtifactFiles(opts.Lock.Managed, a, destRel)) == 0 &&
			len(movedOpenCodePlugin(opts.Lock.Managed, a, opts.Provider, opts.Scope)) == 0 {
			continue
		}
		// An artifact already being written is relocated too, or the rows a
		// blocked removal kept would leave the lock with their files on disk.
		if !toWriteKeys[key] {
			toWrite = append(toWrite, a)
			toWriteKeys[key] = true
		}
		relocated[key] = true
	}
	// Resolution drift (#967): placeholders are expanded when an artifact is
	// written, so a changed resolution (clone moved, `paths set`) leaves an
	// artifact whose source did not change with the old expansion on disk. The
	// provider's own lock records what each key resolved to when it last
	// applied, so a cited key that now resolves differently is a rewrite,
	// decided per client like a source change.
	driftedIDs := make(map[string][]string)
	for _, a := range m.Artifacts {
		key := a.Kind + "\x00" + a.Name
		if toWriteKeys[key] || !artifactAuthorized(a, opts) {
			continue
		}
		ids := resolutionDriftIDs(a, opts, tracker)
		if len(ids) == 0 {
			continue
		}
		toWrite = append(toWrite, a)
		toWriteKeys[key] = true
		driftedIDs[key] = ids
	}
	// Registration move (#1198): a derived Claude Code projection registers in
	// settings.local.json, so a hook an earlier version installed and that is
	// not registered there is rewritten, which moves its registration. One still
	// registered in a tracked settings.json stays as it is, for `doctor` to
	// report: registering it again would make it fire twice.
	claudeStrip := claudeHookSettings(opts)
	if claudeStrip != nil {
		for _, a := range m.Artifacts {
			key := a.Kind + "\x00" + a.Name
			if a.Kind != "hook" || toWriteKeys[key] || !artifactAuthorized(a, opts) || !hookInLock(opts.Lock.Managed, a.Name) {
				continue
			}
			if claudeHookToMove(opts.BaseDir, contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope), a.Name, claudeStrip) {
				toWrite = append(toWrite, a)
				toWriteKeys[key] = true
			}
		}
	}
	healed := make(map[string]bool)
	reregistered := make(map[string]bool)
	for _, f := range VerifyManaged(opts.Lock, opts.Provider, opts.BaseDir) {
		if !f.Healable() || relocated[f.Kind+"\x00"+f.Name] {
			continue
		}
		if opts.NoHeal {
			result.Divergent = append(result.Divergent, f)
			continue
		}
		key := f.Kind + "\x00" + f.Name
		if toWriteKeys[key] {
			continue
		}
		// Authorization is unchanged: an unauthorized artifact is never
		// healed, it goes to NeedsApproval exactly as it would otherwise.
		for _, a := range m.Artifacts {
			if a.Kind == f.Kind && a.Name == f.Name && artifactAuthorized(a, opts) {
				toWrite = append(toWrite, a)
				toWriteKeys[key] = true
				healed[key] = true
				reregistered[key] = f.Reason == DriftUnregistered || f.Reason == DriftUnrunnable
				break
			}
		}
	}
	unauthorizedMCPKeys := make(map[string]bool)
	// A revoked MCP approval must be observed even when the manifest hash is
	// unchanged. Add it to the authorization pass so its previously managed
	// provider entry is pruned instead of surviving on stale local state.
	// A descriptor held because its placeholders resolve elsewhere than they did at
	// approval is not revoked: its provider entry stays as installed (heldKeys
	// below) and it is reported as waiting for the new approval.
	mcpHeld := make(map[string]bool)
	for _, a := range m.Artifacts {
		if a.Kind == "mcp" && opts.bindingHeld[heldID(a)] != nil {
			mcpHeld[a.Kind+"\x00"+a.Name] = true
		}
	}
	for _, a := range m.Artifacts {
		key := a.Kind + "\x00" + a.Name
		if a.Kind == "mcp" && !toWriteKeys[key] && !artifactAuthorized(a, opts) {
			toWrite = append(toWrite, a)
			toWriteKeys[key] = true
			if !mcpHeld[key] {
				unauthorizedMCPKeys[key] = true
			}
		}
	}
	for _, a := range toWrite {
		if key := a.Kind + "\x00" + a.Name; a.Kind == "mcp" && !artifactAuthorized(a, opts) && !mcpHeld[key] {
			unauthorizedMCPKeys[key] = true
		}
	}

	// A hook or an executable artifact waiting for approval (D1141) is not
	// written, and what an earlier sync installed stays exactly as it is: its
	// files are not refreshed, not registered anew and not deleted, and its
	// lock entries are kept. It is reported as pending on every run, whether or
	// not its content changed.
	heldKeys := make(map[string]bool)
	for key := range mcpHeld {
		heldKeys[key] = true
	}
	for _, a := range m.Artifacts {
		if a.Kind == "mcp" || a.Kind == "instructions" || contract.IsReservedHook(a.Kind, a.Name) ||
			contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope) == "" || artifactAuthorized(a, opts) {
			continue
		}
		key := a.Kind + "\x00" + a.Name
		heldKeys[key] = true
		if !toWriteKeys[key] {
			result.NeedsApproval = append(result.NeedsApproval, heldArtifact(a))
			if changes := opts.bindingHeld[heldID(a)]; changes != nil {
				result.ResolutionHeld = append(result.ResolutionHeld, ResolutionHold{Artifact: heldArtifact(a), Changes: changes})
			}
		}
	}

	// Build the new managed set, starting from the unchanged ones.
	manifestKeys := make(map[string]bool, len(m.Artifacts))
	for _, a := range m.Artifacts {
		manifestKeys[a.Kind+"\x00"+a.Name] = true
	}
	newManaged := make([]ManagedFile, 0)
	for _, mf := range opts.Lock.Managed {
		// The "instructions" kind (D56) is handled entirely by
		// applyInstructionsGroup below (group, not per-artifact): don't report it
		// here, it would otherwise be duplicated.
		if mf.Kind == "instructions" {
			continue
		}
		// Bootstrap hook (D60): never driven by the server manifest, always
		// preserved through Apply — see EnsureBootstrapHook, which
		// regenerates/registers it separately and expects to find it here again
		// next round (same principle as the twin carry-forward in ComputeDiff).
		if isClientOwned(mf) {
			newManaged = append(newManaged, mf)
			continue
		}
		k := mf.Kind + "\x00" + mf.Name
		// Keep the managed entries that are unchanged and not removed.
		if manifestKeys[k] && (!toWriteKeys[k] || heldKeys[k]) {
			if mf.Kind == "agent" && opts.Provider == configurator.ProviderKiro && mf.UpgradedHash == "" {
				if _, full, ok := managedDest(mf, opts.Provider, opts.BaseDir, opts.Lock.ScopeOf()); ok {
					mf = recordKiroUpgrade(mf, full)
				}
			}
			newManaged = append(newManaged, mf)
		}
	}

	// Files a rewritten artifact no longer declares, collected as the writes
	// happen and pruned through the same path as any other removal (D178).
	var orphaned []ManagedFile
	// Hooks that stay installed while a file of theirs is dropped (D178): the
	// prune below removes that file only and leaves the registration alone.
	keepHooks := make(map[string]bool)

	// refuseArtifact is refuse for a write that Apply skips: besides reporting
	// it, the artifact's previous lock entries are carried forward unchanged. A
	// refused update leaves the previous content on disk, so the lockfile must
	// keep saying we own it; dropping the entries would leave a prune or a
	// disconnect unaware of those files until a retry succeeds.
	carryManaged := func(a contract.Artifact) {
		for _, mf := range opts.Lock.Managed {
			if mf.Kind == a.Kind && mf.Name == a.Name {
				newManaged = append(newManaged, mf)
			}
		}
	}
	refuseArtifact := func(a contract.Artifact, err error) bool {
		if !refuse(&result, a, err) {
			return false
		}
		carryManaged(a)
		return true
	}

	// holdForeign leaves out an artifact whose destination, entry or name is
	// not Cartographer's to write: a warning names it, the lock keeps what it
	// already records, and nothing counts it as a wiring failure.
	holdForeign := func(a contract.Artifact, err error) bool {
		if !errors.Is(err, ErrForeignDestination) {
			return false
		}
		result.Foreign = append(result.Foreign, a)
		result.Warnings = append(result.Warnings, fmt.Sprintf("%s/%s not installed: %v", a.Kind, a.Name, err))
		carryManaged(a)
		return true
	}

	// keepCopy runs right before an artifact's files are rewritten. A relocated
	// one is judged by its new rows alone (a blocked removal keeps the old ones).
	keepCopy := func(a contract.Artifact, incoming []contract.ArtifactFile) error {
		key := a.Kind + "\x00" + a.Name
		at := opts
		if relocated[key] {
			destRel := contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope)
			moved := append(movedArtifactFiles(opts.Lock.Managed, a, destRel),
				movedOpenCodePlugin(opts.Lock.Managed, a, opts.Provider, opts.Scope)...)
			at.Lock.Managed = slices.DeleteFunc(slices.Clone(opts.Lock.Managed), func(mf ManagedFile) bool {
				return slices.ContainsFunc(moved, func(o ManagedFile) bool {
					return o.Kind == mf.Kind && o.Name == mf.Name && o.Path == mf.Path
				})
			})
		}
		reason := "update"
		if healed[key] {
			reason = "heal"
		}
		return keepBeforeRewrite(at, &result, a, reason, incoming)
	}

	// Materialize the authorized artifacts.
	// Dropped files with no complete copy stay, on disk and in the lock.
	heldDropped := map[string]bool{}
hookLoop:
	for _, a := range toWrite {
		if a.Kind == "instructions" {
			// Handled as a group by applyInstructionsGroup below, not here.
			continue
		}
		if contract.IsReservedHook(a.Kind, a.Name) {
			// Name reserved for the client-side bootstrap (D60, EnsureBootstrapHook):
			// a KB defining a hook with this very name would otherwise be
			// written over the files EnsureBootstrapHook manages on its own —
			// ignored with a warning, never materialized.
			result.Warnings = append(result.Warnings, fmt.Sprintf(
				"hook %q: name reserved by Cartographer (client-generated hook), KB artifact ignored", a.Name))
			continue
		}
		// No destination for this provider: no approval unblocks it, so it is
		// Unsupported and never waits for one (D50).
		if contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope) == "" {
			result.Unsupported = append(result.Unsupported, a)
			continue
		}
		if !artifactAuthorized(a, opts) {
			// Not approved: notify, don't write.
			result.NeedsApproval = append(result.NeedsApproval, heldArtifact(a))
			if changes := opts.bindingHeld[heldID(a)]; changes != nil {
				result.ResolutionHeld = append(result.ResolutionHeld, ResolutionHold{Artifact: heldArtifact(a), Changes: changes})
			}
			continue
		}

		// The name determines the destination directory: it must be a single
		// local segment (no separators, "..", absolute paths) — artifacts
		// can arrive from a remote server via sync_pull.
		// A name that cannot be one (an empty agent name, a Windows reserved name
		// on a Windows client, a backslash) costs this artifact only: it is
		// reported and nothing is written, so the artifacts already written in
		// this round keep their lock entries and the following providers run
		// (#1502).
		if !contract.ValidArtifactName(a.Name) {
			result.Refused = append(result.Refused, a)
			result.RefusedInvalid = append(result.RefusedInvalid, a)
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s/%q not installed: not a valid artifact name", a.Kind, a.Name))
			for _, mf := range opts.Lock.Managed {
				if mf.Kind == a.Kind && mf.Name == a.Name {
					newManaged = append(newManaged, mf)
				}
			}
			continue
		}

		// Provider/kind with no known destination (destRel == ""): the provider
		// doesn't support this kind — no approval unblocks it, so it goes to
		// Unsupported (not NeedsApproval). Support is determined by DestDir:
		// add a case there for a new kind×provider.
		destRel := contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope)
		var held []ManagedFile
		removable := func(written []string) []ManagedFile {
			return slices.DeleteFunc(droppedArtifactFiles(opts.Lock.Managed, a, destRel, written), func(mf ManagedFile) bool {
				return slices.ContainsFunc(held, func(h ManagedFile) bool { return h.Path == mf.Path })
			})
		}
		if destRel == "" {
			result.Unsupported = append(result.Unsupported, a)
			continue
		}
		if contract.AgentSkipped(a, opts.Provider) {
			// An agent this client is not for (`clients:`) or that opted out of
			// being widened (D283): not written here, and whatever an earlier sync wrote for it
			// leaves with it.
			result.Unsupported = append(result.Unsupported, a)
			for _, mf := range opts.Lock.Managed {
				if mf.Kind == a.Kind && mf.Name == a.Name {
					orphaned = append(orphaned, mf)
				}
			}
			continue
		}

		// A destination that exists and the lock does not record is the user's:
		// it is neither written over nor, later, pruned (a dry run says the same).
		if err := ownershipHold(a, destRel, opts); err != nil {
			if holdForeign(a, err) {
				continue
			}
		}

		var relPaths []string
		// materializedHash is the hash of the bytes written to disk (D138);
		// a.ContentHash stays the source hash ComputeDiff compares.
		var materializedHash string
		// execPaths is the subset of this artifact's own files written
		// executable, recorded so the hash above stays reproducible where the
		// filesystem cannot report the bit (ManagedFile.ExecutablePaths).
		var execPaths []string
		var target, entry string // ManagedFile.MCPTarget, MCPEntry

		if a.Kind == "mcp" {
			// Third-party MCP server (D69, WP3): no file materialized in its own
			// folder — a direct merge into the provider's native config
			// (registerMCPServer, mcpsettings.go). The source content
			// (mcp/<name>.json) has already been validated in BuildManifest
			// (parseMCPServerSpec); the parse here should never fail, but it
			// remains a defensive fatal error (not a warning) if it does.
			if !opts.DryRun {
				content, contentErr := singleArtifactContent(a, opts)
				if contentErr != nil {
					return AppliedResult{}, fmt.Errorf("provisioning: read mcp %s: %w", a.Name, contentErr)
				}
				kbSpec, specErr := contract.ParseMCPServerSpec(a.Name, content)
				if specErr != nil {
					// The file changed since the manifest was built (or the
					// manifest is another's): this descriptor is refused, the
					// others are still projected.
					if refuseArtifact(a, fmt.Errorf("%w: mcp %s: %v", ErrInvalidArtifactFile, a.Name, specErr)) {
						continue
					}
					return AppliedResult{}, fmt.Errorf("provisioning: mcp %s: %w", a.Name, specErr)
				}
				// Placeholders in command, args and env_literal resolve here, client
				// side, after the parse and on the parsed copy: the approval hash
				// stays on the source bytes and its binding on the resolved values.
				var skip string
				var skipKeys []string
				if kbSpec, skip, skipKeys = expandMCPDescriptor(a, kbSpec, opts, tracker); skip != "" {
					result.noteMCPSkip(a, skip, skipKeys)
					carryManaged(a)
					continue
				}
				// env_literal constants are plain values: they join env (the keys
				// are disjoint, ParseMCPServerSpec enforces it) in a copy, so the
				// parsed descriptor is not aliased.
				env := make(map[string]string, len(kbSpec.Env)+len(kbSpec.EnvLiteral))
				for k, v := range kbSpec.Env {
					env[k] = v
				}
				for k, v := range kbSpec.EnvLiteral {
					env[k] = v
				}
				if len(env) == 0 {
					env = nil
				}
				target = mcpTarget(kbSpec)
				spec := configurator.ServerSpec{Type: kbSpec.Type, URL: kbSpec.URL, Command: kbSpec.Command, Args: kbSpec.Args, Headers: kbSpec.Headers, Env: env}
				if err := checkMCPDescriptorNames(a, kbSpec, opts); err != nil {
					if holdForeign(a, err) {
						continue
					}
				}
				d, known := configurator.Lookup(opts.Provider)
				if needsLauncher(kbSpec, d, known) {
					ls, ok := launcherSpec(a, kbSpec, opts)
					if !ok {
						// No launcher command: the descriptor is never emitted (a
						// secret reference would be written as text, a header lost).
						// An entry an earlier sync wrote stays as it is.
						result.Warnings = append(result.Warnings, fmt.Sprintf(
							"mcp %q: needs `cartographer mcp exec` and no launcher is available (no cartographer command on PATH, or not a KB descriptor), skipped", a.Name))
						result.Unsupported = append(result.Unsupported, a)
						for _, mf := range opts.Lock.Managed {
							if mf.Kind == a.Kind && mf.Name == a.Name {
								newManaged = append(newManaged, mf)
							}
						}
						continue
					}
					spec = ls
					if !kbSpec.NeedsLauncher() {
						result.Warnings = append(result.Warnings, fmt.Sprintf(
							"mcp %q: %s has no headers for MCP servers, served through `cartographer mcp exec` (bridge)", a.Name, d.Provider))
					}
				}
				rp, warnings, regErr := registerMCPServerOwned(opts.BaseDir, a.Name, spec, opts.Provider, opts.Scope, opts.OpenCodeMajor, mcpOwnedInLock(opts.Lock, a.Name), mcpSameTarget(opts.Lock, a, target, needsLauncher(kbSpec, d, known), &entry))
				if regErr != nil {
					if errors.Is(regErr, configurator.ErrMCPNameUnrepresentable) || errors.Is(regErr, configurator.ErrMCPSectionUnusable) {
						// The client cannot carry this name without ambiguity: skip the
						// one artifact with a warning, never fail the whole sync
						// (D69's rule for a part of the spec a provider cannot hold).
						// An entry an earlier run wrote stays as it is, and stays owned,
						// so a prune, a disconnect or a revocation can still reach it
						// (the same rule as the missing-launcher skip above).
						result.Warnings = append(result.Warnings, fmt.Sprintf("%v; skipped here", regErr))
						result.Unsupported = append(result.Unsupported, a)
						carryManaged(a)
						continue
					}
					if holdForeign(a, regErr) {
						continue
					}
					if refuseArtifact(a, regErr) {
						continue
					}
					return AppliedResult{}, fmt.Errorf("provisioning: register mcp %s: %w", a.Name, regErr)
				}
				result.Warnings = append(result.Warnings, warnings...)
				relPaths = []string{rp}
			} else {
				// A dry run reads the descriptor too, to say what a real run would
				// skip and to show the resolved command.
				if content, cerr := singleArtifactContent(a, opts); cerr == nil {
					if ks, perr := contract.ParseMCPServerSpec(a.Name, content); perr == nil {
						cited := len(contract.MCPPlaceholders(ks)) > 0
						var skip string
						var skipKeys []string
						if ks, skip, skipKeys = expandMCPDescriptor(a, ks, opts, tracker); skip != "" {
							result.noteMCPSkip(a, skip, skipKeys)
							carryManaged(a)
							continue
						} else if cited {
							result.Warnings = append(result.Warnings, mcpResolvedPreview(a.Name, ks))
						}
						target = mcpTarget(ks)
					}
				}
				relPaths = []string{destRel}
				// The MCP config file the real run edits (.claude.json, opencode.json…).
				result.Warnings = appendFollowedLinkNotes(result.Warnings, opts.BaseDir, filepath.Join(opts.BaseDir, destRel))
			}
		} else if a.Kind == "agent" {
			// agent: a single file, destRel is the file's full path (not a
			// directory) — e.g. .claude/agents/<name>.md.
			fullDestPath := filepath.Join(opts.BaseDir, destRel)
			if opts.DryRun {
				if perr := predictExpansionRefusal(a, opts); perr != nil && refuseArtifact(a, perr) {
					continue
				}
			}
			if !opts.DryRun {
				if err := mkdirAllNoFollow(opts.BaseDir, filepath.Dir(fullDestPath), 0o755); err != nil {
					if refuseArtifact(a, err) {
						continue
					}
					return AppliedResult{}, fmt.Errorf("provisioning: mkdir %s: %w", filepath.Dir(fullDestPath), err)
				}
				content, err := singleArtifactContent(a, opts)
				if err != nil {
					return AppliedResult{}, fmt.Errorf("provisioning: copy agent %s: %w", a.Name, err)
				}
				// Placeholder expansion (D75 WP3) BEFORE the per-provider
				// translation: the hash stays provider-agnostic, like every other
				// kind (D50) — it only differs based on the
				// KB content and local resolution, never on the destination
				// provider.
				source := content
				content = newArtifactExpander(a, nil, opts, tracker)(content)
				if o, _ := a.Origin(); expansionAddsGateReason(o.Kind, contract.AgentHashPath(a.Name), source, content) {
					if refuseArtifact(a, expansionRefusal(contract.AgentHashPath(a.Name))) {
						continue
					}
					return AppliedResult{}, expansionRefusal(contract.AgentHashPath(a.Name))
				}
				content = stampArtifact(content, a)
				promptRef, _, err := resolvePromptFile(a, opts, content)
				if err != nil {
					if !IsRefusal(err) {
						return AppliedResult{}, fmt.Errorf("provisioning: agent %s: %w", a.Name, err)
					}
					// Held like any refused write: the previous file stays and the
					// lockfile keeps owning it. The text is the one status prints.
					result.Refused = append(result.Refused, a)
					if errors.Is(err, ErrInvalidArtifactFile) {
						result.RefusedInvalid = append(result.RefusedInvalid, a)
					}
					noteRefusalCause(&result, a, err)
					result.Warnings = append(result.Warnings, heldForPromptFile(a, opts, err))
					carryManaged(a)
					continue
				}
				content, err = translateAgentForProvider(opts.Provider, a.Name, content, promptRef)
				if err != nil {
					return AppliedResult{}, fmt.Errorf("provisioning: translate agent %s for %s: %w", a.Name, opts.Provider, err)
				}
				// After the translation: this is the byte sequence on disk.
				materializedHash = contract.HashArtifactFiles([]contract.ArtifactFile{{Path: contract.AgentHashPath(a.Name), Content: content}})
				if err := keepCopy(a, []contract.ArtifactFile{{Content: content}}); err != nil {
					if refuseArtifact(a, err) {
						continue
					}
					return AppliedResult{}, err
				}
				if err := writeFileNoFollow(fullDestPath, content, 0o644); err != nil {
					if refuseArtifact(a, err) {
						continue
					}
					return AppliedResult{}, fmt.Errorf("provisioning: write agent %s: %w", a.Name, err)
				}
			} else {
				_ = keepCopy(a, nil) // never fails on a dry run
			}
			relPaths = []string{destRel}
		} else {
			// skill/hook: destRel is a directory, one or more files inside it.
			fullDestDir := filepath.Join(opts.BaseDir, destRel)
			if opts.DryRun {
				// The real run refuses a refused file path before it writes
				// (copyArtifactFiles): the plan refuses it too, and keeps the
				// lock entries, instead of reporting writes and removals.
				if files, rerr := contract.ReadArtifactFiles(a, opts.BundleFS, opts.KBRoots); rerr == nil {
					if perr := CheckArtifactFilePaths(files); perr != nil && refuseArtifact(a, fmt.Errorf("provisioning: %w in %s", perr, a.Name)) {
						continue
					}
				}
				if perr := predictExpansionRefusal(a, opts); perr != nil && refuseArtifact(a, perr) {
					continue
				}
			}
			if !opts.DryRun {
				// A hook whose registration target is refused is refused before
				// its script is copied: the copy would overwrite the installed
				// script while the registration, and so the lock entry, still
				// describes the previous one.
				if a.Kind == "hook" {
					if err := checkHookRegistrationTarget(opts.BaseDir, opts.Provider, a.Name, destRel, opts.Scope); err != nil {
						if refuseArtifact(a, err) {
							continue
						}
						return AppliedResult{}, err
					}
				}
				if err := mkdirAllNoFollow(opts.BaseDir, fullDestDir, 0o755); err != nil {
					if refuseArtifact(a, err) {
						continue
					}
					return AppliedResult{}, fmt.Errorf("provisioning: mkdir %s: %w", fullDestDir, err)
				}
				var err error
				var stampWarning string
				relPaths, execPaths, materializedHash, stampWarning, err = copyArtifactFiles(a, opts, fullDestDir, tracker,
					func(incoming []contract.ArtifactFile) error { return keepCopy(a, incoming) })
				if stampWarning != "" {
					result.Warnings = append(result.Warnings, stampWarning)
				}
				if err != nil {
					if refuseArtifact(a, err) {
						continue
					}
					return AppliedResult{}, fmt.Errorf("provisioning: copy %s %s: %w", a.Kind, a.Name, err)
				}
				// Copy the dropped files before anything removes them. Nothing written
				// (a refused SOURCE.env): the folder leaves, keepBeforeRemoval copies it.
				if len(relPaths) > 0 {
					held = keepDropped(opts, &result, a, destRel, WithoutCoOwned(droppedArtifactFiles(opts.Lock.Managed, a, destRel, relPaths), opts.CoOwnedPaths))
				}
				if a.Kind == "hook" {
					// Register the hook in the provider's native mechanism
					// (D137's hookMechanisms table: settings.json D57,
					// hooks.json D230, generated plugin D59), starting from
					// the hook.json just materialized. Best-effort on a
					// malformed hook.json (see registerHookSettings/
					// registerCodexHook): doesn't fail materialization.
					if mechanism, ok := mechanismFor(opts.Provider); ok {
						// The files the update dropped are not pruned yet, so a
						// dropped hook.json is removed first, or the registrar would
						// read it again and register the old spec.
						previous := hookInLock(opts.Lock.Managed, a.Name)
						if previous {
							for _, d := range removable(relPaths) {
								if filepath.Base(d.Path) == "hook.json" {
									if err := safewrite.Remove(opts.BaseDir, filepath.Join(opts.BaseDir, d.Path)); err != nil && !errors.Is(err, os.ErrNotExist) {
										if refuseArtifact(a, err) {
											continue hookLoop
										}
										return AppliedResult{}, err
									}
								}
							}
						}
						register := mechanism.register
						if claudeStrip != nil {
							register = claudeMovingRegistrar(claudeStrip)
						}
						// No registrar may read a held hook.json: the previous
						// registration goes, as for any unregistered update.
						if slices.ContainsFunc(held, func(h ManagedFile) bool { return filepath.Clean(h.Path) == filepath.Join(destRel, "hook.json") }) {
							register = func(string, string, string, contract.Scope) (string, string, bool, error) {
								return "", hookSpecWarning(a.Name, opts.Provider, errors.New("hook.json not found")), false, nil
							}
						}
						pluginRel, warning, registered, regErr := register(opts.BaseDir, a.Name, fullDestDir, opts.Scope)
						if regErr != nil {
							// Refused (D148): a new hook is not recorded as installed,
							// an updated one keeps its previous lock entry; the next
							// sync retries.
							if refuseArtifact(a, regErr) {
								continue
							}
							return AppliedResult{}, regErr
						}
						if warning != "" {
							result.Warnings = append(result.Warnings, warning)
						}
						// An update the registrar skipped (no hook.json, an invalid
						// one, an event the client never fires) must not leave the
						// previous registration firing its old entry.
						if !registered && previous {
							stale := ManagedFile{Kind: "hook", Name: a.Name, Path: filepath.Join(destRel, "hook.json")}
							if err := removeHookRegistration(opts.BaseDir, stale, claudeStrip, opts.Lock.Managed, &result.PrunedRoots); err != nil {
								if refuseArtifact(a, err) {
									continue hookLoop
								}
								return AppliedResult{}, err
							}
						}
						if pluginRel != "" {
							relPaths = append(relPaths, pluginRel)
						}
					}
				}
			} else {
				// DryRun: simulate the main file's path without writing.
				_ = keepCopy(a, nil) // never fails on a dry run
				relPaths = []string{filepath.Join(destRel, principalFile(a.Kind))}
				if a.Kind == "hook" {
					for _, full := range hookRegistrationTargets(opts.BaseDir, opts.Provider, a.Name, destRel, opts.Scope) {
						result.Warnings = appendFollowedLinkNotes(result.Warnings, opts.BaseDir, full)
					}
				}
			}
		}

		// A file this artifact used to own and no longer writes must go with
		// it (D178). Without this it stayed on disk AND left the lock — an
		// orphan nothing prunes, nothing reports, and that an agent keeps
		// reading, since it still sits inside a live skill/hook directory.
		// Under DryRun relPaths carries only the simulated principal file, so
		// the comparison uses the artifact's own declared files: a plan must
		// not report every other file of the artifact as removed.
		written := relPaths
		if opts.DryRun {
			written = declaredRelPaths(a, opts, destRel)
			if a.Kind == "skill" || a.Kind == "hook" {
				held = keepDropped(opts, &result, a, destRel, WithoutCoOwned(droppedArtifactFiles(opts.Lock.Managed, a, destRel, written), opts.CoOwnedPaths))
			}
		}
		orphaned = append(orphaned, removable(written)...)
		if a.Kind == "hook" {
			keepHooks[a.Name] = true
		}
		if relocated[a.Kind+"\x00"+a.Name] {
			orphaned = append(orphaned, movedArtifactFiles(opts.Lock.Managed, a, destRel)...)
			orphaned = append(orphaned, movedOpenCodePlugin(opts.Lock.Managed, a, opts.Provider, opts.Scope)...)
		}

		for _, rp := range relPaths {
			mf := ManagedFile{
				Kind:             a.Kind,
				Name:             a.Name,
				Path:             rp,
				ContentHash:      a.ContentHash,
				MaterializedHash: materializedHash,
				Source:           a.Source,
				DerivedFrom:      derivedFromLabel(a),
				ExecutablePaths:  execPaths,
				MCPTarget:        target,
				MCPEntry:         entry,
			}
			newManaged = append(newManaged, mf)
			result.Written = append(result.Written, mf)
			switch key := a.Kind + "\x00" + a.Name; {
			case reregistered[key]:
				result.Reregistered = append(result.Reregistered, mf)
			case healed[key]:
				result.Healed = append(result.Healed, mf)
			}
			if relocated[a.Kind+"\x00"+a.Name] {
				result.Relocated = append(result.Relocated, mf)
			}
		}
		// After the new rows: the artifact's first row carries what was written.
		if len(held) > 0 {
			newManaged = append(newManaged, held...)
			heldDropped[a.Kind+"/"+a.Name] = true
		}
	}

	// Kind "instructions" (D56): handled as a GROUP, not per-artifact. Must be
	// applied before the generic prune below, which must ignore its
	// ManagedFile entries (see the genericRemoved filter) — applyInstructionsGroup
	// already takes care of it internally by rewriting the block wholesale.
	forceInstructions := false
	for key := range healed {
		if strings.HasPrefix(key, "instructions\x00") {
			forceInstructions = true
		}
	}
	var pathsHash string
	if err := applyInstructionsGroup(m, diff, opts, tracker, &result, &newManaged, forceInstructions, &pathsHash); err != nil {
		return AppliedResult{}, err
	}

	result.Unverified = unverifiedCapabilities(m, opts)
	result.Warnings = append(result.Warnings, m.Skipped...)
	result.Warnings = append(result.Warnings, tracker.warnings...)
	result.Warnings = append(result.Warnings, unsupportedKindWarnings(m, opts.Provider)...)
	result.Warnings = append(result.Warnings, degradedWidenedWarnings(m, opts)...)
	result.Warnings = append(result.Warnings, legacySkillWarnings(m)...)
	result.Warnings = append(result.Warnings, widenedAgentWarnings(m, opts)...)
	result.Warnings = append(result.Warnings, kiroToollessAgentWarnings(m, opts)...)
	result.Warnings = append(result.Warnings, promptFileWarnings(m, opts)...)
	result.Warnings = append(result.Warnings, absentMCPServerWarnings(m, opts)...)

	// Prune: remove stale managed entries from BaseDir. The "instructions" kind
	// is excluded: removing it with the generic logic (one file per
	// ManagedFile) would delete the user's entire instructions file instead of
	// just the managed block — applyInstructionsGroup above already handles it.
	var genericRemoved []ManagedFile
	for _, mf := range diff.Removed {
		if mf.Kind != "instructions" {
			genericRemoved = append(genericRemoved, mf)
		}
	}
	for _, mf := range opts.Lock.Managed {
		if mf.Kind == "mcp" && unauthorizedMCPKeys[mf.Kind+"\x00"+mf.Name] {
			genericRemoved = append(genericRemoved, mf)
		}
	}
	genericRemoved = append(genericRemoved, orphaned...)
	genericRemoved = WithoutCoOwned(genericRemoved, opts.CoOwnedPaths)
	genericRemoved, removalCopies, unfinished := keepBeforeRemoval(opts, genericRemoved, &newManaged, &result)
	// Their copy stays pending, so the retry does not replace it.
	maps.Copy(unfinished, heldDropped)
	pruned, err := pruneManaged(genericRemoved, opts.BaseDir, opts.DryRun, keepHooks, claudeStrip, &result.PrunedRoots)
	var pruneRefused *PruneRefusedError
	if errors.As(err, &pruneRefused) {
		// A refused removal is per artifact, like a refused write: it is
		// reported, the rest of the pass proceeds, and the file stays in the
		// lockfile so the next sync retries.
		rehashRefused(opts, pruneRefused.Refusals, newManaged, removalCopies)
		for _, r := range pruneRefused.Refusals {
			refusePrune(&result, r.File, r.Err)
			newManaged = append(newManaged, r.File)
			key := r.File.Kind + "/" + r.File.Name
			unfinished[key] = true
			delete(removalCopies, key)
		}
		err = nil
	}
	if err != nil {
		return AppliedResult{}, err
	}
	result.Pruned = append(result.Pruned, pruned...)
	repairHookRegistrations(m, opts, newManaged, claudeStrip, &result)

	// Build the new Lock.
	result.NewLock = Lock{
		AppliedRevision:  m.Revision,
		Provider:         string(opts.Provider),
		Managed:          newManaged,
		PathsSectionHash: pathsHash,
		InstructionsMode: result.blockMode,
	}
	if pathsHash != "" && !slices.ContainsFunc(newManaged, func(mf ManagedFile) bool { return mf.Kind == "instructions" }) {
		result.NewLock.InstructionsPath = result.blockPath
	}
	for id := range opts.Lock.UnresolvedPlaceholders {
		result.PriorUnresolved = append(result.PriorUnresolved, id)
	}
	if opts.ExpandPlaceholders {
		written := make(map[string]bool, len(result.Written))
		for _, w := range result.Written {
			written[w.Kind+"\x00"+w.Name] = true
		}
		for _, a := range m.Artifacts {
			_, scope, files, gated := approvalBindingScope(a, opts)
			if !gated {
				continue
			}
			id := heldID(a)
			b, had := opts.Lock.InstalledBindings[id]
			if written[a.Kind+"\x00"+a.Name] && artifactAuthorized(a, opts) {
				b, had = contract.PlaceholderBinding(bindingEntries(scope, files, opts, tracker)), true
			}
			if had && b != "" {
				if result.NewLock.InstalledBindings == nil {
					result.NewLock.InstalledBindings = map[string]string{}
				}
				result.NewLock.InstalledBindings[id] = b
			}
		}
		// placeholderSources already lists every key an authorized artifact
		// cites; this only guarantees the invariant `paths list` relies on —
		// every key in the two maps has a sources entry.
		for id := range tracker.resolved {
			if _, ok := sources[id]; !ok {
				sources[id] = nil
			}
		}
		for id := range tracker.unresolved {
			if _, ok := sources[id]; !ok {
				sources[id] = nil
			}
		}
		recResolved, recUnresolved := tracker.resolved, tracker.unresolved
		// An artifact that drifted but was not written (refused, unauthorized
		// or unsupported here) still shows the old expansion: its keys keep
		// the previous record, so the drift is reported again next time.
		if len(driftedIDs) > 0 {
			written := make(map[string]bool, len(result.Written))
			for _, w := range result.Written {
				written[w.Kind+"\x00"+w.Name] = true
			}
			recResolved, recUnresolved = maps.Clone(recResolved), maps.Clone(recUnresolved)
			for key, ids := range driftedIDs {
				if written[key] {
					continue
				}
				for _, id := range ids {
					delete(recResolved, id)
					delete(recUnresolved, id)
					if v, ok := opts.Lock.ResolvedPlaceholders[id]; ok {
						recResolved[id] = v
					}
					if v, ok := opts.Lock.UnresolvedPlaceholders[id]; ok {
						recUnresolved[id] = v
					}
				}
			}
		}
		if len(recResolved) > 0 {
			result.NewLock.ResolvedPlaceholders = recResolved
		}
		if len(recUnresolved) > 0 {
			result.NewLock.UnresolvedPlaceholders = recUnresolved
			result.MCPOnlyUnresolved = mcpOnlyUnresolved(m, opts, result.MCPSkipped, recUnresolved)
		}
		if len(sources) > 0 {
			result.NewLock.PlaceholderSources = sources
		}
		// The declaration of every recorded key, for `paths list` and the
		// connect step (D263); a key no KB declares has none.
		for id := range sources {
			if d, ok := tracker.decls[id]; ok {
				if result.NewLock.PlaceholderDecls == nil {
					result.NewLock.PlaceholderDecls = map[string]contract.PathDecl{}
				}
				result.NewLock.PlaceholderDecls[id] = d
				if kbs := declaredBy[id]; len(kbs) > 0 {
					if result.NewLock.PlaceholderDeclaredBy == nil {
						result.NewLock.PlaceholderDeclaredBy = map[string][]string{}
					}
					result.NewLock.PlaceholderDeclaredBy[id] = slices.Clone(kbs)
				}
			}
		}
	}

	// The copies of the artifacts that left the lock go with them, and those of
	// the artifacts written are settled. Only here: a fatal error above loses
	// the new lock. One refused or held (approval) keeps its old entry, so its
	// copy stays pending; so does one written whose old files did not all go.
	if !opts.DryRun && opts.BackupDir != "" {
		for _, mf := range result.Written {
			if unfinished[mf.Kind+"/"+mf.Name] {
				continue
			}
			dir := backupDirFor(opts.BackupDir, opts.Provider, opts.BackupScope, mf.Kind, mf.Name)
			if err := settleBackup(opts.BackupDir, dir); err != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("copy not settled in %s: %v", dir, err))
			}
		}
		for _, key := range slices.Sorted(maps.Keys(removalCopies)) {
			if err := settleBackup(opts.BackupDir, removalCopies[key]); err != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("copy not settled in %s: %v", removalCopies[key], err))
			}
		}
		if err := SweepLeftBackups(opts.BackupDir, string(opts.Provider), opts.BackupScope, opts.Lock.Managed, newManaged); err != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("stale copies not removed from %s: %v", opts.BackupDir, err))
		}
	}

	if opts.DryRun {
		result.PrunedRoots, result.UnknownRoots = wouldPruneRoots(opts.BaseDir, result.Pruned)
		for _, mf := range append(slices.Clone(result.Written), result.Pruned...) {
			result.Warnings = appendFollowedLinkNotes(result.Warnings, opts.BaseDir, filepath.Join(opts.BaseDir, mf.Path))
		}
	}

	// Write the v1 lockfile (only if not DryRun and not SkipLockWrite — the
	// multi-provider clients handle their own persistence to the v2 LockFile, see
	// ApplyOptions.SkipLockWrite).
	if !opts.DryRun && !opts.SkipLockWrite {
		lockPath := filepath.Join(opts.BaseDir, LockFileName)
		if err := WriteLock(lockPath, result.NewLock); err != nil {
			return AppliedResult{}, err
		}
	}

	return result, nil
}

// appendFollowedLinkNotes adds "would write through symlink X -> Y" for each
// listed link on path (providers.<provider>.allow_symlinks), once per link.
func appendFollowedLinkNotes(warnings []string, baseDir, path string) []string {
	for _, l := range safewrite.FollowedLinks(baseDir, path) {
		note := fmt.Sprintf("would write through symlink %q -> %q", l.Path, l.Target)
		if !slices.Contains(warnings, note) {
			warnings = append(warnings, note)
		}
	}
	return warnings
}

// declaredRelPaths is where the artifact's files would land under destDirRel,
// used to compute a dry run's removals without writing anything. It lists what
// copyArtifactFiles writes: the files of a local KB, read as the real run
// reads them, and the generated ones (SOURCE.env).
//
// Two outcomes mirror the real run: a collision with a generated file delivers
// nothing, so every file the lock owns is dropped; an unreadable artifact fails
// or is refused before anything is pruned, so the plan keeps every file the
// lock owns.
func declaredRelPaths(a contract.Artifact, opts ApplyOptions, destDirRel string) []string {
	files, err := contract.ReadArtifactFiles(a, opts.BundleFS, opts.KBRoots)
	if err != nil {
		var kept []string
		for _, mf := range opts.Lock.Managed {
			if mf.Kind == a.Kind && mf.Name == a.Name {
				kept = append(kept, mf.Path)
			}
		}
		return kept
	}
	generated, _, ok := generatedArtifactFiles(a, opts, files)
	if !ok {
		return nil
	}
	files = append(append([]contract.ArtifactFile{}, files...), generated...)
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, filepath.Join(destDirRel, f.Path))
	}
	return out
}

// droppedArtifactFiles returns the entries a's previous lock owned inside its
// own destination directory that the write just performed no longer produces.
//
// The removal set comes from the PREVIOUS LOCK, never from a directory
// listing: a user may legitimately have put a file inside a managed directory,
// and deleting by listing would take it — the same guarantee the instructions
// prune is careful to keep. Only paths under destDirRel are considered, so a
// registration written elsewhere (a hook's generated plugin file) is never
// mistaken for a dropped file.
//
// destDirRel must be the artifact's destination DIRECTORY; a kind whose
// destination is a single file (agent, mcp) has no per-file ownership to lose
// and is skipped by the caller passing its file path, which is then always in
// `written`.
func droppedArtifactFiles(previous []ManagedFile, a contract.Artifact, destDirRel string, written []string) []ManagedFile {
	if destDirRel == "" {
		return nil
	}
	keep := make(map[string]bool, len(written))
	for _, rp := range written {
		keep[filepath.Clean(rp)] = true
	}
	prefix := filepath.Clean(destDirRel) + string(filepath.Separator)
	var out []ManagedFile
	for _, mf := range previous {
		if mf.Kind != a.Kind || mf.Name != a.Name {
			continue
		}
		clean := filepath.Clean(mf.Path)
		if keep[clean] || !strings.HasPrefix(clean, prefix) {
			continue
		}
		out = append(out, mf)
	}
	return out
}

// movedArtifactFiles returns the lockfile entries of artifact a that sit
// outside destDirRel, the destination the provider declares today (D360).
// Non-empty means the destination moved since the artifact was written. For
// an mcp server destDirRel is the config file itself, so an entry recorded in
// another file (a workspace Claude entry written to .claude.json before D363,
// #654) is moved: registered in the current file, removed from the old one by
// the mcp prune, which addresses the recorded path. The emitter's file equals
// the mcp cell for every provider, so a global entry never reads as moved.
// Never applies to instructions (a group block, no per-artifact path), to the
// reserved client-generated hooks, nor to hooks at all: a hook's entries
// include generated companions (a Copilot hook file, a Pi extension) that live
// outside its directory by design. The one exception is an OpenCode hook's
// generated plugin, whose path depends on the scope (movedOpenCodePlugin, #1827).
func movedArtifactFiles(previous []ManagedFile, a contract.Artifact, destDirRel string) []ManagedFile {
	if destDirRel == "" || a.Kind == "instructions" || a.Kind == "hook" || contract.IsReservedHook(a.Kind, a.Name) {
		return nil
	}
	dest := filepath.Clean(destDirRel)
	var out []ManagedFile
	for _, mf := range previous {
		if mf.Kind != a.Kind || mf.Name != a.Name {
			continue
		}
		clean := filepath.Clean(mf.Path)
		if clean == dest || strings.HasPrefix(clean, dest+string(filepath.Separator)) {
			continue
		}
		out = append(out, mf)
	}
	return out
}

// --- Instructions: managed block (D56) ---

// instructionsBlockBegin/instructionsBlockEnd delimit the block Cartographer
// manages inside the user's global instructions files (§applyInstructionsGroup).
// Anything outside these markers, in the file, is never touched.
// instructionsBlockBeginPrefix is what RECOGNIZES an existing begin marker:
// the tail after the em dash is display text, not marker identity — older
// versions wrote it in Italian, and matching the full current constant would
// miss their blocks and duplicate the block on the next sync.
const (
	instructionsBlockBeginPrefix = "<!-- cartographer:instructions:begin"
	instructionsBlockBegin       = instructionsBlockBeginPrefix + " — block managed by Cartographer, do not edit by hand -->"
	instructionsBlockEnd         = "<!-- cartographer:instructions:end -->"
)

// kbSectionBegin/kbSectionEnd delimit ONE KB's snippet inside the
// instructions block (D182 WP1): the agent can tell which KB a directive
// comes from, and that it is that KB's perimeter rather than a session-wide
// law. Deliberately a different marker family from
// instructionsBlockBeginPrefix/instructionsBlockEnd — "cartographer:kb:"
// rather than "cartographer:instructions:" — so diagnose.go's malformed-block
// detection, which counts occurrences of THOSE two markers, keeps counting
// exactly one of each no matter how many KBs contribute sections.
//
// name is the KB name, already sanitised by config before it ever reaches
// BuildManifest, and each marker occupies one full line by construction —
// the same class of trap as D162's metasyntax: a curated instructions.md line
// that merely LOOKS like "cartographer:kb:<name>:begin" text embedded
// mid-paragraph is not, itself, a marker line, and nothing in this package
// re-parses the body to look for one, so it can never forge a section
// boundary.
func kbSectionBegin(name string) string {
	return fmt.Sprintf("<!-- cartographer:kb:%s:begin -->", name)
}
func kbSectionEnd(name string) string { return fmt.Sprintf("<!-- cartographer:kb:%s:end -->", name) }

// wrapKBSection wraps content — one KB's fully rendered instructions
// snippet — in its named begin/end markers. Wrapping only: the KB's markdown
// inside is never rewritten, reflowed or re-levelled (D154's principle,
// restated by D182 for the multi-KB case) — Cartographer owns the envelope,
// the KB owns the prose. No markdown heading is introduced either: a curated
// instructions.md may open with its own "#" heading, and nesting it under a
// generated "##" would force Cartographer to demote it.
func wrapKBSection(name, content string) string {
	return kbSectionBegin(name) + "\n" + neutralizeBlockMarkers(content) + "\n" + kbSectionEnd(name)
}

// neutralizeBlockMarkers rewrites every occurrence of a marker opener of the
// instructions block (`<!-- cartographer:instructions:`) or of a KB section
// (`<!-- cartographer:kb:`) in a KB's own text, so a KB that documents
// Cartographer and quotes a marker line cannot forge a boundary: the block is
// located by whole marker lines, and a quoted end would otherwise leave the old
// tail outside the block on the next rewrite (#1502). Deterministic and
// idempotent (the replacement matches neither opener), so the rewrite converges.
func neutralizeBlockMarkers(content string) string {
	return blockMarkerQuote.Replace(content)
}

var blockMarkerQuote = strings.NewReplacer(
	"<!-- cartographer:instructions:", "<!-- cartographer-quoted:instructions:",
	"<!-- cartographer:kb:", "<!-- cartographer-quoted:kb:",
)

// applyInstructionsGroup materializes the "instructions" kind (D56) as a
// GROUP — unlike every other kind, which is materialized per-artifact.
// Each provider has a single shared file (DestDir("instructions", _, provider));
// the block delimited by the instructionsBlockBegin/End markers in that file
// contains the concatenation, sorted by Name, of the snippets of ALL *signed*
// instructions currently in the manifest m — not just those added/updated in this
// call. That's why the rewrite trigger isn't "this specific artifact
// changed" but "something in the instructions kind changed" (an Added/Updated in
// diff, or an instructions ManagedFile in diff.Removed): when it fires, the block
// is rebuilt from scratch from the current set, so a removed KB disappears from
// its section without leaving residue.
//
// Unsigned artifacts still follow the existing gate (NeedsApproval),
// like every other kind. A ManagedFile is still registered in *newManaged for
// every signed instructions artifact — even when the trigger doesn't fire, to
// keep newManaged consistent with the unchanged state — with Path equal to the
// provider's shared file, so KindCounts reports "instructions n/n" instead of
// counting a single physical file.
//
// pathsHash receives the hash of the placeholder section the block carries
// after this call (D262), for the new Lock; "" when there is no block or no
// client-side expansion.
func applyInstructionsGroup(m contract.Manifest, diff Diff, opts ApplyOptions, tracker *expansionTracker, result *AppliedResult, newManaged *[]ManagedFile, force bool, pathsHash *string) error {
	destRel := instructionsDest(opts)
	if destRel == "" {
		// Provider with no known destination for instructions: keep this handled
		// consistently with the other kinds' unsupported/needs_approval schema,
		// in case a future provider didn't implement it).
		for _, a := range m.Artifacts {
			if a.Kind == "instructions" {
				result.Unsupported = append(result.Unsupported, a)
			}
		}
		return nil
	}

	heldSecs, heldMissing := heldInstructions(opts, destRel)
	result.HeldKBsWithoutSection = heldMissing

	result.blockPath = destRel
	// The mode the block was written under: unchanged when nothing is written,
	// or a block a held KB keeps would later pass for a `local` one.
	switch {
	case opts.NoInstructionsBlock:
		result.blockMode = opts.Lock.InstructionsMode
	case opts.LocalMode:
		result.blockMode = lockModeLocal
	}
	if opts.DropLocalBlock && opts.Scope == contract.ScopeProject && !opts.DryRun {
		roots, rel, err := DropLocalBlock(opts.BaseDir, opts.Provider, opts.CoOwnedPaths)
		if err != nil {
			if !IsRefusal(err) {
				return fmt.Errorf("provisioning: remove local instructions block %s: %w", rel, err)
			}
			refusePrune(result, ManagedFile{Kind: "instructions", Path: rel}, err)
		}
		result.PrunedRoots = append(result.PrunedRoots, roots...)
	}
	// A refusal keeps the old entries and writes nothing: the next sync retries.
	elsewhere, err := removeMovedBlocks(destRel, opts, result)
	if err != nil {
		if !IsRefusal(err) {
			return fmt.Errorf("provisioning: remove moved instructions block: %w", err)
		}
		for _, mf := range opts.Lock.Managed {
			if mf.Kind == "instructions" {
				refusePrune(result, mf, err)
				*newManaged = append(*newManaged, mf)
			}
		}
		*pathsHash, result.blockPath, result.blockMode = opts.Lock.PathsSectionHash, opts.Lock.InstructionsPath, opts.Lock.InstructionsMode
		return nil
	}

	// Trigger: did something in the instructions kind change in this Apply —
	// or did the managed block disappear from the provider's file (D139)?
	// The block is rewritten when the instructions artifact itself changed, and
	// also when the KB's agent set changed: since D154 the block's rendered
	// content includes a per-provider sentence naming the subagents THIS client
	// can install, so it depends on the agent artifacts even though their content
	// is not part of the instructions artifact's hash. Without this the sentence
	// would go stale the moment an agent was added or removed.
	triggersRewrite := func(kind string) bool { return kind == "instructions" || kind == "agent" }

	triggered := force
	for _, a := range diff.Added {
		if triggersRewrite(a.Kind) {
			triggered = true
			break
		}
	}
	if !triggered {
		for _, a := range diff.Updated {
			if triggersRewrite(a.Kind) {
				triggered = true
				break
			}
		}
	}
	if !triggered {
		for _, mf := range diff.Removed {
			if triggersRewrite(mf.Kind) {
				triggered = true
				break
			}
		}
	}
	// Removals are still reported as "prune" (conceptual: the section
	// disappears from the rebuilt block), regardless of the shared physical path.
	for _, mf := range diff.Removed {
		if mf.Kind == "instructions" && !keptTracked(opts, mf.Path) {
			result.Pruned = append(result.Pruned, mf)
		}
	}

	// Full current set (not just toWrite): the block is always rebuilt
	// from the whole manifest. Ordered by opts.KBOrder when the provider has
	// an explicit binding (D182 WP2) — Name is the KB name for this kind
	// (:577) — falling back to alphabetical, the deterministic default for a
	// provider bound to every known KB.
	var current []contract.Artifact
	for _, a := range m.Artifacts {
		if a.Kind == "instructions" {
			current = append(current, a)
		}
	}
	rank := make(map[string]int, len(opts.KBOrder))
	for i, name := range opts.KBOrder {
		rank[name] = i
	}
	sort.Slice(current, func(i, j int) bool { return kbBefore(rank, current[i].Name, current[j].Name) })
	current = orderArtifacts(current, opts.Ancestors)

	// Expanded content and hash computed here, once per authorized artifact,
	// regardless of triggered: newManaged (below) must stay consistent with the
	// expanded content even in rounds where the block isn't rewritten
	// (D75 WP3 — the instructions content already lives in memory via a.Files,
	// BuildManifest, so the cost is zero even when nothing else needs it).
	var signed []contract.Artifact
	expandedContent := make(map[string][]byte, len(current))
	contentHashes := make(map[string]string, len(current))
	for _, a := range current {
		if !artifactAuthorized(a, opts) {
			result.NeedsApproval = append(result.NeedsApproval, heldArtifact(a))
			continue
		}
		signed = append(signed, a)

		content, err := singleArtifactContent(a, opts)
		if err != nil {
			return fmt.Errorf("provisioning: instructions content %s: %w", a.Name, err)
		}
		content = expandInstructionsText(content, opts, tracker)
		expandedContent[a.Name] = content

		// The lock records the manifest's hash, the one ComputeDiff compares on
		// the next run. Hashing the expanded text here made every block with a
		// placeholder look "updated" forever: a change in what a placeholder
		// resolves to is caught by the paths-section hash below instead.
		contentHash := a.ContentHash
		contentHashes[a.Name] = contentHash
		*newManaged = append(*newManaged, ManagedFile{
			Kind: a.Kind, Name: a.Name, Path: destRel, ContentHash: contentHash, Source: a.Source,
		})
	}

	// A pure reorder — same KB set, different sequence (D182 WP2) — changes
	// no ContentHash and enters neither Added, Updated nor Removed, so the
	// checks above never see it; without this it would never rewrite the file.
	if !triggered {
		triggered = instructionsOrderChanged(opts.Lock.Managed, signed)
	}

	// The placeholder section (D262): the fixed paragraph, always, plus the
	// "Local paths" table — every repo:/path: placeholder resolved during
	// THIS Apply, pre-resolved from the whole KB's key list (not just the
	// instructions content) — so the agent learns the mechanism exists even
	// when nothing resolved, and doesn't have to re-run `cartographer
	// resolve` for the keys already known. Client-side only
	// (opts.ExpandPlaceholders): the server never expands anything, so it has
	// nothing to explain or tabulate. The table depends on concepts and on the
	// local `paths:` map, neither of which enters the diff above, so a change
	// in its rendering is a trigger of its own, recorded in the lock the same
	// way a reorder is detected.
	//
	// The shared operational section (D1182) is client-owned text of the same
	// kind: a release that edits it changes no artifact ContentHash, so no
	// Added/Updated fires. It is folded into the hash recorded here, which
	// rewrites the block once after such a release and converges.
	// The cli sentence (D1695) is client-owned text of the same kind: it enters
	// the recorded hash only when present, so a provider without one keeps the
	// hash it had, while a mode flip or a text edit rewrites the block.
	cliSentence := cliSentenceFor(opts.Provider)
	cliHashPart := cliHashPartOf(cliSentence)
	// The client environment section (D1697) is client-owned text too, and it
	// moves with things no artifact hash records (a skill skipped or unskipped, a
	// capability probed). It cannot join the paths-section hash: `status` judges
	// that hash without the approvals and notes a sync holds, so the two would
	// disagree for good. Its trigger is blockBodyIs below, with the @AGENTS.md import.
	envSection := environmentSection(m, opts)
	// A held KB's region counts as a section: without any, the block goes,
	// unless the folder's override line is still wanted: then it is the block.
	haveKB := len(signed) > 0 || len(heldSecs) > 0
	have := haveKB || opts.FolderOverride != ""
	// The reach line (D2779) is client-owned text of the same kind
	// as the cli sentence, folded in the same way; it needs a KB region to hang on.
	reach := reachKBsOf(opts)
	if !haveKB {
		reach = nil
	}
	overridePart := reachHashPartOf(reach) + overrideHashPart(opts.FolderOverride)
	var pathsSection, sharedSection string
	if haveKB {
		sections := make([]string, 0, len(signed)+len(heldSecs))
		for _, a := range signed {
			sections = append(sections, string(expandedContent[a.Name]))
		}
		for _, name := range sortedHeldNames(heldSecs) {
			sections = append(sections, heldSectionBody(heldSecs[name]))
		}
		if sharedSectionWanted(sections) {
			sharedSection = SharedOperationalSection(opts.FeedbackMode) + inheritedRegionBullet(opts.Ancestors, signed, heldSecs)
		}
	}
	if opts.ExpandPlaceholders && haveKB {
		pathsSection = buildPathsSection(pathsTableRows(opts, tracker))
		*pathsHash = pathsSectionHash(sharedSection + "\x00" + pathsSection + cliHashPart + overridePart)
		if !triggered && *pathsHash != opts.Lock.PathsSectionHash {
			triggered = true
		}
	} else if have {
		// A server-built manifest expands nothing and has no paths section,
		// but the shared operational section is still client-owned text of the
		// block: without its hash a release that edits it left the block old
		// until an instructions or agent artifact changed (#1502).
		*pathsHash = pathsSectionHash(sharedSection + "\x00" + cliHashPart + overridePart)
		if !triggered && *pathsHash != opts.Lock.PathsSectionHash {
			triggered = true
		}
	}

	// D293: does the AGENTS.md import state need to change? A project-scope
	// Claude CLAUDE.md must import @AGENTS.md when the project root has one,
	// and drop the import when it doesn't. An appearing/disappearing
	// AGENTS.md changes the rendered body, so it is a trigger of its own.
	wantImport := needsAgentsMDImport(opts)
	// The body this block should hold, built before the trigger so the
	// import and the environment section are compared as the whole text: a
	// KB's instructions can end with any line, so the section is never found by
	// what it starts with.
	var body string
	var parts *InstructionsParts
	if have {
		// Each KB's snippet is individually attributed (D182 WP1): current is
		// already in the order applyInstructionsGroup will render (WP2's
		// opts.KBOrder-aware sort above), so signed — a filtered copy of current —
		// carries that same order through to the wrap. A held KB's region is
		// spliced in at the place the same order gives it, byte for byte.
		secs := make([]InstructionsSection, 0, len(signed)+len(heldSecs))
		for _, a := range signed {
			content := strings.TrimRight(string(expandedContent[a.Name]), "\n")
			secs = append(secs, InstructionsSection{Name: a.Name, Text: wrapKBSection(a.Name, content)})
		}
		for _, name := range sortedHeldNames(heldSecs) {
			secs = append(secs, InstructionsSection{Name: name, Text: heldSecs[name], Held: true})
		}
		sort.SliceStable(secs, func(i, j int) bool { return kbBefore(rank, secs[i].Name, secs[j].Name) })
		parts = &InstructionsParts{Provider: opts.Provider, Sections: OrderSections(secs, opts.Ancestors), Ancestors: opts.Ancestors, Import: wantImport, Paths: pathsSection, Env: envSection, CLI: cliSentence,
			Override: opts.FolderOverride, WithheldKBs: opts.WithholdKBs, Restricted: opts.WithholdLocalPaths || len(opts.WithholdKBs) > 0, Reach: reach}
		if sharedSection != "" {
			parts.Shared = strings.TrimRight(sharedSection, "\n")
		}
		if !haveKB {
			// The line alone: no client text about KBs the block does not hold.
			parts.Env, parts.CLI = "", ""
		}
		result.InstructionsParts = parts
		if opts.InstructionsMerged != nil {
			parts = opts.InstructionsMerged
		}
		body = parts.Render()
	}
	fullPath := filepath.Join(opts.BaseDir, destRel)
	header := instructionsFileHeader(opts.Provider, destRel)

	// An override-only block has no managed entry: when the line goes, the lock's
	// hash is the only record that the block is ours to remove.
	if !triggered && !have && opts.Lock.PathsSectionHash != "" {
		triggered = true
	}

	if !triggered && have {
		if !blockBodyMatchesHeader(fullPath, body, header) {
			triggered = true
		}
	}

	if len(heldSecs) > 0 {
		result.HeldSectionsPath = destRel
	}
	if !triggered {
		return nil
	}

	if !have {
		// A block another projection of this workspace still renders into the
		// same file stays (D364): Codex, OpenCode and Antigravity share AGENTS.md.
		// elsewhere: one in destRel is not ours.
		if !elsewhere && (!opts.NoInstructionsBlock || !slices.Contains(opts.HeldBlockPaths, filepath.ToSlash(destRel)) && slices.Contains(recordedBlockPaths(opts), filepath.ToSlash(destRel))) && !keptTracked(opts, destRel) && !opts.DryRun && !opts.CoOwnedPaths[filepath.ToSlash(destRel)] && opts.InstructionsMerged == nil {
			if err := removeInstructionsBlock(opts.BaseDir, fullPath); err != nil {
				if !IsRefusal(err) {
					return fmt.Errorf("provisioning: remove instructions block %s: %w", destRel, err)
				}
				// Refused (D148): the sections stay in the lockfile and are
				// reported, the next sync retries. The block is still on disk,
				// so the paths-section hash stays as it was.
				*pathsHash, result.blockPath, result.blockMode = opts.Lock.PathsSectionHash, opts.Lock.InstructionsPath, opts.Lock.InstructionsMode
				kept := result.Pruned[:0]
				for _, mf := range result.Pruned {
					if mf.Kind == "instructions" {
						refusePrune(result, mf, err)
						*newManaged = append(*newManaged, mf)
						continue
					}
					kept = append(kept, mf)
				}
				result.Pruned = kept
				return nil
			}
			result.PrunedRoots = append(result.PrunedRoots, pruneEmptyDirs(opts.BaseDir, destRel)...)
		}
		return nil
	}

	unchanged := false
	if !opts.DryRun {
		changed, err := writeInstructionsBlockWithHeaderChanged(opts.BaseDir, fullPath, body, header)
		unchanged = err == nil && !changed
		if err != nil {
			if !IsRefusal(err) {
				return fmt.Errorf("provisioning: write instructions block %s: %w", destRel, err)
			}
			// Refused (D148): per artifact, like a skill. None of the sections is
			// recorded as written. The old block is still on disk, so the
			// previous instructions entries and the paths-section hash are
			// carried forward unchanged and the next sync retries.
			for _, a := range signed {
				refuse(result, a, err)
			}
			kept := (*newManaged)[:0]
			for _, mf := range *newManaged {
				if mf.Kind != "instructions" {
					kept = append(kept, mf)
				}
			}
			for _, mf := range opts.Lock.Managed {
				if mf.Kind == "instructions" {
					kept = append(kept, mf)
				}
			}
			*newManaged = kept
			*pathsHash, result.blockPath, result.blockMode = opts.Lock.PathsSectionHash, opts.Lock.InstructionsPath, opts.Lock.InstructionsMode
			result.HeldSectionsPath = ""
			return nil
		}
	}

	if unchanged {
		return nil
	}
	for _, a := range signed {
		result.Written = append(result.Written, ManagedFile{
			Kind: a.Kind, Name: a.Name, Path: destRel, ContentHash: contentHashes[a.Name], Source: a.Source,
		})
	}
	return nil
}

// kbBefore orders two KB names for the block: the binding's declared order first,
// then alphabetical, so an ordering change can never drop a section.
func kbBefore(rank map[string]int, a, b string) bool {
	ra, oka := rank[a]
	rb, okb := rank[b]
	if oka && okb {
		return ra < rb
	}
	if oka != okb {
		return oka
	}
	return a < b
}

// sortedHeldNames lists the names of a held-section map, sorted.
func sortedHeldNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// instructionsOrderChanged reports whether newOrder (this run's authorized
// "instructions" artifacts, already sorted for rendering) names the same KBs
// as previous's "instructions" entries but in a different sequence (D182
// WP2). previous is opts.Lock.Managed: each prior applyInstructionsGroup run
// appended its ManagedFile entries in the order it rendered them, so a JSON
// round-trip through the lockfile preserves that order as a record of "what
// was rendered last time" with no new field.
//
// A changed SET (a KB added or removed) is already caught by
// diff.Added/diff.Removed, so this only needs to fire on the one case those
// miss: same names, different positions. A length mismatch is therefore
// always a set change and is left to that existing path.
func instructionsOrderChanged(previous []ManagedFile, newOrder []contract.Artifact) bool {
	var prevNames []string
	for _, mf := range previous {
		if mf.Kind == "instructions" {
			prevNames = append(prevNames, mf.Name)
		}
	}
	if len(prevNames) != len(newOrder) {
		return false
	}
	for i, a := range newOrder {
		if prevNames[i] != a.Name {
			return true
		}
	}
	return false
}

// needsAgentsMDImport reports whether the instructions block should start with
// an @AGENTS.md import line (D293). The import is needed when all three hold:
//   - the provider is Claude Code (the only one whose CLAUDE.md hides AGENTS.md);
//   - the scope is project (user-scope ~/.claude/CLAUDE.md is irrelevant);
//   - the project root contains an AGENTS.md file.
//
// When the file at fullPath already contains @AGENTS.md OUTSIDE the managed
// block, the import is NOT added inside (a repo following the D213 convention
// already has one — duplicating it would break the file).
func needsAgentsMDImport(opts ApplyOptions) bool {
	if opts.Provider != configurator.ProviderClaudeCode || opts.Scope != contract.ScopeProject {
		return false
	}
	if opts.InstructionsRel != "" {
		// A block beside a CLAUDE.md hides nothing: that file is read as it
		// is. With none, Claude Code stops reading AGENTS.md on its own once a
		// CLAUDE.local.md is on the path, so the import stays.
		if _, err := os.Lstat(filepath.Join(opts.BaseDir, "CLAUDE.md")); err == nil {
			return false
		}
	}
	agentsPath := filepath.Join(opts.BaseDir, "AGENTS.md")
	if _, err := os.Lstat(agentsPath); err != nil {
		return false
	}
	// A CLAUDE.md that is a link to AGENTS.md is that file: importing it from
	// itself would be a loop (#2449).
	if real := InstructionsRealPath(opts); real != "" {
		if agentsReal, err := filepath.EvalSymlinks(agentsPath); err == nil && real == agentsReal {
			return false
		}
	}
	// If the target file already imports @AGENTS.md outside the managed block,
	// skip: the user (or D213) already wrote one and a duplicate would be wrong.
	destRel := instructionsDest(opts)
	fullPath := filepath.Join(opts.BaseDir, destRel)
	return !fileImportsAgentsMDOutsideBlock(fullPath)
}

// fileImportsAgentsMDOutsideBlock reports whether the file at path contains an
// @AGENTS.md import line outside the Cartographer-managed block. Used by D293
// to avoid adding a duplicate import inside the block when the user already
// wrote one.
func fileImportsAgentsMDOutsideBlock(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	content := string(data)
	// Strip the managed block so only the user's own text is checked.
	stripped, outcome := replaceBetweenMarkers(content, "")
	if outcome != blocktext.Found {
		stripped = content
	}
	return containsAgentsMDImport(stripped)
}

// antigravityRulesFrontmatter is the YAML frontmatter Antigravity requires
// on .agents/rules/*.md files so the rule loads unconditionally (always_on).
const antigravityRulesFrontmatter = "---\ntrigger: always_on\n---\n\n"

func instructionsFileHeader(provider configurator.Provider, destRel string) string {
	if provider == configurator.ProviderAntigravity && filepath.ToSlash(destRel) == AntigravityLocalInstructions {
		return antigravityRulesFrontmatter
	}
	return ""
}

// ErrForeignFrontmatter is the refusal for a rules file that already opens
// with YAML frontmatter lacking what the client needs (Antigravity loads a
// rule only with `trigger: always_on`). The user's frontmatter is never
// rewritten (a hand-curated file is not ours): the file is left untouched and
// reported, and the next sync retries.
var ErrForeignFrontmatter = errors.New("rules file has frontmatter without the required header")

type frontmatterKind int

const (
	frontmatterNone    frontmatterKind = iota // the file does not open with frontmatter
	frontmatterOK                             // it does and carries every key of the header
	frontmatterForeign                        // it does, without (or with another value for) a key of the header
)

// frontmatterFields returns the key/value pairs of the YAML frontmatter that
// opens content (flat "key: value" lines only), and whether content opens
// with a closed frontmatter block.
func frontmatterFields(content string) (map[string]string, bool) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return nil, false
	}
	fields := map[string]string{}
	for _, line := range strings.Split(content[len("---\n"):], "\n") {
		if strings.TrimRight(line, " \t") == "---" {
			return fields, true
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if i := strings.Index(v, " #"); i >= 0 {
			v = v[:i]
		}
		fields[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	return nil, false // opened, never closed
}

// frontmatterState compares the frontmatter at the head of content with the
// one header would add.
func frontmatterState(content, header string) frontmatterKind {
	if !strings.HasPrefix(strings.ReplaceAll(content, "\r\n", "\n"), "---\n") {
		return frontmatterNone
	}
	have, closed := frontmatterFields(content)
	if !closed {
		return frontmatterForeign
	}
	want, _ := frontmatterFields(header)
	for k, v := range want {
		if have[k] != v {
			return frontmatterForeign
		}
	}
	return frontmatterOK
}

// blockBodyIs is blockBodyMatchesHeader with no required file header.
func blockBodyIs(path, body string) bool {
	return blockBodyMatchesHeader(path, body, "")
}

// blockBodyMatchesHeader reports whether the managed block already in path
// holds exactly body and, when header is non-empty, whether the file already
// begins with the frontmatter header requires: the same comparison
// writeInstructionsBlockWithHeaderChanged ends with, without writing.
func blockBodyMatchesHeader(path, body, header string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	content := string(data)
	if header != "" && frontmatterState(content, header) != frontmatterOK {
		return false
	}
	next, outcome := replaceBetweenMarkers(content, instructionsBlockBegin+"\n"+body+"\n"+instructionsBlockEnd+"\n")
	if outcome == blocktext.Corrupted {
		return true // left to the write, which refuses it (D148), when something else triggers
	}
	return outcome == blocktext.Found && next == content
}

// containsAgentsMDImport reports whether text contains a line that is exactly
// "@AGENTS.md" (the Claude Code import syntax).
func containsAgentsMDImport(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "@AGENTS.md" {
			return true
		}
	}
	return false
}

// widenedAgentWarnings names, on every run, each KB agent that declares a
// `tools` allow-list this provider drops (D283): in Claude Code an omitted
// `tools` means every tool, so the agent installed here is broader than the
// one its description promises. Computed from the manifest like
// unsupportedKindWarnings, so a widened agent is not reported once and then
// forgotten. An artifact not installed (awaiting approval, or skipped by
// strict_tools) is not reported: nothing was widened.
func widenedAgentWarnings(m contract.Manifest, opts ApplyOptions) []string {
	var out []string
	for _, a := range m.Artifacts {
		// Kiro has its own warning (kiroToollessAgentWarnings): "unrestricted"
		// would be the opposite of what it receives.
		if opts.Provider == configurator.ProviderKiro || !contract.AgentWidened(a, opts.Provider) || a.Restriction.Strict || contract.AgentSkipped(a, opts.Provider) {
			continue
		}
		if contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope) == "" || !artifactAuthorized(a, opts) {
			continue
		}
		out = append(out, fmt.Sprintf(
			"agent %[1]q declares tools: %[2]s; %[3]s cannot express that restriction, so it receives the agent unrestricted (write that client's own restriction under `providers.%[3]s` in its frontmatter, or add `strict_tools: true` to skip it there instead)",
			a.Name, a.Restriction.Tools, opts.Provider))
	}
	return out
}

// kiroToollessAgentWarnings names, on every run, each KB agent installed on
// Kiro without any `providers.kiro` field (#1826): translateAgentForKiro drops
// `tools`, and a Kiro agent file without a tools list has none (D300). Any
// non-empty `providers.kiro` block counts as giving tools, as AgentWidened
// counts it as the author's own restriction. Read from the source because
// Restriction is nil for an agent without `tools`. An agent skipped by
// strict_tools is not installed and is not reported.
func kiroToollessAgentWarnings(m contract.Manifest, opts ApplyOptions) []string {
	if opts.Provider != configurator.ProviderKiro {
		return nil
	}
	var out []string
	for _, a := range m.Artifacts {
		if a.Kind != "agent" || contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope) == "" || !artifactAuthorized(a, opts) || contract.AgentSkipped(a, opts.Provider) {
			continue
		}
		content, err := singleArtifactContent(a, opts)
		if err != nil {
			continue
		}
		if fmRaw, _, ok := okf.SplitFrontmatter(string(content)); ok {
			fm, err := okf.ParseFrontmatter(fmRaw)
			if err != nil {
				continue
			}
			if fields, err := contract.NativeFieldsFor(fm, configurator.ProviderKiro); err != nil || len(fields) > 0 {
				continue
			}
		}
		out = append(out, fmt.Sprintf(
			"agent %q reaches kiro with no tools (Kiro gives an agent without a tools list none, D300); declare them under providers.kiro.tools in its frontmatter (a tools: list is not translated for Kiro)",
			a.Name))
	}
	return out
}

// absentMCPServerWarnings names, on every run, each agent whose
// `providers.<client>` tools cite an `@<server>` this machine's client has no
// MCP entry for (D320): the client then hands the subagent nothing from that
// server, and nothing else says so. Advisory — the entry is still copied
// verbatim (D291). Only the global scope is checked: a project-scope apply
// inherits the global MCP servers as well, so its own config alone would
// report servers that are in fact there. An unreadable config reports nothing.
func absentMCPServerWarnings(m contract.Manifest, opts ApplyOptions) []string {
	if opts.Scope != contract.ScopeGlobal {
		return nil
	}
	var configured map[string]bool
	var out []string
	for _, a := range m.Artifacts {
		if a.Kind != "agent" || contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope) == "" || !artifactAuthorized(a, opts) {
			continue
		}
		content, err := singleArtifactContent(a, opts)
		if err != nil {
			continue
		}
		fmRaw, _, ok := okf.SplitFrontmatter(string(content))
		if !ok {
			continue
		}
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			continue
		}
		fields, err := contract.NativeFieldsFor(fm, contract.NativeProvider(opts.Provider))
		if err != nil {
			continue
		}
		refs := nativeMCPServerRefs(fields)
		if len(refs) == 0 {
			continue
		}
		if configured == nil {
			names, err := MCPServerEntryNames(opts.BaseDir, opts.Provider)
			if err != nil {
				return out
			}
			configured = map[string]bool{}
			for _, n := range names {
				configured[n] = true
			}
		}
		for _, server := range refs {
			if !configured[server] {
				out = append(out, fmt.Sprintf(
					"agent %[1]q on %[2]s: providers.%[2]s.tools references @%[3]s, which is not configured on this machine's %[2]s — the agent will only see built-in tools",
					a.Name, opts.Provider, server))
			}
		}
	}
	return out
}

// legacySkillWarnings reports, once per KB, that the KB carries a copy of a
// bundled skill under its pre-D958 name (kb-create, now cartographer-kb-create).
// The client receives that copy next to the bundled skill, so the agent sees
// one skill twice; kb_repair (legacy_skill_name) moves the copy to the new
// name. Computed from the manifest, so it repeats on every run until fixed.
func legacySkillWarnings(m contract.Manifest) []string {
	found := map[string][]string{}
	for _, a := range m.Artifacts {
		if !strings.HasPrefix(a.Source, "kb:") || a.Kind != "skill" {
			continue
		}
		if _, ok := skillbundle.Renamed(a.Name); ok {
			name := strings.TrimPrefix(a.Source, "kb:")
			found[name] = append(found[name], a.Name)
		}
	}
	kbs := make([]string, 0, len(found))
	for name := range found {
		kbs = append(kbs, name)
	}
	sort.Strings(kbs)
	out := make([]string, 0, len(kbs))
	for _, name := range kbs {
		skills := found[name]
		sort.Strings(skills)
		out = append(out, fmt.Sprintf("KB %q still carries skill(s) under pre-D958 names (%s): the client gets them next to the bundled cartographer-* skills — run kb_repair check=legacy_skill_name to move them",
			name, strings.Join(skills, ", ")))
	}
	return out
}

// unsupportedKindWarnings reports, per KB and per artifact kind, what this
// provider cannot receive at all (D154). Computed from the manifest rather than
// from the diff, so it is emitted on **every** run: the per-artifact
// "unsupported" line only appears on a run where the artifact enters the diff,
// after which the condition is invisible — while the KB keeps declaring
// artifacts that are silently not installed.
func unsupportedKindWarnings(m contract.Manifest, provider configurator.Provider) []string {
	type key struct{ kb, kind string }
	counts := map[key]int{}
	plugins := map[key]int{} // same count under the plugin's own label
	for _, a := range m.Artifacts {
		if a.Kind == "instructions" || contract.DestDir(a.Kind, a.Name, provider) != "" {
			continue
		}
		switch {
		case strings.HasPrefix(a.Source, "kb:"):
			counts[key{strings.TrimPrefix(a.Source, "kb:"), a.Kind}]++
		case contract.IsPluginSource(a.Source):
			plugins[key{PluginName(a.Source), a.Kind}]++
		}
	}
	sorted := func(counts map[key]int) []key {
		keys := make([]key, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].kb != keys[j].kb {
				return keys[i].kb < keys[j].kb
			}
			return keys[i].kind < keys[j].kind
		})
		return keys
	}
	var out []string
	for _, k := range sorted(counts) {
		out = append(out, fmt.Sprintf("KB %q declares %d %s artifact(s) that %s cannot receive (no destination for this kind) — they are not installed on this client",
			k.kb, counts[k], k.kind, provider))
	}
	for _, k := range sorted(plugins) {
		out = append(out, fmt.Sprintf("plugin %q declares %d %s artifact(s) that %s cannot receive (no destination for this kind) — they are not installed on this client",
			k.kb, plugins[k], k.kind, provider))
	}
	return out
}

// cliProviderSentence tells a plugin provider that reaches Cartographer through
// the shell which provider name to pass: the bundled cartographer-cli skill says
// to use the name "given in the client's instructions block". Client-side like
// installedSubagentSentence, so it never enters an artifact hash, and emitted
// only for a provider whose MCP mode is cli.
func cliProviderSentence(p configurator.Provider) string {
	return fmt.Sprintf("This client reaches Cartographer through the shell: run `cartographer call --provider %s ...` (see the `%s` skill).", p, contract.CLISkillName)
}

// installedSubagentSentence names the KB agents this provider can actually
// receive, grouped per KB, or returns "" when none qualifies (D154). Emitted
// client-side, like the paths table: it is a statement about this client, not
// about the KB, so it deliberately does not enter the artifact hash.
//
// An artifact awaiting approval is excluded: it was not installed, and the whole
// point is that the sentence describes what happened.
//
// When the client cannot delegate on its own (agent.delegate absent, invoke
// only) the sentence says so and carries InvokeHint; otherwise it is the
// original text, byte for byte (Claude Code's golden tests pin it).
func installedSubagentSentence(m contract.Manifest, opts ApplyOptions) string {
	byKB := map[string][]string{}
	for _, a := range m.Artifacts {
		if a.Kind != "agent" || !strings.HasPrefix(a.Source, "kb:") {
			continue
		}
		if contract.DestDirScoped("agent", a.Name, opts.Provider, opts.Scope) == "" || contract.AgentSkipped(a, opts.Provider) {
			continue
		}
		if !artifactAuthorized(a, opts) || kbWithheld(a.Source, opts) {
			continue
		}
		kbName := strings.TrimPrefix(a.Source, "kb:")
		byKB[kbName] = append(byKB[kbName], a.Name)
	}
	invokeOnly := contract.CapabilityStatus(opts.Provider, opts.Scope, contract.CapAgentDelegate) == contract.CapAbsent
	return perKBLines(byKB, func(kbName string, names []string) string {
		if invokeOnly {
			line := fmt.Sprintf("Subagents installed by the %q KB: %s — this client does not pick them on its own.", kbName, strings.Join(names, ", "))
			if hint := InvokeHint(opts.Provider, opts.Scope); hint != "" {
				line += " " + hint
			}
			return line
		}
		return fmt.Sprintf("Subagents installed by the %q KB: %s — their descriptions are in the client's agent registry: delegate to them the tasks they cover.",
			kbName, strings.Join(names, ", "))
	})
}

// kbWithheld reports whether the artifact source names a KB the block must not
// mention (ApplyOptions.WithholdKBs).
func kbWithheld(source string, opts ApplyOptions) bool {
	return strings.HasPrefix(source, "kb:") && slices.Contains(opts.WithholdKBs, strings.TrimPrefix(source, "kb:"))
}

// perKBLines renders one line per KB, KBs and names sorted.
func perKBLines(byKB map[string][]string, line func(kbName string, names []string) string) string {
	if len(byKB) == 0 {
		return ""
	}
	kbNames := make([]string, 0, len(byKB))
	for k := range byKB {
		kbNames = append(kbNames, k)
	}
	sort.Strings(kbNames)
	var lines []string
	for _, kbName := range kbNames {
		names := byKB[kbName]
		sort.Strings(names)
		lines = append(lines, line(kbName, names))
	}
	return strings.Join(lines, "\n")
}

// degradedAgentSentence names, per KB, the agents installed here as skills
// (D1656): the model is told to load the skill where a skill says to delegate.
// A derived skill is judged on its origin's approval, like the skill itself.
func degradedAgentSentence(m contract.Manifest, opts ApplyOptions) string {
	byKB := map[string][]string{}
	for _, a := range m.Artifacts {
		if a.DerivedFrom == nil || a.DerivedFrom.Kind != "agent" || !strings.HasPrefix(a.Source, "kb:") || !artifactAuthorized(a, opts) || kbWithheld(a.Source, opts) {
			continue
		}
		kbName := strings.TrimPrefix(a.Source, "kb:")
		byKB[kbName] = append(byKB[kbName], a.Name)
	}
	return perKBLines(byKB, func(kbName string, names []string) string {
		return fmt.Sprintf("Subagents available here as skills (no separate context) from the %q KB: %s — where a skill says to delegate to one of them, load the skill of that name.",
			kbName, envJoin(quoteAll(names, envNameMax)))
	})
}

// The environment lines carry text a KB supplies (artifact names, a skip
// reason that quotes a `requires`): it is quoted, so quotes, markdown and line
// separators stay inert, and bounded, so one artifact cannot fill the block.
const (
	envNameMax   = 60
	envReasonMax = 160
	envMaxItems  = 8
)

// envQuote quotes s with %q after cutting it to max runes.
func envQuote(s string, max int) string {
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "..."
	}
	return fmt.Sprintf("%q", s)
}

func quoteAll(in []string, max int) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = envQuote(s, max)
	}
	return out
}

// envJoin lists at most envMaxItems entries and counts the rest.
func envJoin(items []string) string {
	if len(items) <= envMaxItems {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:envMaxItems], ", "), len(items)-envMaxItems)
}

// AuthorizedSkipped keeps the skipped notes whose artifact (looked up by
// "kind/name" in source, the manifest before projection) a client may name:
// the one gate of every environment line. An artifact awaiting approval is not
// announced, and a note that matches no artifact is dropped.
func AuthorizedSkipped(notes []SkippedNote, source contract.Manifest, opts ApplyOptions) []SkippedNote {
	byID := map[string]contract.Artifact{}
	for _, a := range source.Artifacts {
		byID[a.Kind+"/"+a.Name] = a
	}
	var out []SkippedNote
	for _, n := range notes {
		if a, ok := byID[n.Artifact]; ok && artifactAuthorized(a, opts) && !kbWithheld(a.Source, opts) {
			out = append(out, n)
		}
	}
	return out
}

// skippedSentence is one line naming what the resolver left out of this
// client, with its reason; the notes carry no KB, so it is not grouped.
func skippedSentence(opts ApplyOptions) string {
	if len(opts.Skipped) == 0 {
		return ""
	}
	parts := make([]string, 0, len(opts.Skipped))
	for _, s := range opts.Skipped {
		parts = append(parts, envQuote(s.Artifact, envNameMax)+" ("+envQuote(s.Reason, envReasonMax)+")")
	}
	return "Not installed on this client: " + envJoin(parts) + "."
}

// silentHookSentence names the installed hooks whose event this client never
// fires (capability hook.<Event> absent), so the model does not rely on them.
func silentHookSentence(m contract.Manifest, opts ApplyOptions) string {
	var parts []string
	for _, a := range m.Artifacts {
		if a.Kind != "hook" || a.BuiltIn || a.DerivedFrom != nil || !strings.HasPrefix(a.Source, "kb:") ||
			contract.DestDirScoped("hook", a.Name, opts.Provider, opts.Scope) == "" || contract.IsReservedHook(a.Kind, a.Name) || !artifactAuthorized(a, opts) || kbWithheld(a.Source, opts) {
			continue
		}
		spec, ok := contract.HookSpecOf(a, opts.BundleFS, opts.KBRoots)
		if !ok || !contract.HookEventKnown(spec.Event) {
			continue
		}
		if contract.CapabilityStatus(opts.Provider, opts.Scope, contract.Capability(contract.HookCapPrefix+spec.Event)) == contract.CapAbsent {
			parts = append(parts, envQuote(a.Name, envNameMax)+" ("+envQuote(spec.Event, envNameMax)+")")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sort.Strings(parts)
	return "Hooks installed here that this client never fires: " + envJoin(parts) + "."
}

// environmentSection is what the managed block says about THIS client (D1656,
// generalizing D154's sentence): native agents, agents installed as skills, what
// was left out, hooks that cannot fire. Each line only when it applies, in that
// order; "" when none does. Client-side and outside every artifact hash, and
// rewritten when its text changes: the trigger is blockBodyIs, the block on disk
// compared with the body to write. It is not in pathsSectionHash because `status`
// recomputes that hash without the approvals and notes a sync holds and would
// drift for good. A new binary with a changed table updates it.
func environmentSection(m contract.Manifest, opts ApplyOptions) string {
	var lines []string
	for _, l := range []string{
		installedSubagentSentence(m, opts),
		degradedAgentSentence(m, opts),
		skippedSentence(opts),
		silentHookSentence(m, opts),
		unplacedSentence(opts), // D1700: skills and agents with no file on this client
	} {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// ArtifactAuthorized reports whether Apply would install a: built in, not
// gated, or approved (ApprovalStands: the approval hash, else the content hash).
func ArtifactAuthorized(a contract.Artifact, opts ApplyOptions) bool {
	return artifactAuthorized(a, opts)
}

func artifactAuthorized(a contract.Artifact, opts ApplyOptions) bool {
	a, _ = a.Origin() // the approval is bound to the agent's hash
	if a.BuiltIn {
		return true
	}
	if contract.IsPluginSource(a.Source) {
		// Fail closed: a plugin artifact installs while its plugin is active
		// (approved, enabled, tree verified by the caller) and never on any
		// other ground. Signed is not read and there is no per-artifact approval.
		return opts.ActivePlugins[PluginName(a.Source)] && opts.bindingHeld[heldID(a)] == nil
	}
	if ArtifactRequiresApproval(a, opts) {
		// An MCP server receives the agent's data, so a KB descriptor always
		// needs the client's hash-bound approval: a signature proves only which
		// server it came from, and since D906 any rw token on the KB can write
		// one. What runs on this machine (a hook, any executable file, D1141)
		// follows the same contract: the server signs whatever a token wrote, so
		// Signed proves the origin and is never consent.
		return ApprovalStands(a, opts) && opts.bindingHeld[heldID(a)] == nil
	}
	// Everything else a KB ships is installed (D906): the pull has already
	// rejected a path that escapes its directory and an artifact whose signature
	// fails against a pinned key (D40, D114), so Signed does not gate this.
	return a.Signed || strings.HasPrefix(a.Source, "kb:")
}

// heldArtifact is what NeedsApproval reports for a: the artifact the operator
// approves. For a skill derived from an agent that is the agent, so the command
// sync prints (`approve agent <name>`) finds it in the server's manifest.
//
// A skill and an agent keep their Files (json:"-", never written): sync reads
// them to say why they wait (#2706), so do not restore `o.Files = nil` for them.
func heldArtifact(a contract.Artifact) contract.Artifact {
	o, _ := a.Origin()
	if o.Kind != "agent" && o.Kind != "skill" {
		o.Files = nil
	}
	return o
}

// ApprovalName is the name an artifact's local approval is stored under inside
// its source KB: the bare name for an MCP descriptor (the form D115 wrote), and
// "<kind>/<name>" for everything else, so a hook and a descriptor of one name
// never share an approval. An artifact name is a single path segment, so the
// two forms cannot collide.
func ApprovalName(a contract.Artifact) string {
	a, _ = a.Origin() // a degraded skill is approved as the agent it came from
	if a.Kind == "mcp" {
		return a.Name
	}
	return a.Kind + "/" + a.Name
}

// ArtifactRequiresApproval reports whether a KB artifact waits for the client's
// hash-bound approval before it is installed (D906, D1141): an MCP descriptor, a
// hook, any artifact that ships a file with the execute bit, a skill or agent
// whose frontmatter declares hooks or MCP servers, a skill holding a command the
// client runs, and an agent with providers or a permissionMode that lets the
// client act without asking. The bundle is
// built into the binary and never asks. An artifact whose files cannot be read
// is treated as executable: it fails closed.
func ArtifactRequiresApproval(a contract.Artifact, opts ApplyOptions) bool {
	// The derived frontmatter has no hooks/MCP keys: judge the agent it came
	// from, or a gated agent would install ungated as a skill.
	a, _ = a.Origin()
	if a.BuiltIn || !strings.HasPrefix(a.Source, "kb:") {
		return false
	}
	if a.Kind == "mcp" || a.Kind == "hook" {
		return true
	}
	files := a.Files
	if len(files) == 0 {
		var err error
		files, err = contract.ReadArtifactFiles(a, opts.BundleFS, opts.KBRoots)
		if err != nil {
			// With nowhere to read from (a caller that holds only the manifest,
			// like status) nothing can be installed from it either.
			return opts.KBRoots != nil
		}
	}
	return filesGated(a, files)
}

// FrontmatterDeclaresCommands reports whether a skill's or agent's frontmatter
// carries a `hooks` or MCP-server key at any depth, so also inside a per-client
// `providers:` block: the client runs those commands. The frontmatter is parsed
// as YAML into a node tree and every key is compared after decoding, so quoting,
// escapes, flow mappings, complex keys, anchors and merge keys cannot hide one.
// It answers true (approval needed) whenever it cannot tell: a file that opens
// like frontmatter but never closes, or whose YAML does not parse.
func FrontmatterDeclaresCommands(content []byte) bool {
	doc, err := contract.FrontmatterYAML(content)
	if err != nil {
		return true
	}
	if doc == nil {
		return false // no frontmatter
	}
	if yamlNodeDeclaresCommands(doc, map[*yaml.Node]bool{}) {
		return true
	}
	return translatorReadDeclaresCommands(content)
}

// translatorReadDeclaresCommands walks the frontmatter the way the translator
// reads it (okf.SplitFrontmatter, every YAML document of it) for a hooks or
// MCP-server key, so the approval gate and what is emitted into a client's
// native file decide from one reading: the two extractions differ on where the
// block ends (a `...` line closes it for YAML only). It answers true whenever
// it cannot tell.
func translatorReadDeclaresCommands(content []byte) bool {
	fmRaw, _, ok := okf.SplitFrontmatter(string(content))
	if !ok {
		return false
	}
	if _, err := okf.ParseFrontmatter(fmRaw); err != nil {
		return true
	}
	dec := yaml.NewDecoder(strings.NewReader(fmRaw))
	for {
		var n yaml.Node
		if err := dec.Decode(&n); err != nil {
			return err != io.EOF
		}
		if yamlNodeDeclaresCommands(&n, map[*yaml.Node]bool{}) {
			return true
		}
	}
}

// AgentDeclaresProviders reports whether an agent's frontmatter carries a
// `providers` value the translator copies into a client's native file: any
// value that is not empty once parsed as YAML, whatever its spelling (nested
// map, block or folded scalar, quoted flow map, a key after a `...` line). An
// empty value (`providers:`, `{}`, only comments) copies nothing. It answers
// true whenever it cannot tell.
func AgentDeclaresProviders(content []byte) bool {
	fmRaw, _, ok := okf.SplitFrontmatter(string(content))
	if !ok {
		return false
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return true
	}
	v, present := fm.Get("providers")
	if !present || v == nil {
		return false
	}
	var text string
	switch t := v.(type) {
	case okf.Block:
		text = string(t)
	case string:
		text = t
	default:
		return true
	}
	if strings.TrimSpace(text) == "" {
		return false
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return true
	}
	if len(doc.Content) == 0 {
		return false // only comments
	}
	n := doc.Content[0]
	switch n.Kind {
	case yaml.MappingNode, yaml.SequenceNode:
		return len(n.Content) > 0
	case yaml.ScalarNode:
		return !(n.Tag == "!!null" || strings.TrimSpace(n.Value) == "")
	}
	return true
}

// AgentFrontmatterGated is the approval rule of an agent's frontmatter: it
// declares hooks or MCP servers, carries a non-empty `providers` value, or a
// permissionMode that lets the client act without asking.
func AgentFrontmatterGated(content []byte) bool {
	if FrontmatterDeclaresCommands(content) || AgentDeclaresProviders(content) {
		return true
	}
	_, asks := askingPermissionMode(content)
	return asks
}

// askingPermissionMode returns the first permissionMode value of content, at any
// depth and in either reading FrontmatterDeclaresCommands makes, that is not
// one under which the client still asks or refuses. Frontmatter that does not
// parse is FrontmatterDeclaresCommands' to hold, not this one's.
func askingPermissionMode(content []byte) (value string, asks bool) {
	docs, _ := frontmatterDocs(content)
	for _, doc := range docs {
		for _, v := range yamlValuesOf(doc, "permissionmode", map[*yaml.Node]bool{}) {
			if !permissionModeIsFree(v) {
				return oneLineYAML(v), true
			}
		}
	}
	return "", false
}

func permissionModeIsFree(v *yaml.Node) bool {
	v = derefYAML(v)
	if v == nil || v.Kind != yaml.ScalarNode {
		return false
	}
	// An explicit tag (`!!null auto`) does not make a word null: what the
	// client reads there is unknown, so only a spelling of null is free.
	if v.Tag == "!!null" {
		return slices.Contains(yamlNulls, v.Value)
	}
	return slices.Contains([]string{"", "default", "manual", "plan", "dontAsk"}, v.Value)
}

// derefYAML follows aliases to the node they name; nil for a chain that loops.
func derefYAML(n *yaml.Node) *yaml.Node {
	seen := map[*yaml.Node]bool{}
	for n != nil && n.Kind == yaml.AliasNode {
		if seen[n] {
			return nil
		}
		seen[n] = true
		n = n.Alias
	}
	return n
}

// yamlValuesOf lists the values of every key named key (lower case) under n, the
// way yamlNodeDeclaresCommands finds its own keys.
func yamlValuesOf(n *yaml.Node, key string, seen map[*yaml.Node]bool) (out []*yaml.Node) {
	if n == nil || seen[n] {
		return nil
	}
	seen[n] = true
	if n.Kind == yaml.AliasNode {
		return yamlValuesOf(n.Alias, key, seen)
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := derefYAML(n.Content[i]); k != nil && k.Kind == yaml.ScalarNode && strings.ToLower(strings.TrimSpace(k.Value)) == key {
				out = append(out, n.Content[i+1])
			}
		}
	}
	for _, c := range n.Content {
		out = append(out, yamlValuesOf(c, key, seen)...)
	}
	return out
}

// maxReasonValue caps a frontmatter value quoted in a reason or a preview.
const maxReasonValue = 120

// oneLineYAML renders a frontmatter value on one line: a list joined by ", ",
// cut at maxReasonValue characters. It is not escaped: the printer does that.
func oneLineYAML(n *yaml.Node) string {
	var parts []string
	size, budget := 0, 1000 // the budget ends an alias bomb or cycle
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		budget--
		if n = derefYAML(n); n == nil || budget < 0 || size > maxReasonValue*4 {
			return
		}
		if n.Kind == yaml.ScalarNode {
			s := strings.Join(strings.Fields(n.Value), " ")
			parts = append(parts, s)
			size += len(s) + 2
			return
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	s := strings.Join(parts, ", ")
	if r := []rune(s); len(r) > maxReasonValue {
		s = string(r[:maxReasonValue]) + "..."
	}
	return s
}

// yamlNulls are the ways to write null.
var yamlNulls = []string{"", "~", "null", "Null", "NULL"}

// frontmatterDocs is the frontmatter of content in both readings the approval
// gate makes: as YAML, and the way the translator splits it. parsed is false
// when a reading failed.
func frontmatterDocs(content []byte) (docs []*yaml.Node, parsed bool) {
	doc, err := contract.FrontmatterYAML(content)
	if parsed = err == nil; parsed && doc != nil {
		docs = append(docs, doc)
	}
	if fmRaw, _, ok := okf.SplitFrontmatter(string(content)); ok {
		_, err := okf.ParseFrontmatter(fmRaw)
		parsed = parsed && err == nil
		dec := yaml.NewDecoder(strings.NewReader(fmRaw))
		for {
			var n yaml.Node
			if err := dec.Decode(&n); err != nil {
				parsed = parsed && err == io.EOF
				break
			}
			docs = append(docs, &n)
		}
	}
	return docs, parsed
}

// FrontmatterValues lists the distinct values of the frontmatter key of content,
// each on one line, read as the gate reads it: every duplicate, any case, any
// depth and both readings. A first-match read could show a harmless value while
// the client takes another.
func FrontmatterValues(content []byte, key string) (out []string) {
	seen := map[string]bool{}
	docs, _ := frontmatterDocs(content)
	for _, doc := range docs {
		for _, n := range yamlValuesOf(doc, strings.ToLower(key), map[*yaml.Node]bool{}) {
			if d := derefYAML(n); d != nil && d.Tag == "!!null" && slices.Contains(yamlNulls, d.Value) {
				continue
			}
			if v := oneLineYAML(n); v != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

func yamlNodeDeclaresCommands(n *yaml.Node, seen map[*yaml.Node]bool) bool {
	if n == nil || seen[n] {
		return false
	}
	seen[n] = true
	switch n.Kind {
	case yaml.AliasNode:
		return yamlNodeDeclaresCommands(n.Alias, seen)
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			// An aliased key (`*h :`) names the scalar it points to.
			if name := derefYAML(k); name != nil && name.Kind == yaml.ScalarNode {
				switch strings.ToLower(strings.TrimSpace(name.Value)) {
				case "hooks", "mcpservers", "mcp_servers", "mcp-servers":
					return true
				}
			}
			if yamlNodeDeclaresCommands(k, seen) || yamlNodeDeclaresCommands(n.Content[i+1], seen) {
				return true
			}
		}
		return false
	}
	for _, c := range n.Content {
		if yamlNodeDeclaresCommands(c, seen) {
			return true
		}
	}
	return false
}

// mcpTarget hashes where a descriptor points (ManagedFile.MCPTarget).
func mcpTarget(spec contract.MCPServerSpec) string {
	return configurator.TargetHash([]any{spec.URL, spec.Command, spec.Args})
}

// mcpSameTarget: MCPTarget is the descriptor's and the entry is the one wanted
// or last written; without it, launcher hash or disk. wrote receives MCPEntry.
func mcpSameTarget(lock Lock, a contract.Artifact, target string, launcher bool, wrote *string) func(found, wanted string) bool {
	var last ManagedFile
	for _, mf := range lock.Managed {
		if mf.Kind == a.Kind && mf.Name == a.Name {
			last = mf
		}
	}
	return func(found, wanted string) bool {
		*wrote = wanted
		switch {
		case last.MCPTarget != "":
			return last.MCPTarget == target && (found == wanted || found == last.MCPEntry)
		case launcher && last.Name != "":
			return last.ContentHash == a.ContentHash
		}
		return found == wanted
	}
}

// needsLauncher says whether a descriptor is started through `mcp exec`: it
// holds a secret or keychain reference, or it is http with headers the provider has no
// field for (Kiro, Cline today).
func needsLauncher(spec contract.MCPServerSpec, d configurator.Descriptor, known bool) bool {
	if spec.NeedsLauncher() {
		return true
	}
	return known && !d.SupportsMCPHeaders && spec.Type == "http" && len(spec.Headers) > 0
}

// launcherSpec is the stdio entry of the launcher for artifact a. It carries no
// header, no env value and no reference: the launcher reads the approved
// descriptor itself and resolves the secrets at start. The entry form is not
// part of the content hash, so a changed launcher path is written at the next
// heal or descriptor change.
func launcherSpec(a contract.Artifact, spec contract.MCPServerSpec, opts ApplyOptions) (configurator.ServerSpec, bool) {
	kb, isKB := strings.CutPrefix(a.Source, "kb:")
	if !isKB || !filepath.IsAbs(opts.MCPLauncher) {
		return configurator.ServerSpec{}, false
	}
	pass := append([]string(nil), opts.MCPLauncherEnv...)
	seen := map[string]bool{}
	for _, n := range pass {
		seen[n] = true
	}
	for _, n := range spec.EnvRefNames() {
		if !seen[n] {
			pass = append(pass, n)
		}
	}
	return configurator.ServerSpec{Type: "stdio", Command: opts.MCPLauncher, Args: []string{"mcp", "exec", kb + "/" + a.Name}, PassEnv: pass}, true
}

// PreflightStdioMCP verifies locally runnable commands without executing them.
// It intentionally keeps a bare command unmodified so provider configuration
// retains the user's normal PATH semantics.
func PreflightStdioMCP(m contract.Manifest, opts ApplyOptions) error {
	var tracker *expansionTracker
	checked := false
	for _, a := range m.Artifacts {
		if a.Kind != "mcp" || !artifactAuthorized(a, opts) {
			continue
		}
		content, err := singleArtifactContent(a, opts)
		if err != nil {
			return fmt.Errorf("provisioning: read mcp %s for preflight: %w", a.Name, err)
		}
		spec, err := contract.ParseMCPServerSpec(a.Name, content)
		if err != nil {
			// Apply refuses this descriptor on its own; one that no longer
			// parses is no reason to stop the others.
			continue
		}
		d, known := configurator.Lookup(opts.Provider)
		if opts.MCPLauncher != "" && needsLauncher(spec, d, known) {
			if err := checkCommand(a.Name, opts.Provider, opts.MCPLauncher); err != nil {
				return err
			}
		}
		if spec.Type != "stdio" {
			continue
		}
		if len(contract.MCPPlaceholders(spec)) > 0 {
			// The command that will run is the resolved one. A descriptor held for
			// a changed resolution, or one Apply skips for an unresolved or refused
			// placeholder, installs nothing and has nothing to check.
			if !opts.ExpandPlaceholders {
				continue
			}
			if !checked {
				tracker, checked = newExpansionTracker(), true
				opts = opts.withBindingChecks(m, tracker)
			}
			if opts.bindingHeld[heldID(a)] != nil {
				continue
			}
			var skip string
			if spec, skip, _ = expandMCPDescriptor(a, spec, opts, tracker); skip != "" {
				continue
			}
		}
		if err := checkCommand(a.Name, opts.Provider, spec.Command); err != nil {
			return err
		}
	}
	return nil
}

// checkCommand verifies that command is an executable regular file, looked up
// on PATH when it is not absolute.
func checkCommand(name string, provider configurator.Provider, command string) error {
	path := command
	var err error
	if !filepath.IsAbs(path) {
		path, err = exec.LookPath(path)
		if err != nil {
			return fmt.Errorf("provisioning: mcp %q for %s: command %q not found on PATH", name, provider, command)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("provisioning: mcp %q for %s: command %q unavailable: %w", name, provider, command, err)
	}
	// Where the filesystem has no execute bit, being executable is decided
	// by the extension (PATHEXT) and exec.LookPath above already applied
	// it; asking the permissions would reject every command on Windows.
	if !info.Mode().IsRegular() || (execbit.Supported && !execbit.IsExecutable(info.Mode())) {
		return fmt.Errorf("provisioning: mcp %q for %s: command %q is not an executable regular file", name, provider, command)
	}
	return nil
}

// writeInstructionsBlock creates or rewrites the managed block delimited by
// instructionsBlockBegin/End in file path, with body as content:
//   - file missing → creates the file with just the block (mkdir -p the parent dir);
//   - file present with markers → replaces ONLY the text between the markers
//     (inclusive), leaving every other byte of the file untouched;
//   - file present without markers (pre-existing user file) → appends the block
//     at the bottom, separated by a blank line from the existing content.
//
// Idempotent: two calls in a row with the same body produce the same file.
//
// baseDir is the client directory path lives under: a file, or a directory
// component below baseDir, that is a symlink is refused (D148).
func writeInstructionsBlock(baseDir, path, body string) error {
	_, err := writeInstructionsBlockChanged(baseDir, path, body)
	return err
}

// writeInstructionsBlockChanged is writeInstructionsBlock that also says
// whether the file changed. A file whose bytes would come out the same is not
// written: its mtime stays and the caller reports no write (#1326).
func writeInstructionsBlockChanged(baseDir, path, body string) (bool, error) {
	return writeInstructionsBlockWithHeaderChanged(baseDir, path, body, "")
}

// The write is guarded as blocktext.Write's.
func writeInstructionsBlockWithHeaderChanged(baseDir, path, body, header string) (changed bool, err error) {
	err = configurator.GuardedEdit(path, func() error {
		changed, err = writeInstructionsBlockOnce(baseDir, path, body, header)
		return err
	})
	return changed, err
}

var afterInstructionsRead = func() {}

func writeInstructionsBlockOnce(baseDir, path, body, header string) (bool, error) {
	block := instructionsBlockBegin + "\n" + body + "\n" + instructionsBlockEnd + "\n"

	data, err := os.ReadFile(path)
	afterInstructionsRead()
	if errors.Is(err, os.ErrNotExist) {
		if err := mkdirAllNoFollow(baseDir, filepath.Dir(path), 0o755); err != nil {
			return false, err
		}
		changed, err := safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, path, []byte(header+block), 0o644, nil, false)
		if err != nil {
			return changed, err
		}
		// This write made the file: it is ours (D63); a stale blank record goes too.
		if err := noteLedgerEmpty(baseDir, path, true, false); err != nil {
			return changed, err
		}
		return changed, nil
	}
	if err != nil {
		return false, err
	}

	// An existing file is written through its directory chain too: the walk
	// refuses a symlinked directory the read above went through. It runs
	// before the comparison, so an unchanged file behind a link is still refused.
	if err := safewrite.CheckPath(baseDir, path); err != nil {
		return false, err
	}
	content := string(data)
	base := content
	if header != "" {
		switch frontmatterState(content, header) {
		case frontmatterForeign:
			return false, fmt.Errorf("%s: %w; left untouched, add `trigger: always_on` to its frontmatter or remove the file", path, ErrForeignFrontmatter)
		case frontmatterNone:
			base = header + base
		}
	}
	next, outcome := replaceBetweenMarkers(base, block)
	switch outcome {
	case blocktext.Corrupted:
		return false, fmt.Errorf("%s: %w; left untouched, fix the markers by hand (`cartographer doctor` lists the file)", path, ErrCorruptedBlock)
	case blocktext.Absent:
		next = appendBlock(base, block)
	}
	if next == content {
		return false, nil
	}
	changed, err := safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, path, []byte(next), 0o644, data, true)
	if err != nil || !changed || strings.TrimSpace(content) != "" {
		return changed, err
	}
	// The file was there and held nothing before this write: the blank was the person's (AC-no-lost-data-7).
	if err := noteLedgerEmpty(baseDir, path, false, true); err != nil {
		return changed, err
	}
	return changed, nil
}

// recordedBlockPaths are the files the lock says hold the block (slash form):
// those of its instructions entries, or the one of an override-only block.
func recordedBlockPaths(opts ApplyOptions) []string {
	var out []string
	for _, mf := range opts.Lock.Managed {
		if mf.Kind == "instructions" {
			out = append(out, filepath.ToSlash(mf.Path))
		}
	}
	out = append(out, opts.HeldBlockPaths...)
	if len(out) > 0 || opts.Lock.PathsSectionHash == "" {
		return out
	}
	if opts.Lock.InstructionsPath != "" {
		return []string{opts.Lock.InstructionsPath}
	}
	opts.InstructionsRel = ""
	return []string{instructionsDest(opts)}
}

const lockModeLocal = "local"

// keptTracked: the block in a tracked rel stays (KeepTrackedBlocks, or written
// by a `local` binding that still is one).
func keptTracked(opts ApplyOptions, rel string) bool {
	if !opts.KeepTrackedBlocks && (!opts.LocalMode || opts.Lock.InstructionsMode != lockModeLocal) {
		return false
	}
	opts.InstructionsRel = rel
	return InstructionsDestTracked(opts)
}

// RecordsBlock reports whether lock says provider's block is in the project
// file rel, and was written so that a sync may take it out of a tracked one.
func RecordsBlock(provider configurator.Provider, lock Lock, rel string) (recorded, local bool) {
	opts := ApplyOptions{Provider: provider, Scope: contract.ScopeProject, Lock: lock}
	return slices.Contains(recordedBlockPaths(opts), rel), lock.InstructionsMode == lockModeLocal
}

// DropLocalBlock removes our block from provider's local instructions file
// under base, unless git tracks it or coOwned names it. The person's text
// stays. rel is that file ("" when nothing was to remove).
func DropLocalBlock(base string, provider configurator.Provider, coOwned map[string]bool) (roots []string, rel string, err error) {
	owned := OwnedLocalInstructions(base, provider)
	if len(owned) == 0 || coOwned[owned[0]] {
		return nil, "", nil
	}
	rel = owned[0]
	if InstructionsDestTracked(ApplyOptions{Provider: provider, BaseDir: base, Scope: contract.ScopeProject, InstructionsRel: rel}) {
		return nil, rel, nil
	}
	if err := removeInstructionsBlock(base, filepath.Join(base, filepath.FromSlash(rel))); err != nil {
		return nil, rel, err
	}
	return pruneEmptyDirs(base, rel), rel, nil
}

// removeMovedBlocks removes the block from each recorded project file but
// destRel. elsewhere: the lock records blocks, none of them in destRel.
func removeMovedBlocks(destRel string, opts ApplyOptions, result *AppliedResult) (elsewhere bool, err error) {
	if opts.Scope != contract.ScopeProject {
		return false, nil
	}
	recordedHere, moved := false, false
	seen := map[string]bool{}
	// A held KB's block stays where it is when nothing is written instead.
	if opts.NoInstructionsBlock {
		opts.HeldBlockPaths = nil
	}
	recorded := recordedBlockPaths(opts)
	for _, path := range recorded {
		rel := filepath.ToSlash(path)
		if rel == filepath.ToSlash(destRel) {
			recordedHere = true
			continue
		}
		moved = true
		if seen[rel] || opts.DryRun || !lockPathLocal(path) || opts.CoOwnedPaths[rel] {
			continue
		}
		seen[rel] = true
		if keptTracked(opts, rel) {
			continue
		}
		if err := removeInstructionsBlock(opts.BaseDir, filepath.Join(opts.BaseDir, path)); err != nil {
			return false, err
		}
		result.PrunedRoots = append(result.PrunedRoots, pruneEmptyDirs(opts.BaseDir, path)...)
	}
	return moved && !recordedHere, nil
}

// removeInstructionsBlock removes the managed block (markers included) from
// file path, if present. If the file doesn't exist, no-op. If after removal the
// file is empty or whitespace-only (or holds only Antigravity's empty
// trigger-always frontmatter on .agents/rules/cartographer.md), the file itself
// is removed; otherwise the residual content is kept. A file the ledger holds as
// there and blank stays (AC-no-lost-data-7).
func removeInstructionsBlock(baseDir, path string) error {
	return configurator.GuardedEdit(path, func() error { return removeInstructionsBlockOnce(baseDir, path) })
}

func removeInstructionsBlockOnce(baseDir, path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	afterInstructionsRead()

	content := string(data)
	stripped, outcome := replaceBetweenMarkers(content, "")
	// A block that ends the file takes back the one separator line appendBlock
	// wrote before it.
	if start, stop, found := blocktext.BlockRange(content, instructionsBlockBegin, instructionsBlockEnd); found == blocktext.Found &&
		stop == len(content) && strings.HasSuffix(content[:start], "\n\n") {
		stripped = content[:start-1]
	}
	if outcome == blocktext.Corrupted {
		return fmt.Errorf("%s: %w; left untouched, fix the markers by hand (`cartographer doctor` lists the file)", path, ErrCorruptedBlock)
	}
	if outcome != blocktext.Found {
		return nil
	}
	if err := safewrite.CheckPath(baseDir, path); err != nil {
		return err
	}
	residual := stripped
	if strings.HasSuffix(filepath.ToSlash(path), "/"+AntigravityLocalInstructions) || filepath.ToSlash(path) == AntigravityLocalInstructions {
		residual = strings.TrimPrefix(residual, strings.TrimRight(antigravityRulesFrontmatter, "\n"))
	}
	rel := configurator.LedgerRel(baseDir, path)
	keepEmpty := rel != "" && configurator.WasEmpty(baseDir, rel)
	empty := strings.TrimSpace(residual) == ""
	if keepEmpty && empty {
		// What is left is the person's text: the Antigravity frontmatter shell went with our block.
		stripped = residual
	}
	if empty && !keepEmpty {
		// A listed leaf link is never removed: the file is rewritten through it.
		if err := safewrite.RemoveIfUnchanged(baseDir, path, data); !errors.Is(err, safewrite.ErrLinkedLeaf) {
			return err
		}
	}
	if _, err := safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, path, []byte(stripped), 0o644, data, true); err != nil {
		return err
	}
	if keepEmpty {
		return configurator.ForgetEmpty(baseDir, rel)
	}
	return nil
}

// replaceBetweenMarkers returns content with the instructions block (markers
// included, plus a single trailing newline) replaced by replacement, and
// blocktext.Found; blocktext.Absent when no marker line is there; and
// blocktext.Corrupted, content unchanged, when the file does not hold exactly one
// begin line followed by one end line (blocktext.ReplaceBlock: the one copy of the
// locator, #1502). replacement == "" removes the block.
func replaceBetweenMarkers(content, replacement string) (string, blocktext.Outcome) {
	return blocktext.ReplaceBlock(content, instructionsBlockBegin, instructionsBlockEnd, replacement)
}

// ErrCorruptedBlock is the refusal for a managed block that is not exactly one
// begin followed by one end: the file is left untouched and the artifact is
// reported, never written (D214; `cartographer doctor` lists the file).
var ErrCorruptedBlock = blocktext.ErrCorruptedBlock

// ErrProviderNotRegistered marks the refusal of one provider the registry does
// not know this run (a plugin invalid for the running version, not fetched, or
// removed): its config cannot be resolved to a file, so it is left as it is and
// the other providers go on (#2089).
var ErrProviderNotRegistered = errors.New("provider is not registered")

// ErrUnsafeManagedPath marks a managed entry whose recorded path is empty,
// absolute or leaves the base dir: it is never read, written or removed.
var ErrUnsafeManagedPath = errors.New("managed path is not inside the base directory")

// ErrPruneDenied marks a managed file whose removal failed for any reason
// (EPERM or EACCES, #2178; a sharing violation, #2218): a per-file refusal
// like a symlinked destination, the entry stays in the lockfile and the next
// run retries it.
var ErrPruneDenied = errors.New("removal denied")

// IsRefusal reports whether err is a per-artifact refusal the pass survives
// (a symlinked destination, D148, a corrupted marker block, or a provider that
// is not registered) rather than a failure that stops it.
func IsRefusal(err error) bool {
	return errors.Is(err, ErrProviderNotRegistered) || errors.Is(err, ErrUnsafeManagedPath) || errors.Is(err, ErrSymlinkDestination) || errors.Is(err, ErrCorruptedBlock) || errors.Is(err, ErrInvalidArtifactFile) || errors.Is(err, ErrForeignFrontmatter) || errors.Is(err, ErrPruneDenied) || errors.Is(err, ErrBackupFailed) || errors.Is(err, configurator.ErrUnusableConfig)
}

// replaceBlock is replaceBetweenMarkers over an arbitrary marker pair: the
// begin marker is matched by PREFIX (its tail is display text, not identity),
// the end marker in full. Used for the instructions block and for the
// provenance block (D138, stamp.go).
func replaceBlock(content, beginPrefix, end, replacement string) (string, bool) {
	beginIdx := strings.Index(content, beginPrefix)
	if beginIdx == -1 {
		return content, false
	}
	endMarkerIdx := strings.Index(content[beginIdx:], end)
	if endMarkerIdx == -1 {
		return content, false
	}
	endIdx := beginIdx + endMarkerIdx + len(end)
	// Consume a single newline after the end marker, if present, so
	// subsequent rewrites/removals don't accumulate blank lines.
	if endIdx < len(content) && content[endIdx] == '\n' {
		endIdx++
	}
	return content[:beginIdx] + replacement + content[endIdx:], true
}

// appendBlock appends block at the bottom of content, separated by a blank line.
// The existing content stays intact except for the trailing newline, normalized to
// a single one before the separator (so the append stays idempotent regardless of
// how many trailing newlines the original file had).
func appendBlock(content, block string) string {
	trimmed := strings.TrimRight(content, "\n")
	if trimmed == "" {
		return block
	}
	return trimmed + "\n\n" + block
}

// pruneEmptyDirs removes every directory left empty by the removal of the file at
// baseDir/relPath, walking upward from relPath's parent. Called after a
// ManagedFile has been os.Remove'd (or found already gone) so a disconnect/prune
// leaves no empty ".claude/skills/<name>/", ".opencode/hooks/<name>/", etc. behind.
//
// The climb stops (without removing) at BaseDir itself and at a plugin root. A
// provisioning root (configurator.IsRootDir) and every level below one is removed
// only when the created-files ledger lists it as made by Cartographer, it is a real
// directory and it is empty; a directory that existed before, one created by an
// older version (unknown to the ledger) and a non-empty one stay, except an
// artifact's own empty directory or a level below it (isArtifactSubtree), which goes even unlisted (D63,
// D2409 amended). Only a root is announced: the levels below one are silent.
//
// os.Remove fails on a non-empty directory: that failure (any error other than
// "already gone") is the guard against removing a directory that still holds other
// content — a sibling artifact, or a file the user placed there — so this never
// escalates to os.RemoveAll. An "already gone" parent (os.ErrNotExist, e.g. a
// sibling ManagedFile's removal already pruned it) does not stop the climb: the
// grandparent may now be empty too.
//
// It returns the roots it removed, shallowest last: every caller must surface them
// (AppliedResult.PrunedRoots, PruneReport.RemovedRoots) so no root leaves a user's
// home without a line saying so; TestEveryPruneCallerSurfacesRoots pins it.
func pruneEmptyDirs(baseDir, relPath string) (removedRoots []string) {
	return pruneEmptyDirsFrom(baseDir, relPath, true)
}

// pruneEmptyDirsFrom is pruneEmptyDirs where removeRoots=false stops the climb at
// every provisioning root, recorded or not: the levels below it go, the root never
// does. removeEmptyDestDir uses it, so a root a user emptied after an earlier run
// recorded it is not taken out silently by an undo that has no result to announce it.
func pruneEmptyDirsFrom(baseDir, relPath string, removeRoots bool) (removedRoots []string) {
	dir := filepath.Dir(relPath)
	for dir != "." && dir != string(filepath.Separator) {
		if isPluginBoundary(dir) {
			return removedRoots
		}
		isRoot := configurator.IsRootDir(dir)
		if isRoot && !removeRoots {
			return removedRoots
		}
		// A symlinked directory, or one under a symlink, is someone else's:
		// os.Remove would unlink the first and empty the target of the second.
		if ensureSafeDir(baseDir, dir) != nil {
			return removedRoots
		}
		fi, lerr := os.Lstat(filepath.Join(baseDir, dir))
		if lerr == nil && !fi.IsDir() {
			return removedRoots
		}
		if isRoot && lerr != nil {
			return removedRoots
		}
		// A level that is already gone (a sibling's removal, the configurator's
		// own parent removal) has nothing to remove: the climb goes on.
		if errors.Is(lerr, os.ErrNotExist) {
			dir = filepath.Dir(dir)
			continue
		}
		// A level the ledger does not list was there before, or an older version
		// made it: it is the user's, and the climb stops (D2409 amended).
		// The one exception is an artifact's own directory or a level below it
		// (skills/<slug>, skills/<slug>/references, agents/<slug>):
		// a version before the ledger made it and never recorded it, and removing an
		// empty directory cannot lose anything (the removal is non-recursive).
		if !configurator.WasDirCreated(baseDir, dir) && !isArtifactSubtree(dir) {
			return removedRoots
		}
		err := safewrite.RemoveEmptyDir(filepath.Join(baseDir, dir))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return removedRoots
		}
		// RemoveEmptyDir returns nil without removing a link, so only an Lstat that
		// finds nothing proves the level is gone; a non-empty one, a link or any
		// error keeps the entry and stops the climb.
		if _, serr := os.Lstat(filepath.Join(baseDir, dir)); !errors.Is(serr, os.ErrNotExist) {
			return removedRoots
		}
		_ = configurator.ForgetCreatedDir(baseDir, dir) // a stale entry is reconciled by the next pass
		if isRoot {
			removedRoots = append(removedRoots, filepath.ToSlash(dir))
		}
		dir = filepath.Dir(dir)
	}
	return removedRoots
}

// isArtifactSubtree reports whether rel (slash or OS separator) is an artifact's own
// directory or a level below it: skills/<slug> or agents/<slug> where skills or agents
// sits directly under a provisioning root (.claude/skills/<slug>/references, never
// src/agents/x). A prune removes such a level when empty even if the created-files
// ledger does not list it, since an older version made it without recording it; the
// removal stays non-recursive (RemoveEmptyDir).
func isArtifactSubtree(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i := 1; i+1 < len(parts); i++ {
		if (parts[i] == "skills" || parts[i] == "agents") && configurator.IsRootDir(strings.Join(parts[:i], "/")) {
			return true
		}
	}
	return false
}

// noteRoots appends roots to sink when there is one.
func noteRoots(sink *[]string, roots []string) {
	if sink != nil {
		*sink = append(*sink, roots...)
	}
}

// PruneManaged removes every file in managed from baseDir. Missing files (already
// removed by other means) are not an error. DryRun computes the same return value
// (what would be pruned) without touching disk.
//
// Kind "instructions" (D56) is special-cased: managed files of this kind are a
// shared user-owned file (e.g. .claude/CLAUDE.md), not a Cartographer-only file —
// removing it means stripping the managed block (see removeInstructionsBlock), not
// os.Remove-ing the whole file; the file itself is only deleted if that leaves it
// empty/whitespace-only. Several ManagedFile entries (one per KB) can point at the
// same Path: the block is stripped once per distinct path (idempotent regardless,
// since removeInstructionsBlock no-ops once the block is gone, but the dedup avoids
// redundant I/O).
//
// Factored out of Apply's own prune step (diff.Removed) so `cartographer
// disconnect` can prune the *entire* managed set of a provider — not just the
// subset a fresh manifest diff would flag as removed, since disconnect does not
// (and should not need to) reach the server.
//
// Kind "hook" (D57, extended to codex in D58): besides removing the
// materialized files, the provider-native registration must be stripped too
// (settings.json for claude via removeHookEntries, hooks.json for codex via
// removeCodexHook) — otherwise a removed/pruned hook would keep
// firing from a dangling command that no longer exists on disk. A hook can
// have several ManagedFile entries (hook.json + script(s), same Name): the
// entry is stripped once per distinct hook name, same dedup pattern as the
// instructions block above. No provider parameter is needed — mf.Path already
// encodes which provider materialized it (DestDir gives each provider its own
// hooks directory), see hookProviderFromPath. Apply removes a file dropped from
// a hook that stays in the manifest without this strip (pruneManaged).
func PruneManaged(managed []ManagedFile, baseDir string, dryRun bool) ([]ManagedFile, error) {
	rep, err := PruneManagedReport(managed, baseDir, dryRun)
	return rep.Pruned, err
}

// PruneReport is what PruneManagedReport did: the files pruned and the provisioning
// roots removed because they were created by Cartographer and left empty.
type PruneReport struct {
	Pruned       []ManagedFile
	RemovedRoots []string
	// UnknownRoots (dry run only): recorded roots the prediction could not read, so
	// it cannot say whether the run removes them.
	UnknownRoots []string
}

// PruneManagedReport is PruneManaged with the removed roots: a caller that prints
// what a prune did uses it, so a root never leaves silently.
func PruneManagedReport(managed []ManagedFile, baseDir string, dryRun bool) (PruneReport, error) {
	return PruneManagedReportWith(managed, baseDir, dryRun, nil)
}

// PruneManagedReportWith is PruneManagedReport with the state of a dry-run
// prediction (RootPredictor): a disconnect passes the same predictor to every
// provider so a root two of them share is predicted where the real run removes it,
// and says its MCP config files go too. A real run ignores opts.
func PruneManagedReportWith(managed []ManagedFile, baseDir string, dryRun bool, opts *PredictOptions) (PruneReport, error) {
	if dryRun {
		// The files a dry run reports are the real list; the roots are predicted by name.
		pruned, err := pruneManaged(managed, baseDir, true, nil, nil, nil)
		var o PredictOptions
		if opts != nil {
			o = *opts
		}
		if o.Predictor == nil {
			o.Predictor = NewRootPredictor(baseDir)
		}
		roots, unknown := o.Predictor.Predict(prunedFilesOf(baseDir, o.Provider, pruned, o.Whole, o.ConfigFiles))
		return PruneReport{Pruned: pruned, RemovedRoots: roots, UnknownRoots: unknown}, err
	}
	// A recorded root whose directory is gone (or was replaced) is the user's now.
	_ = configurator.ReconcileCreatedDirs(baseDir)
	var roots []string
	pruned, err := pruneManaged(managed, baseDir, false, nil, nil, &roots)
	return PruneReport{Pruned: pruned, RemovedRoots: roots}, err
}

// pruneManaged is PruneManaged with the hooks that stay installed: a file of a
// hook named in keepHooks leaves with its own entry only, because the hook is
// still in the manifest and its registration must go on firing. The
// registration is stripped when the hook itself is pruned (its name no longer
// in the manifest, or a disconnect, which passes none).
func pruneManaged(managed []ManagedFile, baseDir string, dryRun bool, keepHooks map[string]bool, claudeSettings []string, roots *[]string) ([]ManagedFile, error) {
	if !dryRun {
		if err := adoptCreatedSettings(baseDir, managed); err != nil {
			return nil, err
		}
	}
	pruned := make([]ManagedFile, 0, len(managed))
	// What each shared target (an instructions file, an MCP server, a hook's
	// registration) came to: present with a nil error once removed, with the
	// refusal if it was refused — so a later entry sharing the target is
	// reported as refused too, never as pruned.
	blockResult := make(map[string]error)
	hookResult := make(map[string]error)
	mcpResult := make(map[string]error)
	var refusals []PruneRefusal
	// refused records a symlink refusal against one managed file and reports
	// whether the pass carries on with the next one. The file is left out of
	// the returned list; anything else is a real error and stays fatal.
	refused := func(mf ManagedFile, err error) bool {
		if err != nil && !IsRefusal(err) {
			// Any removal error (EPERM/EACCES, a sharing violation on Windows,
			// a failed registration strip or ledger write, #2218) is the same
			// per-file refusal: the entry stays and the next run retries.
			err = fmt.Errorf("%w: %w", ErrPruneDenied, err)
		}
		if !IsRefusal(err) {
			return false
		}
		refusals = append(refusals, PruneRefusal{File: mf, Err: err})
		return true
	}
	for _, mf := range managed {
		// The lockfile is data, not trust: an entry whose path is not local to
		// baseDir is reported and left alone, whatever its kind, and the rest of
		// the pass carries on.
		if !lockPathLocal(mf.Path) {
			refusals = append(refusals, PruneRefusal{File: mf, Err: fmt.Errorf("%q: %w", mf.Path, ErrUnsafeManagedPath)})
			continue
		}
		fullPath := filepath.Join(baseDir, mf.Path)
		if dryRun {
			// A preview refuses what the real run would: a managed file, or the
			// shared file holding our block or entry, that sits behind a link.
			if err := dryRunPruneCheck(baseDir, mf); err != nil && refused(mf, err) {
				continue
			}
			pruned = append(pruned, mf)
			continue
		}
		if mf.Kind == "instructions" {
			err, seen := blockResult[fullPath]
			if !seen {
				err = removeInstructionsBlock(baseDir, fullPath)
				if err == nil || IsRefusal(err) {
					blockResult[fullPath] = err
				}
				if err == nil {
					noteRoots(roots, pruneEmptyDirs(baseDir, mf.Path))
				}
			}
			if err != nil {
				if refused(mf, err) {
					continue
				}
				return nil, fmt.Errorf("provisioning: prune blocco instructions %s: %w", mf.Path, err)
			}
			pruned = append(pruned, mf)
			continue
		}
		if mf.Kind == "mcp" {
			// Like "instructions": mf.Path is a shared file (the provider's
			// native config), never removed wholesale from here — only the
			// entry/block for this server (removeMCPServer, D69 WP4). A server
			// can have a single ManagedFile (unlike hook/instructions),
			// but the dedup by name stays for consistency with the same pattern.
			// Keyed by name and target file: the same name registered in two
			// config files (a relocated entry) is two removals.
			mcpKey := mf.Name + "\x00" + filepath.ToSlash(mf.Path)
			err, seen := mcpResult[mcpKey]
			if !seen {
				if provider := mcpProviderFromPath(mf.Path); provider != "" {
					err = removeMCPServer(baseDir, mf.Name, provider, filepath.ToSlash(mf.Path), roots)
				}
				if err == nil || IsRefusal(err) {
					mcpResult[mcpKey] = err
				}
			}
			if err != nil {
				if refused(mf, err) {
					continue
				}
				return nil, fmt.Errorf("provisioning: prune mcp %s: %w", mf.Name, err)
			}
			pruned = append(pruned, mf)
			continue
		}
		// A hook's registration goes before its files: a refused registration
		// must leave the script it points at in place.
		if mf.Kind == "hook" && !keepHooks[mf.Name] {
			err, seen := hookResult[mf.Name]
			if !seen {
				err = removeHookRegistration(baseDir, mf, claudeSettings, managed, roots)
				if err == nil || IsRefusal(err) {
					hookResult[mf.Name] = err
				}
			}
			if err != nil {
				if refused(mf, err) {
					continue
				}
				return nil, err
			}
		}
		if err := safewrite.Remove(baseDir, fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			if errors.Is(err, fs.ErrPermission) {
				// EPERM/EACCES (a read-only parent, a macOS privacy-protected
				// folder over SSH, #2178): one file cannot go, the pass does not.
				err = fmt.Errorf("%w: %w", ErrPruneDenied, err)
			}
			if refused(mf, err) {
				continue
			}
			return nil, fmt.Errorf("provisioning: prune %s: %w", mf.Path, err)
		}
		noteRoots(roots, pruneEmptyDirs(baseDir, mf.Path))
		pruned = append(pruned, mf)
	}
	if len(refusals) > 0 {
		return pruned, &PruneRefusedError{Refusals: refusals}
	}
	return pruned, nil
}

// removeHookRegistration strips mf's hook from the provider-native mechanism
// that registered it (settings.json, hooks.json, a plugin, ...). Providers with
// no registration to strip return nil. claudeSettings names the Claude Code
// settings file to strip, nil for both (removeHookEntries).
func removeHookRegistration(baseDir string, mf ManagedFile, claudeSettings []string, managed []ManagedFile, roots *[]string) error {
	var err error
	switch hookProviderFromPath(mf.Path) {
	case "claude":
		if err = removeHookEntries(baseDir, mf.Name, claudeSettings...); err != nil {
			err = fmt.Errorf("provisioning: prune entry settings.json hook %s: %w", mf.Name, err)
		}
	case "codex":
		if err = removeCodexHook(baseDir, mf.Name); err != nil {
			err = fmt.Errorf("provisioning: prune entry hooks.json hook %s: %w", mf.Name, err)
		}
	case "opencode":
		if err = removeOpenCodePlugin(baseDir, mf.Name, managed); err != nil {
			err = fmt.Errorf("provisioning: prune plugin opencode hook %s: %w", mf.Name, err)
		}
	case "antigravity":
		if err = removeAntigravityHook(baseDir, mf.Name, mf.Path, roots); err != nil {
			err = fmt.Errorf("provisioning: prune entry Antigravity hooks.json hook %s: %w", mf.Name, err)
		}
	case "copilot":
		if err = removeCopilotHookAt(baseDir, mf.Name, mf.Path); err != nil {
			err = fmt.Errorf("provisioning: prune Copilot hook file %s: %w", mf.Name, err)
		}
	case "pi":
		if err = removePiHook(baseDir, mf.Name); err != nil {
			err = fmt.Errorf("provisioning: prune Pi extension %s: %w", mf.Name, err)
		}
	case "cline":
		if err = removeClineHookAt(baseDir, mf.Path); err != nil {
			err = fmt.Errorf("provisioning: prune Cline dispatchers of hook %s: %w", mf.Name, err)
		}
	case "crush":
		if err = removeCrushHook(baseDir, mf.Name, mf.Path); err != nil {
			err = fmt.Errorf("provisioning: prune entry Crush hook %s: %w", mf.Name, err)
		}
	case "kiro":
		if err = removeKiroHook(baseDir, mf.Name, roots); err != nil {
			err = fmt.Errorf("provisioning: prune entry Kiro cartographer.json hook %s: %w", mf.Name, err)
		}
	}
	return err
}

// dryRunPruneCheck is the refusal a real prune of mf would meet, without
// changing anything: nil when there is nothing there to change (an absent file,
// an instructions file with no block of ours), which a prune never refuses.
func dryRunPruneCheck(baseDir string, mf ManagedFile) error {
	fullPath := filepath.Join(baseDir, mf.Path)
	if mf.Kind == "instructions" {
		data, err := os.ReadFile(fullPath)
		if err != nil {
			return nil
		}
		if _, outcome := replaceBetweenMarkers(string(data), ""); outcome == blocktext.Absent {
			return nil
		} else if outcome == blocktext.Corrupted {
			return fmt.Errorf("%s: %w", mf.Path, ErrCorruptedBlock)
		}
	} else if _, err := os.Lstat(fullPath); err != nil {
		return nil
	}
	return safewrite.CheckPath(baseDir, fullPath)
}

// PruneRefusal is one managed file PruneManaged left in place because removing
// it, or its registration in a shared config file, would have gone through a
// symlink (ErrSymlinkDestination).
type PruneRefusal struct {
	File ManagedFile
	Err  error
}

// PruneRefusedError is what PruneManaged returns, next to the list of what it
// did prune, when it refused one or more files. The refusal is per file and the
// pass carries on, like a refused write: the caller keeps the refused files in
// its lockfile so that the next run retries, and reports them.
type PruneRefusedError struct {
	Refusals []PruneRefusal
}

func (e *PruneRefusedError) Error() string {
	msgs := make([]string, 0, len(e.Refusals))
	for _, r := range e.Refusals {
		msgs = append(msgs, fmt.Sprintf("%s/%s not removed: %v", r.File.Kind, r.File.Name, r.Err))
	}
	return strings.Join(msgs, "; ")
}

// Unwrap exposes every refusal, so errors.Is(err, ErrSymlinkDestination) holds.
func (e *PruneRefusedError) Unwrap() []error {
	errs := make([]error, 0, len(e.Refusals))
	for _, r := range e.Refusals {
		errs = append(errs, r.Err)
	}
	return errs
}

// principalFile returns the conventional "main" file name of an artifact of the
// given kind, used only to simulate the Written path in DryRun (no file is
// actually read/written). "agent" has no principal file: it materializes to a
// single file directly (see Apply), never through this path.
func principalFile(kind string) string {
	switch kind {
	case "skill":
		return "SKILL.md"
	case "hook":
		return "hook.json"
	default:
		return ""
	}
}

// artifactKinds are the kinds the matrix must cover. A manifest built by a
// newer server may carry a kind absent from this list; DestDir returns "" for
// it, exactly as it does for an unsupported cell. A kind added here needs its
// KindInfo in kindInfos too (TestKindsMatchTheMatrix fails without it, D864).
var artifactKinds = []string{"mcp", "instructions", "agent", "hook", "skill"}

// ManagedDestinationRoots returns the absolute paths, under baseDir, that
// provisioning writes into for this provider: one per artifact kind it
// supports, as destinationMatrix declares them, with the per-artifact name
// segment left off — the directory above it is what an operator links (e.g.
// ~/.claude/skills) and what a symlink would divert. Exported for
// `cartographer doctor`, which checks them without materializing anything (D148).
func ManagedDestinationRoots(provider configurator.Provider, baseDir string) []string {
	seen := map[string]bool{}
	var out []string
	for _, kind := range artifactKinds {
		cell, ok := contract.CellFor(contract.ScopeGlobal, kind, provider)
		if !ok || cell.Unsupported {
			continue
		}
		rel := filepath.Join(cell.Dir...)
		if rel == "" || rel == "." {
			continue
		}
		abs := filepath.Join(baseDir, rel)
		if seen[abs] {
			continue
		}
		seen[abs] = true
		out = append(out, abs)
	}
	sort.Strings(out)
	return out
}

// promptRef is the resolved `prompt_file` reference of the agent for the one
// client that reads it (Kiro); "" for every other client and agent.
//
// translateAgentForProvider adapts an "agent" artifact's content (a Claude Code
// subagent .md, see docs/sync.md §Agents and hooks) for materialization under a
// specific provider (D55). Claude receives the content verbatim (native format).
// OpenCode has its own native subagent format (.config/opencode/agents/<name>.md,
// mode: subagent) which is *not* a superset of Claude's frontmatter: fields like
// `tools` (comma-separated, Claude-specific syntax), `model` (Claude model names)
// and `name` (OpenCode derives the agent name from the filename) are not
// reliably mappable and are dropped rather than guessed. Only `description`
// (required by OpenCode) is carried over.
//
// Parses the source frontmatter (if any) via okf.SplitFrontmatter/ParseFrontmatter,
// extracts description, and emits a minimal OpenCode frontmatter followed by the
// body verbatim. If the source has no frontmatter, the whole content becomes the
// body and description falls back to the agent name.
//
// codex (TOML, D58), kiro (JSON, D195) and antigravity have their own agent
// formats and are dispatched to their translators by the switch below; claude
// takes the source verbatim. Providers whose "agent" cell is unsupported never
// reach here: DestDir returns "" for them, so Apply routes them to Unsupported
// before calling this function.
func translateAgentForProvider(provider configurator.Provider, name string, content []byte, promptRef string) ([]byte, error) {
	// A plugin provider dispatches on its declared agent.format, not on its own
	// id: the format names the built-in whose file layout it reads, and a
	// `providers.<base>` block of the agent is honoured through NativeProvider.
	nativeID := provider
	if v, ok := contract.PluginFor(provider); ok {
		nativeID = v.Base
		switch v.AgentFormat {
		case "opencode":
			provider = configurator.ProviderOpenCode
		case "antigravity":
			provider = configurator.ProviderAntigravity
		case "copilot":
			provider = configurator.ProviderCopilot
		case "cline":
			provider = configurator.ProviderCline
		default: // claude: verbatim
			return content, nil
		}
	}
	switch provider {
	case configurator.ProviderOpenCode:
		// falls through to the OpenCode translation below
	case configurator.ProviderCodex:
		return translateAgentForCodex(name, content)
	case configurator.ProviderAntigravity:
		return translateAgentForAntigravity(name, content)
	case configurator.ProviderCopilot:
		return translateAgentForCopilot(name, content)
	case configurator.ProviderKiro:
		return translateAgentForKiro(name, content, promptRef)
	case configurator.ProviderCline:
		return translateAgentForCline(name, content)
	default:
		return content, nil
	}

	fmRaw, body, hasFM := okf.SplitFrontmatter(string(content))

	description := name
	var native []contract.NativeField
	if hasFM {
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			return nil, fmt.Errorf("provisioning: parse frontmatter agent %s: %w", name, err)
		}
		if v, ok := fm.Get("description"); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				description = s
			}
		}
		if native, err = contract.NativeFieldsFor(fm, nativeID); err != nil {
			return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
		}
	} else {
		body = string(content)
	}
	extra, err := renderNativeYAML(native)
	if err != nil {
		return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
	}

	var sb strings.Builder
	sb.WriteString("---\n")
	sb.WriteString("description: ")
	sb.WriteString(contract.YamlQuoteScalar(description))
	sb.WriteString("\nmode: subagent\n")
	sb.WriteString(extra)
	sb.WriteString("---\n")
	sb.WriteString(body)

	return []byte(sb.String()), nil
}

// translateAgentForAntigravity emits the global Antigravity subagent format.
// The source prompt body and description are preserved; Claude-specific tool
// and model declarations are dropped because their names are not portable.
func translateAgentForAntigravity(name string, content []byte) ([]byte, error) {
	fmRaw, body, hasFM := okf.SplitFrontmatter(string(content))
	description := name
	var native []contract.NativeField
	if hasFM {
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			return nil, fmt.Errorf("provisioning: parse frontmatter agent %s: %w", name, err)
		}
		if v, ok := fm.Get("description"); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				description = s
			}
		}
		if native, err = contract.NativeFieldsFor(fm, configurator.ProviderAntigravity); err != nil {
			return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
		}
	} else {
		body = string(content)
	}
	extra, err := renderNativeYAML(native)
	if err != nil {
		return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
	}

	var sb strings.Builder
	sb.WriteString("---\nname: ")
	sb.WriteString(contract.YamlQuoteScalar(name))
	sb.WriteString("\ndescription: ")
	sb.WriteString(contract.YamlQuoteScalar(description))
	sb.WriteString("\nmainAgent: false\nsubagent: true\n")
	sb.WriteString(extra)
	sb.WriteString("---\n")
	sb.WriteString(body)
	return []byte(sb.String()), nil
}

// translateAgentForCopilot emits ~/.copilot/agents/<name>.agent.md (D676,
// probed on 1.0.94): frontmatter `name` and `description`, then the body.
// Claude-only keys (`tools`, `model`) are not copied — their names are not
// portable, as for the other translators — and the `providers.copilot` entry
// is appended through NativeFieldsFor.
func translateAgentForCopilot(name string, content []byte) ([]byte, error) {
	fmRaw, body, hasFM := okf.SplitFrontmatter(string(content))
	description := name
	var native []contract.NativeField
	if hasFM {
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			return nil, fmt.Errorf("provisioning: parse frontmatter agent %s: %w", name, err)
		}
		if v, ok := fm.Get("description"); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				description = s
			}
		}
		if native, err = contract.NativeFieldsFor(fm, configurator.ProviderCopilot); err != nil {
			return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
		}
	} else {
		body = string(content)
	}
	extra, err := renderNativeYAML(native)
	if err != nil {
		return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
	}

	var sb strings.Builder
	sb.WriteString("---\nname: ")
	sb.WriteString(contract.YamlQuoteScalar(name))
	sb.WriteString("\ndescription: ")
	sb.WriteString(contract.YamlQuoteScalar(description))
	sb.WriteString("\n")
	sb.WriteString(extra)
	sb.WriteString("---\n")
	sb.WriteString(body)
	return []byte(sb.String()), nil
}

// translateAgentForKiro adapts an "agent" artifact's content (a Claude Code
// subagent .md) into Kiro's agent config (D195 — ~/.kiro/agents/<name>.json).
//
// The format is **JSON**, established by generating a config with
// `kiro-cli agent create -f kiro_default` on 2.21.3 and reading what the client
// itself writes: `name`, `description` and `prompt` are the fields that carry
// an agent, and a config holding only those is listed by `kiro-cli agent list`.
// The vendor documentation describes a Markdown form; the shipped client does
// not discover one, which is why this is derived from the client rather than
// from the docs.
//
// `tools` and `model` are dropped, as they are for Codex and Antigravity: their
// names are not portable across clients, and inventing a mapping would hand the
// agent capabilities its author never granted. An agent file without `tools`
// has no tools in Kiro (D300): only the author's `providers.kiro` fields can
// give it some, and kiroToollessAgentWarnings says so on every sync.
func translateAgentForKiro(name string, content []byte, promptRef string) ([]byte, error) {
	fmRaw, body, hasFM := okf.SplitFrontmatter(string(content))
	description := name
	var native []contract.NativeField
	if hasFM {
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			return nil, fmt.Errorf("provisioning: parse frontmatter agent %s: %w", name, err)
		}
		if v, ok := fm.Get("description"); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				description = s
			}
		}
		if native, err = contract.NativeFieldsFor(fm, configurator.ProviderKiro); err != nil {
			return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
		}
	} else {
		// No frontmatter: the whole file is the prompt and the name stands in
		// for the description, the same fallback the other translations use.
		body = string(content)
	}

	// Built member by member so the author's `providers.kiro` fields (D291) land
	// after ours, in their own order, without a round trip through a Go map.
	// promptRef (a `providers.kiro.prompt_file`, resolved by resolvePromptFile)
	// stands in for the body: the file is the one source of the instructions.
	if promptRef != "" {
		body = promptRef
	}
	members := make([]string, 0, 3+len(native))
	for _, kv := range [][2]string{{"name", name}, {"description", description}, {"prompt", body}} {
		k, _ := json.Marshal(kv[0])
		v, err := json.Marshal(kv[1])
		if err != nil {
			return nil, fmt.Errorf("provisioning: encode agent %s for kiro: %w", name, err)
		}
		members = append(members, string(k)+": "+string(v))
	}
	extra, err := renderNativeJSONPairs(native)
	if err != nil {
		return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
	}
	members = append(members, extra...)
	var out bytes.Buffer
	if err := json.Indent(&out, []byte("{"+strings.Join(members, ", ")+"}"), "", "  "); err != nil {
		return nil, fmt.Errorf("provisioning: encode agent %s for kiro: %w", name, err)
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// translateAgentForCodex adapts an "agent" artifact's content (a Claude Code
// subagent .md) into Codex's custom-agent TOML schema (D58 —
// ~/.codex/agents/<name>.toml, see https://developers.openai.com/codex/subagents).
// Codex requires three fields: `name`, `description`, `developer_instructions`.
// `name` is the artifact name (must match the filename per Codex's own docs);
// `description` comes from the Claude frontmatter if present, falling back to
// the agent name (same policy as the OpenCode branch above); `developer_instructions`
// is the Markdown body, verbatim, as a TOML multi-line string. Fields with no
// reliable Codex equivalent — Claude's `tools` syntax, Claude-specific `model`
// names ("sonnet"/"opus"/"haiku" are not valid Codex model identifiers) — are
// dropped rather than guessed, same policy as translateAgentForProvider's
// OpenCode branch.
func translateAgentForCodex(name string, content []byte) ([]byte, error) {
	fmRaw, body, hasFM := okf.SplitFrontmatter(string(content))

	description := name
	var native []contract.NativeField
	if hasFM {
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			return nil, fmt.Errorf("provisioning: parse frontmatter agent %s: %w", name, err)
		}
		if v, ok := fm.Get("description"); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				description = s
			}
		}
		if native, err = contract.NativeFieldsFor(fm, configurator.ProviderCodex); err != nil {
			return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
		}
	} else {
		body = string(content)
	}
	extra, err := renderNativeTOML(native)
	if err != nil {
		return nil, fmt.Errorf("provisioning: agent %s: %w", name, err)
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "name = %s\n", configurator.QuoteTOMLString(name))
	fmt.Fprintf(&sb, "description = %s\n", configurator.QuoteTOMLString(description))
	sb.WriteString("developer_instructions = ")
	sb.WriteString(configurator.QuoteTOMLMultiline(strings.TrimRight(body, "\n")))
	sb.WriteString("\n")
	// The author's `providers.codex` fields (D291): top-level keys after ours, so
	// they cannot fall inside a table.
	sb.WriteString(extra)

	return []byte(sb.String()), nil
}

// resolutionDriftIDs returns the placeholders cited by a (a file-expanded
// kind) that resolve, in this Apply, to something other than what the lock
// recorded when it was last applied (#967); nil when none does. A lock that
// recorded no placeholder state at all (written before D262, or by a
// server-side Apply) knows nothing to compare against, so it never reports
// drift. A file that cannot be read is reported as a warning, never fatal.
func resolutionDriftIDs(a contract.Artifact, opts ApplyOptions, tracker *expansionTracker) []string {
	if !opts.ExpandPlaceholders || a.Kind == "instructions" {
		return nil
	}
	// A gated artifact is compared by the binding it was installed under: it is
	// expanded through its own scope (binding.go), not through the shared table
	// the lock records.
	if _, scope, files, gated := approvalBindingScope(a, opts); gated {
		entries := bindingEntries(scope, files, opts, tracker)
		if contract.PlaceholderBinding(entries) == opts.Lock.InstalledBindings[heldID(a)] {
			return nil
		}
		ids := make([]string, 0, len(entries))
		for id := range entries {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		if len(ids) == 0 {
			ids = []string{"binding"}
		}
		return ids
	}
	if opts.Lock.ResolvedPlaceholders == nil && opts.Lock.UnresolvedPlaceholders == nil {
		return nil
	}
	files := a.Files
	if len(files) == 0 {
		var err error
		if files, err = contract.ReadArtifactFiles(a, opts.BundleFS, opts.KBRoots); err != nil {
			tracker.warnings = append(tracker.warnings, fmt.Sprintf(
				"%s %q: could not read its files to check placeholder resolutions: %v", a.Kind, a.Name, err))
			return nil
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, f := range files {
		for _, id := range okf.Placeholders(string(f.Content)) {
			kind, key, ok := okf.SplitPlaceholderID(id)
			if !ok || seen[id] {
				continue
			}
			if !okf.ValidPlaceholderKey(key) {
				// A key outside the grammar is skipped: the tracker marks it invalid,
				// never unresolved, so comparing it would report drift forever
				// (#2496). Unless an older lock still records a resolution for it:
				// then it is reported once, so the file is rewritten verbatim.
				if _, had := opts.Lock.ResolvedPlaceholders[id]; had {
					seen[id] = true
					out = append(out, id)
				}
				continue
			}
			seen[id] = true
			cur, resolved := tracker.resolve(kind, key, opts)
			if resolved {
				if cur != opts.Lock.ResolvedPlaceholders[id] {
					out = append(out, id)
				}
			} else if _, was := opts.Lock.UnresolvedPlaceholders[id]; !was {
				out = append(out, id)
			}
		}
	}
	return out
}

// ComputeDiffResolved is ComputeDiff plus resolution drift (#967): an artifact
// whose cited placeholders resolve differently from what lock recorded joins
// Updated and the diff is no longer in sync. opts carries what Apply would
// resolve with (Paths, SearchRoots, Placeholders, PathRegistries, KBOrder,
// KBRoots, BundleFS, ExpandPlaceholders); status uses it to agree with sync.
func ComputeDiffResolved(m contract.Manifest, lock Lock, opts ApplyOptions) Diff {
	d := ComputeDiff(m, lock)
	if !opts.ExpandPlaceholders {
		return d
	}
	opts.Lock = lock
	tracker := newExpansionTracker()
	var declaredBy map[string][]string
	tracker.decls, declaredBy, _ = MergePathRegistries(opts.KBOrder, opts.PathRegistries)
	sources := placeholderSources(m, opts)
	ids := make([]string, 0, len(sources))
	for id := range sources {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tracker.preResolve(ids, opts)
	tracker.resolveDeclared(sources, declaredBy, opts)
	opts = opts.withBindingChecks(m, tracker)
	queued := make(map[string]bool, len(d.Added)+len(d.Updated))
	for _, a := range append(append([]contract.Artifact(nil), d.Added...), d.Updated...) {
		queued[a.Kind+"\x00"+a.Name] = true
	}
	for _, a := range m.Artifacts {
		if queued[a.Kind+"\x00"+a.Name] || !artifactAuthorized(a, opts) {
			continue
		}
		if len(resolutionDriftIDs(a, opts, tracker)) > 0 {
			d.Updated = append(d.Updated, a)
			d.InSync = false
		}
	}
	// The instructions block carries no per-artifact resolution list: sync
	// rewrites it when the hash of its client-owned tail (shared section and
	// "Local paths" table) changes, so status asks the same question (#1225).
	for _, a := range instructionsResolutionDrift(m, opts, tracker) {
		if !queued[a.Kind+"\x00"+a.Name] {
			d.Updated = append(d.Updated, a)
			d.InSync = false
		}
	}
	if overrideOnlyDrifts(m, opts) {
		d.InSync = false
	}
	return d
}

// overrideOnlyDrifts is the status side of a block that holds the folder's
// override line and no KB region (or held to hold nothing now): it has no
// artifact to list, so the question is the lock's hash alone, as Apply
// answers it (applyInstructionsGroup). Reported as an un-itemized drift.
func overrideOnlyDrifts(m contract.Manifest, opts ApplyOptions) bool {
	if instructionsDest(opts) == "" {
		return false
	}
	for _, a := range m.Artifacts {
		if a.Kind == "instructions" && artifactAuthorized(a, opts) {
			return false
		}
	}
	if heldSecs, _ := heldInstructions(opts, instructionsDest(opts)); len(heldSecs) > 0 {
		return false
	}
	if opts.FolderOverride == "" {
		return opts.Lock.PathsSectionHash != ""
	}
	return pathsSectionHash(""+"\x00"+cliHashPartOf(cliSentenceFor(opts.Provider))+overrideHashPart(opts.FolderOverride)) != opts.Lock.PathsSectionHash
}

// instructionsResolutionDrift returns the authorized instructions artifacts
// when the paths-section hash Apply would record differs from the lock's: the
// same comparison applyInstructionsGroup makes. tracker must already be
// pre-resolved the way Apply does.
func instructionsResolutionDrift(m contract.Manifest, opts ApplyOptions, tracker *expansionTracker) []contract.Artifact {
	if instructionsDest(opts) == "" {
		return nil
	}
	var signed []contract.Artifact
	var sections []string
	for _, a := range m.Artifacts {
		if a.Kind != "instructions" || !artifactAuthorized(a, opts) {
			continue
		}
		content, err := singleArtifactContent(a, opts)
		if err != nil {
			return nil
		}
		signed = append(signed, a)
		sections = append(sections, string(expandInstructionsText(content, opts, tracker)))
	}
	heldSecs, _ := heldInstructions(opts, instructionsDest(opts))
	for _, name := range sortedHeldNames(heldSecs) {
		sections = append(sections, heldSectionBody(heldSecs[name]))
	}
	// A block that is the override line alone has no artifact to list: see
	// overrideOnlyDrifts.
	if len(signed) == 0 && len(heldSecs) == 0 {
		return nil
	}
	var shared string
	if sharedSectionWanted(sections) {
		shared = SharedOperationalSection(opts.FeedbackMode) + inheritedRegionBullet(opts.Ancestors, signed, heldSecs)
	}
	// The cli sentence is in the hash Apply records, so it is in this one (#1846),
	// and so is the folder's override line.
	cliPart := cliHashPartOf(cliSentenceFor(opts.Provider)) + reachHashPartOf(reachKBsOf(opts)) + overrideHashPart(opts.FolderOverride)
	if pathsSectionHash(shared+"\x00"+buildPathsSection(pathsTableRows(opts, tracker))+cliPart) == opts.Lock.PathsSectionHash {
		return nil
	}
	return signed
}

// expansionRefusal refuses a file expansionAddsGateReason holds.
func expansionRefusal(p string) error {
	return fmt.Errorf("%w: %s would need an approval once its placeholders are expanded; check the paths they resolve to", ErrInvalidArtifactFile, p)
}

// predictExpansionRefusal is expansionRefusal for a dry run, which expands
// nothing it writes: its tracker is thrown away.
func predictExpansionRefusal(a contract.Artifact, opts ApplyOptions) error {
	files := a.Files
	if len(files) == 0 {
		var err error
		if files, err = contract.ReadArtifactFiles(a, opts.BundleFS, opts.KBRoots); err != nil {
			return nil
		}
	}
	o, _ := a.Origin()
	expand := newArtifactExpander(a, files, opts, newExpansionTracker())
	for _, f := range files {
		if expansionAddsGateReason(o.Kind, f.Path, f.Content, expand(f.Content)) {
			return expansionRefusal(f.Path)
		}
	}
	return nil
}

// singleArtifactContent returns the content of a single-file artifact (kind
// "agent"): a.Files[0].Content if populated (remote client via sync_pull),
// otherwise the sole file read via ReadArtifactFiles (local deployment, same
// filesystem). Errors if the artifact does not resolve to exactly one file.
func singleArtifactContent(a contract.Artifact, opts ApplyOptions) ([]byte, error) {
	files := a.Files
	if len(files) == 0 {
		var err error
		files, err = contract.ReadArtifactFiles(a, opts.BundleFS, opts.KBRoots)
		if err != nil {
			return nil, err
		}
	}
	if len(files) != 1 {
		return nil, fmt.Errorf("provisioning: artifact %s/%s: expected 1 file, got %d", a.Kind, a.Name, len(files))
	}
	return files[0].Content, nil
}

// removeEmptyDestDir undoes the directory the caller created for a delivery
// that is refused: os.Remove refuses a non-empty directory, so an earlier
// successful delivery survives untouched.
func removeEmptyDestDir(baseDir, fullDestDir string) {
	_ = safewrite.RemoveEmptyDir(fullDestDir)
	if rel, relErr := filepath.Rel(baseDir, fullDestDir); relErr == nil {
		// Never a root (removeRoots false): what a refused delivery undoes are the
		// levels it made; a root stays, and the ledger removes it with a later prune,
		// which announces it.
		pruneEmptyDirsFrom(baseDir, rel, false)
	}
}

// copyArtifactFiles writes the artifact's files (skill or hook: one or more
// files inside a directory) into the absolute fullDestDir folder. It returns
// the paths relative to opts.BaseDir, the artifact-relative paths written
// executable (recorded in the lockfile, see ManagedFile.ExecutablePaths), the
// hash of what was actually written (after placeholder expansion, D75 WP3, and
// provenance stamping, D138 — this is the materialized hash, never the source
// hash ComputeDiff compares), and a non-fatal warning when the artifact could
// not be stamped. The content source is a.Files if populated (remote client via
// sync_pull, no filesystem shared with the server), otherwise BundleFS/KBRoots
// (local stdio deployment, same filesystem).
func copyArtifactFiles(a contract.Artifact, opts ApplyOptions, fullDestDir string, tracker *expansionTracker, beforeWrite func([]contract.ArtifactFile) error) (relPaths, execPaths []string, materializedHash, warning string, err error) {
	files := a.Files
	if len(files) == 0 {
		var err error
		files, err = contract.ReadArtifactFiles(a, opts.BundleFS, opts.KBRoots)
		if err != nil {
			return nil, nil, "", "", err
		}
	}

	if err := CheckArtifactFilePaths(files); err != nil {
		removeEmptyDestDir(opts.BaseDir, fullDestDir)
		return nil, nil, "", "", fmt.Errorf("provisioning: %w in %s", err, a.Name)
	}

	// Files Cartographer generates on top of the KB's own (SOURCE.env, D316). A collision with a KB file of the same name fails this one
	// artifact — with a warning, before anything is written — and leaves the
	// rest of the sync to complete.
	generated, collision, ok := generatedArtifactFiles(a, opts, files)
	if !ok {
		// The caller created fullDestDir just before this call: remove it
		// again so a refused delivery leaves no empty directory that looks
		// like one. os.Remove refuses a non-empty directory, so an earlier
		// successful delivery survives untouched.
		removeEmptyDestDir(opts.BaseDir, fullDestDir)
		return nil, nil, "", collision, nil
	}
	files = append(append([]contract.ArtifactFile{}, files...), generated...)

	expand := newArtifactExpander(a, files, opts, tracker)
	expanded := make([]contract.ArtifactFile, 0, len(files))
	// Only a skill's principal file carries the provenance block; every other
	// file in the folder is copied untouched (D138).
	stampTarget := ""
	if stampedKinds[a.Kind] {
		stampTarget = principalFile(a.Kind)
	}
	stamped := false
	dstPaths := make([]string, 0, len(files))
	for _, f := range files {
		// Paths can arrive from a remote server via sync_pull: reject
		// absolute paths and traversal outside the artifact's directory.
		local := filepath.FromSlash(f.Path)
		if !filepath.IsLocal(local) {
			return nil, nil, "", "", fmt.Errorf("provisioning: invalid file path %q in %s", f.Path, a.Name)
		}
		content := expand(f.Content)
		// The gate read the source: a path a placeholder expands to must not
		// add what nobody approved.
		if o, _ := a.Origin(); expansionAddsGateReason(o.Kind, f.Path, f.Content, content) {
			removeEmptyDestDir(opts.BaseDir, fullDestDir)
			return nil, nil, "", "", expansionRefusal(f.Path)
		}
		if stampTarget != "" && filepath.ToSlash(f.Path) == stampTarget {
			content = stampArtifact(content, a)
			stamped = true
		}
		// The materialized hash must describe what is on disk, so it records
		// the NORMALIZED mode the write below applies (D139): a hook's
		// hook.json is forced non-executable and its other files executable,
		// so hashing the source flag would report drift on the first check.
		executable := contract.EffectiveExecutable(a.Kind, local, f.Executable)
		expanded = append(expanded, contract.ArtifactFile{Path: f.Path, Content: content, Executable: executable})
		// The same flag, recorded in the lockfile: it is the only way a client
		// whose filesystem has no execute bit can reproduce this hash on the
		// next check (ManagedFile.ExecutablePaths).
		if executable {
			execPaths = append(execPaths, filepath.ToSlash(f.Path))
		}

		// Every destination is checked before the first one is written: a
		// refusal part-way would leave the earlier files rewritten and the
		// later ones unrecorded, so a refused delivery touches nothing.
		dstPath := filepath.Join(fullDestDir, local)
		if err := safewrite.CheckPath(opts.BaseDir, dstPath); err != nil {
			return nil, nil, "", "", err
		}
		dstPaths = append(dstPaths, dstPath)
	}

	if err := beforeWrite(expanded); err != nil {
		return nil, nil, "", "", err
	}

	for i, f := range expanded {
		dstPath := dstPaths[i]
		if err := mkdirAllNoFollow(opts.BaseDir, filepath.Dir(dstPath), 0o755); err != nil {
			return nil, nil, "", "", err
		}
		// A hook's scripts are invoked by path from the registered entry
		// (e.g. ./bootstrap.sh → absolute path in settings.json): without the
		// executable bit the hook fails with "Permission denied" on every SessionStart.
		// The explicit Chmod is needed for files that already exist: WriteFile only
		// applies mode on creation.
		mode := os.FileMode(0o644)
		if f.Executable {
			mode = 0o755
		}
		if err := writeFileNoFollow(dstPath, f.Content, mode); err != nil {
			return nil, nil, "", "", err
		}
		if err := os.Chmod(dstPath, mode); err != nil {
			return nil, nil, "", "", err
		}
		rel, err := filepath.Rel(opts.BaseDir, dstPath)
		if err != nil {
			return nil, nil, "", "", err
		}
		// A written path is reported and recorded, not walked: slash, like the
		// destination it was joined from.
		relPaths = append(relPaths, filepath.ToSlash(rel))
	}

	// A malformed KB artifact must not fail the whole sync: BuildManifest does
	// not require the principal file either.
	if stampTarget != "" && !stamped {
		warning = fmt.Sprintf("%s %q has no %s: materialized without a provenance block", a.Kind, a.Name, stampTarget)
	}

	// The hash of what actually landed on disk (D138), always computed: the
	// caller keeps a.ContentHash as the source hash for ComputeDiff.
	return relPaths, execPaths, contract.HashArtifactFiles(expanded), warning, nil
}

// cliSentenceFor is the cli sentence of the instructions block, "" for a
// provider that reaches Cartographer through MCP. Apply and the status side
// (instructionsResolutionDrift) both ask it, so the hash one records is the
// hash the other compares (#1846).
func cliSentenceFor(p configurator.Provider) string {
	if configurator.UsesCLI(p) {
		return cliProviderSentence(p)
	}
	return ""
}

// cliHashPartOf is what the cli sentence adds to the recorded paths-section
// hash: nothing for a provider without one, so its hash is unchanged.
func cliHashPartOf(sentence string) string {
	if sentence == "" {
		return ""
	}
	return "\x00cli\x00" + sentence
}

// reachKBsOf are the KBs the block of opts names on its reach line: opts.ReachKBs,
// sorted and without repeats, and none for a restricted block (a file git
// tracks, whose KB list the person alone writes): the client already sends none
// there, and this is the belt (AGENTS.md: a reach KB is never named in a
// tracked file's block).
func reachKBsOf(opts ApplyOptions) []string {
	if opts.WithholdLocalPaths || len(opts.WithholdKBs) > 0 || len(opts.ReachKBs) == 0 {
		return nil
	}
	out := slices.Clone(opts.ReachKBs)
	sort.Strings(out)
	return slices.Compact(out)
}

// reachHashPartOf is what the reach line adds to the recorded paths-section
// hash: nothing without reach KBs, so a block that has none keeps its hash.
func reachHashPartOf(reach []string) string {
	if len(reach) == 0 {
		return ""
	}
	return "\x00reach\x00" + contract.ReachSentence(reach, len(reach))
}

// ResolutionHold is one artifact held back because its placeholders resolve
// differently from what its approval bound.
type ResolutionHold struct {
	Artifact contract.Artifact
	Changes  []string
}

// orderArtifacts applies OrderSections' rule to instructions artifacts (Name is
// the KB name for this kind), so the hash order the lock records and the block's
// order agree.
func orderArtifacts(arts []contract.Artifact, ancestors map[string][]string) []contract.Artifact {
	if len(ancestors) == 0 {
		return arts
	}
	secs := make([]InstructionsSection, len(arts))
	by := map[string]contract.Artifact{}
	for i, a := range arts {
		secs[i] = InstructionsSection{Name: a.Name}
		if len(a.Files) > 0 {
			secs[i].Text = string(a.Files[0].Content)
		}
		by[a.Name] = a
	}
	secs = OrderSections(secs, ancestors)
	out := make([]contract.Artifact, len(secs))
	for i, s := range secs {
		out[i] = by[s.Name]
	}
	return out
}

// inheritedRegionBullet is the one sentence the shared operational section gains
// when the block holds the region of a KB beside the region of one it depends
// on (kb-inheritance): the rules of the second yield to the first's, except the
// ones the second locked. Every sharer of a file computes the same text, so the
// merge keeps the first non-empty Shared.
func inheritedRegionBullet(ancestors map[string][]string, signed []contract.Artifact, held map[string]string) string {
	present := map[string]bool{}
	for _, a := range signed {
		present[a.Name] = true
	}
	for name := range held {
		present[name] = true
	}
	for kb, as := range ancestors {
		if !present[kb] {
			continue
		}
		for _, a := range as {
			if present[a] {
				return inheritedRegionSentence
			}
		}
	}
	return ""
}

const inheritedRegionSentence = "- a KB's region follows the regions of the KBs it depends on: where their rules conflict, the later one wins, except a rule its ancestor marked as locked.\n"
