package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	xterm "github.com/charmbracelet/x/term"
)

// cmdSync re-fetches the manifest from the configured server (sync_pull) and
// re-applies it for every connected provider: materialize add/update, prune
// obsolete managed files, update the lockfile. Idempotent — running it twice on an
// unchanged server is a no-op. Loads the client config itself, then delegates
// the actual work to runSync — the same in-process runner `upgrade-repair`
// uses (D121), so both commands share one authorization/materialization path.
func cmdSync(args []string) (code int) {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "Print what would change without writing")
	var clients repeatedString
	fs.Var(&clients, "client", "Sync only this provider (repeatable); other providers are left untouched")
	autoTrust := fs.Bool("auto-trust", false, "Removed (D906): accepted and ignored, because session-start hooks written by older versions still pass it")
	noHeal := fs.Bool("no-heal", false, "Report locally modified managed artifacts instead of restoring them from the server")
	logFile := fs.String("log-file", "", "Append this run's output to this file instead of stdout/stderr (created if absent; never rotated)")
	reportTo := fs.String("report-to", "", "Only send this machine's usage and settings reports to this MCP endpoint (a live development instance), and change nothing")
	// Hidden: the session-start script's freshness gate (D2342).
	ifOlderThan := fs.Duration("if-older-than", 0, "")
	if code := noExtraArgs(fs, args); code != 0 {
		return code
	}
	warnRemovedAutoTrust(*autoTrust)

	// A scheduled sync has no console to report to: on Windows the task's own
	// history records exit codes only, and is disabled by default on many
	// machines, so without this a failing background sync leaves nothing to read
	// (D217). Redirected before the first line is printed.
	if *logFile != "" {
		f, err := redirectClientOutput(*logFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
		defer f.Close()
		detachOwnConsole() // the sync task's console window (D1479)
	}

	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if *reportTo != "" {
		return reportOnly(dir, *reportTo)
	}
	var gate *syncGate
	// Before the client lock and any network call: a session start inside the
	// window of the last successful sync costs one stat. The stamp is written
	// only when this run succeeds.
	if *ifOlderThan > 0 && !*dryRun {
		stamp := syncStampPath(dir, clients)
		if syncStampFresh(stamp, *ifOlderThan, version) {
			return 0
		}
		gate = &syncGate{dir: dir, stamp: stamp, maxAge: *ifOlderThan}
	}
	migratedBackup, clientFileWarned := "", false
	// The lock comes before the realignment and the load: the config saved at the end of the sync
	// must be the one read after every other writer finished (D172). A dry run
	// writes nothing and takes none.
	locked := false
	unlock := func() {}
	var onApplied func()
	if !*dryRun {
		release, err := lockClient(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return syncFailureExit(err)
		}
		unlock = sync.OnceFunc(release)
		defer unlock()
		locked = true
		if gate != nil {
			// Sessions started together all passed the check above and queued
			// here: the one that ran the sync stamped it, so the rest stop.
			if syncStampFresh(gate.stamp, gate.maxAge, version) {
				return 0
			}
			// runSync writes the stamp (OnApplied) before it first releases the
			// lock, which it does early: a stamp written after it returned would
			// let a session queued on the lock run a second sync.
			onApplied = func() { touchSyncStamp(gate.dir, gate.stamp, version) }
		}
		// Under the one lock the sync waits for: a second wait here would
		// double the delay and repeat the message (#2238).
		migratedBackup, clientFileWarned = realignClientConfig(dir)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", describeClientConfigError(dir, err))
		return 2
	}
	for _, w := range cfg.Warnings {
		// A file that cannot be rewritten has its warning already, with the
		// cause: no rewrite is promised beside it.
		if clientFileWarned && w == clientconfig.SingleServerFormWarning {
			continue
		}
		fmt.Fprintf(os.Stderr, "warning: %s: %s\n", clientconfig.Path(dir), escapeControl(w))
	}
	if len(cfg.Agents) == 0 {
		// Nothing left to sync, but a config that listed only a client the
		// registry dropped (D898) must still be cleaned and say why.
		warnDroppedEntries(os.Stderr, dir) // before the lockfile is rewritten
		handleUnsupportedProviders(os.Stderr, dir, cfg, !*dryRun, &clientFileWarned)
		fmt.Println("no agent connected (run `cartographer connect`)")
		// Nothing was synced: no stamp.
		return 0
	}

	if *ifOlderThan > 0 && len(clients) > 0 {
		clients = connectedOnly(cfg.Agents, clients)
	}
	res, err := runSync(dir, cfg, syncOptions{DryRun: *dryRun, NoHeal: *noHeal, Clients: clients, Unattended: unattendedSync(*logFile, *ifOlderThan, os.Stdout), RepairService: true, Locked: locked, Unlock: unlock, OnApplied: onApplied, ClientFileWarned: clientFileWarned})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", syncErrorText(err, dir, migratedBackup))
		// The exit stays 2, but the skipped workspaces are not lost with it.
		if len(res.Unreadable) > 0 {
			fmt.Fprintf(os.Stderr, "sync skipped unreadable workspaces: %s\n", escapeControl(strings.Join(res.Unreadable, ", ")))
		}
		if len(res.WriteDenied) > 0 {
			fmt.Fprintln(os.Stderr, writeDeniedSummary(res.WriteDenied))
		}
		return syncFailureExit(err)
	}
	if !*dryRun {
		// A brew upgrade runs neither connect nor upgrade-repair: the scheduled
		// sync is what reaches those clients (D704).
		removeLegacyDoctorTimer()
		// The same refusals connect exits 3 for (D1722, #2099): a link that
		// stays refused fails every run, so a timer or a script sees it. The
		// line tells it from 3 as "client lock denied". A dry run writes
		// nothing and reports none.
		code := syncRefusedExit(os.Stderr, res)
		if c := syncUnreadableExit(os.Stderr, res); c != 0 {
			code = c
		}
		return code
	}
	return 0
}

// noConfigModifiedNote is what a failed runSync says about the machine's
// configuration: true of the run itself, which writes nothing before its
// manifests are in hand (D172).
const noConfigModifiedNote = "no configuration was modified"

// syncErrorText is a failed sync's message for cmdSync. The note above is about
// runSync; when the command migrated .cartographer.yaml to the current format
// just before it (#2221), the note says so and names the backup instead of
// claiming the file is untouched.
func syncErrorText(err error, dir, migratedBackup string) string {
	msg := err.Error()
	if isUnknownAuthority(err) {
		msg += unknownAuthorityHint
	}
	if migratedBackup == "" {
		return msg
	}
	return strings.ReplaceAll(msg, noConfigModifiedNote, fmt.Sprintf("the sync modified nothing; %s was migrated to the current format before it ran, the original is kept as %s", clientconfig.Path(dir), migratedBackup))
}

// unreadableWorkspaces lists, sorted, each bound workspace whose directory
// cannot be listed and which this run therefore leaves as it is (#2135);
// materializeForProviders warns for each projection.
func unreadableWorkspaces(projections []syncProjection) []string {
	var paths []string
	for _, p := range projections {
		if p.Unreadable == "" {
			continue
		}
		if !slices.Contains(paths, p.Workspace) {
			paths = append(paths, p.Workspace)
		}
	}
	slices.Sort(paths)
	return paths
}

// syncUnreadableExit is exitPartiallyConnected when the run skipped a bound
// workspace it cannot read, 0 otherwise (#2135, same contract as D2118).
func syncUnreadableExit(w io.Writer, res syncResult) int {
	if len(res.Unreadable) == 0 && len(res.PruneDenied) == 0 && len(res.WriteDenied) == 0 {
		return 0
	}
	if len(res.WriteDenied) > 0 {
		fmt.Fprintln(w, "Error: "+writeDeniedSummary(res.WriteDenied))
	}
	if len(res.Unreadable) > 0 {
		fmt.Fprintf(w, "Error: sync skipped unreadable workspaces: %s\n", escapeControl(strings.Join(res.Unreadable, ", ")))
	}
	if len(res.PruneDenied) > 0 {
		fmt.Fprintf(w, "Error: sync could not remove files of unbound workspaces (permission denied; retried next run): %s\n", escapeControl(strings.Join(res.PruneDenied, ", ")))
	}
	return exitPartiallyConnected
}

// causes are those of the refused artifacts of one kind.
type causes struct{ copy, link, invalid, unknown bool }

func refusalCauses(r provisioning.AppliedResult, part string) causes {
	var c causes
	for _, a := range r.Refused {
		if pluralKind(escapeControl(a.Kind)) != part || containsArtifact(r.RefusedChanged, a) {
			continue
		}
		switch {
		case containsArtifact(r.RefusedInvalid, a):
			c.invalid = true
		case containsArtifact(r.RefusedCopy, a):
			c.copy = true
		case containsArtifact(r.RefusedLink, a):
			c.link = true
		default:
			c.unknown = true
		}
	}
	return c
}

// syncRefusedExit is exitPartiallyConnected when the run refused to write
// something, 0 otherwise; its line names provider and parts, which is what tells
// it from the same code as "client lock denied" (#2099, D1722).
func syncRefusedExit(w io.Writer, res syncResult) int {
	if len(res.Refused) == 0 {
		return 0
	}
	// Grouped by cause (#2422): a corrupted marker block is no link, and the
	// allow_symlinks hint would send the operator after one that is not there.
	// An artifact refused for its own content (#2531) is no link either: the
	// fix is in the KB. A cause nobody recognised gets no advice (#3048).
	copies := map[string][]string{}
	unknown := map[string][]string{}
	links := map[string][]string{}
	markers := map[string][]string{}
	invalid := map[string][]string{}
	unusable := map[string][]string{}
	for p, parts := range res.Refused {
		for _, part := range parts {
			switch {
			case part == partUnusableConfig || part == partChangedConfig || part == partChangedFile:
				unusable[p] = append(unusable[p], part)
			case part == partMCPEntry && slices.Contains(res.CorruptMCP, p):
				markers[p] = append(markers[p], part)
			case part == partMCPEntry || part == partBootstrapHook || part == partFindingsHook:
				// Refused by the guard on the client's own files: a link.
				links[p] = append(links[p], part)
			default:
				// A kind of artifact may hold refusals of several causes.
				c := refusalCauses(res.Applied[p], part)
				if c.copy {
					copies[p] = append(copies[p], part)
				}
				if c.link {
					links[p] = append(links[p], part)
				}
				if c.invalid {
					invalid[p] = append(invalid[p], part)
				}
				if c.unknown || c == (causes{}) {
					unknown[p] = append(unknown[p], part)
				}
			}
		}
	}
	if len(links) > 0 {
		fmt.Fprintf(w, "Error: sync refused to write: %s (replace the link, or list it under providers.<client>.allow_symlinks)\n", notWired(slices.Sorted(maps.Keys(links)), links))
	}
	if len(copies) > 0 {
		fmt.Fprintf(w, "Error: sync refused to write: %s (the edited files could not be copied: close the program that holds them, or check space and write access in %s, then sync again)\n", notWired(slices.Sorted(maps.Keys(copies)), copies), escapeControl(res.BackupDir))
	}
	for _, p := range slices.Sorted(maps.Keys(unusable)) {
		if refChanged(res.UnusableConfig[p]) {
			fmt.Fprintf(w, "Error: sync refused to write: %s (the config file %s was changed by another process while it was being updated: run the sync again)\n", p, refPath(res.UnusableConfig[p]))
			continue
		}
		fmt.Fprintf(w, "Error: sync refused to write: %s (the config file %s is not valid JSON or TOML: fix it, or move it aside so that the next sync writes a new one; it is never deleted for you)\n", p, res.UnusableConfig[p])
	}
	if len(markers) > 0 {
		fmt.Fprintf(w, "Error: sync refused to write: %s (fix the markers by hand: `cartographer doctor` lists the file)\n", notWired(slices.Sorted(maps.Keys(markers)), markers))
	}
	if len(invalid) > 0 {
		fmt.Fprintf(w, "Error: sync refused to write: %s (the KB holds an artifact this client refuses: the warning above names it and the fix)\n", notWired(slices.Sorted(maps.Keys(invalid)), invalid))
	}
	if len(unknown) > 0 {
		fmt.Fprintf(w, "Error: sync refused to write: %s\n", notWired(slices.Sorted(maps.Keys(unknown)), unknown))
	}
	return exitPartiallyConnected
}

// exitClientDirDenied is the exit code of a sync that cannot open its client
// lock for lack of access rights (#1961): a sandboxed agent session. It
// is told apart from 2, "configuration or operational error", so a caller can
// tell permissions from the rest; the session-start hook scripts do not read the
// exit code.
const exitClientDirDenied = 3

// syncFailureExit maps a failed sync to its exit code.
func syncFailureExit(err error) int {
	if errors.Is(err, provisioning.ErrClientDirDenied) {
		return exitClientDirDenied
	}
	return 2
}

// unattendedSync tells a run nobody reads: a log file, the session-start
// script's freshness gate, or a stdout that is a file or a socket, which is
// where launchd and the systemd journal send the sync timer's plain `sync`, or
// the null device (a character device that is no terminal, on Windows too). A
// terminal and a pipe have a reader.
func unattendedSync(logFile string, ifOlderThan time.Duration, stdout *os.File) bool {
	if logFile != "" || ifOlderThan > 0 {
		return true
	}
	info, err := stdout.Stat()
	if err != nil {
		return false
	}
	mode := info.Mode()
	return mode.IsRegular() || mode&os.ModeSocket != 0 ||
		mode&os.ModeCharDevice != 0 && !xterm.IsTerminal(stdout.Fd())
}

// syncOptions carries runSync's policy knobs. Both cmdSync and
// cartographer upgrade-repair (D121) construct this from an already loaded
// clientconfig.Config.
type syncOptions struct {
	DryRun bool
	// Clients restricts the run to these providers (--client, repeatable).
	// Empty means every connected provider. A provider left out is not
	// touched at all: not its MCP entries, not its artifacts, not its entry in
	// the lockfile (D170).
	Clients []string
	// NoHeal reports artifacts whose files diverged on disk instead of
	// restoring them (D139). upgrade-repair never sets it: repairing is its
	// entire purpose.
	NoHeal bool
	// Unattended says nobody reads this run's output (unattendedSync), so it
	// does not count as having named a KB no agent receives.
	Unattended bool
	// RepairService replaces a native local service still running the
	// previous binary before syncing (D199). Only cmdSync sets it:
	// upgrade-repair has already verified the service itself.
	RepairService bool
	// Locked says the caller already holds the client lock and loaded cfg after
	// taking it (D172): runSync takes none, because a second descriptor on the
	// lock file in the same process would block.
	Locked bool
	// Unlock, when set with Locked, releases the caller's lock (idempotently):
	// runSync calls it before the post-apply reports, which read what was
	// written and must not make the next session-start sync wait (#1619).
	Unlock func()
	// OnApplied, when set, is called once, before the client lock is first
	// released, after an apply that left nothing failed, refused or skipped: the
	// freshness gate's stamp (D2342). Never on a dry run, an
	// error or a run that synced nothing.
	OnApplied func()
	// Streams is where the run reports; the zero value is the process's own
	// stdout and stderr. A caller that must keep the terminal clean passes buffers.
	Streams syncStreams
	// ClientFileWarned: the warning about a client file that cannot be
	// rewritten was already printed.
	ClientFileWarned bool
}

// syncStreams are the two writers a sync reports to. A nil one is the
// process stream, so a caller that does not capture the output leaves it zero.
type syncStreams struct {
	Out, Err io.Writer
}

func (s syncStreams) out() io.Writer {
	if s.Out == nil {
		return os.Stdout
	}
	return s.Out
}

func (s syncStreams) err() io.Writer {
	if s.Err == nil {
		return os.Stderr
	}
	return s.Err
}

// syncResult is the subset of a completed sync a caller may need beyond the
// printed progress (e.g. upgrade-repair's success message).
type syncResult struct {
	Revision string
	// Applied is the outcome per projection key, as materializeForProviders
	// returned it.
	Applied map[string]provisioning.AppliedResult
	// Refused is, per provider, what this run refused to write (an MCP entry,
	// a kind of artifact): skippedParts, as connect reports it (#2099). Hook
	// registrations stay warnings.
	Refused map[string][]string
	// CorruptMCP are the providers whose MCP entry was refused for a corrupted
	// marker block, not a symlink: the final line gives them another hint (#2422).
	CorruptMCP []string
	// UnusableConfig is, per provider, the config file refused as not valid JSON
	// or TOML (never a link): the final line names it.
	UnusableConfig map[string]string
	// BackupDir is the folder of the copies of edited files, named when one
	// could not be written (#3048).
	BackupDir string
	// Unreadable are the bound workspaces this run skipped because their
	// directory cannot be listed (#2135), sorted: every other projection was
	// applied, and the sync exits 3.
	Unreadable []string
	// PruneDenied are the workspaces whose orphaned projection could not be
	// pruned for lack of permission (#2178); the lock keeps it for a retry.
	PruneDenied []string
	// WriteDenied are the providers a write was denied for (#2242), one line
	// each with the path and the remedy: every other provider was synced and
	// the sync exits 3.
	WriteDenied []string
}

// runSync is the single in-process sync implementation: reconcile the
// provider MCP entries from the mounted KB list, pull and verify the merged
// manifest, write the session-start bootstrap, and materialize artifacts for
// every provider in cfg.Agents. It accepts an already loaded target
// directory/config and returns an error instead of an exit code, so it is
// callable both from cmdSync and from upgrade-repair without spawning a
// nested cartographer process or duplicating configurator/approval/
// signature/provisioning logic.
func runSync(dir string, cfg *clientconfig.Config, opts syncOptions) (syncResult, error) {
	targets, err := selectProviders(cfg.Agents, opts.Clients)
	if err != nil {
		return syncResult{}, err
	}
	out, errw := opts.Streams.out(), opts.Streams.err()
	selected := len(targets)
	if targets, err = dropUnregisteredTargets(errw, targets, len(opts.Clients) > 0); err != nil {
		return syncResult{}, err
	}
	if selected > 0 && len(targets) == 0 {
		// Every connected provider was skipped: the warning is the whole report.
		// Nothing is pulled or written, and the run is a success (#2089).
		return syncResult{}, nil
	}

	// Before the lock, so a run that cannot succeed takes none, and before the
	// first network call, so --dry-run is diagnosed exactly like a real sync.
	if err := preflightEnvironment(cfg); err != nil {
		return syncResult{}, err
	}
	// Before the lock too: fetching a missing plugin tree can take longer than
	// the lock is waited for (fetchMissingPlugins).
	fetchedPlugins := fetchMissingPlugins(opts.Streams, cfg, opts.DryRun)

	// One writer at a time across PROCESSES: the session-start bootstrap hook
	// runs `cartographer sync` per agent session, so several are routinely in
	// flight at once and the loser of that race silently drops another
	// provider's lock entry (D172). A dry run writes nothing and needs none.
	unlock := func() {}
	if opts.Locked && opts.Unlock != nil {
		unlock = opts.Unlock
	}
	if !opts.DryRun {
		if !opts.Locked {
			release, err := provisioning.LockClientState(dir, provisioning.DefaultClientLockTimeout)
			if err != nil {
				return syncResult{}, err
			}
			unlock = sync.OnceFunc(func() { _ = release() })
			defer unlock()
		}
		// Under the lock, so concurrent session-start syncs replace a stale
		// service once: the next one in line finds it already current.
		if opts.RepairService {
			for _, name := range activeServers(cfg) {
				view, err := serverView(cfg, name)
				if err != nil {
					return syncResult{}, err
				}
				repairStaleServiceBeforeSync(view.ServerURL)
			}
		}
	}
	// Before the first write of the lockfile, which omits what was ignored.
	warnDroppedEntries(errw, dir)
	// Under the lock: it rewrites the config and the lockfile (D898).
	handleUnsupportedProviders(errw, dir, cfg, !opts.DryRun, &opts.ClientFileWarned)
	// Under the lock and before any pull, whose candidate set carries the
	// plugins: the trees fetched above are stored (never approved).
	storeFetchedPlugins(opts.Streams, cfg, fetchedPlugins)
	// A disabled plugin's providers are retired here, before the targets are
	// used; --client leaves every other provider untouched. Only a run that
	// retired its last provider stops here: one with no provider continues.
	if len(opts.Clients) == 0 {
		connected := len(targets)
		if targets = retirePluginProviders(opts.Streams, dir, cfg, targets, opts.DryRun, &opts.ClientFileWarned); connected > 0 && len(targets) == 0 {
			return syncResult{}, nil
		}
	}

	// A plan restricted to some providers must say so: read without the
	// command line that produced it, a partial plan looks like a complete one
	// (D170 WP2, D172 WP4).
	if opts.DryRun && len(opts.Clients) > 0 {
		fmt.Fprintf(out, "[dry-run] plan for %s only; other connected providers are untouched\n", strings.Join(targets, ", "))
	}

	cfg.ApplyRenames()

	// The KB list as it was persisted: what this client may own MCP entries
	// for. Reconciliation compares it against what the server mounts now, so
	// it must be read before cfg.KnownKBs is refreshed in memory.
	previousKnownKBs := cfg.KnownKBs
	// retainedKBs are the KBs whose stale per-KB entry could not be removed
	// because its config sits behind a symlink (D148): they stay in known_kbs,
	// or the next sync would no longer know the entry is ours to remove.
	var retainedKBs []string

	// Nothing is written before the manifest is fetched and verified (D172).
	// The previous order rewrote the providers' MCP entries and
	// .cartographer.yaml first, so a failed sync_pull, an unverifiable
	// signature or a cross-KB collision (D171) left a machine reconfigured for
	// a sync that never happened — and the error said nothing about it.
	// One server: its view is cfg itself, so its cache is saved below. Several:
	// each has its own view, and fleet merges them.
	var answer serverFactsResult
	var fleet *serverFleet
	// Before the pull replaces the caches; saved with the state, so not by a
	// dry run.
	cfg.QualifyApprovals()
	if len(activeServers(cfg)) > 1 {
		if fleet, answer, err = syncFleetFacts(out, errw, cfg, dir, targets, opts.DryRun); err != nil {
			return syncResult{}, err
		}
		previousKnownKBs = fleet.previous
	} else {
		answer = syncOneServerFacts(out, errw, cfg, dir, targets, opts.DryRun, true)
	}
	defer func() { cfg.HeldKBs, cfg.HeldServers = nil, nil }()
	facts, healthErr, kbs, held := answer.facts, answer.healthErr, answer.kbs, answer.held
	entryKBs, routedPath := answer.entryKBs, answer.routedPath
	var entriesByProvider map[string][]mcpEntry

	// D193: one applied state per projection. A provider in the default scope
	// has exactly one — the global catalogue, byte-identical to before — and a
	// workspace-scoped one has a bundle-only global projection plus one per
	// bound workspace.
	// D1019: a repository a KB declares in its paths.yaml is bound to it for a
	// provider in workspace scope. The derivation pulls the KBs once, the
	// manifests below reuse the pulls, and the derived list is only persisted
	// with the rest of the state, after the manifests are in hand.
	served := servedNow(cfg, fleet, answer, previousKnownKBs)
	unbindDeparted(out, cfg, served, opts.DryRun) // before a binding is resolved
	var skippedKBNames []string
	if healthErr == nil && facts.health != nil {
		for _, k := range facts.health.SkippedKBs {
			skippedKBNames = append(skippedKBNames, k.Name)
		}
	}
	if fleet != nil {
		skippedKBNames = fleet.spellings(heldNames(held))
	}
	pre, widened, commitDerived, err := deriveWorkspaceBindings(cfg, targets, dir, opts.DryRun, skippedKBNames, errw)
	if err != nil {
		return syncResult{}, fmt.Errorf("%w (no configuration was modified)", err)
	}
	// After the derivation: the routed `?kbs=` and the per-KB entries carry the
	// lineage KBs of the sync that learned them.
	if healthErr == nil {
		if fleet != nil {
			entriesByProvider, err = fleet.entries(targets)
		} else {
			entriesByProvider, err = entriesByProviderForKBs(cfg, targets, cfg.ServerName, cfg.ServerURL, entryKBs, routedPath)
		}
		if err != nil {
			return syncResult{}, err
		}
	}
	warnUnmatchedExcludes(errw, cfg, targets)
	warnIsolationNotEnforced(errw, cfg, targets, cfg.ServerRoutedPath)
	// A provider whose projections cannot be resolved (an explicit workspace that
	// is gone) is left as it is and reported at the end, like one bound to a KB
	// that could not be pulled; the others proceed (#1502, D257).
	projections, providerFailures := allProjectionsPartial(cfg, targets, dir)
	if fleet != nil {
		projections, providerFailures = fleet.holdAmbiguous(targets, projections, providerFailures)
		served = fleet.perServer
	}
	projections, providerFailures = holdBare(cfg, served, targets, projections, providerFailures)
	cfg.NoteBound(served)
	if len(providerFailures) > 0 {
		failedProviders := map[string]bool{}
		for _, f := range providerFailures {
			failedProviders[f.Provider] = true
			delete(entriesByProvider, f.Provider)
		}
		kept := targets[:0:0]
		for _, t := range targets {
			if !failedProviders[t] {
				kept = append(kept, t)
			}
		}
		targets = kept
		if len(targets) == 0 {
			return syncResult{}, fmt.Errorf("%w (no configuration was modified)", partialSyncError{Providers: providerFailures})
		}
	}
	unreadable := unreadableWorkspaces(projections)
	manifests, pullFailures, err := manifestsForProjectionsPartial(opts.Streams, cfg, projections, pre)
	if err != nil {
		return syncResult{}, fmt.Errorf("%w (no configuration was modified)", err)
	}
	// A KB that could not be pulled costs only the providers bound to it
	// (#350): they are dropped from this run before anything is written, so
	// they keep their previous state exactly as --client leaves out a
	// provider, and the run reports them at the end.
	var skipped []string
	targets, projections, skipped = dropUnbuiltProviders(targets, projections, manifests)
	for _, provider := range skipped {
		// Also out of the printed plan: its entries are not being written.
		delete(entriesByProvider, provider)
	}
	if len(targets) == 0 {
		return syncResult{}, fmt.Errorf("%w (no configuration was modified)", partialSyncError{Failures: pullFailures, Skipped: skipped, Providers: providerFailures})
	}

	var refusedMCP, corruptMCP []string
	// removalChanged: provider → file that kept changing under a removal.
	removalChanged := map[string]string{}
	var unusableMCP map[string]string
	if healthErr == nil {
		// removeMCPEntries is fed the UNION of every known KB, never a
		// provider's filtered binding (D170): managedEntryNames derives the
		// names this client may own from the list it is given, so passing the
		// filtered one would orphan an unbound KB's entry forever. Only the
		// targeted providers are touched — a provider skipped by --client keeps
		// its entries untouched.
		claudeDirs, claudeDirWarnings := claudeConfigDirs(dir, cfg)
		// Every connected provider, --client or not: the save below forgets a
		// server whose entries are gone.
		if err := removeDepartedEntries(out, cfg, cfg.Agents, dir, claudeDirs, opts.DryRun); err != nil {
			return syncResult{}, err
		}
		beforeSnap := snapshotMCPConfigFiles(targets, dir, claudeDirs)
		noteOnDiskBridgeCommand(targets, entriesByProvider, dir, claudeDirs)
		var removedNames map[string][]string
		if fleet != nil {
			removedNames, err = fleet.removeEntries(providersToClear(targets, entriesByProvider), dir, claudeDirs, opts.DryRun, entriesByProvider)
		} else {
			removedNames, _, err = removeMCPEntries(cfg.ServerName, previousKnownKBs, providersToClear(targets, entriesByProvider), dir, claudeDirs, cfg.Auth, cfg.TokenEnv(), opts.DryRun, entriesByProvider)
		}
		// A symlinked config file or directory is refused for its provider
		// only (D148): a warning, and the other providers proceed.
		var refusalNotes []string
		if provisioning.IsRefusal(err) {
			refusalNotes = refusalWarnings(err)
			maps.Copy(removalChanged, changedRemovals(err))
			retainedKBs = refusedEntryKBs(err, cfg.ServerName, previousKnownKBs)
			err = nil
		}
		if err != nil {
			return syncResult{}, err
		}
		authorWarnings := setEntryAuthors(cfg, entriesByProvider, globalIdentFn)
		var warnings []string
		_, warnings, refusedMCP, corruptMCP, unusableMCP, err = applyMCPEntriesRefusals(entriesByProvider, targets, dir, claudeDirs, cfg.Auth, cfg.TokenEnv(), opts.DryRun)
		if err != nil {
			return syncResult{}, err
		}
		warnings = appendUnique(append(warnings, authorWarnings...), refusalNotes...)
		if w := literalTokenWarning(cfg.Auth, cfg.Token); w != "" {
			warnings = append(warnings, w)
		}
		if fleet != nil {
			warnings = fleet.tokenWarnings(warnings)
		}
		if slices.Contains(targets, string(configurator.ProviderClaudeCode)) {
			warnings = append(warnings, claudeDirWarnings...)
		}
		if w := kiroFlatNamespaceWarning(targets, entriesByProvider, effectiveToolPrefixes(facts, healthErr), healthErr); w != "" {
			warnings = append(warnings, w)
		}
		if w := toolIdentifierBudgetWarning(targets, entriesByProvider, facts, healthErr); w != "" {
			warnings = append(warnings, w)
		}
		for _, w := range warnings {
			fmt.Fprintf(errw, "warning: %s\n", escapeControl(w))
		}
		printMCPEntryRemovals(out, targets, removedNames, allEntryNames(entriesByProvider), opts.DryRun)
		// A refused provider's entry was not written: not announced (#1693).
		writtenTargets := slices.DeleteFunc(slices.Clone(targets), func(p string) bool { return slices.Contains(refusedMCP, p) })
		writtenEntries := changedMCPEntries(writtenTargets, entriesByProvider, beforeSnap, dir, claudeDirs, cfg.Auth, cfg.TokenEnv())
		printMCPEntryLines(out, targets, writtenEntries, opts.DryRun)
	}

	// Do not write even the local bootstrap hook until the complete remote
	// manifest has passed its content and signature checks.
	hookChanged := map[string]string{} // provider → file that changed twice
	hookWarnings, hookDenied, err := ensureBootstrapDenials(targets, dir, opts.DryRun, hookChanged)
	if err != nil {
		return syncResult{}, err
	}
	for _, w := range hookWarnings {
		fmt.Fprintf(errw, "warning: %s\n", escapeControl(w))
	}

	printWidenedBindings(out, widened, opts.DryRun)
	if err := commitDerived(); err != nil {
		return syncResult{}, err
	}

	approvals := cfg.ApprovedMCPHashes()
	// followers, addedKBs and removedKBs are what a provider that follows the
	// server saw change at this sync (printKBFollow), kept for the closing sum
	// and the approvals line of the arrivals.
	var followers, addedKBs, removedKBs []string
	// heldTransversal is, per workspace-scope provider, the transversal KBs held
	// this run: carried in its bundle-only projection like a held KB.
	heldTransversal := map[string][]string{}
	if healthErr == nil {
		printKnownKBsChange(out, previousKnownKBs, withRetainedKBs(kbs, heldNames(held)), opts.DryRun)
		followers = followingProviders(cfg, targets)
		addedKBs, removedKBs = kbDiff(previousKnownKBs, withRetainedKBs(kbs, heldNames(held)))
		printKBFollow(out, addedKBs, removedKBs, followers, opts.DryRun)
		// Only the KBs a full sync sees for the first time: sync runs at every
		// session start, and a KB left out on purpose must not be named each
		// time (`status` always names it). A --client run is not the machine's,
		// and nobody reads an unattended one (the sync timer, the session-start
		// hook): what either saw arrive is kept for a sync somebody reads. An
		// unattended run still logs each KB, once.
		unnamed := slices.Concat(cfg.UnnamedKBs, addedKBs)
		slices.Sort(unnamed)
		unnamed = slices.Compact(unnamed)
		logged := slices.Clone(cfg.UnnamedLoggedKBs)
		// Only a listed KB can be named: one that is unmounted for now stays
		// recorded while known_kbs keeps it.
		notListed := func(kb string) bool { return !slices.Contains(kbs, kb) }
		if len(opts.Clients) == 0 && facts.Listed {
			toName := slices.DeleteFunc(slices.Clone(unnamed), notListed)
			if opts.Unattended {
				toName = slices.DeleteFunc(toName, func(kb string) bool { return slices.Contains(logged, kb) })
			}
			if line := notReceivedLine(cfg, kbsNotReceived(cfg, toName)); line != "" {
				if opts.DryRun {
					line = "[dry-run] " + line
				}
				fmt.Fprintln(out, line)
			}
		}
		for _, p := range targets {
			if names := cfg.HeldTransversalKBs(p); len(names) > 0 {
				heldTransversal[p] = names
			}
		}
		for _, h := range held {
			if h.Reason == heldUnreachable {
				continue // said once per server
			}
			if len(followers) > 0 || transversalNamed(heldTransversal, h.Name) {
				fmt.Fprintf(out, "held %s: the server could not mount it (%s), its files stay\n", escapeControl(h.Name), escapeControl(h.Reason))
			}
		}
		if opts.DryRun {
			if lockFile, lerr := provisioning.ReadLockFile(lockFilePath(dir)); lerr == nil {
				approvals = previewPreApprovalInstalls(out, cfg, lockFile, manifests, projections, len(pullFailures) == 0)
			}
			if changed, serr := clientconfig.SaveWouldRewrite(dir, cfg); serr == nil && changed {
				fmt.Fprintf(out, "[dry-run] would rewrite %s\n", clientconfig.Path(dir))
			}
		} else {
			mounted := cfg.KnownKBs
			cfg.KnownKBs = withRetainedKBs(withRetainedKBs(mounted, retainedKBs), heldNames(held))
			// The record of what changed travels with known_kbs in the same
			// save; a sync that changed nothing keeps the previous one.
			if rec := kbChangeRecord(previousKnownKBs, cfg.KnownKBs, time.Now()); rec != nil && len(opts.Clients) == 0 {
				cfg.KBChange = rec
			}
			if len(opts.Clients) > 0 {
				// A run limited by --client leaves the other providers' MCP
				// entries alone, and known_kbs is what their later syncs remove
				// stale entries by: a KB unmounted meanwhile stays listed until
				// a full sync reconciles them (D2342).
				cfg.KnownKBs = withRetainedKBs(cfg.KnownKBs, previousKnownKBs)
			}
			// The record follows the known_kbs being saved.
			unknown := func(kb string) bool { return !slices.Contains(cfg.KnownKBs, kb) }
			unnamed = slices.DeleteFunc(unnamed, unknown)
			logged = slices.DeleteFunc(logged, func(kb string) bool { return !slices.Contains(unnamed, kb) })
			switch {
			case len(opts.Clients) > 0:
				cfg.UnnamedKBs, cfg.UnnamedLoggedKBs = unnamed, logged
			case opts.Unattended:
				if facts.Listed {
					logged = slices.DeleteFunc(slices.Clone(unnamed), func(kb string) bool { return notListed(kb) && !slices.Contains(logged, kb) })
				}
				cfg.UnnamedKBs, cfg.UnnamedLoggedKBs = unnamed, logged
			case facts.Listed:
				// Every listed KB has now been seen.
				cfg.UnnamedKBs = slices.DeleteFunc(unnamed, func(kb string) bool { return !notListed(kb) })
				cfg.UnnamedLoggedKBs = slices.DeleteFunc(logged, func(kb string) bool { return !notListed(kb) })
			}
			// D1166: before the apply, so what a pre-D1141 client installed is
			// approved by this very run instead of frozen by it.
			if lockFile, lerr := provisioning.ReadLockFile(lockFilePath(dir)); lerr == nil {
				migratePreApprovalInstalls(out, cfg, lockFile, manifests, projections, len(pullFailures) == 0)
			}
			// Approvals that still stand move to the approval hash with no prompt.
			fillApprovalHashes(cfg, manifests, len(pullFailures) == 0)
			approvals = cfg.ApprovedMCPHashes()
			if fleet != nil {
				fleet.keepCaches(len(opts.Clients) > 0, len(providerFailures) > 0 || len(skipped) > 0)
			}
			err := clientconfig.Save(dir, cfg)
			cfg.KnownKBs = mounted
			// A client file that cannot be rewritten does not stop the sync,
			// unless a setting this run changed would be lost with it.
			var unwritable *clientconfig.UnwritableError
			if errors.As(err, &unwritable) && unwritable.FormOnly {
				if !opts.ClientFileWarned {
					warnUnwritableClientFile(errw, unwritable.Path, unwritable.Err)
				}
				err = nil
			}
			if err != nil {
				return syncResult{}, err
			}
		}
	}

	var lockedBefore map[string]bool
	if !opts.DryRun && len(cfg.Plugins) > 0 {
		lockedBefore = lockedKeys(dir)
	}
	var pruneDenied []string
	writeDenied := slices.Clone(hookDenied)
	lockHeld := held
	if fleet != nil {
		lockHeld = fleet.lockHeld(held)
		for p, names := range heldTransversal {
			heldTransversal[p] = fleet.spellings(names)
		}
	}
	port := portabilityFor(cfg, opts.Streams, lockHeld, followers, heldTransversal).collecting(&pruneDenied, &writeDenied)
	port.RemovalChanged = removalChanged
	if fleet != nil {
		port.MCPReservedNames, port.Fleet = cfg.ServerNames(), fleet
	}
	results, err := materializeForProviders(manifests, projections, dir, facts.Version, opts.DryRun, opts.NoHeal, port, kbOrderForProviders(cfg, targets), approvals)
	if err != nil {
		return syncResult{}, err
	}
	dropPullDuplicates(results, manifests)
	printApplySummary(out, dir, results, opts.DryRun, mcpNotReceivedReasons(projections, manifests, approvals, dir))
	if len(followers) > 0 {
		printArrivalApprovals(out, results, addedKBs)
	}
	mountedCount := 0
	if len(followers) > 0 {
		mountedCount = len(addedKBs)
	}
	printSyncWidening(out, syncWidening{Mounted: mountedCount, Derived: widened.countPaths(clientconfig.LastChangeViaPaths), Lineage: widened.count(clientconfig.LastChangeViaLineage), Subtree: widened.count(clientconfig.LastChangeViaSubtree)}, opts.DryRun)
	// What the server left out of its catalogue (#1775): once per run, not once
	// per provider.
	for _, is := range manifestIssues(manifests) {
		fmt.Fprintf(errw, "warning: %s\n", escapeControl(is))
	}
	printInstructionsSizeWarnings(out, dir, results, opts.DryRun, unreadable)
	printSyncRevisions(out, results, targets, opts.DryRun)
	maps.Copy(removalChanged, hookChanged)
	for p, file := range removalChanged {
		r := results[p]
		r.ChangedFile = file
		results[p] = r
	}
	var unreachable []string
	var why map[string]string
	if fleet != nil {
		unreachable, why = fleet.unreachable(), fleet.whys()
	}
	if opts.OnApplied != nil && !opts.DryRun && len(unreachable) == 0 && len(pullFailures) == 0 && len(providerFailures) == 0 &&
		len(unreadable) == 0 && len(pruneDenied) == 0 && len(writeDenied) == 0 && len(syncSkippedParts(refusedMCP, results)) == 0 {
		opts.OnApplied()
	}
	// D326: after the apply, so the lockfile names what was just materialised.
	// A dry run changes nothing and neither does it report, and an unreachable
	// server has nobody to report to.
	if !opts.DryRun && healthErr == nil {
		// Both reports only read the lockfile and the config the apply just
		// wrote, and the usage scan can take seconds: the lock is released
		// first, or every concurrent session-start sync waits for it.
		unlock()
		reportUsageThrottled(cfg, dir)
		reportClientSettings(cfg, dir)
	}
	// sync.after runs outside the client lock (unlock is idempotent), after the
	// reports and before the returns: a handler takes seconds and every
	// concurrent session-start sync waits for that lock. A caller that holds the
	// lock with no Unlock fires none, nor does a dry run.
	unlock()
	if !opts.DryRun && !(opts.Locked && opts.Unlock == nil) && len(cfg.Plugins) > 0 {
		var errs []string
		for _, f := range pullFailures {
			errs = append(errs, fmt.Sprintf("%s: %v", f.KB, f.Err))
		}
		for _, f := range providerFailures {
			errs = append(errs, fmt.Sprintf("%s: %v", f.Provider, f.Err))
		}
		for _, s := range unreachable {
			errs = append(errs, s+": unreachable")
		}
		firePluginEvent(cfg, eventSyncAfter, eventFields(eventSyncAfter, targets, lockedBefore, results, errs), errw)
	}
	refused := markUnusable(syncSkippedParts(refusedMCP, results), unusableMCP)
	for p, r := range results {
		ref := r.InvalidFile
		if r.ChangedFile != "" {
			ref = r.ChangedFile + changedSuffix
		}
		if ref == "" || unusableMCP[p] != "" {
			continue
		}
		if unusableMCP == nil {
			unusableMCP = map[string]string{}
		}
		unusableMCP[p] = ref
	}
	for p, parts := range refused {
		if len(parts) == 0 {
			delete(refused, p)
		}
	}
	if len(pullFailures) > 0 || len(providerFailures) > 0 || len(unreachable) > 0 {
		return syncResult{Revision: commonRevision(results, targets), Applied: results, Refused: refused, BackupDir: filepath.Join(dir, provisioning.BackupDirName), CorruptMCP: corruptMCP, UnusableConfig: unusableMCP, Unreadable: unreadable, PruneDenied: slices.Sorted(slices.Values(pruneDenied)), WriteDenied: denialLines(writeDenied)}, partialSyncError{Failures: pullFailures, Skipped: skipped, Providers: providerFailures, Unreachable: unreachable, Why: why}
	}
	return syncResult{Revision: commonRevision(results, targets), Applied: results, Refused: refused, BackupDir: filepath.Join(dir, provisioning.BackupDirName), CorruptMCP: corruptMCP, UnusableConfig: unusableMCP, Unreadable: unreadable, PruneDenied: slices.Sorted(slices.Values(pruneDenied)), WriteDenied: denialLines(writeDenied)}, nil
}

// partialSyncError reports a sync that went ahead without some KBs (#350):
// the KBs whose pull failed, and the providers left untouched because they
// are bound to one of them. It is an error — the run did not do everything it
// was asked — but the providers not named here were applied.
type partialSyncError struct {
	Failures []kbPullFailure
	Skipped  []string
	// Providers are the providers left untouched because their projections
	// could not be resolved (#1502).
	Providers []providerFailure
	// Unreachable are the held servers, of several; Why says why each is.
	Unreachable []string
	Why         map[string]string
}

func (e partialSyncError) Error() string {
	var b strings.Builder
	switch {
	case len(e.Failures) == 1:
		b.WriteString("1 KB could not be pulled:")
	case len(e.Failures) > 1:
		fmt.Fprintf(&b, "%d KBs could not be pulled:", len(e.Failures))
	}
	for _, f := range e.Failures {
		fmt.Fprintf(&b, "\n  %s: %v", escapeControl(f.KB), f.Err)
	}
	if len(e.Skipped) > 0 {
		fmt.Fprintf(&b, "\nproviders bound to it kept their previous state: %s", strings.Join(e.Skipped, ", "))
	}
	if len(e.Providers) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("providers whose workspaces could not be resolved kept their previous state:")
		for _, f := range e.Providers {
			fmt.Fprintf(&b, "\n  %s: %v", f.Provider, f.Err)
		}
	}
	for _, s := range e.Unreachable {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "[%s] %s: its KBs are held as they were", escapeControl(s), cmp.Or(e.Why[s], "unreachable"))
	}
	return b.String()
}

// dropUnbuiltProviders removes from the run every provider that has a
// projection with no manifest — the ones manifestsForProjectionsPartial left
// out because they need a KB that could not be pulled. The whole provider is
// dropped, not only that projection: its MCP entries, bootstrap and lockfile
// entry then stay exactly as they were, which is what "kept its previous
// state" has to mean for the operator reading the report.
func dropUnbuiltProviders(targets []string, projections []syncProjection, manifests map[string]contract.Manifest) ([]string, []syncProjection, []string) {
	unbuilt := map[string]bool{}
	for _, p := range projections {
		if _, ok := manifests[projectionKey(p)]; !ok {
			unbuilt[p.Provider] = true
		}
	}
	if len(unbuilt) == 0 {
		return targets, projections, nil
	}
	var keptTargets, skipped []string
	for _, t := range targets {
		if unbuilt[t] {
			skipped = append(skipped, t)
		} else {
			keptTargets = append(keptTargets, t)
		}
	}
	var keptProjections []syncProjection
	for _, p := range projections {
		if !unbuilt[p.Provider] {
			keptProjections = append(keptProjections, p)
		}
	}
	sort.Strings(skipped)
	return keptTargets, keptProjections, skipped
}

// preflightEnvironment reports, in ONE error, every environment variable the
// sync needs and does not have. Without it a missing bearer token surfaces only
// as a 401 from sync_pull, deep in runSync (D222; the provider base directory
// it also used to check was removed with a client, D898).
// Whoever hits this is normally not at a console: the session-start bootstrap
// hook and the sync timer start from an environment that never inherited a
// login shell's exports.
//
// It is read-only and never contacts the server: it checks that a token
// EXISTS, not that it is accepted — only the server can judge that, and a wrong
// token is still a 401 further down. Nothing downstream is removed; this only
// moves the diagnosis earlier.
func preflightEnvironment(cfg *clientconfig.Config) error {
	for _, name := range activeServers(cfg) {
		view, err := serverView(cfg, name)
		if err != nil {
			return err
		}
		if err := preflightServer(view); err != nil {
			return err
		}
	}
	return nil
}

// preflightServer is preflightEnvironment for the server cfg views.
func preflightServer(cfg *clientconfig.Config) error {
	// Before the lock and before any write: a refused URL leaves every file as
	// it was (D1023).
	if err := client.CheckServerURL(cfg.ServerURL, cfg.InsecureHTTPAllowed()); err != nil {
		return err
	}
	var missing []string

	// The same condition resolveToken applies: auth off, no token, or a literal
	// one, means nothing is missing from the environment here. An
	// exported-but-empty variable is a missing one — it sends nothing.
	// The token file (D699) counts as present: it is how an unattended run
	// gets the token. An unusable file is named, not reported as plain absent.
	if cfg.Auth && cfg.TokenEnv() != "" && cfg.LiteralToken() == "" {
		if tok, terr := resolveTokenErr(cfg); tok == "" {
			line := fmt.Sprintf("  $%s — bearer token for %s (or a private token file: run `cartographer reconnect` with $%[1]s set to write it)", cfg.TokenEnv(), cfg.ServerURL)
			if terr != nil {
				line += "\n    token file unusable: " + terr.Error()
			}
			missing = append(missing, line)
		}
	}

	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("sync needs environment variables that are not set (an unattended sync — session-start hook, timer, CI — does not inherit a login shell's exports):\n%s\n(no configuration was modified)",
		strings.Join(missing, "\n"))
}

// selectProviders narrows cfg.Agents to the ones --client named, preserving
// cfg.Agents' order so the output is stable. An empty selection means all.
func selectProviders(agents []string, selected []string) ([]string, error) {
	if len(selected) == 0 {
		return agents, nil
	}
	connected := make(map[string]bool, len(agents))
	for _, a := range agents {
		connected[a] = true
	}
	want := make(map[string]bool, len(selected))
	for _, s := range selected {
		if !connected[s] {
			return nil, fmt.Errorf("provider %q is not connected (connected: %s)", s, strings.Join(agents, ", "))
		}
		want[s] = true
	}
	out := make([]string, 0, len(want))
	for _, a := range agents {
		if want[a] {
			out = append(out, a)
		}
	}
	return out, nil
}

// dropUnregisteredTargets takes out of a run every provider the registry does
// not know this run: the connected agent of a plugin that is invalid (its
// `cartographer` range, #2089), not fetched or modified keeps its name in the
// config but registers nothing, and no step below can resolve it. It is skipped
// with a warning naming the reason and the fix, and its config entry and lock
// section stay untouched, as with --client (D170): the run exits 0 and the
// provider comes back when its plugin does. A provider named by --client is an
// error instead, since the user asked for it.
func dropUnregisteredTargets(errw io.Writer, targets []string, explicit bool) ([]string, error) {
	kept := targets[:0:0]
	for _, p := range targets {
		why := unregisteredReason(p)
		switch {
		case why == "":
			kept = append(kept, p)
		case explicit:
			return nil, fmt.Errorf("provider %q is not registered: %s", p, escapeControl(why))
		default:
			fmt.Fprintf(errw, "warning: [%s] skipped, it is not registered this run: %s; its entry and lock section are kept\n", escapeControl(p), escapeControl(why))
		}
	}
	return kept, nil
}

// revisionKeys lists the results keys of the targeted providers: the global
// projection and every workspace one (D193), in provider order and, within a
// provider, by key. Results are keyed by projectionKey, so looking them up by
// provider name alone misses every workspace-scoped projection (#1233).
func revisionKeys(results map[string]provisioning.AppliedResult, providers []string) []string {
	var keys []string
	for _, p := range providers {
		var own []string
		for key := range results {
			if provider, _ := splitProjectionKey(key); provider == p {
				own = append(own, key)
			}
		}
		slices.Sort(own)
		keys = append(keys, own...)
	}
	return keys
}

// commonRevision returns the revision every targeted projection shares, or ""
// when they differ. Bindings make a single machine-wide revision meaningless:
// two providers receiving different KBs legitimately sit at different revisions.
// Unsupported-kind filtering (D184) is a second source of the same divergence:
// results carries each projection's post-FilterForProvider recorded revision
// (AppliedResult.NewLock.AppliedRevision), the same value `status` compares
// against, not the pre-projection manifest revision.
func commonRevision(results map[string]provisioning.AppliedResult, providers []string) string {
	common := ""
	for i, key := range revisionKeys(results, providers) {
		rev := results[key].NewLock.AppliedRevision
		if i == 0 {
			common = rev
			continue
		}
		if rev != common {
			return ""
		}
	}
	return common
}

// printSyncRevisions reports one line when every projection agrees — the
// ordinary case — and one line per projection when bindings, or unsupported-kind
// filtering (D184), made them diverge, so the output never implies an
// agreement that does not exist.
func printSyncRevisions(w io.Writer, results map[string]provisioning.AppliedResult, providers []string, dryRun bool) {
	verb := "synced to"
	if dryRun {
		verb = "would sync to"
	}
	keys := revisionKeys(results, providers)
	if rev := commonRevision(results, providers); rev != "" || len(keys) <= 1 {
		fmt.Fprintf(w, "%s revision %s\n", verb, rev)
		return
	}
	for _, key := range keys {
		fmt.Fprintf(w, "[%s] %s revision %s\n", projectionLabel(key), verb, results[key].NewLock.AppliedRevision)
	}
}

// warnRemovedAutoTrust says once that --auto-trust no longer does anything
// (D906). The flag is still accepted: the session-start hook an older version
// wrote runs `cartographer sync --auto-trust`, and a flag error there would
// stop the very sync that rewrites the hook.
func warnRemovedAutoTrust(passed bool) {
	if passed {
		fmt.Fprintln(os.Stderr, "warning: --auto-trust is removed and ignored: everything a KB ships is installed, and an MCP descriptor, a hook or an executable file needs `cartographer approve`")
	}
}

// slowSyncWarning is the warning of a sync whose health probe failed: a server
// that accepted the request and did not answer is "slow", never "unreachable".
func slowSyncWarning(healthErr error) string {
	why := "server unreachable"
	if isSlowErr(healthErr) {
		why = slowServerText
	} else if client.IsPlainHTTP(healthErr) {
		why = plainHTTPText
	}
	return fmt.Sprintf("Warning: MCP entry reconciliation skipped, %s: %v\n", why, healthErr)
}
