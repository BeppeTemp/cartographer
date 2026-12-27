package main

import (
	"fmt"
	"log/slog"
	neturl "net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// usageScanInterval is how often a sync rescans the transcripts. The scan
// rereads every transcript of the last 90 days and a sync runs at every agent
// session start; the server keeps "last use", so a lag of hours is invisible
// to the unused-skill signal.
const usageScanInterval = 6 * time.Hour

// usageClockSkew is how far ahead of the clock a stamp may be and still count
// as a claim of the current window.
const usageClockSkew = time.Minute

// usageStampName is the stamp in the client state directory whose mtime is the
// time of the last scan.
const usageStampName = ".cartographer-usage-scan"

// scanUsage is provisioning.ScanUsage; a test replaces it to count the scans.
var scanUsage = provisioning.ScanUsage

// usageClaimLockName guards the stamp's check-and-touch, never the scan.
const usageClaimLockName = ".cartographer-usage-scan.lock"

// claimUsageScan says whether this process owns the current window. The check
// and the stamp's touch happen under a short lock of their own, so sessions
// starting together do not all see a stale stamp and scan at once; the scan
// itself runs after the claim, outside any lock.
func claimUsageScan(dir string) bool {
	release, err := provisioning.LockStateFile(dir, usageClaimLockName, 5*time.Second)
	if err != nil {
		slog.Debug("usage scan claim not taken", "err", err)
		return false
	}
	defer func() { _ = release() }()
	stamp := filepath.Join(dir, usageStampName)
	// A stamp a little in the future is the one just written, seen through a
	// clock that stepped back or a filesystem that stamps ahead of time.Now
	// (WSL2): only one beyond the skew allowance is a wrong clock, not a claim.
	if info, err := os.Stat(stamp); err == nil {
		if age := time.Since(info.ModTime()); age < usageScanInterval && age >= -usageClockSkew {
			return false
		}
	}
	// The mtime is the datum, so the content carries the time: identical bytes
	// would not move it.
	if err := safewrite.WriteFileAtomicNoFollow(dir, stamp, []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), 0o600); err != nil {
		slog.Debug("usage scan stamp not written", "err", err)
		return false
	}
	return true
}

// reportUsageThrottled is reportUsage at most once per usageScanInterval. The
// window is claimed before the scan, delivered or not: an unreachable server is
// retried at the next window, not at every session start.
func reportUsageThrottled(cfg *clientconfig.Config, dir string) {
	if !cfg.UsageScan || !claimUsageScan(dir) {
		return
	}
	reportUsage(cfg, dir)
}

// reportUsage is the post-apply step of `sync` that tells each server which
// skills and agents this machine's clients actually loaded (D326). It reads
// the local session transcripts (provisioning.ScanUsage, read-only) and posts
// only the per-artifact aggregate — name, kind, provider, last use, count — to
// the KB the artifact came from. No prompt, no message, no session id leaves
// the machine.
//
// It is best-effort and never blocks or fails a sync: a server too old to have
// the route, an unreachable one, a refused token all end in a debug line. It
// returns the number of entries the server accepted, for tests.
func reportUsage(cfg *clientconfig.Config, dir string) int {
	if !cfg.UsageScan {
		return 0
	}
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		slog.Debug("usage report skipped: lockfile unreadable", "err", err)
		return 0
	}
	usage, err := scanUsage(lf, dir, provisioning.DefaultUsageWindow, true)
	if err != nil || len(usage) == 0 {
		return 0
	}
	// Per source KB; a bundled artifact is the binary's, not any KB's.
	byKB := map[string][]provisioning.ArtifactUsage{}
	for _, u := range usage {
		if name, ok := strings.CutPrefix(u.Source, "kb:"); ok && name != "" {
			byKB[name] = append(byKB[name], u)
		}
	}
	kbNames := make([]string, 0, len(byKB))
	for name := range byKB {
		kbNames = append(kbNames, name)
	}
	sort.Strings(kbNames)
	sent := 0
	for _, name := range kbNames {
		view, bare := serverOfKB(cfg, name)
		if view == nil {
			continue
		}
		if err := serverClient(view).ReportUsage(bare, byKB[name], probeTimeout); err != nil {
			slog.Debug("usage report not delivered", "kb", name, "err", err)
			continue
		}
		sent += len(byKB[name])
	}
	return sent
}

// reportClientSettings is the post-apply step of `sync` that tells the server
// this machine's client settings (D818), for the Atlas Settings page to show
// the viewer their own client. Best-effort like reportUsage: it never blocks
// or fails a sync. The server keeps the report for the principal that sent it
// and shows it to that principal only.
func reportClientSettings(cfg *clientconfig.Config, dir string) bool {
	return sendClientSettings(cfg, dir) == nil
}

// sendClientSettings is reportClientSettings with the reason it failed, for the
// one caller that tells the operator (`sync --report-to`, #2199).
func sendClientSettings(cfg *clientconfig.Config, dir string) error {
	report, err := clientconfig.Report(dir, version)
	if err != nil {
		slog.Debug("client settings report skipped", "err", err)
		return err
	}
	report.Providers = reportProviders(cfg)
	report.Placeholders = reportPlaceholders(cfg, dir)
	report.Plugins = reportPlugins(cfg)
	c := client.New(cfg.ServerURL, resolveToken(cfg)).WithInsecureHTTP(cfg.InsecureHTTPAllowed()).WithTokenEnv(tokenEnvName(cfg))
	if err := c.ReportClientSettings(report, probeTimeout); err != nil {
		slog.Debug("client settings report not delivered", "err", err)
		return err
	}
	return nil
}

// reportPlugins is the plugins installed here, computed as `plugin list`
// does (D2079): the state, the digests, the
// redacted source, the description, the contribution counts and the names of
// the declared permissions, never a file, a setting or a permission value. A store that cannot be opened
// gives an empty list: the report is best-effort.
func reportPlugins(cfg *clientconfig.Config) []clientconfig.ReportPlugin {
	out := []clientconfig.ReportPlugin{}
	if len(cfg.Plugins) == 0 {
		return out
	}
	store, err := pluginStoreFn()
	if err != nil {
		slog.Debug("plugin store not readable for the report", "err", err)
		return out
	}
	names := make([]string, 0, len(cfg.Plugins))
	for n := range cfg.Plugins {
		names = append(names, n)
	}
	sort.Strings(names)
	// The cache only, read once: a report asks no source.
	var probes map[string]pluginProbe
	if pluginChecksOn(cfg) {
		probes = readPluginProbes()
	}
	for _, n := range names {
		e := cfg.Plugins[n]
		newer, checkedAt := sourceAnswer(n, e, probes)
		st, p, _ := pluginView(store, n, e)
		out = append(out, clientconfig.ReportPlugin{Name: n, Version: e.Version, DisplayName: p.Manifest.DisplayName, State: string(st),
			Approved: e.Approved, Installed: e.Installed, Source: gitx.RedactRemoteURL(e.Source),
			Description: p.Manifest.Description, Contributions: mcpserver.PluginContributionCounts(p),
			Permissions:  mcpserver.PluginPermissionNames(p.Manifest),
			NewerVersion: newer.Version, NewerCommit: newer.Commit, SourceCheckedAt: checkedAt})
	}
	return out
}

// reportOnly is `sync --report-to <url>`: the two reports above, sent to
// another server than the configured one, and nothing else. It is how
// `make dev DATA=…` shows this machine's real client on a live instance: the
// config is read, never saved, nothing is provisioned, and the configured
// server is not contacted.
func reportOnly(dir, url string) int {
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", describeClientConfigError(dir, err))
		return 2
	}
	// The configured token goes with the reports: only a server on this
	// machine may receive it, the live instance it is meant for, so a typo
	// cannot hand the real token to another host.
	if u, err := neturl.Parse(url); err != nil || !client.IsLoopbackHost(u.Hostname()) {
		fmt.Fprintf(os.Stderr, "Error: --report-to takes a server on this machine (localhost, 127.0.0.1, ::1), not %q\n", url)
		return 2
	}
	cfg.ServerURL = url
	if err := client.CheckServerURL(url, cfg.InsecureHTTPAllowed()); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	usage := reportUsage(cfg, dir)
	sendErr := sendClientSettings(cfg, dir)
	fmt.Printf("reported to %s: %d usage entries, client settings %s\n", url, usage, map[bool]string{true: "sent", false: "not sent"}[sendErr == nil])
	if sendErr != nil {
		fmt.Fprintf(os.Stderr, "Error: client settings not sent: %s\n", escapeControl(sendErr.Error()))
		return 1
	}
	return 0
}

// reportProviders describes each connected agent client: its scope, its bound
// folders and whether a binding narrows what a session sees (D737).
func reportProviders(cfg *clientconfig.Config) []clientconfig.ReportProvider {
	out := []clientconfig.ReportProvider{}
	for _, name := range cfg.Agents {
		p := clientconfig.ReportProvider{Name: name, Scope: cfg.WorkspaceScope(name), Entry: "http", Isolation: "none"}
		if cfg.UsesBridge(name, cfg.ServerRoutedPath) {
			p.Entry, p.Isolation = "bridge", "workspace"
			if cfg.PluginOnlyBridge(name, cfg.ServerRoutedPath) {
				p.Isolation = "none" // the bridge serves plugin tools only; the scope is the HTTP entry's
			}
		}
		for _, b := range cfg.WorkspaceBindings(name) {
			p.Workspaces = append(p.Workspaces, clientconfig.ReportWorkspace{Path: b.Path, Remote: b.Remote, KBs: b.KBs})
		}
		out = append(out, p)
	}
	return out
}

// reportPlaceholders is `paths list` as data: every key the last sync met,
// with where it resolved on this machine.
func reportPlaceholders(cfg *clientconfig.Config, dir string) []clientconfig.ReportPlaceholder {
	out := []clientconfig.ReportPlaceholder{}
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		return out
	}
	for _, r := range placeholderRows(lf) {
		out = append(out, clientconfig.ReportPlaceholder{
			Key: r.Key, KBs: r.KBs, Path: r.Path, Reason: r.Reason, Description: r.Description,
			Ignored: !r.Resolved() && containsString(cfg.IgnoredPaths, r.Key),
		})
	}
	return out
}

// serverOfKB is the view of the server that serves the KB a lock entry names,
// and its name there; no view when none of several claims it.
func serverOfKB(cfg *clientconfig.Config, name string) (*clientconfig.Config, string) {
	server, bare, qualified := clientconfig.SplitQualified(name)
	if !qualified {
		bare = name
	}
	servers := cfg.ServerNames()
	if len(servers) < 2 {
		return cfg, name
	}
	for _, s := range servers {
		view, err := cfg.ForServer(s)
		if err == nil && (qualified && s == server || !qualified && slices.Contains(view.KnownKBs, name)) {
			return view, bare
		}
	}
	return nil, ""
}
