package provisioning

import (
	"encoding/json"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"gopkg.in/yaml.v3"
)

// The approval of an artifact that runs something on this machine (a KB hook,
// any executable file, a skill or agent declaring hooks or MCP servers, and a
// plugin's gated artifacts) covers its source bytes AND where each
// {{repo:…}}/{{path:…}} placeholder it cites resolves on this machine: what
// the approved text runs is the path it expands to. The approval stores the
// contract.PlaceholderBinding of those resolutions; a sync that finds another
// one leaves the installed files as they are and reports the artifact as
// waiting for a new approval, with the placeholders that moved.
//
// ApplyOptions.ApprovedMCP carries the stored side next to the content hash:
// "<key>\x00path-binding" is the binding hash and "<key>\x00path-targets" the
// JSON of the approved entries (shown in the reason). Both live in the one map
// the callers already pass, so a caller cannot approve a hash and forget the
// binding. A key with no binding entry is an approval recorded before the
// binding existed: it stands only for an artifact that cites no placeholder.
const (
	PathBindingKeySuffix = "\x00path-binding"
	PathTargetsKeySuffix = "\x00path-targets"
	// ApprovalHashKeySuffix is the stored approval hash of an entry (the same
	// string as clientconfig's; the same test keeps them equal).
	ApprovalHashKeySuffix = "\x00approval-hash"
)

// PluginApprovalKey is the ApprovedMCP key the binding of a plugin's gated
// artifacts is stored under.
func PluginApprovalKey(name string) string { return contract.PluginSourcePrefix + name + "\x00plugin" }

// filesGated is the content half of ArtifactRequiresApproval: a file with the
// execute bit, a skill's SKILL.md (at any depth) declaring hooks or MCP servers
// or holding a command the client runs, or an agent AgentFrontmatterGated holds.
func filesGated(a contract.Artifact, files []contract.ArtifactFile) bool {
	// A path the client will not write is refused at the copy; here it is
	// compared in cleaned form, so no spelling of SKILL.md escapes the check.
	for _, f := range files {
		if f.Executable {
			return true
		}
		if a.Kind == "skill" && IsSkillFile(f.Path) && (contract.HasDynamicCommand(f.Content) || FrontmatterDeclaresCommands(f.Content)) {
			return true
		}
		// A skill's `providers` is never emitted; an agent's is, so it is gated.
		if a.Kind == "agent" && AgentFrontmatterGated(f.Content) {
			return true
		}
	}
	return false
}

// expansionAddsGateReason reports whether expanding the placeholders of file p
// gave it a reason to ask for an approval that its source did not have. The gate
// reads the source, so such a file must not be written. Each reason is compared
// on its own: one the source has does not let another one in.
func expansionAddsGateReason(kind, p string, src, expanded []byte) bool {
	agent := kind == "agent"
	if !agent && !(kind == "skill" && IsSkillFile(p)) {
		return false
	}
	added := func(has func([]byte) bool) bool { return !has(src) && has(expanded) }
	// Frontmatter the expansion broke (a Windows path in a double-quoted value)
	// reads as "declares commands" only because nothing can tell. That alone
	// adds no reason: what still parses, and a gate key written anew, do.
	declares := FrontmatterDeclaresCommands
	if _, parsed := frontmatterDocs(expanded); !parsed {
		// A source that parsed may hold a gate key the gate did not read as one
		// (inside a quoted value): nothing says how a client reads the broken file.
		gated := agent && AgentFrontmatterGated(src) || !agent && FrontmatterDeclaresCommands(src)
		_, srcParsed := frontmatterDocs(src)
		if len(gateKey.FindAll(expanded, -1)) > len(gateKey.FindAll(src, -1)) || !gated && srcParsed && holdsUnreadGateKey(src) {
			return true
		}
		declares = func(c []byte) bool {
			docs, _ := frontmatterDocs(c)
			return slices.ContainsFunc(docs, func(d *yaml.Node) bool {
				return yamlNodeDeclaresCommands(d, map[*yaml.Node]bool{})
			})
		}
	}
	if !agent {
		return added(contract.HasDynamicCommand) || added(declares)
	}
	return added(declares) || added(AgentDeclaresProviders) ||
		added(func(c []byte) bool { _, asks := askingPermissionMode(c); return asks })
}

// gateKey matches a frontmatter key the gate asks for, as written.
var gateKey = regexp.MustCompile(`(?i)(hooks|mcpservers|mcp_servers|mcp-servers|permissionmode)["']?[ \t]*:`)

// holdsUnreadGateKey reports whether the frontmatter of content holds more
// gateKey matches of a name than its parsed YAML has keys for.
func holdsUnreadGateKey(content []byte) bool {
	fmRaw, _, _ := okf.SplitFrontmatter(string(content))
	written := map[string]int{}
	for _, m := range gateKey.FindAllStringSubmatch(fmRaw, -1) {
		written[strings.ToLower(m[1])]++
	}
	docs, _ := frontmatterDocs(content)
	for name, n := range written {
		if !slices.ContainsFunc(docs, func(d *yaml.Node) bool { return len(yamlValuesOf(d, name, map[*yaml.Node]bool{})) >= n }) {
			return true
		}
	}
	return false
}

// IsSkillFile reports whether p names a SKILL.md, at any depth and in any case:
// a client may load a nested one.
func IsSkillFile(p string) bool {
	return strings.EqualFold(path.Base(path.Clean(filepath.ToSlash(p))), "SKILL.md")
}

// approvalBindingScope says whether a is an artifact whose approval binds its
// placeholder resolutions, and with which key (the one its approval is stored
// under), scope (the KB whose paths.yaml may declare its keys, "" for a plugin,
// which has none) and files. For an MCP descriptor the files are one synthetic
// file holding only the text its placeholders are expanded in (command, args
// and env_literal values): a placeholder in its url or headers is not
// resolved, so it is not bound.
func approvalBindingScope(a contract.Artifact, opts ApplyOptions) (key, scope string, files []contract.ArtifactFile, gated bool) {
	o, _ := a.Origin()
	if o.BuiltIn || o.Kind == "instructions" {
		return "", "", nil, false
	}
	kb := strings.HasPrefix(o.Source, "kb:")
	plugin := contract.IsPluginSource(o.Source)
	switch {
	case kb && ArtifactRequiresApproval(o, opts):
		key, scope = o.Source+"\x00"+ApprovalName(o), strings.TrimPrefix(o.Source, "kb:")
	case plugin:
		key = PluginApprovalKey(PluginName(o.Source))
	default:
		return "", "", nil, false
	}
	if o.Kind == "mcp" {
		if !kb {
			return "", "", nil, false
		}
		return key, scope, mcpBindingFiles(o, opts), true
	}
	files = o.Files
	if len(files) == 0 {
		var err error
		if files, err = contract.ReadArtifactFiles(o, opts.BundleFS, opts.KBRoots); err != nil {
			// A KB artifact that cannot be read is gated with nothing to bind (it
			// cannot be installed from either); a plugin one is not.
			return key, scope, nil, kb
		}
	}
	if plugin && o.Kind != "hook" && !filesGated(o, files) {
		return "", "", nil, false
	}
	return key, scope, files, true
}

// heldID names an artifact in ApplyOptions.bindingHeld.
func heldID(a contract.Artifact) string {
	o, _ := a.Origin()
	return o.Source + "\x00" + o.Kind + "\x00" + o.Name
}

// bindingEntries resolves, for the scope of a gated artifact, every placeholder
// its files cite: "kind:key" -> the path it expands to, or
// contract.UnresolvedPlaceholder. A key outside the grammar is left verbatim
// by the expander and is not an entry.
func bindingEntries(scope string, files []contract.ArtifactFile, opts ApplyOptions, tracker *expansionTracker) map[string]string {
	out := map[string]string{}
	for _, f := range files {
		for _, id := range okf.Placeholders(string(f.Content)) {
			kind, key, ok := okf.SplitPlaceholderID(id)
			if !ok || !okf.ValidPlaceholderKey(key) {
				continue
			}
			if _, done := out[id]; done {
				continue
			}
			if v, ok := tracker.resolveFor(scope, kind, key, opts); ok {
				out[id] = v
			} else {
				out[id] = contract.UnresolvedPlaceholder
			}
		}
	}
	return out
}

// ApprovalBindingEntries returns what approving a would bind on this machine:
// the placeholders its files cite, each with the path it resolves to (the
// scope's own declaration and the operator's `paths:` only) or
// contract.UnresolvedPlaceholder. gated is false for an artifact whose
// approval binds nothing (not gated, an MCP descriptor).
func ApprovalBindingEntries(a contract.Artifact, opts ApplyOptions) (entries map[string]string, gated bool) {
	_, scope, files, gated := approvalBindingScope(a, opts)
	if !gated {
		return nil, false
	}
	return bindingEntries(scope, files, opts, newExpansionTracker()), true
}

// PluginBindingEntries is ApprovalBindingEntries for the gated artifacts of one
// plugin, merged into one map (a plugin has one approval).
func PluginBindingEntries(artifacts []contract.Artifact, opts ApplyOptions) map[string]string {
	out := map[string]string{}
	tracker := newExpansionTracker()
	for _, a := range artifacts {
		_, scope, files, gated := approvalBindingScope(a, opts)
		if !gated {
			continue
		}
		for id, v := range bindingEntries(scope, files, opts, tracker) {
			out[id] = v
		}
	}
	return out
}

// EncodeBindingTargets and DecodeBindingTargets are the JSON the stored entries
// travel in ("" for none).
func EncodeBindingTargets(entries map[string]string) string {
	if len(entries) == 0 {
		return ""
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeBindingTargets(s string) map[string]string {
	if s == "" {
		return nil
	}
	var out map[string]string
	if json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}
	return out
}

// withBindingChecks returns opts with the artifacts of m whose approval stands
// by hash (or by plugin) but whose placeholders now resolve to something other
// than what was approved marked as held: artifactAuthorized answers false for
// them, so Apply installs nothing of them, keeps what is installed and reports
// them with the reason. It resolves through tracker, the same one the
// expansion uses. A no-op unless opts expands placeholders.
func (opts ApplyOptions) withBindingChecks(m contract.Manifest, tracker *expansionTracker) ApplyOptions {
	opts.bindingHeld = nil
	if !opts.ExpandPlaceholders {
		return opts
	}
	type group struct {
		cur map[string]string
		ids []string
	}
	groups := map[string]*group{}
	var order []string
	for _, a := range m.Artifacts {
		key, scope, files, gated := approvalBindingScope(a, opts)
		if !gated {
			continue
		}
		o, _ := a.Origin()
		if plugin := PluginName(o.Source); plugin != "" {
			if !opts.ActivePlugins[plugin] {
				continue
			}
		} else if !ApprovalStands(o, opts) {
			continue // not approved: it is pending anyway, with its binding shown
		}
		g := groups[key]
		if g == nil {
			g = &group{cur: map[string]string{}}
			groups[key] = g
			order = append(order, key)
		}
		for id, v := range bindingEntries(scope, files, opts, tracker) {
			g.cur[id] = v
		}
		g.ids = append(g.ids, heldID(a))
	}
	sort.Strings(order)
	for _, key := range order {
		g := groups[key]
		if contract.PlaceholderBinding(g.cur) == opts.ApprovedMCP[key+PathBindingKeySuffix] {
			continue
		}
		changes := contract.PlaceholderChanges(decodeBindingTargets(opts.ApprovedMCP[key+PathTargetsKeySuffix]), g.cur)
		if len(changes) == 0 {
			changes = []string{"the approval records no resolved path"}
		}
		if opts.bindingHeld == nil {
			opts.bindingHeld = map[string][]string{}
		}
		for _, id := range g.ids {
			opts.bindingHeld[id] = changes
		}
	}
	return opts
}

// WithApprovalBindings is withBindingChecks for a caller outside Apply (status,
// the approval listings): it builds its own tracker, so it needs the same
// resolution inputs Apply gets (Paths, SearchRoots, PathRegistries,
// ExpandPlaceholders, ActivePlugins, ApprovedMCP).
func WithApprovalBindings(m contract.Manifest, opts ApplyOptions) ApplyOptions {
	return opts.withBindingChecks(m, newExpansionTracker())
}

// BindingChanges lists the placeholders whose resolution an approved artifact
// no longer matches, as "kind:key: old -> new"; nil when it matches or opts
// was not prepared by WithApprovalBindings.
func BindingChanges(a contract.Artifact, opts ApplyOptions) []string {
	return opts.bindingHeld[heldID(a)]
}

// newArtifactExpander returns the expansion of the files of a: through the
// resolution its approval binds when a is gated, the global one otherwise.
func newArtifactExpander(a contract.Artifact, files []contract.ArtifactFile, opts ApplyOptions, tracker *expansionTracker) func([]byte) []byte {
	if !opts.ExpandPlaceholders {
		return func(c []byte) []byte { return c }
	}
	if _, scope, _, gated := approvalBindingScope(withFiles(a, files), opts); gated {
		return func(c []byte) []byte { return expandPlaceholdersAs(c, opts, tracker, true, &scope) }
	}
	return func(c []byte) []byte { return expandPlaceholders(c, opts, tracker) }
}

// withFiles gives a the files already read, so the gate does not read them twice.
func withFiles(a contract.Artifact, files []contract.ArtifactFile) contract.Artifact {
	if len(a.Files) == 0 && len(files) > 0 {
		a.Files = files
	}
	return a
}

// mcpBindingFiles is the one synthetic file an MCP descriptor's binding is
// computed over: the text its placeholders are expanded in. Nothing when the
// descriptor cannot be read or parsed (it is refused at the write).
func mcpBindingFiles(a contract.Artifact, opts ApplyOptions) []contract.ArtifactFile {
	content, err := singleArtifactContent(a, opts)
	if err != nil {
		return nil
	}
	spec, err := contract.ParseMCPServerSpec(a.Name, content)
	if err != nil {
		return nil
	}
	text := contract.MCPPlaceholderText(spec)
	if text == "" {
		return nil
	}
	return []contract.ArtifactFile{{Path: a.Name + ".json", Content: []byte(text)}}
}

// ScopedPlaceholderResolver resolves the placeholders of the artifacts of one KB
// the way Apply does for an artifact that waits for an approval: the
// operator's `paths:` entry, the repo index, then the declaration of that KB's
// own paths.yaml (opts.PathRegistries[scope]) and no other KB's. It is what
// `mcp exec` launches with, so the paths a launch uses are the ones approved.
func ScopedPlaceholderResolver(scope string, opts ApplyOptions) func(kind, key string) (string, bool) {
	t := newExpansionTracker()
	opts.ExpandPlaceholders = true
	return func(kind, key string) (string, bool) { return t.resolveFor(scope, kind, key, opts) }
}
