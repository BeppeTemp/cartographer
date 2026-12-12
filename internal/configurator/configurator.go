// Package configurator generates the MCP configuration of each agent client:
// Claude Code, Codex CLI, Kiro, OpenCode, Antigravity, Crush, GitHub Copilot (CLI and VS Code).
package configurator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/defaults"
	"github.com/BeppeTemp/cartographer/internal/jsonorder"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// ServerConfig holds the MCP server configuration. The client always talks to the
// server over HTTP (see D37): there is no stdio transport option.
type ServerConfig struct {
	Name        string
	URL         string
	AuthEnabled bool
	TokenEnv    string
	// Author is the writer identity, "Name <email>", the entry sends as the
	// Cartographer-Author header, so the server authors this client's commits
	// with it (D904). Empty sends none, and the server falls back to the token.
	Author string
}

// DefaultConfig returns a ServerConfig with reasonable defaults.
func DefaultConfig() *ServerConfig {
	return &ServerConfig{
		Name:        "cartographer",
		URL:         defaults.DefaultMCPURL,
		AuthEnabled: false,
		TokenEnv:    "CARTOGRAPHER_TOKENS",
	}
}

// ServerSpec is the provider-neutral description of a single MCP server's
// transport config (D69): the shared core EmitServer renders for any given
// provider, used both for Cartographer's own entry (Emit, via ServerConfig.toSpec
// below) and for third-party servers distributed by a KB (internal/provisioning
// "mcp" artifact kind — see internal/provisioning/contract/mcpspec.go and mcpsettings.go).
//
// A header value that carries a secret references the client's own
// environment via a "${VAR}" placeholder (translated to each provider's native
// syntax by the per-provider emitters below) — never the literal secret:
// enforced upstream by internal/provisioning's KB-side validator for
// third-party servers, and true by construction for Cartographer's own
// Authorization (toSpec below). The one literal value is Cartographer's own
// Cartographer-Author (D904): no secret, and encoded by client.EncodeAuthor so
// that no client reads it as a placeholder.
type ServerSpec struct {
	Type    string // "http" or "stdio"
	URL     string
	Command string
	Args    []string
	Headers map[string]string
	Env     map[string]string
	// PassEnv names variables the client must hand on from its own environment
	// to a stdio server. Most clients start the child with their full
	// environment and need nothing; Codex filters it and lists the variables in
	// `env_vars` (D737). Never a value: a secret is not written into a config.
	PassEnv []string
	// EntryTools marks Cartographer's own entry (set by toSpec and by the
	// bridge spec): a client with a per-tool pin in its config, Pi today, keeps
	// the entry tools in view and leaves the rest of the server in the
	// client's default exposure (entrytools.go). A third-party server of a KB
	// "mcp" artifact leaves it false and keeps what its emitter always wrote.
	EntryTools bool
}

// Spec is the exported form of toSpec, for callers that write the entry into a
// file the emitter does not know (a workspace's project cell, D717).
func (cfg *ServerConfig) Spec() ServerSpec { return cfg.toSpec() }

// toSpec converts cfg into the provider-neutral ServerSpec EmitServer consumes.
func (cfg *ServerConfig) toSpec() ServerSpec {
	spec := ServerSpec{Type: "http", URL: cfg.URL, EntryTools: true}
	if cfg.AuthEnabled {
		spec.Headers = map[string]string{
			"Authorization": "Bearer ${" + cfg.TokenEnv + "}",
		}
	}
	if cfg.Author != "" {
		if spec.Headers == nil {
			spec.Headers = map[string]string{}
		}
		spec.Headers[client.AuthorHeader] = client.EncodeAuthor(cfg.Author)
	}
	return spec
}

// Provider identifies the LLM provider.
type Provider string

const (
	ProviderClaudeCode  Provider = "claude"
	ProviderCodex       Provider = "codex"
	ProviderKiro        Provider = "kiro"
	ProviderOpenCode    Provider = "opencode"
	ProviderAntigravity Provider = "antigravity"
	ProviderCrush       Provider = "crush"
	// ProviderCopilot is GitHub Copilot: the `copilot` CLI (D676) and Copilot in
	// VS Code, Copilot harness (D1864).
	ProviderCopilot Provider = "copilot"
	// ProviderPi is Pi, the `pi` binary of @earendil-works/pi-coding-agent.
	ProviderPi Provider = "pi"
	// ProviderCline is Cline, the VS Code extension and the `cline` CLI; not
	// other builds derived from it.
	ProviderCline Provider = "cline"
)

// EmitResult contains the generated config for a provider.
type EmitResult struct {
	Provider Provider
	FilePath string // path relative to baseDir where the file should be written
	// AbsolutePath is populated by Apply with the exact filesystem path it
	// wrote (or would write in dry-run mode). FilePath remains relative because
	// emitters and Remove use it to locate provider-native config files.
	AbsolutePath string
	// Content is the file content to write for JSON-format providers (claude,
	// kiro, opencode). For TOML-format providers (codex, FilePath ends in
	// ".toml") it is instead just the body of the Cartographer-managed block —
	// Apply/Remove wrap it with codexMCPBlockBegin/End and merge it into the
	// file via blocktext, never touching the rest of a hand-curated
	// config.toml (see D58).
	Content []byte
	// Warnings holds non-fatal messages about parts of the spec that this
	// provider cannot represent natively (D69 — e.g. Codex's config.toml only
	// exposes bearer_token_env_var for auth, not arbitrary headers) and so were
	// dropped rather than silently guessed. Nil unless populated; empty for
	// every one of Cartographer's own EmitAll calls today, since both its own
	// headers are representable: Authorization as "Bearer ${VAR}", and the
	// literal Cartographer-Author (D904).
	// Surfaced by callers (internal/provisioning's "mcp" Apply path) instead of
	// failing.
	Warnings []string
	// FileGlob is set instead of FilePath for a plugin provider whose MCP file
	// holds a `*` (Descriptor.MCPConfigGlob): Apply writes the entry into every
	// existing match under baseDir. FilePath is empty then, so nothing joins a
	// literal `*`.
	FileGlob string
	// MCPServerPath is the JSON path, relative to the file's root, at which the
	// emitter placed its server entry when the provider reads more than one
	// shape (OpenCode: "mcp"."servers" or the V1 "mcp"). Apply and the KB
	// descriptor path pass it to MergeMCPEmission, so the merge never has to
	// guess a shape from the content — a V1 entry legitimately named "servers"
	// would look like the native section (D2056). Empty for a single-shape
	// provider.
	MCPServerPath []string
	// MCPShapeUnknown is set when the emitter wrote the native OpenCode shape
	// only as a default, because the installed major could not be read. The
	// merge then keeps the shape a server already has on disk
	// (MergeMCPEmissionShaped), so a 1.x install is not stripped of its flat
	// entry by a sync that could not run the client.
	MCPShapeUnknown bool
	// viaGlob marks one expansion of a FileGlob result: the stale files are
	// removed once, after all of them.
	viaGlob bool
}

// ErrMCPNameUnrepresentable marks an emitter refusing a server name the client
// cannot carry without ambiguity: OpenCode 1.x reads "mcp"."servers" and
// "mcp"."timeout" as its own section, so a server by those names has no V1
// shape that a reader could tell from the section (D2056). A caller may turn it
// into a warning and skip the entry (a KB descriptor) or fail loudly (the
// user's own entry).
var ErrMCPNameUnrepresentable = errors.New("the client cannot represent this MCP server name")

// EmitOptions carries the client facts the provider-neutral ServerSpec cannot:
// today only the installed OpenCode's major version, because its two majors read
// a different shape of the same MCP section (D2056).
type EmitOptions struct {
	// OpenCodeMajor is the installed OpenCode's major version, 0 when it could
	// not be read: 2 and later read the native "mcp"."servers", 1.x the V1 flat
	// "mcp". Unknown writes the newest shape, as D719 does for the hook plugin.
	OpenCodeMajor int
}

// EmitOption sets one field of EmitOptions. The variadic form keeps every caller
// that knows nothing about the client at the native shape, the one a current
// client reads.
type EmitOption func(*EmitOptions)

// ForOpenCodeMajor records the installed OpenCode's major version.
func ForOpenCodeMajor(major int) EmitOption {
	return func(o *EmitOptions) { o.OpenCodeMajor = major }
}

// emitOptions folds the options of one call; none means the native shapes.
func emitOptions(opts []EmitOption) EmitOptions {
	var o EmitOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// Emit generates the configuration for Cartographer's own MCP entry (cfg) for
// the specified provider — a thin wrapper over EmitServer (see ServerSpec/
// toSpec above), kept so `cartographer connect` and configurator's own
// Apply/Remove don't need to know about ServerSpec at all.
func Emit(cfg *ServerConfig, provider Provider, opts ...EmitOption) (*EmitResult, error) {
	return EmitServer(cfg.Name, cfg.toSpec(), provider, opts...)
}

// EmitServer generates the config file contents that materialize an MCP server
// named name with spec, for provider — the provider-neutral core shared by
// Emit (Cartographer's own entry) and internal/provisioning's "mcp" artifact
// kind (D69, third-party servers distributed by a KB — see
// internal/provisioning/mcpsettings.go, registerMCPServer/removeMCPServer).
func EmitServer(name string, spec ServerSpec, provider Provider, opts ...EmitOption) (*EmitResult, error) {
	if err := validateServerSpec(name, spec); err != nil {
		return nil, err
	}
	d, ok := Lookup(provider)
	if !ok {
		return nil, fmt.Errorf("unknown provider: %s", provider)
	}
	return d.emit(name, spec, emitOptions(opts))
}

// serverNamePattern is what a server name may be, so that the JSON and TOML
// emitters agree: a bare TOML key needs exactly this alphabet.
var serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// validateServerSpec keeps direct EmitServer callers from silently dropping
// incompatible transport fields. KB descriptors receive stricter validation in
// provisioning; this is the final emitter boundary for every caller.
func validateServerSpec(name string, spec ServerSpec) error {
	if !serverNamePattern.MatchString(name) {
		return fmt.Errorf("mcp %q: the server name must be letters, digits, '_' or '-': it is an entry key, a tool prefix and a URL part, and a space, quote or dot breaks the TOML and JSON entries", name)
	}
	if specHoldsSecretRef(spec) {
		// A reference is resolved at start by `cartographer mcp exec`; a client
		// file holding one would carry text the client expands to nothing.
		return fmt.Errorf("mcp %q: a ${secret:...} or ${keychain:...} reference never reaches a client entry: it is resolved by `cartographer mcp exec`", name)
	}
	switch spec.Type {
	case "http":
		if spec.Command != "" || len(spec.Args) != 0 {
			return fmt.Errorf("mcp %q: http transport rejects command and args", name)
		}
	case "stdio":
		if spec.Command == "" {
			return fmt.Errorf("mcp %q: stdio transport requires command", name)
		}
		if spec.URL != "" || len(spec.Headers) != 0 {
			return fmt.Errorf("mcp %q: stdio transport rejects url and headers", name)
		}
	default:
		return fmt.Errorf("mcp %q: unsupported transport %q", name, spec.Type)
	}
	return nil
}

func specHoldsSecretRef(spec ServerSpec) bool {
	values := append([]string{spec.URL}, spec.Args...)
	for _, m := range []map[string]string{spec.Headers, spec.Env} {
		for _, v := range m {
			values = append(values, v)
		}
	}
	for _, v := range values {
		if strings.Contains(v, "${secret:") || strings.Contains(v, "${keychain:") {
			return true
		}
	}
	return false
}

// EmitAll generates the configuration for all providers.
func EmitAll(cfg *ServerConfig) ([]*EmitResult, error) {
	providers := ProviderList()
	results := make([]*EmitResult, 0, len(providers))
	for _, p := range providers {
		r, err := Emit(cfg, p)
		if err != nil {
			return nil, fmt.Errorf("emit %s: %w", p, err)
		}
		results = append(results, r)
	}
	return results, nil
}

// Apply writes the emitted files into baseDir and returns their absolute paths
// — or, if dryRun=true, the paths that would be written, without
// writing anything. Apply does not print anything: callers that want CLI-style
// "wrote <path>" output (cmdConnect) render it themselves from the returned
// paths, so callers that must not touch stdout can ignore it.
// Creates required directories. If the target file already exists, Apply merges
// the new entry into it non-destructively.
func Apply(results []*EmitResult, baseDir string, dryRun bool) ([]string, error) {
	written := make([]string, 0, len(results))
	absoluteBaseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return written, fmt.Errorf("resolve base directory %s: %w", baseDir, err)
	}
	// A destination that is a symlink, or has a symlinked directory component
	// under baseDir, is refused for that result only (safewrite.ErrSymlinkDestination,
	// D148): the others are still written, and the refusals come back joined
	// after them. A dry run refuses too, so it reports what the real run does.
	var refused []error
	for _, r := range results {
		if r.FileGlob != "" {
			w, rf, err := applyGlob(r, absoluteBaseDir, dryRun)
			written = append(written, w...)
			refused = append(refused, rf...)
			if err != nil {
				return written, err
			}
			continue
		}
		fullPath := filepath.Join(absoluteBaseDir, r.FilePath)
		r.AbsolutePath = fullPath
		if err := safewrite.CheckPath(absoluteBaseDir, fullPath); err != nil {
			refused = append(refused, err)
			continue
		}
		noteOpenCodeJSONC(r, fullPath)
		if dryRun {
			for _, l := range safewrite.FollowedLinks(absoluteBaseDir, fullPath) {
				note := fmt.Sprintf("would write through symlink %q -> %q", l.Path, l.Target)
				if !slices.Contains(r.Warnings, note) {
					r.Warnings = append(r.Warnings, note)
				}
			}
			written = append(written, r.AbsolutePath)
			migrateLegacyOpenCode(r, absoluteBaseDir, true)
			continue
		}
		// The path was checked by safewrite.CheckPath above. Every directory this
		// makes is recorded in the ledger (D2409 amended).
		madeDirs, mkErr := safewrite.MkdirAllNoFollowCreated(absoluteBaseDir, filepath.Dir(fullPath), 0o755)
		if len(madeDirs) > 0 {
			_ = NoteCreatedDirs(absoluteBaseDir, madeDirs)
		}
		if mkErr != nil {
			return written, fmt.Errorf("mkdir %s: %w", filepath.Dir(fullPath), mkErr)
		}

		// TOML providers (codex): merge via the marker-delimited managed block
		// instead of parsing/re-serializing the user's hand-curated config.toml
		// (D58) — see EmitResult.Content's doc comment.
		if filepath.Ext(fullPath) == ".toml" {
			// A file that is not TOML is refused as the JSON ones are: Codex
			// cannot read it, and a block appended to it would hide that (#2195).
			if raw, err := os.ReadFile(fullPath); err == nil {
				if synErr := CheckTOMLSyntax(string(stripBOM(raw))); synErr != nil {
					return written, unusableTOML(fullPath, synErr)
				}
			}
			// Codex's rewrite can leave one marker of the block alone, far from
			// its table: that line goes, and the adoption below takes the table
			// by its key (D2474).
			if r.Provider == ProviderCodex {
				repaired, err := RepairCodexLoneMarker(absoluteBaseDir, fullPath, codexMCPBlockBegin, codexMCPBlockEnd)
				if err != nil {
					return written, fmt.Errorf("reconcile %s: %w", fullPath, err)
				}
				if repaired {
					r.Warnings = append(r.Warnings,
						"codex: removed a lone Cartographer MCP marker line left by Codex's own config.toml rewrite")
				}
			}
			// A corrupted block is refused before the reconcile steps below edit
			// the file around it: blocktext.Write would refuse it anyway (#1502).
			if err := blocktext.CheckFile(fullPath, codexMCPBlockBegin, codexMCPBlockEnd); err != nil {
				return written, fmt.Errorf("write %s: %w", fullPath, err)
			}
			// Codex may have written its own tables (e.g. [hooks.state.*]
			// trusted-hash bookkeeping) inside the managed block, positionally
			// after the last table it found in the file: relocate them out of
			// the block before rewriting it, or they would be destroyed (D126).
			evicted, err := EvictForeignTablesFromBlock(fullPath, codexMCPBlockBegin, codexMCPBlockEnd, string(r.Content))
			if err != nil {
				return written, fmt.Errorf("reconcile %s: %w", fullPath, err)
			}
			for _, key := range evicted {
				r.Warnings = append(r.Warnings, fmt.Sprintf(
					"codex: moved a Codex-owned [%s] table out of the managed block so it would not be lost on rewrite", key))
			}

			// Codex rewrites config.toml behind our back and drops the markers
			// with every other comment: adopt the tables it left orphaned
			// before writing the block, or they would become duplicate keys
			// (D99).
			adopted, err := AdoptCodexOrphanTables(fullPath, CodexMCPTableOwner(string(r.Content)))
			if err != nil {
				return written, fmt.Errorf("reconcile %s: %w", fullPath, err)
			}
			for _, key := range adopted {
				r.Warnings = append(r.Warnings, fmt.Sprintf(
					"codex: removed a stale [%s] table left outside the managed block by Codex's own config.toml rewrite (it would have been a duplicate key)", key))
			}
			before := readBounded(fullPath)
			if err := blocktext.Write(absoluteBaseDir, fullPath, codexMCPBlockBegin, codexMCPBlockEnd, string(r.Content)); err != nil {
				return written, fmt.Errorf("write %s: %w", fullPath, err)
			}
			changed := string(before) != string(readBounded(fullPath))
			// A match of a pattern counts only when its bytes changed: applyGlob
			// removes the stale files when anything was written.
			if changed || !r.viaGlob {
				written = append(written, r.AbsolutePath)
			}
			if !r.viaGlob && changed {
				r.Warnings = append(r.Warnings, removeStale(r.Provider, absoluteBaseDir)...)
			}
			continue
		}

		var (
			wrote   bool
			created bool
			err     error
		)
		// A client saves its own state into the file we merge into (#2639): when
		// it changes between our read and the rename the write is not made, the
		// merge is redone once from the new bytes, and a second change is a
		// refusal rather than a lost write.
		for attempt := 0; ; attempt++ {
			var content, existing []byte
			var existed bool
			content, existing, existed, created, err = mergeForWrite(r, fullPath, absoluteBaseDir, attempt > 0)
			if err != nil && !errors.Is(err, safewrite.ErrChangedUnderneath) {
				return written, err
			}
			// err set here: the file was torn or changed at the read, handled
			// like a change at the rename.
			switch {
			case err != nil:
			case filepath.Ext(fullPath) != ".json":
				wrote, err = safewrite.WriteFileAtomicNoFollowChanged(absoluteBaseDir, fullPath, content, 0o644)
			default:
				wrote, err = safewrite.WriteFileAtomicNoFollowIfUnchanged(absoluteBaseDir, fullPath, content, 0o644, existing, existed)
			}
			if errors.Is(err, safewrite.ErrChangedUnderneath) {
				if attempt == 0 {
					continue
				}
				return written, newChangedConfig(fullPath)
			}
			break
		}
		if err != nil {
			return written, fmt.Errorf("write %s: %w", fullPath, err)
		}
		if d, ok := Lookup(r.Provider); ok && d.DeleteOnlyIfCreated {
			if err := noteEmitted(absoluteBaseDir, r, created); err != nil {
				return written, fmt.Errorf("record %s: %w", fullPath, err)
			}
		}
		// Only a real write is reported: a config that already held these bytes
		// was not touched (#1502).
		if wrote {
			written = append(written, r.AbsolutePath)
			if !r.viaGlob {
				r.Warnings = append(r.Warnings, removeStale(r.Provider, absoluteBaseDir)...)
			}
		}
		migrateLegacyOpenCode(r, absoluteBaseDir, false)
	}
	return written, errors.Join(refused...)
}

// tornRead reports whether path stops holding bad within a few milliseconds:
// the length of a client's in-place truncate-then-write.
func tornRead(path string, bad []byte) bool {
	for range 3 {
		time.Sleep(5 * time.Millisecond)
		if cur, err := os.ReadFile(path); err != nil || !bytes.Equal(cur, bad) {
			return true
		}
	}
	return false
}

// afterMergeRead is a test seam: it runs between the read of a client config and
// its write, where a client's own save lands (#2639).
var afterMergeRead = func() {}

// mergeForWrite returns what Apply writes to fullPath: for a JSON file r.Content
// merged non-destructively into the file as it is now (existing, existed), else
// r.Content as it is (a SKILL.md is always overwritten).
func mergeForWrite(r *EmitResult, fullPath, absoluteBaseDir string, retry bool) (content, existing []byte, existed, created bool, err error) {
	content = r.Content
	if filepath.Ext(fullPath) != ".json" {
		return content, nil, false, false, nil
	}
	existing, rerr := os.ReadFile(fullPath)
	afterMergeRead()
	if os.IsNotExist(rerr) {
		return content, nil, false, true, nil
	}
	if rerr != nil {
		// EACCES, EIO, a lock held by an antivirus: replacing the file with
		// our sole entry would cut $HOME/.claude.json down to nothing
		// (#1502). Not read means not merged means not written.
		return nil, nil, false, false, fmt.Errorf("read %s: %w", fullPath, rerr)
	}
	merged, mergeErr := mergeJSON(existing, r.Content, r.Provider, r.MCPServerPath, r.MCPShapeUnknown)
	if errors.Is(mergeErr, ErrMCPSectionUnusable) {
		return nil, nil, false, false, fmt.Errorf("%s: %w", fullPath, mergeErr)
	}
	if mergeErr != nil {
		// A client that rewrites its file in place leaves it empty or half
		// written for a moment: a file that parses differently a moment later,
		// or that was valid at the first read, was changed, not invalid (#2639).
		if tornRead(fullPath, existing) || retry {
			return nil, nil, false, false, fmt.Errorf("%w: %s", safewrite.ErrChangedUnderneath, fullPath)
		}
		return nil, nil, false, false, unusableJSON(fullPath, mergeErr)
	}
	var cur map[string]any
	if json.Unmarshal(stripBOM(existing), &cur) == nil {
		names := ServerNamesIn(cur, r.Provider)
		if err := ReconcileCreated(absoluteBaseDir, r.FilePath, func(o string) bool { return names[o] }); err != nil {
			return nil, nil, false, false, fmt.Errorf("record %s: %w", fullPath, err)
		}
	}
	return merged, existing, true, false, nil
}

// noteOpenCodeJSONC adds a warning when r is about to create OpenCode's
// opencode.json next to an existing opencode.jsonc (#2195). OpenCode reads both
// and merges them, so this is a working setup; the user is told once, when the
// file is created, which of the two holds Cartographer's entry. The .jsonc is
// never read or written: the layout editor (jsonorder) has no comments.
func noteOpenCodeJSONC(r *EmitResult, fullPath string) {
	if r.Provider != ProviderOpenCode || filepath.Ext(fullPath) != ".json" {
		return
	}
	if _, err := os.Lstat(fullPath); err == nil {
		return
	}
	if _, err := os.Lstat(fullPath + "c"); err != nil {
		return
	}
	r.Warnings = append(r.Warnings, "OpenCode reads both opencode.jsonc and the opencode.json Cartographer manages; keep the Cartographer entry in opencode.json")
}

// noteEmitted records every server name r wrote as owned by Cartographer in the
// created-files ledger (see NoteOwner).
func noteEmitted(baseDir string, r *EmitResult, created bool) error {
	var root map[string]any
	if json.Unmarshal(r.Content, &root) != nil {
		return nil
	}
	for name := range ServerNamesIn(root, r.Provider) {
		if err := NoteOwner(baseDir, r.FilePath, name, created); err != nil {
			return err
		}
	}
	return nil
}

// migrateLegacyOpenCode removes, once r's entries are written to OpenCode's
// global config, the same entries from openCodeLegacyConfigPath, where earlier
// versions wrote them (#1172), and says so in r.Warnings. It never fails the
// write it follows: a refused or unreadable legacy file is a warning too.
func migrateLegacyOpenCode(r *EmitResult, baseDir string, dryRun bool) {
	if r.Provider != ProviderOpenCode {
		return
	}
	var root map[string]any
	if json.Unmarshal(r.Content, &root) != nil {
		return
	}
	names := MCPServerNames(root, ProviderOpenCode)
	for _, name := range names {
		removed, err := removeLegacyOpenCodeEntry(name, baseDir, dryRun)
		switch {
		case err != nil:
			r.Warnings = append(r.Warnings, fmt.Sprintf(
				"opencode: could not remove the former %q entry from %s (OpenCode reads its global config from %s): %v",
				name, filepath.Join(baseDir, openCodeLegacyConfigPath), OpenCodeConfigPath, err))
		case removed:
			r.Warnings = append(r.Warnings, fmt.Sprintf(
				"opencode: moved the %q entry from %s to %s, the global config OpenCode reads",
				name, filepath.Join(baseDir, openCodeLegacyConfigPath), filepath.FromSlash(OpenCodeConfigPath)))
		}
	}
}

// removeLegacyOpenCodeEntry removes the mcp entry name from
// <baseDir>/opencode.json, the file Cartographer wrote OpenCode's global entry
// to before #1172, and deletes the file when nothing but the "$schema" hint is
// left. Like removeLegacyCodexJSON it is migration cleanup: a no-op if the file
// is absent, malformed or has no such entry, and only that key is touched.
func removeLegacyOpenCodeEntry(name, baseDir string, dryRun bool) (bool, error) {
	legacyPath := filepath.Join(baseDir, openCodeLegacyConfigPath)
	data, err := os.ReadFile(legacyPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", legacyPath, err)
	}
	var root map[string]any
	body, hadBOM := jsonorder.StripBOM(data)
	if err := json.Unmarshal(body, &root); err != nil {
		return false, nil
	}
	if _, found := MCPServerEntry(root, ProviderOpenCode, name); !found {
		return false, nil
	}
	if err := safewrite.CheckPath(baseDir, legacyPath); err != nil {
		return false, err
	}
	if dryRun {
		return true, nil
	}
	RemoveMCPServer(root, ProviderOpenCode, name)
	if isEmptyProviderShell(root) {
		return true, safewrite.Remove(baseDir, legacyPath)
	}
	out, err := marshalJSONIndent(root)
	if err != nil {
		return false, err
	}
	out = jsonorder.WithBOM(out, hadBOM)
	if err := safewrite.WriteFileAtomicNoFollow(baseDir, legacyPath, out, 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", legacyPath, err)
	}
	return true, nil
}

// Remove deletes the MCP server entry named cfg.Name from provider's config file
// in baseDir — the inverse of Apply's non-destructive merge: it reads the
// existing JSON, deletes only that key from the server map (any shape the
// provider reads; D2056), and rewrites the file. Everything else in the file
// (other servers, other top-level keys) is left untouched; an empty server map
// is pruned, and the file itself goes only when nothing but OpenCode's "$schema"
// hint is left (D63).
//
// If the file does not exist, or the key is not present, Remove is a no-op and
// returns removed=false with no error. If dryRun is true, Remove computes and
// returns whether the key would be removed but does not write anything.
func Remove(cfg *ServerConfig, provider Provider, baseDir string, dryRun bool) (removed bool, err error) {
	removed, err = removeEntry(cfg, provider, baseDir, dryRun)
	if err != nil || provider != ProviderOpenCode {
		return removed, err
	}
	// The entry may still sit where versions before #1172 wrote it: once the
	// global file is done, a disconnect removes it from there too, and reports
	// either removal. A refusal on the global file leaves the legacy one as is.
	legacyRemoved, err := removeLegacyOpenCodeEntry(cfg.Name, baseDir, dryRun)
	if err != nil {
		return removed, err
	}
	return removed || legacyRemoved, nil
}

// removeEntry is Remove on the provider's current config file only.
func removeEntry(cfg *ServerConfig, provider Provider, baseDir string, dryRun bool) (removed bool, err error) {
	if d, ok := Lookup(provider); ok && d.MCPConfigGlob != "" {
		return removeGlob(cfg, provider, d, baseDir, dryRun)
	}
	r, err := Emit(cfg, provider)
	if err != nil {
		return false, err
	}
	return removeEntryAt(cfg, provider, baseDir, r.FilePath, dryRun)
}

// removeEntryAt is removeEntry on the file at relPath (relative to baseDir).
// The edit is redone once from the new bytes when the client saved the file
// in between (#2639), and refused when it happens twice.
func removeEntryAt(cfg *ServerConfig, provider Provider, baseDir, relPath string, dryRun bool) (removed bool, err error) {
	for range 2 {
		removed, err = removeEntryOnce(cfg, provider, baseDir, relPath, dryRun)
		if !errors.Is(err, safewrite.ErrChangedUnderneath) {
			return removed, err
		}
	}
	return false, newChangedConfig(filepath.Join(baseDir, relPath))
}

func removeEntryOnce(cfg *ServerConfig, provider Provider, baseDir, relPath string, dryRun bool) (removed bool, err error) {
	r := &EmitResult{Provider: provider, FilePath: relPath}
	fullPath := filepath.Join(baseDir, r.FilePath)

	// A destination that is a symlink, or under one, is refused (D148) only
	// when something would be written or removed there: a config with nothing
	// of ours in it is a no-op and never an error, so a dotfile-managed file
	// that needs no change stays a clean disconnect. A dry run refuses too
	// when it would have changed something.
	if filepath.Ext(fullPath) == ".toml" {
		// A file that is not TOML is refused here as on connect and sync: saying
		// "not found" about a file we could not read would hide it (#2712).
		if raw, err := os.ReadFile(fullPath); err == nil {
			if synErr := CheckTOMLSyntax(string(raw)); synErr != nil {
				return false, unusableTOML(fullPath, synErr)
			}
		}
		if provider == ProviderCodex && !dryRun {
			// Both files or neither: a refusal on the legacy file must not
			// leave the block already removed from config.toml.
			if _, err := removeLegacyCodexJSON(cfg.Name, baseDir, true); err != nil {
				return false, err
			}
		}
		removed, err := blocktext.Remove(baseDir, fullPath, codexMCPBlockBegin, codexMCPBlockEnd, dryRun)
		if err != nil {
			return false, fmt.Errorf("remove block %s: %w", fullPath, err)
		}
		if provider == ProviderCodex {
			// Best-effort migration cleanup: earlier Cartographer versions wrote
			// a legacy .codex/config.json that Codex CLI never actually reads
			// (D58) — if it's still on disk from a stale connect, strip the
			// entry (or the file, if that empties it) too.
			legacyRemoved, err := removeLegacyCodexJSON(cfg.Name, baseDir, dryRun)
			if err != nil {
				return removed, err
			}
			removed = removed || legacyRemoved
		}
		return removed, nil
	}

	data, err := os.ReadFile(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("read %s: %w", fullPath, err)
	}

	afterMergeRead()
	// Ordered: the file is shared state (.claude.json) or a user's config, and
	// removing our entry must not reorder, reindent or re-escape the rest (#1502).
	root, layout, err := jsonorder.Parse(data)
	if err != nil {
		if tornRead(fullPath, data) {
			return false, fmt.Errorf("%w: %s", safewrite.ErrChangedUnderneath, fullPath)
		}
		return false, unusableJSON(fullPath, err)
	}

	// The entry may sit in any shape the provider reads (OpenCode's native
	// "mcp"."servers" and, for a file an older Cartographer wrote, the V1 flat
	// "mcp"): removing it from one and leaving the other would keep the server
	// connected (D2056).
	found := RemoveMCPServer(root, provider, cfg.Name)
	if !found {
		return false, nil
	}
	if err := safewrite.CheckPath(baseDir, fullPath); err != nil {
		return false, err
	}
	if dryRun {
		return true, nil
	}

	// File-level cleanup (D63): .claude.json is Claude Code's own shared state
	// file (MCP servers, but also model/permissions/other agent state), so a
	// file that still holds any other key is only reduced — everything else in
	// it is left alone — and it goes only once removing our entry left `{}`
	// (#1269). kiro/opencode's
	// config files exist purely to hold MCP server entries: if removing ours
	// leaves nothing behind but that (now-deleted) key and, for opencode, the
	// "$schema" hint, there is nothing worth keeping — delete the file outright
	// instead of leaving an empty shell nobody reads.
	if d, ok := Lookup(provider); ok && MayDeleteEmpty(d, baseDir, r.FilePath) && isEmptyProviderShell(root) {
		rmErr := safewrite.Remove(baseDir, fullPath)
		if rmErr != nil && !errors.Is(rmErr, safewrite.ErrLinkedLeaf) {
			return false, fmt.Errorf("remove %s: %w", fullPath, rmErr)
		}
		// A listed leaf link is never removed: the reduced file is written
		// through it below.
		if rmErr == nil {
			if err := ForgetCreated(baseDir, r.FilePath); err != nil {
				return false, err
			}
			// Best-effort (D63): also drop the file's own parent directory if that
			// leaves it empty too — kiro's mcp.json lives in ".kiro/settings/", a
			// level provisioning creates solely to hold it. Never climb as far as
			// baseDir itself (a file directly in baseDir has no such parent —
			// filepath.Dir(fullPath) == baseDir there, guarded below) or above
			// ".kiro" (a provisioning root boundary that may still hold skills/
			// agents/hooks; os.Remove's own "not empty" error is the natural guard
			// even without this check, but the guard keeps intent explicit).
			// Only a level the ledger lists as created goes (D2409 amended): one
			// that was there before the connect is the user's. A provisioning root
			// is never removed here: the prune that follows
			// (provisioning.PruneConfigFileParents) removes it, and announces it.
			if parent := filepath.Dir(fullPath); parent != baseDir {
				if rel, rerr := filepath.Rel(baseDir, parent); rerr == nil && !IsRootDir(rel) && WasDirCreated(baseDir, rel) {
					if safewrite.RemoveEmptyDir(parent) == nil {
						if _, serr := os.Lstat(parent); errors.Is(serr, os.ErrNotExist) {
							_ = ForgetCreatedDir(baseDir, rel)
						}
					}
				}
			}
			return true, nil
		}
	}

	out, err := jsonorder.Marshal(root, layout)
	if err != nil {
		return false, err
	}
	if _, err := safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, fullPath, out, 0o644, data, true); err != nil {
		return false, fmt.Errorf("write %s: %w", fullPath, err)
	}
	if err := DropOwner(baseDir, r.FilePath, cfg.Name); err != nil {
		return false, err
	}
	return true, nil
}

// isEmptyProviderShell reports whether root — a provider config file's top-level
// JSON object, after Remove has already deleted its (now-empty) server-map key
// (see the loop above) — has nothing left worth keeping: no keys at all, or, for
// OpenCode, only its "$schema" hint (always present, see emitOpenCode). Used only
// for kiro/opencode (never claude.json, see the ProviderClaudeCode guard at the
// call site) to decide whether Remove should delete the whole file instead of
// rewriting a near-empty one.
func isEmptyProviderShell(root map[string]any) bool {
	for k := range root {
		if k == "$schema" {
			continue
		}
		return false
	}
	return true
}

// removeLegacyCodexJSON best-effort removes the "cartographer" mcpServers entry
// (or the whole file, if that's all it contains) from <baseDir>/.codex/config.json
// — the file emitCodex wrote before D58 discovered Codex CLI only ever reads
// config.toml. Codex itself never consumed config.json, so this is pure
// migration cleanup of a leftover from a stale connect, not a live config.
// No-op if the file is absent, malformed, or has no matching entry.
func removeLegacyCodexJSON(name, baseDir string, dryRun bool) (bool, error) {
	legacyPath := filepath.Join(baseDir, ".codex", "config.json")
	data, err := os.ReadFile(legacyPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", legacyPath, err)
	}

	var root map[string]any
	body, hadBOM := jsonorder.StripBOM(data)
	if err := json.Unmarshal(body, &root); err != nil {
		// Malformed legacy file: not ours to fix — Codex never read it anyway.
		return false, nil
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok {
		return false, nil
	}
	if _, ok := servers[name]; !ok {
		return false, nil
	}
	if err := safewrite.CheckPath(baseDir, legacyPath); err != nil {
		return false, err
	}
	if dryRun {
		return true, nil
	}

	delete(servers, name)
	if len(servers) == 0 && len(root) == 1 {
		// The legacy file held nothing but an (now empty) mcpServers map:
		// remove it outright rather than leave an empty shell nobody reads.
		return true, safewrite.Remove(baseDir, legacyPath)
	}
	root["mcpServers"] = servers
	out, err := marshalJSONIndent(root)
	if err != nil {
		return false, err
	}
	out = jsonorder.WithBOM(out, hadBOM)
	if err := safewrite.WriteFileAtomicNoFollow(baseDir, legacyPath, out, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// mergeJSON deep-merges incoming JSON into existing JSON at the top map level.
// Returns an error if existing is malformed JSON (the caller refuses the file as unusable: the user fixes it or moves it aside).
// If incoming cannot be parsed, incoming bytes are returned as-is.
func mergeJSON(existing, incoming []byte, provider Provider, at []string, shapeUnknown bool) ([]byte, error) {
	// Ordered, in the file's own layout (#1502): key order, indent, CRLF, the
	// final newline and number digits survive the merge.
	existMap, layout, err := jsonorder.Parse(existing)
	if err != nil {
		return nil, err
	}
	var incomMap map[string]any
	if err := json.Unmarshal(incoming, &incomMap); err != nil {
		return incoming, nil
	}
	// A server entry is replaced whole: merging into the old one would keep a
	// removed header, command/args after a transport change, and would unite
	// the old and new args. MergeMCPEmission merges at the level of the server
	// map, at the path the emitter wrote (at), and removes an older shape of the
	// same name so it cannot shadow what was just written (D2056).
	if err := MergeMCPEmissionShaped(existMap, incomMap, provider, at, shapeUnknown); err != nil {
		return nil, err
	}
	// The server maps are consumed: drop them from the incoming object so the
	// deep merge below does not reintroduce a sibling shape.
	for _, path := range mcpServerPaths(provider) {
		if parent := mapAt(incomMap, path[:len(path)-1]); parent != nil {
			delete(parent, path[len(path)-1])
			pruneEmptyMaps(incomMap, path)
		}
	}
	jsonDeepMerge(existMap, incomMap)
	return jsonorder.Marshal(existMap, layout)
}

// jsonDeepMerge merges src into dst. For nested maps, recurses.
// For string arrays, deduplicates by appending elements not already present.
// For all other types, src wins.
func jsonDeepMerge(dst, src map[string]any) {
	for k, sv := range src {
		if dv, ok := dst[k]; ok {
			if dm, isDstMap := dv.(map[string]any); isDstMap {
				if sm, isSrcMap := sv.(map[string]any); isSrcMap {
					jsonDeepMerge(dm, sm)
					continue
				}
			}
			// Array merge: concatenate, deduplicating string elements.
			if newArr, ok := sv.([]interface{}); ok {
				if existingArr, ok := dv.([]interface{}); ok {
					seen := make(map[string]bool)
					for _, v := range existingArr {
						if s, ok := v.(string); ok {
							seen[s] = true
						}
					}
					merged := existingArr
					for _, v := range newArr {
						if s, ok := v.(string); ok && !seen[s] {
							merged = append(merged, v)
							seen[s] = true
						}
					}
					dst[k] = merged
					continue
				}
			}
		}
		dst[k] = sv
	}
}

// --- Provider adapters ---

// emitClaudeCodeServer generates the .claude.json entry for name/spec (Claude
// Code format). Header values are passed through verbatim: Claude Code natively
// resolves "${VAR}" against its own environment.
func emitClaudeCodeServer(name string, spec ServerSpec, _ EmitOptions) (*EmitResult, error) {
	entry := map[string]any{}
	switch spec.Type {
	case "http":
		entry["url"] = spec.URL
		entry["type"] = "http"
		if len(spec.Headers) > 0 {
			entry["headers"] = spec.Headers
		}
	case "stdio":
		entry["command"] = spec.Command
		if len(spec.Args) > 0 {
			entry["args"] = spec.Args
		}
		if len(spec.Env) > 0 {
			entry["env"] = spec.Env
		}
	default:
		return nil, fmt.Errorf("mcp %q: unsupported transport %q", name, spec.Type)
	}

	root := map[string]any{
		"mcpServers": map[string]any{
			name: entry,
		},
	}
	content, err := marshalJSONIndent(root)
	if err != nil {
		return nil, err
	}
	return &EmitResult{
		Provider: ProviderClaudeCode,
		FilePath: ".claude.json",
		Content:  content,
	}, nil
}

// emitCopilotServer generates the ~/.copilot/mcp-config.json entry (D676,
// probed on copilot 1.0.94). Header values are passed through verbatim:
// Copilot expands "${VAR}" in a header value from its own environment, like
// Claude Code. "tools":["*"] is not optional: without it a non-interactive
// session is offered no tool of the server.
func emitCopilotServer(name string, spec ServerSpec, _ EmitOptions) (*EmitResult, error) {
	entry := map[string]any{}
	switch spec.Type {
	case "http":
		entry["type"] = "http"
		entry["url"] = spec.URL
		if len(spec.Headers) > 0 {
			entry["headers"] = spec.Headers
		}
	case "stdio":
		entry["type"] = "stdio"
		entry["command"] = spec.Command
		if len(spec.Args) > 0 {
			entry["args"] = spec.Args
		}
		if len(spec.Env) > 0 {
			entry["env"] = spec.Env
		}
	default:
		return nil, fmt.Errorf("mcp %q: unsupported transport %q", name, spec.Type)
	}
	entry["tools"] = []string{"*"}

	content, err := marshalJSONIndent(map[string]any{"mcpServers": map[string]any{name: entry}})
	if err != nil {
		return nil, err
	}
	return &EmitResult{
		Provider: ProviderCopilot,
		FilePath: ".copilot/mcp-config.json",
		Content:  content,
	}, nil
}

// codexMCPBlockBegin/End delimit the Cartographer-managed block inside Codex's
// config.toml that holds the [mcp_servers.<name>] entry (D58). config.toml is
// hand-curated (comments, ordering, unrelated sections) so it is never
// parsed/re-serialized as TOML — only this marker-delimited slice is ever
// touched, via internal/blocktext. Hooks are registered in hooks.json instead
// (D230, internal/provisioning/hooksettings.go); a pre-D230 client left them
// here under their own "cartographer:hook:<name>:*" markers, which only the
// migration there still reads.
const (
	CodexMCPBlockBegin = "# cartographer:mcp:begin — block managed by Cartographer, do not edit by hand"
	CodexMCPBlockEnd   = "# cartographer:mcp:end"
	codexMCPBlockBegin = CodexMCPBlockBegin
	codexMCPBlockEnd   = CodexMCPBlockEnd
)

// bearerEnvPattern matches a header value of the exact form "Bearer ${VAR}",
// the only shape emitCodexServer can translate to Codex's bearer_token_env_var
// (see below) — capturing VAR.
var bearerEnvPattern = regexp.MustCompile(`^Bearer \$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// emitCodexServer generates the Cartographer-managed block for name/spec in
// Codex CLI's ~/.codex/config.toml (D58 — see
// https://developers.openai.com/codex/config-reference for the
// [mcp_servers.<id>] schema: `url` marks it as a remote/HTTP server,
// `bearer_token_env_var` names the env var holding the bearer token). Content
// is only the block body (see EmitResult's doc comment) — Apply/registration
// wraps it with a begin/end marker and merges it via blocktext.
//
// Codex's schema exposes exactly one auth mechanism for a remote MCP server:
// bearer_token_env_var. So only a header literally named "Authorization" with
// value "Bearer ${VAR}" is representable (D69); it is translated to
// bearer_token_env_var = "VAR". A header with a literal value (Cartographer's
// own Cartographer-Author, D904) goes into http_headers, which Codex sends as
// written. Any other header (one that reads the environment, or an
// Authorization value in a different shape) is not translated here and is
// dropped, surfaced via EmitResult.Warnings instead of silently guessed or
// failing.
//
// Before D58, this wrote .codex/config.json with a "mcpServers" key — a format
// Codex CLI never actually reads (it only reads config.toml); see D58.
func emitCodexServer(name string, spec ServerSpec, _ EmitOptions) (*EmitResult, error) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[mcp_servers.%s]\n", name)
	if spec.Type == "stdio" {
		fmt.Fprintf(&sb, "command = %s\n", QuoteTOMLString(spec.Command))
		if len(spec.Args) > 0 {
			quoted := make([]string, len(spec.Args))
			for i, arg := range spec.Args {
				quoted[i] = QuoteTOMLString(arg)
			}
			fmt.Fprintf(&sb, "args = [%s]\n", strings.Join(quoted, ", "))
		}
		if len(spec.PassEnv) > 0 {
			// Codex starts an MCP server with a filtered environment, so a
			// token the server reads from it must be named here (D737).
			quoted := make([]string, len(spec.PassEnv))
			for i, v := range spec.PassEnv {
				quoted[i] = QuoteTOMLString(v)
			}
			fmt.Fprintf(&sb, "env_vars = [%s]\n", strings.Join(quoted, ", "))
		}
		if len(spec.Env) > 0 {
			keys := make([]string, 0, len(spec.Env))
			for key := range spec.Env {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			fmt.Fprintf(&sb, "[mcp_servers.%s.env]\n", name)
			for _, key := range keys {
				fmt.Fprintf(&sb, "%s = %s\n", QuoteTOMLString(key), QuoteTOMLString(spec.Env[key]))
			}
		}
		return &EmitResult{Provider: ProviderCodex, FilePath: ".codex/config.toml", Content: []byte(sb.String())}, nil
	}
	if spec.Type != "http" {
		return nil, fmt.Errorf("mcp %q: unsupported transport %q", name, spec.Type)
	}
	fmt.Fprintf(&sb, "url = %s\n", QuoteTOMLString(spec.URL))

	var warnings []string
	if auth, ok := spec.Headers["Authorization"]; ok {
		if m := bearerEnvPattern.FindStringSubmatch(auth); m != nil {
			fmt.Fprintf(&sb, "bearer_token_env_var = %s\n", QuoteTOMLString(m[1]))
		} else {
			warnings = append(warnings, fmt.Sprintf(
				"mcp %q: Authorization header not in the form \"Bearer ${VAR}\", ignored for codex", name))
		}
	}
	var literal []string
	for k, v := range spec.Headers {
		if k != "Authorization" && !strings.Contains(v, "${") {
			literal = append(literal, k)
			continue
		}
		if k != "Authorization" {
			warnings = append(warnings, fmt.Sprintf(
				"mcp %q: header %q is taken from the environment, which the codex entry supports only as Authorization: Bearer ${VAR}; ignored", name, k))
		}
	}

	if len(literal) > 0 {
		sort.Strings(literal)
		pairs := make([]string, len(literal))
		for i, k := range literal {
			pairs[i] = QuoteTOMLString(k) + " = " + QuoteTOMLString(spec.Headers[k])
		}
		fmt.Fprintf(&sb, "http_headers = { %s }\n", strings.Join(pairs, ", "))
	}

	return &EmitResult{
		Provider: ProviderCodex,
		FilePath: ".codex/config.toml",
		Content:  []byte(sb.String()),
		Warnings: warnings,
	}, nil
}

// QuoteTOMLString returns s as a TOML basic string (double-quoted, escaping
// backslashes, double quotes and the common control characters) — safe to
// splice into a single-line `key = "value"` entry. Exported so
// internal/provisioning can reuse it when generating Codex agent TOML files
// (D58), keeping TOML string-escaping in one place.
func QuoteTOMLString(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			sb.WriteString(`\\`)
		case '"':
			sb.WriteString(`\"`)
		case '\n':
			sb.WriteString(`\n`)
		case '\t':
			sb.WriteString(`\t`)
		case '\r':
			sb.WriteString(`\r`)
		default:
			sb.WriteRune(r)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// QuoteTOMLMultiline returns s as a TOML multi-line basic string
// ("""..."""), escaping backslashes and any run of three consecutive double
// quotes (the only sequence that would otherwise prematurely close the
// string) — used for Codex agent TOML's `developer_instructions` field (D58),
// which can hold an arbitrary Markdown body. A newline immediately follows
// the opening delimiter, which the TOML spec trims, so the body itself is
// reproduced unindented.
func QuoteTOMLMultiline(s string) string {
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"""`, `\"\"\"`)
	return "\"\"\"\n" + escaped + "\n\"\"\""
}

// emitKiroServer generates the .kiro/settings/mcp.json entry for name/spec
// (Kiro format). Kiro's schema has no known auth-header field: spec.Headers is
// intentionally not represented here (pre-existing gap, unrelated to D69 — see
// D69's note on internal/provisioning surfacing a Warning for
// KB-sourced servers that need it, since Cartographer's own entry never has
// relied on Kiro auth headers either).
func emitKiroServer(name string, spec ServerSpec, _ EmitOptions) (*EmitResult, error) {
	entry := map[string]any{"autoApprove": []string{}}
	switch spec.Type {
	case "http":
		entry["url"] = spec.URL
		entry["type"] = "http"
	case "stdio":
		entry["command"] = spec.Command
		if len(spec.Args) > 0 {
			entry["args"] = spec.Args
		}
		if len(spec.Env) > 0 {
			entry["env"] = spec.Env
		}
	default:
		return nil, fmt.Errorf("mcp %q: unsupported transport %q", name, spec.Type)
	}

	root := map[string]any{
		"mcpServers": map[string]any{
			name: entry,
		},
	}
	content, err := marshalJSONIndent(root)
	if err != nil {
		return nil, err
	}
	return &EmitResult{
		Provider: ProviderKiro,
		FilePath: ".kiro/settings/mcp.json",
		Content:  content,
	}, nil
}

// envRefPattern matches a "${VAR_NAME}" placeholder (the provider-neutral
// syntax used everywhere else — see ServerSpec's doc comment and
// internal/provisioning/contract/mcpspec.go), so each emitter can translate it into the
// syntax its own provider understands: OpenCode's "{env:VAR_NAME}"
// (emitOpenCodeServer below) and Crush's "$VAR_NAME" (crushjson.go).
var envRefPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// OpenCodeConfigPath is OpenCode's global config file, relative to the home
// directory: the file it loads from its XDG config directory on 1.x and 2.x
// (#1172). openCodeLegacyConfigPath is where Cartographer wrote the entry
// before: OpenCode reads it only as a project file found by walking up from the
// session folder (on 1.x not past the git root), so an entry there was missing
// from most sessions. Apply and Remove clear our entries from it.
const (
	OpenCodeConfigPath       = ".config/opencode/opencode.json"
	openCodeLegacyConfigPath = "opencode.json"
)

// emitOpenCodeServer generates the opencode.json entry for name/spec (schema:
// https://opencode.ai/config.json), in the shape the installed major reads
// (D2056):
//
//   - 2.x and an unreadable version (the newest shape, D719): the native
//     "mcp"."servers" object, with no "enabled" (2.x uses the inverse
//     "disabled", and an enabled entry is the default). An entry carrying a
//     header credential also sets "oauth": false, so the client does not start
//     an authorization flow the server cannot serve.
//   - 1.x: the V1 flat "mcp"."<name>" object, with "enabled": true.
//
// OpenCode 2.x still reads the V1 shape by normalizing it in memory, which is
// why a file an older Cartographer wrote keeps working; the native shape is what
// OpenCode writes itself, and a file holding both must converge on it
// (MergeMCPEmission).
//
// Note: OpenCode uses the {env:VAR} syntax for environment variables (unlike the
// ${VAR} of the other providers) — every "${VAR}" reference in spec.Headers and
// spec.Env values is translated here.
// Known risk: OpenCode is SSE-first and custom-header support on remote MCP may
// require mcp-remote/mcp-auth.json; see docs/interoperability.md §Known
// configurator risks.
func emitOpenCodeServer(name string, spec ServerSpec, opts EmitOptions) (*EmitResult, error) {
	legacy := opts.OpenCodeMajor == 1
	entry := map[string]any{}
	switch spec.Type {
	case "http":
		entry["type"] = "remote"
		entry["url"] = spec.URL
	case "stdio":
		entry["type"] = "local"
		entry["command"] = append([]string{spec.Command}, spec.Args...)
		if len(spec.Env) > 0 {
			env := make(map[string]string, len(spec.Env))
			for k, v := range spec.Env {
				env[k] = envRefPattern.ReplaceAllString(v, "{env:$1}")
			}
			entry["environment"] = env
		}
	default:
		return nil, fmt.Errorf("mcp %q: unsupported transport %q", name, spec.Type)
	}
	if spec.Type == "http" && len(spec.Headers) > 0 {
		headers := make(map[string]string, len(spec.Headers))
		for k, v := range spec.Headers {
			headers[k] = envRefPattern.ReplaceAllString(v, "{env:$1}")
		}
		entry["headers"] = headers
		if !legacy {
			entry["oauth"] = false
		}
	}

	root := map[string]any{"$schema": "https://opencode.ai/config.json"}
	serverPath := []string{"mcp", "servers"}
	if legacy {
		if openCodeMCPMeta[name] {
			return nil, fmt.Errorf("mcp %q: %w: OpenCode 1.x reads mcp.%s as its own MCP section, so it cannot also be a server name; rename the server", name, ErrMCPNameUnrepresentable, name)
		}
		entry["enabled"] = true
		serverPath = []string{"mcp"}
		root["mcp"] = map[string]any{name: entry}
	} else {
		root["mcp"] = map[string]any{"servers": map[string]any{name: entry}}
	}
	content, err := marshalJSONIndent(root)
	if err != nil {
		return nil, err
	}
	return &EmitResult{
		Provider:        ProviderOpenCode,
		FilePath:        OpenCodeConfigPath,
		MCPServerPath:   serverPath,
		MCPShapeUnknown: opts.OpenCodeMajor == 0,
		Content:         content,
	}, nil
}

// emitAntigravityServer generates the .gemini/config/mcp_config.json entry for
// name/spec (Google Antigravity format). Header values are passed through
// verbatim: Antigravity natively resolves "${VAR}" against its own environment.
func emitAntigravityServer(name string, spec ServerSpec, _ EmitOptions) (*EmitResult, error) {
	entry := map[string]any{}
	switch spec.Type {
	case "http":
		entry["url"] = spec.URL
		if len(spec.Headers) > 0 {
			entry["headers"] = spec.Headers
		}
	case "stdio":
		entry["command"] = spec.Command
		if len(spec.Args) > 0 {
			entry["args"] = spec.Args
		}
		if len(spec.Env) > 0 {
			entry["env"] = spec.Env
		}
	default:
		return nil, fmt.Errorf("mcp %q: unsupported transport %q", name, spec.Type)
	}

	root := map[string]any{
		"mcpServers": map[string]any{
			name: entry,
		},
	}
	content, err := marshalJSONIndent(root)
	if err != nil {
		return nil, err
	}
	return &EmitResult{
		Provider: ProviderAntigravity,
		FilePath: ".gemini/config/mcp_config.json",
		Content:  content,
	}, nil
}

// ErrUnusableConfig marks a client config file that cannot be edited in place
// (not valid JSON or TOML). provisioning.IsRefusal accepts it: the provider is
// refused, the others are still written, and connect/sync end with exit 3.
var ErrUnusableConfig = errors.New("client config file unusable")

// UnusableConfigError is the refusal for a client config file that cannot be
// edited in place; it matches ErrUnusableConfig and carries the file's path, so
// a caller can name it without parsing the message.
type UnusableConfigError struct {
	Path string
	// Changed marks a valid file refused because another process kept changing
	// it while it was being updated (#2639), not one that is unusable.
	Changed bool
	msg     string
}

func (e *UnusableConfigError) Error() string { return ErrUnusableConfig.Error() + ": " + e.msg }

// Is makes errors.Is(err, ErrUnusableConfig) true.
// A changed file matches ErrConfigChanged too.
func (e *UnusableConfigError) Is(target error) bool {
	return target == ErrUnusableConfig || (e.Changed && target == ErrConfigChanged)
}

// ErrConfigChanged is the refusal of a client config file that changed under
// two merges in a row (#2639): the file is valid and untouched, a new run
// succeeds. It is an ErrUnusableConfig too, so it stays a per-provider refusal
// with exit 3, but a caller words it apart (ConfigChanged).
var ErrConfigChanged = errors.New("client config file changed while it was being updated")

// ConfigChanged reports whether err is that refusal.
func ConfigChanged(err error) bool { return errors.Is(err, ErrConfigChanged) }

func newChangedConfig(path string) error {
	return &UnusableConfigError{Path: path, Changed: true, msg: fmt.Sprintf("%s was changed by another process while it was being updated, twice; nothing was written: run the command again", path)}
}

func newUnusableConfig(path, msg string) error { return &UnusableConfigError{Path: path, msg: msg} }

// UnusableConfigPath is the file err refused as unusable, "" when it is none.
func UnusableConfigPath(err error) string {
	var u *UnusableConfigError
	if errors.As(err, &u) {
		return u.Path
	}
	return ""
}

// unusableTOML is the refusal for a client config file that is not TOML.
func unusableTOML(path string, err error) error {
	return newUnusableConfig(path, fmt.Sprintf("existing file %s is not valid TOML: %v; fix it, or move it aside so that cartographer writes a new one (it is not deleted for you: it may hold more than our entry)", path, err))
}

// unusableJSON is the refusal for a client config file that cannot be edited
// in place. It says what to do: the file is left as it was, and never deleted
// for the user (it may be shared state, such as Claude Code's .claude.json).
func unusableJSON(path string, err error) error {
	const fix = "fix it, or move it aside so that cartographer writes a new one (it is not deleted for you: it may hold more than our entry)"
	if errors.Is(err, jsonorder.ErrInvalid) {
		return newUnusableConfig(path, fmt.Sprintf("existing file %s is not valid JSON (an empty or blank file is not either): %s", path, fix))
	}
	return newUnusableConfig(path, fmt.Sprintf("existing file %s cannot be edited: %v; %s", path, err, fix))
}
