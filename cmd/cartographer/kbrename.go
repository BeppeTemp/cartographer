package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/service"
	"gopkg.in/yaml.v3"
)

// renamePlan is what the preflight determined, before anything moved. It
// carries both what the command will change and what it will only report:
// a KB's name is an identity, and most of the places that use it are
// configured out of band (D177).
type renamePlan struct {
	Old, New         string
	OldPath, NewPath string

	// DataDir is the data dir, whose state file records the alias (D906).
	DataDir string

	// ConfigPath is the server config to rewrite, "" when none exists.
	// EntryIndex is the kbs[] entry to rewrite, -1 when the KB is mounted
	// by discovery and has no entry at all.
	ConfigPath string
	EntryIndex int

	// Scopes and ClientKeys are references to the old name this command
	// deliberately does NOT migrate: rewriting an operator's auth
	// configuration silently would be worse than telling them what to change.
	Scopes     []string
	ClientKeys []string
	RegistryKB bool // registry.kb names the old KB

	// Bindings are this machine's client bindings that select the KB by its
	// old name (providers.<p>.kbs, providers.<p>.workspaces[].kbs). They are rewritten
	// after the move: sync treats a bound name the server no longer
	// advertises as a stale selection and aborts, so leaving them would
	// make every sync fail (D754). Empty when the client points at another
	// server, whose KBs this rename does not touch.
	Bindings []string

	// Options are the knowledge_bases entries of <old>, which follow the KB (#2424).
	Options []optionMove

	// Credentials are the KB's own files of the credentials directory
	// (<old>.ssh, .token, .age, .signing, D905), moved to <new>.<kind> with the
	// directory: they are looked up by KB name, so left behind the renamed KB
	// would lose its key, its decryption and the signature of its manifest.
	Credentials []credMove

	// Theirs: where another server's bare knowledge_bases.<new> entry moves.
	Theirs []string
}

// credMove is one credential file to rename.
type credMove struct{ From, To string }

// credentialKinds are the per-KB credential kinds of the credentials directory.
var credentialKinds = []string{config.CredentialSSH, config.CredentialToken, config.CredentialAge, config.CredentialSigning}

// kbCredentialDir is the credentials directory in effect for a data dir and an
// optional loaded server config.
func kbCredentialDir(dataDir string, cfg *config.Config) string {
	c := &config.Config{Data: dataDir}
	if cfg != nil {
		c.CredentialsDir = cfg.CredentialsDir
	}
	return c.CredentialsPath()
}

// kbCredentialFiles lists the KB's own credential files that exist, one per kind.
func kbCredentialFiles(credDir, name string) []string {
	var out []string
	for _, kind := range credentialKinds {
		if p, ok := config.KBCredentialFile(credDir, name, kind); ok {
			out = append(out, p)
		}
	}
	return out
}

// lockKBForChange opens the KB at root and takes its advisory process lock
// without waiting, as import and reauthor do (D155): rename and unmount edit a
// clone the running service may be committing to, and a commit landing between
// the "pushed" check and the move or delete would be lost. The lock is held from
// the preflight and released by the caller just before the destructive step
// (Windows cannot move a directory that holds an open lock file).
func lockKBForChange(root, command string) (release func(), err error) {
	k, err := kb.Open(root)
	if err != nil {
		return nil, err
	}
	release, err = k.AcquireProcessLock(0, command)
	if err != nil {
		return nil, fmt.Errorf("%w\n  The KB is in use: stop the service (cartographer service stop), run this again, then start it", err)
	}
	return release, nil
}

// cmdKBRename implements `cartographer kb rename <old> <new> [--data <dir>]
// [--config <path>] [--restart]`.
//
// It is offline and local: the data dir and the local server config, never a
// server, a client or a git remote. The git `origin` is untouched — renaming
// a local mount point is not renaming a repository. The scope is deliberately
// bounded to the pair (directory, server config), which is the only rollback
// that can honestly be implemented, with a preflight that reports every other
// reference it can find (D177).
func cmdKBRename(args []string) int {
	var old, newName string

	fs := flag.NewFlagSet("kb rename", flag.ExitOnError)
	dataFlag := fs.String("data", "", "KB data directory (default: the server config's data:, or "+defaultDataDir()+")")
	configFlag := fs.String("config", "", "Server config YAML to rewrite (default: the standard path)")
	localFlag := fs.Bool("local", false, "Act on the local data dir even though the client points at a remote server")
	restartFlag := fs.Bool("restart", false, "Restart the local service and wait until healthy after the rename")
	if code := bindPositionals("kb rename", parseFlagsAnywhere(fs, args), &old, &newName); code != 0 {
		return code
	}

	if old == "" || newName == "" {
		fmt.Fprintln(os.Stderr, "Usage: cartographer kb rename <old> <new> [--data <dir>] [--config <path>] [--restart]")
		return 2
	}
	if code := checkLocalTarget("kb rename", *dataFlag, *localFlag, old); code != 0 {
		return code
	}
	if code := checkOneLocalServer("kb rename", *configFlag, old); code != 0 {
		return code
	}
	dataDir := *dataFlag
	if dataDir == "" {
		dataDir = resolveServerDataDir(*configFlag)
	}

	plan, err := planKBRename(old, newName, dataDir, *configFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	printRenamePreflight(os.Stdout, plan)

	release, err := lockKBForChange(plan.OldPath, "cartographer kb rename")
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	defer release()
	// Released by applyKBRename right before the directory moves.
	if err := applyKBRename(plan, release); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}

	fmt.Printf("KB %q renamed to %q at %s\n", plan.Old, plan.New, plan.NewPath)
	if plan.EntryIndex >= 0 {
		fmt.Printf("updated the kbs[] entry in %s\n", plan.ConfigPath)
	}
	fmt.Printf("recorded the alias %s → %s in %s (restart the server to apply it)\n", plan.Old, plan.New, config.ServerStatePath(plan.DataDir))
	if len(plan.Bindings) > 0 || len(plan.Options) > 0 || len(plan.Theirs) > 0 {
		if err := rewriteBindings(plan.Old, plan.New); err != nil {
			fmt.Fprintf(os.Stderr, "Error: the KB is renamed, but this machine's client bindings still name %q: %v\n", plan.Old, err)
			// Fixed text: it prints when the config could not be rewritten, so the
			// stored options are unknown here; the placeholder says a bind
			// replaces them whole and a bare one would drop them.
			fmt.Fprintf(os.Stderr, "  rebind each one by hand: `cartographer client unbind <provider> %s` then `cartographer client bind <provider> %s` (repeat its options: [--no-lineage | --exclude <kbs>]; `cartographer client show <provider>` prints them)\n", plan.Old, plan.New)
			return 1
		}
		if len(plan.Bindings) > 0 {
			fmt.Printf("rewrote %d client binding(s) in this machine's .cartographer.yaml\n", len(plan.Bindings))
		}
		for _, m := range plan.Options {
			fmt.Printf("%s knowledge_bases.%s to knowledge_bases.%s in this machine's .cartographer.yaml\n", m.verb("moved", "copied"), m.From, m.To)
		}
		for _, q := range plan.Theirs {
			fmt.Printf("moved knowledge_bases.%s, another server's, to knowledge_bases.%s in this machine's .cartographer.yaml\n", plan.New, q)
		}
	}
	fmt.Println("every connected client realigns its MCP entries on its next `cartographer sync`.")
	return printPostCreateGuidanceFn(*configFlag, "", *restartFlag)
}

// planKBRename validates the rename and collects what it affects, writing
// nothing. A KB is recognised by data/index.md — the same file kb.Open
// checks — read directly, because kb.Open self-migrates the repository's
// git-exclude entry and a preflight must not write into what it inspects.
func planKBRename(old, newName, dataDir, configPath string) (*renamePlan, error) {
	if err := validateKBName(old); err != nil {
		return nil, err
	}
	if err := validateKBName(newName); err != nil {
		return nil, err
	}
	if old == newName {
		return nil, fmt.Errorf("KB %q is already called that", old)
	}

	p := &renamePlan{
		Old: old, New: newName,
		OldPath:    filepath.Join(dataDir, old),
		NewPath:    filepath.Join(dataDir, newName),
		EntryIndex: -1,
		DataDir:    dataDir,
	}
	if !hasDataDirEntry(dataDir, old) {
		return nil, noLocalKBError(old, dataDir)
	}
	if _, err := os.Stat(filepath.Join(p.OldPath, "data", "index.md")); err != nil {
		if os.IsNotExist(err) {
			if _, derr := os.Stat(p.OldPath); os.IsNotExist(derr) {
				return nil, noLocalKBError(old, dataDir)
			}
		}
		return nil, fmt.Errorf("%s is not an OKF KB (no data/index.md): nothing to rename", p.OldPath)
	}
	if _, err := os.Stat(p.NewPath); err == nil {
		return nil, fmt.Errorf("%s already exists", p.NewPath)
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if configPath == "" {
		if resolved, err := service.ConfigPath(); err == nil {
			configPath = resolved
		}
	}
	// The client bindings are this machine's, not the server config's: they
	// are planned whether or not a server config exists (#2358).
	if err := planServerSide(p, configPath, old); err != nil {
		return nil, err
	}
	p.ClientKeys = clientRefs(old)
	p.Bindings = bindingRefs(old)
	p.Options = kbOptionMoves(old, newName)
	p.Theirs = theirKBOptionRefs(old, newName)
	return p, nil
}

// planServerSide plans what depends on the server config: the kbs[] entry, the
// auth scopes to report and the credential directory. With no config file only
// the credential moves are planned.
func planServerSide(p *renamePlan, configPath, old string) error {
	if configPath == "" {
		return planCredentialMoves(p, nil)
	}
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		return planCredentialMoves(p, nil)
	}
	cfg, err := kbregistry.Load(configPath)
	if err != nil {
		return fmt.Errorf("server config %s cannot be read, refusing to rewrite it: %w", configPath, err)
	}
	p.ConfigPath = configPath
	if err := planCredentialMoves(p, cfg); err != nil {
		return err
	}
	if err := locateKBEntry(p, cfg); err != nil {
		return err
	}
	p.Scopes = scopeRefs(cfg, old)
	p.RegistryKB = cfg.Registry.KB == old
	return nil
}

// planCredentialMoves lists the KB's credential files to rename. A file already
// named for the new KB is a refusal: overwriting a credential is not a rename.
func planCredentialMoves(p *renamePlan, cfg *config.Config) error {
	credDir := kbCredentialDir(p.DataDir, cfg)
	for _, kind := range credentialKinds {
		from, ok := config.KBCredentialFile(credDir, p.Old, kind)
		if !ok {
			continue
		}
		to := filepath.Join(credDir, p.New+"."+kind)
		if _, err := os.Lstat(to); err == nil {
			return fmt.Errorf("%s already exists: it would be replaced by %s; move one of them away first", to, from)
		}
		p.Credentials = append(p.Credentials, credMove{From: from, To: to})
	}
	return nil
}

// locateKBEntry finds the kbs[] entry that mounts the KB, by resolved name or
// by path. More than one match is a refusal: guessing here silently detaches
// a KB from its configuration. NO match is not a refusal — a KB created by
// `kb create` or found by discovery legitimately has no entry (D151), and
// renaming its directory is then the whole job.
func locateKBEntry(p *renamePlan, cfg *config.Config) error {
	i, err := findKBEntry(p.Old, p.ConfigPath, cfg)
	if err != nil {
		return err
	}
	p.EntryIndex = i
	return nil
}

// findKBEntry is the lookup behind locateKBEntry, shared with `kb unmount`: the
// index of the one kbs[] entry matching the KB by resolved name, -1 for none, an
// error for several. Only an entry with a remote is a mount (D903).
func findKBEntry(name, configPath string, cfg *config.Config) (int, error) {
	var matches []int
	for i, spec := range cfg.KBs {
		if spec.Remote != "" && resolveKBName(spec, "") == name {
			matches = append(matches, i)
		}
	}
	if len(matches) > 1 {
		var found []string
		for _, i := range matches {
			found = append(found, fmt.Sprintf("kbs[%d] (name=%q remote=%q)", i, cfg.KBs[i].Name, gitx.RedactRemoteURL(cfg.KBs[i].Remote)))
		}
		return -1, fmt.Errorf("KB %q matches %d entries in %s: %s — make the intended one unambiguous first",
			name, len(matches), configPath, strings.Join(found, ", "))
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return -1, nil
}

// scopeRefs lists the configured tokens whose scopes name the old KB. They
// are reported, never rewritten: a token is a credential, and editing one on
// an operator's behalf is not this command's business.
func scopeRefs(cfg *config.Config, old string) []string {
	var refs []string
	prefix := "kb:" + old + ":"
	for i, tok := range cfg.Auth.Tokens {
		id := tok.ID
		if id == "" {
			id = fmt.Sprintf("tokens[%d]", i)
		}
		for _, s := range tok.Scopes {
			if strings.HasPrefix(s, prefix) {
				refs = append(refs, fmt.Sprintf("%s: %s", id, s))
			}
		}
	}
	for _, role := range cfg.Auth.Roles {
		for i, rule := range role.Rules {
			if rule.KB == old {
				refs = append(refs, fmt.Sprintf("role %q rule %d: kb: %s", role.Name, i, rule.KB))
			}
		}
		for _, k := range role.KBs {
			if k == old {
				refs = append(refs, fmt.Sprintf("role %q kbs: %s", role.Name, k))
			}
		}
	}
	return refs
}

// clientRefs lists the keys of this machine's client config held under the old
// KB name: a signing key pin, an MCP approval, the writer's identity (D904).
// Each is configured out of band and none is migrated by a later sync; a stale
// identities entry would silently hand the KB to the default identity. The
// identities default entry applies to every KB, so it is never listed.
func clientRefs(old string) []string {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return nil
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		return nil
	}
	var refs []string
	if _, ok := cfg.SigningKeys[old]; ok {
		refs = append(refs, fmt.Sprintf("knowledge_bases[%q].signing_keys", old))
	}
	// With several servers an approval is stored as <server>/<kb>; another
	// server's KB of that name is not the one renamed.
	local := localSpellings(cfg, old)
	for _, source := range slices.Sorted(maps.Keys(cfg.MCPApprovals)) {
		if source == old || slices.Contains(local, source) {
			refs = append(refs, fmt.Sprintf("approvals[%q] (machine file)", source))
		}
	}
	if _, ok := cfg.Identities[old]; ok && old != clientconfig.IdentityDefault {
		refs = append(refs, fmt.Sprintf("knowledge_bases[%q].identity", old))
	}
	return refs
}

// localSpellings is how the client file may name the local server's KB old: bare
// (unless another server serves it too) and qualified.
func localSpellings(cfg *clientconfig.Config, old string) []string {
	if at := cfg.ServerNames(); len(at) < 2 {
		return []string{clientconfig.QualifiedName(at[0], old), old}
	}
	local := localServerOf(cfg, old)
	if local == nil {
		return nil
	}
	out := []string{clientconfig.QualifiedName(local.ServerName, old)}
	if len(otherServersOf(cfg, old, old)) > 0 {
		return out
	}
	return append(out, old)
}

// localServerOf is the server on this machine that serves kb, else the first on
// it: with two on this machine, checkLocalTarget accepted the one that serves it.
// nil when several could be it.
func localServerOf(cfg *clientconfig.Config, kb string) *clientconfig.Config {
	switch local := localServers(cfg, kb); len(local) {
	case 0:
		return loopbackView(cfg)
	case 1:
		return local[0]
	}
	return nil
}

// localServers are the servers of the list that may be the local one of kb.
// Those on the port of the local server's config are it: a loopback url on
// another port is then a tunnel to a remote server.
func localServers(cfg *clientconfig.Config, kb string) []*clientconfig.Config {
	perServer, port := cachedKBs(cfg), localServerPort()
	var onPort, serving []*clientconfig.Config
	for _, s := range cfg.ServerNames() {
		view, err := serverView(cfg, s)
		if err != nil || !isLoopbackURL(view.ServerURL) {
			continue
		}
		serves := slices.Contains(perServer[s], kb)
		if u, err := url.Parse(view.ServerURL); err == nil && port != "" && u.Port() == port {
			onPort = append(onPort, view)
		}
		if serves {
			serving = append(serving, view)
		}
	}
	if len(onPort) > 0 {
		return onPort
	}
	return serving
}

// localServerConfig is the --config of a kb rename or unmount, "" the service's.
var localServerConfig string

// localServerPort is the port the local server's config listens on, "" unknown.
func localServerPort() string {
	path := localServerConfig
	if path == "" {
		var err error
		if path, err = service.ConfigPath(); err != nil {
			return ""
		}
	}
	cfg, err := config.Load(path)
	if err != nil {
		return ""
	}
	_, port, err := net.SplitHostPort(cfg.HTTP)
	if err != nil {
		return ""
	}
	return port
}

// checkOneLocalServer refuses command when several servers of the list could be
// the local one of kb: it would rewrite the bindings of one of them.
func checkOneLocalServer(command, configPath, kb string) int {
	localServerConfig = configPath
	cfg := localClientConfig()
	if cfg == nil || len(cfg.ServerNames()) < 2 {
		return 0
	}
	local := localServers(cfg, kb)
	if len(local) < 2 {
		return 0
	}
	var names []string
	for _, v := range local {
		names = append(names, fmt.Sprintf("%s (%s)", v.ServerName, clientconfig.PublicURL(v.ServerURL)))
	}
	fmt.Fprintf(os.Stderr, "Error: `%s`: %s are all on this machine and may serve %q: pass --config <the local server's config>, whose port says which one it is\n", command, strings.Join(names, ", "), kb)
	return 2
}

// otherServersOf are the servers known to serve kb, but the local one of old.
func otherServersOf(cfg *clientconfig.Config, old, kb string) []string {
	local := localServerOf(cfg, old)
	if len(cfg.ServerNames()) < 2 || local == nil {
		return nil
	}
	var out []string
	for server, kbs := range cachedKBs(cfg) {
		if server != local.ServerName && slices.Contains(kbs, kb) {
			out = append(out, server)
		}
	}
	return out
}

// renamedSpelling is what was becomes, qualified if a bare newName would also mean
// another server's KB. An empty newName stays empty.
func renamedSpelling(cfg *clientconfig.Config, was, newName string) string {
	if newName == "" {
		return ""
	}
	if s, _, ok := clientconfig.SplitQualified(was); ok {
		return clientconfig.QualifiedName(s, newName)
	}
	if len(otherServersOf(cfg, was, newName)) > 0 {
		return clientconfig.QualifiedName(localServerOf(cfg, was).ServerName, newName)
	}
	return newName
}

// bindingRefs lists this machine's client bindings that name the old KB, as
// "providers.<p>" and "providers.<p>.workspaces <path>" (a KB named only in an
// exclude list counts: rewriteBindings and removeBindings handle it). None when the client points at a
// non-loopback server: its bindings name that server's KBs, not the local one
// being renamed (--local / --data on such a machine).
func bindingRefs(old string) []string {
	cfg := localClientConfig()
	if cfg == nil {
		return nil
	}
	spellings := localSpellings(cfg, old)
	named := func(list []string) bool {
		return slices.ContainsFunc(spellings, func(n string) bool { return containsString(list, n) })
	}
	var refs []string
	for _, p := range slices.Sorted(maps.Keys(cfg.Clients)) {
		if b := cfg.Clients[p]; named(b.KBs) || named(b.Exclude) {
			refs = append(refs, "providers."+p)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(cfg.Workspaces)) {
		for _, w := range cfg.Workspaces[p] {
			if named(w.KBs) || named(w.Exclude) {
				refs = append(refs, "providers."+p+".workspaces "+w.Path)
			}
		}
	}
	return refs
}

// localClientConfig is this machine's client config, nil when it cannot be read
// or points at no server on this machine: what it names is then not local.
func localClientConfig() *clientconfig.Config {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return nil
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || (cfg.ServerURL != "" && !isLoopbackURL(cfg.ServerURL) && loopbackView(cfg) == nil) {
		return nil
	}
	return cfg
}

// optionMove is one knowledge_bases entry to change; Copy keeps From.
type optionMove struct {
	From, To string
	Copy     bool
}

func (m optionMove) verb(move, copied string) string {
	if m.Copy {
		return copied
	}
	return move
}

// kbOptionMoves lists what renameKBOptions changes.
func kbOptionMoves(old, newName string) []optionMove {
	cfg := localClientConfig()
	if cfg == nil {
		return nil
	}
	spellings := localSpellings(cfg, old)
	var out []optionMove
	for _, was := range spellings {
		if _, ok := cfg.KBOptions[was]; ok {
			out = append(out, optionMove{From: was, To: renamedSpelling(cfg, was, newName)})
		}
	}
	// A rename copies a bare entry another server shares; an unmount leaves it.
	if _, ok := cfg.KBOptions[old]; ok && newName != "" && len(spellings) > 0 && !slices.Contains(spellings, old) {
		out = append(out, optionMove{From: old, To: renamedSpelling(cfg, spellings[0], newName), Copy: true})
	}
	return out
}

// theirKBOptionRefs need the client file rewritten even if nothing names the old KB.
func theirKBOptionRefs(old, newName string) []string {
	cfg := localClientConfig()
	if cfg == nil {
		return nil
	}
	if _, ok := cfg.KBOptions[newName]; !ok {
		return nil
	}
	var out []string
	for _, s := range otherServersOf(cfg, old, newName) {
		out = append(out, clientconfig.QualifiedName(s, newName))
	}
	slices.Sort(out)
	return out
}

// renameKBOptions moves, or drops, the options of old. Neither KB takes the other's:
// another server's entry is moved aside, and a bare one it shares is copied.
func renameKBOptions(cfg *clientconfig.Config, old, newName string) {
	spellings := localSpellings(cfg, old)
	if len(spellings) == 0 {
		return
	}
	others := otherServersOf(cfg, old, newName)
	if o, ok := cfg.KBOptions[newName]; ok && len(others) > 0 {
		for _, s := range others {
			q := clientconfig.QualifiedName(s, newName)
			if _, set := cfg.KBOptions[q]; set {
				cfg.CopyKBOption(newName, q)
			} else {
				cfg.KBOptions[q] = o
			}
		}
		delete(cfg.KBOptions, newName)
	}
	for _, was := range spellings {
		now := renamedSpelling(cfg, was, newName)
		// Both local spellings may end on one entry: the qualified one, first,
		// wins and the bare one fills what it leaves unset.
		if _, taken := cfg.KBOptions[now]; taken && len(others) > 0 {
			cfg.CopyKBOption(was, now)
		}
		cfg.RenameKBOption(was, now)
		if newName != "" && !slices.Contains(spellings, old) {
			cfg.CopyKBOption(old, now)
		}
	}
}

// rewriteBindings replaces old with new (empty: drops it) in every client and workspace binding
// of this machine's client config, keeping each list's order. A list that
// already names new drops old instead of naming new twice.
func rewriteBindings(old, newName string) error {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return err
	}
	return withClientConfig(dir, func(cfg *clientconfig.Config) error {
		for _, was := range localSpellings(cfg, old) {
			now := renamedSpelling(cfg, was, newName)
			for p, b := range cfg.Clients {
				b.KBsSet = b.KBsSet || now == "" && containsString(b.KBs, was)
				b.KBs, b.Exclude = renameInBinding(b.KBs, b.Exclude, was, now)
				cfg.Clients[p] = b
			}
			for p, ws := range cfg.Workspaces {
				for i := range ws {
					ws[i].KBs, ws[i].Exclude = renameInBinding(ws[i].KBs, ws[i].Exclude, was, now)
				}
				cfg.Workspaces[p] = ws
			}
		}
		renameKBOptions(cfg, old, newName)
		// The derived state holds run names: a bare one another server serves would
		// give the consent to that server's KB.
		now := renamedSpelling(cfg, old, newName)
		consent, derived := false, false
		for _, was := range localSpellings(cfg, old) {
			// Consent first: it reads the derived bindings still naming was.
			consent = cfg.RenameConsentKB(was, now) || consent
			derived = cfg.RenameDerivedKB(was, now) || derived
		}
		if consent {
			if err := clientconfig.SaveConsent(dir, cfg.Consent()); err != nil {
				return err
			}
		}
		if derived {
			if err := clientconfig.SaveDerived(dir, cfg.Derived()); err != nil {
				return err
			}
		}
		return nil
	})
}

// renameInBinding renames old in both lists of one binding. When newName is
// already in the other list the rename would bind and exclude the same KB: the
// bound one wins (exclude only removes KBs that came by lineage), so the
// exclude entry goes.
func renameInBinding(kbs, exclude []string, old, newName string) ([]string, []string) {
	kbs, exclude = renameInList(kbs, old, newName), renameInList(exclude, old, newName)
	if len(exclude) == 0 || newName == "" {
		return kbs, exclude
	}
	kept := make([]string, 0, len(exclude))
	for _, k := range exclude {
		if !containsString(kbs, k) {
			kept = append(kept, k)
		}
	}
	return kbs, kept
}

func renameInList(list []string, old, newName string) []string {
	if !containsString(list, old) {
		return list
	}
	has := containsString(list, newName)
	out := make([]string, 0, len(list))
	for _, n := range list {
		switch {
		case n == old && !has && newName != "":
			out = append(out, newName)
		case n == old:
		default:
			out = append(out, n)
		}
	}
	return out
}

// printRenamePreflight states what will change and what the operator must
// change themselves. The second list is the point: a rename that quietly left
// an operator with a token scoped to a name nothing answers to would be a
// worse outcome than a noisy one.
func printRenamePreflight(w io.Writer, p *renamePlan) {
	fmt.Fprintf(w, "renaming %s → %s\n", p.OldPath, p.NewPath)
	switch {
	case p.ConfigPath == "":
		fmt.Fprintln(w, "no server config found: only the server-side registration is skipped (the directory, the alias and this machine's client bindings still change)")
	case p.EntryIndex < 0:
		fmt.Fprintf(w, "%s has no kbs[] entry for this KB (mounted by discovery): no entry is created\n", p.ConfigPath)
	default:
		fmt.Fprintf(w, "%s: rewriting kbs[%d]\n", p.ConfigPath, p.EntryIndex)
	}
	fmt.Fprintf(w, "%s: recording the alias %s → %s, so a stale routed ?kbs=%s still reaches the KB\n", config.ServerStatePath(p.DataDir), p.Old, p.New, p.Old)
	for _, b := range p.Bindings {
		fmt.Fprintf(w, "this machine's .cartographer.yaml: rewriting the %s binding\n", b)
	}
	for _, q := range p.Theirs {
		fmt.Fprintf(w, "this machine's .cartographer.yaml: moving knowledge_bases.%s, another server's, to knowledge_bases.%s\n", p.New, q)
	}
	for _, m := range p.Options {
		fmt.Fprintf(w, "this machine's .cartographer.yaml: %s knowledge_bases.%s to knowledge_bases.%s\n", m.verb("moving", "copying"), m.From, m.To)
	}
	for _, c := range p.Credentials {
		fmt.Fprintf(w, "credentials: renaming %s → %s\n", c.From, c.To)
	}
	if len(p.Scopes) == 0 && len(p.ClientKeys) == 0 && !p.RegistryKB {
		return
	}
	fmt.Fprintf(w, "\nNOT migrated by this command or by a later sync — update them yourself:\n")
	for _, s := range p.Scopes {
		fmt.Fprintf(w, "  auth scope in %s → %s\n", p.ConfigPath, s)
	}
	if p.RegistryKB {
		fmt.Fprintf(w, "  registry.kb in %s → %s\n", p.ConfigPath, p.Old)
	}
	for _, k := range p.ClientKeys {
		fmt.Fprintf(w, "  %s in this machine's .cartographer.yaml\n", k)
	}
}

// applyKBRename moves the directory, records the alias in the server state
// file and rewrites the config entry, or none of them. The directory goes first
// because it is the operation that can fail for reasons outside this process
// (permissions, a different filesystem); a failure after it is undone by
// renaming it back and restoring the state file, which is the only rollback
// this command claims.
func applyKBRename(p *renamePlan, release func()) error {
	if release != nil {
		release()
	}
	if err := os.Rename(p.OldPath, p.NewPath); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			return fmt.Errorf("%s and %s are on different filesystems: move the KB yourself (a recursive copy would silently change the ownership and timestamps of a git repository), then rerun with the directory already in place", p.OldPath, p.NewPath)
		}
		return err
	}
	var movedCreds []credMove
	undo := func(cause error) error {
		for i := len(movedCreds) - 1; i >= 0; i-- {
			c := movedCreds[i]
			if back := os.Rename(c.To, c.From); back != nil {
				cause = fmt.Errorf("%w (and the credential file could not be renamed back: %v — it is now at %s)", cause, back, c.To)
			}
		}
		if back := os.Rename(p.NewPath, p.OldPath); back != nil {
			return fmt.Errorf("%w (and the directory could not be renamed back: %v — it is now at %s)", cause, back, p.NewPath)
		}
		return cause
	}
	for _, c := range p.Credentials {
		if err := os.Rename(c.From, c.To); err != nil {
			return undo(fmt.Errorf("rename the credential file %s: %w", c.From, err))
		}
		movedCreds = append(movedCreds, c)
	}
	prev, err := settleAliases(p.DataDir, p.ConfigPath)
	if err != nil {
		return undo(err)
	}
	if err := config.WriteServerState(p.DataDir, config.ServerState{KBAliases: config.RecordKBRename(prev, p.Old, p.New)}); err != nil {
		return undo(fmt.Errorf("record the alias: %w", err))
	}
	if p.ConfigPath == "" || p.EntryIndex < 0 {
		return nil
	}
	if err := rewriteServerConfig(p); err != nil {
		if rerr := config.WriteServerState(p.DataDir, config.ServerState{KBAliases: prev}); rerr != nil {
			err = fmt.Errorf("%w (and the alias could not be removed from %s: %v)", err, config.ServerStatePath(p.DataDir), rerr)
		}
		return undo(err)
	}
	return nil
}

// rewriteServerConfig edits the kbs[] entry of the server config in place
// through a yaml.Node document, so the operator's comments, key order and
// unmodelled fields survive: a rename must not silently reformat a
// hand-written server config.
func rewriteServerConfig(p *renamePlan) error {
	data, err := os.ReadFile(p.ConfigPath)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", p.ConfigPath, err)
	}
	entry, err := kbEntryNode(&doc, p.EntryIndex)
	if err != nil {
		return fmt.Errorf("%s: %w", p.ConfigPath, err)
	}
	rewriteEntryNode(entry, p)

	return config.WriteYAML(p.ConfigPath, &doc)
}

func rewriteEntryNode(entry *yaml.Node, p *renamePlan) {
	// No `path` key: it is retired (D903) and the loader ignores it.
	if name := mapValue(entry, "name"); name != nil {
		name.Value = p.New
		name.Tag = "!!str"
	} else if mapValue(entry, "remote") != nil {
		// The name was derived from the remote, which the rename does not
		// touch: without an explicit name the KB would keep its old identity.
		entry.Content = append(entry.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "name"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: p.New})
		config.Schema.CommentKey(entry, "name", "kbs[].name")
	}
}

// kbEntryNode returns the index-th element of the kbs sequence.
func kbEntryNode(doc *yaml.Node, index int) (*yaml.Node, error) {
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, errors.New("not a YAML document")
	}
	kbs := mapValue(doc.Content[0], "kbs")
	if kbs == nil || kbs.Kind != yaml.SequenceNode {
		return nil, errors.New("no kbs: sequence")
	}
	if index >= len(kbs.Content) {
		return nil, fmt.Errorf("kbs[%d] is out of range", index)
	}
	entry := kbs.Content[index]
	if entry.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("kbs[%d] is not a mapping", index)
	}
	return entry, nil
}

// mapValue returns the value node for key in a mapping node, or nil.
func mapValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}
