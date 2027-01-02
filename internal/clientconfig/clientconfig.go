// Package clientconfig reads and writes the client-side `.cartographer.yaml`
// file: the record of which server this machine talks to and which agent
// providers have been connected via `cartographer connect`.
package clientconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/BeppeTemp/cartographer/internal/settingschema"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/artifactsig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/defaults"
	"gopkg.in/yaml.v3"
)

// FileName is the client config file name, written in the user's home
// directory (see TargetDir).
const FileName = ".cartographer.yaml"

// SingleServerFormWarning is the warning of Load about a file still in the
// single-server form. It names no file: the caller that prints it does.
const SingleServerFormWarning = "still has the single-server form; the next sync rewrites it into servers:"

// Config is the on-disk client configuration.
type Config struct {
	ServerURL  string `yaml:"server_url"`
	ServerName string `yaml:"server_name"`
	Auth       bool   `yaml:"auth"`
	// Token is the bearer token the clients send: a literal, or "${NAME}" to
	// read it from the environment variable NAME (D906). Use TokenEnv and
	// LiteralToken, never the raw string.
	Token string `yaml:"token"`
	// Agents are the connected provider names, e.g. ["claude", "opencode"]. A
	// machine-written record, kept in the state file (D906), not in the YAML.
	Agents []string `yaml:"-"`

	// KnownKBs caches the KB names the server advertised at the last
	// successful connect/sync. It is SERVER-owned: every sync overwrites it
	// wholesale (see cmd/cartographer's runSync). It is not a user
	// preference — that is Clients below. Persisted as `known_kbs`; the
	// legacy `kbs` key written before D169 is still read by Load, and is no
	// longer written by Save.
	KnownKBs []string `yaml:"known_kbs,omitempty"`
	// KBChange is what the last sync that changed KnownKBs added and removed
	// (the state file's kb_change); nil when none was recorded.
	KBChange *KBChange `yaml:"-"`
	// UnnamedKBs are the KBs no sync somebody reads has seen yet (the state
	// file's unnamed_kbs). Server-owned, like KnownKBs.
	UnnamedKBs []string `yaml:"-"`
	// Ancestors are the KBs the server's last pull handed down by lineage (the
	// state file, with two servers or more); nil is unknown. Server-owned too.
	Ancestors []string `yaml:"-"`
	// UnnamedLoggedKBs are those of UnnamedKBs an unattended run has already
	// gone over, so its log names each once (unnamed_logged_kbs).
	UnnamedLoggedKBs []string `yaml:"-"`
	// HeldKBs are the KBs the server could not mount (it lists them in
	// skipped_kbs) that this run judges as held, not gone (heldKBs in
	// cmd/cartographer). Runtime only, never persisted: `status` sets it for the
	// run so it judges a projection the way sync applied it.
	HeldKBs []string `yaml:"-"`

	// ServerMountMode records the mount topology the server advertised at the
	// last successful connect/sync (D187): "routed" when it serves every KB
	// through one endpoint with the KB as a tool argument, empty for the
	// historical one-endpoint-per-KB topology. SERVER-owned, like KnownKBs.
	// ServerRoutedPath is that endpoint's path as the *server* named it, so the
	// client never assumes it. Both are what lets `doctor` and `status` derive
	// the expected MCP entries without reaching the network, and what lets
	// `status` report a mode change rather than silently healing it.
	ServerMountMode  string `yaml:"server_mount_mode,omitempty"`
	ServerRoutedPath string `yaml:"server_routed_path,omitempty"`

	// Clients is the per-provider KB binding (D169): which KBs each connected
	// provider may receive. USER-owned — never written by connect/sync.
	// Always resolve it through BoundKBs, never by reading the map directly:
	// an absent entry, an entry holding an empty list, and an entry holding
	// names are three distinct states, and a nil slice never means "every KB".
	Clients map[string]ClientBinding `yaml:"clients,omitempty"`

	// Scopes is the per-provider projection scope (D193): absent or "provider"
	// means the historical global catalogue under $HOME, "workspace" means each
	// bound workspace receives its own KBs in its own project-local
	// directories and nothing KB-sourced is written globally. USER-owned.
	// Always read it through WorkspaceScope: an absent entry is the default,
	// and the default must never change under an existing installation.
	Scopes map[string]string `yaml:"scopes,omitempty"`

	// UnboundModes is the access mode of a folder under no workspace binding
	// (#1356): a "default" entry for every provider and optional <provider>
	// entries, values "read" or "write". USER-owned. Always read it through
	// UnboundAccess(provider): anything but "write" is read.
	UnboundModes map[string]string `yaml:"unbound_access,omitempty"`

	// KBOptions is the per-KB setting map (#1408): one KBOption per KB name,
	// applied to every provider on the machine. USER-owned. Always read it
	// through KBArtifacts (and the accessors later options add): an absent
	// entry and an absent key are the default, never a "false".
	KBOptions map[string]KBOption `yaml:"kb_options,omitempty"`

	// Plugins records the plugins installed and approved on this machine, by
	// name. USER-owned, written only by the plugin commands, never by sync. Read
	// it through Plugin, never directly: only an approved, enabled entry whose
	// tree is in the store is active (core.State).
	Plugins map[string]PluginEntry `yaml:"plugins,omitempty"`

	// Workspaces is the per-provider workspace↔KB binding (D193): which KBs a
	// provider receives while working in a given directory. USER-owned. Read it
	// through WorkspaceBindings/ResolveWorkspace, never directly: an unbound
	// workspace is fail-closed (it gets only the transversal bundle) and a
	// bound one holding no KBs is an explicit declaration — two states an
	// emptiness test cannot tell apart.
	Workspaces map[string][]WorkspaceBinding `yaml:"workspaces,omitempty"`

	// Servers is the servers this machine follows, in file order; one for a
	// file without servers:. The scalar server fields above mirror the first
	// (another one in a ForServer view): read the others through ForServer.
	Servers []Server `yaml:"-"`
	view    int
	// caches is what the state file holds for each server, by name. The scalar
	// cache fields win over it for the server c is the view of.
	caches map[string]serverState
	// merged says KnownKBs is the union of every server's (MergeServers).
	merged bool
	serves map[string][]string
	// handed is what the pulls of a merged run got handed down, by server.
	handed map[string][]string
	// Departed are the servers that left the list and still have entries to
	// remove (the state file keeps them), a replaced sole server a run kept included.
	Departed []DepartedServer `yaml:"-"`
	// Replaced is the sole server another one took the place of; never stored itself.
	Replaced []DepartedServer `yaml:"-"`
	// BoundAt is the server each bare bound name last resolved to (NoteBound).
	BoundAt map[string]string `yaml:"-"`
	// named are the servers the state knew at Load (TokenFileFrom).
	named []DepartedServer
	// added is the server PutServer appended (ReadTokenFile); never saved.
	added string
	// renamedConsent and renamedDerived: ApplyRenames changed them.
	renamedConsent, renamedDerived bool
	// HeldServers are servers a sync holds though they answer: its pull skips them.
	HeldServers map[string]error `yaml:"-"`

	// derived is the bindings the KBs' paths.yaml imply (D1019): recomputed by
	// every sync, stored apart from this file (derived.go) and never written
	// to it. Read it through WorkspaceBindings/ResolveWorkspace.
	derived DerivedState
	consent []DerivedConsent

	// source is the config file Load read this Config from; empty for a Config
	// built in memory. OnLoad hooks use it to tell the configs of several
	// directories apart.
	source string

	// SearchRoots is where repoindex.Scan looks for local git clones to
	// resolve `{{repo:<key>}}` placeholders (D75 WP1/WP3). "~" is expanded by
	// the consumer (repoindex.expandHome), not here. Defaults to
	// DefaultSearchRoots (Default()) and for config files written before this
	// field existed (see Load); consulted only for a key with no `paths` entry.
	SearchRoots []string `yaml:"search_roots,omitempty"`

	// Paths is the manual `{{path:<nome>}}` mapping (D75 WP1/WP3): a
	// fallback for directories that aren't git repos, and an override for
	// `{{repo:<key>}}` resolution (checked before repoindex's scan/cache,
	// see repoindex.Resolve). Per-machine and user-owned: written only on
	// the operator's explicit answer — `cartographer paths set/unset`, or the
	// placeholder step of an interactive `connect` (D262) — never by `sync`.
	// Keys are stored without the "repo:"/"path:" prefix.
	Paths map[string]string `yaml:"paths,omitempty"`

	// IgnoredPaths are the placeholder ids ("repo:<key>" / "path:<key>", with
	// the prefix) the operator marked as deliberately absent on this machine
	// (D282, `cartographer paths ignore`). Resolution is untouched — an ignored
	// key that does resolve still does — only the reporting changes: the sync
	// warning, `status` and the connect step stop naming it, and `paths list`
	// shows it as ignored. Same authorship rule as Paths: written only on the
	// operator's explicit answer, never by `sync`.
	IgnoredPaths []string `yaml:"ignored_paths,omitempty"`

	// SigningKeys pins Ed25519 public keys by source KB. Pins are configured
	// out of band and are never learned from sync_pull responses.
	SigningKeys map[string][]string `yaml:"signing_keys,omitempty"`
	// Identities names the git author of this machine's writes, as
	// "Name <email>", by KB name or under IdentityDefault (D904); see Identity.
	// User-owned: never written by a command.
	Identities map[string]string `yaml:"identities,omitempty"`
	// MCPApprovals is keyed by source KB then artifact name. Each entry binds
	// consent to one exact descriptor content hash. Kept in the machine file
	// (MachineFileName), not in the YAML.
	MCPApprovals map[string]map[string]MCPApproval `yaml:"-"`
	// UsageScan is the opt-out of the session-transcript scan that tells the
	// server which skills and agents this machine actually loads (D326).
	// Defaults to true — brand-new configs (Default()) and files written
	// before this field existed — and only an explicit `usage_scan: false`
	// turns it off, which is why yamlConfig holds it as a *bool. Off, sync
	// reads no transcript and reports nothing; the server degrades to "no
	// data". USER-owned: sync never writes it.
	UsageScan bool `yaml:"-"`

	// SyncTimerOptOut remembers that the operator ran `service sync-timer
	// uninstall` (D325): connect and setup then stop installing the timer
	// themselves. Cleared by an explicit `sync-timer install`. A removal
	// because no client needs the timer any more does not set it. Kept in the
	// machine file (D1728).
	SyncTimerOptOut bool `yaml:"-"`
	// TrayOptOut remembers that the operator removed the tray (`service tray
	// uninstall`, `service install --no-tray`); upgrade-repair then leaves it
	// out (D1482). Kept in the machine file.
	TrayOptOut bool `yaml:"-"`
	// ApprovalsMigrated is set once the sync that approves what a pre-D1141
	// client had installed has run (D1166). It lives in the machine file beside
	// the approvals: the marker and the approvals it protects live and die
	// together, so it cannot be lost alone and re-arm the migration over a
	// revoke. Never cleared.
	ApprovalsMigrated bool `yaml:"-"`
	// UpdateCheckOff is the `update_check: false` opt-out of the daily release
	// lookup (D254, D906). Held as the negation so a Config built from the zero
	// value checks, as the default is. Use UpdateCheckEnabled.
	UpdateCheckOff bool `yaml:"-"`
	// AllowInsecureHTTP is the persisted opt-in to a non-loopback http://
	// server_url (D1023). Use InsecureHTTPAllowed, which also honours the env var.
	AllowInsecureHTTP bool `yaml:"-"`
	// CAFilePath is server.ca_file as written; use CAFile, which expands it and
	// honours CARTOGRAPHER_CA_FILE.
	CAFilePath string `yaml:"-"`
	// loadDefaulted holds the schema default Load applied to a key the file does
	// not carry (server_url, server_name, token). Save leaves such a key out
	// while its value is still that default: a default is a load-time value, and
	// writing it back would pin it (#1501).
	loadDefaulted map[string]string
	// machineBroken is why the machine file could not be read, nil when it was
	// read or absent: Save then leaves the file alone (machine.go).
	machineBroken error
	// machineBase is the opt-outs (sync timer, tray) a broken machine file would
	// have held as far as the state file's copy says: Save refuses only a change
	// against it.
	machineBase [2]bool

	// Extra retains unknown top-level YAML keys across approval updates.
	Extra map[string]interface{} `yaml:"-"`
	// Unsupported lists, sorted, the provider names Load found in the file and
	// dropped because the registry no longer knows them (D898). They are gone
	// from Agents, Clients, Scopes and Workspaces in memory, so no caller can
	// resolve one to a directory; the next Save writes the file without them.
	// Not persisted. Reported once per run through the commands that print it.
	Unsupported []string `yaml:"-"`
	// Warnings are the removed keys Load found in the file (Retired, D903): each
	// is ignored, and the line names what to use instead; and the identities
	// entries that are not a valid "Name <email>", which send no author. Not
	// persisted; `sync` prints them, and its realignment (RealignFile) drops the
	// removed keys.
	Warnings []string `yaml:"-"`
}

type MCPApproval struct {
	ContentHash string    `yaml:"content_hash" json:"content_hash"`
	ApprovedAt  time.Time `yaml:"approved_at" json:"approved_at"`
	// Content is the approved descriptor text of an MCP approval, kept so a
	// re-approval can show the diff. Empty for approvals made without it (an
	// older client, a hook or artifact approval): "no previous version".
	// A descriptor holds ${VAR} references only, never a literal.
	Content string `yaml:"content,omitempty" json:"content,omitempty"`
	// SecretBinding is the hash of the "concept#NAME -> target" entries the
	// person saw when approving a descriptor that cites secrets
	// (contract.SecretBinding): the launcher refuses when the concepts now
	// point elsewhere. Empty for a descriptor with no secret reference, and for
	// an approval recorded before the binding existed, which then needs one
	// new approval.
	SecretBinding string `yaml:"secret_binding,omitempty" json:"secret_binding,omitempty"`
	// PathBinding is the hash of the "kind:key -> resolved path" entries the
	// person saw when approving an artifact that cites {{repo:…}} or
	// {{path:…}} placeholders (contract.PlaceholderBinding), and PathTargets
	// the entries themselves, kept so a sync can say what moved. Empty for an
	// artifact citing none, and for an approval recorded before the binding
	// existed, which then needs one new approval if the artifact cites any.
	PathBinding string            `yaml:"path_binding,omitempty" json:"path_binding,omitempty"`
	PathTargets map[string]string `yaml:"path_targets,omitempty" json:"path_targets,omitempty"`
	// ApprovalHash is the artifact's approval hash ("<scheme>:<hex>",
	// contract.ApprovalHashFiles) when the approval was recorded: what the
	// approval binds when the content hash has since changed. Empty for an
	// approval recorded before it existed, which stands on ContentHash alone.
	ApprovalHash string `yaml:"approval_hash,omitempty" json:"approval_hash,omitempty"`
	// Files is the list of what the approval of a skill, agent or hook covered
	// (contract.ApprovalItems: path, part, execute bit, SHA-256, never a file's
	// content), kept so a re-approval can name the files that changed. It is only
	// a source of printed text and the gate never reads it. An older client
	// ignores it and drops it on its next save.
	Files []ApprovedFile `yaml:"files,omitempty" json:"files,omitempty"`
}

// ApprovedFile is one item of MCPApproval.Files.
type ApprovedFile struct {
	Path   string `yaml:"path" json:"path"`
	Part   string `yaml:"part" json:"part"`
	Exec   bool   `yaml:"exec,omitempty" json:"exec,omitempty"`
	SHA256 string `yaml:"sha256" json:"sha256"`
}

// SetApprovalFiles stores the per-file list of an approval that exists, after
// ApproveBound or when a sync migrates it. It never touches another field.
func (c *Config) SetApprovalFiles(sourceKB, name string, files []ApprovedFile) {
	sourceKB = c.approvalKey(sourceKB)
	a, ok := c.MCPApprovals[sourceKB][name]
	if !ok {
		return
	}
	a.Files = files
	c.MCPApprovals[sourceKB][name] = a
}

// ClientBinding is one provider's per-client declaration. An entry carrying an
// explicit `kbs` key is the provider's KB set (D169): an empty list means "no
// KBs", not "every KB", and returning a provider to the default requires
// deleting the entry (ResetBinding), which is why Unbind of the last name leaves
// the entry in place.
//
// Only the `kbs` key makes a binding explicit (KBsSet). Any other key an entry
// may carry, config_dirs today (D755), leaves the provider on the default KB
// set: otherwise declaring a config dir would silently mean "no KBs".
type ClientBinding struct {
	KBs []string
	// KBsSet records that the file carried a `kbs` key, even an empty one. A
	// binding built in code with a non-empty KBs is explicit too (see Explicit).
	KBsSet bool
	// ConfigDirs lists extra Claude Code config directories (each holding its
	// own .claude.json) that sync writes the MCP entry to, besides $HOME. Only
	// valid under clients.claude (D755).
	ConfigDirs []string
	// Access is "" (the connection's normal access) or AccessReadMin: the
	// provider's entry URL carries access=read-min (D1184). It is not a KB
	// binding: Explicit and BoundKBs ignore it.
	Access string
	// AllowSymlinks lists the links client-side writes may follow
	// (providers.<provider>.allow_symlinks, D148 refined): each entry is the link
	// itself, as the client addresses it. Not a KB binding either.
	AllowSymlinks []string
	// NoLineage and Exclude are the lineage opt-outs of an explicit binding, as
	// on a workspace binding: the person's choice on this machine, never the
	// KB's. They are inert on a binding with no `kbs` key (it already receives
	// every KB) and on `kbs: []` (no seed).
	NoLineage bool
	Exclude   []string
	// FollowsServer is the `kbs: all` marker: the provider receives every KB the
	// server mounts, as the default does, but as a recorded choice (written only
	// by `connect --kb all` and `client bind --all`, never by sync). It excludes
	// KBs and KBsSet, and the lineage keys, which belong to a named list.
	FollowsServer bool
}

// AccessReadMin is the one value of ClientBinding.Access: the routed mount's
// minimal read-only tool profile (D1184).
const AccessReadMin = "read-min"

// Explicit reports whether the binding declares a named KB set. The all marker
// is not one: it resolves like the default (see BoundKBs).
func (b ClientBinding) Explicit() bool { return b.KBsSet || len(b.KBs) > 0 }

// kbsAll is the scalar that `kbs` takes to follow the server. A list stays a
// list, so `kbs: [all]` is the KB named all and no list can mean "every KB" by
// accident.
const kbsAll = "all"

// kbsSetting is the value of a `kbs` key: a list of KB names, or the word all.
type kbsSetting struct {
	List []string
	All  bool
}

func (k *kbsSetting) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.SequenceNode:
		return node.Decode(&k.List)
	case yaml.ScalarNode:
		if node.Value == kbsAll && (node.Tag == "!!str" || node.Tag == "") {
			k.All = true
			return nil
		}
	}
	return fmt.Errorf("clientconfig: line %d: `kbs` must be a list of KB names, or all", node.Line)
}

func (k kbsSetting) MarshalYAML() (interface{}, error) {
	if k.All {
		return kbsAll, nil
	}
	if k.List == nil {
		return []string{}, nil
	}
	return k.List, nil
}

type clientBindingYAML struct {
	KBs        kbsSetting `yaml:"kbs"`
	ConfigDirs []string   `yaml:"config_dirs,omitempty"`
	Access     string     `yaml:"access,omitempty"`

	AllowSymlinks []string `yaml:"allow_symlinks,omitempty"`
	NoLineage     bool     `yaml:"no_lineage,omitempty"`
	Exclude       []string `yaml:"exclude,omitempty"`
}

// UnmarshalYAML tells an absent `kbs` key from an empty one.
func (b *ClientBinding) UnmarshalYAML(node *yaml.Node) error {
	var raw clientBindingYAML
	if err := node.Decode(&raw); err != nil {
		return err
	}
	*b = ClientBinding{KBs: raw.KBs.List, FollowsServer: raw.KBs.All, ConfigDirs: raw.ConfigDirs, Access: raw.Access, AllowSymlinks: raw.AllowSymlinks,
		NoLineage: raw.NoLineage, Exclude: raw.Exclude}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "kbs" {
				b.KBsSet = !raw.KBs.All
			}
		}
	}
	return nil
}

// MarshalYAML emits `kbs` only for an explicit binding, so a config_dirs-only
// entry round-trips without gaining a default-deny key.
func (b ClientBinding) MarshalYAML() (interface{}, error) {
	out := map[string]interface{}{}
	if b.FollowsServer {
		out["kbs"] = kbsAll
	} else if b.Explicit() {
		kbs := b.KBs
		if kbs == nil {
			kbs = []string{}
		}
		out["kbs"] = kbs
		if b.NoLineage {
			out["no_lineage"] = true
		}
		if len(b.Exclude) > 0 {
			out["exclude"] = b.Exclude
		}
	}
	if len(b.ConfigDirs) > 0 {
		out["config_dirs"] = b.ConfigDirs
	}
	if b.Access != "" {
		out["access"] = b.Access
	}
	if len(b.AllowSymlinks) > 0 {
		out["allow_symlinks"] = b.AllowSymlinks
	}
	return out, nil
}

// yamlConfig mirrors Config for YAML (de)serialization. UsageScan and
// UpdateCheck are *bool so Load can tell an absent key (the default, true)
// apart from an explicit `false`.
//
// It holds the user-owned keys only: the server-owned caches and the
// machine-written lists (agents, sync_timer_opt_out) live in the state file
// (D747, D906) and are read from the YAML solely through legacyCaches.
type yamlConfig struct {
	Servers        []serverGroup            `yaml:"servers,omitempty"`
	Defaults       defaultsGroup            `yaml:"defaults,omitempty"`
	Providers      map[string]providerEntry `yaml:"providers,omitempty"`
	KnowledgeBases map[string]kbEntry       `yaml:"knowledge_bases,omitempty"`
	Placeholders   placeholderGroup         `yaml:"placeholders,omitempty"`
	Plugins        map[string]PluginEntry   `yaml:"plugins,omitempty"`
	UpdateCheck    *bool                    `yaml:"update_check,omitempty"`
	UsageScan      *bool                    `yaml:"usage_scan,omitempty"`

	// ApprovalsMigrated stays here after the migration, as a tombstone: an older
	// client then finds the marker set and never re-approves what is installed
	// (D1728). The machine file holds the authoritative copy.
	ApprovalsMigrated bool `yaml:"approvals_migrated,omitempty"`
}

// serverGroup is the server: group of the file (D1731): what
// the machine needs to reach the server.
type serverGroup = Server

// placeholderGroup is the placeholders: group: how {{repo:}} and {{path:}} resolve.
type placeholderGroup struct {
	SearchRoots []string          `yaml:"search_roots,omitempty"`
	Paths       map[string]string `yaml:"paths,omitempty"`
	Ignored     []string          `yaml:"ignored,omitempty"`
}

// flatLayout is the layout before the groups (D1731): read
// for as long as a file holds it, so one on a read-only mount keeps working. A
// key set at both places with different values is refused (layoutConflicts).
type flatLayout struct {
	Server            serverGroup       `yaml:"server"`
	ServerURL         string            `yaml:"server_url"`
	ServerName        string            `yaml:"server_name"`
	Auth              bool              `yaml:"auth"`
	Token             string            `yaml:"token"`
	AllowInsecureHTTP bool              `yaml:"allow_insecure_http"`
	SearchRoots       []string          `yaml:"search_roots"`
	Paths             map[string]string `yaml:"paths"`
	IgnoredPaths      []string          `yaml:"ignored_paths"`

	// The per-provider and per-KB maps, which providers:, knowledge_bases: and
	// defaults: replaced.
	Clients      map[string]ClientBinding      `yaml:"clients"`
	Scopes       map[string]string             `yaml:"scopes"`
	UnboundModes map[string]string             `yaml:"unbound_access"`
	KBOptions    map[string]KBOption           `yaml:"kb_options"`
	Workspaces   map[string][]WorkspaceBinding `yaml:"workspaces"`
	SigningKeys  map[string][]string           `yaml:"signing_keys"`
	Identities   map[string]string             `yaml:"identities"`
}

// readFlat fills what the grouped layout does not set from the flat keys: the
// server ones go into f.Server, the single-server form Load falls back to.
func (y *yamlConfig) readFlat(doc *yaml.Node, f *flatLayout) {
	has := func(path string) bool { return lookup(doc, path) != nil }
	if !has("server.url") {
		f.Server.URL = f.ServerURL
	}
	if !has("server.name") {
		f.Server.Name = f.ServerName
	}
	if !has("server.auth") {
		f.Server.Auth = f.Auth
	}
	if !has("server.token") {
		f.Server.Token = f.Token
	}
	if !has("server.allow_insecure_http") {
		f.Server.AllowInsecureHTTP = f.AllowInsecureHTTP
	}
	if !has("placeholders.search_roots") {
		y.Placeholders.SearchRoots = f.SearchRoots
	}
	if !has("placeholders.paths") {
		y.Placeholders.Paths = f.Paths
	}
	if !has("placeholders.ignored") {
		y.Placeholders.Ignored = f.IgnoredPaths
	}
}

// absentKey reports whether the file sets neither path of a key of the layout:
// the grouped one nor, until the realignment, the flat one it replaced.
func absentKey(doc *yaml.Node, path string) bool {
	if lookup(doc, path) != nil {
		return false
	}
	for _, m := range slices.Concat(Retired.Moved, legacyServerKeys) {
		if m.To == path {
			return lookup(doc, m.From) == nil
		}
	}
	return true
}

// legacyCaches are the keys older versions kept in .cartographer.yaml and that
// now live in the state file (D747). Load reads them only when there is no state
// file. KnownKBs is a *[]string (D169): an absent `known_kbs` key falls back to
// the legacy `kbs` alias, while `known_kbs: []` is a deliberately empty cache and
// must win over a stale `kbs` left behind by a pre-D169 client.
type legacyCaches struct {
	KBs              []string  `yaml:"kbs"`
	KnownKBs         *[]string `yaml:"known_kbs"`
	ServerMountMode  string    `yaml:"server_mount_mode"`
	ServerRoutedPath string    `yaml:"server_routed_path"`
	// The keys D906 took out of the YAML, still honoured on read so a file not
	// yet realigned (a read-only mount) keeps working: agents and
	// sync_timer_opt_out until the state file holds them, token_env and
	// update.check as the keys that replaced them.
	Agents          *[]string `yaml:"agents"`
	SyncTimerOptOut bool      `yaml:"sync_timer_opt_out"`
	// mcp_approvals, which the machine file took out of the YAML
	// (D1728), read only while that file is absent.
	MCPApprovals map[string]map[string]MCPApproval `yaml:"mcp_approvals"`
	TokenEnv     string                            `yaml:"token_env"`
	Update       struct {
		Check *bool `yaml:"check"`
	} `yaml:"update"`
}

// InsecureHTTPAllowed reports whether a non-loopback http:// server_url is
// accepted: the allow_insecure_http key, or CARTOGRAPHER_ALLOW_INSECURE_HTTP
// set to 1 or true (D1023). A nil Config is not allowed.
func (c *Config) InsecureHTTPAllowed() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CARTOGRAPHER_ALLOW_INSECURE_HTTP"))) {
	case "1", "true":
		return true
	}
	return c != nil && c.AllowInsecureHTTP
}

// UpdateCheckEnabled reports whether the daily release lookup runs: true unless
// `update_check: false` (D254, D906).
func (c *Config) UpdateCheckEnabled() bool { return c == nil || !c.UpdateCheckOff }

// DefaultTokenEnv is the environment variable the bearer token is read from by
// default, and the one a literal `token` has the agents' MCP entries name.
const DefaultTokenEnv = "CARTOGRAPHER_TOKENS"

// DefaultSearchRoots are the directories scanned for git clones when
// `search_roots` is absent (D906): the usual places a person keeps checkouts.
// A root that does not exist is skipped by the scan. They are consulted only
// for a {{repo:<key>}} with no `paths` entry.
var DefaultSearchRoots = []string{"~/Documents", "~/src", "~/code", "~/projects"}

// ScanRoots is SearchRoots as the scan should walk them. A file that sets
// search_roots is taken as written, so a root that is missing is reported by the
// scan. The defaults are guesses: those that do not exist on this machine are
// left out silently, or every sync would warn about three directories nobody
// asked for (D906).
func (c *Config) ScanRoots() []string {
	if !slices.Equal(c.SearchRoots, DefaultSearchRoots) {
		return c.SearchRoots
	}
	home, _ := os.UserHomeDir()
	var out []string
	for _, r := range c.SearchRoots {
		p := r
		if rest, ok := strings.CutPrefix(r, "~/"); ok && home != "" {
			p = filepath.Join(home, rest)
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out = append(out, r)
		}
	}
	return out
}

var tokenEnvRef = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// EnvRefToken is the token value that reads the environment variable name.
func EnvRefToken(name string) string { return "${" + name + "}" }

// IsEnvRef reports whether v is a `${NAME}` reference rather than a literal.
func IsEnvRef(v string) bool { return tokenEnvRef.MatchString(strings.TrimSpace(v)) }

// TokenEnv is the name of the environment variable the clients read the token
// from: the NAME of a `${NAME}` token, DefaultTokenEnv for a literal token
// (the agents' MCP entries can only reference a variable, never carry the
// secret), and "" when no token is configured. DefaultTokenEnv is the first
// server's: another server's view reads DefaultTokenEnv_<NAME> instead, so that
// one server's token is never sent to another.
func (c *Config) TokenEnv() string {
	t := strings.TrimSpace(c.Token)
	if t == "" {
		return ""
	}
	if m := tokenEnvRef.FindStringSubmatch(t); m != nil && m[1] != DefaultTokenEnv {
		return m[1]
	}
	if c.view > 0 {
		return DefaultTokenEnv + "_" + envSuffix(c.ServerName)
	}
	return DefaultTokenEnv
}

// envSuffix is a server name as part of an environment variable name.
func envSuffix(server string) string {
	return strings.ToUpper(strings.ReplaceAll(server, "-", "_"))
}

// LiteralToken is the token written in the file, "" when the token is absent
// or a `${NAME}` reference.
func (c *Config) LiteralToken() string {
	t := strings.TrimSpace(c.Token)
	if t == "" || tokenEnvRef.MatchString(t) {
		return ""
	}
	return t
}

// Default returns a Config with the same defaults as configurator.DefaultConfig.
func Default() *Config {
	return &Config{
		ServerURL:   defaultServerURL(),
		ServerName:  defaultServerName,
		Auth:        false,
		Token:       EnvRefToken(DefaultTokenEnv),
		Agents:      []string{},
		UsageScan:   true,
		SearchRoots: append([]string(nil), DefaultSearchRoots...),
	}
}

// defaultServerURL is Default()'s ServerURL: an existing .cartographer.yaml
// (see Load) always wins over this. With no config file yet — a brand-new
// machine, or right after `disconnect` zeroed out agents but kept the file
// (see doDisconnect) — CARTOGRAPHER_SERVER_URL, if set, seeds the connect
// form/CLI default instead of the hardcoded localhost (D64): precedence is
// yaml > env > local default.
func defaultServerURL() string {
	if v := os.Getenv("CARTOGRAPHER_SERVER_URL"); v != "" {
		return v
	}
	return defaults.DefaultMCPURL
}

// Path returns the full path to the client config file inside dir.
func Path(dir string) string {
	return filepath.Join(dir, FileName)
}

// Load reads the client config from dir. Returns (nil, os.ErrNotExist) if the
// file does not exist — callers that want a fresh config should fall back to
// Default() in that case.
func Load(dir string) (*Config, error) {
	data, err := os.ReadFile(Path(dir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("clientconfig: read %s: %w", Path(dir), err)
	}
	var shape yaml.Node
	if yaml.Unmarshal(data, &shape) == nil {
		if err := checkServerList(&shape); err != nil {
			return nil, fmt.Errorf("clientconfig: %s: %w", Path(dir), err)
		}
	}
	var y yamlConfig
	if err := yaml.Unmarshal(data, &y); err != nil {
		return nil, fmt.Errorf("clientconfig: parse %s: %w", Path(dir), err)
	}
	if c := layoutConflicts(data); len(c) > 0 {
		return nil, fmt.Errorf("clientconfig: %s: %s", Path(dir), strings.Join(c, "; "))
	}
	var flat flatLayout
	if err := yaml.Unmarshal(data, &flat); err != nil {
		return nil, fmt.Errorf("clientconfig: parse %s: %w", Path(dir), err)
	}
	for provider, b := range flat.Clients {
		if len(b.ConfigDirs) > 0 && provider != "claude" {
			return nil, fmt.Errorf("clientconfig: %s: clients.%s.config_dirs is only valid under clients.claude", Path(dir), provider)
		}
		if b.Access != "" && b.Access != AccessReadMin {
			return nil, fmt.Errorf("clientconfig: %s: clients.%s.access %q is not valid: the only value is %q (remove the key for the normal access)", Path(dir), provider, b.Access, AccessReadMin)
		}
	}
	var extra map[string]interface{}
	if err := yaml.Unmarshal(data, &extra); err != nil {
		return nil, fmt.Errorf("clientconfig: parse extras %s: %w", Path(dir), err)
	}
	for _, key := range yamlKeys() {
		delete(extra, key)
	}
	// Keys that are no longer user settings (the caches, D747; doctor_timer_opt_out,
	// D704): not extras, so a file written by an older version drops them on the
	// next save instead of carrying them forever.
	for key := range droppedKeys {
		delete(extra, key)
	}
	var yamlDoc yaml.Node
	_ = yaml.Unmarshal(data, &yamlDoc) // parsed above: it cannot fail here
	y.readFlat(&yamlDoc, &flat)
	var legacy legacyCaches
	if err := yaml.Unmarshal(data, &legacy); err != nil {
		return nil, fmt.Errorf("clientconfig: parse caches %s: %w", Path(dir), err)
	}
	cfg := Config{
		// The pre-#329 default is migrated on read, so the next connect or
		// sync writes the working URL into every client's MCP config.
		ServerURL:         defaults.MigrateLegacyMCPURL(flat.Server.URL),
		ServerName:        flat.Server.Name,
		Auth:              flat.Server.Auth,
		Token:             flat.Server.Token,
		Clients:           flat.Clients,
		Scopes:            flat.Scopes,
		UnboundModes:      flat.UnboundModes,
		KBOptions:         flat.KBOptions,
		Workspaces:        flat.Workspaces,
		Plugins:           y.Plugins,
		AllowInsecureHTTP: flat.Server.AllowInsecureHTTP,
		CAFilePath:        flat.Server.CAFile,
		UsageScan:         true, // absent `usage_scan` key defaults to true

		SearchRoots:  y.Placeholders.SearchRoots,
		Paths:        y.Placeholders.Paths,
		IgnoredPaths: y.Placeholders.Ignored,
		SigningKeys:  flat.SigningKeys,
		Identities:   flat.Identities,
		Extra:        extra,
	}
	list := lookup(&yamlDoc, "servers") != nil
	if list {
		if cfg.Servers, err = readServers(&yamlDoc, y.Servers, flat.Server); err != nil {
			return nil, fmt.Errorf("clientconfig: %s: %w", Path(dir), err)
		}
		s := cfg.Servers[0]
		cfg.ServerURL, cfg.ServerName, cfg.Auth, cfg.Token = s.URL, s.Name, s.Auth, s.Token
		cfg.AllowInsecureHTTP, cfg.CAFilePath = s.AllowInsecureHTTP, s.CAFile
	}
	if err := cfg.applyGroups(&y, Path(dir)); err != nil {
		return nil, err
	}
	for _, provider := range sortedNames(cfg.Clients) {
		b := cfg.Clients[provider]
		for _, e := range b.AllowSymlinks {
			if !validSymlinkEntry(e, dir, homeOrEmpty()) {
				return nil, fmt.Errorf("clientconfig: %s: providers.%s.allow_symlinks entry %q must be an absolute path, or start with ~/ or $HOME/, hold no control character and not be the home directory or /", Path(dir), provider, e)
			}
		}
		if len(b.AllowSymlinks) > 0 {
			b.AllowSymlinks = dedupeSymlinks(dir, b.AllowSymlinks)
			cfg.Clients[provider] = b
		}
	}
	// token_env (removed, D906) is honoured as the token it became until the
	// file is realigned, so a read-only file does not lose its credentials.
	if cfg.Token == "" && tokenEnvRef.MatchString(EnvRefToken(legacy.TokenEnv)) {
		cfg.Token = EnvRefToken(legacy.TokenEnv)
	} else if legacy.TokenEnv != "" && cfg.Token != EnvRefToken(legacy.TokenEnv) {
		// Never lost in silence: token wins, or the name cannot be a variable.
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("token_env is ignored: token is already %s (or its value is not an environment variable name); set token: ${NAME} to read a variable", tokenLabel(cfg.Token)))
	}
	// A key the file does not carry takes the schema's default, as Default()
	// does: an empty ServerName would reach sync's MCP entry name and the Atlas
	// report would show "default: cartographer" for an empty value. Only an
	// absent key: an explicit empty one is the operator's.
	root := documentMapping(&yamlDoc)
	absent := func(path string) bool { return root == nil || absentKey(&yamlDoc, path) }
	// The defaults of server.<key> are those of the first entry: a sole entry of
	// a list is defaulted like the server: group it replaced.
	single := func(path string) bool {
		if !list {
			return absent(path)
		}
		items := lookup(&yamlDoc, "servers").Content
		return len(items) == 1 && lookup(items[0], strings.TrimPrefix(path, "server.")) == nil
	}
	cfg.loadDefaulted = map[string]string{}
	if single("server.url") {
		cfg.ServerURL = defaultServerURL()
		cfg.loadDefaulted["server.url"] = cfg.ServerURL
	}
	if single("server.name") {
		cfg.ServerName = defaultServerName
		cfg.loadDefaulted["server.name"] = cfg.ServerName
	}
	if single("server.token") && (list || cfg.Token == "") {
		cfg.Token = EnvRefToken(DefaultTokenEnv)
		cfg.loadDefaulted["server.token"] = cfg.Token
	}
	if cfg.holdsLiteralToken() && !fileIsPrivate(Path(dir)) {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("holds a literal token and is readable by other users: run `chmod 600 %s`", Path(dir)))
	}
	state, ok := loadState(dir)
	if ok {
		if err := cfg.checkFirstServer(dir, state); err != nil {
			return nil, fmt.Errorf("clientconfig: %s: %w", Path(dir), err)
		}
		cfg.Departed, cfg.Replaced = state.departed(cfg.entries()), state.replaced(cfg.entries())
		// A renamed server keeps its cache.
		for _, d := range cfg.Departed {
			if old, ok := state.Servers[d.Name]; ok && d.RenamedTo != "" {
				if _, has := state.Servers[d.RenamedTo]; !has {
					state.Servers[d.RenamedTo] = old
				}
			}
		}
		cfg.readCaches(state)
		cfg.named = state.named()
		// Only what a binding still names with no server is remembered.
		cfg.BoundAt = maps.Clone(state.BoundAt)
		bare := cfg.typedBare()
		maps.DeleteFunc(cfg.BoundAt, func(n, _ string) bool { return !slices.Contains(bare, n) })
		cfg.UnnamedKBs = state.UnnamedKBs
		cfg.UnnamedLoggedKBs = state.UnnamedLoggedKBs
		if state.Agents != nil {
			cfg.Agents = *state.Agents
		}
	} else {
		// No state file yet: an installation from before D747 keeps its caches
		// in the YAML. The next Save moves them.
		cfg.KnownKBs = legacy.KBs
		if legacy.KnownKBs != nil {
			// Present — including present and empty — always wins over the
			// legacy `kbs` alias (D169).
			cfg.KnownKBs = *legacy.KnownKBs
		}
		cfg.ServerMountMode = legacy.ServerMountMode
		cfg.ServerRoutedPath = legacy.ServerRoutedPath
	}
	// agents and sync_timer_opt_out moved to the state file (D906); a state file
	// from before that, or none, leaves the YAML's values to be read.
	if cfg.Agents == nil && legacy.Agents != nil {
		cfg.Agents = *legacy.Agents
	}
	cfg.loadMachine(dir, &legacy, state, y.ApprovalsMigrated, !absent("mcp_approvals"))
	if y.UsageScan != nil {
		cfg.UsageScan = *y.UsageScan
	}
	// update.check (removed, D906) is honoured until the file is realigned;
	// update.policy is not: a client never replaces itself.
	if y.UpdateCheck != nil {
		cfg.UpdateCheckOff = !*y.UpdateCheck
	} else if legacy.Update.Check != nil {
		cfg.UpdateCheckOff = !*legacy.Update.Check
	}
	cfg.dropUnsupportedProviders(nil)
	for _, h := range Retired.Find(&yamlDoc) {
		if !legacyServerPath(h.Path) {
			cfg.Warnings = append(cfg.Warnings, h.Message())
		}
	}
	if !list && root != nil && hasServerForm(root) {
		cfg.Warnings = append(cfg.Warnings, SingleServerFormWarning)
	}
	cfg.Warnings = append(cfg.Warnings, cfg.identityWarnings()...)
	warnLegacyOnce(Path(dir), legacyTransversalWarnings(data))
	if len(cfg.SearchRoots) == 0 {
		// Absent `search_roots` key: both brand-new configs and files written
		// before this field existed default here, matching Default() (D906).
		cfg.SearchRoots = append([]string(nil), DefaultSearchRoots...)
	}
	if err := cfg.validateKBOptions(Path(dir)); err != nil {
		return nil, err
	}
	if err := cfg.validatePlugins(Path(dir)); err != nil {
		return nil, err
	}
	cfg.derived = LoadDerived(dir)
	cfg.consent = LoadConsent(dir)
	cfg.source = Path(dir)
	cfg.Servers = cfg.entries()
	if len(cfg.Servers) == 1 {
		cfg.renameSeedsToRun() // what was derived as <server>/<kb> is <kb>'s
	}
	if OnLoad != nil {
		if err := OnLoad(&cfg); err != nil {
			return nil, fmt.Errorf("clientconfig: %s: %w", Path(dir), err)
		}
	}
	return &cfg, nil
}

// SourcePath is the config file Load read c from, or "" for a Config not
// loaded from a file.
func (c *Config) SourcePath() string { return c.source }

// OnLoad is called with every config Load returns; cmd/cartographer sets it once
// to register server.ca_file with internal/client (which this package must not
// be imported by), so no caller of Load changes. An error fails the Load.
var OnLoad func(*Config) error

// CAFileEnv is the environment variable that sets the CA file for one run.
const CAFileEnv = "CARTOGRAPHER_CA_FILE"

// CAFileSource names where CAFile reads its path from: the environment
// variable when it is set, else the config key.
func (c *Config) CAFileSource() string {
	if strings.TrimSpace(os.Getenv(CAFileEnv)) != "" {
		return CAFileEnv
	}
	return "server.ca_file"
}

// CAFile returns the PEM file of the private CA that signed the server's
// certificate: CARTOGRAPHER_CA_FILE, else server.ca_file, with ~ and $HOME
// expanded. Empty means the system roots only. A relative path is an error
// naming the key.
func (c *Config) CAFile() (string, error) {
	key, p := c.CAFileSource(), ""
	if c != nil {
		p = c.CAFilePath
	}
	if v := strings.TrimSpace(os.Getenv(CAFileEnv)); v != "" {
		p = v
	}
	if p == "" {
		return "", nil
	}
	p = ExpandSymlinkPath(homeOrEmpty(), p)
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("%s %q must be an absolute path (~ and $HOME are expanded)", key, p)
	}
	return p, nil
}

// documentMapping is the top-level mapping of a parsed document, nil when the
// file is empty or not a mapping.
func documentMapping(doc *yaml.Node) *yaml.Node {
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	return doc.Content[0]
}

// Save writes cfg to dir, creating the directory if necessary.
//
// The user file is a yaml.Node round-trip of the existing one, not a marshal of
// a map: a map has no room for comments, so the previous implementation dropped
// every comment a person wrote on every save. Here the typed keys are set in
// place, unknown keys and comments stay where they are, and the settings schema
// then documents what is still undocumented (D747). A save that changes no
// setting leaves the file untouched. The server-owned caches go to the state
// file instead, so a sync does not rewrite the file a person edits.
func Save(dir string, cfg *Config) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("clientconfig: mkdir %s: %w", dir, err)
	}
	doc, err := yamlDocument(dir, cfg)
	if err != nil {
		return err
	}
	// The machine file first, then the state file: the approvals and the opt-outs
	// leave the YAML and the state file in this same save, so a failure here must
	// not cost the values.
	if _, err := writeMachineChanged(dir, cfg); err != nil {
		return err
	}
	if err := writeState(dir, cfg); err != nil {
		return err
	}
	// A change of form only loses nothing: what is on disk already names the
	// servers as cfg does, and a caller goes on, so the moves below still happen
	// (the state file just written forgets the old names).
	yamlErr := writeYAML(dir, doc, cfg.holdsLiteralToken())
	var unwritable *UnwritableError
	if yamlErr != nil && !(errors.As(yamlErr, &unwritable) && unwritable.FormOnly) {
		return yamlErr
	}
	// Only now: a save that failed leaves every file where its server, under the
	// old name, reads it.
	if cfg.renamedConsent {
		if err := SaveConsent(dir, cfg.Consent()); err != nil {
			return err
		}
	}
	if cfg.renamedDerived {
		if err := SaveDerived(dir, cfg.Derived()); err != nil {
			return err
		}
	}
	cfg.renamedConsent, cfg.renamedDerived = false, false
	if err := cfg.moveTokenFiles(dir); err != nil {
		return err
	}
	return yamlErr
}

// SaveWouldRewrite reports whether Save would change the bytes of the YAML file
// in dir, without writing anything: a dry run lists the rewrite only when there
// is one (#1268).
func SaveWouldRewrite(dir string, cfg *Config) (bool, error) {
	doc, err := yamlDocument(dir, cfg)
	if err != nil {
		return false, err
	}
	Schema.Render(doc)
	data, err := settingschema.Encode(doc)
	if err != nil {
		return false, fmt.Errorf("clientconfig: marshal: %w", err)
	}
	old, err := os.ReadFile(Path(dir))
	return err != nil || string(old) != string(data), nil
}

// yamlDocument is the document Save writes for cfg over what dir holds now.
func yamlDocument(dir string, cfg *Config) (*yaml.Node, error) {
	y := yamlConfig{
		Servers:      cfg.entries(),
		Placeholders: placeholderGroup{Paths: cfg.Paths, Ignored: cfg.IgnoredPaths},
		Plugins:      cfg.Plugins,

		ApprovalsMigrated: cfg.ApprovalsMigrated,
	}
	y.Defaults, y.Providers, y.KnowledgeBases = cfg.groups()
	// The defaults are not written: a file that never set search_roots keeps
	// getting whatever the defaults are (D906).
	if !slices.Equal(cfg.SearchRoots, DefaultSearchRoots) {
		y.Placeholders.SearchRoots = cfg.SearchRoots
	}
	// Emitted only when off: a default machine's file stays free of them.
	if !cfg.UsageScan {
		off := false
		y.UsageScan = &off
	}
	if cfg.UpdateCheckOff {
		off := false
		y.UpdateCheck = &off
	}
	existing, err := os.ReadFile(Path(dir))
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("clientconfig: read %s: %w", Path(dir), err)
	}
	if existing, err = migrateLayout(existing); err != nil {
		return nil, fmt.Errorf("clientconfig: %s: %w", Path(dir), err)
	}
	doc, err := buildDocument(existing, &y, cfg.Extra, cfg.keptLegacyKeys())
	if errors.Is(err, ErrUnparsable) {
		return nil, fmt.Errorf("clientconfig: %s: %w (fix it, or move it aside)", Path(dir), err)
	}
	if err != nil {
		return nil, err
	}
	// A key Load defaulted and nobody changed stays absent from the file.
	var old yaml.Node
	if yaml.Unmarshal(existing, &old) == nil {
		oldRoot := documentMapping(&old)
		root := documentMapping(doc)
		current := map[string]string{"server.url": cfg.ServerURL, "server.name": cfg.ServerName, "server.token": cfg.Token}
		first := func(d *yaml.Node) *yaml.Node {
			if l := lookup(d, "servers"); l != nil && l.Kind == yaml.SequenceNode && len(l.Content) > 0 {
				return l.Content[0]
			}
			return nil
		}
		for key, def := range cfg.loadDefaulted {
			leaf := strings.TrimPrefix(key, "server.")
			item := first(doc)
			if current[key] != def || root == nil || item == nil {
				continue
			}
			if was := first(&old); oldRoot != nil && was != nil && lookup(was, leaf) != nil {
				continue
			}
			if idx := pairIndex(item, leaf); idx >= 0 {
				removePair(doc, item, idx)
			}
		}
	}
	return doc, nil
}

// Assigned records that a command set the named keys (server.url, server.name,
// server.token) on purpose: Save then writes them even when the value equals the
// default Load applied, since an explicit choice must survive a later change of
// the default.
func (c *Config) Assigned(keys ...string) {
	for _, k := range keys {
		delete(c.loadDefaulted, k)
	}
}

// ApproveMCP records the exact descriptor hash for one source/name pair.
func (c *Config) ApproveMCP(sourceKB, name, hash string, at time.Time) error {
	return c.ApproveMCPContent(sourceKB, name, hash, "", at)
}

// ApproveMCPContent is ApproveMCP that also stores the approved text, the
// previous version the next approval diffs against.
func (c *Config) ApproveMCPContent(sourceKB, name, hash, content string, at time.Time) error {
	return c.ApproveMCPBound(sourceKB, name, hash, content, "", at)
}

// ApproveMCPBound is ApproveMCPContent that also records the secret binding
// (contract.SecretBinding) of the references the descriptor cites.
func (c *Config) ApproveMCPBound(sourceKB, name, hash, content, binding string, at time.Time) error {
	return c.ApproveBound(sourceKB, name, hash, "", content, binding, "", nil, at)
}

// ApproveBound is ApproveMCPBound that also records the resolved placeholder
// binding (contract.PlaceholderBinding) and entries of the artifact approved,
// and its approval hash ("" when it has none).
func (c *Config) ApproveBound(sourceKB, name, hash, approvalHash, content, binding, pathBinding string, pathTargets map[string]string, at time.Time) error {
	if sourceKB == "" || name == "" || hash == "" {
		return fmt.Errorf("clientconfig: invalid MCP approval")
	}
	// One entry per KB: the one under another of its names is replaced.
	for _, other := range c.approvalSpellings(sourceKB) {
		c.dropApproval(other, name)
	}
	sourceKB = c.approvalKey(sourceKB)
	c.dropApproval(sourceKB, name)
	if c.MCPApprovals == nil {
		c.MCPApprovals = make(map[string]map[string]MCPApproval)
	}
	if c.MCPApprovals[sourceKB] == nil {
		c.MCPApprovals[sourceKB] = make(map[string]MCPApproval)
	}
	a := MCPApproval{ContentHash: hash, ApprovedAt: at.UTC(), Content: content, SecretBinding: binding, ApprovalHash: approvalHash}
	if pathBinding != "" {
		a.PathBinding = pathBinding
		a.PathTargets = pathTargets
	}
	c.MCPApprovals[sourceKB][name] = a
	return nil
}

// ApprovedMCPHashes returns ApplyOptions' compact source/name → hash map.
func (c *Config) ApprovedMCPHashes() map[string]string {
	out := make(map[string]string)
	for stored, entries := range c.MCPApprovals {
		// Under every name the KB may have in a run.
		for _, source := range c.approvalSpellings(stored) {
			for name := range entries {
				_, approval, _ := c.ApprovalFor(source, name)
				key := "kb:" + source + "\x00" + name
				out[key] = approval.ContentHash
				if approval.ApprovalHash != "" {
					out[key+ApprovalHashKeySuffix] = approval.ApprovalHash
				}
				if approval.PathBinding != "" {
					out[key+PathBindingKeySuffix] = approval.PathBinding
					out[key+PathTargetsKeySuffix] = encodeTargets(approval.PathTargets)
				}
			}
		}
	}
	// A plugin's gated artifacts bind the placeholders they cite like a KB's.
	for name, e := range c.Plugins {
		if e.Approved != "" && e.PathBinding != "" {
			key := "plugin:" + name + "\x00plugin"
			out[key+PathBindingKeySuffix] = e.PathBinding
			out[key+PathTargetsKeySuffix] = encodeTargets(e.PathTargets)
		}
	}
	return out
}

// RemoveSigningKeys drops every key pinned for kbName, under each name of that
// KB, and reports whether there was one (#1282).
func (c *Config) RemoveSigningKeys(kbName string) bool {
	found := false
	for _, name := range c.approvalSpellings(kbName) {
		if _, ok := c.SigningKeys[name]; ok {
			delete(c.SigningKeys, name)
			found = true
		}
	}
	return found
}

// AddSigningKey pins key for kbName unless it is already present.
func (c *Config) AddSigningKey(kbName, key string) error {
	if kbName == "" || kbName != strings.TrimSpace(kbName) || key == "" || key != strings.TrimSpace(key) {
		return fmt.Errorf("clientconfig: invalid signing key pin")
	}
	if _, err := artifactsig.ParsePublicKey(key); err != nil {
		return fmt.Errorf("clientconfig: invalid signing key pin: %w", err)
	}
	if c.SigningKeys == nil {
		c.SigningKeys = make(map[string][]string)
	}
	if bare, qualified, ok := c.twin(kbName); ok {
		kbName = bare
		if len(c.SigningKeys[bare]) == 0 && len(c.SigningKeys[qualified]) > 0 {
			c.SigningKeys[bare] = slices.Clone(c.SigningKeys[qualified])
		}
	}
	for _, existing := range c.SigningKeys[kbName] {
		if existing == key {
			return nil
		}
	}
	c.SigningKeys[kbName] = append(c.SigningKeys[kbName], key)
	return nil
}

// HasAgent reports whether name is already listed in cfg.Agents.
func (c *Config) HasAgent(name string) bool {
	for _, a := range c.Agents {
		if a == name {
			return true
		}
	}
	return false
}

// AddAgent appends name to cfg.Agents if not already present.
func (c *Config) AddAgent(name string) {
	if !c.HasAgent(name) {
		c.Agents = append(c.Agents, name)
	}
}

// BoundKBs resolves which KBs a provider may receive (D169), and reports
// whether that answer comes from an explicit binding or from the default.
//
// This is the ONLY place the default is resolved: no caller may re-derive it
// by testing Clients or a returned slice for emptiness, because an explicit
// binding holding no KBs and an absent binding return the same empty slice and
// mean opposite things. A provider with no entry receives every known KB —
// today's behaviour, so an upgrade never strips artifacts from an already
// connected client; default-deny is what declaring an entry buys.
//
// An explicit binding resolves to its own KBs, then the stored lineage closure
// of each, minus Exclude (own KBs are never excluded), unless NoLineage: the
// closure is read from the derived state sync stored and never pulled here (the
// bridge and approve call this and never pull). The default and a `kbs: []`
// binding get no lineage.
//
// A caller that edits or prints the written list, or seeds a derivation from it
// (a lineage KB is never a seed), calls BoundOwnKBs; every caller that decides
// what the provider receives calls BoundKBs.
//
// The all marker (`kbs: all`, ClientBinding.FollowsServer) resolves exactly as
// the default does: KnownKBs, explicit false, no lineage (every readable mounted
// KB is already received, so a closure adds nothing). Every consumer reads
// explicit as "a named list", and for all of them following the server is the
// right answer for the marker; FollowsServer tells the two apart where the
// origin is shown. No caller tests the marker to decide a KB set.
//
// The returned slice is a copy: mutating it cannot corrupt the config.
func (c *Config) BoundKBs(provider string) (kbs []string, explicit bool) {
	own, explicit := c.BoundOwnKBs(provider)
	if !explicit {
		return own, false
	}
	b := c.Clients[provider]
	b.Exclude = c.RunNames(b.Exclude)
	if b.NoLineage || len(own) == 0 || len(c.derived.Lineage) == 0 {
		return own, true
	}
	kbs = own
	for _, seed := range own {
		for _, k := range c.derived.Lineage[seed].Closure {
			if !containsString(kbs, k) && !containsString(b.Exclude, k) {
				kbs = append(kbs, k)
			}
		}
	}
	return kbs, true
}

// BoundOwnKBs is the KB list of provider as written, with no lineage: what
// BoundKBs returned before lineage existed. The default and the all marker are
// every known KB.
func (c *Config) BoundOwnKBs(provider string) (kbs []string, explicit bool) {
	// Presence of the `kbs` key decides, not presence of the entry: an entry
	// with only config_dirs (D755) is not a binding.
	if binding, ok := c.Clients[provider]; ok && binding.Explicit() {
		return c.RunNames(append([]string(nil), binding.KBs...)), true
	}
	return append([]string(nil), c.KnownKBs...), false
}

// FollowsServer reports whether provider holds the all marker (`kbs: all`).
func (c *Config) FollowsServer(provider string) bool {
	return c.Clients[provider].FollowsServer
}

// BindAll records the all marker for provider: it replaces the list (or the
// default) and the lineage keys that went with it, and keeps what is not a KB
// binding (config_dirs, access, allow_symlinks).
func (c *Config) BindAll(provider string) error {
	if provider == "" || provider != strings.TrimSpace(provider) {
		return fmt.Errorf("clientconfig: invalid provider name %q", provider)
	}
	if c.Clients == nil {
		c.Clients = make(map[string]ClientBinding)
	}
	b := c.Clients[provider]
	b.KBs, b.KBsSet, b.NoLineage, b.Exclude = nil, false, false, nil
	b.FollowsServer = true
	c.Clients[provider] = b
	return nil
}

// ProviderLineage is the KBs BoundKBs adds to provider's written list, in
// resolution order (none for the default).
func (c *Config) ProviderLineage(provider string) []string {
	own, explicit := c.BoundOwnKBs(provider)
	if !explicit {
		return nil
	}
	eff, _ := c.BoundKBs(provider)
	var out []string
	for _, k := range eff {
		if !containsString(own, k) {
			out = append(out, k)
		}
	}
	return out
}

// SetProviderLineage sets the lineage opt-outs of an explicit provider binding,
// replacing the ones it had (a KB both bound and excluded is an error).
func (c *Config) SetProviderLineage(provider string, noLineage bool, exclude []string) error {
	b, ok := c.Clients[provider]
	if !ok || !b.Explicit() {
		return fmt.Errorf("clientconfig: provider %q has no explicit KB list: there is no lineage to opt out of", provider)
	}
	var ex []string
	for _, kb := range exclude {
		if !validKBName(kb) {
			return fmt.Errorf("clientconfig: invalid KB name %q in exclude", kb)
		}
		if containsString(b.KBs, kb) {
			return fmt.Errorf("clientconfig: KB %q is both bound and excluded: drop it from one of the two", kb)
		}
		if !containsString(ex, kb) {
			ex = append(ex, kb)
		}
	}
	b.NoLineage, b.Exclude = noLineage, ex
	c.Clients[provider] = b
	return nil
}

// Bind adds kb to provider's binding, creating the binding if the provider had
// none — which converts it from "receives every known KB" to "receives only
// this one". Callers must say so in their output. Adding a KB that is already
// bound is a no-op.
//
// A kb absent from KnownKBs is deliberately NOT an error: the KB may be mounted
// later, and configuring must not require a reachable server. Callers that can
// check report it as a warning.
func (c *Config) Bind(provider, kb string) error {
	if provider == "" || provider != strings.TrimSpace(provider) {
		return fmt.Errorf("clientconfig: invalid provider name %q", provider)
	}
	if !validKBName(kb) {
		return fmt.Errorf("clientconfig: invalid KB name %q", kb)
	}
	if c.Clients == nil {
		c.Clients = make(map[string]ClientBinding)
	}
	binding := c.Clients[provider]
	// The marker is replaced by the list [kb], with no lineage keys: it had none.
	binding.FollowsServer = false
	for _, existing := range binding.KBs {
		if existing == kb {
			return nil
		}
	}
	if containsString(binding.Exclude, kb) {
		return fmt.Errorf("clientconfig: KB %q is in the exclude list of provider %q: `client bind %s <kbs>` replaces the options (add --exclude <the others> to keep some), so it is the way to bind it", kb, provider, provider)
	}
	binding.KBs = append(binding.KBs, kb)
	binding.KBsSet = true
	c.Clients[provider] = binding
	return nil
}

// Unbind removes kb from provider's binding. Removing the last name leaves the
// entry in place holding an empty list — "no KBs" — because deleting it would
// silently restore "receives every known KB". ResetBinding is the explicit way
// back. Unbinding a pair that is not bound is a silent no-op, matching
// RevokeMCP.
func (c *Config) Unbind(provider, kb string) error {
	if provider == "" || kb == "" {
		return fmt.Errorf("clientconfig: invalid unbind (provider %q, kb %q)", provider, kb)
	}
	binding, ok := c.Clients[provider]
	if !ok || !binding.Explicit() {
		return nil
	}
	kept := make([]string, 0, len(binding.KBs))
	for _, existing := range binding.KBs {
		if c.RunName(existing) != c.RunName(kb) {
			kept = append(kept, existing)
		}
	}
	binding.KBs = kept
	binding.KBsSet = true
	c.Clients[provider] = binding
	return nil
}

// SetAccess records provider's connection profile (AccessReadMin), creating an
// entry that is not an explicit KB binding when the provider had none.
func (c *Config) SetAccess(provider, access string) error {
	if provider == "" || provider != strings.TrimSpace(provider) {
		return fmt.Errorf("clientconfig: invalid provider name %q", provider)
	}
	if access != AccessReadMin {
		return fmt.Errorf("clientconfig: invalid access %q: the only value is %q", access, AccessReadMin)
	}
	if c.Clients == nil {
		c.Clients = make(map[string]ClientBinding)
	}
	b := c.Clients[provider]
	b.Access = access
	c.Clients[provider] = b
	return nil
}

// validSymlinkEntry: an allow_symlinks entry is absolute or starts with a home
// prefix, holds no control character (it is printed to terminals) and is not a
// root: ~, $HOME, / or the home directory itself (home, dir).
func validSymlinkEntry(e string, homes ...string) bool {
	if e == "" || strings.IndexFunc(e, unicode.IsControl) >= 0 {
		return false
	}
	for _, seg := range strings.FieldsFunc(e, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return false
		}
	}
	if !(e == "~" || e == "$HOME" || strings.HasPrefix(e, "~/") || strings.HasPrefix(e, "$HOME/") || filepath.IsAbs(e)) {
		return false
	}
	for _, h := range homes {
		if h != "" && normSymlink(h, e) == filepath.Clean(h) {
			return false
		}
	}
	n := normSymlink("/", e)
	return filepath.Dir(n) != n // a filesystem root has no parent
}

// ValidSymlinkEntry reports whether e is acceptable as an allow_symlinks entry
// when home is the client's home directory.
func ValidSymlinkEntry(home, e string) bool { return validSymlinkEntry(e, home, homeOrEmpty()) }

// normSymlink is the comparison form of an entry: expanded, then cleaned.
func normSymlink(home, e string) string { return filepath.Clean(ExpandSymlinkPath(home, e)) }

func homeOrEmpty() string {
	h, _ := os.UserHomeDir()
	return h
}

func dedupeSymlinks(home string, in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range in {
		if k := normSymlink(home, e); !seen[k] {
			seen[k] = true
			out = append(out, e)
		}
	}
	return out
}

// ExpandSymlinkPath expands a leading ~ or $HOME against home.
func ExpandSymlinkPath(home, e string) string {
	switch {
	case e == "~" || e == "$HOME":
		return home
	case strings.HasPrefix(e, "~/"):
		return filepath.Join(home, e[2:])
	case strings.HasPrefix(e, "$HOME/"):
		return filepath.Join(home, e[6:])
	}
	return e
}

// AllowedSymlinks returns provider's allow_symlinks entries as written.
func (c *Config) AllowedSymlinks(provider string) []string {
	return c.Clients[provider].AllowSymlinks
}

// SetAllowSymlink adds path to provider's allow_symlinks (idempotent: entries
// are compared expanded and cleaned), creating an entry that is not an explicit
// KB binding when there was none.
func (c *Config) SetAllowSymlink(provider, path string) {
	if c.Clients == nil {
		c.Clients = make(map[string]ClientBinding)
	}
	b := c.Clients[provider]
	b.AllowSymlinks = dedupeSymlinks(homeOrEmpty(), append(b.AllowSymlinks, path))
	c.Clients[provider] = b
}

// UnsetAllowSymlink removes path (compared expanded and cleaned) from
// provider's allow_symlinks and reports whether an entry was found; an entry
// left with nothing at all is dropped, as ResetBinding does.
func (c *Config) UnsetAllowSymlink(provider, path string) bool {
	b, ok := c.Clients[provider]
	if !ok {
		return false
	}
	home := homeOrEmpty()
	var kept []string
	found := false
	for _, e := range b.AllowSymlinks {
		if normSymlink(home, e) == normSymlink(home, path) {
			found = true
			continue
		}
		kept = append(kept, e)
	}
	b.AllowSymlinks = kept
	// The marker is a binding: dropping it would silently turn `all` into the default.
	if !b.Explicit() && !b.FollowsServer && len(b.ConfigDirs) == 0 && b.Access == "" && len(kept) == 0 {
		delete(c.Clients, provider)
		if len(c.Clients) == 0 {
			c.Clients = nil
		}
		return found
	}
	c.Clients[provider] = b
	return found
}

// ResetBinding deletes provider's binding, returning it to the default (every
// known KB). Missing entries are a no-op.
func (c *Config) ResetBinding(provider string) {
	// config_dirs is not part of the KB binding (D755): keep it.
	// access is the connection's profile (D1184), not a KB binding: keep it too.
	if b, ok := c.Clients[provider]; ok && (len(b.ConfigDirs) > 0 || b.Access != "" || len(b.AllowSymlinks) > 0) {
		// KBs, the all marker, NoLineage and Exclude go with the binding.
		c.Clients[provider] = ClientBinding{ConfigDirs: b.ConfigDirs, Access: b.Access, AllowSymlinks: b.AllowSymlinks}
		return
	}
	delete(c.Clients, provider)
	if len(c.Clients) == 0 {
		c.Clients = nil
	}
}

// TargetDir returns the directory where the client config (and generated
// provider configs) should be written: always the user's home directory.
// A single machine-wide connection avoids drift between per-project configs
// (e.g. a provider connected in one repo but not another).
func TargetDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("clientconfig: resolve home dir: %w", err)
	}
	return home, nil
}

// dropUnsupportedProviders removes every provider name the registry no longer
// knows from the agents list, the per-provider bindings, scopes and workspace
// bindings, and records the names in Unsupported (D898).
//
// A name the registry cannot resolve must never reach code that turns it into a
// directory or a prune: a removed client leaves configurations naming it, and the generic answer is to skip it, not to guess. It
// is a rule about the registry, not about one provider, so the next removal is
// covered by the same path. keep names providers that are registered later
// and must survive this pass (nil today); while PluginProvidersComplete says
// false nothing is dropped. No file is touched here.
func (c *Config) dropUnsupportedProviders(keep map[string]bool) {
	if !PluginProvidersComplete(c.Plugins) {
		// A provider a plugin declares may be missing from the registry only
		// because its store could not be read: dropping it would delete the
		// agent and its lock section for good.
		return
	}
	known := func(name string) bool {
		if keep[name] {
			return true
		}
		_, ok := configurator.Lookup(configurator.Provider(name))
		return ok
	}
	seen := map[string]bool{}
	kept := c.Agents[:0:0]
	for _, a := range c.Agents {
		if known(a) {
			kept = append(kept, a)
		} else {
			seen[a] = true
		}
	}
	c.Agents = kept
	for name := range c.Clients {
		if !known(name) {
			seen[name] = true
			delete(c.Clients, name)
		}
	}
	for name := range c.Scopes {
		if !known(name) {
			seen[name] = true
			delete(c.Scopes, name)
		}
	}
	for name := range c.UnboundModes {
		if name != UnboundDefault && !known(name) {
			seen[name] = true
			delete(c.UnboundModes, name)
		}
	}
	for name := range c.Workspaces {
		if !known(name) {
			seen[name] = true
			delete(c.Workspaces, name)
		}
	}
	for name := range seen {
		c.Unsupported = append(c.Unsupported, name)
	}
	sort.Strings(c.Unsupported)
}

// The suffixes the stored placeholder binding travels under in the map
// ApprovedMCPHashes returns (provisioning.PathBindingKeySuffix and
// PathTargetsKeySuffix are the same strings; a test keeps them equal).
const (
	PathBindingKeySuffix = "\x00path-binding"
	PathTargetsKeySuffix = "\x00path-targets"
	// ApprovalHashKeySuffix carries the stored approval hash of an entry.
	ApprovalHashKeySuffix = "\x00approval-hash"
)

func encodeTargets(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

// NoRoutedEndpointError is what `call`, the plugin runner and `mcp exec` answer
// when cfg records no routed endpoint. It names what records it: `connect`
// (`sync` returns before the topology refresh when no agent is connected, so
// advising it there sends the user in a circle).
func NoRoutedEndpointError(cfg *Config) error {
	if len(cfg.Agents) == 0 {
		return errors.New("no routed endpoint is recorded for this client and no agent is connected: run `cartographer connect <provider>` against a server with the routed endpoint (it records the endpoint; `cartographer sync` only refreshes it for a connected client)")
	}
	return errors.New("the server has no routed endpoint recorded: run `cartographer sync`; if it still fails, the server does not offer one (it needs a version with the routed endpoint)")
}
