package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// cmdDisconnect removes the requested agent provider(s) — default "all" = every
// provider currently connected in .cartographer.yaml — from this machine: the
// MCP server entry in the provider's config file, the skill files the lockfile
// recorded as managed for it, and the provider's own entries in the lockfile and
// .cartographer.yaml. Idempotent — disconnecting an already-disconnected
// provider succeeds with exit 0. A provider whose config or managed files sit
// behind a symlink is kept connected (D148) and the exit status is 1, the
// others being disconnected as usual.
func cmdDisconnect(args []string) int {
	var target string

	fs := flag.NewFlagSet("disconnect", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "Print what would be removed without removing")
	agentsCSV := fs.String("agents", "", "Comma-separated agent subset: claude,codex")
	server := fs.String("server", "", "Disconnect only this server of the client file (with a provider: only its entries there)")
	all := fs.Bool("all", false, "Disconnect every provider from every server")
	if code := bindTargetPositional("disconnect", parseFlagsAnywhere(fs, args), &target); code != 0 {
		return code
	}

	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}

	if *all && (*server != "" || *agentsCSV != "" || target != "" && target != "all") {
		fmt.Fprintln(os.Stderr, "Error: --all cannot be used with --server, --agents or a provider")
		return 2
	}
	var connectedAgents, servers []string
	if _, statErr := os.Stat(clientconfig.Path(dir)); statErr == nil {
		cfg, err := loadConfigForWrite(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
		connectedAgents, servers = cfg.Agents, cfg.ServerNames()
	}
	named := target != "" || *agentsCSV != ""
	if *server != "" && !slices.Contains(servers, *server) {
		fmt.Fprintf(os.Stderr, "Error: no server named %q (the servers are %s)\n", *server, escapeControl(strings.Join(servers, ", ")))
		return 2
	}
	if len(servers) > 1 && *server == "" && !*all && !named {
		fmt.Fprintf(os.Stderr, "Error: the client file lists several servers (%s): remove one with --server <name>, or disconnect them all with --all\n", escapeControl(strings.Join(servers, ", ")))
		return 2
	}
	// Removing the only server is the full disconnect.
	if len(servers) > 1 && *server != "" && !named {
		code, err := disconnectServer(dir, *server, *dryRun)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
		}
		return code
	}

	providers, err := resolveDisconnectProviders(target, *agentsCSV, connectedAgents)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if len(providers) == 0 {
		fmt.Println("no connected provider matches; nothing to disconnect")
		return 0
	}

	if len(servers) > 1 && *server != "" {
		if err := disconnectServerEntries(dir, *server, providers, *dryRun); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
		return 0
	}

	res, err := doDisconnect(disconnectOptions{Providers: providers, Dir: dir, DryRun: *dryRun})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}

	printDisconnectSummary(res, *dryRun)
	if len(res.keptConnected()) > 0 {
		fmt.Fprintln(os.Stderr, res.keptConnectedMessage("disconnect", false))
		return 1
	}
	return 0
}

// resolveDisconnectProviders resolves the disconnect positional target argument:
//   - "" or "all" → every provider listed in connectedAgents (.cartographer.yaml)
//   - an explicit provider name → that provider, whether or not it is currently
//     connected (idempotent: disconnecting an unconnected provider is a no-op,
//     not an error — same spirit as resolveTargetProviders for connect/sync)
func resolveDisconnectProviders(target, csv string, connectedAgents []string) ([]string, error) {
	if csv != "" {
		if target != "" {
			return nil, fmt.Errorf("--agents cannot be used with positional provider %q", target)
		}
		return resolveProviderCSV(csv)
	}
	if target == "" || target == "all" {
		return append([]string(nil), connectedAgents...), nil
	}
	return resolveProvider(target)
}

// disconnectOptions bundles the parameters of a disconnect operation, shared by
// the CLI `disconnect` subcommand.
type disconnectOptions struct {
	// FileWarned is connectOptions.FileWarned.
	FileWarned *bool
	Providers  []string
	Dir        string
	DryRun     bool
	// KeepToken leaves the private token file in place when the last provider
	// goes (reconnect, D699).
	KeepToken bool
	// KeepTray leaves the status icon in place when the last provider goes
	// (reconnect): it must not flap between the two halves of the cycle.
	KeepTray bool
	// KeepBindings leaves the workspace bindings and projection scopes of the
	// disconnected providers in the config (reconnect): the rebuild gives them
	// back and a crash between the halves loses nothing.
	KeepBindings bool
	// KeepBackups leaves the copies of hand-edited artifacts in place
	// (reconnect). Not implied by KeepToken: a provider a plugin retires loses
	// its copies (D100040).
	KeepBackups bool
}

// disconnectProviderResult is the per-provider outcome of a disconnect pass.
type disconnectProviderResult struct {
	Provider      string
	ConfigRemoved bool
	// UnusableConfig is the config file whose refusal kept the provider connected
	// when it is not valid JSON or TOML (no link is involved).
	UnusableConfig string
	Pruned         []provisioning.ManagedFile
	// RemovedRoots are the provisioning roots the prune removed (a dry run: would
	// remove) because Cartographer created them and left them empty.
	RemovedRoots []string
	// UnknownRoots (dry run): recorded roots the prediction could not read.
	UnknownRoots []string
	// Workspaces is what the provider's workspace projections wrote, per
	// repository, pruned the way `workspace unbind` + `sync` would (#1324).
	Workspaces []workspacePruned
	// Refused holds why the provider's MCP config entry was left in place: its
	// config file, or a directory above it, is a symlink (D148). The provider
	// then stays connected, with its managed files and its lockfile section, so
	// the next disconnect retries and reports again. The MCP entry may already
	// have been removed (ConfigRemoved) when it is the managed files that were
	// refused.
	Refused []string
}

// workspacePruned is one repository a disconnect cleaned: Path is its root,
// Pruned the managed files removed under it.
type workspacePruned struct {
	Path         string
	Pruned       []provisioning.ManagedFile
	RemovedRoots []string
	UnknownRoots []string
	// Kept names what was left in the repository and why: a file changed since
	// the sync, or a lockfile path that does not lie inside the repository.
	Kept []string
}

// disconnectResult is the outcome of doDisconnect.
type disconnectResult struct {
	Providers []disconnectProviderResult
	// TimerUninstalled is set when the sync timer was removed because no
	// remaining client needs it (D325). It is not an operator opt-out.
	TimerUninstalled bool
	// TrayUninstalled is set when the status icon was removed because no agent
	// is connected and no local service is installed. Not an operator opt-out.
	TrayUninstalled bool
}

// keptConnectedMessage is the closing line for the providers a refusal left
// connected, "" when none: a config file that is not valid JSON or TOML is
// told apart from a symlink (the fix is not the same). tail is what follows the
// symlink advice ("then run disconnect again"), notRebuilt adds ", not rebuilt".
func (r disconnectResult) keptConnectedMessage(tail string, notRebuilt bool) string {
	var links, files, changed []string
	for _, pr := range r.Providers {
		switch {
		case refChanged(pr.UnusableConfig):
			changed = append(changed, pr.Provider+" ("+refPath(pr.UnusableConfig)+")")
		case pr.UnusableConfig != "":
			files = append(files, pr.Provider+" ("+pr.UnusableConfig+")")
		case len(pr.Refused) > 0:
			links = append(links, pr.Provider)
		}
	}
	var lines []string
	nr := ""
	if notRebuilt {
		nr = ", not rebuilt"
	}
	if len(links) > 0 {
		lines = append(lines, fmt.Sprintf("Error: kept connected because a destination is a symlink%s: %s (replace the link with a regular file or directory, or list it under providers.<provider>.allow_symlinks with cartographer client symlinks <provider> --add <link>, then run %s again)", nr, strings.Join(links, ", "), tail))
	}
	if len(files) > 0 {
		lines = append(lines, fmt.Sprintf("Error: kept connected because a config file is not valid JSON or TOML%s: %s (fix it, or move it aside; it is never deleted for you; then run %s again)", nr, strings.Join(files, ", "), tail))
	}
	if len(changed) > 0 {
		lines = append(lines, fmt.Sprintf("Error: kept connected because a config file was changed by another process while it was being updated%s: %s (run %s again)", nr, strings.Join(changed, ", "), tail))
	}
	return strings.Join(lines, "\n")
}

// keptConnected lists the providers a refusal (D148) left connected.
func (r disconnectResult) keptConnected() []string {
	var kept []string
	for _, pr := range r.Providers {
		if len(pr.Refused) > 0 {
			kept = append(kept, pr.Provider)
		}
	}
	return kept
}

// doDisconnect is the single source of truth for "disconnect" business logic,
// run by cmdDisconnect. For each provider in
// opts.Providers it:
//  1. removes the MCP server entry from the provider's config file
//     (configurator.Remove);
//  2. prunes every skill file the lockfile has recorded as managed for that
//     provider (provisioning.PruneManaged) — the full managed set, not a diff
//     against a freshly fetched manifest, since disconnect must not require the
//     server to be reachable;
//  3. drops the provider from the lockfile and from .cartographer.yaml.
//
// If the lockfile ends up with no providers, the lockfile is removed.
// .cartographer.yaml is never removed (D64): with no agents left it is saved
// with an empty agents list, preserving server.url/server.name/server.auth/server.token/
// kbs as the defaults for the next connect. DryRun computes everything
// without writing.
func doDisconnect(opts disconnectOptions) (disconnectResult, error) {
	if len(opts.Providers) == 0 {
		return disconnectResult{}, nil
	}
	// Same client-state lock every other mutating path takes (D172): a
	// disconnect racing a sync would otherwise resurrect the provider entry
	// it just dropped, or lose the one the sync recorded.
	if !opts.DryRun {
		release, err := lockClient(opts.Dir)
		if err != nil {
			return disconnectResult{}, err
		}
		defer release()
	}
	return doDisconnectLocked(opts)
}

// doDisconnectLocked is doDisconnect for a caller that already holds the
// client lock (reconnect).
func doDisconnectLocked(opts disconnectOptions) (disconnectResult, error) {
	var res disconnectResult
	if len(opts.Providers) == 0 {
		return res, nil
	}
	if opts.FileWarned == nil {
		opts.FileWarned = new(bool)
	}

	cfg, err := loadConfigForWrite(opts.Dir)
	if err != nil {
		return disconnectResult{}, err
	}
	if _, statErr := os.Stat(clientconfig.Path(opts.Dir)); statErr == nil {
		// Before the lockfile is read: a removed client's section would
		// otherwise keep len(lockFile.Providers) above zero, and the lockfile
		// and token file of a fully disconnected client would stay (D898).
		handleUnsupportedProviders(os.Stderr, opts.Dir, cfg, !opts.DryRun, opts.FileWarned)
	}
	lockPath := lockFilePath(opts.Dir)
	lockFile, err := provisioning.ReadLockFile(lockPath)
	if err != nil {
		return disconnectResult{}, fmt.Errorf("read lockfile: %w", err)
	}

	claudeDirs, _ := claudeConfigDirs(opts.Dir, cfg)
	// Read before any projection is pruned: its record is evidence (#2938).
	hookRecords := provisioning.HookRecords(lockFile, opts.Dir)
	var disconnected []string // the providers whose entry was not refused
	predictors := map[string]*provisioning.RootPredictor{}
	// What a server that already left the list still has goes too. What to
	// unbind of it is a later sync's to decide, so it is still remembered.
	for i := range cfg.Departed {
		cfg.Departed[i].Pending = true
	}
	if err := removeDepartedEntries(os.Stdout, cfg, opts.Providers, opts.Dir, claudeDirs, opts.DryRun); err != nil {
		return disconnectResult{}, err
	}
	for _, p := range opts.Providers {
		pr := disconnectProviderResult{Provider: p}

		removed, err := removeEveryServerEntries(cfg, p, opts.Dir, claudeDirs, opts.DryRun)
		if provisioning.IsRefusal(err) {
			// One provider's symlinked config does not stop the others.
			pr.Refused = refusalWarnings(err)
			if path := configurator.UnusableConfigPath(err); path != "" && !errors.Is(err, provisioning.ErrSymlinkDestination) {
				pr.UnusableConfig = configRef(err, path)
			}
			res.Providers = append(res.Providers, pr)
			continue
		}
		if err != nil {
			return disconnectResult{}, fmt.Errorf("remove config for %s: %w", p, err)
		}
		pr.ConfigRemoved = removed[p]
		if !opts.DryRun {
			// The configurator removes the config file but never a root; one the file
			// left empty goes here, announced (a dry run predicts it with the prune).
			// Whether the directory is ours is the created-files ledger's call, not
			// the file's: a root it lists goes even when this run deleted no file (an
			// untrusted Codex workspace has no config.toml, #2809), and the user's own
			// empty directory, which the ledger does not list, stays.
			pr.RemovedRoots = append(pr.RemovedRoots, provisioning.PruneConfigFileParents(opts.Dir, configurator.Provider(p))...)
		}

		lock := lockFile.ForProvider(p)
		// The managed paths are relative to the base dir the provider actually
		// materialized under, which the Lock records when it is not opts.Dir
		// (D141) — pruning against the wrong one silently no-ops.
		// A dry run predicts the roots by name (RootPredictor). One predictor per base
		// dir serves every provider of the pass, in the order the real run goes, so a
		// root two providers share is predicted where the real run removes it; the
		// real run deleted the provider's MCP config files above, so the prediction
		// counts them too.
		base := provisioning.LockBaseDir(lock, opts.Dir)
		var predict *provisioning.PredictOptions
		if opts.DryRun {
			if predictors[base] == nil {
				predictors[base] = provisioning.NewRootPredictor(base)
			}
			predict = &provisioning.PredictOptions{Predictor: predictors[base], Provider: p, Whole: true, ConfigFiles: base == opts.Dir}
		}
		// Entries an earlier version left where the hook is no longer installed
		// go first, while every projection's record is there. One that cannot
		// be removed keeps nothing connected: its script is gone already.
		sweepLeftHooks(syncStreams{}, hookRecords, lockFile, opts.Dir, p, opts.DryRun)
		rep, err := provisioning.PruneManagedReportWith(lock.Managed, base, opts.DryRun, predict)
		pr.UnknownRoots = rep.UnknownRoots
		pruned := rep.Pruned
		pr.RemovedRoots = append(pr.RemovedRoots, rep.RemovedRoots...)
		var pruneRefused *provisioning.PruneRefusedError
		if errors.As(err, &pruneRefused) {
			// Some managed files sit behind a symlink (D148): what could be
			// pruned was, and the provider stays connected with its whole
			// lockfile section so the next disconnect retries the rest.
			pr.Pruned = pruned
			pr.Refused = append(pr.Refused, pruneRefused.Error())
			res.Providers = append(res.Providers, pr)
			continue
		}
		if err != nil {
			return disconnectResult{}, fmt.Errorf("prune skills for %s: %w", p, err)
		}
		pr.Pruned = pruned

		// The provider's workspace projections go with it (#1324): the files the
		// lockfile records for them, exactly as `workspace unbind` + `sync` would.
		// Without this the repositories keep the files while the binding that
		// pointed at them is gone, and nothing would ever look at them again.
		wsRefused, err := pruneProviderWorkspaces(&lockFile, cfg, p, opts.Dir, opts.DryRun, &pr)
		if err != nil {
			return disconnectResult{}, err
		}
		if len(wsRefused) > 0 {
			pr.Refused = append(pr.Refused, wsRefused...)
			res.Providers = append(res.Providers, pr)
			continue
		}

		if !opts.DryRun {
			delete(lockFile.Providers, p)
		}
		disconnected = append(disconnected, p)
		res.Providers = append(res.Providers, pr)
	}

	if opts.DryRun {
		return res, nil
	}

	if len(lockFile.Providers) == 0 && len(disconnected) == len(opts.Providers) {
		// The token file goes with the last provider (D699). reconnect keeps it:
		// it disconnects every provider and connects them again, possibly from
		// a shell without the variable.
		if !opts.KeepToken {
			names := append([]string{""}, cfg.ServerNames()...)
			for _, s := range cfg.ServerNames() {
				if from := cfg.TokenFileFrom(s); from != "" {
					names = append(names, from)
				}
			}
			for _, name := range names {
				if err := clientconfig.RemoveServerToken(opts.Dir, name); err != nil {
					return disconnectResult{}, err
				}
			}
		}
	}
	// The lockfile goes with the last provider too, unless a workspace section
	// of a provider kept connected (a refusal) is still in it.
	if len(lockFile.Providers) == 0 && len(lockFile.Workspaces) == 0 && len(disconnected) == len(opts.Providers) {
		if err := removeLockFile(lockPath, lockFile); err != nil {
			return disconnectResult{}, err
		}
	} else if err := provisioning.WriteLockFile(lockPath, lockFile); err != nil {
		return disconnectResult{}, err
	}

	// The copies of a disconnected provider's edited artifacts go with it, and
	// the folder with the last provider. A failure never stops the disconnect.
	if !opts.KeepBackups {
		root := filepath.Join(opts.Dir, provisioning.BackupDirName)
		var errs []error
		for _, p := range disconnected {
			errs = append(errs, provisioning.RemoveBackups(root, p))
		}
		if len(lockFile.Providers) == 0 && len(lockFile.Workspaces) == 0 && len(disconnected) == len(opts.Providers) {
			errs = append(errs, provisioning.RemoveBackupRoot(root))
		}
		if err := errors.Join(errs...); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: copies of edited files not removed from %s: %s\n", escapeControl(root), escapeControl(err.Error()))
		}
	}

	// cfg (server.url/name/auth/token/kbs) is preserved even
	// when Agents ends up empty (D64): it seeds the next `connect` — server.url
	// in particular, so a disconnect-then-reconnect doesn't fall back to
	// the local default when the user was pointed at a real server. Only
	// the agents list is zeroed; the file itself is never deleted.
	agentsBefore := len(cfg.Agents)
	cfg.Agents = removeStrings(cfg.Agents, disconnected)
	// The bindings of a disconnected provider go too: what they pointed at has
	// just been cleaned, and a binding of a provider that is not connected
	// would deliver nothing.
	for _, p := range disconnected {
		if opts.KeepBindings {
			continue
		}
		delete(cfg.Workspaces, p)
		delete(cfg.Scopes, p)
	}
	if err := saveKeepingForm(os.Stderr, opts.Dir, cfg, opts.FileWarned); err != nil {
		return disconnectResult{}, err
	}

	// D325: the timer exists for clients with no reliable session hook; when
	// none remains it has no purpose. hooklessProviders, not
	// providersNeedingSyncTimer: the latter returns nil while the timer is
	// installed, which would read as "nobody needs it". SyncTimerOptOut is left
	// alone: this removal is not the operator's choice.
	if len(hooklessProviders(cfg.Agents)) == 0 {
		if st, err := syncTimerStatusFn(); err == nil && st.Installed {
			if err := syncTimerUninstallFn(); err == nil {
				res.TimerUninstalled = true
			}
		}
	}

	// The status icon follows the client's server when there is no local
	// service; with no agent left it has nothing to show. Only when this run
	// removed an agent: a no-op disconnect must not remove a hand-installed tray. TrayOptOut is left
	// alone, as for the timer: the next connect installs it again.
	if !opts.KeepTray && len(cfg.Agents) < agentsBefore && len(cfg.Agents) == 0 && !localServiceInstalledFn() && trayInstalledFn() {
		if err := trayUninstallFn(); err != nil {
			fmt.Fprintln(os.Stderr, "Warning: the status icon was not removed:", err)
		} else {
			res.TrayUninstalled = true
		}
	}

	return res, nil
}

// removeEveryServerEntries removes provider's entries of every listed server.
// The refusals come back joined, as from one removeMCPEntries.
func removeEveryServerEntries(cfg *clientconfig.Config, provider, dir string, claudeDirs []string, dryRun bool) (map[string]bool, error) {
	removed := map[string]bool{}
	var refused []error
	// The Codex block is one unit every listed server shares (AC-no-lost-data-4).
	views := make([]*clientconfig.Config, 0, len(cfg.ServerNames()))
	blockNames := []string{}
	for _, name := range cfg.ServerNames() {
		view, err := serverView(cfg, name)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
		blockNames = append(blockNames, managedEntryNames(view.ServerName, view.KnownKBs)...)
	}
	for _, view := range views {
		_, r, err := removeMCPEntries(view.ServerName, view.KnownKBs, []string{provider}, dir, claudeDirs, view.Auth, view.TokenEnv(), dryRun, nil, blockNames...)
		if provisioning.IsRefusal(err) {
			refused = append(refused, err)
		} else if err != nil {
			return nil, err
		}
		removed[provider] = removed[provider] || r[provider]
	}
	if len(refused) == 1 {
		return removed, refused[0]
	}
	return removed, errors.Join(refused...)
}

// printDisconnectSummary prints a one-line-per-outcome summary of a disconnect
// pass (removed/pruned/skipped), mirroring printApplySummary's style.
func printDisconnectSummary(res disconnectResult, dryRun bool) {
	prefix := ""
	if dryRun {
		prefix = "[dry-run] "
	}
	for _, pr := range res.Providers {
		if len(pr.Refused) > 0 {
			if pr.ConfigRemoved {
				fmt.Printf("%s[%s] removed mcp config entry\n", prefix, pr.Provider)
			}
			printPrunedFiles(pr.Provider, pr.Pruned, prefix)
			printDisconnectRoots(pr.Provider, pr.RemovedRoots, pr.UnknownRoots, prefix, dryRun)
			printPrunedWorkspaces(pr, prefix, dryRun)
			for _, w := range pr.Refused {
				fmt.Printf("%s[%s] kept connected: %s\n", prefix, pr.Provider, escapeControl(w))
			}
			continue
		}
		if pr.ConfigRemoved {
			fmt.Printf("%s[%s] removed mcp config entry\n", prefix, pr.Provider)
		} else {
			fmt.Printf("%s[%s] skipped mcp config entry (not found)\n", prefix, pr.Provider)
		}
		printPrunedFiles(pr.Provider, pr.Pruned, prefix)
		printDisconnectRoots(pr.Provider, pr.RemovedRoots, pr.UnknownRoots, prefix, dryRun)
		printPrunedWorkspaces(pr, prefix, dryRun)
		if len(pr.Pruned) == 0 && len(pr.Workspaces) == 0 {
			fmt.Printf("%s[%s] skipped skill prune (nothing managed)\n", prefix, pr.Provider)
		}
	}
	if res.TimerUninstalled {
		fmt.Println("sync timer uninstalled (no remaining client needs it)")
	}
	if res.TrayUninstalled {
		fmt.Println("removed the status icon: no agent is connected")
	}
}

// printDisconnectRoots is printPrunedRoots with the dry-run prefix of this summary.
func printDisconnectRoots(provider string, roots, unknown []string, prefix string, dryRun bool) {
	var b strings.Builder
	printPrunedRoots(&b, provider, roots, dryRun)
	printUnknownRoots(&b, provider, unknown)
	for _, l := range strings.SplitAfter(b.String(), "\n") {
		if l != "" {
			fmt.Print(prefix + l)
		}
	}
}

func printPrunedFiles(provider string, files []provisioning.ManagedFile, prefix string) {
	seen := map[string]bool{}
	for _, mf := range files {
		clean := filepath.ToSlash(mf.Path)
		if mf.Kind == "instructions" && seen[clean] {
			continue
		}
		seen[clean] = true
		fmt.Printf("%s[%s] pruned %s\n", prefix, provider, clean)
	}
}

// removeStrings returns a copy of list with every element present in remove
// filtered out, preserving order.
func removeStrings(list, remove []string) []string {
	removeSet := make(map[string]bool, len(remove))
	for _, r := range remove {
		removeSet[r] = true
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		if !removeSet[v] {
			out = append(out, v)
		}
	}
	return out
}

// pruneProviderWorkspaces removes what provider's workspace projections wrote,
// each under its own repository, leaving what another provider's projection of
// the same repository still records (D364), and drops the projections from
// lockFile (in a dry run too, on the caller's in-memory copy, so a second
// provider disconnected in the same pass sees what the first one left). A file
// that no longer hashes to what the sync wrote is the user's now and stays, and
// so does a lockfile path that is not inside the repository: the repository is
// a working copy, not a directory Cartographer owns. It returns why a
// repository was refused (D148); the provider then stays connected and the next
// disconnect retries.
func pruneProviderWorkspaces(lockFile *provisioning.LockFile, cfg *clientconfig.Config, provider, clientDir string, dryRun bool, pr *disconnectProviderResult) ([]string, error) {
	var refused []string
	for _, key := range lockFile.Projections() {
		if key.Global() || key.Provider != provider {
			continue
		}
		lock := lockFile.ForProjection(key)
		// The workspace key is lockfile data: only one the configuration binds
		// (or a linked worktree of a bound one) is pruned. Another is reported
		// and left as it is; the next sync drops it with its own files.
		if why := untrustedSection(cfg, key, lock, clientDir); why != "" {
			pr.Workspaces = append(pr.Workspaces, workspacePruned{Path: key.Workspace, Kept: []string{"everything: " + why}})
			continue
		}
		// A workspace lock records its repository as base dir (SetProjection);
		// anything else would resolve the paths against another directory.
		if lock.BaseDir != key.Workspace {
			pr.Workspaces = append(pr.Workspaces, workspacePruned{Path: key.Workspace,
				Kept: []string{fmt.Sprintf("everything: the lockfile records base dir %q for this workspace", lock.BaseDir)}})
			// Reported, not retried: nothing in this section can be trusted to be
			// ours, and keeping it would hold the provider connected for good.
			lockFile.RemoveProjection(key)
			continue
		}
		base := provisioning.LockBaseDir(lock, clientDir)
		keep := lockFile.CoOwnedPaths(key)
		managed := provisioning.WithoutCoOwned(lock.Managed, keep)

		toPrune, kept, _ := verifiedPrunable(managed, lock, provider, base)

		rep, err := provisioning.PruneManagedReportWith(toPrune, base, dryRun, &provisioning.PredictOptions{Provider: provider, Whole: true})
		pruned := rep.Pruned
		var pruneRefused *provisioning.PruneRefusedError
		if errors.As(err, &pruneRefused) || provisioning.IsRefusal(err) {
			pr.Workspaces = append(pr.Workspaces, workspacePruned{Path: key.Workspace, Pruned: pruned, RemovedRoots: rep.RemovedRoots, UnknownRoots: rep.UnknownRoots, Kept: kept})
			refused = append(refused, fmt.Sprintf("workspace %s: %v", key.Workspace, err))
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("prune %s: %w", key.String(), err)
		}
		pr.Workspaces = append(pr.Workspaces, workspacePruned{Path: key.Workspace, Pruned: pruned, RemovedRoots: rep.RemovedRoots, UnknownRoots: rep.UnknownRoots, Kept: kept})
		lockFile.RemoveProjection(key)
		if dryRun {
			continue
		}
		// The exclusions go with the files, but only this provider's: another
		// provider still bound to the repository keeps its paths excluded (#656).
		if err := writeWorkspaceExclusions(key.Workspace, workspaceProviders(*lockFile, nil, key.Workspace), workspaceOwnership(lockFile, nil, nil, key.Workspace)); err != nil {
			if !provisioning.ExcludeWarning(err) {
				return nil, fmt.Errorf("prune %s: %w", key.String(), err)
			}
			fmt.Fprintf(os.Stderr, "warning: workspace %s: git exclude left unchanged: %v\n", key.Workspace, err)
		}
	}
	return refused, nil
}

// printPrunedWorkspaces names each repository a disconnect cleaned and the
// files it removed there.
func printPrunedWorkspaces(pr disconnectProviderResult, prefix string, dryRun bool) {
	for _, w := range pr.Workspaces {
		fmt.Printf("%s[%s] cleaned the projection in %s\n", prefix, pr.Provider, w.Path)
		printPrunedFiles(pr.Provider, w.Pruned, prefix)
		printDisconnectRoots(pr.Provider, w.RemovedRoots, w.UnknownRoots, prefix, dryRun)
		for _, k := range w.Kept {
			fmt.Printf("%s[%s] kept %s\n", prefix, pr.Provider, k)
		}
	}
}

// removeLockFile deletes the lockfile once no provider is left. A lockfile that
// is a link the user listed is their wiring: it is emptied through the link, not
// removed. One that is a link nobody listed is unlinked itself (never its
// target), as it always was.
func removeLockFile(lockPath string, empty provisioning.LockFile) error {
	err := safewrite.Remove(filepath.Dir(lockPath), lockPath)
	switch {
	case err == nil || errors.Is(err, os.ErrNotExist):
		return nil
	case errors.Is(err, safewrite.ErrLinkedLeaf):
		return provisioning.WriteLockFile(lockPath, empty)
	case errors.Is(err, safewrite.ErrSymlinkDestination):
		if fi, lerr := os.Lstat(lockPath); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			if rerr := os.Remove(lockPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				return fmt.Errorf("remove lockfile: %w", rerr)
			}
			return nil
		}
	}
	return fmt.Errorf("remove lockfile: %w", err)
}

// untrustedSection says why a lockfile section must not be pruned from, or ""
// when it may: a workspace section only for a workspace the configuration binds
// (or a linked worktree of a bound one), a global one only when it records no
// base dir or the client directory itself. The lockfile is data, not trust.
func untrustedSection(cfg *clientconfig.Config, key provisioning.Projection, lock provisioning.Lock, clientDir string) string {
	if key.Global() {
		if lock.BaseDir == "" {
			return ""
		}
		want, err := filepath.Abs(clientDir)
		if err == nil && filepath.Clean(lock.BaseDir) == filepath.Clean(want) {
			return ""
		}
		return fmt.Sprintf("the lockfile records base dir %q for the global section, not the client directory", lock.BaseDir)
	}
	if cfg != nil {
		for _, w := range cfg.WorkspaceBindings(key.Provider) {
			if w.Path == key.Workspace {
				return ""
			}
			if w.Worktrees && !w.Derived {
				if wts, err := linkedWorktrees(w.Path); err == nil && slices.Contains(wts, key.Workspace) {
					return ""
				}
			}
		}
	}
	return fmt.Sprintf("workspace %s is not bound in the configuration", key.Workspace)
}

// verifiedPrunable splits a workspace section's managed files into the ones a
// prune may remove and the reasons the others stay. Fail closed: a file is
// removed only when it is gone, or still hashes to what the sync wrote; a path
// outside the repository, modified or unverifiable content stays. An artifact
// whose rows name another folder is judged there (provisioning.FolderDrift).
// unverifiable is true when a file could not be read at all (an unreadable
// folder: chmod 000, a TCC denial): a caller that retries later keeps the
// entry instead of dropping it (#2218).
func verifiedPrunable(managed []provisioning.ManagedFile, lock provisioning.Lock, provider, base string) (toPrune []provisioning.ManagedFile, kept []string, unverifiable bool) {
	inside := make([]provisioning.ManagedFile, 0, len(managed))
	for _, mf := range managed {
		if filepath.IsAbs(mf.Path) || !filepath.IsLocal(mf.Path) {
			kept = append(kept, fmt.Sprintf("%s: not a path inside the repository", filepath.ToSlash(mf.Path)))
			continue
		}
		inside = append(inside, mf)
	}
	modified := map[string]string{}
	why := map[string]string{}
	for _, f := range provisioning.VerifyManaged(provisioning.Lock{Managed: inside, ProjectScope: lock.ProjectScope}, configurator.Provider(provider), base) {
		// Fail closed: only a file that is gone, or a registration that
		// is gone, is safe to prune. Modified, unreadable and unknown
		// (no recorded hash, pre-D138) content stays.
		switch f.Reason {
		case provisioning.DriftMissing, provisioning.DriftUnregistered, provisioning.DriftUnrunnable, provisioning.DriftForeign:
		default:
			modified[f.Kind+"\x00"+f.Name] = filepath.ToSlash(f.Path)
			if f.Reason == provisioning.DriftError {
				unverifiable = true
			}
			why[f.Kind+"\x00"+f.Name] = f.Reason
		}
	}
	for _, f := range provisioning.FolderDrift(lock, inside, configurator.Provider(provider), base) {
		key := f.Kind + "\x00" + f.Name
		if _, stays := modified[key]; stays {
			continue // today's folder already says why it stays
		}
		modified[key] = filepath.ToSlash(f.Path)
		why[key] = f.Reason
		if f.Reason == provisioning.DriftError {
			unverifiable = true
		}
	}
	toPrune = make([]provisioning.ManagedFile, 0, len(inside))
	keptArtifacts := map[string]bool{}
	for _, mf := range inside {
		key := mf.Kind + "\x00" + mf.Name
		if path, ok := modified[key]; ok {
			if !keptArtifacts[key] {
				keptArtifacts[key] = true
				if why[key] == provisioning.DriftModified {
					kept = append(kept, path+": changed since sync")
				} else {
					kept = append(kept, path+": could not be verified ("+why[key]+")")
				}
			}
			continue
		}
		toPrune = append(toPrune, mf)
	}
	return toPrune, kept, unverifiable
}
