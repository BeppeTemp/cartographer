package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/agents"
	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/jsonorder"
	"github.com/BeppeTemp/cartographer/internal/mcpprobe"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// statusSchema is deliberately versioned: scripts can reject incompatible
// additions while table output remains a human convenience.
const statusSchema = "cartographer.status/v1"

type statusError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Cause   string `json:"cause,omitempty"`
}

type providerStatus struct {
	Name string `json:"name"`
	// Plugin and Base are set for a provider a plugin declares: the plugin and
	// the built-in client it forks (additive, schema unchanged).
	Plugin    string `json:"plugin,omitempty"`
	Base      string `json:"base,omitempty"`
	Installed bool   `json:"installed"`
	// DetectedBy names the heuristic behind Installed (#305): a binary on PATH
	// and a leftover config directory both set Installed, and only this field
	// tells them apart. Empty when the provider was not detected.
	DetectedBy string `json:"detected_by,omitempty"`
	Connected  bool   `json:"connected"`
	// Skipped is why a provider named in the config is left out of this run: its
	// plugin is out of the running version's range, not fetched or modified, so
	// the registry does not know it (#2136). Such a provider is listed with State
	// "skipped", not connected and not judged; additive, empty otherwise.
	Skipped      string `json:"skipped,omitempty"`
	State        string `json:"state"`
	Revision     string `json:"revision,omitempty"`
	LockRevision string `json:"lock_revision,omitempty"`
	Kinds        string `json:"kind_status,omitempty"`
	// Problem is why sync would refuse this provider before projecting it: a
	// bound workspace that is gone, or a provider that cannot be scoped to a
	// workspace. Empty otherwise.
	Problem string `json:"problem,omitempty"`
	// NoAccess lists the bound workspaces this process cannot read (EPERM or
	// EACCES: on macOS a missing Files and Folders grant). The provider is not
	// judged, so it is not real drift; the tray reads this field, never Problem's
	// text (#2216). Additive; empty otherwise.
	NoAccess []string `json:"no_access,omitempty"`
	// ApprovalPending is set when the only difference of a drifting provider is
	// an artifact waiting for `cartographer approve` (#2216). Additive.
	ApprovalPending bool `json:"approval_pending,omitempty"`
	// PendingPrune lists the workspaces whose projection the lock still records
	// although no binding declares it: a prune sync refused (access denied, a file
	// in use, files it could not verify) and retries at the next run. Each names
	// the workspace and the reason; the provider is out of sync until it is gone
	// (#2238). Additive; empty otherwise.
	PendingPrune []pendingPrune `json:"pending_prune,omitempty"`
	// DriftReason names each projection that is out of sync with nothing to
	// list under it: a revision that differs from the lock's, or a projection
	// sync never applied (#2105). Additive; empty when the drift is itemized.
	DriftReason []string `json:"drift_reason,omitempty"`
	// ShadowedInstructions names the provider-owned file that takes precedence
	// over the instructions file Cartographer manages, when one exists (D189).
	// A block written correctly into a file the provider does not read is not
	// installed, so it is excluded from the Kinds count and reported here.
	ShadowedInstructions string `json:"shadowed_instructions,omitempty"`
	// PromptFileIssues are the agents sync holds for their `prompt_file` and
	// the files it names that are missing, in the words sync reports them.
	PromptFileIssues []string `json:"prompt_file_issues,omitempty"`
	// Refused lists the skills and hooks the KB ships with a file path this
	// client refuses: sync installs the rest and skips them, so they are not
	// drift (#2540). Additive; absent when empty.
	Refused []statusRefused `json:"refused,omitempty"`
	// Notes are what the resolver decided for this provider's projections (an
	// artifact skipped for an unmet `env:`/`os:`/`bin:` requirement, an agent installed
	// as a skill), printed as sync prints them. Not in the JSON: no field of the
	// schema carries them yet.
	Notes   []statusProjectionNotes `json:"-"`
	Added   []statusArtifact        `json:"added,omitempty"`
	Updated []statusArtifact        `json:"updated,omitempty"`
	Removed []statusArtifact        `json:"removed,omitempty"`
	// Diverged lists managed artifacts whose files on disk no longer match
	// what was materialized (D139): edited by hand, deleted, or with their
	// managed key/block removed from a shared file. `cartographer sync`
	// restores them.
	Diverged []statusArtifact `json:"diverged,omitempty"`
	// MCPNotReceived lists the MCP descriptors a bound KB ships that this
	// provider does not receive, each with the reason and the fix (additive).
	MCPNotReceived []mcpNotReceivedStatus `json:"mcp_not_received,omitempty"`
	// ServerVersion is the server version this provider's state was
	// materialized against, as recorded in the lockfile (D142). Empty when
	// unknown (a lockfile written before D142). Shown next to the live
	// version so a server change is inspectable without running a sync.
	ServerVersion string `json:"materialized_server_version,omitempty"`
	// HookLimitAcked: connect already showed this provider's SessionHookLimit
	// (D320), so the human status output does not repeat the timer hint for
	// it. Not part of the JSON contract.
	HookLimitAcked bool `json:"-"`
	// BoundKBs and BindingOrigin describe which KBs this provider may receive
	// and whether that was declared or defaulted (D170). Without them the same
	// list of names means two different things and the reader cannot tell.
	BoundKBs      []string `json:"bound_kbs,omitempty"`
	BindingOrigin string   `json:"binding_origin,omitempty"`
	// KBsPending is what the server lists now and the last sync did not apply,
	// for a provider that follows the server (additive); absent when nothing
	// waits. A new KB is not drift until a sync runs.
	KBsPending *kbsPending `json:"kbs_pending,omitempty"`
	// kbChange is the state's record of the last mount change, for the human
	// line of a provider that follows the server; not part of the JSON (the
	// top level carries it).
	kbChange *clientconfig.KBChange
	// ArtifactsOff names the bound KBs with `knowledge_bases.<kb>.artifacts: false`
	// (#1408): their missing skills are a setting, not a failure.
	ArtifactsOff []string `json:"artifacts_off,omitempty"`
	// KBCounts breaks the materialized artifacts down by source KB, read from
	// the lockfile's per-file Source (D170). Empty for a lockfile written
	// before that field existed: unknown, not zero.
	KBCounts map[string]int `json:"kb_counts,omitempty"`
	// Workspaces reports this provider's workspace projections (D193), empty
	// for a provider in the default scope. A workspace-scoped provider's own
	// counts above describe its bundle-only global projection, which is
	// deliberately not the interesting part: the KB artifacts live here.
	Workspaces []workspaceStatus `json:"workspaces,omitempty"`
	// Lineage and LineageUnresolved are workspaceStatus's, for the provider's
	// own KB list (additive).
	Lineage           map[string][]string       `json:"lineage,omitempty"`
	LineageUnresolved []lineageUnresolvedStatus `json:"lineage_unresolved,omitempty"`
	// InstructionsBlocks measures the managed instructions block of each
	// projection that wrote one (D1182): the block is paid on every model call
	// of every session. Informational, never drift.
	InstructionsBlocks []instructionsBlockStatus `json:"instructions_blocks,omitempty"`
}

// onlyWaitingForApproval is true when the provider has pending entries and every
// one of them waits for `cartographer approve` (needs_approval, approval_stale):
// a hook never applied counts as much as one whose approval was revoked, and a
// pending entry of any other kind is real drift that keeps the flag off (#2216).
func onlyWaitingForApproval(lists ...[]statusArtifact) bool {
	n := 0
	for _, l := range lists {
		for _, a := range l {
			if t := statusArtifactTrust(a); t != "needs_approval" && t != "approval_stale" {
				return false
			}
			n++
		}
	}
	return n > 0
}

// pendingPrune is one workspace projection waiting to be removed.
type pendingPrune struct {
	Workspace string `json:"workspace"`
	Reason    string `json:"reason"`
}

// pendingPrunes reads the lock for the workspace projections of provider that
// no binding declares any more: what a refused prune left (#2218) or an unbind
// not yet synced. It only reads: the prune itself is sync's (pruneOrphanProjections),
// and it judges the same cases it skips, so status never lists what sync would drop silently.
func pendingPrunes(lockFile provisioning.LockFile, provider string, declared []syncProjection, clientBaseDir string, held map[string]bool) []pendingPrune {
	wanted := map[string]bool{}
	for _, d := range declared {
		wanted[projectionKey(d)] = true
		if d.WorktreesUnlisted {
			return nil // sync keeps every undeclared projection until a listing succeeds
		}
	}
	var out []pendingPrune
	for _, key := range lockFile.Projections() {
		if key.Global() || key.Provider != provider || wanted[projectionKey(syncProjection{Provider: key.Provider, Workspace: key.Workspace})] || held[key.Workspace] {
			continue
		}
		lock := lockFile.ForProjection(key)
		if _, err := os.Stat(key.Workspace); os.IsNotExist(err) && lock.Worktree {
			continue // a removed linked worktree: sync drops the record silently
		}
		base := provisioning.LockBaseDir(lock, clientBaseDir)
		_, kept, unverifiable := verifiedPrunable(provisioning.WithoutCoOwned(lock.Managed, lockFile.CoOwnedPaths(key)), lock, key.Provider, base)
		reason := "the last sync could not remove it (permission denied or a file in use); the next sync retries"
		switch {
		case unverifiable:
			reason = "files could not be verified (the folder is unreadable); the next sync retries"
		case len(kept) > 0:
			reason = "kept as changed since sync: " + joinCapped(kept, 3)
		}
		out = append(out, pendingPrune{Workspace: key.Workspace, Reason: reason})
	}
	return out
}

// instructionsBlockStatus is the size of one steering file's managed block.
// Tokens are bytes/4, approximate. Largest names up to three KB regions.
type instructionsBlockStatus struct {
	Path         string                     `json:"path"`
	Bytes        int                        `json:"bytes"`
	ApproxTokens int                        `json:"approx_tokens"`
	Threshold    int                        `json:"threshold"`
	Over         bool                       `json:"over"`
	Largest      []provisioning.KBBlockSize `json:"largest,omitempty"`
	// Regions is how many KB regions the block holds; CuratedBytes and
	// SkillsBytes what their curated texts and skill lists weigh in all, and
	// Curated and Skilled the KBs that hold them, largest first. They say which
	// remedy of the size warning applies.
	Regions      int      `json:"regions,omitempty"`
	CuratedBytes int      `json:"curated_bytes,omitempty"`
	SkillsBytes  int      `json:"skills_bytes,omitempty"`
	Curated      []string `json:"curated,omitempty"`
	Skilled      []string `json:"skilled,omitempty"`
	// ReachKBs and ReachBytes are the KBs the block's one reach line stands for
	// and its size: counted apart from Regions, never something to unbind.
	ReachKBs   int `json:"reach_kbs,omitempty"`
	ReachBytes int `json:"reach_bytes,omitempty"`
}

// measureInstructionsFn is indirected for tests: a read under a skipped
// workspace must be provable absent.
var measureInstructionsFn = provisioning.MeasureInstructionsBlock

// underSkipped says whether path is a skipped workspace or lies under one.
func underSkipped(skip map[string]bool, path string) bool {
	if path == "" {
		return false
	}
	for w := range skip {
		if rel, err := filepath.Rel(w, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// snapshotInstructionsBlocks measures, for provider, the block of every
// projection the lockfile records as having written one (the global one and
// each workspace's). A projection that wrote none (a derived binding, D1019, or
// a refused write, D148) has no instructions entry and measures nothing.
// skip names the workspaces whose bound directory the bounded probe reported
// unreadable (#2873): the projections whose workspace is one of them, or under
// one, are left out (a linked worktree's own projection is not), since reading
// their steering file has no time bound and would hold the command (and, in
// sync, the client lock) for good.
func snapshotInstructionsBlocks(lockFile provisioning.LockFile, provider, dir string, skip map[string]bool) []instructionsBlockStatus {
	var out []instructionsBlockStatus
	seen := map[string]bool{}
	for _, proj := range lockFile.Projections() {
		if proj.Provider != provider || underSkipped(skip, proj.Workspace) {
			continue
		}
		lock := lockFile.ForProjection(proj)
		base := provisioning.LockBaseDir(lock, dir)
		for _, mf := range lock.Managed {
			if mf.Kind != "instructions" {
				continue
			}
			path := filepath.Join(base, mf.Path)
			if seen[path] {
				continue
			}
			seen[path] = true
			size := measureInstructionsFn(path)
			if size.Bytes == 0 {
				continue
			}
			largest := size.KBs
			if len(largest) > 3 {
				largest = largest[:3]
			}
			st := instructionsBlockStatus{
				Path: path, Bytes: size.Bytes, ApproxTokens: size.ApproxTokens(),
				Threshold: provisioning.InstructionsBlockWarnBytes, Over: size.Over(), Largest: largest,
				Regions: len(size.KBs), ReachKBs: size.ReachKBs, ReachBytes: size.ReachBytes,
			}
			byCurated := slices.Clone(size.KBs)
			slices.SortStableFunc(byCurated, func(a, b provisioning.KBBlockSize) int { return b.CuratedBytes - a.CuratedBytes })
			bySkills := slices.Clone(size.KBs)
			slices.SortStableFunc(bySkills, func(a, b provisioning.KBBlockSize) int { return b.SkillsBytes - a.SkillsBytes })
			for _, k := range byCurated {
				if k.CuratedBytes > 0 {
					st.Curated = append(st.Curated, k.KB)
				}
			}
			for _, k := range bySkills {
				if k.SkillsBytes > 0 {
					st.Skilled = append(st.Skilled, k.KB)
				}
			}
			for _, k := range size.KBs {
				st.CuratedBytes += k.CuratedBytes
				st.SkillsBytes += k.SkillsBytes
			}
			out = append(out, st)
		}
	}
	return out
}

// workspaceStatus is one workspace projection's state, as `status` reports it.
type workspaceStatus struct {
	Path string   `json:"path"`
	KBs  []string `json:"kbs,omitempty"`
	// State is "ok", "gone" (the bound directory is not there any more),
	// "moved" (its git remote is not the one it was bound to), "no access" (the
	// process cannot read it) or "inactive"
	// (the files are correct but the client will not read them — a Codex
	// project that is not trusted). Each is reported, none is healed: a
	// projection that silently fell back to the global catalogue is the
	// exposure this whole scope exists to prevent.
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// Derived marks a binding that comes from a KB's paths.yaml (D1019);
	// Source says which KBs. "unresolved" is a declared repository with no
	// local clone: its Path is "repo:<key>".
	Derived bool   `json:"derived,omitempty"`
	Source  string `json:"source,omitempty"`
	// Instructions is the mode of a hand-made binding that is not tracked.
	Instructions string `json:"instructions,omitempty"`
	// Lineage names each KB bound by lineage with the KBs it came from;
	// LineageUnresolved the relations of the own KBs the server could not
	// resolve (the same sentence for an absent and an unreadable KB).
	Lineage           map[string][]string       `json:"lineage,omitempty"`
	LineageUnresolved []lineageUnresolvedStatus `json:"lineage_unresolved,omitempty"`
	// Subtree names each KB the folder serves read-only by subtree with the
	// own KBs it was stored under.
	Subtree map[string][]string `json:"subtree,omitempty"`
	// IsolationNotEnforced says an isolated binding is not served by the bridge
	// (its provider keeps the HTTP entry), so the folder gets the provider's
	// whole set; empty otherwise. A warning, never a state.
	IsolationNotEnforced string `json:"isolation_not_enforced,omitempty"`
	// Bind is the `workspace bind` command that rebinds the folder as it is
	// bound, lineage options included (bindCommand); never serialized.
	Bind string `json:"-"`
}

// statusProjectionNotes are the resolver notes of one projection, under the
// label sync prints (`provider` or `provider [workspace]`).
type statusProjectionNotes struct {
	Label    string
	Degraded []provisioning.DegradedNote
	Skipped  []provisioning.SkippedNote
}

// statusRefused is one artifact the client refuses for its own content, with
// the reason and the remedy sync's warning gives (#2540).
type statusRefused struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Source string `json:"source,omitempty"`
	Reason string `json:"reason"`
	Remedy string `json:"remedy"`
}

// withoutRefusedIssues drops the pull issues that name an artifact a provider
// shows as refused (#2540): "<kind>/<name> not installed: ...", with the KB
// prefix a run over several KBs adds.
func withoutRefusedIssues(issues []string, providers []providerStatus) []string {
	return slices.DeleteFunc(slices.Clone(issues), func(is string) bool {
		for _, p := range providers {
			for _, r := range p.Refused {
				id := r.Kind + "/" + r.Name + " not installed: "
				if strings.HasPrefix(is, id) || strings.Contains(is, ": "+id) {
					return true
				}
			}
		}
		return false
	})
}

// approvalCheckOptions is what Apply judges an approval with for one provider:
// the stored hashes and placeholder bindings, and the resolution inputs sync
// resolves with, so a held artifact is reported held by status too.
//
// src is the manifest that carries the resolution inputs (the KBs' placeholder
// vocabularies and path registries): a projected manifest m does not carry
// them, and without them a path a KB declares itself would read as unresolved
// (#2560). m is the manifest whose artifacts are judged.
func approvalCheckOptions(cfg *clientconfig.Config, provider configurator.Provider, src, m contract.Manifest) provisioning.ApplyOptions {
	opts := statusResolveOptions(cfg, string(provider), src)
	opts.ActivePlugins = manifestPlugins(m)
	return provisioning.WithApprovalBindings(m, opts)
}

// resolutionSource is the manifest a provider's approvals are judged with: the
// provider's own, plus the placeholders and path registries of each of its
// projections (a workspace's manifest carries those of its KBs).
func resolutionSource(manifests map[string]contract.Manifest, provider string, projs []syncProjection) contract.Manifest {
	src := manifests[provider]
	src.Placeholders = maps.Clone(src.Placeholders)
	src.PathRegistries = maps.Clone(src.PathRegistries)
	if src.Placeholders == nil {
		src.Placeholders = map[string][]string{}
	}
	if src.PathRegistries == nil {
		src.PathRegistries = map[string]contract.PathRegistry{}
	}
	for _, sp := range projs {
		pm := manifests[projectionKey(sp)]
		maps.Copy(src.Placeholders, pm.Placeholders)
		maps.Copy(src.PathRegistries, pm.PathRegistries)
	}
	return src
}

// authorizedFor says whether an artifact of m installs without waiting for an
// approval, as Apply judges it before it looks at a file path.
func authorizedFor(cfg *clientconfig.Config, provider configurator.Provider, src, m contract.Manifest) func(contract.Artifact) bool {
	opts := approvalCheckOptions(cfg, provider, src, m)
	return func(a contract.Artifact) bool { return provisioning.ArtifactAuthorized(a, opts) }
}

// foreignCheckOptions are the options of the ownership check status makes for
// one projection: what sync passes Apply for the same decision.
func foreignCheckOptions(cfg *clientconfig.Config, provider configurator.Provider, scope contract.Scope, baseDir string, lock provisioning.Lock, coOwned map[string]bool) provisioning.ApplyOptions {
	return provisioning.ApplyOptions{
		Provider: provider, BaseDir: baseDir, Scope: scope, Lock: lock, CoOwnedPaths: coOwned,
		MCPTokenEnv: tokenEnvName(cfg), MCPTokenEnvs: serverTokenEnvs(cfg), MCPReservedNames: cfg.ServerNames(),
	}
}

func snapshotRefused(arts []contract.Artifact) []statusRefused {
	var out []statusRefused
	seen := map[string]bool{}
	for _, a := range arts {
		k := a.Kind + "\x00" + a.Name + "\x00" + a.Source
		if seen[k] {
			continue
		}
		seen[k] = true
		badPath, err := provisioning.RefusedFilePath(a.Files)
		if err == nil {
			continue
		}
		reason, remedy := refusedFileReason(badPath, err)
		out = append(out, statusRefused{Kind: a.Kind, Name: a.Name, Source: a.Source, Reason: reason, Remedy: remedy})
	}
	return out
}

type statusArtifact struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Source string `json:"source,omitempty"`
	Path   string `json:"path,omitempty"`
	Signed bool   `json:"signed,omitempty"`
	Trust  string `json:"trust,omitempty"`
	// HeldReason says why a skill or agent in the catalogue waits for an approval when
	// the reason is not the usual one: its frontmatter is not valid YAML, so the
	// approval gate cannot tell what it declares. Empty otherwise.
	HeldReason string `json:"held_reason,omitempty"`
	// ResolutionChanges lists, as sync prints them ("path:key: old -> new"), the
	// placeholders an approved artifact cites that now resolve differently from
	// the approval; Approve is the command that approves the new resolution. Both
	// are empty unless the artifact is held for that reason (#2560).
	ResolutionChanges []string `json:"resolution_changes,omitempty"`
	Approve           string   `json:"approve,omitempty"`
	// Detail says why a diverged artifact is diverged when the reason alone
	// does not: an "unrunnable" hook names the command and what is wrong with
	// it (D267).
	Detail string `json:"detail,omitempty"`
	// Reach is "needs_network" for an approved MCP descriptor that declares
	// `requires` and whose host did not answer within the quick bound; Needs is
	// the label. Both are additive and empty otherwise.
	Reach string `json:"reach,omitempty"`
	Needs string `json:"needs,omitempty"`
	// HookSettings is the untracked settings file a pending hook registers in
	// when a derived binding receives it (#1300), resolved by sync's own
	// function; empty otherwise. Only the human output reads it.
	HookSettings string `json:"-"`
	// ProjectScope marks a pending hook the sync writes into a workspace, so the
	// hint names the workspace path of its generated plugin. Only the human
	// output reads it.
	ProjectScope bool `json:"-"`
}

// serviceSnapshot is part of the `service status --output json` contract:
// fields may be added, existing ones may not change meaning (D174).
//
// Healthy is a verdict only when HealthChecked is true; otherwise
// HealthSkipReason says why nothing was measured. Running means the init
// system knows the job, which on darwin is not proof of a live process —
// Lifecycle is the field to read for the observable state.
type serviceSnapshot struct {
	Installed        bool   `json:"installed"`
	Running          bool   `json:"running"`
	Healthy          bool   `json:"healthy"`
	HTTPAddr         string `json:"http_addr,omitempty"`
	Lifecycle        string `json:"lifecycle,omitempty"`
	HealthChecked    bool   `json:"health_checked"`
	HealthSkipReason string `json:"health_skip_reason,omitempty"`
	// UIURL is additive (D227): present only when the service is installed
	// in HTTP mode with the embedded UI enabled.
	UIURL string `json:"ui_url,omitempty"`
	// ForeignListener is additive (#1998): true when the probe ran and a
	// program that is not a Cartographer server answers on http_addr, so
	// healthy is false because the port is taken, not because nothing listens.
	ForeignListener bool `json:"foreign_listener,omitempty"`
}

// newServiceSnapshot projects a service.Status onto the JSON contract. One
// constructor, so the two call sites cannot drift on a newly added field.
func newServiceSnapshot(st service.Status) *serviceSnapshot {
	return &serviceSnapshot{
		Installed:        st.Installed,
		Running:          st.Running,
		Healthy:          st.Healthy,
		HTTPAddr:         st.HTTPAddr,
		Lifecycle:        string(st.Lifecycle),
		HealthChecked:    st.HealthChecked,
		HealthSkipReason: st.HealthSkipReason,
		UIURL:            st.UIURL,
		ForeignListener:  st.ForeignListener,
	}
}

// statusSnapshot has no renderer-specific fields and is the single remote
// read used by status and the bare `cartographer` screen. Provider states are explicit so one
// server failure cannot turn into several conflicting error messages.
type statusSnapshot struct {
	Schema    string `json:"schema_version"`
	ServerURL string `json:"server_url,omitempty"`
	Client    string `json:"client_version"`
	Server    string `json:"server_version,omitempty"`
	// BuildSkew is true when the local native service reports this client's
	// version but another build of it (additive; State is version_skew when the sync is otherwise in_sync).
	BuildSkew bool     `json:"build_skew,omitempty"`
	Reachable bool     `json:"reachable"`
	Ready     *bool    `json:"ready,omitempty"`
	KBs       []string `json:"kbs,omitempty"`
	// Issues are the artifacts the server left out of the catalogue and why
	// (sync_pull issues, #1775); they are not drift: the artifact stays out.
	Issues []string `json:"issues,omitempty"`
	// CatalogueWarnings are manifest issues about an artifact that IS in the
	// catalogue and that status does not show as held: an agent whose
	// frontmatter is not valid YAML but whose content is approved or installed.
	// The text is the manifest issue, raw.
	CatalogueWarnings []string         `json:"catalogue_warnings,omitempty"`
	Providers         []providerStatus `json:"providers"`
	// PendingApprovals lists once each the artifacts waiting for `cartographer
	// approve`, across providers and workspace projections (additive; each
	// provider keeps its own approval_pending and per-artifact trust).
	PendingApprovals []pendingApproval `json:"pending_approvals,omitempty"`
	// Plugins lists the configured plugins (additive, schema unchanged); absent
	// when none is configured.
	Plugins []pluginStatus `json:"plugins,omitempty"`
	// LastChange is what the last sync that changed derived bindings or lineage
	// added and removed (additive); absent when nothing was recorded.
	LastChange *clientconfig.DerivedChange `json:"last_change,omitempty"`
	// KBChange is what the last sync that changed the mounted KBs added and
	// removed (additive); absent when nothing was recorded.
	KBChange *clientconfig.KBChange `json:"kb_change,omitempty"`
	// NewTreeKBs are the KBs added below a mounted tree since it was last
	// listed (additive, information only); absent when there are none.
	NewTreeKBs []treeAddition `json:"new_tree_kbs,omitempty"`
	// KBsNotReceived are the mounted KBs no agent on this machine receives
	// (additive, information only); notReceived is the line printed for them.
	KBsNotReceived []string `json:"kbs_not_received,omitempty"`
	notReceived    string
	// PendingDerived are the repositories a KB declares that wait for
	// `workspace accept` (additive); absent when none.
	PendingDerived []pendingDerivedStatus `json:"pending_derived,omitempty"`
	Artifacts      int                    `json:"artifact_count"`
	State          string                 `json:"state"`
	Error          *statusError           `json:"error,omitempty"`
	Service        *serviceSnapshot       `json:"service,omitempty"`
	// MountMode is the topology the server is serving right now, and
	// ConfiguredMountMode the one this client's MCP entries were written
	// against (D187). When they differ the entries are for the wrong endpoint
	// shape: status reports it, and does not heal it — the fix is an explicit
	// `cartographer reconnect`, the same answer D142 gives to a server-version
	// change.
	MountMode           string `json:"mount_mode,omitempty"`
	ConfiguredMountMode string `json:"configured_mount_mode,omitempty"`
	// Update is set only when a newer release than this client is known
	// (D254), read from the update cache alone: status adds no network call.
	Update *updateSnapshot `json:"update,omitempty"`
	// ServerLatest is the newer release a remote server reports about itself
	// in /health (D254). Loopback servers are this machine's own binary,
	// already covered by Update.
	ServerLatest string `json:"server_latest_version,omitempty"`
	// SkippedKBs are the KBs the server was told to serve and did not mount,
	// with the reason (#1963). Informational: it never changes State.
	SkippedKBs []client.SkippedKB `json:"skipped_kbs,omitempty"`
	// UnresolvedPlaceholders are the placeholder keys the last sync could not
	// resolve on this machine, read from the lockfile (D262). Additive and
	// omitted when empty; informational like Update — it never changes State,
	// because an unresolved key is left verbatim, not a failed sync.
	UnresolvedPlaceholders []placeholderRow `json:"unresolved_placeholders,omitempty"`
	// PushLag lists, per KB, the commits the server could not push (additive,
	// omitted when empty): "KB kb-a: 3 commits not pushed, <remedy>". It never
	// changes State: the server is up and the commits are safe locally.
	PushLag []string `json:"push_lag,omitempty"`
	// SurveyorFailing lists, per KB, the failing Surveyor (additive, omitted
	// when empty). Like PushLag it never changes State.
	SurveyorFailing []string `json:"surveyor_failing,omitempty"`
	// Servers is one entry per server, only when the client follows two or
	// more (additive); the fields above are then the first answering one's,
	// and kbs, skipped_kbs and push_lag those of all.
	Servers []statusServer `json:"servers,omitempty"`
}

// statusServer is one of several servers. KBs carry the merged names.
type statusServer struct {
	Name                string             `json:"name"`
	URL                 string             `json:"url"`
	Version             string             `json:"server_version,omitempty"`
	Reachable           bool               `json:"reachable"`
	KBs                 []string           `json:"kbs,omitempty"`
	MountMode           string             `json:"mount_mode,omitempty"`
	ConfiguredMountMode string             `json:"configured_mount_mode,omitempty"`
	SkippedKBs          []client.SkippedKB `json:"skipped_kbs,omitempty"`
	PushLag             []string           `json:"push_lag,omitempty"`
	SurveyorFailing     []string           `json:"surveyor_failing,omitempty"`
	ServerLatest        string             `json:"server_latest_version,omitempty"`
	Error               *statusError       `json:"error,omitempty"`
}

// snapshotFleet is what each server of the fleet answered.
func snapshotFleet(f *serverFleet) []statusServer {
	var out []statusServer
	for _, s := range f.servers {
		srv := statusServer{Name: s.view.ServerName, URL: clientconfig.PublicURL(s.view.ServerURL), ConfiguredMountMode: s.cached.ServerMountMode}
		// A cached name, for a server that did not answer.
		for _, kb := range f.perServer[srv.Name] {
			srv.KBs = append(srv.KBs, f.merged(srv.Name, kb))
		}
		if err := s.answer.healthErr; err != nil {
			e := classifyNetworkError(srv.URL, err)
			var held holdError
			if errors.As(err, &held) || errors.Is(err, errUnlisted) {
				e = statusError{Code: "held", Message: s.why, Cause: err.Error()}
				srv.Reachable = true
			}
			srv.Error = &e
			out = append(out, srv)
			continue
		}
		srv.Reachable = true
		if h := s.answer.facts.health; h != nil {
			// Printed raw: a control character would reach the terminal.
			if !hasControlRune(h.Version) {
				srv.Version = h.Version
			}
			if !isLoopbackURL(srv.URL) && !hasControlRune(h.LatestVersion) {
				srv.ServerLatest = h.LatestVersion
			}
			if h.Routed() {
				srv.MountMode = "routed"
			}
			srv.SkippedKBs = h.SkippedKBs
			for _, kb := range *h.KBs {
				if kb.Push != nil {
					srv.PushLag = append(srv.PushLag, pushLagLine(f.merged(srv.Name, kb.Name), *kb.Push))
				}
				if kb.Surveyor.Failing() {
					srv.SurveyorFailing = append(srv.SurveyorFailing, surveyorFailingLine(f.merged(srv.Name, kb.Name), *kb.Surveyor))
				}
			}
		}
		out = append(out, srv)
	}
	return out
}

// firstHealth is the /health of the first server that answered.
func (f *serverFleet) firstHealth() *client.Health {
	for _, s := range f.servers {
		if s.answer.healthErr == nil && s.answer.facts.health != nil {
			return s.answer.facts.health
		}
	}
	return &client.Health{}
}

func serverVersions(servers []statusServer) (out []string) {
	for _, s := range servers {
		out = append(out, s.Version)
	}
	return out
}

// heldKeys are the names held marks, sorted.
func heldKeys(held map[string]bool) []string {
	var out []string
	for name, ok := range held {
		if ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// snapshotFleetEntries is snapshotStaleBridge and snapshotMissingMCP over
// several servers: the entries judged are the ones sync would write.
func snapshotFleetEntries(f *serverFleet, provider, dir string) []statusArtifact {
	entries, err := f.entries([]string{provider})
	if err != nil {
		return nil // sync says it
	}
	// The bridge entry is the first server's only.
	first := f.servers[0]
	out := snapshotStaleBridge(first.view, provider, dir, first.answer.routedPath)
	for _, s := range f.servers {
		if s.answer.healthErr == nil && slices.ContainsFunc(entries[provider], func(e mcpEntry) bool { return e.Name == s.view.ServerName }) {
			// No mounted list: the entries above already follow the bindings.
			out = append(out, snapshotMissingMCP(s.view, provider, dir, s.answer.routedPath, nil)...)
		}
	}
	return out
}

// snapshotUnresolvedPlaceholders reads the lockfile's unresolved keys. A
// lockfile that cannot be read reports none here: the snapshot's own lockfile
// read is where that error surfaces.
func snapshotUnresolvedPlaceholders(dir string) []placeholderRow {
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		return nil
	}
	var ignored []string
	if cfg, err := clientconfig.Load(dir); err == nil {
		ignored = cfg.IgnoredPaths
	}
	return unresolvedRows(lf, ignored)
}

// updateSnapshot is the `update` object of the status contract. Additive.
type updateSnapshot struct {
	Latest  string `json:"latest"`
	Kind    string `json:"kind"`
	Channel string `json:"channel"`
	Command string `json:"command,omitempty"`
}

// snapshotUpdate projects the cached update answer onto the snapshot.
func snapshotUpdate() *updateSnapshot {
	res, ch := cachedUpdate()
	if !res.Available {
		return nil
	}
	return &updateSnapshot{Latest: res.Latest, Kind: res.Kind, Channel: string(ch), Command: ch.UpgradeCommand(res.Latest)}
}

// startingStatusCode is the status.error.code of a server that answers but is
// still loading its KBs: reachable, not ready, never "could not reach".
const startingStatusCode = "starting"

func classifyNetworkError(endpoint string, err error) statusError {
	code := "request_failed"
	var remote *client.RemoteError
	if errors.As(err, &remote) && remote.Code == client.CodeStarting {
		return statusError{Code: startingStatusCode, Message: "the server is starting and loading its KBs; retry shortly", Cause: err.Error()}
	}
	if errors.Is(err, client.ErrUnauthorized) {
		code = "unauthorized"
	} else {
		var dnsErr *net.DNSError
		var opErr *net.OpError
		switch {
		case errors.As(err, &dnsErr):
			code = "dns_failed"
		case errors.As(err, &opErr):
			code = "unreachable"
		}
	}
	action := "check the configured URL"
	if isLoopbackURL(endpoint) {
		action = "check `cartographer service status`"
	}
	if client.IsPlainHTTP(err) {
		return statusError{Code: code, Message: fmt.Sprintf("%s answered in plain HTTP: the server speaks HTTP, not HTTPS, on that port; use the http:// URL", endpoint), Cause: err.Error()}
	}
	if isSlowErr(err) {
		return statusError{Code: code, Message: fmt.Sprintf("%s accepted the request but did not answer in time; the server is up, look at its log for a KB whose git remote is slow", endpoint), Cause: err.Error()}
	}
	return statusError{Code: code, Message: fmt.Sprintf("could not reach %s; %s", endpoint, action), Cause: err.Error()}
}

// classifyManifestError classifies a failure of the manifest pull made after
// /health answered. The server is reachable, so "could not reach" would be the
// wrong sentence: a signature that does not match the pins, a rejected token and
// any other failed sync_pull each get their own code and say what to look at.
// A dial-level failure (the server went away between the two calls) still reads
// as a network error.
func classifyManifestError(endpoint string, err error) statusError {
	var remote *client.RemoteError
	asRemote := errors.As(err, &remote)
	switch {
	case errors.Is(err, provisioning.ErrSignature):
		return statusError{Code: "signature_failed", Message: "the server answered but its manifest does not verify against the pinned signing keys: fix or remove the pin with `cartographer connect --pin-key / --unpin-key <kb>` (knowledge_bases.<kb>.signing_keys in .cartographer.yaml)", Cause: err.Error()}
	case errors.Is(err, client.ErrUnauthorized) || (asRemote && (remote.Code == client.CodeUnauthorized || remote.HTTPStatus == http.StatusForbidden)):
		return statusError{Code: "unauthorized", Message: "the server answered but rejected the request for the manifest: check the bearer token and its scopes", Cause: err.Error()}
	}
	var dnsErr *net.DNSError
	var opErr *net.OpError
	if errors.As(err, &dnsErr) || errors.As(err, &opErr) || (asRemote && (remote.Code == client.CodeUnreachable || remote.Code == client.CodeDNSFailed)) {
		return classifyNetworkError(endpoint, err)
	}
	return statusError{Code: "pull_failed", Message: "the server answered but sync_pull failed: " + err.Error(), Cause: err.Error()}
}

func outputFlag(args []string) (string, []string, error) {
	output := "table"
	remaining := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--output" && i+1 < len(args) {
			output, i = args[i+1], i+1
			continue
		}
		if strings.HasPrefix(args[i], "--output=") {
			output = strings.TrimPrefix(args[i], "--output=")
			continue
		}
		remaining = append(remaining, args[i])
	}
	if output != "table" && output != "json" {
		return "", nil, fmt.Errorf("invalid --output %q (want table|json)", output)
	}
	return output, remaining, nil
}

func snapshotForConfig(dir string, cfg *clientconfig.Config, includeService bool) statusSnapshot {
	// With several servers the facts, the merged KB names and the holds come
	// from the sync's own fleet, on a copy of cfg: status saves nothing.
	several := len(cfg.ServerNames()) > 1
	var fleet *serverFleet
	var facts serverFactsResult
	var fleetErr error
	if several {
		view := *cfg
		var targets []string
		for _, p := range providerStatuses(withMergedKnown(cfg)) {
			if p.Connected {
				targets = append(targets, p.Name)
			}
		}
		fleet, facts, fleetErr = syncFleetFacts(io.Discard, io.Discard, &view, dir, targets, true)
		if fleetErr == nil {
			cfg = &view
		} else {
			cfg = withMergedKnown(cfg)
		}
	}
	s := statusSnapshot{Schema: statusSchema, Client: version, State: "in_sync", Providers: providerStatuses(cfg), ServerURL: cfg.ServerURL, Update: snapshotUpdate(), Plugins: snapshotPlugins(cfg), LastChange: lastChangeStillBound(cfg, cfg.Derived().LastChange), KBChange: cfg.KBChange, PendingDerived: snapshotPendingDerived(cfg)}
	if includeService && isLoopbackURL(cfg.ServerURL) {
		if st, err := statusServiceFn(); err == nil {
			s.Service = newServiceSnapshot(st)
		}
		s.NewTreeKBs = treeAdditions()
	}
	var health *client.Health
	var err error
	if several {
		if fleet != nil {
			s.Servers = snapshotFleet(fleet)
		}
		if err = fleetErr; err == nil {
			health = fleet.firstHealth()
		}
	} else {
		health, err = statusHealthFn(cfg)
	}
	if err != nil {
		s.State = "unavailable"
		e := classifyNetworkError(cfg.ServerURL, err)
		s.Error = &e
		if e.Code == startingStatusCode {
			notReady := false
			s.Reachable, s.Ready = true, &notReady
		}
		for i := range s.Providers {
			if s.Providers[i].Connected {
				s.Providers[i].State = "unknown"
			}
		}
		return s
	}
	// The versions are printed raw by status and by bare cartographer: a
	// control character in them would reach the terminal.
	if hasControlRune(health.Version) || hasControlRune(health.LatestVersion) {
		s.State = "unavailable"
		bad := health.Version
		if hasControlRune(health.LatestVersion) {
			bad = health.LatestVersion
		}
		s.Error = &statusError{Code: "invalid_health", Message: fmt.Sprintf("the server advertised a version with control characters (%q): refused", bad)}
		return s
	}
	if health.KBs != nil {
		for _, kb := range *health.KBs {
			if hasControlRune(kb.Name) {
				s.State = "unavailable"
				s.Error = &statusError{Code: "invalid_health", Message: fmt.Sprintf("the server advertised a KB name with control characters (%q): refused", kb.Name)}
				return s
			}
		}
	}
	s.Reachable, s.Server, s.Ready = true, health.Version, health.Ready
	if health.LatestVersion != "" && !isLoopbackURL(cfg.ServerURL) {
		s.ServerLatest = health.LatestVersion
	}
	s.SkippedKBs = health.SkippedKBs
	if health.Routed() {
		s.MountMode = "routed"
	}
	s.ConfiguredMountMode = cfg.ServerMountMode
	if health.KBs != nil {
		for _, kb := range *health.KBs {
			s.KBs = append(s.KBs, kb.Name)
			if kb.Push != nil {
				s.PushLag = append(s.PushLag, pushLagLine(kb.Name, *kb.Push))
			}
			if kb.Surveyor.Failing() {
				s.SurveyorFailing = append(s.SurveyorFailing, surveyorFailingLine(kb.Name, *kb.Surveyor))
			}
		}
	}
	// What sync would pull is what the server lists now: a KB the last sync knew
	// that the server no longer lists is not pulled (a stale selection would turn
	// the whole status unavailable), and it stays in the lock, so it reads as
	// drift until a sync removes it. A KB the server could not mount is held by
	// sync, not removed: its lock entries and its region of the block stay, so the
	// projections are judged as sync applied them, or it would read as drift for as
	// long as it is down. knownBefore keeps the last sync's list for the pending
	// report.
	knownBefore := cfg.KnownKBs
	// lockHeld are the held KBs under every name their lock entries may have.
	var lockHeld []string
	if several {
		s.KBs, knownBefore = cfg.KnownKBs, fleet.previous
		lockHeld = heldNames(fleet.lockHeld(facts.held))
		s.SkippedKBs, s.PushLag, s.SurveyorFailing = nil, nil, nil
		for _, srv := range s.Servers {
			s.SkippedKBs = append(s.SkippedKBs, srv.SkippedKBs...)
			s.PushLag = append(s.PushLag, srv.PushLag...)
			s.SurveyorFailing = append(s.SurveyorFailing, srv.SurveyorFailing...)
		}
		s.KBsNotReceived = kbsNotReceived(cfg, s.KBs)
		s.notReceived = notReceivedLine(cfg, s.KBsNotReceived)
	}
	if health.KBs != nil && !several {
		var connected []string
		for i := range s.Providers {
			if s.Providers[i].Connected {
				connected = append(connected, s.Providers[i].Name)
			}
		}
		cfg.HeldKBs = heldNames(heldKBs(cfg.KnownKBs, s.KBs, health.SkippedKBs, declaredTransversal(cfg, connected)))
		cfg.KnownKBs = slices.DeleteFunc(slices.Clone(cfg.KnownKBs), func(kb string) bool { return !slices.Contains(s.KBs, kb) })
		defer func() { cfg.HeldKBs, cfg.KnownKBs = nil, knownBefore }()
		lockHeld = cfg.HeldKBs
		// Against what the server lists, not the last sync's list: a KB
		// mounted since is one no named binding receives either.
		s.KBsNotReceived = kbsNotReceived(cfg, s.KBs)
		s.notReceived = notReceivedLine(cfg, s.KBsNotReceived)
	}
	routedPath := ""
	if health.Routed() {
		routedPath = health.RoutedPath
	}
	connectedProviders := make([]string, 0, len(s.Providers))
	for i := range s.Providers {
		if s.Providers[i].Connected {
			connectedProviders = append(connectedProviders, s.Providers[i].Name)
		}
	}
	// D193: every provider is judged projection by projection, built in ONE
	// call exactly as sync builds them (a bundle-only projection gets the bundle
	// depending on what the whole run pulls, so splitting the call would make
	// status disagree with sync). A workspace-scoped provider has the
	// bundle-only global projection plus one per bound workspace; a default one
	// has the single global projection.
	provProjections := map[string][]syncProjection{}
	projectionErr := map[string]error{}
	var allProjs []syncProjection
	for _, name := range connectedProviders {
		ps, perr := projectionsFor(cfg, name, dir)
		if perr == nil {
			// As sync: the folders' KBs are judged too.
			var waiting []providerFailure
			served := cachedKBs(cfg)
			if several {
				_, waiting = fleet.holdAmbiguous([]string{name}, ps, nil)
				served = fleet.perServer
			}
			if _, waiting = holdBare(cfg, served, []string{name}, ps, waiting); len(waiting) > 0 {
				perr = waiting[0].Err
			}
		}
		if perr != nil {
			projectionErr[name] = perr
			continue
		}
		provProjections[name] = ps
		allProjs = append(allProjs, ps...)
	}
	var manifests map[string]contract.Manifest
	var rels map[string]contract.Relations
	switch {
	case several:
		// As sync: a KB that cannot be pulled costs the providers bound to it,
		// not the report.
		var failed []kbPullFailure
		manifests, failed, rels, err = buildProjectionManifests(syncStreams{}, cfg, allProjs, true, nil)
		if err == nil && len(failed) > 0 {
			var causes []string
			for _, f := range failed {
				causes = append(causes, f.Err.Error())
			}
			var unbuilt []string
			_, allProjs, unbuilt = dropUnbuiltProviders(connectedProviders, allProjs, manifests)
			for _, name := range unbuilt {
				projectionErr[name] = errors.New(strings.Join(causes, "; "))
			}
		}
	case len(allProjs) > 0 || len(connectedProviders) == 0:
		manifests, rels, err = statusManifestsFn(cfg, allProjs)
	}
	if err != nil {
		s.State = "unavailable"
		e := classifyManifestError(cfg.ServerURL, err)
		s.Error = &e
		for i := range s.Providers {
			if s.Providers[i].Connected {
				s.Providers[i].State = "unknown"
			}
		}
		return s
	}
	s.Issues, s.CatalogueWarnings = statusIssues(manifests, nil)
	// The count keeps its meaning: distinct artifacts per provider, summed. An
	// artifact in two workspaces of one provider is one artifact.
	for _, name := range connectedProviders {
		distinct := map[string]bool{}
		for _, sp := range provProjections[name] {
			for _, a := range manifests[projectionKey(sp)].Artifacts {
				distinct[a.Kind+"\x00"+a.Name] = true
			}
		}
		s.Artifacts += len(distinct)
	}
	// The same resolver sync runs, over the same projections: a requirement
	// that flipped there must flip here, or the drift would be permanent.
	resolved := resolveProjectionSet(allProjs, manifests, contract.ProjectOptions{Machine: provisioning.LocalMachine()})
	lockFile, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		s.State = "error"
		s.Error = &statusError{Code: "lockfile_failed", Message: "could not read local sync state", Cause: err.Error()}
		return s
	}
	for i := range s.Providers {
		if !s.Providers[i].Connected {
			continue
		}
		p := &s.Providers[i]
		var pm contract.Manifest
		var d provisioning.Diff
		var wsDiverged []provisioning.DriftFinding
		var reasons []string
		if perr := projectionErr[p.Name]; perr != nil {
			// Sync would refuse this provider (a bound workspace is gone, or
			// the provider cannot be scoped to a workspace): not in sync, and
			// the cause belongs on the card.
			p.State = "drift"
			p.Problem = perr.Error()
			s.State = "drift"
			continue
		}
		if w := unreadableProjection(provProjections[p.Name]); w != nil {
			// Sync skips this workspace and exits 3: not in sync, and the
			// cause (with its hint) belongs on the card, not as drift with
			// no reason (#2105, #2135).
			p.State = "drift"
			p.Problem = fmt.Sprintf("workspace %s: %s", w.Workspace, w.Unreadable)
			for _, u := range provProjections[p.Name] {
				if u.Unreadable != "" {
					p.NoAccess = append(p.NoAccess, u.Workspace)
				}
			}
			s.State = "drift"
			continue
		}
		if cfg.WorkspaceScope(p.Name) == clientconfig.ScopeWorkspace {
			pm, d, wsDiverged, reasons = workspaceProviderDiffHeld(cfg, fleet, lockHeld, provProjections[p.Name], manifests, resolved, lockFile, dir)
		} else {
			if r, ok := resolved[p.Name]; ok {
				pm = r.Manifest
			} else {
				pm, _ = provisioning.ProjectManifest(manifests[p.Name], configurator.Provider(p.Name), contract.ScopeGlobal, contract.ProjectOptions{Machine: provisioning.LocalMachine()})
			}
			// The hold applies to a provider that follows the server, as in sync.
			var heldHere []string
			if _, explicit := cfg.BoundKBs(p.Name); !explicit {
				heldHere = lockHeld
			}
			heldHere = heldKeys(fleet.inherited(stringSet(heldHere), lockFile.ForProvider(p.Name), manifests[p.Name].Artifacts))
			diffLock := statusLock(lockFile.ForProvider(p.Name), cfg, pm, stringSet(heldHere))
			ro := statusResolveOptions(cfg, p.Name, manifests[p.Name])
			// The held regions of the block are judged where sync carries them.
			ro.BaseDir, ro.HeldKBs = provisioning.LockBaseDir(lockFile.ForProvider(p.Name), dir), heldWithInstructions(lockFile.ForProvider(p.Name), heldHere)
			d = provisioning.ComputeDiffResolved(pm, diffLock, ro)
			d = provisioning.SetAsideRefused(d, pm.Revision == diffLock.AppliedRevision, authorizedFor(cfg, configurator.Provider(p.Name), manifests[p.Name], pm))
			d = provisioning.SetAsideForeign(d, pm.Revision == diffLock.AppliedRevision, authorizedFor(cfg, configurator.Provider(p.Name), manifests[p.Name], pm), foreignCheckOptions(cfg, configurator.Provider(p.Name), contract.ScopeGlobal, provisioning.LockBaseDir(lockFile.ForProvider(p.Name), dir), diffLock, nil))
			if r := unitemizedDrift("", pm, diffLock, d); r != "" {
				reasons = append(reasons, r)
			}
		}
		p.MCPNotReceived = snapshotMCPNotReceived(provProjections[p.Name], manifests, cfg.ApprovedMCPHashes(), dir)
		p.Revision = pm.Revision
		p.LockRevision = lockFile.ForProvider(p.Name).AppliedRevision
		if shadowing, _, ok := configurator.ShadowedInstructions(
			configurator.Provider(p.Name),
			provisioning.LockBaseDir(lockFile.ForProvider(p.Name), dir),
		); ok {
			p.ShadowedInstructions = shadowing
		}
		p.Kinds = formatKindStatus(pm, lockFile.ForProvider(p.Name), p.ShadowedInstructions != "",
			provisioning.SessionHookLimit(configurator.Provider(p.Name)))
		if p.ShadowedInstructions == "" {
			p.InstructionsBlocks = snapshotInstructionsBlocks(lockFile, p.Name, dir, nil)
		}

		// On-disk verification (D139): the manifest↔lockfile comparison says
		// nothing about what is actually on disk, so an artifact edited or
		// deleted locally used to report in-sync.
		lock := lockFile.ForProvider(p.Name)
		p.ServerVersion = lock.ServerVersion
		p.HookLimitAcked = lock.SessionHookLimitAcked
		bound, explicit := cfg.BoundKBs(p.Name)
		p.BoundKBs = bound
		for _, kb := range bound {
			if !cfg.KBArtifacts(kb) {
				p.ArtifactsOff = append(p.ArtifactsOff, kb)
			}
		}
		p.BindingOrigin = "default"
		if cfg.FollowsServer(p.Name) {
			p.BindingOrigin = "all"
		}
		if !explicit {
			p.kbChange = cfg.KBChange
			if health.KBs != nil {
				// A held KB is down, not gone: sync would keep it, so it is not pending.
				p.KBsPending = pendingKBs(s.KBs, slices.DeleteFunc(slices.Clone(knownBefore), func(kb string) bool { return slices.Contains(cfg.HeldKBs, kb) }))
			}
		}
		if explicit {
			p.BindingOrigin = "explicit"
			p.Lineage = providerLineage(cfg, p.Name)
			own, _ := cfg.BoundOwnKBs(p.Name)
			p.LineageUnresolved = storedUnresolved(cfg, own)
		}
		var unpulled []string
		if several {
			unpulled = lockHeld
		}
		reasons = append(reasons, lineageDrift(cfg, p.Name, rels, unpulled)...)
		p.KBCounts = countBySource(lock)
		p.LineageUnresolved = markProjected(p.LineageUnresolved, p.KBCounts)
		for i := range p.Workspaces {
			wl := lockFile.Workspaces[p.Workspaces[i].Path].Providers[p.Name]
			p.Workspaces[i].LineageUnresolved = markProjected(p.Workspaces[i].LineageUnresolved, countBySource(wl))
		}
		p.Diverged = snapshotDiverged(append(provisioning.VerifyManaged(lock, configurator.Provider(p.Name), provisioning.LockBaseDir(lock, dir)), wsDiverged...))
		if several {
			p.Diverged = append(p.Diverged, snapshotFleetEntries(fleet, p.Name, dir)...)
		} else {
			p.Diverged = append(p.Diverged, snapshotStaleBridge(cfg, p.Name, dir, routedPath)...)
			p.Diverged = append(p.Diverged, snapshotMissingMCP(cfg, p.Name, dir, routedPath, withRetainedKBs(s.KBs, cfg.HeldKBs))...)
		}
		for _, sp := range provProjections[p.Name] {
			p.PromptFileIssues = append(p.PromptFileIssues, provisioning.AgentPromptFileIssues(manifests[projectionKey(sp)], provisioning.ApplyOptions{
				Provider: configurator.Provider(sp.Provider), BaseDir: sp.BaseDir, Scope: sp.Scope,
				ApprovedMCP: cfg.ApprovedMCPHashes(), ActivePlugins: manifestPlugins(manifests[projectionKey(sp)]),
			})...)
		}
		p.PendingPrune = pendingPrunes(lockFile, p.Name, provProjections[p.Name], dir, cfg.HeldDerivedPaths())
		p.Refused = snapshotRefused(d.Refused)
		for _, sp := range provProjections[p.Name] {
			if degraded, skipped := provisioning.ReportNotes(resolved[projectionKey(sp)].Notes); len(degraded)+len(skipped) > 0 {
				p.Notes = append(p.Notes, statusProjectionNotes{Label: sp.Label(), Degraded: degraded, Skipped: skipped})
			}
		}
		for _, h := range d.Foreign {
			p.Refused = append(p.Refused, statusRefused{Kind: h.Artifact.Kind, Name: h.Artifact.Name, Source: h.Artifact.Source, Reason: h.Reason, Remedy: h.Remedy})
		}
		src := resolutionSource(manifests, p.Name, provProjections[p.Name])
		held := heldArtifacts(pm, src, d, cfg, configurator.Provider(p.Name))
		if d.InSync && len(p.Diverged) == 0 && len(held) == 0 && len(p.PendingPrune) == 0 && len(reasons) == 0 {
			p.State = "in_sync"
			continue
		}
		p.State = "drift"
		p.DriftReason = reasons
		bindOpts := approvalCheckOptions(cfg, configurator.Provider(p.Name), src, pm)
		p.Added, p.Updated, p.Removed = snapshotArtifactsBound(d.Added, cfg, bindOpts), snapshotArtifactsBound(d.Updated, cfg, bindOpts), snapshotRemoved(d.Removed)
		p.Updated = append(p.Updated, snapshotArtifactsBound(held, cfg, bindOpts)...)
		p.ApprovalPending = onlyWaitingForApproval(p.Added, p.Updated) && len(p.Removed) == 0 && len(p.Diverged) == 0 && len(reasons) == 0 && len(p.PendingPrune) == 0
		tagHookSettings(p.Added, provProjections[p.Name], manifests)
		tagHookSettings(p.Updated, provProjections[p.Name], manifests)
		tagProjectScope(p.Added, provProjections[p.Name], manifests)
		tagProjectScope(p.Updated, provProjections[p.Name], manifests)
		s.State = "drift"
	}
	s.PendingApprovals = pendingApprovals(s.Providers)
	// Now that the providers say which agents they show as held.
	s.Issues, s.CatalogueWarnings = statusIssues(manifests, s.Providers)
	// A refused skill or hook is named by its provider's refused line, with the
	// same reason and remedy: the pull issue behind it is not repeated here.
	s.Issues = withoutRefusedIssues(s.Issues, s.Providers)
	for _, v := range append([]string{s.Server}, serverVersions(s.Servers)...) {
		if v != "" && s.Client != "" && s.Client != "dev" && v != "dev" && s.Client != v && s.State == "in_sync" {
			s.State = "version_skew"
		}
	}
	// Same version, another build: only the local service can be judged, since
	// a remote server of this release is legitimately another binary. Whatever
	// the sync state: a client in permanent drift would never show it (#2177);
	// the state becomes version_skew only when nothing else is wrong.
	if s.Client != "" && s.Client != "dev" && s.Client == s.Server &&
		s.Service != nil && s.Service.Installed && !buildid.Same(health.Build, buildid.Self()) {
		s.BuildSkew = true
		if s.State == "in_sync" {
			s.State = "version_skew"
		}
	}
	// The providers are judged with a server's KBs held; the report as a whole
	// still says that a server could not be asked.
	if several && len(fleet.unreachable()) > 0 {
		s.State = "unavailable"
	}
	return s
}

// statusLock is the lock a projection is judged against: without the entries
// of a plugin that cannot be read (splitHeldPlugins), which sync carries
// forward untouched, and with the revision those entries explain (the manifest
// lacks the plugin's artifacts while the recorded revision has them) taken
// from the manifest, so only a material difference is drift.
func statusLock(lock provisioning.Lock, cfg *clientconfig.Config, pm contract.Manifest, heldKB map[string]bool) provisioning.Lock {
	rest, held := splitHeldPlugins(lock, heldPlugins(cfg))
	rest, heldKBEntries := splitHeldKBs(rest, heldKB)
	held = append(held, heldKBEntries...)
	if len(held) > 0 {
		rest.AppliedRevision = pm.Revision
	}
	return rest
}

// statusResolveOptions is what sync resolves placeholders with for one
// provider (materializeForProviders), so status reports the same resolution
// drift sync would rewrite (#967). The manifest is the unfiltered one: the
// filtered copy does not carry the placeholder lists and registries.
func statusResolveOptions(cfg *clientconfig.Config, provider string, m contract.Manifest) provisioning.ApplyOptions {
	return provisioning.ApplyOptions{
		Provider:           configurator.Provider(provider),
		ExpandPlaceholders: true,
		SearchRoots:        cfg.ScanRoots(),
		Paths:              cfg.Paths,
		Placeholders:       m.Placeholders,
		PathRegistries:     m.PathRegistries,
		FeedbackMode:       m.FeedbackMode,
		KBOrder:            kbOrderForProviders(cfg, []string{provider})[provider],
		// What Apply judges an approval with, so status holds back what sync holds.
		ApprovedMCP:   cfg.ApprovedMCPHashes(),
		ActivePlugins: manifestPlugins(m),
		Ancestors:     m.Ancestors,
	}
}

// workspaceProviderDiff judges a workspace-scoped provider the way sync applies
// it (D193): the global projection against the bundle only, each workspace
// against its own manifest and lock. It returns the global manifest (for the
// revision and the kind counts), one merged Diff, the on-disk findings of
// the workspace locks, and the reason of each projection that is out of sync
// with nothing itemized (the header shows only the global revisions, #2105).
func workspaceProviderDiff(cfg *clientconfig.Config, ps []syncProjection, manifests map[string]contract.Manifest, resolved map[string]contract.ProjectionResult, lockFile provisioning.LockFile, dir string) (contract.Manifest, provisioning.Diff, []provisioning.DriftFinding, []string) {
	return workspaceProviderDiffHeld(cfg, nil, cfg.HeldKBs, ps, manifests, resolved, lockFile, dir)
}

// workspaceProviderDiffHeld is workspaceProviderDiff with the holds of a sync
// over several servers; fleet is nil with one.
func workspaceProviderDiffHeld(cfg *clientconfig.Config, fleet *serverFleet, held []string, ps []syncProjection, manifests map[string]contract.Manifest, resolved map[string]contract.ProjectionResult, lockFile provisioning.LockFile, dir string) (contract.Manifest, provisioning.Diff, []provisioning.DriftFinding, []string) {
	var global contract.Manifest
	merged := provisioning.Diff{InSync: true}
	var diverged []provisioning.DriftFinding
	var reasons []string
	for _, sp := range ps {
		provider := configurator.Provider(sp.Provider)
		lock := lockFile.ForProjection(sp.Key())
		diffLock := lock
		if sp.Derived {
			// Judge a derived projection the way sync applies it (D1019): what
			// it deliberately leaves alone is neither pending nor drift, and
			// the lock entries held out of its diff are not "removed".
			if len(sp.SkipKinds) > 0 {
				kept := diffLock.Managed
				diffLock.Managed = nil
				for _, mf := range kept {
					if !slices.Contains(sp.SkipKinds, mf.Kind) {
						diffLock.Managed = append(diffLock.Managed, mf)
					}
				}
			}
		}
		r, ok := resolved[projectionKey(sp)]
		if !ok {
			// Not resolved with the rest (a caller judging one projection alone).
			r = resolveProjectionSet([]syncProjection{sp}, manifests, contract.ProjectOptions{Machine: provisioning.LocalMachine()})[projectionKey(sp)]
		}
		pm := r.Manifest
		// The transversal KBs sync holds for a failed mount stay in the
		// bundle-only projection as sync carried them: no drift while held.
		var heldHere []string
		if sp.BundleOnly {
			heldHere = fleet.spellings(cfg.HeldTransversalKBs(sp.Provider))
		} else if sp.Scope != contract.ScopeGlobal {
			// A folder keeps the held KBs it carries, as sync does.
			heldHere = fleet.spellings(sp.heldCarried(held))
		}
		heldHere = heldKeys(fleet.inherited(stringSet(heldHere), lock, manifests[projectionKey(sp)].Artifacts))
		diffLock = statusLock(diffLock, cfg, pm, stringSet(heldHere))
		ro := statusResolveOptions(cfg, sp.Provider, manifests[projectionKey(sp)])
		if len(heldHere) > 0 {
			ro.BaseDir, ro.HeldKBs = provisioning.LockBaseDir(lock, dir), heldWithInstructions(lock, heldHere)
			// A folder's held region is in the file the lock records, not in
			// the provider's global one: name it, as sync does.
			for _, mf := range lock.Managed {
				if kb, ok := strings.CutPrefix(mf.Source, "kb:"); ok && sp.Scope == contract.ScopeProject && mf.Kind == "instructions" && slices.Contains(heldHere, kb) {
					ro.HeldBlockPaths = append(ro.HeldBlockPaths, mf.Path)
				}
			}
		}
		// The same answer sync gave the projection, or the paths-section hash
		// status recomputes would differ from the recorded one for good (#1897).
		ro.WithholdLocalPaths = withholdLocalPaths(sp)
		ro.FolderOverride = folderOverride(sp)
		ro.ReachKBs = sp.reachKBs()
		if lineageInstructionsWithheld(sp) {
			ro.WithholdKBs = sp.lineageKBs()
		}
		d := provisioning.ComputeDiffResolved(pm, diffLock, ro)
		d = provisioning.SetAsideRefused(d, pm.Revision == diffLock.AppliedRevision, authorizedFor(cfg, provider, manifests[projectionKey(sp)], pm))
		d = provisioning.SetAsideForeign(d, pm.Revision == diffLock.AppliedRevision, authorizedFor(cfg, provider, manifests[projectionKey(sp)], pm), foreignCheckOptions(cfg, provider, sp.Scope, sp.BaseDir, diffLock, lockFile.CoOwnedPaths(sp.Key())))
		merged.Refused = append(merged.Refused, d.Refused...)
		merged.Foreign = append(merged.Foreign, d.Foreign...)
		merged.Added = append(merged.Added, d.Added...)
		merged.Updated = append(merged.Updated, d.Updated...)
		merged.Removed = append(merged.Removed, d.Removed...)
		merged.InSync = merged.InSync && d.InSync
		if r := unitemizedDrift(sp.Workspace, pm, diffLock, d); r != "" {
			reasons = append(reasons, r)
		}
		if sp.Workspace == "" {
			global = pm
			continue
		}
		diverged = append(diverged, provisioning.VerifyManaged(lock, provider, provisioning.LockBaseDir(lock, dir))...)
	}
	return global, merged, diverged, reasons
}

// unitemizedDrift says why one projection is out of sync when the diff lists
// nothing under it: ComputeDiff sets InSync=false on a revision mismatch alone,
// and a workspace projection's revision is not the one the header prints.
// workspace is "" for the global projection. "" when the projection is in sync
// or its difference is itemized.
func unitemizedDrift(workspace string, m contract.Manifest, lock provisioning.Lock, d provisioning.Diff) string {
	if d.InSync || len(d.Added)+len(d.Updated)+len(d.Removed) > 0 {
		return ""
	}
	who := "global projection"
	if workspace != "" {
		who = "workspace " + workspace
	}
	if lock.AppliedRevision == "" {
		return fmt.Sprintf("%s: never applied (manifest %s)", who, m.Revision)
	}
	return fmt.Sprintf("%s: manifest %s, lock %s", who, m.Revision, lock.AppliedRevision)
}

// snapshotStaleBridge reports the provider's bridge entry when its command is
// not the one sync would write now (a moved or removed binary): the MCP entry
// is not in the lockfile, so VerifyManaged cannot see it. Sync rewrites it.
func snapshotStaleBridge(cfg *clientconfig.Config, provider, dir, routedPath string) []statusArtifact {
	if !cfg.UsesBridge(provider, routedPath) {
		return nil
	}
	claudeDirs, _ := claudeConfigDirs(dir, cfg)
	var out []statusArtifact
	for _, st := range staleBridgeEntries(provider, []mcpEntry{{Name: cfg.ServerName, Bridge: true}}, dir, claudeDirs) {
		detail := fmt.Sprintf("the bridge command is %s, sync would write %s", st.Have, st.Want)
		if st.Missing {
			detail = fmt.Sprintf("the bridge command %s does not exist, sync would write %s", st.Have, st.Want)
		}
		out = append(out, statusArtifact{Kind: "mcp", Name: st.Name, Path: st.Path, Trust: provisioning.DriftModified, Detail: detail})
	}
	return out
}

// snapshotMissingMCP reports the provider's Cartographer MCP entry when a file
// sync writes it to no longer holds it (removed by hand, or a write the client
// raced away): the entry is not in the lockfile, so VerifyManaged cannot see
// it. Only the routed endpoint's single entry named after the server is judged:
// per-KB entries (no routed endpoint) and a provider bound to no mounted KB,
// which sync leaves without an entry, are not. A file that is not JSON or is
// behind a symlink is skipped, as sync would refuse it (D148). Read-only.
func snapshotMissingMCP(cfg *clientconfig.Config, provider, dir, routedPath string, mounted []string) []statusArtifact {
	d, ok := configurator.Lookup(configurator.Provider(provider))
	if !ok || routedPath == "" || skipsMCPEntry(provider) || (d.MCPConfigPath == "" && d.MCPConfigGlob == "") {
		return nil
	}
	if bound, explicit := cfg.BoundKBs(provider); explicit && !cfg.UsesBridge(provider, routedPath) &&
		(len(bound) == 0 || (len(mounted) > 0 && len(routedBinding(mounted, bound)) == 0)) {
		return nil
	}
	claudeDirs, _ := claudeConfigDirs(dir, cfg)
	var out []statusArtifact
	for _, base := range providerBaseDirs(provider, dir, claudeDirs) {
		for _, fp := range d.MCPFiles(base) {
			if safewrite.CheckPath(base, fp) != nil {
				continue
			}
			data, err := os.ReadFile(fp)
			if err != nil && !os.IsNotExist(err) {
				continue
			}
			if err == nil && mcpEntryPresent(d, data, cfg.ServerName) {
				continue
			}
			if err == nil && d.MCPFormat != configurator.FormatTOMLBlock && !json.Valid(data) {
				continue
			}
			why := "the MCP entry is not in this file"
			if err != nil {
				why = "the file does not exist"
			}
			out = append(out, statusArtifact{Kind: "mcp", Name: cfg.ServerName, Path: fp, Trust: provisioning.DriftMissing,
				Detail: why + ": run `cartographer sync` to write it"})
		}
	}
	return out
}

// mcpEntryPresent reports whether a provider's config file declares the server
// entry name, in either format; unparsable content counts as absent.
func mcpEntryPresent(d configurator.Descriptor, data []byte, name string) bool {
	if d.MCPFormat == configurator.FormatTOMLBlock {
		_, found := configurator.CodexMCPTable(string(data), name)
		return found
	}
	body, _ := jsonorder.StripBOM(data)
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return false
	}
	_, found := configurator.MCPServerEntry(root, d.Provider, name)
	return found
}

// snapshotDiverged renders the healable on-disk findings (D139). "unknown"
// findings — a lockfile written before materialized hashes existed — are not
// drift and are left out.
func snapshotDiverged(findings []provisioning.DriftFinding) []statusArtifact {
	var out []statusArtifact
	for _, f := range findings {
		if !f.Healable() {
			continue
		}
		out = append(out, statusArtifact{Kind: f.Kind, Name: f.Name, Path: f.Path, Trust: f.Reason, Detail: f.Detail})
	}
	return out
}

// tagProjectScope marks the pending hooks that a project-scope projection
// (a bound or a derived workspace) receives: the very projections sync applies,
// so the hint names the workspace path of the generated plugin.
func tagProjectScope(arts []statusArtifact, ps []syncProjection, manifests map[string]contract.Manifest) {
	for i, a := range arts {
		if a.Kind != "hook" {
			continue
		}
		for _, sp := range ps {
			if sp.Scope != contract.ScopeProject {
				continue
			}
			for _, m := range manifests[projectionKey(sp)].Artifacts {
				if m.Kind == "hook" && m.Name == a.Name {
					arts[i].ProjectScope = true
				}
			}
		}
	}
}

// tagHookSettings records on each pending hook the settings file the sync
// registers it in: the HookSettingsRel of the derived projection that receives
// it, the very field sync applies with (#1300). A hook no derived projection
// receives keeps the provider's own registration file.
func tagHookSettings(arts []statusArtifact, ps []syncProjection, manifests map[string]contract.Manifest) {
	for i, a := range arts {
		if a.Kind != "hook" {
			continue
		}
		for _, sp := range ps {
			if sp.HookSettingsRel == "" {
				continue
			}
			for _, m := range manifests[projectionKey(sp)].Artifacts {
				if m.Kind == "hook" && m.Name == a.Name {
					arts[i].HookSettings = sp.HookSettingsRel
				}
			}
		}
	}
}

func snapshotArtifacts(artifacts []contract.Artifact, cfg *clientconfig.Config) []statusArtifact {
	out := make([]statusArtifact, len(artifacts))
	for i, a := range artifacts {
		// A skill derived from an agent is approved as the agent: its approval
		// is bound to the agent's hash, not to the derived one.
		o, _ := a.Origin()
		trust := "needs_approval"
		if a.BuiltIn {
			trust = "built_in"
		} else if contract.IsPluginSource(a.Source) {
			// Gated by the plugin's own approval, never a per-artifact one.
			trust = "plugin"
		} else if provisioning.ArtifactRequiresApproval(o, provisioning.ApplyOptions{}) {
			// A signature never installs an MCP descriptor, a hook or an
			// executable file (D906, D1141): only the hash-bound approval does,
			// so it is checked before Signed.
			source := strings.TrimPrefix(a.Source, "kb:")
			if _, approval, ok := cfg.ApprovalFor(source, provisioning.ApprovalName(o)); ok {
				if provisioning.StoredApprovalStands(o, approval.ContentHash, approval.ApprovalHash) {
					trust = "approved"
				} else {
					trust = "approval_stale"
				}
			}
		} else if a.Signed {
			trust = "verified"
		} else if strings.HasPrefix(a.Source, "kb:") {
			// Unsigned but installed (D906): there is no trust switch.
			trust = "trusted"
		}
		out[i] = statusArtifact{Kind: a.Kind, Name: a.Name, Source: a.Source, Signed: a.Signed, Trust: trust}
		if trust == "needs_approval" || trust == "approval_stale" {
			out[i].HeldReason = provisioning.ApprovalReason(o, o.Files)
		}
	}
	markNeedsNetwork(out, artifacts)
	return out
}

// snapshotArtifactsBound is snapshotArtifacts for artifacts judged with the
// binding checks of opts: one whose approval stands by hash but whose
// placeholders resolve differently from the approved ones is held by sync, so
// it is shown as an approval gone stale, with the changes and the command sync
// prints (#2560).
func snapshotArtifactsBound(artifacts []contract.Artifact, cfg *clientconfig.Config, opts provisioning.ApplyOptions) []statusArtifact {
	out := snapshotArtifacts(artifacts, cfg)
	for i, a := range artifacts {
		changes := provisioning.BindingChanges(a, opts)
		if changes == nil {
			continue
		}
		out[i].Trust = "approval_stale"
		out[i].ResolutionChanges = changes
		if plugin := provisioning.PluginName(a.Source); plugin != "" {
			out[i].Approve = pluginApproveHint(plugin)
		} else {
			_, kb, _ := strings.Cut(a.Source, ":") // a held artifact is a KB's: a plugin is handled above
			out[i].Approve = approveHint(a.Kind, a.Name, kb)
		}
	}
	return out
}

// statusDial is the seam for the quick reachability check of `requires`.
var statusDial = mcpprobe.Dial

// markNeedsNetwork sets Reach and Needs on the approved MCP descriptors that
// declare a network and whose host does not answer, with one parallel bounded
// dial for all of them (never 15 s each). Nothing is dialed when none declares one.
func markNeedsNetwork(out []statusArtifact, artifacts []contract.Artifact) {
	var idx []int
	var urls, labels []string
	for i, a := range artifacts {
		if a.Kind != "mcp" || out[i].Trust != "approved" {
			continue
		}
		files, err := contract.ReadArtifactFiles(a, nil, nil)
		if err != nil || len(files) != 1 {
			continue
		}
		spec, err := contract.ParseMCPServerSpec(a.Name, files[0].Content)
		if err != nil || spec.Requires == "" {
			continue
		}
		idx, urls, labels = append(idx, i), append(urls, spec.URL), append(labels, spec.Requires)
	}
	if len(idx) == 0 {
		return
	}
	for j, blocked := range mcpprobe.BlockedAll(context.Background(), urls, mcpprobe.ReachTimeout, statusDial) {
		if blocked {
			out[idx[j]].Reach, out[idx[j]].Needs = "needs_network", labels[j]
		}
	}
}

// kbAgentIssuePrefix is the manifest-issue prefix for a KB's agent, and false
// for anything else: an agent of the bundle or of a plugin has no KB whose
// sync_pull could report an issue about it.
func kbAgentIssuePrefix(kind, source, name string) (string, bool) {
	kbName, ok := strings.CutPrefix(source, "kb:")
	if !ok || kind != "agent" {
		return "", false
	}
	return contract.AgentFrontmatterIssuePrefix(kbName, name), true
}

// statusIssues splits the manifest issues for status. An issue about an agent
// the snapshot shows as held (HeldReason) is dropped: the agent is listed with
// its reason, so naming it again would repeat it. An issue about an agent that
// is in a manifest but not shown held (approved, or installed and in sync, or
// carried by no provider's diff) goes to inCatalogue: the agent is in the
// catalogue, so "not in the catalogue" would be false, but the broken
// frontmatter must not vanish from status. Every other issue is leftOut. sync
// keeps every line, which is about the content and true there.
func statusIssues(manifests map[string]contract.Manifest, shown []providerStatus) (leftOut, inCatalogue []string) {
	var held []string
	for _, p := range shown {
		for _, a := range append(append([]statusArtifact(nil), p.Added...), p.Updated...) {
			if a.HeldReason != "" {
				if prefix, ok := kbAgentIssuePrefix(a.Kind, a.Source, a.Name); ok {
					held = append(held, prefix)
				}
			}
		}
	}
	var listed []string
	for _, m := range manifests {
		for _, a := range m.Artifacts {
			if prefix, ok := kbAgentIssuePrefix(a.Kind, a.Source, a.Name); ok {
				listed = append(listed, prefix)
			}
		}
	}
	has := func(prefixes []string, text string) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(text, p) })
	}
	out := make(map[string]contract.Manifest, len(manifests))
	in := make(map[string]contract.Manifest, len(manifests))
	for k, m := range manifests {
		var outIssues, inIssues []contract.KBIssue
		for _, is := range m.KBIssues {
			switch {
			case has(held, is.Text):
			case has(listed, is.Text):
				inIssues = append(inIssues, is)
			default:
				outIssues = append(outIssues, is)
			}
		}
		mo, mi := m, m
		mo.KBIssues, mi.KBIssues = outIssues, inIssues
		out[k], in[k] = mo, mi
	}
	return manifestIssues(out), manifestIssues(in)
}

// heldArtifacts are the artifacts of m that wait for an approval without being
// in the diff: installed earlier (before D1141) and unchanged on the server, so
// ComputeDiff calls them in sync while Apply holds them and reports them pending.
func heldArtifacts(m, src contract.Manifest, d provisioning.Diff, cfg *clientconfig.Config, provider configurator.Provider) []contract.Artifact {
	inDiff := map[string]bool{}
	for _, a := range append(append([]contract.Artifact(nil), d.Added...), d.Updated...) {
		inDiff[a.Kind+"\x00"+a.Name] = true
	}
	opts := approvalCheckOptions(cfg, provider, src, m)
	var out []contract.Artifact
	for _, a := range m.Artifacts {
		// An MCP descriptor is judged by its own approval flow, except when its
		// approval stands by hash and its placeholders moved: sync holds it then.
		if a.Kind == "instructions" || inDiff[a.Kind+"\x00"+a.Name] {
			continue
		}
		if a.Kind == "mcp" {
			if provisioning.BindingChanges(a, opts) == nil {
				continue
			}
		} else if provisioning.ArtifactAuthorized(a, opts) {
			continue
		}
		out = append(out, a)
	}
	return out
}

func snapshotRemoved(files []provisioning.ManagedFile) []statusArtifact {
	out := make([]statusArtifact, len(files))
	for i, f := range files {
		out[i] = statusArtifact{Kind: f.Kind, Name: f.Name, Path: f.Path}
	}
	return out
}

func providerStatuses(cfg *clientconfig.Config) []providerStatus {
	connected := map[string]bool{}
	if cfg != nil {
		for _, p := range cfg.Agents {
			connected[p] = true
		}
	}
	detected := agents.Detect()
	out := make([]providerStatus, len(detected))
	for i, a := range detected {
		state := "not_connected"
		if connected[string(a.Provider)] {
			state = "unknown"
		}
		out[i] = providerStatus{Name: string(a.Provider), Installed: a.Installed, DetectedBy: string(a.DetectedBy), Connected: connected[string(a.Provider)], State: state, Plugin: a.Plugin, Base: string(a.Base)}
		if cfg != nil && connected[string(a.Provider)] {
			base, err := clientconfig.TargetDir()
			if err == nil {
				out[i].Workspaces = workspaceStatuses(cfg, string(a.Provider), base)
			}
		}
	}
	return append(out, skippedProviders(cfg, detected)...)
}

// skippedProviders lists the connected agents the registry does not know this
// run (a plugin's provider while its tree is out of range, not fetched or
// modified, #2136): detection never sees them, so without this they would be
// absent from status, as if never connected. The reason is the plugin's own
// when the registration could name it, else the plugin the lockfile recorded
// for the section, else the generic one.
func skippedProviders(cfg *clientconfig.Config, detected []agents.Agent) []providerStatus {
	if cfg == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, a := range detected {
		seen[string(a.Provider)] = true
	}
	var lf provisioning.LockFile
	if dir, err := clientconfig.TargetDir(); err == nil {
		lf, _ = provisioning.ReadLockFile(lockFilePath(dir))
	}
	var out []providerStatus
	for _, name := range cfg.Agents {
		if seen[name] {
			continue
		}
		why := unregisteredReason(name)
		if why == "" {
			continue
		}
		plugin := lf.ForProvider(name).Plugin
		if store, err := pluginStoreFn(); err == nil && plugin == "" {
			// An older lockfile never recorded it for this provider: the
			// narrow inference of plugin remove (pluginOfSection).
			plugin, _ = pluginOfSection(cfg, lf.ForProvider(name), name, store)
		}
		if _, named := unregisteredWhy[name]; !named && plugin != "" {
			if e, ok := cfg.Plugin(plugin); ok {
				if store, err := pluginStoreFn(); err == nil {
					st, _ := core.State(plugin, e, store, pluginOpts())
					problem, fix := invalidReason(plugin, e, st, store)
					why = fmt.Sprintf("plugin %s is %s (%s): %s", plugin, st, problem, fix)
				}
			}
		}
		seen[name] = true
		out = append(out, providerStatus{Name: name, Plugin: plugin, State: "skipped", Skipped: why})
	}
	return out
}

func emptySnapshot() statusSnapshot {
	return statusSnapshot{Schema: statusSchema, Client: version, State: "not_configured", Providers: providerStatuses(nil)}
}

// snapshotMaterializedVersions returns the distinct recorded server versions
// of the connected providers that differ from the live one (D142), sorted;
// empty when there is nothing to report. Unknown and "dev" versions are
// ignored on either side, the same rule the client/server skew line uses.
func snapshotMaterializedVersions(s statusSnapshot) []string {
	if !s.Reachable || !versionIsComparable(s.Server) {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range s.Providers {
		if !p.Connected || !versionIsComparable(p.ServerVersion) || p.ServerVersion == s.Server || seen[p.ServerVersion] {
			continue
		}
		seen[p.ServerVersion] = true
		out = append(out, p.ServerVersion)
	}
	sort.Strings(out)
	return out
}

// countBySource groups a provider's managed files by the KB they came from
// (D170). Entries with no Source — every lockfile written before it existed —
// are omitted rather than bucketed under a made-up name: unknown provenance is
// not the same as none, and inventing a bucket would misreport a whole machine
// until its next sync.
func countBySource(lock provisioning.Lock) map[string]int {
	counted := make(map[string]bool)
	out := make(map[string]int)
	for _, mf := range lock.Managed {
		if mf.Source == "" {
			continue
		}
		key := mf.Kind + "\x00" + mf.Name
		if counted[key] {
			continue // one artifact, however many files it materialized
		}
		counted[key] = true
		out[mf.Source]++
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// knownProvisioningKinds fixes the display order of formatKindStatus: the kinds
// provisioning supports today (skill, agent, hook — D48; instructions — D56; mcp
// — D69), in the order the mandate example uses. Kinds outside this list (future
// extensions) are appended alphabetically, so the function never silently drops
// a kind.
var knownProvisioningKinds = []string{"skill", "agent", "hook", "instructions", "mcp"}

// formatKindStatus renders provisioning.KindCounts(m, lock) as a compact per-kind
// summary string, e.g. "skill 4/5 · agent 2/2 · hook 1/1". Kinds with zero
// artifacts in the manifest are omitted. Returns "" if there is nothing to show
// (empty manifest) — which is not the same as "not measured", the distinction
// callers draw by not calling it before the manifest is fetched.
//
// The single caller is snapshotForConfig: every reader of the status
// snapshot gets the same breakdown for the same provider.
//
// hookLimit is provisioning.SessionHookLimit for the provider: when set, the
// installed hooks fire only in those sessions, and the hook figure says so
// (D189, D300) instead of a bare count that reads as "covered everywhere".
func formatKindStatus(m contract.Manifest, lock provisioning.Lock, instructionsShadowed bool, hookLimit string) string {
	counts := provisioning.KindCounts(m, lock)

	// A block written into a file the provider does not read is not installed
	// (D189). Counting it would make the figure the operator trusts the most
	// the one that lies.
	if instructionsShadowed {
		if c, ok := counts["instructions"]; ok {
			c.Installed = 0
			counts["instructions"] = c
		}
	}

	seen := make(map[string]bool, len(counts))
	var parts []string
	for _, k := range knownProvisioningKinds {
		if c, ok := counts[k]; ok {
			part := fmt.Sprintf("%s %d/%d", k, c.Installed, c.Total)
			if k == "hook" && hookLimit != "" && c.Installed > 0 {
				part += " (fires in " + hookLimit + " only)"
			}
			parts = append(parts, part)
			seen[k] = true
		}
	}
	var extra []string
	for k := range counts {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		c := counts[k]
		parts = append(parts, fmt.Sprintf("%s %d/%d", k, c.Installed, c.Total))
	}

	return strings.Join(parts, " · ")
}

// setupHintText is the one line that points a machine at `cartographer setup`;
// bare `cartographer` prints it too when no client config exists yet.
const setupHintText = "run `cartographer setup` — server, first KB and agents in one guided step"

// setupHint points a machine that is not set up yet at the one command that
// sets it up (D253): a loopback server with no service behind it, or a server
// that answers with no KB mounted. A remote server is never this machine's to
// set up, so it gets no hint.
func setupHint(s *statusSnapshot) string {
	if !isLoopbackURL(s.ServerURL) {
		return ""
	}
	noService := s.Service == nil || !s.Service.Installed
	noKB := s.Reachable && len(s.KBs) == 0 && (s.Ready == nil || !*s.Ready)
	if (!s.Reachable && noService) || noKB {
		return setupHintText
	}
	return ""
}

// pushLagLine is the status line of a KB whose commits did not reach the
// remote. The remedy is the server's free text: control characters are
// already dropped by HealthPush.Line, and the KB name is checked above.
func pushLagLine(name string, p client.HealthPush) string {
	return "KB " + name + ": " + p.Line()
}

// surveyorFailingLine is the status line of a KB whose Surveyor is failing; the
// words are the client's own and the KB name is checked above.
func surveyorFailingLine(name string, s client.HealthSurveyor) string {
	return "Surveyor on " + name + ": " + s.Label() + ". " + s.Sentence()
}

// mcpNotReceivedStatus is one MCP descriptor a projection of the provider does
// not receive. Workspace is empty for the global projection.
type mcpNotReceivedStatus struct {
	Workspace string `json:"workspace,omitempty"`
	Name      string `json:"name"`
	Reason    string `json:"reason"`
	// Source matches the line against the pending-approval block; not serialized.
	Source string `json:"-"`
}

// snapshotMCPNotReceived is mcpNotReceivedReasons, the function sync prints
// from, flattened for one provider.
func snapshotMCPNotReceived(ps []syncProjection, manifests map[string]contract.Manifest, approvals map[string]string, dir string) []mcpNotReceivedStatus {
	reasons := mcpNotReceivedReasons(ps, manifests, approvals, dir)
	var out []mcpNotReceivedStatus
	for _, sp := range ps {
		for _, r := range reasons[projectionKey(sp)] {
			out = append(out, mcpNotReceivedStatus{Workspace: sp.Workspace, Name: r.Name, Reason: r.Reason, Source: r.Source})
		}
	}
	return out
}

// unreadableProjection is the first projection whose bound directory cannot be
// listed (#2135), nil when every one can.
func unreadableProjection(ps []syncProjection) *syncProjection {
	for i := range ps {
		if ps[i].Unreadable != "" {
			return &ps[i]
		}
	}
	return nil
}

// kbsPending is the mount change a sync has not applied yet.
type kbsPending struct {
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// pendingKBs compares the KBs the server lists now with the list of the last
// sync (known_kbs); nil when they are the same.
func pendingKBs(live, known []string) *kbsPending {
	added, removed := kbDiff(known, live)
	if len(added)+len(removed) == 0 {
		return nil
	}
	return &kbsPending{Added: added, Removed: removed}
}

// stringSet is the set of names.
func stringSet(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}

// heldWithInstructions is the held KBs that have an instructions entry in lock:
// the ones whose region of the block sync carries (materializeForProviders).
func heldWithInstructions(lock provisioning.Lock, held []string) []string {
	var out []string
	for _, mf := range lock.Managed {
		if kb, ok := strings.CutPrefix(mf.Source, "kb:"); ok && mf.Kind == "instructions" && slices.Contains(held, kb) && !slices.Contains(out, kb) {
			out = append(out, kb)
		}
	}
	return out
}
