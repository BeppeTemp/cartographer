package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/service"
)

const statusHealthTimeout = 5 * time.Second

// Indirection keeps cmdStatus's version report independently testable without
// a network connection or a real launchd/systemd service.
var (
	statusHealthFn = func(cfg *clientconfig.Config) (*client.Health, error) {
		return client.New(cfg.ServerURL, resolveToken(cfg)).WithInsecureHTTP(cfg.InsecureHTTPAllowed()).Health(statusHealthTimeout)
	}
	// statusManifestsFn builds the per-projection manifests sync applies (D193),
	// with the `relations` of the same pulls.
	statusManifestsFn = manifestsWithRelations
	statusServiceFn   = func() (service.Status, error) { return service.NewManager().Status("") }
)

// cmdStatus reports the sync status of every connected provider against the
// configured server: in-sync or drift, with added/updated/removed detail.
// Exit codes: 0 in-sync, 1 drift, 2 error (missing config, unreachable server, ...).
func cmdStatus(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprintln(os.Stdout, "Usage: cartographer status [--output table|json]")
		return 0
	}
	output, remaining, err := outputFlag(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if len(remaining) != 0 {
		if strings.HasPrefix(remaining[0], "-") {
			// `status --json` is a guess from other tools: say the flag it has (#2242).
			fmt.Fprintf(os.Stderr, "Error: unknown flag %q: the format is chosen with --output json\n", escapeControl(remaining[0]))
		}
		fmt.Fprintln(os.Stderr, "Usage: cartographer status [--output table|json]")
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
	handleUnsupportedProviders(os.Stderr, dir, cfg, false, nil)
	if len(cfg.Agents) == 0 {
		empty := emptySnapshot()
		empty.Plugins = snapshotPlugins(cfg)
		return renderStatus(output, empty, 0)
	}
	s := snapshotForConfig(dir, cfg, true)
	s.UnresolvedPlaceholders = snapshotUnresolvedPlaceholders(dir)
	code := 0
	if s.State == "drift" {
		code = 1
	}
	if s.State == "unavailable" || s.State == "error" {
		code = 2
	}
	code = renderStatus(output, s, code)
	if output != "json" && isLoopbackURL(cfg.ServerURL) && !cfg.Auth {
		ensureLocalGitIdentity(os.Stdout, "", false)
	}
	return code
}

// printServerLines writes what `status` and the bare `cartographer` screen both
// say about the server: the header or the error that replaces it, the version
// skew, the available updates and the configuration drift against the server.
// errw receives the cause lines of a failure that happened after the server
// answered.
func printServerLines(w, errw io.Writer, s statusSnapshot) {
	if len(s.Servers) > 0 {
		printServerBlocks(w, errw, s)
		return
	}
	if s.Error != nil && s.Error.Code == startingStatusCode {
		fmt.Fprintln(w, s.Error.Message)
	} else if s.Reachable {
		fmt.Fprintf(w, "client %s — server %s (%s)\n", s.Client, s.Server, s.ServerURL)
	} else if s.Error != nil {
		fmt.Fprintln(w, s.Error.Message)
	}
	// The server answered but a later step failed (the manifest pull, the local
	// sync state): the header above says "reachable", so the reason is said here,
	// on stderr, whatever the exit code that follows.
	if s.Reachable && s.Error != nil && s.Error.Code != startingStatusCode {
		fmt.Fprintln(errw, s.Error.Message)
		if s.Error.Cause != "" && !strings.Contains(s.Error.Message, s.Error.Cause) {
			fmt.Fprintln(errw, "  cause:", s.Error.Cause)
		}
	}
	if s.State == "version_skew" || s.BuildSkew {
		if s.BuildSkew {
			fmt.Fprintf(w, "build skew: the local service runs another build of %s than this binary\n", s.Server)
		} else {
			fmt.Fprintf(w, "version skew: client %s ≠ server %s\n", s.Client, s.Server)
		}
		if s.Service != nil && s.Service.Installed {
			fmt.Fprintln(w, "local service may still run the old binary — run: cartographer upgrade-repair")
		}
	}
	// D254: informational, like the skew above — neither changes the exit code.
	if u := s.Update; u != nil {
		line := fmt.Sprintf("update available: %s (installed %s)", u.Latest, s.Client)
		if u.Command != "" {
			line += " — " + u.Command
		}
		fmt.Fprintln(w, line)
	}
	if s.ServerLatest != "" {
		fmt.Fprintf(w, "server update available: %s (server %s) — for the server's operator\n", s.ServerLatest, s.Server)
	}
	for _, k := range s.SkippedKBs {
		fmt.Fprintf(w, "KB not mounted: %s — %s\n", escapeControl(k.Name), escapeControl(k.Reason))
	}
	// The server this client's state was materialized against, when it is not
	// the one answering now (D142): inspectable without running a sync.
	if changed := snapshotMaterializedVersions(s); len(changed) > 0 {
		fmt.Fprintf(w, "configured against server %s — now %s: run `cartographer reconnect` to rebuild the client configuration\n",
			strings.Join(changed, ", "), s.Server)
	}
	// D187/D288: a topology switch (per-KB entries to the single routed one)
	// is healed by the next sync, which rewrites the entries to the live shape;
	// status only reports it, it never writes.
	if s.Reachable && s.MountMode != s.ConfiguredMountMode {
		fmt.Fprintf(w, "mount mode changed: configured %s, server now serves %s — run `cartographer sync` to rewrite the MCP entries\n",
			mountModeLabel(s.ConfiguredMountMode), mountModeLabel(s.MountMode))
	}
	for _, line := range s.PushLag {
		fmt.Fprintln(w, line)
	}
	for _, line := range s.SurveyorFailing {
		fmt.Fprintln(w, line)
	}
}

// printServerBlocks is printServerLines with two servers or more: one block per
// server, then what concerns the client as a whole.
func printServerBlocks(w, errw io.Writer, s statusSnapshot) {
	fmt.Fprintf(w, "client %s\n", s.Client)
	for _, srv := range s.Servers {
		version := ""
		if srv.Version != "" {
			version = " (" + srv.Version + ")"
		}
		fmt.Fprintf(w, "server %s: %s%s\n", escapeControl(srv.Name), escapeControl(srv.URL), version)
		kbs := "none"
		if len(srv.KBs) > 0 {
			kbs = escapeControl(strings.Join(srv.KBs, ", "))
		}
		fmt.Fprintf(w, "  kbs %s\n", kbs)
		if e := srv.Error; e != nil {
			fmt.Fprintf(w, "  %s: its KBs are held as they were\n", escapeControl(e.Message))
			continue
		}
		fmt.Fprintf(w, "  mount mode: %s\n", mountModeLabel(srv.MountMode))
		if srv.MountMode != srv.ConfiguredMountMode {
			fmt.Fprintf(w, "  mount mode changed: configured %s — run `cartographer sync` to rewrite the MCP entries\n", mountModeLabel(srv.ConfiguredMountMode))
		}
		if srv.Version != "" && s.Client != "dev" && srv.Version != "dev" && srv.Version != s.Client {
			fmt.Fprintf(w, "  version skew: client %s ≠ server %s\n", s.Client, srv.Version)
		}
		if srv.ServerLatest != "" {
			fmt.Fprintf(w, "  server update available: %s — for the server's operator\n", escapeControl(srv.ServerLatest))
		}
		for _, k := range srv.SkippedKBs {
			fmt.Fprintf(w, "  KB not mounted: %s — %s\n", escapeControl(k.Name), escapeControl(k.Reason))
		}
		for _, line := range srv.PushLag {
			fmt.Fprintln(w, "  "+line)
		}
		for _, line := range srv.SurveyorFailing {
			fmt.Fprintln(w, "  "+line)
		}
	}
	// A failure past the servers' own answers (the lockfile, a pull).
	if s.Error != nil && s.Reachable {
		fmt.Fprintln(errw, s.Error.Message)
	}
	if s.BuildSkew {
		fmt.Fprintln(w, "build skew: the local service runs another build than this binary")
	}
	if u := s.Update; u != nil {
		line := fmt.Sprintf("update available: %s (installed %s)", u.Latest, s.Client)
		if u.Command != "" {
			line += " — " + u.Command
		}
		fmt.Fprintln(w, line)
	}
	if changed := snapshotMaterializedVersions(s); len(changed) > 0 {
		fmt.Fprintf(w, "configured against server %s — now %s: run `cartographer reconnect` to rebuild the client configuration\n",
			strings.Join(changed, ", "), s.Server)
	}
}

// printResolverNoteLines prints the skipped and degraded notes of a provider
// exactly as sync does (AC-secrets-run-20): a skip is not drift.
func printResolverNoteLines(w io.Writer, p providerStatus) {
	for _, n := range p.Notes {
		printResolverNotes(w, n.Label, n.Degraded, n.Skipped, "degraded", "skipped")
	}
}

// printRefusedLines names each artifact the client refuses (#2540): neither
// drift nor a `+` line, since a sync cannot apply it.
func printRefusedLines(p providerStatus) {
	for _, r := range p.Refused {
		fmt.Printf("  refused %s/%s [%s]: %s; %s\n", escapeControl(r.Kind), escapeControl(r.Name), escapeControl(r.Source), r.Reason, r.Remedy)
	}
}

func renderStatus(output string, s statusSnapshot, code int) int {
	if output == "json" {
		_ = json.NewEncoder(os.Stdout).Encode(s)
		return code
	}
	if s.State == "not_configured" {
		fmt.Println("no agent connected (run `cartographer connect`)")
		printPluginSection(os.Stdout, s)
		return code
	}
	printServerLines(os.Stdout, os.Stderr, s)
	if line := lastChangeLine(s.LastChange); line != "" {
		fmt.Println(line)
	}
	if s.notReceived != "" {
		fmt.Println(s.notReceived)
	}
	for _, a := range s.NewTreeKBs {
		fmt.Println(a.line())
	}
	printPendingDerivedStatus(os.Stdout, s.PendingDerived)
	// One block for the approvals every provider waits for; the provider lists
	// below keep a count and every other line.
	pendingList := pendingApprovals(s.Providers)
	printPendingApprovals(os.Stdout, pendingList)
	reported := reportedMCPOf(pendingList)
	for _, p := range s.Providers {
		if p.Skipped != "" {
			fmt.Printf("[%s] skipped: %s\n", escapeControl(p.Name), escapeControl(p.Skipped))
			continue
		}
		if !p.Connected {
			continue
		}
		if p.State == "in_sync" {
			fmt.Printf("[%s] in-sync (revision %s)\n", escapeControl(p.Name), escapeControl(p.Revision))
			printBindingLine(p)
			printWorkspaceLines(p.Workspaces)
			if p.Kinds != "" {
				fmt.Printf("  %s\n", escapeControl(p.Kinds))
			}
			printShadowedInstructionsLine(p)
			printPromptFileLines(p)
			printInstructionsSizeLines(p)
			printMCPNotReceivedLines(p, reported)
			printRefusedLines(p)
			printResolverNoteLines(os.Stdout, p)
			continue
		}
		if p.State != "drift" {
			fmt.Printf("[%s] %s\n", p.Name, strings.ReplaceAll(p.State, "_", "-"))
			continue
		}
		fmt.Printf("[%s] %s\n", p.Name, driftHeader(p))
		if p.Problem != "" {
			fmt.Printf("  cannot sync: %s\n", p.Problem)
		}
		for _, r := range p.DriftReason {
			fmt.Printf("  out of sync, nothing itemized: %s (run `cartographer sync`)\n", escapeControl(r))
		}
		for _, pp := range p.PendingPrune {
			fmt.Printf("  prune pending in %s: %s (run `cartographer sync`)\n", escapeControl(pp.Workspace), escapeControl(pp.Reason))
		}
		if p.Problem == "" && len(p.DriftReason) == 0 && len(p.PendingPrune) == 0 && len(p.Diverged)+len(p.Added)+len(p.Updated)+len(p.Removed) == 0 {
			fmt.Println("  no itemized difference: run `cartographer sync`; if it stays, report `status --output json`")
		}
		printBindingLine(p)
		printWorkspaceLines(p.Workspaces)
		if p.Kinds != "" {
			fmt.Printf("  %s\n", escapeControl(p.Kinds))
		}
		printShadowedInstructionsLine(p)
		printPromptFileLines(p)
		printInstructionsSizeLines(p)
		printMCPNotReceivedLines(p, reported)
		printRefusedLines(p)
		printResolverNoteLines(os.Stdout, p)
		for _, d := range p.Diverged {
			fmt.Printf("  diverged on disk (%s): %s/%s at %s\n", escapeControl(d.Trust), escapeControl(d.Kind), escapeControl(d.Name), escapeControl(d.Path))
			if d.Detail != "" {
				fmt.Printf("    %s\n", d.Detail)
			}
		}
		for _, a := range p.Added {
			trust := statusArtifactTrust(a)
			if waitsForApproval(trust) {
				continue // named once in the pending approval block above
			}
			fmt.Printf("  + %s/%s [%s] trust=%s\n", escapeControl(a.Kind), escapeControl(a.Name), escapeControl(a.Source), trust)
			if a.Reach == "needs_network" {
				fmt.Printf("    needs %s: unreachable now\n", escapeControl(a.Needs))
			}
			if a.Kind == "hook" && len(a.ResolutionChanges) == 0 {
				printHookRegistrationHint(p.Name, a, "new hook")
			}
		}
		for _, a := range p.Updated {
			trust := statusArtifactTrust(a)
			if waitsForApproval(trust) {
				continue
			}
			fmt.Printf("  ~ %s/%s [%s] trust=%s\n", escapeControl(a.Kind), escapeControl(a.Name), escapeControl(a.Source), trust)
			if a.Reach == "needs_network" {
				fmt.Printf("    needs %s: unreachable now\n", escapeControl(a.Needs))
			}
			if a.Kind == "hook" && len(a.ResolutionChanges) == 0 {
				printHookRegistrationHint(p.Name, a, "hook updated")
			}
		}
		for _, a := range p.Removed {
			fmt.Printf("  - %s/%s (%s)\n", escapeControl(a.Kind), escapeControl(a.Name), escapeControl(a.Path))
		}
		if n := pendingCount(p); n > 0 {
			fmt.Printf("  %d approval(s) pending, see above\n", n)
		}
	}

	printPluginSection(os.Stdout, s)

	// #1775: informational — the artifact is not in the catalogue, so the
	// counts above do not miss it.
	for _, is := range s.Issues {
		fmt.Printf("not in the catalogue: %s\n", escapeControl(is))
	}
	// An artifact that is in the catalogue and not shown as held, with a problem
	// in its content: never "not in the catalogue".
	for _, w := range s.CatalogueWarnings {
		fmt.Printf("in the catalogue, with a problem: %s\n", escapeControl(w))
	}

	// D262: informational, never a drift — the sync left the keys verbatim.
	if n := len(s.UnresolvedPlaceholders); n > 0 {
		fmt.Printf("%d placeholder(s) unresolved — run `cartographer paths`\n", n)
	}

	// D140: a connected provider with no session hook syncs only on demand.
	// Once per invocation, not once per provider.
	var connected []string
	anyConnected := false
	for _, p := range s.Providers {
		anyConnected = anyConnected || p.Connected
		// D320: a SessionHookLimit connect already showed is not repeated
		// here; doctor still reports it. A provider with no hook at all is
		// always named.
		if p.Connected && !(p.HookLimitAcked && provisioning.SessionHookLimit(configurator.Provider(p.Name)) != "") {
			connected = append(connected, p.Name)
		}
	}
	printSyncTimerHint(connected)
	printTrayHint(anyConnected)
	printTrayNotRunning()

	return code
}

// driftHeader is the first line of a drifting provider: the revisions when they
// differ, and otherwise what the state is. A provider sync cannot even project
// has no revision to show, and one whose manifest and lock agree is out of sync
// for a reason that is not the catalogue (#2199).
func driftHeader(p providerStatus) string {
	switch {
	case p.Revision == "" && p.LockRevision == "":
		if p.Problem != "" {
			return "drift (sync cannot project this provider)"
		}
		return "drift"
	case p.Revision == p.LockRevision:
		why := "the files on this machine differ from the lock"
		held := false
		for _, a := range append(append([]statusArtifact{}, p.Added...), p.Updated...) {
			if t := statusArtifactTrust(a); t == "needs_approval" || t == "approval_stale" || a.HeldReason != "" {
				held = true
			}
		}
		switch {
		case held:
			why = "approval pending"
		case len(p.Diverged) > 0:
			why = "diverged on disk"
		case len(p.PendingPrune) > 0:
			why = "a projection is waiting to be pruned"
		}
		return fmt.Sprintf("drift (revision %s unchanged: %s)", p.Revision, why)
	}
	return fmt.Sprintf("drift (manifest %s, lock %s)", p.Revision, p.LockRevision)
}

// printHookRegistrationHint says where the sync registers a pending hook.
// Every provider with a hook destination is registered by Cartographer itself
// (provisioning.hookMechanisms), so the line names the provider's own
// registration, read from the exported accessors rather than a second table,
// and asks nothing of the user. The file is relative to the scope's base
// directory: a provider with no registration of its own prints nothing.
func printHookRegistrationHint(provider string, a statusArtifact, lead string) {
	p := configurator.Provider(provider)
	// The same resolution sync prints with (#1300): a derived workspace binding
	// registers in its untracked .claude/settings.local.json.
	scope := contract.ScopeGlobal
	if a.ProjectScope {
		scope = contract.ScopeProject
	}
	rel, plugin := hookRegistrationTargetScoped(p, a.Name, provisioning.HookPluginRelPath(p, a.Name, scope), a.HookSettings, scope)
	switch {
	case rel == "":
	case plugin:
		fmt.Printf("    %s: the sync registers it itself, as the generated file %s\n", lead, filepath.ToSlash(rel))
	default:
		fmt.Printf("    %s: the sync registers it itself in %s\n", lead, filepath.ToSlash(rel))
	}
}

func statusArtifactTrust(a statusArtifact) string {
	if a.Trust != "" {
		return a.Trust
	}
	if a.Signed && a.Kind != "mcp" {
		return "verified"
	}
	return "needs_approval"
}

// printBindingLine reports which KBs a provider may receive and where that
// answer came from, plus the per-KB breakdown of what it actually holds (D170).
// The origin is not decoration: the same list of names means "declared" or
// "whatever the server happens to mount today" depending on it.
func printBindingLine(p providerStatus) {
	if p.BindingOrigin == "" {
		return
	}
	kbs := "none"
	if len(p.BoundKBs) > 0 {
		kbs = strings.Join(p.BoundKBs, ", ")
	}
	fmt.Printf("  kbs %s (%s)\n", kbs, p.BindingOrigin)
	printKBFollowLines(p)
	printLineageLines(p.Lineage, p.LineageUnresolved)
	for _, kb := range p.ArtifactsOff {
		fmt.Printf("  %s artifacts: off (knowledge_bases)\n", kb)
	}
	if len(p.KBCounts) == 0 {
		return
	}
	sources := make([]string, 0, len(p.KBCounts))
	for source := range p.KBCounts {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	parts := make([]string, 0, len(sources))
	for _, source := range sources {
		parts = append(parts, fmt.Sprintf("%s %d", source, p.KBCounts[source]))
	}
	fmt.Printf("  from %s\n", strings.Join(parts, " · "))
}

// printPromptFileLines prints the agents held for their `prompt_file` and the
// files it names that do not exist, as sync reports them.
func printPromptFileLines(p providerStatus) {
	for _, l := range p.PromptFileIssues {
		fmt.Printf("  %s\n", escapeControl(l))
	}
}

// printMCPNotReceivedLines says why a bound client got no MCP descriptor.
func printMCPNotReceivedLines(p providerStatus, reported reportedMCP) {
	for _, r := range p.MCPNotReceived {
		if reported.covers(r.Name, r.Source, r.Reason) {
			continue // the pending-approval block names it once
		}
		where := ""
		if r.Workspace != "" {
			where = " in " + escapeControl(r.Workspace)
		}
		fmt.Printf("  mcp %s not written%s: %s\n", escapeControl(r.Name), where, escapeControl(r.Reason))
	}
}

// printShadowedInstructionsLine reports an instructions block that was written
// correctly into a file the provider does not read (D189). It reads as a fact
// about the provider's own precedence, not as a Cartographer failure, because
// that is what it is — and it says what is in force instead, since "not active"
// on its own leaves the operator without a next step.
func printShadowedInstructionsLine(p providerStatus) {
	if p.ShadowedInstructions == "" {
		return
	}
	fmt.Printf("  instructions not active: %s takes precedence and is not merged — run `cartographer doctor` for the two ways out\n",
		p.ShadowedInstructions)
}

// instructionsSizeLine is the warning for one over-threshold instructions
// block (D1182): the size, the tokens it costs on every model call
// (approximate), the largest KB regions and the way out.
func instructionsSizeLine(provider string, b instructionsBlockStatus) string {
	parts := make([]string, len(b.Largest))
	for i, k := range b.Largest {
		parts[i] = fmt.Sprintf("%s %.1f KiB", escapeControl(k.KB), float64(k.Bytes)/1024)
	}
	return fmt.Sprintf("[%s] instructions block %.1f KiB (~%.1fk tokens, approximate) over %d KiB: %s; %s",
		provider, float64(b.Bytes)/1024, float64(b.ApproxTokens)/1000, b.Threshold/1024, strings.Join(parts, ", "), instructionsSizeRemedy(b))
}

// kbNamesCapped lists up to three KB names and counts the rest.
func kbNamesCapped(names []string) string {
	esc := make([]string, 0, 3)
	for _, n := range names[:min(3, len(names))] {
		esc = append(esc, escapeControl(n))
	}
	if len(names) <= 3 {
		return strings.Join(esc, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(esc, ", "), len(names)-3)
}

// instructionsSizeRemedy names the one step that applies to the block's actual
// cause: the heaviest of the curated texts (`block: full`, `rules: locked`), the
// skill lists and what is left, the routing sentences of the KBs bound there.
func instructionsSizeRemedy(b instructionsBlockStatus) string {
	// The reach line is not something to unbind: it leaves the part compared.
	rest := b.Bytes - b.CuratedBytes - b.SkillsBytes - b.ReachBytes
	switch {
	case b.CuratedBytes > 0 && b.CuratedBytes >= b.SkillsBytes && b.CuratedBytes >= rest:
		return fmt.Sprintf("the curated text of %s weighs %.1f KiB of it: drop `block: full` (or `rules: locked`) from that KB's instructions.md, `kb_guide` serves it on demand",
			kbNamesCapped(b.Curated), float64(b.CuratedBytes)/1024)
	case b.SkillsBytes > 0 && b.SkillsBytes >= rest:
		return fmt.Sprintf("the skill lists of %s weigh %.1f KiB of it: trim the skills those KBs offer",
			kbNamesCapped(b.Skilled), float64(b.SkillsBytes)/1024)
	}
	reach := ""
	if b.ReachKBs > 0 {
		reach = fmt.Sprintf(", plus one line of %d bytes for the %d KBs reached read-only", b.ReachBytes, b.ReachKBs)
	}
	return fmt.Sprintf("the rest of the block (routing sentences and maps of the %d KBs bound here%s) is the largest part at %.1f KiB: bind fewer KBs to this folder or provider (`cartographer connect --workspace <repo> --kb <kb>,...`)",
		b.Regions, reach, float64(rest)/1024)
}

// printInstructionsSizeLines prints the size warning of each over-threshold
// block. It informs and changes neither the state nor the exit status, like the
// unresolved-placeholders note (D262).
func printInstructionsSizeLines(p providerStatus) {
	for _, b := range p.InstructionsBlocks {
		if b.Over {
			fmt.Println(instructionsSizeLine(p.Name, b))
		}
	}
}

// mountModeLabel names a mount mode for a human, including the historical one
// that is recorded as an empty string.
func mountModeLabel(mode string) string {
	if mode == "" {
		return "one endpoint per KB"
	}
	return mode
}

// printInstructionsSizeWarnings tells, after a sync, which providers' managed
// instructions block is over the threshold (D1182). It reads the lockfile the
// apply just wrote, so a block that was not written (a refused write, a derived
// workspace binding) is not measured; a dry run wrote nothing and prints
// nothing. skipped are the workspaces the probe reported unreadable: not read
// (#2873). Informational: never an exit code.
func printInstructionsSizeWarnings(w io.Writer, dir string, results map[string]provisioning.AppliedResult, dryRun bool, skipped []string) {
	if dryRun {
		return
	}
	lockFile, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		return
	}
	// snapshotInstructionsBlocks walks every projection of a provider, so a
	// provider is visited once however many workspaces it was applied to.
	skip := map[string]bool{}
	for _, w := range skipped {
		skip[w] = true
	}
	seen := map[string]bool{}
	for _, key := range sortedKeys(results) {
		name, _ := splitProjectionKey(key)
		if seen[name] {
			continue
		}
		seen[name] = true
		for _, b := range snapshotInstructionsBlocks(lockFile, name, dir, skip) {
			if b.Over {
				fmt.Fprintln(w, instructionsSizeLine(name, b))
			}
		}
	}
}

// printKBFollowLines is the mount block of a provider that follows the server:
// what the server lists and the last sync has not applied, then the last change
// a sync recorded. Nothing for an explicit list, which no mount changes.
func printKBFollowLines(p providerStatus) {
	if p.BindingOrigin == "explicit" {
		return
	}
	if pd := p.KBsPending; pd != nil {
		var parts []string
		for _, kb := range pd.Added {
			parts = append(parts, escapeControl(kb)+" mounted")
		}
		for _, kb := range pd.Removed {
			parts = append(parts, escapeControl(kb)+" not mounted any more")
		}
		fmt.Printf("  not synced yet: %s (cartographer sync applies it)\n", strings.Join(parts, ", "))
	}
	if c := p.kbChange; c != nil && len(c.Added)+len(c.Removed) > 0 {
		var parts []string
		for _, kb := range c.Added {
			parts = append(parts, "+ "+escapeControl(kb))
		}
		for _, kb := range c.Removed {
			parts = append(parts, "- "+escapeControl(kb))
		}
		date, _, _ := strings.Cut(c.At, "T")
		fmt.Printf("  last change %s: %s\n", escapeControl(date), strings.Join(parts, ", "))
	}
}

// A kind, a name, a plugin or a KB must be a plain word (mcpexec.SafeWord) for
// the command built from it to be printed ready to paste: a name comes from a
// KB, and one holding `;` or `$(` would run in the operator's shell.

// approveHint is the command that approves one KB artifact, or "" when the kind,
// the name or the KB is not a plain word (see mcpexec.SafeWord): every place that
// prints an approve command for a name a KB supplied goes through it.
func approveHint(kind, name, kb string) string {
	if !mcpexec.SafeWord(kind) || !mcpexec.SafeWord(name) || !safeKBWord(kb) {
		return ""
	}
	return fmt.Sprintf("cartographer approve %s %s --kb %s", kind, name, kb)
}

// safeKBWord is mcpexec.SafeWord for a KB name, which may be <server>/<kb>.
func safeKBWord(kb string) bool {
	if s, k, ok := clientconfig.SplitQualified(kb); ok {
		return mcpexec.SafeWord(s) && mcpexec.SafeWord(k)
	}
	return mcpexec.SafeWord(kb)
}

// pluginApproveHint is approveHint for a plugin's own approval.
func pluginApproveHint(plugin string) string {
	if !mcpexec.SafeWord(plugin) {
		return ""
	}
	return "cartographer plugin approve " + plugin
}

// noApproveCommand stands where an approve command would be printed for a name
// a shell would read.
const noApproveCommand = "its name has characters a shell would read: no command is printed; see `cartographer approve --help`"

// approveCommand is the command that approves a, with the real kind, name and
// KB (a plugin's artifact has its own command): the line used to print the
// template, which an operator had to fill from the lines above. "" when a part
// of it is not a plain word: the caller then describes the artifact only.
func approveCommand(a statusArtifact) string {
	var cmd string
	var words []string // every value that goes into the command
	switch plugin := provisioning.PluginName(a.Source); {
	case a.Approve != "":
		cmd = a.Approve
		flag := false
		for _, w := range strings.Fields(cmd) {
			switch {
			case w == "--kb": // the command's own flag, not a name
			case flag && safeKBWord(w):
			default:
				words = append(words, w)
			}
			flag = w == "--kb"
		}
		words = append(words, a.Kind, a.Name)
	case plugin != "":
		cmd = "cartographer plugin approve " + plugin
		words = []string{plugin}
	default:
		cmd = "cartographer approve " + a.Kind + " " + a.Name
		words = []string{a.Kind, a.Name}
		if kb, ok := strings.CutPrefix(a.Source, "kb:"); ok && kb != "" {
			if !safeKBWord(kb) {
				return ""
			}
			cmd += " --kb " + kb
		}
	}
	for _, w := range words {
		if !mcpexec.SafeWord(w) {
			return ""
		}
	}
	return cmd
}
