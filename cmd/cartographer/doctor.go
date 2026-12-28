package main

// `cartographer doctor` (D143): read-only diagnosis of this machine's client
// configuration. The information already existed, scattered across commands
// that each answer a narrower question — `status` compares revisions, `agents`
// lists installed CLIs, `service status` covers the native unit — and none of
// them answers the one an operator actually has after an upgrade or a
// half-finished migration: is there anything left over here that should not be,
// or missing that should?
//
// Two rules the implementation must keep: it NEVER writes (no lockfile
// migration, no directory creation, no cache refresh), and every finding names
// a real path on this machine plus the command that fixes it. A diagnosis the
// operator cannot act on is noise, and a doctor that silently fixes things is a
// doctor nobody can predict — the repair paths already exist and are
// individually reviewable.
//
// The one check that touches the network is push-access (#1999): a push dry run
// from a temporary repository, so the KB's clone is left as it was.

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/agents"
	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
	"github.com/BeppeTemp/cartographer/internal/service"
	"github.com/BeppeTemp/cartographer/internal/updatecheck"
)

// doctorSchema is versioned like the status snapshot: this output ends up in
// someone's monitoring, so the shape is a contract.
const doctorSchema = "cartographer.doctor/v1"

// Severities, in report order.
const (
	// doctorError: something is broken now — a managed file missing, a hook
	// registered twice, an MCP entry pointing at a KB that no longer exists.
	doctorError = "error"
	// doctorWarning: something is stale or suboptimal — a v1 lockfile, no
	// trigger for a hook-less provider, a version difference.
	doctorWarning = "warning"
	// doctorInfo: context that is not actionable on its own and never changes
	// the exit code (a lockfile predating materialized hashes, so nothing can
	// be verified for those entries).
	doctorInfo = "info"
)

type doctorFinding struct {
	Check    string `json:"check"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Path     string `json:"path,omitempty"`
	Fix      string `json:"fix,omitempty"`
}

type doctorReport struct {
	Schema   string          `json:"schema_version"`
	Errors   int             `json:"error_count"`
	Warnings int             `json:"warning_count"`
	Infos    int             `json:"info_count"`
	Findings []doctorFinding `json:"findings"`
}

// cmdDoctor runs every check and reports. Exit 0 clean, 1 findings, 2 error —
// the same convention `status` uses, so CI treats them identically.
func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	output := fs.String("output", "table", "Output format: table|json (like agents, status and update)")
	asJSONAlias := fs.Bool("json", false, "Deprecated alias of --output json")
	provider := fs.String("provider", "", "Narrow the run to one provider")
	repairHashes := fs.Bool("repair-hashes", false, "Re-record the content hash of managed artifacts that have none, from the bytes already on disk (D157)")
	fs.Parse(args)
	if *output != "table" && *output != "json" {
		fmt.Fprintf(os.Stderr, "Error: invalid --output %q (want table|json)\n", *output)
		return 2
	}
	if *asJSONAlias && *output == "table" {
		explicit := false
		fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "output" })
		if explicit {
			fmt.Fprintln(os.Stderr, "Error: --json asks for JSON and --output table for the table: pass one of them (--output json)")
			return 2
		}
	}
	asJSON := *output == "json" || *asJSONAlias
	// `doctor run|schedule|unschedule|status` were removed (D704): without this
	// a leftover job's `doctor run --kb …` would run every check instead.
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "Error: unknown argument %q: the scheduled doctor was removed in 0.24; `cartographer sync` removes a leftover job\n", fs.Arg(0))
		return 2
	}

	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if *provider != "" {
		if _, ok := configurator.Lookup(configurator.Provider(*provider)); !ok {
			fmt.Fprintf(os.Stderr, "Error: unknown provider %q (want %s)\n", *provider, providerNamesJoined())
			return 2
		}
	}

	if *repairHashes {
		return repairManagedHashes(dir, *provider)
	}

	report := runDoctor(dir, *provider)
	code := doctorExitCode(report)
	if asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
	} else {
		printDoctorReport(report)
	}
	return code
}

// repairManagedHashes backfills the materialized hash of every managed entry that
// has none, from the bytes on disk, and persists the lockfile (D157). Narrow on
// purpose: the alternative on offer was `reconnect`, which prunes and rewrites
// every managed artifact on every client — in the field ~150 file operations to
// backfill six hashes, with a partial failure leaving both clients without skills.
func repairManagedHashes(dir, only string) int {
	// Rewrites the lockfile, so it takes the client-state lock like every
	// other mutating path (D172). Read-only `doctor` does not.
	release, err := provisioning.LockClientState(dir, provisioning.DefaultClientLockTimeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	defer release()

	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error: read lockfile:", err)
		return 2
	}
	total := 0
	for providerName, lock := range lf.Providers {
		if only != "" && providerName != only {
			continue
		}
		if _, known := configurator.Lookup(configurator.Provider(providerName)); !known {
			continue // a client the registry dropped (D898): its record is not ours to repair
		}
		repaired, skipped, repairErr := provisioning.RepairManagedHashes(lock, configurator.Provider(providerName), dir)
		if repairErr != nil {
			fmt.Fprintf(os.Stderr, "Error: repair %s: %v\n", providerName, repairErr)
			return 2
		}
		for _, mf := range repaired {
			fmt.Printf("[%s] re-recorded %s/%s from disk\n", providerName, escapeControl(mf.Kind), escapeControl(mf.Name))
		}
		for _, sk := range skipped {
			// A missing file is real drift for `sync` to fix, not something to
			// paper over with a hash of nothing.
			fmt.Printf("[%s] skipped %s/%s: %s\n", providerName, escapeControl(sk.Kind), escapeControl(sk.Name), escapeControl(sk.Reason))
		}
		total += len(repaired)
		lf.Providers[providerName] = lock
	}
	if total == 0 {
		fmt.Println("no unverifiable managed artifacts")
		return 0
	}
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		fmt.Fprintln(os.Stderr, "Error: write lockfile:", err)
		return 2
	}
	fmt.Printf("re-recorded %d managed artifact(s); they are adopted, not verified against the server\n", total)
	return 0
}

// doctorExitCode maps a report to the exit code: 0 clean, 1 findings. Purely
// informational findings never fail the command — they are context, not a
// problem to act on.
func doctorExitCode(r doctorReport) int {
	if r.Errors > 0 || r.Warnings > 0 {
		return 1
	}
	return 0
}

// doctorDetectFn is indirected so tests can describe the machine instead of
// depending on which agent CLIs happen to be installed on it.
var doctorDetectFn = agents.Detect

// runDoctor executes every check against dir, optionally narrowed to one
// provider, and assembles the report. Each check degrades to a single finding
// rather than aborting the run: an unreadable provider config must not hide
// what the other seven checks would have said.
func runDoctor(dir, only string) doctorReport {
	report := doctorReport{Schema: doctorSchema}

	cfg, cfgErr := clientconfig.Load(dir)
	if cfgErr == nil {
		handleUnsupportedProviders(os.Stderr, dir, cfg, false, nil)
	}
	findings := checkClientConfig(dir, cfg, cfgErr, only)
	if cfgErr == nil {
		providers := doctorProviders(cfg, only)
		lockFile, lockErr := provisioning.ReadLockFile(lockFilePath(dir))
		var lockForPlugins *provisioning.LockFile
		if lockErr == nil {
			lockForPlugins = &lockFile
		}
		findings = append(findings, checkServerEntries(dir, cfg)...)
		findings = append(findings, checkPlugins(cfg, only, lockForPlugins)...)
		findings = append(findings, checkLockfile(dir, providers, lockErr)...)
		if lockErr == nil {
			findings = append(findings, checkDroppedLockEntries(dir, providers, lockFile)...)
		}
		if lockErr == nil {
			findings = append(findings, checkManagedFiles(dir, providers, lockFile)...)
			findings = append(findings, checkInstructionsBlock(dir, providers, lockFile)...)
			findings = append(findings, checkHookRegistrations(dir, providers, lockFile)...)
			findings = append(findings, checkOpenCodePluginShape(dir, providers, lockFile)...)
		}
		// From here on cfg knows the KBs of every server.
		cfg, fleet, servers := doctorProbe(dir, cfg, providers)
		findings = append(findings, checkLineageExclude(dir, cfg)...)
		findings = append(findings, checkIsolationBridge(dir, cfg, providers)...)
		findings = append(findings, checkLineage(dir, cfg)...)
		findings = append(findings, checkMCPEntries(dir, cfg, fleet, providers)...)
		findings = append(findings, checkEachServer(servers, false, func(s doctorServer) []doctorFinding {
			return checkServerCAExpiry(s.view, time.Now())
		})...)
		// One probe for the whole run (an unreachable server costs one
		// probeTimeout, not three); the facts and the error go down. A foreign
		// listener (#1998) is not the server, so nothing below may send it the
		// bearer token or believe its /health.
		findings = append(findings, checkEachServer(servers, false, func(s doctorServer) []doctorFinding {
			out := checkServerAt(dir, s.view, s.notice, s.facts, s.err, s.addr, s.held)
			if s.why != "" {
				out = append(out, doctorFinding{
					Check: "server", Severity: doctorWarning, Path: filepath.Join(dir, clientconfig.FileName),
					Message: "sync holds its KBs as they were: " + escapeControl(s.why),
				})
			}
			return out
		})...)
		foreign := slices.ContainsFunc(servers, doctorServer.foreign)
		// answered is the first server whose /health was read.
		var answered doctorServer
		if i := slices.IndexFunc(servers, func(s doctorServer) bool { return !s.foreign() && s.err == nil }); i >= 0 {
			answered = servers[i]
		}
		// These two read the manifest, which asks every server.
		if !foreign && answered.view != nil {
			findings = append(findings, checkMCPVariables(cfg, approveManifestAll)...)
			findings = append(findings, checkMCPSecretBindings(cfg, approveManifestAll)...)
		}
		findings = append(findings, checkWSL()...)
		findings = append(findings, checkPathBinaries()...)
		findings = append(findings, checkUnknownKeys(dir)...)
		findings = append(findings, checkServerConfigReadable()...)
		findings = append(findings, checkAdminTokenExposure()...)
		findings = append(findings, checkClientTokenSecrets()...)
		findings = append(findings, checkTriggerCoverage(dir, providers)...)
		findings = append(findings, checkSymlinkedDestinations(dir, providers)...)
		// projected: sources of the projected ancestors' skills; nil when the
		// candidates were not pulled (offline), so the residue check keeps reporting.
		var projected map[string]bool
		for _, check := range []func(doctorServer) []doctorFinding{
			func(s doctorServer) []doctorFinding { return checkCapabilities(dir, s.view, s.facts, s.err) },
			func(s doctorServer) []doctorFinding { return checkSkippedKBs(dir, s.facts, s.err) },
			func(s doctorServer) []doctorFinding { return checkPushLag(dir, s.facts, s.err) },
			func(s doctorServer) []doctorFinding { return checkPushAccess(s.view, s.facts, s.err) },
			func(s doctorServer) []doctorFinding { return checkSharedAgeKeys(s.view, s.facts, s.err) },
			func(s doctorServer) []doctorFinding { return checkWriterIdentity(s.view, s.facts, s.err) },
		} {
			findings = append(findings, checkEachServer(servers, true, check)...)
		}
		// The candidates come from every server, so none may be foreign.
		if !foreign {
			// facts.health is set whenever /health answered, even when the listing
			// is malformed (enumerateKBs then returns facts with an error).
			facts := answered.facts
			if fleet == nil && len(servers) == 1 {
				facts = servers[0].facts
			}
			if cands, ok := doctorKBCandidates(cfg, providers, facts); ok {
				findings = append(findings, kbCollisionFindings(dir, cfg, providers, cands)...)
				findings = append(findings, checkWorkspaceShadows(cfg, providers, cands)...)
				projected = projectedSources(cands)
			}
		}
		findings = append(findings, checkWorkspaceProjections(dir, cfg, providers)...)
		findings = append(findings, checkTrackedInstructionBlocks(dir, cfg, providers)...)
		findings = append(findings, checkUpdateAvailable()...)
		findings = append(findings, checkTray()...)
		findings = append(findings, checkSteeringPatterns(dir, providers)...)
		if lockErr == nil {
			findings = append(findings, checkUnboundResidues(dir, cfg, providers, lockFile, projected)...)
		}
	}

	sortDoctorFindings(findings)
	report.Findings = findings
	for _, f := range findings {
		switch f.Severity {
		case doctorError:
			report.Errors++
		case doctorWarning:
			report.Warnings++
		default:
			report.Infos++
		}
	}
	return report
}

// checkServerEntries warns for each knowledge_bases entry of a server that is
// not in the list: nothing reads it. A renamed server's waits for the next sync.
func checkServerEntries(dir string, cfg *clientconfig.Config) []doctorFinding {
	keys := slices.Concat(slices.Collect(maps.Keys(cfg.KBOptions)), slices.Collect(maps.Keys(cfg.SigningKeys)), slices.Collect(maps.Keys(cfg.Identities)))
	slices.Sort(keys)
	var out []doctorFinding
	for _, key := range slices.Compact(keys) {
		server, kb, ok := clientconfig.SplitQualified(key)
		if !ok || slices.Contains(cfg.ServerNames(), server) ||
			slices.ContainsFunc(cfg.Departed, func(d clientconfig.DepartedServer) bool { return d.Name == server && d.RenamedTo != "" }) {
			continue
		}
		out = append(out, doctorFinding{
			Check: "kb-entry", Severity: doctorWarning, Path: filepath.Join(dir, clientconfig.FileName),
			Message: fmt.Sprintf("knowledge_bases.%s applies to nothing: no server is named %s", key, server),
			Fix:     fmt.Sprintf("rename the entry to %s, or remove it", kb),
		})
	}
	return out
}

// doctorProviders is the connected provider set the checks run over, narrowed
// by --provider. A provider named explicitly is inspected even if it is not
// connected: "why is this one not working" is a question doctor should answer.
func doctorProviders(cfg *clientconfig.Config, only string) []string {
	if only != "" {
		return []string{only}
	}
	return append([]string(nil), cfg.Agents...)
}

var doctorSeverityRank = map[string]int{doctorError: 0, doctorWarning: 1, doctorInfo: 2}

// sortDoctorFindings puts the actionable ones first and keeps the order stable
// within a severity, so two runs on an unchanged machine print the same thing.
func sortDoctorFindings(findings []doctorFinding) {
	sort.SliceStable(findings, func(i, j int) bool {
		return doctorSeverityRank[findings[i].Severity] < doctorSeverityRank[findings[j].Severity]
	})
}

func printDoctorReport(r doctorReport) {
	for _, f := range r.Findings {
		line := fmt.Sprintf("%-7s [%s] %s", f.Severity, f.Check, f.Message)
		if f.Path != "" {
			line += " — " + escapeControl(f.Path)
		}
		fmt.Println(line)
		if f.Fix != "" {
			fmt.Printf("        fix: %s\n", f.Fix)
		}
	}
	if len(r.Findings) == 0 {
		fmt.Println("no findings")
		return
	}
	fmt.Printf("%d error(s), %d warning(s), %d informational\n", r.Errors, r.Warnings, r.Infos)
}

// ---------------------------------------------------------------- checks

// checkClientConfig: the file exists and parses, an agent is connected, and
// every connected provider is still installed on this machine.
func checkClientConfig(dir string, cfg *clientconfig.Config, loadErr error, only string) []doctorFinding {
	path := filepath.Join(dir, clientconfig.FileName)
	if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		// The file is there but cannot be used: `connect` refuses to replace it
		// (D1514), so the fix is to correct the named error, not to connect.
		return []doctorFinding{{
			Check: "client-config", Severity: doctorError, Path: path,
			Message: "the client configuration cannot be read: " + loadErr.Error(),
			Fix:     "fix it, or move " + path + " aside (it is never deleted for you)",
		}}
	}
	if loadErr != nil {
		return []doctorFinding{{
			Check: "client-config", Severity: doctorError, Path: path,
			Message: "no usable client configuration: " + loadErr.Error(),
			Fix:     "cartographer connect",
		}}
	}
	var out []doctorFinding
	if len(cfg.Agents) == 0 {
		out = append(out, doctorFinding{
			Check: "client-config", Severity: doctorWarning, Path: path,
			Message: "no agent is connected", Fix: "cartographer connect",
		})
	}
	installed := map[string]bool{}
	for _, a := range doctorDetectFn() {
		installed[string(a.Provider)] = a.Installed
	}
	for _, p := range doctorProviders(cfg, only) {
		if why := unregisteredReason(p); why != "" && !installed[p] {
			// A plugin's provider that is not registered (its plugin is invalid
			// for this version, not fetched or modified) is not "no longer
			// installed", and disconnect cannot resolve it (#2089): the plugin is
			// what to update or remove.
			out = append(out, doctorFinding{
				Check: "client-config", Severity: doctorWarning, Path: path,
				Message: fmt.Sprintf("provider %q is connected but not registered this run: %s", p, escapeControl(why)),
				Fix:     "cartographer plugin update <plugin>, or cartographer plugin remove <plugin>",
			})
			continue
		}
		if !installed[p] {
			out = append(out, doctorFinding{
				Check: "client-config", Severity: doctorWarning, Path: path,
				Message: fmt.Sprintf("provider %q is configured but no longer installed on this machine", p),
				Fix:     "cartographer disconnect " + p,
			})
		}
	}
	return out
}

// lockRecovery is the way out of a lockfile that cannot be read (#3064): every
// command that rebuilds one reads it first, so the file is moved aside, by the
// user, and the next sync writes a new one.
func lockRecovery(path string) string {
	return "move " + path + " aside, then run `cartographer sync`; a skill or an agent it then reports as not its own was installed from the KB: move or remove it and sync again"
}

// readLockError is the error of a command that stops on such a lockfile.
func readLockError(path string, err error) error {
	return fmt.Errorf("read lockfile: %w; %s", err, lockRecovery(path))
}

// checkLockfile: present, readable, and in the v2 format. ReadLockFile
// migrates a v1 file in memory, but the file itself stays v1 until something
// rewrites it — doctor is not that something.
func checkLockfile(dir string, providers []string, readErr error) []doctorFinding {
	path := lockFilePath(dir)
	if readErr != nil {
		return []doctorFinding{{
			Check: "lockfile", Severity: doctorError, Path: path,
			Message: "lockfile cannot be read: " + readErr.Error(),
			Fix:     lockRecovery(path),
		}}
	}
	format, err := provisioning.InspectLockFile(path)
	switch {
	case err != nil:
		return []doctorFinding{{
			Check: "lockfile", Severity: doctorError, Path: path,
			Message: "lockfile cannot be inspected: " + err.Error(),
			Fix:     lockRecovery(path),
		}}
	case format == provisioning.LockFileAbsent:
		if len(providers) == 0 {
			return nil
		}
		return []doctorFinding{{
			Check: "lockfile", Severity: doctorWarning, Path: path,
			Message: "no lockfile: nothing has been materialized for the connected providers",
			Fix:     "cartographer sync",
		}}
	case format == provisioning.LockFileV1:
		return []doctorFinding{{
			Check: "lockfile", Severity: doctorWarning, Path: path,
			Message: "lockfile is still in the v1 single-provider format",
			Fix:     "cartographer sync",
		}}
	}
	return nil
}

// checkDroppedLockEntries: a lockfile entry whose path leaves the client
// directory (#1824) or is misplaced is ignored on read; only this says so.
func checkDroppedLockEntries(dir string, providers []string, lf provisioning.LockFile) []doctorFinding {
	var out []doctorFinding
	for _, d := range lf.Dropped {
		if !slices.Contains(providers, d.Provider) {
			continue
		}
		out = append(out, doctorFinding{
			Check: "lockfile", Severity: doctorWarning, Path: lockFilePath(dir),
			Message: droppedEntryMessage(d),
			Fix:     "cartographer sync",
		})
	}
	return out
}

// checkManagedFiles: D139's on-disk verification, per provider, plus the
// orphan report of D178.
func checkManagedFiles(dir string, providers []string, lockFile provisioning.LockFile) []doctorFinding {
	var out []doctorFinding
	out = append(out, checkOrphanedFiles(dir, providers, lockFile)...)
	unknown := 0
	for _, p := range providers {
		lock := lockFile.ForProvider(p)
		baseDir := provisioning.LockBaseDir(lock, dir)
		for _, f := range provisioning.VerifyManaged(lock, configurator.Provider(p), baseDir) {
			full := filepath.Join(baseDir, f.Path)
			switch f.Reason {
			case provisioning.DriftUnknown:
				unknown++
			case provisioning.DriftForeign:
				// Information only: the file is the user's or the skill's own, sync
				// leaves it and verification does not count it as drift (#1502).
				out = append(out, doctorFinding{
					Check: "managed-files", Severity: doctorInfo, Path: full,
					Message: fmt.Sprintf("[%s] %s %q holds a file the lockfile does not own (%s)", p, escapeControl(f.Kind), escapeControl(f.Name), escapeControl(f.Detail)),
				})
			case provisioning.DriftError:
				out = append(out, doctorFinding{
					Check: "managed-files", Severity: doctorError, Path: full,
					Message: fmt.Sprintf("[%s] %s %q could not be verified: %s", p, escapeControl(f.Kind), escapeControl(f.Name), escapeControl(f.Detail)),
				})
			default:
				message := fmt.Sprintf("[%s] %s %q is %s on disk", p, escapeControl(f.Kind), escapeControl(f.Name), escapeControl(f.Reason))
				if f.Detail != "" {
					message += ": " + f.Detail
				}
				out = append(out, doctorFinding{
					Check: "managed-files", Severity: doctorError, Path: full,
					Message: message,
					Fix:     "cartographer sync",
				})
			}
		}
	}
	if unknown > 0 {
		// Reported once, in aggregate: these entries predate materialized
		// hashes, so nothing about them can be verified — and treating that as
		// drift would rewrite every artifact on every client at once.
		//
		// The fix is `reconnect`, not `sync`: an entry with no materialized
		// hash is DriftUnknown, which is deliberately not healable, and
		// ComputeDiff sees no change either, so a sync re-materializes only
		// the artifacts whose content actually changed and leaves the rest
		// exactly as they are. Only a rebuild rewrites all of them, and with
		// them their hashes.
		out = append(out, doctorFinding{
			Check: "managed-files", Severity: doctorInfo, Path: lockFilePath(dir),
			Message: fmt.Sprintf("%d managed artifact(s) recorded before content hashes existed cannot be verified", unknown),
			// The content is already on disk and the hash is computable without
			// refetching anything, so the proportionate remedy is to re-record
			// it — `reconnect` rewrites every managed artifact on every client,
			// three orders of magnitude more work than the problem (D157).
			Fix: "cartographer doctor --repair-hashes (rebuild everything only if you actually want to: cartographer reconnect)",
		})
	}
	return out
}

// checkMCPEntries: the Cartographer entries in each provider's native config
// match the KBs recorded in .cartographer.yaml. An entry for a KB no longer
// mounted keeps pointing an agent at something that is gone.
func checkMCPEntries(dir string, cfg *clientconfig.Config, fleet *serverFleet, providers []string) []doctorFinding {
	var entriesByProvider map[string][]mcpEntry
	var err error
	if fleet != nil {
		entriesByProvider, err = fleet.entries(providers)
	} else {
		entriesByProvider, err = entriesByProviderForKBs(cfg, providers, cfg.ServerName, cfg.ServerURL, cfg.KnownKBs, cfg.ServerRoutedPath)
	}
	if err != nil {
		return []doctorFinding{{
			Check: "mcp-entries", Severity: doctorError, Path: filepath.Join(dir, clientconfig.FileName),
			Message: "cannot derive the expected MCP entries: " + err.Error(),
			Fix:     "cartographer reconnect",
		}}
	}
	var out []doctorFinding
	for _, p := range providers {
		// Expected entries are per provider since D170: a provider bound to a
		// subset must not be reported as missing the rest.
		expected := map[string]bool{}
		for _, name := range entryNames(entriesByProvider[p]) {
			expected[name] = true
		}
		provider := configurator.Provider(p)
		d, ok := configurator.Lookup(provider)
		if !ok || skipsMCPEntry(p) {
			continue // a cli or none provider has no entry to check
		}
		if d.MCPConfigGlob != "" {
			// One file per installed version of the client: sync writes into each
			// existing match; there is no single file to read for a finding.
			continue
		}
		configPath := filepath.Join(dir, d.ConfigPath())
		fix := mcpEntriesFix(dir, configPath, p)
		if d.MCPFormat == configurator.FormatTOMLBlock {
			// sync refuses a block that is not exactly one begin then one end and
			// points here (#2450): name the file, and skip the missing-entry noise
			// the unreadable block would add. A KB-sourced server's own block
			// (`cartographer:mcp:<name>`) is checked the same way.
			blocks, _ := provisioning.CorruptedCodexMCPServerBlocks(configPath)
			for _, b := range blocks {
				out = append(out, corruptedMCPBlockFinding(p, configPath, "cartographer:mcp:"+b.Name, b.Lone && p == string(configurator.ProviderCodex)))
			}
			if cerr := blocktext.CheckFile(configPath, configurator.CodexMCPBlockBegin, configurator.CodexMCPBlockEnd); cerr != nil {
				data, _ := os.ReadFile(configPath)
				_, _, lone := blocktext.LoneMarker(string(data), configurator.CodexMCPBlockBegin, configurator.CodexMCPBlockEnd)
				out = append(out, corruptedMCPBlockFinding(p, configPath, "cartographer:mcp", lone && p == string(configurator.ProviderCodex)))
				continue
			}
		}
		declared, err := provisioning.MCPServerEntryNames(dir, provider)
		if err != nil {
			out = append(out, doctorFinding{
				Check: "mcp-entries", Severity: doctorError, Path: configPath,
				Message: fmt.Sprintf("[%s] MCP configuration cannot be read: %s", p, err),
				Fix:     fix,
			})
			continue
		}
		present := map[string]bool{}
		for _, name := range declared {
			// Only the names this client owns: everything else in that file is
			// someone else's MCP server and none of doctor's business.
			if _, ok := ownedMCPEntry(cfg, fleet, name); ok {
				present[name] = true
			}
		}
		named := func(entry string, f doctorFinding) doctorFinding {
			server, _ := ownedMCPEntry(cfg, fleet, entry)
			return doctorServer{label: escapeControl(server)}.named([]doctorFinding{f})[0]
		}
		for name := range present {
			if !expected[name] {
				out = append(out, named(name, doctorFinding{
					Check: "mcp-entries", Severity: doctorError, Path: configPath,
					Message: fmt.Sprintf("[%s] MCP entry %q is for a KB the server no longer mounts", p, name),
					Fix:     fix,
				}))
			}
		}
		for name := range expected {
			if !present[name] {
				out = append(out, named(name, doctorFinding{
					Check: "mcp-entries", Severity: doctorError, Path: configPath,
					Message: fmt.Sprintf("[%s] MCP entry %q is missing", p, name),
					Fix:     fix,
				}))
			}
		}
	}
	return out
}

// corruptedMCPBlockFinding is the mcp-entries finding for a Codex marker block
// (id is "cartographer:mcp" or "cartographer:mcp:<name>") that is not exactly
// one begin line then one end line. A lone marker line, the shape Codex's own
// rewrite leaves, is removed by the next sync (D2474):
// a warning that says so. Any other shape is refused by sync: an error with the
// hand fix.
func corruptedMCPBlockFinding(provider, configPath, id string, lone bool) doctorFinding {
	if lone {
		return doctorFinding{
			Check: "mcp-entries", Severity: doctorWarning, Path: configPath,
			Message: fmt.Sprintf("[%s] the %s marker block is down to one marker line (left by Codex's own config.toml rewrite)", provider, id),
			Fix:     "cartographer sync (it removes the lone line and writes the block again)",
		}
	}
	return doctorFinding{
		Check: "mcp-entries", Severity: doctorError, Path: configPath,
		Message: fmt.Sprintf("[%s] the %s marker block is corrupted (not exactly one begin line followed by one end line): sync leaves the file unchanged", provider, id),
		Fix: fmt.Sprintf("fix the markers by hand in %s: keep one \"# %s:begin\" line then one \"# %s:end\" line, then run cartographer reconnect",
			escapeControl(configPath), id, id),
	}
}

// symlinkOnPath returns the first component of path under base that the write
// guard refuses (a symlink or anything not a plain file or directory), "" when
// the path is clean.
func symlinkOnPath(base, path string) string {
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		if safewrite.IsUnsafe(path) {
			return path
		}
		return ""
	}
	cur := base
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		if safewrite.IsUnsafe(cur) {
			return cur
		}
	}
	return ""
}

// mcpEntriesFix is the fix of an mcp-entries finding. `cartographer reconnect`
// refuses a symlinked destination (D148) exactly as connect does, so when the
// config sits behind one the fix names the link instead of a command that
// cannot work (#1693), and names the opt-in as the alternative to replacing it
// (#1692).
func mcpEntriesFix(dir, configPath, provider string) string {
	if link := symlinkOnPath(dir, configPath); link != "" {
		return fmt.Sprintf("replace the symlink %s with a regular file or directory, or list it: %s (connect and reconnect refuse to write through an unlisted link), then run cartographer reconnect", escapeControl(link), symlinksAddCommand(provider, link))
	}
	return "cartographer reconnect"
}

// ownsMCPEntryName reports whether an MCP server entry belongs to this client:
// a name `disconnect` and `reconnect` would remove, which is exactly
// managedEntryNames for the persisted KB set. The wider "<server>-*" namespace
// claimed a user's own `cartographer-dev` and an orphaned per-KB entry, which
// no fix of ours clears: a permanent error with a Fix that does nothing.
func ownsMCPEntryName(serverName string, knownKBs []string, entry string) bool {
	return slices.Contains(managedEntryNames(serverName, knownKBs), entry)
}

// checkInstructionsBlock: exactly one well-formed managed block per provider
// that has instructions materialized. Two begin markers mean the block was
// appended twice and the agent reads it twice; an unterminated one means
// everything after it is inside the block for the next rewrite.
func checkInstructionsBlock(dir string, providers []string, lockFile provisioning.LockFile) []doctorFinding {
	var out []doctorFinding
	for _, p := range providers {
		provider := configurator.Provider(p)
		rel := provisioning.InstructionsFile(provider)
		if rel == "" {
			continue
		}
		lock := lockFile.ForProvider(p)
		managed := false
		for _, mf := range lock.Managed {
			if mf.Kind == "instructions" {
				managed = true
				break
			}
		}
		path := filepath.Join(provisioning.LockBaseDir(lock, dir), rel)
		begins, ends, err := provisioning.InstructionsBlockMarkers(path)
		if err != nil {
			out = append(out, doctorFinding{
				Check: "instructions", Severity: doctorError, Path: path,
				Message: fmt.Sprintf("[%s] instructions file cannot be read: %s", p, err),
				Fix:     "cartographer reconnect",
			})
			continue
		}
		switch {
		case managed && begins == 0:
			out = append(out, doctorFinding{
				Check: "instructions", Severity: doctorError, Path: path,
				Message: fmt.Sprintf("[%s] the managed instructions block is gone", p),
				Fix:     "cartographer sync",
			})
		case begins > 1 || ends > 1:
			out = append(out, doctorFinding{
				Check: "instructions", Severity: doctorError, Path: path,
				Message: fmt.Sprintf("[%s] the managed instructions block appears %d time(s)", p, max(begins, ends)),
				Fix:     "cartographer reconnect",
			})
		case begins == 1 && ends == 0:
			out = append(out, doctorFinding{
				Check: "instructions", Severity: doctorError, Path: path,
				Message: fmt.Sprintf("[%s] the managed instructions block is not terminated", p),
				Fix:     "cartographer reconnect",
			})
		case managed:
			// The block is well-formed. That says Cartographer wrote what it
			// meant to write; it does not say the provider reads that file
			// (D189). A file earlier in the provider's own precedence chain
			// replaces it, and then the operator is told the KB directives are
			// in force while the agent has never seen them.
			baseDir := provisioning.LockBaseDir(lock, dir)
			shadowing, shadowed, ok := configurator.ShadowedInstructions(provider, baseDir)
			if !ok {
				break
			}
			out = append(out, doctorFinding{
				Check: "instructions", Severity: doctorError,
				Path: filepath.Join(baseDir, shadowing),
				Message: fmt.Sprintf("[%s] %s takes precedence over %s and is not merged with it, so the managed instructions block never reaches the model",
					p, shadowing, shadowed),
				Fix: fmt.Sprintf("move your own content into a section of %s and let Cartographer own %s, or keep the override and scope Cartographer's instructions to a project instead",
					shadowing, shadowed),
			})
		}
	}
	return out
}

// checkHookRegistrations: one native registration per managed hook. The D99
// double-fire — a marker-less copy left outside the managed block by Codex's
// own rewrite — is the case this check exists for; `sync` already repairs it.
func checkHookRegistrations(dir string, providers []string, lockFile provisioning.LockFile) []doctorFinding {
	var out []doctorFinding
	for _, e := range provisioning.LeftHookEntries(provisioning.HookRecords(lockFile, dir), lockFile, dir, "") {
		if slices.Contains(providers, string(e.Provider)) {
			out = append(out, doctorFinding{
				Check: "hooks", Severity: doctorError, Path: e.File,
				Message: fmt.Sprintf("[%s] the entry of hook %q runs a script that is not there: %s", e.Provider, e.Name, escapeControl(e.Command)),
				Fix:     "cartographer sync",
			})
		}
	}
	for _, e := range provisioning.MissingHookScripts(lockFile, dir) {
		if slices.Contains(providers, string(e.Provider)) {
			out = append(out, doctorFinding{
				Check: "hooks", Severity: doctorWarning, Path: e.File,
				Message: fmt.Sprintf("[%s] an entry runs a script that is not there: %s", e.Provider, escapeControl(e.Command)),
				Fix:     "remove it by hand",
			})
		}
	}
	for _, proj := range lockFile.Projections() {
		p := proj.Provider
		if !slices.Contains(providers, p) {
			continue
		}
		provider := configurator.Provider(p)
		lock := lockFile.ForProjection(proj)
		scope := lock.ScopeOf()
		baseDir := provisioning.LockBaseDir(lock, dir)
		regFile := provisioning.HookRegistrationFileScoped(provider, scope)
		if regFile == "" {
			continue
		}
		path := filepath.Join(baseDir, regFile)
		for _, name := range managedHookNames(lock) {
			managed, stray, err := provisioning.HookRegistrationsScoped(baseDir, provider, scope, name)
			if err != nil {
				out = append(out, doctorFinding{
					Check: "hooks", Severity: doctorError, Path: path,
					Message: fmt.Sprintf("[%s] hook %q registration cannot be read: %s", p, name, err),
					Fix:     "cartographer sync",
				})
				continue
			}
			if stray > 0 {
				out = append(out, doctorFinding{
					Check: "hooks", Severity: doctorError, Path: path,
					Message: fmt.Sprintf("[%s] hook %q has %d registration(s) outside the managed block: it fires more than once", p, name, stray),
					Fix:     "cartographer sync",
				})
			}
			if managed > 1 {
				file, fix := path, "cartographer sync"
				if provider == configurator.ProviderClaudeCode && !proj.Global() {
					// A derived binding registers in the untracked settings file,
					// and never edits a tracked one.
					if n, err := provisioning.ClaudeSettingsHookEntries(baseDir, []string{name}); err == nil && n == 0 {
						file = filepath.Join(baseDir, filepath.FromSlash(provisioning.ClaudeLocalSettings))
					} else if tracked, terr := provisioning.TrackedPaths(baseDir); terr == nil && tracked[".claude/settings.json"] {
						fix = "cartographer sync; if the entries stay in the tracked .claude/settings.json, remove the extra ones by hand"
					}
				}
				out = append(out, doctorFinding{
					Check: "hooks", Severity: doctorError, Path: file,
					Message: fmt.Sprintf("[%s] hook %q is registered %d times", p, name, managed),
					Fix:     fix,
				})
			}
		}
	}
	return out
}

// installedOpenCodeMajor is indirected so tests state an installed version.
var installedOpenCodeMajor = provisioning.OpenCodeMajor

// unreadableOpenCodeVersionFinding is the D719 warning: the first managed hook
// plugin on disk tells which shape was written; none on disk, nothing at stake.
func unreadableOpenCodeVersionFinding(dir string, lock provisioning.Lock) []doctorFinding {
	baseDir := provisioning.LockBaseDir(lock, dir)
	for _, name := range managedHookNames(lock) {
		path := filepath.Join(baseDir, filepath.FromSlash(provisioning.OpenCodePluginRelPath(name, lock.ScopeOf())))
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		return []doctorFinding{{
			Check: "hooks", Severity: doctorWarning, Path: filepath.Dir(path),
			Message: fmt.Sprintf("[opencode] OpenCode version unreadable: hook plugins cannot be checked against the installed major (written for %d.x)", provisioning.OpenCodePluginShape(string(data))),
			Fix:     "put the opencode command on PATH (opencode --version), then cartographer sync",
		}}
	}
	return nil
}

// checkOpenCodePluginShape compares the OpenCode major installed with the
// plugin shape each generated hook plugin was written for (D359). OpenCode 2.x
// rejects a 1.x plugin at load ("failed to load plugin"), and the file on disk
// looks fine, so the on-disk verification cannot notice. An unknown version
// (client not on PATH) cannot be compared: one warning per provider says the
// shape was guessed (D719), but only when a managed hook plugin exists.
func checkOpenCodePluginShape(dir string, providers []string, lockFile provisioning.LockFile) []doctorFinding {
	var out []doctorFinding
	for _, p := range providers {
		if p != string(configurator.ProviderOpenCode) {
			continue
		}
		major := installedOpenCodeMajor()
		if major == 0 {
			out = append(out, unreadableOpenCodeVersionFinding(dir, lockFile.ForProvider(p))...)
			continue
		}
		supported := false
		if d, ok := configurator.Lookup(configurator.ProviderOpenCode); ok {
			for _, m := range d.HookPluginMajors {
				supported = supported || m == major
			}
		}
		lock := lockFile.ForProvider(p)
		baseDir := provisioning.LockBaseDir(lock, dir)
		for _, name := range managedHookNames(lock) {
			path := filepath.Join(baseDir, filepath.FromSlash(provisioning.OpenCodePluginRelPath(name, lock.ScopeOf())))
			data, err := os.ReadFile(path)
			if err != nil {
				continue // absent or unreadable: managed-files reports it
			}
			shape := provisioning.OpenCodePluginShape(string(data))
			switch {
			case !supported:
				out = append(out, doctorFinding{
					Check: "hooks", Severity: doctorWarning, Path: path,
					Message: fmt.Sprintf("[opencode] installed OpenCode %d.x has no known hook plugin shape: plugin %q may fail to load", major, name),
					Fix:     "update cartographer, then cartographer sync",
				})
			case shape != major:
				out = append(out, doctorFinding{
					Check: "hooks", Severity: doctorError, Path: path,
					Message: fmt.Sprintf("[opencode] hook plugin %q is written for OpenCode %d.x but %d.x is installed: OpenCode rejects it at load, the hook never runs", name, shape, major),
					Fix:     "cartographer sync",
				})
			}
		}
	}
	return out
}

// checkOrphanedFiles reports files sitting inside a managed artifact
// directory that no lock entry accounts for (D178).
//
// D178 stops NEW orphans at the source, but a file stranded by an earlier
// version is absent from every lock and therefore invisible to pruning, to
// ComputeDiff and to the on-disk verification above — while an agent keeps
// reading it, since it is still inside a live skill or hook directory.
//
// It only REPORTS. doctor must not delete a file it cannot prove Cartographer
// wrote: a user may legitimately have added one. Removal is the operator's
// decision, or happens at the next sync once the artifact owns the file again.
func checkOrphanedFiles(dir string, providers []string, lockFile provisioning.LockFile) []doctorFinding {
	var out []doctorFinding
	for _, p := range providers {
		lock := lockFile.ForProvider(p)
		baseDir := provisioning.LockBaseDir(lock, dir)

		// The managed directories, and everything the lock accounts for in
		// them. A single-file kind (agent, mcp) has no directory of its own
		// and cannot strand anything.
		known := make(map[string]bool, len(lock.Managed))
		dirs := map[string]string{}
		for _, mf := range lock.Managed {
			known[filepath.Clean(mf.Path)] = true
			if mf.Kind != "skill" && mf.Kind != "hook" {
				continue
			}
			d := filepath.Dir(filepath.Clean(mf.Path))
			if d == "." || d == string(filepath.Separator) {
				continue
			}
			dirs[d] = mf.Kind + " " + strconv.Quote(mf.Name)
		}

		for rel, owner := range dirs {
			entries, err := os.ReadDir(filepath.Join(baseDir, rel))
			if err != nil {
				// A missing directory is real drift, already reported by the
				// on-disk verification: not this check's business.
				continue
			}
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				path := filepath.Join(rel, e.Name())
				if known[path] {
					continue
				}
				out = append(out, doctorFinding{
					Check: "managed-files", Severity: doctorWarning, Path: filepath.Join(baseDir, path),
					Message: fmt.Sprintf("[%s] %s: %s is inside a managed directory but no lock entry accounts for it", p, owner, path),
					Fix:     "remove it if it is a leftover from an older sync; it is kept if you added it yourself",
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// managedHookNames returns the distinct hook names the lockfile records.
func managedHookNames(lock provisioning.Lock) []string {
	var names []string
	seen := map[string]bool{}
	for _, mf := range lock.Managed {
		if mf.Kind != "hook" || seen[mf.Name] {
			continue
		}
		seen[mf.Name] = true
		names = append(names, mf.Name)
	}
	sort.Strings(names)
	return names
}

// checkServer: reachability, then the two version comparisons. An unreachable
// server is one finding, not a failure — doctor must stay useful offline.
func checkServer(dir string, cfg *clientconfig.Config, providers []string, facts serverFacts, err error) []doctorFinding {
	addr, held := heldServer(cfg.ServerURL, facts, err)
	return checkServerAt(dir, cfg, providers, facts, err, addr, held)
}

// checkServerAt is checkServer with the heldServer verdict already taken, so
// runDoctor probes once and gates the later checks on the same answer.
func checkServerAt(dir string, cfg *clientconfig.Config, providers []string, facts serverFacts, err error, addr string, held service.ListenerState) []doctorFinding {
	configPath := filepath.Join(dir, clientconfig.FileName)
	if held == service.ListenerUnresponsive {
		return []doctorFinding{{
			Check: "server", Severity: doctorWarning, Path: configPath,
			Message: fmt.Sprintf("a program on %s accepted the connection but did not answer /health: it may not be a Cartographer server", addr),
			Fix:     "stop that program, or change the listen address/port in the server config (and servers[].url to match): cartographer service status",
		}}
	}
	if held == service.ListenerDenied {
		return []doctorFinding{{
			Check: "server", Severity: doctorWarning, Path: configPath,
			Message: "server not checked: " + service.DeniedMessage(addr),
			Fix:     "run doctor outside the sandbox, or allow network access to " + addr,
		}}
	}
	foreign := held == service.ListenerForeign
	// Something answers, but not like a Cartographer server (#1998): "unreachable"
	// would send the operator to a service that is not the problem.
	if foreign {
		return []doctorFinding{{
			Check: "server", Severity: doctorWarning, Path: configPath,
			Message: fmt.Sprintf("another program answers on %s: it is not a Cartographer server (its /health is not Cartographer's)", addr),
			Fix:     "stop that program, or change the listen address/port in the server config (and servers[].url to match): cartographer service status",
		}}
	}
	// Reached, but over the wrong scheme (#2463): neither "unreachable" nor a
	// service install is the fix.
	if client.IsPlainHTTP(err) {
		return []doctorFinding{{
			Check: "server", Severity: doctorWarning, Path: configPath,
			Message: fmt.Sprintf("server %s answered in plain HTTP: %s", cfg.ServerURL, err),
			Fix:     "cartographer connect again with the http:// server URL",
		}}
	}
	if err != nil {
		f := doctorFinding{
			Check: "server", Severity: doctorWarning, Path: configPath,
			Message: fmt.Sprintf("server %s is unreachable: %s", cfg.ServerURL, err),
			Fix:     "cartographer service status",
		}
		// The one configuration that cannot work rather than merely looking
		// unusual: the client points at this machine, nothing answers, and
		// there is no local service that ever could (D174). Sending the
		// operator to `service status` here would only report `installed:
		// false` — name the cause instead.
		if noLocalServiceFor(cfg.ServerURL) {
			f.Message = fmt.Sprintf("server %s is unreachable and no local cartographer service is installed to serve it", cfg.ServerURL)
			f.Fix = "cartographer service install, or point servers[].url at a running server"
		}
		// On Windows the server may be the one in a WSL distro (the marker):
		// `service status` is delegated there, and wsl.exe reaches it directly.
		if d := wslServerDistro(); d != "" && isLoopbackURL(cfg.ServerURL) {
			f.Message = fmt.Sprintf("server %s is unreachable; it runs in WSL distro %s: %s", cfg.ServerURL, d, err)
			f.Fix = fmt.Sprintf("cartographer service status (run in WSL), or wsl -d %s -- cartographer service status", d)
		}
		return []doctorFinding{f}
	}

	var out []doctorFinding
	if notice := serverChangeNotice(dir, providers, facts.Version); notice != "" {
		out = append(out, doctorFinding{
			Check: "server", Severity: doctorWarning, Path: lockFilePath(dir),
			Message: notice, Fix: "cartographer reconnect",
		})
	}
	if versionIsComparable(version) && versionIsComparable(facts.Version) && version != facts.Version {
		fix := "upgrade the client to match the server"
		if isLoopbackURL(cfg.ServerURL) {
			fix = "cartographer upgrade-repair"
		}
		out = append(out, doctorFinding{
			Check: "server", Severity: doctorWarning, Path: configPath,
			Message: fmt.Sprintf("version skew: client %s ≠ server %s", version, facts.Version),
			Fix:     fix,
		})
	}
	return out
}

// doctorProbeListener is service.ProbeListener behind a seam: the failed-read
// path of foreignServer dials the server address once more.
var doctorProbeListener = service.ProbeListener

// foreignServer reports whether the address of serverURL is held by a program
// that is not a Cartographer server, and which host:port that is. A /health
// that was read must carry the shape every other probe requires
// (client.IsServerHealth); one that could not be read is probed once more,
// over plain http on this machine only, because an unparsable 200 or a 404 is also a program
// answering. A transport failure is not foreign: nothing answers.
func foreignServer(serverURL string, facts serverFacts, err error) (string, bool) {
	addr, held := heldServer(serverURL, facts, err)
	return addr, heldByOther(held)
}

// heldByOther: the address is held by something that is not a Cartographer
// server, whether it answered (ListenerForeign) or accepted the connection and
// stayed silent (ListenerUnresponsive).
func heldByOther(st service.ListenerState) bool {
	return st == service.ListenerForeign || st == service.ListenerUnresponsive
}

// heldServer is foreignServer with what holds the address: ListenerForeign,
// ListenerUnresponsive, ListenerDenied (the probe was refused: nothing is known
// of the address, #2165), or ListenerNone for neither.
func heldServer(serverURL string, facts serverFacts, err error) (string, service.ListenerState) {
	u, uerr := client.ServerBase(serverURL)
	if uerr != nil {
		return "", service.ListenerNone
	}
	if err == nil {
		if facts.health != nil && !facts.health.IsServer() {
			return u.Host, service.ListenerForeign
		}
		return u.Host, service.ListenerNone
	}
	if u.Scheme != "http" || !isLoopbackURL(serverURL) {
		return "", service.ListenerNone // a proxy in front of a remote server may refuse /health
	}
	if p := u.Path; p != "" && p != "/" {
		return "", service.ListenerNone // behind a path prefix the root /health is not the server's
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "80")
	}
	switch st := doctorProbeListener(host, probeTimeout); st {
	case service.ListenerForeign, service.ListenerUnresponsive, service.ListenerDenied:
		return host, st
	}
	return host, service.ListenerNone
}

// noLocalServiceFor reports whether rawURL names this machine and no native
// service is installed to answer it.
//
// A local service installed while the client points at a REMOTE server is
// deliberately not a finding: that coexistence is normal (a local test server
// plus a shared one), and its one real consequence — `kb` commands acting on
// the wrong data dir — belongs to its own check.
func noLocalServiceFor(rawURL string) bool {
	if !isLoopbackURL(rawURL) {
		return false
	}
	if wslServerDistro() != "" {
		return false // the WSL server is this machine's local service
	}
	st, err := statusServiceFn()
	if err != nil {
		return false
	}
	return !st.Installed
}

// checkUnboundResidues: a managed file whose source KB is no longer bound to
// the provider holding it (D170). It survives a projection that predates an
// unbind, or a hand-edited lockfile, and nothing else reports it: the prune only
// removes what left the manifest, and after an unbind that provider's manifest
// is not even fetched for that KB.
//
// An empty Source is NOT a finding: every lockfile written before D170 has one,
// and unknown provenance is not wrong provenance. Reporting those would flag
// every existing machine on upgrade.
//
// A skill of a projected ancestor (descent: projected) is installed without a
// binding by design (docs/kb-inheritance.md): projected holds those sources and
// is nil when the server did not answer, so offline the skill is still reported.
func checkUnboundResidues(dir string, cfg *clientconfig.Config, providers []string, lockFile provisioning.LockFile, projected map[string]bool) []doctorFinding {
	var out []doctorFinding
	for _, p := range providers {
		bound, explicit := cfg.BoundKBs(p)
		allowed := make(map[string]bool, len(bound))
		for _, kb := range bound {
			allowed["kb:"+kb] = true
		}
		// A transversal KB is never bound, yet sync writes its instructions into
		// the user-level block (D2410): that entry is no residue. Its other
		// artifacts stay tied to a binding, so a skill of it still is.
		transversal := make(map[string]bool)
		for _, kb := range append(cfg.TransversalKBs(p), cfg.HeldTransversalKBs(p)...) {
			transversal["kb:"+kb] = true
		}
		lock := lockFile.ForProvider(p)
		baseDir := provisioning.LockBaseDir(lock, dir)
		reported := make(map[string]bool)
		for _, mf := range lock.Managed {
			if mf.Source == "" || mf.Source == "bundle" || allowed[mf.Source] {
				continue
			}
			if mf.Kind == "instructions" && transversal[mf.Source] {
				continue
			}
			if mf.Kind == "skill" && projected[mf.Source] {
				continue
			}
			key := mf.Kind + "\x00" + mf.Name
			if reported[key] {
				continue
			}
			if name := provisioning.PluginName(mf.Source); name != "" {
				// A plugin's file is a residue only once its entry is gone
				// from the config, whatever the KB bindings say.
				if _, configured := cfg.Plugins[name]; configured {
					continue
				}
				reported[key] = true
				out = append(out, doctorFinding{
					Check: "unbound-residue", Severity: doctorError, Path: filepath.Join(baseDir, mf.Path),
					Message: fmt.Sprintf("[%s] %s/%s comes from plugin %s, which is no longer installed", p, mf.Kind, mf.Name, name),
					Fix:     fmt.Sprintf("cartographer sync --client %s", p),
				})
				continue
			}
			if !explicit {
				// Bound to every known KB: a residue can only come from a KB
				// the server dropped, which checkMCPEntries already covers.
				continue
			}
			reported[key] = true
			out = append(out, doctorFinding{
				Check: "unbound-residue", Severity: doctorError, Path: filepath.Join(baseDir, mf.Path),
				Message: fmt.Sprintf("[%s] %s/%s comes from %s, which is not bound to this provider", p, escapeControl(mf.Kind), escapeControl(mf.Name), escapeControl(mf.Source)),
				Fix:     fmt.Sprintf("cartographer sync --client %s", p),
			})
		}
	}
	return out
}

// checkKBCollisions: two KBs bound to the same provider claiming one kind+name
// (D171). `sync` refuses outright when this happens, so finding it here is the
// difference between a diagnosis and a mystery — the sync error names the
// collision but a machine that has not synced since the binding changed shows
// no symptom at all.
//
// Silent when the server is unreachable: a missing signal is not evidence that
// nothing collides. Reported per provider, because two colliding KBs bound to
// different providers are not a conflict.
func checkKBCollisions(dir string, cfg *clientconfig.Config, providers []string, facts serverFacts) []doctorFinding {
	candidates, ok := doctorKBCandidates(cfg, providers, facts)
	if !ok {
		return nil
	}
	return kbCollisionFindings(dir, cfg, providers, candidates)
}

// doctorKBCandidates pulls the bound KBs' artifacts once for the checks that
// compare them (kb-collisions, workspace-shadow). ok is false when the server
// was not probed, or a pull failed: a missing signal is not evidence that
// nothing collides or shadows, so those checks stay silent.
func doctorKBCandidates(cfg *clientconfig.Config, providers []string, facts serverFacts) (candidateSet, bool) {
	if facts.health == nil {
		return candidateSet{}, false
	}
	union, _, _ := boundKBUnion(cfg, providers)
	var candidates candidateSet
	var failed []kbPullFailure
	var err error
	if len(cfg.ServerNames()) > 1 {
		candidates, failed, err = fetchCandidatesPartial(cfg, union)
	} else {
		candidates, failed, err = pullCandidatesPartial(cfg, facts.health, union)
	}
	if err != nil || len(failed) > 0 {
		return candidateSet{}, false
	}
	return candidates, true
}

// projectedSources names the sources ("kb:<name>") of the artifacts the
// candidates carry as projected ancestors' skills.
func projectedSources(cs candidateSet) map[string]bool {
	out := make(map[string]bool)
	for _, arts := range cs.Projected {
		for _, a := range arts {
			if a.Kind == "skill" {
				out[a.Source] = true
			}
		}
	}
	return out
}

func kbCollisionFindings(dir string, cfg *clientconfig.Config, providers []string, candidates candidateSet) []doctorFinding {
	configPath := filepath.Join(dir, clientconfig.FileName)
	var out []doctorFinding
	for _, p := range providers {
		bound, _ := cfg.BoundKBs(p)
		for _, c := range collisionsForProvider(dropUnmarkedInherited(dropKBArtifacts(cfg, candidates.forKBs(bound)), inheritedKBs(cfg, p)), bound, candidates.precedence()) {
			out = append(out, doctorFinding{
				Check: "kb-collisions", Severity: doctorError, Path: configPath,
				Message: fmt.Sprintf("%s: %s/%s is claimed by %s — sync refuses to run", p, escapeControl(c.Kind), escapeControl(c.Name), escapeControl(strings.Join(c.Sources, ", "))),
				Fix:     fmt.Sprintf("rename the artifact in all but one of those KBs, or cartographer client unbind %s <kb>", p),
			})
		}
	}
	return out
}

// checkCapabilities: a per-KB gate that is off changes what an agent can do, and
// nothing in the running system said so — a documented capability stayed unfound
// for a whole migration (D151). Silent when the server is unreachable or does
// not advertise capabilities: a missing signal is not evidence that everything is
// on.
func checkCapabilities(dir string, cfg *clientconfig.Config, facts serverFacts, err error) []doctorFinding {
	if err != nil {
		return nil
	}
	var out []doctorFinding
	var discovered []string
	for _, kbInfo := range facts.KBs {
		names := make([]string, 0, len(kbInfo.Capabilities))
		for name := range kbInfo.Capabilities {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			c := kbInfo.Capabilities[name]
			switch {
			case c.State == "disabled":
				// The setting lives in the server's config, not in this
				// directory's client file: no Path.
				out = append(out, doctorFinding{
					Check: "capability", Severity: doctorInfo,
					Message: fmt.Sprintf("KB %q has %s disabled", kbInfo.Name, name),
					Fix:     "set " + c.Setting + " for that KB in the server config",
				})
			case name == "mount" && c.State == "discovered":
				discovered = append(discovered, kbInfo.Name)
			}
		}
	}
	// One line for the documented default layout: a server with many KBs
	// would otherwise print one line each.
	if len(discovered) > 0 {
		shown := discovered
		if len(shown) > 5 {
			shown = shown[:5]
		}
		list := escapeControl(strings.Join(shown, ", "))
		if len(discovered) > len(shown) {
			list += fmt.Sprintf(", and %d more", len(discovered)-len(shown))
		}
		out = append(out, doctorFinding{
			Check: "capability", Severity: doctorInfo,
			Message: fmt.Sprintf("%d KB(s) were discovered under data:, so no kbs[] entry governs them; the policy of each is its own settings.yaml (%s)", len(discovered), list),
			Fix:     "add a kbs[] entry to the server config only to set a KB's remote, name or branch for this server",
		})
	}
	return out
}

// checkLineageExclude: an exclude list that names a KB the same binding binds is
// a contradiction. The KB stays bound (exclude removes only KBs that came by
// lineage); the entry is the mistake, and `workspace bind`, `client bind` and the provider
// setter refuse to write it and `kb rename` resolves it, so only a hand edit gets here.
func checkLineageExclude(dir string, cfg *clientconfig.Config) []doctorFinding {
	var out []doctorFinding
	report := func(where string, kbs, exclude []string) {
		bound := cfg.RunNames(kbs)
		for _, kb := range exclude {
			if containsString(bound, cfg.RunName(kb)) {
				out = append(out, doctorFinding{
					Check: "lineage-exclude", Severity: doctorWarning, Path: filepath.Join(dir, clientconfig.FileName),
					Message: fmt.Sprintf("%s binds KB %q and also lists it in exclude: the KB stays bound", escapeControl(where), escapeControl(kb)),
					Fix:     fmt.Sprintf("remove %q from kbs or from exclude of %s", escapeControl(kb), escapeControl(where)),
				})
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(cfg.Clients)) {
		b := cfg.Clients[p]
		if b.Explicit() {
			report("providers."+p, b.KBs, b.Exclude)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(cfg.Workspaces)) {
		for _, w := range cfg.Workspaces[p] {
			report("providers."+p+".workspaces "+w.Path, w.KBs, w.Exclude)
		}
	}
	return out
}

// checkSkippedKBs: a KB the server was told to serve and could not mount is
// served by nobody, and the other KBs hide it (#1963).
func checkSkippedKBs(dir string, facts serverFacts, err error) []doctorFinding {
	if err != nil || facts.health == nil {
		return nil
	}
	var out []doctorFinding
	for _, k := range facts.health.SkippedKBs {
		fix := "fix the KB's kbs[] entry (path or remote) in the server config, then restart the server"
		switch {
		case strings.HasPrefix(k.Reason, kb.SettingsFile+":"):
			fix = "fix the KB's " + kb.SettingsFile + ", then restart the server"
		case k.Reason == reservedNameReason:
			fix = "rename the KB, then restart the server"
		}
		out = append(out, doctorFinding{
			Check: "kb-not-mounted", Severity: doctorWarning, Path: filepath.Join(dir, clientconfig.FileName),
			Message: fmt.Sprintf("KB %q is not mounted on the server: %s", escapeControl(k.Name), escapeControl(k.Reason)),
			Fix:     fix,
		})
	}
	return out
}

// checkSymlinkedDestinations: a managed destination that is a symlink makes
// provisioning write wherever it points — into an unrelated git repository, in
// the case that produced D148. Apply refuses such an artifact, but only on a run
// where it is in the diff, so the condition is otherwise invisible. Answerable
// with no server, like the rest of doctor.
func checkSymlinkedDestinations(dir string, providers []string) []doctorFinding {
	var out []doctorFinding
	for _, p := range providers {
		out = append(out, symlinkedDestinationFindings(p, dir, provisioning.ManagedDestinationRoots(configurator.Provider(p), dir))...)
	}
	return out
}

// symlinksAddCommand is the command that lists link under provider's
// providers.<provider>.allow_symlinks, quoted for the shell.
func symlinksAddCommand(provider, link string) string {
	return escapeControl("cartographer client symlinks " + provider + " --add " + shellQuote(link))
}

// symlinkedDestinationFindings reports each of roots (the managed destinations
// of provider, global or under a workspace) that is a symlink: a warning when
// the guard refuses it, info when it is listed and the guard accepts the whole
// path under base (an unlisted link above it still refuses: every hop must be
// listed). A root that does not exist is not a finding.
func symlinkedDestinationFindings(provider, base string, roots []string) []doctorFinding {
	var out []doctorFinding
	for _, path := range roots {
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, readErr := os.Readlink(path)
		if readErr != nil {
			target = "(unreadable)"
		}
		// The writer's own decision: the first component it refuses, "" when none.
		blocker := symlinkOnPath(base, path)
		if blocker == "" && len(safewrite.FollowedLinks(base, path)) > 0 {
			out = append(out, doctorFinding{
				Check: "symlink", Severity: doctorInfo, Path: path,
				Message: fmt.Sprintf("[%s] %q is a symlink followed (listed in providers.%s.allow_symlinks) -> %q", provider, escapeControl(path), provider, escapeControl(target)),
			})
			continue
		}
		if blocker == "" {
			blocker = path
		}
		fix := "replace the symlink " + escapeControl(blocker) + " with the real directory or file, or: " + symlinksAddCommand(provider, blocker)
		if tracked, linkTracked, ok := trackedLinkTarget(path); ok {
			// Listing the link would make Apply write through it (#1897).
			fix = "replace the symlink " + escapeControl(blocker) + " with a real file first: its target " + escapeControl(tracked) +
				" is tracked by git, so listing the link (" + symlinksAddCommand(provider, blocker) +
				") would make the instructions block land in the tracked " + escapeControl(tracked) + ", shared with everyone who clones the repository"
			if linkTracked {
				fix += "; the link itself is tracked, so replacing it changes the repository"
			}
		}
		out = append(out, doctorFinding{
			Check: "symlink", Severity: doctorWarning, Path: path,
			Message: fmt.Sprintf("[%s] %q is a symlink: provisioning writes would land in %q, so Cartographer refuses them", provider, escapeControl(path), escapeControl(target)),
			Fix:     fix,
		})
	}
	return out
}

// trackedLinkTarget returns the file a symlink at path finally resolves to when
// it is a regular file that git tracks in its own repository, and whether the
// link itself is tracked too: replacing a tracked link with a file is a type
// change in the repository. A directory link (a skills folder) is not what an
// instructions block lands in, and a file git does not track, or no repository
// at all, is not a finding.
func trackedLinkTarget(path string) (target string, linkTracked, ok bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false, false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", false, false
	}
	name := filepath.Base(resolved)
	tracked, err := gitx.TrackedPaths(filepath.Dir(resolved), name)
	if err != nil || !tracked[name] {
		return "", false, false
	}
	linkName := filepath.Base(path)
	if own, err := gitx.TrackedPaths(filepath.Dir(path), linkName); err == nil {
		linkTracked = own[linkName]
	}
	return resolved, linkTracked, true
}

// checkTriggerCoverage: a provider with no session hook, or one that fires only
// in some sessions (D300), syncs only when a human remembers to, unless the
// scheduled trigger is installed (D140). Shares its
// predicate with ensureSyncTimer (connect.go) so the two cannot disagree. A
// timer the operator uninstalled on purpose (D325) is info, not a warning.
func checkTriggerCoverage(dir string, providers []string) []doctorFinding {
	hookless, st := providersNeedingSyncTimer(providers)
	if len(hookless) == 0 {
		return nil
	}
	path := st.Path
	if path == "" {
		path = filepath.Join(dir, clientconfig.FileName)
	}
	if cfg, err := clientconfig.Load(dir); err == nil && cfg.SyncTimerOptOut {
		return []doctorFinding{{
			Check: "trigger", Severity: doctorInfo, Path: path,
			Message: fmt.Sprintf("%s, and the sync timer was explicitly uninstalled: it syncs only on demand", describeHookless(hookless)),
			Fix:     "cartographer service sync-timer install",
		}}
	}
	return []doctorFinding{{
		Check: "trigger", Severity: doctorWarning, Path: path,
		Message: fmt.Sprintf("%s, and the scheduled trigger is not installed: it syncs only on demand", describeHookless(hookless)),
		Fix:     "cartographer service sync-timer install",
	}}
}

// checkUpdateAvailable reports a newer release as context (D254): info
// severity, so it never changes doctor's exit code. Cache only, like status.
func checkUpdateAvailable() []doctorFinding {
	res, ch := cachedUpdate()
	if !res.Available {
		return nil
	}
	fix := ch.UpgradeCommand(res.Latest)
	if fix == "" {
		fix = "see " + updatecheck.ReleasesURL
	}
	return []doctorFinding{{
		Check: "update_available", Severity: doctorInfo,
		Message: fmt.Sprintf("Cartographer %s is available (installed %s, %s release, %s channel)", res.Latest, res.Current, res.Kind, ch),
		Fix:     fix,
	}}
}

// legacySteeringPatterns are the superseded-topology forms an operator's own
// steering text may still carry (D320). Sync never rewrites text outside its
// managed blocks, so only doctor can point at them. A list so a later topology
// change adds a row instead of a check.
var legacySteeringPatterns = []struct {
	re    *regexp.Regexp
	check string
	// keep filters a regexp match: false drops it.
	keep func(match []string) bool
	fix  func(match []string) string
}{
	{
		// "<prefix>__<tool>": the D102 per-KB tool prefix, removed by D288.
		// The tool part has the bare-name shape (lowercase words joined by
		// "_"), which keeps dunder identifiers such as __init__ out.
		re:    regexp.MustCompile(`\b([a-z][a-z0-9_]*[a-z0-9])__([a-z]+(?:_[a-z]+)*)\b`),
		check: "legacy_steering_pattern",
		// The tool part must be a real Cartographer tool, and the prefix a
		// D102 one: those never contain "__" (SanitizeToolPrefix collapses
		// underscores) and are never "mcp", so Claude Code's own
		// mcp__<server>__<tool> names are not a legacy form.
		keep: func(m []string) bool {
			return mcpserver.IsToolName(m[2]) && m[1] != "mcp" && !strings.Contains(m[1], "__")
		},
		fix: func(m []string) string {
			return fmt.Sprintf("replace %s with the unprefixed tool %s (pass kb: \"<name>\" where the tool takes a kb argument, D288)", m[0], m[2])
		},
	},
}

// checkSteeringPatterns scans each provider's instructions file — and, for a
// provider whose Cartographer file is a dedicated one in a steering directory
// (Kiro), the operator's sibling files there — for legacySteeringPatterns,
// outside the managed blocks only. Read-only, like every doctor check (D143).
func checkSteeringPatterns(dir string, providers []string) []doctorFinding {
	lockFile, _ := provisioning.ReadLockFile(lockFilePath(dir))
	var out []doctorFinding
	for _, p := range providers {
		rel := provisioning.InstructionsFile(configurator.Provider(p))
		if rel == "" {
			continue
		}
		base := provisioning.LockBaseDir(lockFile.ForProvider(p), dir)
		path := filepath.Join(base, rel)
		paths := []string{path}
		if filepath.Base(path) == "cartographer.md" {
			siblings, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.md"))
			sort.Strings(siblings)
			for _, sib := range siblings {
				if sib != path {
					paths = append(paths, sib)
				}
			}
		}
		for _, file := range paths {
			text, err := provisioning.UnmanagedInstructionsText(file)
			if err != nil || text == "" {
				continue
			}
			for _, pat := range legacySteeringPatterns {
				seen := map[string]bool{}
				for _, m := range pat.re.FindAllStringSubmatch(text, -1) {
					if seen[m[0]] || !pat.keep(m) {
						continue
					}
					seen[m[0]] = true
					out = append(out, doctorFinding{
						Check: pat.check, Severity: doctorWarning, Path: file,
						Message: fmt.Sprintf("[%s] %s names %s, a form from a superseded topology: sync does not rewrite your own text outside the managed block", p, file, m[0]),
						Fix:     pat.fix(m),
					})
				}
			}
		}
	}
	return out
}

// checkPushLag: commits that stay unpushed pile up in the server's clone and
// only an agent sees the warning on its writes; the remote and the local KB
// diverge for days. /health carries a KB's push state once the push failed or
// commits waited past a few minutes. Silent when the server is unreachable or
// predates the field.
func checkPushLag(dir string, facts serverFacts, err error) []doctorFinding {
	if err != nil {
		return nil
	}
	configPath := filepath.Join(dir, clientconfig.FileName)
	var out []doctorFinding
	for _, kbInfo := range facts.KBs {
		if kbInfo.Push == nil {
			continue
		}
		out = append(out, doctorFinding{
			Check: "push-lag", Severity: doctorWarning, Path: configPath,
			Message: fmt.Sprintf("KB %q: %s", escapeControl(kbInfo.Name), escapeControl(kbInfo.Push.Line())),
			Fix:     "the changes are committed and safe in the server's clone; fix the remote or the credentials it pushes with, the server retries by itself",
		})
	}
	return out
}

// checkServerCAExpiry reports a server.ca_file whose certificates have expired:
// the key and the file are named, since an expired root fails every https:// request.
func checkServerCAExpiry(cfg *clientconfig.Config, now time.Time) []doctorFinding {
	path, err := cfg.CAFile()
	if err != nil || path == "" {
		return nil
	}
	pemData, err := os.ReadFile(path)
	if err != nil {
		return nil // Load already refused an unreadable file, naming the key
	}
	var latest time.Time
	for block, rest := pem.Decode(pemData); block != nil; block, rest = pem.Decode(rest) {
		if c, perr := x509.ParseCertificate(block.Bytes); perr == nil && c.NotAfter.After(latest) {
			latest = c.NotAfter
		}
	}
	if latest.IsZero() || latest.After(now) {
		return nil
	}
	return []doctorFinding{{
		Check: "server", Severity: doctorWarning, Path: path,
		Message: fmt.Sprintf("servers[].ca_file %s: every certificate expired on %s", path, latest.Format("2006-01-02")),
		Fix:     "replace the file with the current CA certificate, or remove servers[].ca_file",
	}}
}
