package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// cmdApprove manages client-local, hash-bound approvals for MCP descriptors,
// hooks and artifacts shipping an executable file (D906, D1141). It never sends
// an approval to the server.
// Seams for the tests: the manifest fetch needs a server and the prompt a terminal.
var (
	approveManifest    = fetchMergedManifestFor
	approveInteractive = isInteractive
)

const approveUsage = "Usage: cartographer approve [revoke] <kind> <name> [--kb <kb>] [--yes] [--sync]   (kind: mcp, hook, skill, agent)\n       cartographer approve --pending [--kb <kb>] [--yes] [--sync]\n  --pending reviews every pending artifact, MCP descriptors one by one ([y/N] each, never under --yes)\n  --sync runs cartographer sync right after the approval (or the revoke) is written"

// approveSyncFollows is true while cmdApprove has --sync to run: the messages
// then do not tell the operator to run the sync that is about to run.
var approveSyncFollows bool

// syncAdvice is the "; run cartographer sync to <what>" tail of an approval
// message, empty when --sync runs it right after.
func syncAdvice(what string) string {
	if approveSyncFollows {
		return ""
	}
	return "; run cartographer sync to " + what
}

func cmdApprove(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprintln(os.Stdout, approveUsage)
		return 0
	}
	// --sync is stripped here so both forms and revoke share it; a refused or
	// declined approval returns before it is looked at.
	runSync := false
	if i := slices.Index(args, "--sync"); i >= 0 {
		runSync, args = true, slices.Delete(slices.Clone(args), i, i+1)
	}
	approveSyncFollows = runSync
	defer func() { approveSyncFollows = false }()
	then := func(code int) int {
		if code == 0 && runSync {
			return syncFn(nil)
		}
		return code
	}
	if i := slices.Index(args, "--pending"); i >= 0 {
		code, approved := cmdApprovePending(slices.Delete(slices.Clone(args), i, i+1))
		if !approved {
			// Nothing pending, a declined prompt or an error: no sync.
			return code
		}
		return then(code)
	}
	revoke := false
	if len(args) > 0 && args[0] == "revoke" {
		revoke, args = true, args[1:]
	}
	if len(args) == 0 || !approvableKind(args[0]) {
		fmt.Fprintln(os.Stderr, approveUsage)
		return 2
	}
	kind := args[0]
	name, kbName, yes, ok := parseApproveMCPArgs(args[1:])
	if !ok {
		fmt.Fprintln(os.Stderr, approveUsage)
		return 2
	}
	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", describeClientConfigError(dir, err))
		return 2
	}
	if revoke {
		// "Nothing to revoke" and "ambiguous" are different answers, and a
		// revoke of an approval that was never given must not claim success.
		matches := approvalSources(cfg, approvalEntryName(kind, name))
		var kbs []string
		for _, source := range matches {
			kbs = append(kbs, cfg.KBIdentity(source))
		}
		slices.Sort(kbs)
		switch {
		case kbName != "" && len(cfg.RevocableApprovals(kbName, approvalEntryName(kind, name))) == 0:
			fmt.Fprintf(os.Stderr, "Error: no approval for %s %s from KB %s to revoke\n", kind, name, kbName)
			if _, bare, ok := clientconfig.SplitQualified(kbName); ok && slices.Contains(matches, bare) {
				fmt.Fprintf(os.Stderr, "%s %s is approved as %s, which no longer says which server it was given for: revoke it with --kb %s\n", kind, name, bare, bare)
			}
			return 2
		case kbName == "" && len(matches) == 0:
			fmt.Fprintf(os.Stderr, "Error: no approval for %s %s to revoke\n", kind, name)
			return 2
		case kbName == "" && len(slices.Compact(kbs)) > 1:
			fmt.Fprintf(os.Stderr, "Error: revoke is ambiguous: %s %s is approved from %s; pass --kb <name>\n", kind, name, strings.Join(matches, ", "))
			return 2
		case kbName == "":
			// The name of the run, whatever server it is stored for.
			kbName = cfg.KBIdentity(matches[0])
		}
		if err := withClientConfig(dir, func(c *clientconfig.Config) error {
			c.RevokeMCP(kbName, approvalEntryName(kind, name))
			return nil
		}); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
		if kind == "mcp" {
			fmt.Printf("revoked approval for MCP %s from KB %s%s\n", name, kbName, syncAdvice("prune generated provider config"))
		} else {
			fmt.Printf("revoked approval for %s %s from KB %s; what is already installed stays installed and registered (and keeps running) but is no longer refreshed: to remove it, delete its files and its registration in the client's settings by hand\n", kind, name, kbName)
		}
		return then(0)
	}
	kbName = withMergedKnown(cfg).RunName(kbName)
	m, err := approveManifest(cfg, kbName)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	var matches []contract.Artifact
	for _, a := range m.Artifacts {
		if a.Kind == kind && a.Name == name && (kbName == "" || a.Source == "kb:"+kbName) {
			matches = append(matches, a)
		}
	}
	if len(matches) == 0 {
		fmt.Fprintf(os.Stderr, "Error: no %s artifact named %q is advertised by the server%s; check the name against cartographer approve --pending\n", kind, name, kbScope(kbName))
		return 2
	}
	if len(matches) != 1 {
		fmt.Fprintf(os.Stderr, "Error: %s artifact name is ambiguous; pass --kb <name>\n", kind)
		return 2
	}
	a := matches[0]
	source := strings.TrimPrefix(a.Source, "kb:")
	// source is what is shown; the approval and its targets are the server's
	// that served the content under review.
	stored := servedSource(m, source)
	if !provisioning.ArtifactRequiresApproval(a, provisioning.ApplyOptions{}) {
		fmt.Fprintf(os.Stderr, "Error: %s %s is installed without approval\n", kind, name)
		return 2
	}
	// Refuse before the preview: nobody can answer it without a terminal.
	if !yes && !approveInteractive() {
		fmt.Fprintln(os.Stderr, "Error: non-interactive approval requires --yes")
		return 2
	}
	// An MCP descriptor that cites secrets is approved with where each
	// reference points now: shown below, recorded with the approval, and
	// checked again at every launch.
	targets, err := approvalSecretTargets(servedArtifact(m, a))
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	placeholders, _ := provisioning.ApprovalBindingEntries(a, approvalResolveOptions(cfg, m))
	if err := printApprovalPreview(os.Stdout, a, previousApproval(cfg, stored, approvalEntryName(kind, name)), targets, placeholders); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if !yes {
		fmt.Print("Approve this exact content? [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		answer := strings.ToLower(strings.TrimSpace(line))
		if answer != "y" && answer != "yes" {
			fmt.Println("not approved")
			return 0
		}
	}
	content := approvalContent(a)
	// Reloaded under the lock: the preview and the prompt above can take as
	// long as the operator does, and a sync may have saved meanwhile (D172).
	if err := withClientConfig(dir, func(c *clientconfig.Config) error {
		entry := approvalEntryName(kind, name)
		if err := c.ApproveBound(stored, entry, a.ContentHash, recordedApprovalHash(a), content, contract.SecretBinding(targets), contract.PlaceholderBinding(placeholders), placeholders, time.Now()); err != nil {
			return err
		}
		c.SetApprovalFiles(stored, entry, approvedFilesOf(a))
		return nil
	}); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	fmt.Printf("approved %s %s from KB %s%s\n", kind, escapeControl(name), escapeControl(source), syncAdvice("materialize it"))
	return then(0)
}

func parseApproveMCPArgs(args []string) (name, kb string, yes, ok bool) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--yes":
			yes = true
		case "--kb":
			if i+1 == len(args) || args[i+1] == "" {
				return "", "", false, false
			}
			i++
			kb = args[i]
		default:
			if strings.HasPrefix(args[i], "--kb=") {
				kb = strings.TrimPrefix(args[i], "--kb=")
				if kb == "" {
					return "", "", false, false
				}
			} else if strings.HasPrefix(args[i], "-") || name != "" {
				return "", "", false, false
			} else {
				name = args[i]
			}
		}
	}
	return name, kb, yes, name != ""
}

func approvalSources(cfg *clientconfig.Config, name string) []string {
	var sources []string
	for source, entries := range cfg.MCPApprovals {
		if _, ok := entries[name]; ok {
			sources = append(sources, source)
		}
	}
	slices.Sort(sources)
	return sources
}

// servedSource is the name the approval of the KB called source in m is stored
// under: <server>/<kb> of the server that served it, whatever the caches say, so
// no other server gets an approval for content it did not serve. source itself
// with one server.
func servedSource(m contract.Manifest, source string) string {
	server := m.Servers[source]
	if server == "" {
		return source
	}
	if _, kb, ok := clientconfig.SplitQualified(source); ok {
		source = kb
	}
	return clientconfig.QualifiedName(server, source)
}

// servedArtifact is a with its KB source named by servedSource, so its secret
// targets are asked to the server that served it.
func servedArtifact(m contract.Manifest, a contract.Artifact) contract.Artifact {
	if kb, ok := approvalSource(a); ok {
		a.Source = "kb:" + servedSource(m, kb)
	}
	return a
}

// approvedForManifest is cfg.ApprovedMCPHashes for a manifest pulled now,
// without the approvals of a bare KB that another server served than the one
// the caches give the name to: they were given for that one.
func approvedForManifest(cfg *clientconfig.Config, m contract.Manifest) map[string]string {
	out := cfg.ApprovedMCPHashes()
	for source, served := range m.Servers {
		if _, _, ok := clientconfig.SplitQualified(source); ok {
			continue
		}
		cached, _, err := launchServer(cfg, source)
		if err != nil || cached == "" || cached == served {
			continue
		}
		maps.DeleteFunc(out, func(key, _ string) bool { return strings.HasPrefix(key, "kb:"+source+"\x00") })
	}
	return out
}

// previousApproval is the stored approval of one source/name, nil when none.
func previousApproval(cfg *clientconfig.Config, source, name string) *clientconfig.MCPApproval {
	if _, p, ok := cfg.ApprovalFor(source, name); ok {
		return &p
	}
	return nil
}

// approvalContent is the text an approval stores for the next diff: the
// descriptor of an MCP artifact, nothing for the kinds whose preview shows files.
func approvalContent(a contract.Artifact) string {
	if a.Kind != "mcp" {
		return ""
	}
	files, err := contract.ReadArtifactFiles(a, nil, nil)
	if err != nil || len(files) != 1 {
		return ""
	}
	return string(files[0].Content)
}

func shortHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

// approvableKind lists the kinds a KB can ship that wait for an approval (D1141).
// A skill or an agent only does when it carries an executable file.
func approvableKind(k string) bool {
	switch k {
	case "mcp", "hook", "skill", "agent":
		return true
	}
	return false
}

// approvalEntryName is the name the approval is stored under in the source KB.
func approvalEntryName(kind, name string) string {
	return provisioning.ApprovalName(contract.Artifact{Kind: kind, Name: name})
}

// printApprovalPreview prints what approving a would let run, the one thing both
// the single and the --pending forms show before they ask (D1141): for an MCP
// descriptor its transport and target, for anything else every file with its
// size and execute bit and the content of the files that decide what runs.
// Everything the server chose (names, source, paths, target) goes through
// escapeControl.
func printApprovalPreview(w io.Writer, a contract.Artifact, prev *clientconfig.MCPApproval, targets, placeholders map[string]string) error {
	source := escapeControl(strings.TrimPrefix(a.Source, "kb:"))
	name := escapeControl(a.Name)
	files, err := contract.ReadArtifactFiles(a, nil, nil)
	if a.Kind == "mcp" {
		if err != nil || len(files) != 1 {
			return fmt.Errorf("invalid MCP descriptor")
		}
		spec, err := contract.ParseMCPServerSpec(a.Name, files[0].Content)
		if err != nil {
			return err
		}
		// The approved identity is transport-specific: the normalized endpoint for
		// http, the local command for stdio (D116).
		target, err := provisioning.MCPDescriptorTarget(spec)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "Approve MCP %s from KB %s\ntransport: %s\ntarget: %s\n", name, source, escapeControl(string(spec.Type)), escapeControl(target))
		// A shell with a command string runs whatever that string says (R133a).
		if interpreter, flag, ok := spec.ShellCommand(); ok {
			fmt.Fprintf(w, "shell: %s %s (a command string is run by a shell)\n", escapeControl(interpreter), escapeControl(flag))
		}
		fmt.Fprintf(w, "hash: %s\n", shortHash(a.ContentHash))
		// What the process starts with beyond the command line: the constants the
		// descriptor sets (NODE_OPTIONS, LD_PRELOAD, PATH can change what runs, so
		// names and values are shown) and the variables it reads from the
		// environment of the client.
		for _, k := range slices.Sorted(maps.Keys(spec.EnvLiteral)) {
			fmt.Fprintf(w, "env_literal: %s=%s\n", escapeControl(k), escapeControl(spec.EnvLiteral[k]))
		}
		if names := spec.EnvRefNames(); len(names) > 0 {
			fmt.Fprintf(w, "reads: %s\n", escapeControl(strings.Join(names, ", ")))
		}
		if spec.NeedsLauncher() {
			fmt.Fprintln(w, "launcher: yes")
		}
		if kr := spec.KeychainRefList(); len(kr) > 0 {
			// The value is read from the keychain of the machine that starts the
			// server; service and account are literal text of the descriptor, so
			// the hash above binds them.
			keys := make([]string, 0, len(kr))
			for _, r := range kr {
				keys = append(keys, r.Key())
			}
			fmt.Fprintf(w, "keychain: %s\n", escapeControl(strings.Join(keys, ", ")))
		}
		if spec.HasSecretRef() {
			// Names only, never a value: the person approves knowing this
			// descriptor is started through the launcher with KB secrets.
			var refs []string
			for _, m := range []map[string]string{spec.Env, spec.Headers} {
				for _, v := range m {
					for _, r := range contract.SecretRefs(v) {
						refs = append(refs, r.Concept+"#"+r.Name)
					}
				}
			}
			slices.Sort(refs)
			fmt.Fprintf(w, "secrets: %s\n", escapeControl(strings.Join(refs, ", ")))
			// Where each name points now: approving binds these targets (never
			// a value), and a launch refuses when one of them differs.
			for _, k := range slices.Sorted(maps.Keys(targets)) {
				fmt.Fprintf(w, "secret_target: %s -> %s\n", escapeControl(k), escapeControl(targets[k]))
			}
		}
		if len(placeholders) > 0 {
			// Approving binds the paths each placeholder resolves to here, and the
			// command line below is what the client will start with them.
			printPlaceholderTargets(w, placeholders)
			resolved, unresolved := contract.ExpandMCPSpec(spec, func(kind, key string) (string, bool) {
				v, ok := placeholders[kind+":"+key]
				return v, ok && v != contract.UnresolvedPlaceholder
			})
			if len(unresolved) == 0 {
				fmt.Fprintf(w, "runs: %s\n", escapeControl(strings.Join(append([]string{resolved.Command}, resolved.Args...), " ")))
			} else {
				fmt.Fprintln(w, "runs: nothing until every placeholder above resolves: the entry is skipped meanwhile")
			}
		}
		stands := prev != nil
		if stands {
			a.Files = files // the approval hash is recomputed from the bytes read here
			stands = provisioning.StoredApprovalStands(a, prev.ContentHash, prev.ApprovalHash)
		}
		printApprovalDiff(w, prev, stands, files[0].Content, targets)
		printPlaceholderDiff(w, prev, placeholders)
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read the artifact files: %w", err)
	}
	fmt.Fprintf(w, "Approve %s %s from KB %s\nhash: %s\n", escapeControl(a.Kind), name, source, shortHash(a.ContentHash))
	// An MCP server a skill or agent declares may start a shell with a command
	// string (R133a): one line per server, as the descriptor's preview has.
	for _, f := range files {
		if (a.Kind == "skill" && provisioning.IsSkillFile(f.Path)) || a.Kind == "agent" {
			for _, h := range contract.FrontmatterMCPShellCommands(f.Content) {
				fmt.Fprintf(w, "shell: %s: %s %s (a command string is run by a shell)\n", escapeControl(h.Server), escapeControl(h.Interpreter), escapeControl(h.Flag))
			}
		}
	}
	printApprovalContent(w, a, files)
	printRunEnvPreview(w, a, targets)
	printApprovalFilesDiff(w, prev, contract.ApprovalItems(a.Kind, files))
	printPlaceholderTargets(w, placeholders)
	printPlaceholderDiff(w, prev, placeholders)
	return nil
}

// approvalResolveOptions is what an approval resolves the placeholders of an
// artifact with: the same inputs sync resolves with, so the paths the preview
// shows are the ones it installs. m carries each KB's declared keys.
func approvalResolveOptions(cfg *clientconfig.Config, m contract.Manifest) provisioning.ApplyOptions {
	return provisioning.ApplyOptions{
		ExpandPlaceholders: true,
		SearchRoots:        cfg.ScanRoots(),
		Paths:              cfg.Paths,
		PathRegistries:     m.PathRegistries,
	}
}

// printPlaceholderTargets shows every placeholder the artifact cites with the
// path it resolves to on this machine: approving binds exactly these (and a
// sync holds the artifact back when one of them later resolves elsewhere).
func printPlaceholderTargets(w io.Writer, entries map[string]string) {
	for _, id := range slices.Sorted(maps.Keys(entries)) {
		v := entries[id]
		if v == contract.UnresolvedPlaceholder {
			fmt.Fprintf(w, "placeholder: {{%s}} -> (unresolved here: left as written)\n", escapeControl(id))
			continue
		}
		fmt.Fprintf(w, "placeholder: {{%s}} -> %s\n", escapeControl(id), escapeControl(v))
	}
}

// escapeControl makes text the server chose safe to print on a terminal: any
// rune that is not printable (a newline that forges a line, an ESC that
// rewrites the screen, a bidi override or zero-width character that makes a
// command read as another) is shown as its escape, tab excepted. Printable
// text, accented letters included, is untouched.
func escapeControl(s string) string { return client.Escape(s) }

// hasControlRune reports whether s holds a control character (C0, DEL, C1): a
// name or label a server sends is refused when it does, and printed escaped
// (escapeControl) wherever it is shown.
func hasControlRune(s string) bool { return client.HasControl(s) }

// maxApprovalLines caps what is printed per file; the rest is counted, never hidden.
const maxApprovalLines = 200

// printApprovalContent shows what the person is about to let run: every file
// with its size and execute bit, then the content of the files that decide what
// runs (hook.json, every executable file, a skill or agent that declares hooks or
// MCP servers, a SKILL.md with commands the client runs, an agent that waits for
// its providers or permissionMode) (D1141).
func printApprovalContent(w io.Writer, a contract.Artifact, files []contract.ArtifactFile) {
	printApprovalFiles(w, a, files, false)
}

// printApprovalFiles is printApprovalContent; all also prints the content of the
// files that do not decide what runs (a skill or agent body), for an update that
// asks consent for a changed text.
func printApprovalFiles(w io.Writer, a contract.Artifact, files []contract.ArtifactFile, all bool) {
	fmt.Fprintln(w, "files:")
	for _, f := range files {
		mark := ""
		if f.Executable {
			mark = " (executable)"
		}
		fmt.Fprintf(w, "  %s  %d bytes%s\n", escapeControl(f.Path), len(f.Content), mark)
	}
	printUnaskedPreview(w, a, files)
	for _, f := range files {
		if !(all || f.Executable || (a.Kind == "hook" && f.Path == "hook.json") || (isAgentFile(a, f.Path) && provisioning.AgentFrontmatterGated(f.Content)) || provisioning.FrontmatterDeclaresCommands(f.Content) || ((a.Kind == "skill" || a.Kind == "plugin") && provisioning.IsSkillFile(f.Path) && contract.HasDynamicCommand(f.Content))) {
			continue
		}
		lines := strings.Split(strings.TrimRight(string(f.Content), "\n"), "\n")
		fmt.Fprintf(w, "--- %s ---\n", escapeControl(f.Path))
		for _, g := range uncoveredMarkdownNamedIn(a, f, files) {
			fmt.Fprintf(w, "note: this file refers to %s, which is not covered by the approval\n", escapeControl(g))
		}
		for i, l := range lines {
			if i == maxApprovalLines {
				fmt.Fprintf(w, "... %d more line(s) not shown; read the whole file before approving\n", len(lines)-i)
				break
			}
			fmt.Fprintln(w, escapeControl(l))
		}
	}
}

// isAgentFile reports whether p, a file of a, is an agent definition: any file
// of an agent, or a Markdown file under agents/ of a whole plugin tree.
func isAgentFile(a contract.Artifact, p string) bool {
	return a.Kind == "agent" || (a.Kind == "plugin" && strings.HasPrefix(p, "agents/") && isMarkdownFile(p))
}

// printUnaskedPreview shows what an approval lets the client do without asking:
// the commands of a skill, whole even past the per-file cap of the content, and
// the tools and permission mode its frontmatter lists.
func printUnaskedPreview(w io.Writer, a contract.Artifact, files []contract.ArtifactFile) {
	var commands, values []string
	for _, f := range files {
		where := "" // a plugin tree holds several files that list values
		if a.Kind == "plugin" {
			where = escapeControl(f.Path) + ": "
		}
		switch {
		case isAgentFile(a, f.Path):
			for _, key := range []string{"permissionMode", "tools"} {
				for _, v := range provisioning.FrontmatterValues(f.Content, key) {
					values = append(values, where+key+": "+escapeControl(v))
				}
			}
		case (a.Kind == "skill" || a.Kind == "plugin") && provisioning.IsSkillFile(f.Path):
			for _, l := range contract.DynamicCommandLines(f.Content) {
				commands = append(commands, fmt.Sprintf("  %s:%d: %s", escapeControl(f.Path), l.Number, escapeControl(l.Text)))
			}
			for _, v := range provisioning.FrontmatterValues(f.Content, "allowed-tools") {
				values = append(values, where+"allowed-tools: "+escapeControl(v)+" (used without asking while the skill is active)")
			}
		}
	}
	if len(commands) > 0 {
		fmt.Fprintln(w, "commands the client runs when it loads the skill:")
		for i, l := range commands {
			if i == maxApprovalLines {
				fmt.Fprintf(w, "... %d more line(s) not shown\n", len(commands)-i)
				break
			}
			fmt.Fprintln(w, l)
		}
	}
	for _, v := range values {
		fmt.Fprintln(w, v)
	}
}

// isMarkdownFile is the approval hash's own test for a Markdown name, which
// leaves out .md and .markdown alike (contract isMarkdownName).
func isMarkdownFile(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown":
		return true
	}
	return false
}

// uncoveredMarkdownNamedIn lists the Markdown files of the artifact, other than
// f, whose name f's content mentions and that the approval hash leaves out
// whole: a script that reads one is not re-asked when it changes.
func uncoveredMarkdownNamedIn(a contract.Artifact, f contract.ArtifactFile, files []contract.ArtifactFile) []string {
	items := contract.ApprovalItems(a.Kind, files)
	if len(items) == 0 {
		return nil // a kind with no approval hash (a plugin) names nothing as uncovered
	}
	covered := map[string]bool{}
	for _, it := range items {
		if it.Part == contract.ApprovalPartFile {
			covered[it.Path] = true
		}
	}
	var out []string
	for _, g := range files {
		if g.Path == f.Path || covered[g.Path] || !isMarkdownFile(g.Path) {
			continue
		}
		if bytes.Contains(f.Content, []byte(path.Base(g.Path))) {
			out = append(out, g.Path)
		}
	}
	return out
}

// cmdApprovePending lists every artifact sync would report as needs_approval:
// the hooks, skills and agents are approved together after one confirmation
// (D1166), then each MCP descriptor gets its own preview, diff, secret targets and
// [y/N], across every KB. --yes approves the first group only and names each
// descriptor (D906, D2042). It reports whether it wrote an approval: only then
// does --sync run. Each one is shown exactly as the single form shows it
// (printApprovalPreview, D1141).
func cmdApprovePending(args []string) (code int, approved bool) {
	var kbName string
	yes := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--yes":
			yes = true
		case args[i] == "--kb" && i+1 < len(args) && args[i+1] != "":
			i++
			kbName = args[i]
		case strings.HasPrefix(args[i], "--kb=") && len(args[i]) > len("--kb="):
			kbName = strings.TrimPrefix(args[i], "--kb=")
		default:
			fmt.Fprintln(os.Stderr, approveUsage)
			return 2, false
		}
	}
	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2, false
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", describeClientConfigError(dir, err))
		return 2, false
	}
	kbName = withMergedKnown(cfg).RunName(kbName)
	m, err := approveManifest(cfg, kbName)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2, false
	}
	opts := approvalResolveOptions(cfg, m)
	opts.ApprovedMCP = approvedForManifest(cfg, m)
	opts = provisioning.WithApprovalBindings(m, opts)
	var pending, mcps []contract.Artifact
	for _, a := range m.Artifacts {
		if kbName != "" && a.Source != "kb:"+kbName {
			continue
		}
		if !provisioning.PendingApproval(a, opts) {
			continue
		}
		if perItemApproval(a) {
			mcps = append(mcps, a)
		} else {
			pending = append(pending, a)
		}
	}
	if len(pending) == 0 && len(mcps) == 0 {
		fmt.Println("nothing is waiting for approval")
		return 0, false
	}
	// Refuse before any preview: a person who cannot answer gains nothing from
	// a page of content followed by an error.
	if !yes && !approveInteractive() {
		fmt.Fprintln(os.Stderr, "Error: non-interactive approval requires --yes")
		return 2, false
	}
	ropts := approvalResolveOptions(cfg, m)
	placeholders := make([]map[string]string, len(pending))
	if len(pending) > 0 {
		fmt.Printf("%d artifact(s) waiting for approval:\n\n", len(pending))
	}
	for i, a := range pending {
		placeholders[i], _ = provisioning.ApprovalBindingEntries(a, ropts)
		if err := printApprovalPreview(os.Stdout, a, previousApproval(cfg, servedSource(m, strings.TrimPrefix(a.Source, "kb:")), provisioning.ApprovalName(a)), nil, placeholders[i]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %s %s: %v\n", escapeControl(a.Kind), escapeControl(a.Name), err)
			return 2, false
		}
		fmt.Println()
	}
	// One reader for the whole run: a reader per prompt would swallow piped
	// bytes, and type-ahead would answer a later descriptor unseen.
	in := bufio.NewReader(os.Stdin)
	ask := func(prompt string) (yesAnswer, eof bool) {
		fmt.Print(prompt)
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			fmt.Println()
			return false, true
		}
		answer := strings.ToLower(strings.TrimSpace(line))
		return answer == "y" || answer == "yes", false
	}
	batch := len(pending) > 0
	stopped := false
	declined := 0
	if batch && !yes {
		var ok bool
		ok, stopped = ask("Approve all of them, exactly as shown above? [y/N] ")
		if !ok {
			fmt.Println("not approved")
			if !stopped {
				declined += len(pending)
			}
		}
		batch = ok
	}
	// --yes never approves an MCP descriptor (D906, D2042), nor a skill whose
	// run_env cites a secret or keychain reference: each is named with its single-item
	// command and left for a reviewed approval.
	type mcpAnswer struct {
		a            contract.Artifact
		targets      map[string]string
		placeholders map[string]string
	}
	var approvedMCPs []mcpAnswer
	unreached, failed := 0, 0
	if yes {
		for _, a := range mcps {
			fmt.Println(pendingItemLine(a))
		}
	} else if stopped {
		if len(mcps) > 0 {
			fmt.Printf("input ended: %d %s left unreviewed; run `cartographer approve --pending` to resume\n", len(mcps), perItemNoun(mcps))
		}
	} else {
		for i, a := range mcps {
			targets, terr := approvalSecretTargets(servedArtifact(m, a))
			if terr != nil {
				fmt.Fprintf(os.Stderr, "Error: %v: not approved\n", terr)
				failed++
				continue
			}
			ph, _ := provisioning.ApprovalBindingEntries(a, ropts)
			source, _ := approvalSource(a)
			if err := printApprovalPreview(os.Stdout, a, previousApproval(cfg, servedSource(m, source), provisioning.ApprovalName(a)), targets, ph); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %s %s: %v\n", escapeControl(a.Kind), escapeControl(a.Name), err)
				failed++
				continue
			}
			ok, eof := ask(fmt.Sprintf("Approve %s %s from KB %s? [y/N] ", perItemLabel(a), escapeControl(a.Name), escapeControl(source)))
			if eof {
				unreached += len(mcps) - i
				break
			}
			if !ok {
				declined++
				continue
			}
			approvedMCPs = append(approvedMCPs, mcpAnswer{a, targets, ph})
		}
	}
	written := 0
	if batch || len(approvedMCPs) > 0 {
		now := time.Now()
		if err := withClientConfig(dir, func(c *clientconfig.Config) error {
			if batch {
				for i, a := range pending {
					source, name := servedSource(m, strings.TrimPrefix(a.Source, "kb:")), provisioning.ApprovalName(a)
					if err := c.ApproveBound(source, name, a.ContentHash, recordedApprovalHash(a), "", "", contract.PlaceholderBinding(placeholders[i]), placeholders[i], now); err != nil {
						return err
					}
					c.SetApprovalFiles(source, name, approvedFilesOf(a))
				}
			}
			for _, r := range approvedMCPs {
				source, _ := approvalSource(r.a)
				source = servedSource(m, source)
				if err := c.ApproveBound(source, provisioning.ApprovalName(r.a), r.a.ContentHash, recordedApprovalHash(r.a), approvalContent(r.a), contract.SecretBinding(r.targets), contract.PlaceholderBinding(r.placeholders), r.placeholders, now); err != nil {
					return err
				}
				if r.a.Kind != "mcp" {
					c.SetApprovalFiles(source, provisioning.ApprovalName(r.a), approvedFilesOf(r.a))
				}
			}
			return nil
		}); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2, false
		}
		if batch {
			written += len(pending)
		}
		written += len(approvedMCPs)
	}
	// The counts are disjoint: approved, declined, could not be reviewed (an
	// error), not reached (input ended).
	counts := func() string {
		out := ""
		if declined > 0 {
			out += fmt.Sprintf(", declined %d", declined)
		}
		if failed > 0 {
			out += fmt.Sprintf(", %d %s could not be reviewed (see the errors above)", failed, perItemNoun(mcps))
		}
		if unreached > 0 {
			out += fmt.Sprintf(", %d %s not reached (input ended)", unreached, perItemNoun(mcps))
		}
		return out
	}
	if written == 0 {
		if yes && len(mcps) > 0 {
			fmt.Printf("%d %s left for a per-item approval: --yes does not approve them\n", len(mcps), perItemNoun(mcps))
		}
		if c := counts(); c != "" {
			fmt.Println("approved 0" + c)
		}
		if failed > 0 {
			return 1, false
		}
		return 0, false
	}
	fmt.Printf("approved %d artifact(s)%s", written, counts())
	if yes && len(mcps) > 0 {
		fmt.Printf(", left %d %s to a per-item approval", len(mcps), perItemNoun(mcps))
	}
	fmt.Println(syncAdvice("materialize them"))
	return 0, true
}

// kbScope is " in KB <kb>" for a refusal that was narrowed with --kb.
func kbScope(kb string) string {
	if kb == "" {
		return ""
	}
	return " in KB " + escapeControl(kb)
}

// approveManifestAll is approveManifest without a KB: every projection judged.
func approveManifestAll(cfg *clientconfig.Config) (contract.Manifest, error) {
	return approveManifest(cfg, "")
}

// approvalSecretTargets asks the server where the secret references of an MCP
// descriptor point, with no value. nil for any other artifact and for a
// descriptor that cites none. An approval that cannot show them is refused:
// what is approved must be what is bound.
var approvalSecretTargets = func(a contract.Artifact) (map[string]string, error) {
	if a.Kind == "skill" {
		return skillSecretTargets(a)
	}
	if a.Kind != "mcp" {
		return nil, nil
	}
	files, err := contract.ReadArtifactFiles(a, nil, nil)
	if err != nil || len(files) != 1 {
		return nil, nil // printApprovalPreview reports the invalid descriptor
	}
	spec, err := contract.ParseMCPServerSpec(a.Name, files[0].Content)
	if err != nil || !spec.HasSecretRef() {
		return nil, nil
	}
	deps, err := productionMCPExecDeps()
	if err != nil {
		return nil, fmt.Errorf("cannot bind the secret references of mcp %s: %w", escapeControl(a.Name), err)
	}
	t, err := mcpexec.Targets(context.Background(), deps, strings.TrimPrefix(a.Source, "kb:"), spec.SecretRefList())
	if err != nil {
		return nil, fmt.Errorf("cannot bind the secret references of mcp %s: %w", escapeControl(a.Name), err)
	}
	return t, nil
}

// pendingMCPLine tells that --pending leaves the MCP descriptor a to a per-item
// approval, with the command only when its name and KB are plain words.
func pendingMCPLine(a contract.Artifact) string {
	if cmd := approveHint("mcp", a.Name, strings.TrimPrefix(a.Source, "kb:")); cmd != "" {
		return fmt.Sprintf("MCP %s [%s] is not approved by --pending: run `%s` to review and approve it", escapeControl(a.Name), escapeControl(a.Source), cmd)
	}
	return fmt.Sprintf("MCP %s [%s] is not approved by --pending: review and approve it per item (%s)", escapeControl(a.Name), escapeControl(a.Source), noApproveCommand)
}

// skillRunEnv reads the run_env entries of a skill artifact: nil for any other
// kind and for a skill without the key. ok is false when the files or the key
// cannot be read or are invalid: the caller fails closed (printRunEnvPreview
// says so; run refuses it).
func skillRunEnv(a contract.Artifact) (entries []contract.RunEnvEntry, ok bool) {
	if a.Kind != "skill" {
		return nil, true
	}
	files, err := contract.ReadArtifactFiles(a, nil, nil)
	if err != nil {
		return nil, false
	}
	entries, err = contract.RunEnvOfFiles(files)
	if err != nil {
		return nil, false
	}
	return entries, true
}

// perItemApproval reports whether --pending leaves a to a reviewed, single-item
// approval: an MCP descriptor (D906, D2042), or a skill whose run_env cites a
// secret or keychain reference, which a script will receive as a value (R151).
func perItemApproval(a contract.Artifact) bool {
	if a.Kind == "mcp" {
		return true
	}
	entries, ok := skillRunEnv(a)
	if !ok {
		return true // fail closed: never bulk-approved
	}
	return len(contract.RunEnvSecretRefs(entries)) > 0 || len(contract.RunEnvKeychainRefs(entries)) > 0
}

// perItemLabel is how a per-item prompt names the artifact kind.
func perItemLabel(a contract.Artifact) string {
	if a.Kind == "mcp" {
		return "MCP"
	}
	return escapeControl(a.Kind)
}

// perItemNoun counts-words the per-item group: only descriptors keep the
// historical wording.
func perItemNoun(items []contract.Artifact) string {
	for _, a := range items {
		if a.Kind != "mcp" {
			return "MCP descriptor(s) or run_env skill(s)"
		}
	}
	return "MCP descriptor(s)"
}

// pendingItemLine tells that --pending leaves a to a per-item approval.
func pendingItemLine(a contract.Artifact) string {
	if a.Kind == "mcp" {
		return pendingMCPLine(a)
	}
	if cmd := approveHint(a.Kind, a.Name, strings.TrimPrefix(a.Source, "kb:")); cmd != "" {
		return fmt.Sprintf("%s %s [%s] has a run_env that needs a per-item review (secret or keychain references, or a list that cannot be read) and is not approved by --pending: run `%s` to review and approve it", escapeControl(a.Kind), escapeControl(a.Name), escapeControl(a.Source), cmd)
	}
	return fmt.Sprintf("%s %s [%s] has a run_env that needs a per-item review (secret or keychain references, or a list that cannot be read) and is not approved by --pending: review and approve it per item (%s)", escapeControl(a.Kind), escapeControl(a.Name), escapeControl(a.Source), noApproveCommand)
}

// skillSecretTargets asks the server where the run_env secret references of a
// skill point, with no value (the binding of D2491, extended to a skill). nil
// for a skill that cites none.
func skillSecretTargets(a contract.Artifact) (map[string]string, error) {
	entries, _ := skillRunEnv(a)
	refs := contract.RunEnvSecretRefs(entries)
	if len(refs) == 0 {
		return nil, nil
	}
	deps, err := productionMCPExecDeps()
	if err != nil {
		return nil, fmt.Errorf("cannot bind the secret references of skill %s: %w", escapeControl(a.Name), err)
	}
	t, err := mcpexec.Targets(context.Background(), deps, strings.TrimPrefix(a.Source, "kb:"), refs)
	if err != nil {
		return nil, fmt.Errorf("cannot bind the secret references of skill %s: %w", escapeControl(a.Name), err)
	}
	return t, nil
}

// printRunEnvPreview prints what a skill script will be started with, beyond
// its files: names, where each value comes from and the targets of its secret
// references, never a value. A literal is shown (it is a constant the scanner
// passed), as env_literal is.
func printRunEnvPreview(w io.Writer, a contract.Artifact, targets map[string]string) {
	files, err := contract.ReadArtifactFiles(a, nil, nil)
	if err != nil {
		fmt.Fprintf(w, "run_env: cannot be read, a run refuses it: %s\n", escapeControl(err.Error()))
		return
	}
	entries, err := contract.RunEnvOfFiles(files)
	if err != nil {
		fmt.Fprintf(w, "run_env: invalid, a run refuses it: %s\n", escapeControl(err.Error()))
		return
	}
	if len(entries) == 0 {
		return
	}
	for _, e := range entries {
		// The whole value as written, then what it cites: a reference is a name,
		// never a value, and a literal secret is refused at write.
		var from []string
		for _, r := range contract.SecretRefs(e.Value) {
			from = append(from, "secret "+r.Key())
		}
		for _, r := range contract.KeychainRefs(e.Value) {
			from = append(from, "keychain "+r.Key())
		}
		from = append(from, envRefsOf(e.Value)...)
		line := "run_env: " + escapeControl(e.Name) + " = " + escapeControl(e.Value)
		if len(from) > 0 {
			line += " <- " + escapeControl(strings.Join(from, ", "))
		}
		if contract.RunEnvLoadsCode(e.Name) {
			line += " (changes how the script's tools load code)"
		}
		fmt.Fprintln(w, line)
	}
	for _, k := range slices.Sorted(maps.Keys(targets)) {
		fmt.Fprintf(w, "secret_target: %s -> %s\n", escapeControl(k), escapeControl(targets[k]))
	}
	fmt.Fprintln(w, "args and stdin: the caller's, not part of this approval")
}

// envRefsOf lists the "${VAR}" references of a run_env template value.
func envRefsOf(value string) []string {
	var out []string
	for {
		i := strings.Index(value, "${")
		if i < 0 {
			return out
		}
		j := strings.Index(value[i:], "}")
		if j < 0 {
			return out
		}
		if ref := value[i : i+j+1]; !strings.HasPrefix(ref, "${secret:") && !strings.HasPrefix(ref, "${keychain:") {
			out = append(out, ref)
		}
		value = value[i+j+1:]
	}
}
