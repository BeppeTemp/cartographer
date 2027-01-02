package main

// `cartographer reconnect` (D142): rebuild a provider's configuration from
// scratch after a server upgrade. `sync` is incremental by design — pruning is
// managed-only, so files and registrations left behind by an OLDER Cartographer
// version (a differently named generated plugin, a marker spelling that
// changed, a hook registered outside the managed block) are not in the current
// managed set and survive every sync. A full disconnect followed by a full
// connect removes them, because the connect half writes the current shape from
// nothing.
//
// It is deliberately NOT automatic (same reasoning as D121's upgrade-repair:
// automatic repair never invents an approval and never broadens trust), and it
// is a rebuild, not a reset: every setting in .cartographer.yaml — server URL
// and name, auth mode and token env, trust, pinned signing keys, MCP approvals,
// search roots and paths — survives the cycle, because doDisconnect preserves
// the file and doConnect reads it back.

import (
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

func cmdReconnect(args []string) int {
	var target string

	fs := flag.NewFlagSet("reconnect", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "Print what would be rebuilt without writing")
	agentsCSV := fs.String("agents", "", "Comma-separated agent subset: claude,codex")
	server := fs.String("server", "", "Server of the client file to rebuild from (default the first)")
	if code := bindTargetPositional("reconnect", parseFlagsAnywhere(fs, args), &target); code != 0 {
		return code
	}

	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if _, err := clientconfig.Load(dir); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", describeClientConfigError(dir, err))
		return 2
	}

	res, err := doReconnect(reconnectOptions{Target: target, AgentsCSV: *agentsCSV, Dir: dir, DryRun: *dryRun, Server: *server})
	for _, p := range res.Rebuilt {
		fmt.Printf("[%s] was not connected: building its configuration from scratch\n", p)
	}
	for _, c := range res.Copies {
		printEditedCopies(os.Stdout, c.Label, c.Copies, nil, nil)
	}
	if res.Disconnected != nil {
		printDisconnectSummary(*res.Disconnected, *dryRun)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		// The disconnect half may already have run: saying only "error" here
		// would leave an agent without its MCP endpoint and no hint of it.
		if len(res.LeftDisconnected) > 0 {
			fmt.Fprintf(os.Stderr, "these providers are now DISCONNECTED: %s\n", strings.Join(res.LeftDisconnected, ", "))
			if cmd := reconnectRecoveryCommand(res.LeftDisconnected, res.ConnectOptions); cmd != "" {
				if *server != "" {
					cmd += " --server-name " + res.ConnectOptions.Name
				}
				fmt.Fprintf(os.Stderr, "finish the rebuild with: %s\n", cmd)
			} else {
				fmt.Fprintf(os.Stderr, "no command is printed: the stored settings hold a KB name, URL or path that is not safe to paste into a shell. Fix the KB names under clients.<provider>.kbs (and exclude) or the server URL in %s, then run: cartographer connect --agents %s\n",
					clientconfig.Path(dir), strings.Join(res.LeftDisconnected, ","))
			}
		}
		return 2
	}
	if len(res.Providers) == 0 {
		fmt.Println("no connected provider matches; nothing to reconnect (name a provider explicitly to rebuild it anyway)")
		return 0
	}
	code := 0
	if res.Connected != nil {
		code = printConnectResult(dir, res.ConnectOptions.Providers, res.ConnectOptions, *res.Connected)
	}
	if res.Disconnected != nil {
		if len(res.Disconnected.keptConnected()) > 0 {
			fmt.Fprintln(os.Stderr, res.Disconnected.keptConnectedMessage("reconnect", true))
			return 1
		}
	}
	return code
}

// reconnectOptions bundles what a rebuild needs: the same provider selectors
// `connect`/`disconnect` accept (no third spelling), the client target
// directory, and dry-run.
type reconnectOptions struct {
	Target    string
	AgentsCSV string
	Dir       string
	DryRun    bool
	// Server is the server of the list the connect half is run for, "" the first.
	Server string
}

// reconnectResult makes both halves of the cycle visible to the caller, and —
// when the connect half failed — exactly which providers the disconnect half
// left without a configuration.
type reconnectResult struct {
	Providers []string
	// Rebuilt are the selected providers that were not previously connected.
	// They are rebuilt all the same (this is a rebuild, not a repair), but the
	// difference is stated so an unexpected name in the output is explained.
	Rebuilt []string
	// Copies are the copies kept of hand-edited artifacts before the removal.
	Copies           []projectionCopies
	Disconnected     *disconnectResult
	Connected        *connectResult
	ConnectOptions   connectOptions
	LeftDisconnected []string
}

// projectionCopies are the copies kept for one projection.
type projectionCopies struct {
	Label  string
	Copies []provisioning.EditedCopy
}

// keepReconnectCopies copies the hand-edited artifacts the disconnect half is
// about to remove, in every projection of providers
// (D100040). The first failure stops it.
//
// A workspace loses what pruneProviderWorkspaces prunes: it keeps an untrusted
// section whole and an edited artifact, so neither is copied, reported or able
// to stop the rebuild. The exception is a file a projection outside the rebuild
// also records (the shared .agents/skills): no prune touches it and the connect
// half rewrites it, so it is copied.
func keepReconnectCopies(dir string, cfg *clientconfig.Config, providers []string, dryRun bool) ([]projectionCopies, error) {
	lockFile, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		return nil, fmt.Errorf("reconnect stopped: %w; nothing was changed", readLockError(lockFilePath(dir), err))
	}
	root := filepath.Join(dir, provisioning.BackupDirName)
	// What the lockfile still records once the disconnect half is done.
	after, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		return nil, fmt.Errorf("reconnect stopped: %w; nothing was changed", readLockError(lockFilePath(dir), err))
	}
	for _, p := range after.Projections() {
		if !p.Global() && slices.Contains(providers, p.Provider) && untrustedSection(cfg, p, after.ForProjection(p), dir) == "" {
			after.RemoveProjection(p)
		}
	}
	var out []projectionCopies
	// The disconnect half's order: it decides which paths are still co-owned.
	for _, provider := range providers {
		for _, p := range lockFile.Projections() {
			if p.Provider != provider {
				continue
			}
			lock := lockFile.ForProjection(p)
			base := provisioning.LockBaseDir(lock, dir)
			removed := lock.Managed
			if !p.Global() {
				if untrustedSection(cfg, p, lock, dir) != "" || lock.BaseDir != p.Workspace {
					continue
				}
				removed, _, _ = verifiedPrunable(provisioning.WithoutCoOwned(lock.Managed, lockFile.CoOwnedPaths(p)), lock, p.Provider, base)
				shared := after.CoOwnedPaths(p)
				for _, mf := range lock.Managed {
					if shared[filepath.ToSlash(mf.Path)] && filepath.IsLocal(mf.Path) {
						removed = append(removed, mf)
					}
				}
				// In memory only: the next provider no longer shares its paths.
				lockFile.RemoveProjection(p)
			}
			copies, err := provisioning.KeepEditedCopies(lock, removed, configurator.Provider(p.Provider), base, root, p.Workspace, dryRun)
			if len(copies) > 0 {
				label := projectionLabel(projectionKey(syncProjection{Provider: p.Provider, Workspace: p.Workspace}))
				out = append(out, projectionCopies{Label: label, Copies: copies})
			}
			if err != nil {
				return out, fmt.Errorf("reconnect stopped: could not keep a copy of your edits to %s; nothing was changed", escapeControl(err.Error()))
			}
		}
	}
	return out, nil
}

// doReconnect is the business logic behind `reconnect`: a full doDisconnect
// followed by a full doConnect for the selected providers, reusing both rather
// than being a third implementation of either. Every setting is read from
// .cartographer.yaml and re-applied, so the cycle preserves the server URL and
// name, auth mode, token env and trust — and, because doDisconnect never
// deletes the file (D64) and doConnect reads it back, the pinned signing keys,
// MCP approvals, search roots and paths as well.
//
// One client lock (D172) spans both halves, so no sync runs between the
// disconnect and the connect; the halves are the Locked variants.
func doReconnect(opts reconnectOptions) (reconnectResult, error) {
	if !opts.DryRun {
		release, err := lockClient(opts.Dir)
		if err != nil {
			return reconnectResult{}, err
		}
		defer release()
	}
	cfg, err := clientconfig.Load(opts.Dir)
	if err != nil {
		return reconnectResult{}, err
	}
	view, err := serverView(cfg, opts.Server)
	if err != nil {
		return reconnectResult{}, err
	}
	providers, err := resolveDisconnectProviders(opts.Target, opts.AgentsCSV, cfg.Agents)
	if err != nil {
		return reconnectResult{}, err
	}
	if len(providers) == 0 {
		return reconnectResult{}, nil
	}

	// The disconnect half would forget the server while bindings still name its
	// KBs, and the connect half would then refuse: a sync settles them first.
	if gone := boundDeparted(cfg); gone != "" {
		return reconnectResult{}, fmt.Errorf("the rebuild cannot proceed, nothing was disconnected: the server %s is no longer in servers: and a binding still names its KBs: run `cartographer sync` first", escapeControl(gone))
	}

	res := reconnectResult{Providers: providers}
	connected := make(map[string]bool, len(cfg.Agents))
	for _, p := range cfg.Agents {
		connected[p] = true
	}
	for _, p := range providers {
		if !connected[p] {
			res.Rebuilt = append(res.Rebuilt, p)
		}
	}

	// The binding a provider had is what the rebuild must give it back (#2763).
	// A provider with an explicit binding keeps it across the disconnect (the
	// file is preserved); one on the default has no list to keep and receives
	// "every known KB", which a connect refuses to choose when the server
	// mounts several: it gets the all marker (`kbs: all`), which resolves like
	// the default and keeps following the server. The workspace bindings and
	// scopes stay in the file: the disconnect half is told to keep them.
	seed := seedProviders(cfg, providers)
	var dryKBs []string
	if len(seed) > 0 {
		if opts.DryRun {
			dryKBs = []string{kbSelectionAll}
		} else if err := saveSeededBindings(opts.Dir, seed); err != nil {
			return res, err
		}
	}
	fileWarned := new(bool)
	connectOpts := func(rebuild []string, dry bool) connectOptions {
		return connectOptions{
			FileWarned: fileWarned,
			Providers:  rebuild,
			Dir:        opts.Dir,
			ServerURL:  view.ServerURL,
			Name:       view.ServerName,
			Auth:       view.Auth,
			Token:      view.Token,
			DryRun:     dry,
			KBs:        dryKBs,

			AllowInsecureHTTP: view.AllowInsecureHTTP,
			CAFile:            view.CAFilePath,
		}
	}

	// Whether the rebuild can proceed is decided before anything is
	// disconnected: a connect that would stop (a server that mounts several
	// KBs and a binding that does not say which, a server that does not answer
	// to the credential) must leave every provider as it is.
	// The dry run decides it too, so it reports the refusal the real command
	// gives; it saved no seed, so there is nothing to revert.
	{
		revert := func() {
			if !opts.DryRun {
				revertSeededBindings(opts.Dir, seed)
			}
		}
		pre := connectOpts(providers, true)
		pre.Out = io.Discard
		// A connect defers on a server that does not answer (documented, and
		// right for a first connect); a rebuild that deferred would prune the
		// providers and write nothing back, so for reconnect an unreachable
		// server is a rebuild that cannot proceed.
		// Every server: the disconnect half removes what each installed, and the
		// sync that follows can only give back what answers.
		for _, name := range cfg.ServerNames() {
			v, err := serverView(cfg, name)
			if err != nil {
				revert()
				return res, err
			}
			var herr error
			var facts serverFacts
			if v.TokenServer() == "" {
				facts, herr = enumerateKBs(v.ServerURL, v.Auth, v.Token, v.InsecureHTTPAllowed())
			} else {
				facts, herr = factsFrom(serverClient(v))
			}
			// The connect below judges the credential and the KB list of its
			// own server. Any other one must answer as the sync needs it to,
			// or the sync holds it and nothing gives its artifacts back.
			if name != view.ServerName && len(cfg.ServerNames()) > 1 {
				why := herr
				if why == nil && !facts.Listed {
					why = errUnlisted
				}
				if why == nil && facts.health != nil {
					why = usableKBList(facts.health)
				}
				if why != nil {
					revert()
					return res, fmt.Errorf("the rebuild cannot proceed, nothing was disconnected: the server %s at %s cannot be synced (%v); run reconnect again once it can", escapeControl(name), redactURL(v.ServerURL), why)
				}
			}
			if herr != nil && !isRejectedCredential(herr) {
				revert()
				return res, fmt.Errorf("the rebuild cannot proceed, nothing was disconnected: the server at %s is unreachable (%v); run reconnect again once it is up", redactURL(v.ServerURL), herr)
			}
		}
		preRes, err := doConnectLocked(pre)
		if err != nil {
			revert()
			msg := strings.TrimSuffix(err.Error(), "; the server is reachable; nothing was written")
			msg = strings.TrimSuffix(msg, "; nothing was written")
			return res, fmt.Errorf("the rebuild cannot proceed, nothing was disconnected: %s", msg)
		}
		// A configured KB the server no longer advertises comes back as a
		// deferral, not an error: the rebuild would prune and write nothing.
		if preRes.Deferred && preRes.DeferredErr != nil {
			revert()
			return res, fmt.Errorf("the rebuild cannot proceed, nothing was disconnected: %v", preRes.DeferredErr)
		}

		// Nothing is removed before its copy exists.
		res.Copies, err = keepReconnectCopies(opts.Dir, cfg, providers, opts.DryRun)
		if err != nil {
			revert()
			return res, err
		}
	}

	// The disconnect half rewrites the lockfile, so the connect half would have
	// nothing to report. A dry run writes nothing: the connect half reports.
	if !opts.DryRun {
		warnDroppedEntries(os.Stderr, opts.Dir)
	}
	disconnected, err := doDisconnectLocked(disconnectOptions{Providers: providers, Dir: opts.Dir, DryRun: opts.DryRun, KeepToken: true, KeepTray: true, KeepBindings: true, KeepBackups: true, FileWarned: fileWarned})
	if err != nil {
		if !opts.DryRun {
			revertSeededBindings(opts.Dir, seed)
		}
		return res, err
	}
	res.Disconnected = &disconnected

	// A provider the disconnect half kept because its config or managed files
	// sit behind a symlink (D148) is not rebuilt: it is still connected as it
	// was, and the caller exits 1 like `disconnect` does.
	rebuild := providers
	if kept := disconnected.keptConnected(); len(kept) > 0 {
		rebuild = removeStrings(providers, kept)
		if len(rebuild) == 0 {
			return res, nil
		}
	}

	res.ConnectOptions = connectOpts(rebuild, opts.DryRun)
	connectRes, err := doConnectLocked(res.ConnectOptions)
	if err != nil {
		// A dry run wrote nothing, so nothing was left disconnected either.
		if !opts.DryRun {
			res.LeftDisconnected = rebuild
			res.ConnectOptions.KBs, res.ConnectOptions.NoLineage, res.ConnectOptions.Exclude = recoveryBinding(opts.Dir, rebuild)
		}
		return res, err
	}
	res.Connected = &connectRes
	return res, nil
}

// recoveryWord is the charset of a KB name a printed command carries.
var recoveryWord = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// reconnectRecoveryCommand renders the exact `cartographer connect` invocation
// that finishes a rebuild whose connect half failed — with the same settings
// reconnect was using, so recovering never means reconstructing them by hand.
// Every value is quoted for the shell of the OS, and a KB name outside
// [A-Za-z0-9._-] (it comes from the server) is never printed: the answer is
// then "" and the caller says which setting to fix.
func reconnectRecoveryCommand(providers []string, opts connectOptions) string {
	return recoveryCommandFor(runtime.GOOS, providers, opts)
}

func recoveryCommandFor(goos string, providers []string, opts connectOptions) string {
	for _, kb := range append(slices.Clone(opts.KBs), opts.Exclude...) {
		if !recoveryWord.MatchString(kb) {
			return ""
		}
	}
	joined := strings.Join(providers, ",")
	// A comma is not printable on Windows: one command per provider there.
	if goos == "windows" && len(providers) > 1 {
		lines := make([]string, 0, len(providers))
		for _, p := range providers {
			line := recoveryCommandFor(goos, []string{p}, opts)
			if line == "" {
				return ""
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	}
	if !hintable(goos, opts.ServerURL, opts.CAFile, joined) {
		return ""
	}
	q := func(v string) string { return hintQuote(goos, v) }
	var sb strings.Builder
	sb.WriteString("cartographer connect --agents ")
	sb.WriteString(q(joined))
	if opts.ServerURL != "" {
		fmt.Fprintf(&sb, " --server-url %s", q(opts.ServerURL))
	}
	// One flag per name: a comma is not printable on Windows.
	for _, kb := range opts.KBs {
		fmt.Fprintf(&sb, " --kb %s", kb)
	}
	if len(opts.KBs) > 0 {
		if opts.NoLineage {
			sb.WriteString(" --no-lineage")
		}
		for _, kb := range opts.Exclude {
			fmt.Fprintf(&sb, " --exclude %s", kb)
		}
	}
	if opts.AllowInsecureHTTP {
		sb.WriteString(" --allow-insecure-http")
	}
	if opts.CAFile != "" {
		fmt.Fprintf(&sb, " --ca-file %s", q(opts.CAFile))
	}
	if opts.Auth {
		sb.WriteString(" --auth")
		// A literal token is in the file and never goes on a command line.
		if name := opts.tokenEnvName(); name != "" && (&clientconfig.Config{Token: opts.Token}).LiteralToken() == "" {
			if !hintable(goos, name) {
				return ""
			}
			fmt.Fprintf(&sb, " --token-env %s", q(name))
		}
	}
	return sb.String()
}

// seedProviders are the providers of the rebuild that hold no KB binding of
// their own (the default: every known KB) while the client knows several KBs:
// a connect would ask which ones, so they get the all marker.
func seedProviders(cfg *clientconfig.Config, providers []string) []string {
	if len(mergedKnownKBs(cfg)) < 2 {
		return nil
	}
	var out []string
	for _, p := range providers {
		if _, explicit := cfg.BoundKBs(p); !explicit && !cfg.FollowsServer(p) {
			out = append(out, p)
		}
	}
	return out
}

// saveSeededBindings records the all marker as the binding of each provider.
func saveSeededBindings(dir string, providers []string) error {
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		return err
	}
	for _, p := range providers {
		if err := cfg.BindAll(p); err != nil {
			return err
		}
	}
	return clientconfig.Save(dir, cfg)
}

// revertSeededBindings puts the default back for providers whose binding
// saveSeededBindings recorded, when the rebuild stops before it began. Best
// effort: a marker that stays resolves like the default.
func revertSeededBindings(dir string, providers []string) {
	if len(providers) == 0 {
		return
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		return
	}
	for _, p := range providers {
		cfg.ResetBinding(p)
	}
	_ = clientconfig.Save(dir, cfg)
}

// recoveryBinding is the `--kb` selection (and lineage opt-outs) the printed
// recovery command carries: the binding the rebuilt providers share. Providers
// that disagree get none: each one's binding is already in the file and a
// `connect` without --kb keeps it.
func recoveryBinding(dir string, providers []string) (kbs []string, noLineage bool, exclude []string) {
	cfg, err := clientconfig.Load(dir)
	if err != nil || len(providers) == 0 {
		return nil, false, nil
	}
	follows := 0
	var first *clientconfig.ClientBinding
	for _, p := range providers {
		if cfg.FollowsServer(p) {
			follows++
			continue
		}
		b := cfg.Clients[p]
		if !b.Explicit() || len(b.KBs) == 0 {
			return nil, false, nil
		}
		if first == nil {
			first = &b
			continue
		}
		if !slices.Equal(first.KBs, b.KBs) || first.NoLineage != b.NoLineage || !slices.Equal(first.Exclude, b.Exclude) {
			return nil, false, nil
		}
	}
	switch {
	case follows == len(providers):
		return []string{kbSelectionAll}, false, nil
	case follows > 0 || first == nil:
		return nil, false, nil
	}
	return slices.Clone(first.KBs), first.NoLineage, slices.Clone(first.Exclude)
}

// redactURL hides the credentials a server URL may carry.
func redactURL(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Redacted()
	}
	return raw
}

// boundDeparted is a server that left the list whose KBs a binding names.
func boundDeparted(cfg *clientconfig.Config) string {
	var names []string
	for _, b := range cfg.Clients {
		names = append(names, b.KBs...)
	}
	for _, ws := range cfg.Workspaces {
		for _, w := range ws {
			names = append(names, w.KBs...)
		}
	}
	for _, d := range cfg.Departed {
		// A replaced sole server holds nothing: its KBs' bindings are the new server's.
		if d.Sole {
			continue
		}
		if slices.ContainsFunc(names, func(n string) bool {
			s, _, qualified := clientconfig.SplitQualified(n)
			return qualified && s == d.Name || slices.Contains(d.KBs, n)
		}) {
			return d.Name
		}
	}
	return ""
}
