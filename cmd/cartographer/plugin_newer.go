package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/plugin"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
	"github.com/BeppeTemp/cartographer/internal/updatecheck"
)

// Whether the source of an installed plugin publishes something newer than what
// is installed. It only informs: nothing is fetched, stored or approved
// (D1739). It follows D254: the session-start notice and `update check` ask the
// network, everything else reads the cache, and the same switch turns it off.
// `update_available` is another question: a tree fetched and not approved yet.

const (
	pluginCheckCacheFile = "plugin-check.json"
	// pluginCheckTimeout bounds `update check`, where someone waits for the
	// answer; a session start waits updatecheck.Timeout at most.
	pluginCheckTimeout  = 15 * time.Second
	pluginCheckParallel = 4
	pluginNoticeMax     = 3 // plugins named in the notice
)

// Indirections for tests.
var (
	pluginTipsFn = gitx.RemoteTips
	pluginNowFn  = time.Now
)

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// newerPlugin is what the source has past the installed version, and the
// command that gets it. Version is set for a plugin pinned to a version tag,
// Commit for one that follows a branch; the zero value is "nothing known".
type newerPlugin struct {
	Version string `json:"newer_version,omitempty"`
	Commit  string `json:"newer_commit,omitempty"`
	Command string `json:"newer_command,omitempty"`
	// Incomplete: the source holds a credential, which Command leaves out.
	Incomplete bool `json:"newer_command_incomplete,omitempty"`
}

func (n newerPlugin) label() string {
	if n.Commit != "" {
		return "commit " + shortID(n.Commit, 7)
	}
	return n.Version
}

// action is the command as a person reads it.
func (n newerPlugin) action() string {
	if n.Incomplete {
		return n.Command + " (complete the URL first: its credentials are not shown)"
	}
	return n.Command
}

// suffix is what a plugin's line of `status` and `plugin list` adds.
func (n newerPlugin) suffix() string {
	if n.label() == "" {
		return ""
	}
	return "  newer at the source: " + n.label()
}

// pluginProbe is the last answer of one source at one ref. It holds what the
// remote has, not a verdict: that is judged against the config at each read, so
// it is right as soon as the plugin moves. An answer belongs to the installed
// commit it was asked for.
type pluginProbe struct {
	CheckedAt time.Time `json:"checked_at,omitzero"`
	Latest    string    `json:"latest,omitempty"` // highest stable version tag
	Tip       string    `json:"tip,omitempty"`    // commit of the branch followed
	// The failures since the last answer.
	FailedSince time.Time `json:"failed_since,omitzero"`
	FailedAt    time.Time `json:"failed_at,omitzero"`
	Error       string    `json:"error,omitempty"`
}

// pluginProbeKey is the cache key: the source and ref asked and the installed
// commit, hashed because the source may hold a credential. A plugin that moves
// to another ref or commit has no answer: an old one could offer an older commit.
func pluginProbeKey(e clientconfig.PluginEntry) string {
	sum := sha256.Sum256([]byte(e.Source + "\x00" + e.Ref + "\x00" + e.SHA))
	return hex.EncodeToString(sum[:])
}

// pluginRemote is the remote to ask about e, or "" when there is nothing to
// ask: a disabled plugin, a folder, a plugin pinned to a commit.
func pluginRemote(e clientconfig.PluginEntry) string {
	if !e.Enabled || commitRe.MatchString(e.Ref) {
		return ""
	}
	src, err := plugin.ParseSource(pluginSourceSpec(e, false))
	if err != nil || !src.Git {
		return ""
	}
	return src.Remote
}

// candidateTag reports whether tag may be offered to a plugin pinned at ref: a
// plain X.Y.Z in the form of ref, with the v or without. Whoever controls the
// remote chooses its tag names, and this one reaches an agent's context. A
// version too big to compare is none: picked first, it would hide every other.
func candidateTag(tag, ref string) bool {
	_, comparable := updatecheck.Cmp(tag, ref)
	return comparable && updatecheck.ValidTag(tag) && !updatecheck.HasPrereleaseSuffix(tag) &&
		strings.HasPrefix(tag, "v") == strings.HasPrefix(ref, "v")
}

// readTips keeps of a remote's refs what matters to a plugin installed at ref.
func (p *pluginProbe) readTips(ref string, tips map[string]string) {
	p.Latest, p.Tip = "", ""
	switch {
	case updatecheck.ValidTag(ref):
		for name := range tips {
			tag, ok := strings.CutPrefix(name, "refs/tags/")
			if !ok || !candidateTag(tag, ref) {
				continue
			}
			if c, _ := updatecheck.Cmp(tag, p.Latest); p.Latest == "" || c > 0 {
				p.Latest = tag
			}
		}
	case ref == "":
		p.Tip = tips["HEAD"]
	default:
		p.Tip = tips["refs/heads/"+ref]
	}
}

// known reports whether the last attempt answered with something to compare: a
// source without a version tag, or without the branch, says nothing.
func (p pluginProbe) known() bool { return p.FailedAt.IsZero() && p.Latest+p.Tip != "" }

// newer judges the cached answer against what is installed now. The cache is a
// file: a tag or a commit of another shape never reaches a command line.
func (p pluginProbe) newer(name string, e clientconfig.PluginEntry) newerPlugin {
	if updatecheck.ValidTag(e.Ref) {
		if c, ok := updatecheck.Cmp(p.Latest, e.Ref); !ok || c <= 0 || !candidateTag(p.Latest, e.Ref) {
			return newerPlugin{}
		}
		source := gitx.RedactRemoteURL(e.Source)
		return newerPlugin{Version: p.Latest, Incomplete: source != e.Source,
			Command: "cartographer plugin install " + quoteIfNeeded(source+"@"+p.Latest)}
	}
	if e.SHA == "" || p.Tip == e.SHA || !commitRe.MatchString(p.Tip) {
		return newerPlugin{}
	}
	return newerPlugin{Commit: p.Tip, Command: "cartographer plugin update " + name}
}

var shellPlainRe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func quoteIfNeeded(s string) string {
	if shellPlainRe.MatchString(s) {
		return s
	}
	return shellQuote(s)
}

func pluginChecksOn(cfg *clientconfig.Config) bool {
	return cfg != nil && len(cfg.Plugins) > 0 && cfg.UpdateCheckEnabled() && !updatecheck.DisabledByEnv(nil)
}

// readPluginProbes reads the cache; an unreadable one is an empty one.
func readPluginProbes() map[string]pluginProbe {
	probes := map[string]pluginProbe{}
	dir, err := updateCacheDirFn()
	if err != nil {
		return probes
	}
	data, err := os.ReadFile(filepath.Join(dir, pluginCheckCacheFile))
	if err != nil || json.Unmarshal(data, &probes) != nil || probes == nil {
		return map[string]pluginProbe{}
	}
	return probes
}

// writePluginProbes is best effort: a cache that cannot be written only means
// the next check asks again.
func writePluginProbes(probes map[string]pluginProbe) {
	dir, err := updateCacheDirFn()
	if err != nil {
		return
	}
	data, err := json.Marshal(probes)
	if err != nil || os.MkdirAll(dir, 0o755) != nil {
		return
	}
	_ = safewrite.WriteFileAtomicNoFollow(dir, filepath.Join(dir, pluginCheckCacheFile), data, 0o600)
}

// cachedNewerPlugins answers from the cache only: `status`, `doctor` and
// `plugin list` add no network latency.
func cachedNewerPlugins(cfg *clientconfig.Config) map[string]newerPlugin {
	if !pluginChecksOn(cfg) {
		return nil
	}
	return newerPlugins(cfg, readPluginProbes())
}

func newerPlugins(cfg *clientconfig.Config, probes map[string]pluginProbe) map[string]newerPlugin {
	out := map[string]newerPlugin{}
	for name, e := range cfg.Plugins {
		if n := probes[pluginProbeKey(e)].newer(name, e); e.Enabled && n.label() != "" {
			out[name] = n
		}
	}
	return out
}

// sourceAnswer is what the cache lets the settings report say of e: whether the
// source was compared with what is installed, and what it has past it. Nothing
// is known of a plugin that is never asked, of a source whose last attempt
// failed, or of an answer of another shape than newer reads.
func sourceAnswer(name string, e clientconfig.PluginEntry, probes map[string]pluginProbe) (newerPlugin, string) {
	p := probes[pluginProbeKey(e)]
	comparable := commitRe.MatchString(e.SHA) && commitRe.MatchString(p.Tip)
	if updatecheck.ValidTag(e.Ref) {
		comparable = candidateTag(p.Latest, e.Ref)
	}
	if pluginRemote(e) == "" || !p.known() || p.CheckedAt.IsZero() || !comparable {
		return newerPlugin{}, ""
	}
	return p.newer(name, e), p.CheckedAt.UTC().Format(time.RFC3339)
}

// due reports whether the source is asked again: once a day, a failed attempt
// included (a time in the future is a clock that moved).
func (p pluginProbe) due(now time.Time) bool {
	within := func(t time.Time) bool { return !t.After(now) && now.Sub(t) < updatecheck.TTL }
	return !within(p.CheckedAt) && !within(p.FailedAt)
}

// askPluginTips turns a panic into a failure: it runs in a goroutine of its own,
// where nothing else would keep it from ending the session-start hook.
func askPluginTips(ctx context.Context, remote string) (tips map[string]string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("internal error: %v", r)
		}
	}()
	return pluginTipsFn(ctx, remote)
}

// refreshPluginProbes asks the sources that are due, or all of them with force,
// under one deadline, and returns the cache it wrote.
func refreshPluginProbes(cfg *clientconfig.Config, force bool, timeout time.Duration) map[string]pluginProbe {
	old, now := readPluginProbes(), pluginNowFn().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		slots = make(chan struct{}, pluginCheckParallel)
		out   = map[string]pluginProbe{}
	)
	for _, e := range cfg.Plugins {
		remote, key := pluginRemote(e), pluginProbeKey(e)
		if remote == "" {
			continue
		}
		p := old[key]
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				mu.Lock()
				out[key] = p
				mu.Unlock()
			}()
			if !force && !p.due(now) {
				return
			}
			slots <- struct{}{}
			defer func() { <-slots }()
			tips, err := askPluginTips(ctx, remote)
			if err != nil {
				if p.FailedSince.IsZero() {
					p.FailedSince = now
				}
				p.FailedAt, p.Error = now, gitx.RemoteReason(err)
			} else {
				p = pluginProbe{CheckedAt: now}
				p.readTips(e.Ref, tips)
			}
		}()
	}
	wg.Wait()
	if !maps.Equal(out, old) {
		writePluginProbes(out)
	}
	return out
}

// loadPluginCheckConfig is the config when there is something to check.
func loadPluginCheckConfig() *clientconfig.Config {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return nil
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || !pluginChecksOn(cfg) {
		return nil
	}
	return cfg
}

// installedLabel is the installed version as the user pinned it.
func installedLabel(e clientconfig.PluginEntry) string {
	if updatecheck.ValidTag(e.Ref) {
		return e.Ref
	}
	return strings.TrimSpace(e.Version + " " + shortID(e.SHA, 7))
}

// pluginNoticeText is the plugins' paragraph of the session-start notice. Like
// manualNotice it carries the behaviour itself: tell once, act only on consent.
func pluginNoticeText() string {
	cfg := loadPluginCheckConfig()
	if cfg == nil {
		return ""
	}
	var items []string
	for name, n := range newerPlugins(cfg, refreshPluginProbes(cfg, false, updatecheck.Timeout)) {
		items = append(items, fmt.Sprintf("%s %s (installed %s): %s", name, n.label(), installedLabel(cfg.Plugins[name]), n.action()))
	}
	if len(items) == 0 {
		return ""
	}
	sort.Strings(items)
	if more := len(items) - pluginNoticeMax; more > 0 {
		items = append(items[:pluginNoticeMax], fmt.Sprintf("and %d more (cartographer plugin list)", more))
	}
	return escapeControl("Cartographer plugin updates available: " + strings.Join(items, "; ") + ". " +
		"Tell the user once in this session and offer to run the command; run it only if they agree. Never approve the new " +
		"version for them: the approved one stays active until they approve the other themselves.")
}

// pluginCheck is one plugin of `update check`.
type pluginCheck struct {
	Name      string `json:"name"`
	Installed string `json:"installed"`
	newerPlugin
	Error string `json:"error,omitempty"`
	known bool
}

func (p pluginCheck) line() string {
	s := p.Name + " " + p.Installed
	if p.label() != "" {
		s += " -> " + p.label() + ": " + p.action()
	}
	switch {
	case p.Error != "":
		s += " (not checked: " + p.Error + ")"
	case !p.known:
		s += " (nothing to compare at its source)"
	case p.label() == "":
		s += " (up to date)"
	}
	return s
}

// checkPluginsNow asks every source, whatever the cache holds.
func checkPluginsNow() []pluginCheck {
	cfg := loadPluginCheckConfig()
	if cfg == nil {
		return nil
	}
	probes := refreshPluginProbes(cfg, true, pluginCheckTimeout)
	newer := newerPlugins(cfg, probes)
	var out []pluginCheck
	for name, e := range cfg.Plugins {
		if p, ok := probes[pluginProbeKey(e)]; ok && e.Enabled {
			out = append(out, pluginCheck{Name: name, Installed: installedLabel(e), newerPlugin: newer[name], Error: p.Error, known: p.known()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// checkPluginSources is doctor's half: a newer version at the source, and a
// source that has given no answer for a day. A single failure is not reported:
// the machine may have been offline.
func checkPluginSources(cfg *clientconfig.Config, names []string) []doctorFinding {
	if !pluginChecksOn(cfg) {
		return nil
	}
	var out []doctorFinding
	probes := readPluginProbes()
	newer := newerPlugins(cfg, probes)
	for _, name := range names {
		e := cfg.Plugins[name]
		p := probes[pluginProbeKey(e)]
		if n, ok := newer[name]; ok {
			out = append(out, doctorFinding{Check: "plugin-newer", Severity: doctorInfo,
				Message: escapeControl(fmt.Sprintf("plugin %s: its source has %s (installed %s)", name, n.label(), installedLabel(e))),
				Fix:     escapeControl(n.action())})
		}
		if e.Enabled && p.FailedAt.Sub(p.FailedSince) >= updatecheck.TTL {
			out = append(out, doctorFinding{Check: "plugin-source", Severity: doctorInfo,
				Message: escapeControl(fmt.Sprintf("plugin %s: its source has not answered since %s: %s", name, p.FailedSince.Format("2006-01-02"), p.Error)),
				Fix:     fmt.Sprintf("check that the source still exists and this machine can read it; cartographer plugin remove %s if it is gone for good", escapeControl(name))})
		}
	}
	return out
}
