package clientconfig

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/settingschema"
	"gopkg.in/yaml.v3"
)

// Retired is the registry of the .cartographer.yaml keys that were removed, and
// of the values that switched a feature off and are reset to the default
// (D903): Load ignores a removed key with a warning that names what to use, and
// RealignFile drops it. Plans that remove or reset a client key add it here.
//
// The keys the cache split took out (D747) and doctor_timer_opt_out (D704)
// predate it and are dropped by Save (droppedKeys). A key that changed shape
// rather than disappeared (token_env, update.*) or home (agents,
// sync_timer_opt_out) is carried over by the Prepare step of RealignFile before
// this registry drops what is left of it.
var Retired = settingschema.Registry{Removed: append([]settingschema.Removed{
	{Path: "token_env", Plan: 906, Replacement: "token", Note: "token: ${NAME} reads the variable NAME; the realignment rewrites it",
		Description: "Name of the environment variable that holds the bearer token."},
	{Path: "trust", Plan: 906, Note: "everything a KB ships is installed, and a KB's MCP descriptors still need `cartographer approve`; the signing_keys pins and the path checks stay",
		Description: "Treat the skills, agents, hooks and instructions a KB provides as trusted at every sync, without the one-time --auto-trust flag."},
	{Path: "write_findings_hook", Plan: 906, Note: "the hook that returns a write's findings to the agent is always installed",
		Description: "Install the hook that returns a write's findings to the agent as feedback (Claude Code, Codex). false makes the next sync remove it."},
	{Path: "search_depth", Plan: 906, Note: "it is a constant, 4; add a closer root to search_roots",
		Description: "How many directory levels the scan descends from each root. A value above 8 is clamped with a warning."},
	{Path: "update.check", Plan: 906, Replacement: "update_check",
		Description: "Look up the latest release once a day and tell when a newer one exists. false makes no lookup at all."},
	{Path: "update.policy", Plan: 906, Replacement: "update_check", Note: "a client never replaces itself: auto-patch is gone and the notice remains",
		Description: "What to do about a newer release: notify says so; auto-patch installs patch releases by itself when installed with Homebrew, install.sh or install.ps1."},
	{Path: "agents", Plan: 906, Note: "the connected clients are a record of the connect commands, kept in the client state file (.cartographer-state.json)",
		Description: "The agent clients connected to the server, for example claude or opencode. connect and disconnect maintain it."},
	{Path: "sync_timer_opt_out", Plan: 906, Note: "it is a record of `service sync-timer uninstall`, kept in the client machine file (.cartographer-machine.json)",
		Description: "Set by `service sync-timer uninstall`: connect and setup then stop installing the sync timer themselves."},
	{Path: "mcp_approvals", Note: "the local approvals are kept in the client machine file (.cartographer-machine.json), which fails closed when unreadable",
		Description: "Local approvals of third-party MCP descriptors, hooks and executable artifacts (stored as <kind>/<name>), bound to the exact content hash. Written by the approval commands; do not edit by hand.",
		Previous: []string{
			"Local approvals of third-party MCP descriptors, bound to the exact content hash. Written by the approval commands; do not edit by hand.",
		}},
}, legacyServerRemoved...), Moved: []settingschema.Moved{
	movedTo("search_roots", "placeholders.search_roots"),
	movedTo("paths", "placeholders.paths"),
	movedTo("ignored_paths", "placeholders.ignored"),
	{From: "clients", To: "providers",
		Description: "Which KBs each connected provider receives, as <provider>: {kbs: [...]}. A provider with no entry, or an entry without kbs, receives every known KB. clients.<provider>.access: read-min connects the provider read-only with the minimal tool list (written by `connect --access read-min`; remove the key to clear it). clients.claude.config_dirs lists extra Claude Code config directories (CLAUDE_CONFIG_DIR) whose .claude.json also receives the MCP entry. With an explicit kbs list a provider also receives the KBs those KBs depend on, as the server last reported them to sync (their lineage): no_lineage: true follows none and exclude: [<kb>] never brings the named ones; the default and an entry without kbs get no lineage. Edit it with `cartographer client`.",
		Previous: []string{
			"Which KBs each connected provider receives, as <provider>: {kbs: [...]}. A provider with no entry, or an entry without kbs, receives every known KB. clients.<provider>.access: read-min connects the provider read-only with the minimal tool list (written by `connect --access read-min`; remove the key to clear it). clients.claude.config_dirs lists extra Claude Code config directories (CLAUDE_CONFIG_DIR) whose .claude.json also receives the MCP entry. Edit it with `cartographer client`.",
			"Which KBs each connected provider receives, as <provider>: {kbs: [...]}. A provider with no entry receives every known KB. Edit it with `cartographer client`.",
			"Which KBs each connected provider receives, as <provider>: {kbs: [...]}. A provider with no entry, or an entry without kbs, receives every known KB. clients.claude.config_dirs lists extra Claude Code config directories (CLAUDE_CONFIG_DIR) whose .claude.json also receives the MCP entry. Edit it with `cartographer client`.",
		}},
	{From: "kb_options", To: "knowledge_bases",
		Description: "Per-KB settings, applied to every provider on this machine. artifacts: false stops sync from provisioning that KB's skills, subagents, hooks and MCP descriptors: the ones already installed are removed at the next sync, and its skills line and subagent sentence leave the instruction block. The KB stays connected: its MCP tools and routing sentence remain. It wins over every scope and binding (scopes, clients.<provider>.kbs, workspaces, derived bindings) and never adds a KB to any of them. Absent, or artifacts: true, is the default: artifacts are synced. It has no effect on a server that does not name its KBs. access: read connects that KB read-only on every provider that receives it, while the provider's other KBs stay writable; write, or absent, is the default. It is a scope filter, not a security boundary (a client that edits its own URL drops it): hard isolation is a server token role (kb:<name>:r). It needs a server with a routed endpoint. Edit it with `cartographer client kb`.",
		Previous: []string{
			"Per-KB settings, applied to every provider on this machine. artifacts: false stops sync from provisioning that KB's skills, subagents, hooks and MCP descriptors: the ones already installed are removed at the next sync, and its skills line and subagent sentence leave the instruction block. The KB stays connected: its MCP tools and routing sentence remain. It wins over every scope and binding (scopes, clients.<provider>.kbs, workspaces, derived bindings) and never adds a KB to any of them. Absent, or artifacts: true, is the default: artifacts are synced. It has no effect on a server that does not name its KBs. Edit it with `cartographer client kb`.",
		}},
	{From: "unbound_access.default", To: "defaults.unbound_access"},
	{From: "scopes.*", To: "providers.*.scope",
		Description: "Where a provider receives KB artifacts. provider puts them under the home directory and gives every session every KB the provider receives, read-write, wherever it starts (the default; nothing moves until a provider is switched). workspace makes the folder decide: a bound folder gets its KBs with their artifacts, any other folder ($HOME included) gets the provider's KBs read-only unless unbound_access says write, and no artifact either way. A repository a KB declares in its paths.yaml is bound to that KB automatically (a derived binding, recomputed by every sync and not stored in this file).",
		Previous: []string{
			"Where a provider receives KB artifacts: provider (global, under the home directory) or workspace (each bound workspace gets its own).",
			"Where a provider receives KB artifacts. provider puts them under the home directory and gives every session every KB the provider receives, read-write, wherever it starts (the default; nothing moves until a provider is switched). workspace makes the folder decide: a bound folder gets its KBs with their artifacts, any other folder ($HOME included) gets the provider's KBs read-only and no artifact.",
			"Where a provider receives KB artifacts. provider puts them under the home directory and gives every session every KB the provider receives, read-write, wherever it starts (the default; nothing moves until a provider is switched). workspace makes the folder decide: a bound folder gets its KBs with their artifacts, any other folder ($HOME included) gets the provider's KBs read-only and no artifact. A repository a KB declares in its paths.yaml is bound to that KB automatically (a derived binding, recomputed by every sync and not stored in this file).",
		}},
	{From: "unbound_access.*", To: "providers.*.unbound_access", Except: []string{"default"},
		Description: "The access mode of a folder under no workspace binding ($HOME included), as default: <mode> for every provider and <provider>: <mode> overrides; a provider entry beats default, which beats the built-in read. read gives the provider's KBs with no write tool; write gives them read-write, still with no KB artifact (artifacts stay tied to a binding). Any other value is read. It only matters for a provider whose MCP entry is the workspace bridge (it has a binding); not a security boundary."},
	{From: "workspaces.*", To: "providers.*.workspaces",
		Description: "Which KBs a provider receives while working in a given directory, as <provider>: [{path, kbs, no_lineage, exclude, subtree, isolated}]. A folder under no binding is read-only unless unbound_access says write: the provider's KBs with no write tool and no KB artifact, $HOME included. The deepest binding wins. These entries are the explicit bindings: the ones derived from a KB's paths.yaml are not stored here. An entry on a declared repository's path replaces the derived binding (kbs: [] opts it out on this machine; bind: false in the KB's paths.yaml opts it out for everyone). A binding also receives the KBs its own KBs depend on, as the server last reported them to sync (their lineage); no_lineage: true follows none and exclude: [<kb>] never brings the named ones. A binding with subtree: true also reads, read-only, the KBs its own KBs contain (as the server last reported them to sync): no artifact, no instruction, never pulled; exclude removes them. A binding with isolated: true gets its own KBs only: no lineage, subtree, trade or transversal KB, no projected ancestor skill, and a session that names no KB outside the set (the bridge asks the server and serves no tool without its confirmation); it takes none of no_lineage, exclude and subtree.",
		Previous: []string{
			"Which KBs a provider receives while working in a given directory, as <provider>: [{path, kbs}]. An unbound workspace gets only the transversal bundle.",
			"Which KBs a provider receives while working in a given directory, as <provider>: [{path, kbs}]. A folder under no binding is read-only: the provider's KBs with no write tool and no KB artifact, $HOME included. The deepest binding wins.",
			"Which KBs a provider receives while working in a given directory, as <provider>: [{path, kbs}]. A folder under no binding is read-only: the provider's KBs with no write tool and no KB artifact, $HOME included. The deepest binding wins. These entries are the explicit bindings: the ones derived from a KB's paths.yaml are not stored here. An entry on a declared repository's path replaces the derived binding (kbs: [] opts it out on this machine; bind: false in the KB's paths.yaml opts it out for everyone).",
			"Which KBs a provider receives while working in a given directory, as <provider>: [{path, kbs}]. A folder under no binding is read-only unless unbound_access says write: the provider's KBs with no write tool and no KB artifact, $HOME included. The deepest binding wins. These entries are the explicit bindings: the ones derived from a KB's paths.yaml are not stored here. An entry on a declared repository's path replaces the derived binding (kbs: [] opts it out on this machine; bind: false in the KB's paths.yaml opts it out for everyone).",
			"Which KBs a provider receives while working in a given directory, as <provider>: [{path, kbs, no_lineage, exclude}]. A folder under no binding is read-only unless unbound_access says write: the provider's KBs with no write tool and no KB artifact, $HOME included. The deepest binding wins. These entries are the explicit bindings: the ones derived from a KB's paths.yaml are not stored here. An entry on a declared repository's path replaces the derived binding (kbs: [] opts it out on this machine; bind: false in the KB's paths.yaml opts it out for everyone). A binding also receives the KBs its own KBs depend on, as the server last reported them to sync (their lineage); no_lineage: true follows none and exclude: [<kb>] never brings the named ones.",
		}},
	{From: "signing_keys.*", To: "knowledge_bases.*.signing_keys",
		Description: "Ed25519 public keys pinned per source KB, to verify the signed artifacts it serves. Pins are configured out of band, never learned from a sync."},
	{From: "identities.*", To: "knowledge_bases.*.identity",
		Description: "The git author of this machine's writes, per KB name, with default for every other KB; without an entry, the identity git resolves in the session's repository. An empty value sends no author, and the server then names the token."},
}, Order: layoutOrder, ReorderOnMove: true}

// legacyServerKeys are the flat keys of the server, from before the server:
// group (D1731). A move cannot target a servers[] entry, so they are not in
// Retired.Moved: only Load's fallback and foldServerIntoList read them.
var legacyServerKeys = []settingschema.Moved{
	{From: "server_url", To: "server.url"},
	{From: "server_name", To: "server.name"},
	{From: "auth", To: "server.auth"},
	{From: "token", To: "server.token"},
	{From: "allow_insecure_http", To: "server.allow_insecure_http"},
}

// legacyServerRemoved records the last description of the single-server keys,
// by which the comments the schema wrote for them are told from a person's.
// foldServerIntoList leaves none of the keys for the registry to drop.
var legacyServerRemoved = []settingschema.Removed{
	{Path: "server.url", Replacement: "servers",
		Description: "MCP endpoint of the server this machine talks to. The first connect seeds it from CARTOGRAPHER_SERVER_URL when that is set."},
	{Path: "server_url", Replacement: "servers",
		Description: "MCP endpoint of the server this machine talks to. The first connect seeds it from CARTOGRAPHER_SERVER_URL when that is set."},
	{Path: "server.name", Replacement: "servers",
		Description: "Name under which the server is registered in each agent's MCP configuration."},
	{Path: "server_name", Replacement: "servers",
		Description: "Name under which the server is registered in each agent's MCP configuration."},
	{Path: "server.auth", Replacement: "servers",
		Description: "The server requires a bearer token; the clients then send the token.",
		Previous: []string{
			"The server requires a bearer token; the clients then send the one read from token_env.",
		}},
	{Path: "auth", Replacement: "servers",
		Description: "The server requires a bearer token; the clients then send the token.",
		Previous: []string{
			"The server requires a bearer token; the clients then send the one read from token_env.",
		}},
	{Path: "server.token", Replacement: "servers",
		Description: "The bearer token: ${NAME} reads it from the environment variable NAME (an unattended run falls back to the private token file `connect` wrote), anything else is the token itself, and the file is then kept private (mode 0600). The agents' MCP entries can only name a variable, so a literal token has them read $CARTOGRAPHER_TOKENS."},
	{Path: "token", Replacement: "servers",
		Description: "The bearer token: ${NAME} reads it from the environment variable NAME (an unattended run falls back to the private token file `connect` wrote), anything else is the token itself, and the file is then kept private (mode 0600). The agents' MCP entries can only name a variable, so a literal token has them read $CARTOGRAPHER_TOKENS."},
	{Path: "server.allow_insecure_http", Replacement: "servers",
		Description: "Accept a plain http:// server.url that is not loopback, sending the bearer token in clear. Off by default: the client refuses such a URL. Set by `connect --allow-insecure-http`; CARTOGRAPHER_ALLOW_INSECURE_HTTP=1 allows one run."},
	{Path: "allow_insecure_http", Replacement: "servers",
		Description: "Accept a plain http:// server.url that is not loopback, sending the bearer token in clear. Off by default: the client refuses such a URL. Set by `connect --allow-insecure-http`; CARTOGRAPHER_ALLOW_INSECURE_HTTP=1 allows one run."},
	{Path: "server.ca_file", Replacement: "servers",
		Description: "PEM file of the private CA that signed the server's https:// certificate, accepted for the server host only, in addition to the system roots (~ and $HOME are expanded; absolute). Set by `connect --ca-file`; CARTOGRAPHER_CA_FILE wins for one run. Empty: the system roots only."},
}

// layoutOrder is the order of the keys inside a provider and a knowledge base
// entry, which the table leaves to the file (the root and the groups follow the
// table): `Schema.Reorder` and `client realign --reorder` write it.
var layoutOrder = map[string][]string{
	"providers":       {"kbs", "scope", "unbound_access", "config_dirs", "access", "tools", "allow_symlinks", "no_lineage", "exclude", "workspaces"},
	"knowledge_bases": {"access", "artifacts", "identity", "signing_keys"},
}

// movedTo is the move of a key into a group (D1731). The
// comment the schema wrote above the old key is told from a person's by the
// wordings the new key's entry holds: the move changes the path, not the text.
func movedTo(from, to string) settingschema.Moved {
	k, _ := Schema.Lookup(to)
	return settingschema.Moved{From: from, To: to, Description: k.Description, Previous: k.Previous}
}

// layoutConflicts lists the keys that data sets at both the old and the new
// path of the layout with different values: Load and Save refuse such a file
// (the operator keeps one), and the realignment leaves it as it is.
func layoutConflicts(data []byte) []string {
	return append(Retired.MovedConflicts(data), settingschema.Registry{Moved: legacyServerKeys}.MovedConflicts(data)...)
}

// legacyServerPath reports whether path is a key of the single-server form.
func legacyServerPath(path string) bool {
	return slices.ContainsFunc(legacyServerRemoved, func(r settingschema.Removed) bool { return r.Path == path })
}

// hasServerForm reports whether root holds a key of the single-server form.
func hasServerForm(root *yaml.Node) bool {
	return pairIndex(root, "server") >= 0 || slices.ContainsFunc(legacyServerKeys, func(m settingschema.Moved) bool { return pairIndex(root, m.From) >= 0 })
}

// foldServerIntoList rewrites server: and the flat server keys of root as a
// one-entry servers: list. The key and value nodes are reused, so comments and
// unknown keys travel with them. A file without those keys is left as it is.
func foldServerIntoList(root *yaml.Node) ([]settingschema.Change, error) {
	if !hasServerForm(root) {
		return nil, nil
	}
	if pairIndex(root, "servers") >= 0 {
		return nil, errors.New("both servers: and the single-server keys (server:, server_url, ...) are set: keep servers: and remove the others")
	}
	// The block of unset settings of server: lists keys that end here, and no
	// list entry carries one: left in the entry, the next rewrite moved its
	// blank lines and wrote the file, and a backup, again (#3065).
	settingschema.Registry{Removed: legacyServerRemoved}.DropFromBlocks(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}})
	entry := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	at := -1
	var head, foot string
	if i := pairIndex(root, "server"); i >= 0 {
		k, v := root.Content[i], root.Content[i+1]
		if v.Kind == yaml.AliasNode {
			v = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: slices.Clone(v.Alias.Content)}
		}
		switch {
		case v.Kind == yaml.MappingNode:
			entry = v
			entry.Style = 0
		case v.Tag != "!!null":
			return nil, errors.New("server: is not a mapping: fix it first")
		}
		at, head, foot = i, k.HeadComment, k.FootComment
		if k.LineComment != "" {
			head = strings.TrimLeft(head+"\n"+k.LineComment, "\n")
		}
		root.Content = slices.Delete(root.Content, i, i+2)
	}
	// In the order of the entry's keys: name, url, auth, token, the flag.
	for _, leaf := range []string{"name", "url", "auth", "token", "allow_insecure_http"} {
		for _, m := range legacyServerKeys {
			i := pairIndex(root, m.From)
			if m.To != "server."+leaf || i < 0 {
				continue
			}
			k, v := root.Content[i], root.Content[i+1]
			if at < 0 || i < at {
				at, head, k.HeadComment = i, k.HeadComment, ""
			}
			root.Content = slices.Delete(root.Content, i, i+2)
			if at > i {
				at -= 2
			}
			if pairIndex(entry, leaf) < 0 { // equal values otherwise (layoutConflicts)
				k.Value = leaf
				entry.Content = append(entry.Content, k, v)
			}
		}
	}
	// An empty url said nothing, and a list entry takes the default for one that
	// is absent.
	if i := pairIndex(entry, "url"); i >= 0 && entry.Content[i+1].Value == "" {
		entry.Content = slices.Delete(entry.Content, i, i+2)
	}
	// name is written out, so that a second server needs no guess. Decoded, not
	// looked up: a merge key may carry it.
	var named struct {
		Name *string `yaml:"name"`
	}
	if err := entry.Decode(&named); err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	name := defaultServerName
	if named.Name != nil && *named.Name != "" {
		name = *named.Name
	} else if i := pairIndex(entry, "name"); i >= 0 {
		entry.Content[i+1].Value, entry.Content[i+1].Tag = name, "!!str"
	} else {
		entry.Content = append([]*yaml.Node{scalarKey("name"), {Kind: yaml.ScalarNode, Tag: "!!str", Value: name}}, entry.Content...)
	}
	key := scalarKey("servers")
	key.HeadComment, key.FootComment = head, foot
	list := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{entry}}
	root.Content = slices.Insert(root.Content, at, key, list)
	return []settingschema.Change{{Kind: settingschema.ChangeMoved, Path: "server",
		Detail: "now a one-entry servers: list (name " + name + "); add a second server with `cartographer connect --server-url <url> --server-name <name>`"}}, nil
}

// migrateLayout moves the keys of the old flat layout into their groups in
// data, comments kept, for a save over a file the realignment has not reached
// yet (a sync runs RealignFile first, which keeps the backup). Bytes without an
// old key are returned as they are; a conflict is an error.
func migrateLayout(data []byte) ([]byte, error) {
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil {
		return data, nil // buildDocument reports it
	}
	root := documentMapping(&doc)
	if root == nil {
		return data, nil
	}
	pending := len(splitReadMin(root)) > 0
	// The same rule as the realignment: the move must not carry the flag.
	pending = len(dropLegacyTransversal(root)) > 0 || pending
	for _, m := range Retired.Moved {
		pending = pending || pairIndex(root, strings.SplitN(m.From, ".", 2)[0]) >= 0
	}
	if !pending && !hasServerForm(root) {
		return data, nil
	}
	// The conflicts are read before the fold takes the flat keys away.
	if split, err := settingschema.Encode(&doc); err == nil {
		data = split
	}
	if c := layoutConflicts(data); len(c) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(c, "; "))
	}
	folded, err := foldServerIntoList(root)
	if err != nil {
		return nil, err
	}
	if len(folded) > 0 {
		Schema.Render(&doc) // as in prepareRealign (#3065)
		if data, err = settingschema.Encode(&doc); err != nil {
			return nil, err
		}
	}
	out, _, err := Schema.Realign(data, settingschema.Registry{Removed: legacyServerRemoved, Moved: Retired.Moved, Order: layoutOrder, ReorderOnMove: true})
	return out, err
}

// Grouped is data in the current layout: what migrateLayout would write, in
// memory, for a reader that shows a file the realignment has not reached (the
// settings report, `cartographer config`). Data it cannot move is returned as
// it is.
func Grouped(data []byte) []byte {
	if out, err := migrateLayout(data); err == nil {
		return out
	}
	return data
}

// splitReadMin writes clients.<p>.access: read-min as the two keys that replaced
// it, access: read and tools: minimal, in place and in doc root's order, and
// returns the providers it changed. The moves into providers: carry them on.
func splitReadMin(root *yaml.Node) []string {
	i := pairIndex(root, "clients")
	if i < 0 || root.Content[i+1].Kind != yaml.MappingNode {
		return nil
	}
	var done []string
	clients := root.Content[i+1]
	for j := 0; j+1 < len(clients.Content); j += 2 {
		e := clients.Content[j+1]
		if e.Kind != yaml.MappingNode {
			continue
		}
		a := pairIndex(e, "access")
		if a < 0 || e.Content[a+1].Kind != yaml.ScalarNode || e.Content[a+1].Value != AccessReadMin || pairIndex(e, "tools") >= 0 {
			continue
		}
		e.Content[a+1].Value = accessRead
		e.Content = slices.Insert(e.Content, a+2, scalarKey("tools"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: toolsMinimal})
		done = append(done, clients.Content[j].Value)
	}
	return done
}

// RealignFile brings the client config in dir up to date (D903): the removed
// keys dropped, off values reset to the default, the schema's comments written,
// and the original kept beside it as .cartographer.yaml.bak-<version>. It
// reports what it changed, and does nothing, writing no backup, to a file that
// is already in that form, or that does not exist. `sync` runs it, under the
// client-state lock, before it loads the file.
//
// The values of the keys that moved are carried over first (D906): token_env
// becomes `token: ${NAME}`, update.check becomes update_check (an
// update.policy of auto-patch becomes update_check: true, and no client
// replaces itself), and agents and sync_timer_opt_out go to the state file. The
// state file is written before the YAML loses them, and a state that cannot be
// written stops the realignment: the keys stay where they are, and still work.
func RealignFile(dir, version string) (rep settingschema.Report, backup string, err error) {
	return realignFile(dir, version, Retired)
}

// ReorderFile is RealignFile that also writes the keys of the file in the order
// of the table (`cartographer client realign --reorder`): comments and unknown
// keys travel with their neighbour, nothing else changes. Without it the order
// is rewritten only by a realignment that moves keys into their groups.
func ReorderFile(dir, version string) (rep settingschema.Report, backup string, err error) {
	reg := Retired
	reg.Reorder = true
	return realignFile(dir, version, reg)
}

func realignFile(dir, version string, reg settingschema.Registry) (rep settingschema.Report, backup string, err error) {
	// The realignment copies the file's mode to the rewrite and to the backup:
	// with a literal token in it, close the file first so neither is open.
	if data, rerr := os.ReadFile(Path(dir)); rerr == nil {
		var y struct {
			Token  string `yaml:"token"`
			Server struct {
				Token string `yaml:"token"`
			} `yaml:"server"`
			Servers []struct {
				Token string `yaml:"token"`
			} `yaml:"servers"`
		}
		if yaml.Unmarshal(data, &y) == nil {
			literal := func(t string) bool { return (&Config{Token: t}).LiteralToken() != "" }
			private := literal(y.Token) || literal(y.Server.Token)
			for _, s := range y.Servers {
				private = private || literal(s.Token)
			}
			if private {
				if terr := tightenFile(Path(dir)); terr != nil {
					return settingschema.Report{}, "", terr
				}
			}
		}
	}
	return Schema.RealignFileWith(Path(dir), reg, version, func(data []byte) ([]byte, []settingschema.Change, error) {
		return prepareRealign(dir, data)
	})
}

// tokenLabel names a token value for a message: a ${NAME} reference as it is,
// anything else as "a literal token", never its text.
func tokenLabel(v string) string {
	if strings.TrimSpace(v) == "" {
		return "empty"
	}
	if IsEnvRef(v) {
		return strings.TrimSpace(v)
	}
	return "a literal token"
}

func prepareRealign(dir string, data []byte) ([]byte, []settingschema.Change, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return data, nil, nil // Realign reports a file it cannot read
	}
	root := doc.Content[0]
	if c := layoutConflicts(data); len(c) > 0 {
		return data, nil, fmt.Errorf("%s", strings.Join(c, "; "))
	}
	var changes []settingschema.Change

	// agents into the state file, and the approvals and the opt-outs into the
	// machine file (D1728); then the registry drops them from the
	// YAML. The machine file is written first, with its backups.
	if pairIndex(root, "agents") >= 0 || pairIndex(root, "sync_timer_opt_out") >= 0 || pairIndex(root, "mcp_approvals") >= 0 {
		cfg, err := Load(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return data, nil, fmt.Errorf("moving agents to the state file: %w", err)
		}
		if err == nil {
			if cfg.machineBroken != nil {
				// Never drop the old keys while the file that should hold their
				// values cannot be read: they are all that is left of them.
				return data, nil, fmt.Errorf("the machine file is unreadable (%v): not moving the approvals, fix it, or move it aside, first", cfg.machineBroken)
			}
			movedMachine, err := writeMachineChanged(dir, cfg)
			if err != nil {
				return data, nil, fmt.Errorf("moving the approvals to the machine file: %w", err)
			}
			if movedMachine {
				changes = append(changes, settingschema.Change{Kind: settingschema.ChangeMoved, Path: "mcp_approvals, sync_timer_opt_out", Detail: "their values are in " + MachinePath(dir)})
			}
			wrote, err := writeStateChanged(dir, cfg)
			if err != nil {
				return data, nil, fmt.Errorf("moving agents to the state file: %w", err)
			}
			if wrote {
				changes = append(changes, settingschema.Change{Kind: settingschema.ChangeMoved, Path: "agents, sync_timer_opt_out", Detail: "their values are in " + StatePath(dir)})
			}
		}
	}

	edited := false
	for _, p := range splitReadMin(root) {
		changes = append(changes, settingschema.Change{Kind: settingschema.ChangeMoved, Path: "clients." + p + ".access", Detail: "now access: read with tools: minimal"})
		edited = true
	}
	// kb_options.<kb>.transversal: the flat layout does not carry the flag, so
	// the move into knowledge_bases must not make it active: it is dropped, and
	// the line says what to do instead.
	for _, kb := range dropLegacyTransversal(root) {
		changes = append(changes, settingschema.Change{Kind: settingschema.ChangeRemoved, Path: "kb_options." + kb + ".transversal",
			Detail: "the flag exists only under knowledge_bases." + kb + ".transversal; run `cartographer client kb " + kb + " --transversal=true` to set it"})
		edited = true
	}
	carried := carryRetired(&doc, root)
	changes = append(changes, carried...)
	edited = edited || len(carried) > 0
	// Last: the token_env step looks for token at the root or under server.
	folded, err := foldServerIntoList(root)
	if err != nil {
		return data, nil, err
	}
	changes = append(changes, folded...)
	if !edited && len(folded) == 0 {
		return data, changes, nil
	}
	// Rendered before it is encoded: the parser reads a block the emitter wrote
	// after a moved key back at another node, and it was written twice (#3065).
	Schema.Render(&doc)
	out, err := settingschema.Encode(&doc)
	if err != nil {
		return data, nil, err
	}
	// An alias that the move put before its anchor must not reach the disk.
	var check yaml.Node
	if err := yaml.Unmarshal(out, &check); err != nil {
		return data, nil, fmt.Errorf("the rewrite would not parse (%w): nothing is written", err)
	}
	return out, changes, nil
}

// carryRetired moves, in doc, the values of token_env and update to the keys
// that replaced them, and returns what it did. It touches no file.
func carryRetired(doc, root *yaml.Node) []settingschema.Change {
	var changes []settingschema.Change
	// token_env: NAME becomes token: ${NAME}, in place, comments kept. It is
	// never dropped without a word: when token already holds a value, or NAME
	// cannot be an environment variable, the key is removed here with a change
	// that names what was lost (the registry would drop it silently).
	if i := pairIndex(root, "token_env"); i >= 0 {
		v := root.Content[i+1]
		// The token sits at the root or, in the grouped layout, under server.
		tokParent, j := root, pairIndex(root, "token")
		if g := lookup(doc, "server"); j < 0 && g != nil && g.Kind == yaml.MappingNode {
			if k := pairIndex(g, "token"); k >= 0 {
				tokParent, j = g, k
			}
		}
		valid := v.Kind == yaml.ScalarNode && tokenEnvRef.MatchString(EnvRefToken(v.Value))
		tokenEmpty := j < 0 || (tokParent.Content[j+1].Kind == yaml.ScalarNode && strings.TrimSpace(tokParent.Content[j+1].Value) == "")
		switch {
		case valid && j < 0:
			name := v.Value
			root.Content[i].Value = "token"
			v.Value, v.Tag, v.Style = EnvRefToken(name), "!!str", 0
			changes = append(changes, settingschema.Change{Kind: settingschema.ChangeMoved, Path: "token_env", Detail: "now token: ${…}, the variable token_env named"})
		case valid && tokenEmpty:
			tv := tokParent.Content[j+1]
			ref := EnvRefToken(v.Value)
			tv.Kind, tv.Value, tv.Tag, tv.Style = yaml.ScalarNode, ref, "!!str", 0
			removePair(doc, root, i)
			changes = append(changes, settingschema.Change{Kind: settingschema.ChangeMoved, Path: "token_env", Detail: "now token: ${…}, the variable token_env named (token was empty)"})
		case valid && tokParent.Content[j+1].Value == EnvRefToken(v.Value):
			removePair(doc, root, i)
			changes = append(changes, settingschema.Change{Kind: settingschema.ChangeRemoved, Path: "token_env", Detail: "token already is " + EnvRefToken(v.Value)})
		default:
			// The value is never echoed: someone may have pasted the token itself
			// into token_env, and an alphanumeric token passes as a name.
			var detail string
			if valid {
				detail = fmt.Sprintf("token_env was dropped because token is already set (%s); to read that variable instead, set token: ${NAME}", tokenLabel(tokParent.Content[j+1].Value))
			} else {
				detail = "token_env is not an environment variable name and cannot become token: ${NAME}; set token to the reference you want"
				if !tokenEmpty {
					detail += fmt.Sprintf(" (token stays %s)", tokenLabel(tokParent.Content[j+1].Value))
				}
			}
			removePair(doc, root, i)
			changes = append(changes, settingschema.Change{Kind: settingschema.ChangeRemoved, Path: "token_env", Detail: detail})
		}
	}
	// update: {check, policy}: update_check, in the block's place.
	if i := pairIndex(root, "update"); i >= 0 {
		if m := root.Content[i+1]; m.Kind == yaml.MappingNode {
			var check, policy string
			if j := pairIndex(m, "check"); j >= 0 {
				check = m.Content[j+1].Value
			}
			if j := pairIndex(m, "policy"); j >= 0 {
				policy = m.Content[j+1].Value
			}
			want := ""
			switch {
			case check == "true" || check == "false":
				want = check
			case policy == "auto-patch":
				want = "true"
			}
			if want != "" && pairIndex(root, "update_check") < 0 {
				root.Content[i] = scalarKey("update_check")
				root.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: want}
				changes = append(changes, settingschema.Change{Kind: settingschema.ChangeMoved, Path: "update", Detail: "now update_check: " + want + "; a client never replaces itself"})
			} else {
				removePair(doc, root, i)
				changes = append(changes, settingschema.Change{Kind: settingschema.ChangeRemoved, Path: "update", Detail: "a client never replaces itself; update_check is true unless set"})
			}
		}
	}
	return changes
}
