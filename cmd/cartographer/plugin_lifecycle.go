package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/plugin"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// The lifecycle after the first install: approve, update, enable, disable and
// remove. Every writer runs under the client lock with the config reloaded
// inside it, is idempotent, and calls registerPluginProviders after it changed
// a state, so a sync in the same process sees the providers of the new state.
// `depends` is check-only: nothing here installs, fetches or enables a dependency.

// pluginResult is the JSON of one lifecycle command.
type pluginResult struct {
	Schema  string   `json:"schema"`
	Action  string   `json:"action"`
	Name    string   `json:"name"`
	Changed bool     `json:"changed"`
	State   string   `json:"state,omitempty"`
	Message string   `json:"message,omitempty"`
	Pruned  []string `json:"pruned,omitempty"`
}

// lifecycleCtx is what every lifecycle command starts from.
type lifecycleCtx struct {
	dir    string
	store  core.Store
	json   bool
	yes    bool
	out    io.Writer // os.Stdout, or Discard in JSON mode
	action string
}

func (c lifecycleCtx) emit(r pluginResult) {
	r.Schema, r.Action = pluginSchema, c.action
	if c.json {
		printJSON(r)
	}
}

// newLifecycle parses `[<name>] [--yes] [--output ...]`: min..max positionals.
func newLifecycle(action string, args []string, min, max int, yes bool) (lifecycleCtx, []string, int) {
	c := lifecycleCtx{action: action, out: os.Stdout}
	output, args, err := outputFlag(args)
	var bools []string
	if yes {
		bools = []string{"--yes"}
	}
	pos, flags, ok := pluginArgs(args, bools...)
	if err != nil || !ok || len(pos) < min || len(pos) > max {
		return c, nil, pluginFail(2, "%s", pluginUsage)
	}
	c.json, c.yes = output == "json", flags["--yes"]
	if c.json {
		c.out = io.Discard
	}
	if c.store, err = pluginStoreFn(); err != nil {
		return c, nil, pluginFail(1, "%s", escapeControl(err.Error()))
	}
	if c.dir, err = clientconfig.TargetDir(); err != nil {
		return c, nil, pluginFail(2, "%s", escapeControl(err.Error()))
	}
	return c, pos, -1
}

// keepMap is what the store's GC preserves for the configured plugins.
func keepMap(cfg *clientconfig.Config) map[string]core.Keep {
	keep := map[string]core.Keep{}
	for n, e := range cfg.Plugins {
		keep[n] = core.Keep{Installed: e.Installed, Approved: e.Approved}
	}
	return keep
}

// gcStore is best effort and runs under the client lock the caller holds.
func gcStore(c lifecycleCtx, cfg *clientconfig.Config) {
	if err := c.store.GC(keepMap(cfg)); err != nil {
		fmt.Fprintf(os.Stderr, "warning: plugin store cleanup: %s\n", escapeControl(err.Error()))
	}
}

// locked takes the client lock, reloads the config inside it and hands
// the entry of name to fn; fn mutates cfg and the caller saves it.
func (c lifecycleCtx) locked(fn func(cfg *clientconfig.Config) int) int {
	release, err := lockClient(c.dir)
	if err != nil {
		return pluginFail(1, "%s", escapeControl(err.Error()))
	}
	defer release()
	cfg, err := clientconfig.Load(c.dir)
	if err != nil {
		return pluginFail(1, "%s", escapeControl(err.Error()))
	}
	return fn(cfg)
}

func unknownPlugin(name string) int {
	return pluginFail(2, "no plugin named %q (see `cartographer plugin list`)", name)
}

// dependents names the other enabled plugins whose approved tree depends on name.
func dependents(cfg *clientconfig.Config, store core.Store, name string) []string {
	var out []string
	for n, e := range cfg.Plugins {
		if n == name || !e.Enabled || e.Approved == "" {
			continue
		}
		if t, err := store.Open(n, e.Approved, pluginOpts()); err == nil {
			if _, ok := t.Manifest.Depends[name]; ok {
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out
}

// unmetDepends returns one sentence per entry of p's `depends` that is not an
// enabled, active plugin whose version meets the range.
func unmetDepends(cfg *clientconfig.Config, store core.Store, name string, p core.Plugin) []string {
	var out []string
	deps := make([]string, 0, len(p.Manifest.Depends))
	for d := range p.Manifest.Depends {
		deps = append(deps, d)
	}
	sort.Strings(deps)
	for _, d := range deps {
		rng := p.Manifest.Depends[d]
		e, ok := cfg.Plugin(d)
		var dp *core.Plugin
		if ok {
			_, dp = core.State(d, e, store, pluginOpts())
		}
		switch {
		case dp == nil:
			out = append(out, fmt.Sprintf("%s needs %s %s: %s is not enabled", name, d, rng, d))
		case !plugin.RangeMetOK(rng, dp.Manifest.Version):
			out = append(out, fmt.Sprintf("%s needs %s %s: %s is %s", name, d, rng, d, dp.Manifest.Version))
		}
	}
	return out
}

// printConsent is the full text a consent covers: the preview, then the content
// of every artifact (hook scripts, hook.json, frontmatter that declares commands).
func printConsent(w io.Writer, p core.Plugin, e clientconfig.PluginEntry, cfg *clientconfig.Config) {
	pluginPreview(w, p, e, cfg)
	for _, a := range p.Artifacts {
		fmt.Fprintf(w, "%s %q:\n", a.Kind, a.Name)
		printApprovalContent(w, a, a.Files)
	}
	printScriptContent(w, p)
	entries := pluginPlaceholderEntries(cfg, p.Manifest.Name, p)
	printPlaceholderTargets(w, entries)
	if e.Approved != "" {
		printPlaceholderDiff(w, &clientconfig.MCPApproval{PathBinding: e.PathBinding, PathTargets: e.PathTargets}, entries)
	}
}

// pluginPlaceholderEntries is what approving the plugin binds: the placeholders
// its hooks and executable files cite, each with the path it resolves to now (the
// operator's `paths:` and the repo index; a plugin has no KB declaration).
func pluginPlaceholderEntries(cfg *clientconfig.Config, name string, p core.Plugin) map[string]string {
	arts := make([]contract.Artifact, len(p.Artifacts))
	for i, a := range p.Artifacts {
		a.Source = contract.PluginSourcePrefix + name
		arts[i] = a
	}
	return provisioning.PluginBindingEntries(arts, provisioning.ApplyOptions{ExpandPlaceholders: true, Paths: cfg.Paths, SearchRoots: cfg.ScanRoots()})
}

// pluginBindingStale reports whether the approved tree of name cites placeholders
// that now resolve differently from the ones its approval bound: sync holds its
// gated artifacts until `plugin approve` binds the new ones.
func (c lifecycleCtx) pluginBindingStale(cfg *clientconfig.Config, name string, e clientconfig.PluginEntry) bool {
	if e.Approved == "" || e.Enabled == false {
		return false
	}
	t, err := c.store.Open(name, e.Approved, pluginOpts())
	if err != nil {
		return false
	}
	return contract.PlaceholderBinding(pluginPlaceholderEntries(cfg, name, t)) != e.PathBinding
}

// finishApprove records the consent under the lock: Approved := digest, enabled.
// It fails when the entry changed while the prompt was open.
func (c lifecycleCtx) finishApprove(name, digest, version string) int {
	enabled := false
	code := c.locked(func(cfg *clientconfig.Config) int {
		cur, ok := cfg.Plugin(name)
		if !ok || cur.Installed != digest {
			return pluginFail(1, "%s changed while waiting for the answer; nothing was approved, run the command again", name)
		}
		// Only the first approval enables; a disabled plugin stays disabled.
		first := cur.Approved == ""
		if first {
			p, err := c.store.Open(name, digest, pluginOpts())
			if err != nil {
				return pluginFail(1, "%s", escapeControl(err.Error()))
			}
			if unmet := unmetDepends(cfg, c.store, name, p); len(unmet) > 0 {
				for _, u := range unmet {
					fmt.Fprintln(os.Stderr, "Error:", escapeControl(u))
				}
				return pluginFail(1, "%s was not approved: enable what it depends on, then run `cartographer plugin approve %s`", name, name)
			}
			cur.Enabled = true
		}
		enabled = cur.Enabled
		cur.Approved = digest
		// The transport hint (Config.UsesBridge) comes from the tree being
		// approved; it is never read to decide what runs.
		if t, err := c.store.Open(name, digest, pluginOpts()); err == nil {
			cur.Tools = pluginToolNames(t)
			// The approval also binds where the placeholders its gated artifacts
			// cite resolve now (shown by printConsent).
			entries := pluginPlaceholderEntries(cfg, name, t)
			cur.PathBinding, cur.PathTargets = contract.PlaceholderBinding(entries), nil
			if cur.PathBinding != "" {
				cur.PathTargets = entries
			}
		} else {
			cur.Tools = nil
			cur.PathBinding, cur.PathTargets = "", nil
		}
		if err := cfg.SetPlugin(name, cur); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		if err := clientconfig.Save(c.dir, cfg); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		// The superseded approved tree is dropped.
		gcStore(c, cfg)
		return -1
	})
	if code >= 0 {
		return code
	}
	registerPluginProviders(os.Stderr)
	if enabled {
		fmt.Fprintf(c.out, "Enabled %s %s\n", name, version)
		c.emit(pluginResult{Name: name, Changed: true, State: string(core.StatusActive)})
	} else {
		fmt.Fprintf(c.out, "Approved %s %s; it stays disabled\n", name, version)
		c.emit(pluginResult{Name: name, Changed: true, State: string(core.StatusDisabled)})
	}
	return 0
}

func pluginApprove(args []string) int {
	c, pos, code := newLifecycle("approve", args, 1, 1, true)
	if code >= 0 {
		return code
	}
	name := pos[0]
	cfg, _, code := pluginLoad()
	if code >= 0 {
		return code
	}
	e, ok := cfg.Plugin(name)
	if !ok {
		return unknownPlugin(name)
	}
	if e.Installed == "" || (e.Approved == e.Installed && !c.pluginBindingStale(cfg, name, e)) {
		fmt.Fprintf(c.out, "nothing is waiting for approval for %s\n", name)
		c.emit(pluginResult{Name: name, Message: "nothing is waiting"})
		return 0
	}
	// Only the installed tree, read back and re-validated, can be approved.
	p, err := c.store.Open(name, e.Installed, pluginOpts())
	if err != nil {
		if errors.Is(err, core.ErrNotFetched) || errors.Is(err, core.ErrModified) || errors.Is(err, core.ErrInvalid) {
			return pluginFail(1, "the stored tree of %s cannot be used (%s): run `cartographer plugin update %s`; nothing was approved", name, escapeControl(err.Error()), name)
		}
		return pluginFail(1, "%s", escapeControl(err.Error()))
	}
	if msg := clientSideProblem(p); msg != "" {
		return pluginFail(1, "%s; nothing was approved", msg)
	}
	printConsent(c.out, p, e, cfg)
	if !c.yes {
		if c.json || !pluginInteractive() {
			return pluginFail(2, "non-interactive approval requires --yes")
		}
		if !promptYesNo(fmt.Sprintf("Enable %s %s? [y/N] ", name, e.Version)) {
			fmt.Println("not approved")
			return 0
		}
	}
	return c.finishApprove(name, e.Installed, p.Manifest.Version)
}

func pluginUpdate(args []string) int {
	c, pos, code := newLifecycle("update", args, 0, 1, true)
	if code >= 0 {
		return code
	}
	cfg, _, code := pluginLoad()
	if code >= 0 {
		return code
	}
	names := pos
	if len(pos) == 0 {
		for n := range cfg.Plugins {
			names = append(names, n)
		}
		sort.Strings(names)
	} else if _, ok := cfg.Plugin(pos[0]); !ok {
		return unknownPlugin(pos[0])
	}
	failed := false
	for _, n := range names {
		if rc := c.updateOne(n); rc != 0 {
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

// updateOne re-acquires one plugin from its configured source, stores the tree
// and moves Installed only. It never approves without the user's answer, and the
// approved version stays active until then (Approved is never reset).
func (c lifecycleCtx) updateOne(name string) int {
	cfg, err := clientconfig.Load(c.dir)
	if err != nil {
		return pluginFail(1, "%s", escapeControl(err.Error()))
	}
	e, ok := cfg.Plugin(name)
	if !ok {
		return unknownPlugin(name)
	}
	fail := func(format string, a ...any) int {
		msg := fmt.Sprintf(format, a...)
		c.emit(pluginResult{Name: name, Message: msg})
		return pluginFail(1, "%s: %s; the entry is unchanged", name, msg)
	}
	src, err := plugin.ParseSource(pluginSourceSpec(e, false))
	if err != nil {
		return fail("cannot update: %s", escapeControl(err.Error()))
	}
	files, sha, p, probs, err := pluginRead(src)
	switch {
	case err != nil:
		return fail("cannot fetch from %s: %s", escapeControl(gitx.RedactRemoteURL(e.Source)), escapeControl(err.Error()))
	case len(probs) > 0:
		return fail("the fetched tree is not a valid plugin (%s)", escapeControl(joinProblems(probs)))
	case p.Manifest.Name != name:
		return fail("the source names the plugin %q", escapeControl(p.Manifest.Name))
	case clientSideProblem(p) != "":
		return fail("%s", clientSideProblem(p))
	}
	if p.Digest == e.Approved {
		// The source yields the approved tree: a stored copy that is missing or
		// no longer verifies is put back (the remedy of `modified` and `not fetched`).
		if _, err := c.store.Open(name, e.Approved, pluginOpts()); errors.Is(err, core.ErrNotFetched) || errors.Is(err, core.ErrModified) {
			if code := c.locked(func(cfg *clientconfig.Config) int {
				if err := c.store.Put(name, files, p.Digest, pluginOpts()); err != nil {
					return pluginFail(1, "%s", escapeControl(err.Error()))
				}
				return -1
			}); code >= 0 {
				return code
			}
			fmt.Fprintf(c.out, "%s %s: the stored tree was fetched again\n", name, p.Manifest.Version)
			c.emit(pluginResult{Name: name, Changed: true, Message: "stored tree restored"})
			if p.Digest == e.Installed && sha == e.SHA {
				return 0
			}
		}
	}
	if p.Digest == e.Approved && p.Digest == e.Installed && sha == e.SHA {
		fmt.Fprintf(c.out, "%s %s is up to date\n", name, e.Version)
		c.emit(pluginResult{Name: name, Message: "up to date"})
		return 0
	}
	if p.Digest == e.Approved {
		// The source yields the approved tree: drop a pending newer one, or
		// record the commit it moved to.
		return c.resetInstalled(name, e, sha)
	}
	code := c.locked(func(cfg *clientconfig.Config) int {
		cur, ok := cfg.Plugin(name)
		if !ok || cur.Source != e.Source || cur.Ref != e.Ref {
			return pluginFail(1, "%s changed while it was fetched; run the update again", name)
		}
		if err := c.store.Put(name, files, p.Digest, pluginOpts()); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		cur.SHA, cur.Version, cur.Installed = sha, p.Manifest.Version, p.Digest
		if err := cfg.SetPlugin(name, cur); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		if err := clientconfig.Save(c.dir, cfg); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		gcStore(c, cfg)
		e = cur
		return -1
	})
	if code >= 0 {
		return code
	}
	cfg, _ = clientconfig.Load(c.dir)
	if old, err := c.store.Open(name, e.Approved, pluginOpts()); e.Approved != "" && err == nil {
		env := plugin.DefaultProviderEnv()
		env.Home = c.dir
		plugin.DiffPrint(c.out, name, plugin.Diff(old, p, env))
		printChangedContent(c.out, old, p)
		printScriptChanges(c.out, old, p)
		fmt.Fprintf(c.out, "the approved version %s stays active until %s is approved\n", escapeControl(old.Manifest.Version), escapeControl(p.Manifest.Version))
	} else {
		printConsent(c.out, p, e, cfg)
	}
	if !c.yes {
		if c.json || !pluginInteractive() || !promptYesNo(fmt.Sprintf("Enable %s %s? [y/N] ", name, p.Manifest.Version)) {
			fmt.Fprintf(c.out, "not approved: run `cartographer plugin approve %s` to enable it\n", name)
			c.emit(pluginResult{Name: name, Changed: true, Message: "update available, not approved"})
			return 0
		}
	}
	return c.finishApprove(name, p.Digest, p.Manifest.Version)
}

// resetInstalled points Installed at the approved tree, which the source
// yields, and records the commit it is at, without a prompt: nothing new is
// consented to. It serves a source that is back at that tree, which drops the
// pending one, and one that moved only in files a plugin leaves out, where
// nothing is pending.
func (c lifecycleCtx) resetInstalled(name string, e clientconfig.PluginEntry, sha string) int {
	var (
		dropped bool
		version string
	)
	code := c.locked(func(cfg *clientconfig.Config) int {
		cur, ok := cfg.Plugin(name)
		if !ok || cur.Source != e.Source || cur.Ref != e.Ref || cur.Approved != e.Approved {
			return pluginFail(1, "%s changed while it was fetched; run the update again", name)
		}
		t, err := c.store.Open(name, cur.Approved, pluginOpts())
		if err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		dropped, version = cur.Installed != cur.Approved, t.Manifest.Version
		cur.SHA, cur.Version, cur.Installed = sha, t.Manifest.Version, cur.Approved
		if err := cfg.SetPlugin(name, cur); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		if err := clientconfig.Save(c.dir, cfg); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		gcStore(c, cfg)
		return -1
	})
	if code >= 0 {
		return code
	}
	message := "pending update dropped"
	switch {
	case dropped:
		fmt.Fprintf(c.out, "%s: the source yields the approved version again; the pending update was dropped\n", name)
	case sha == "":
		message = "up to date, new commit recorded"
		fmt.Fprintf(c.out, "%s %s is up to date\n", name, escapeControl(version))
	default:
		message = "up to date, new commit recorded"
		fmt.Fprintf(c.out, "%s %s is up to date: the source is at commit %s, with the same plugin files\n", name, escapeControl(version), escapeControl(shortID(sha, 7)))
	}
	c.emit(pluginResult{Name: name, Changed: true, Message: message})
	return 0
}

// printChangedContent prints, after the diff, the content of every artifact file
// that is added or changed against the approved tree: what the consent covers
// when the digest moves. Scripts, hook.json and command-declaring frontmatter
// come out of printApprovalContent's rule; the other changed files in full.
func printChangedContent(w io.Writer, old, next core.Plugin) {
	for _, a := range next.Artifacts {
		prev := map[string][]byte{}
		for _, o := range old.Artifacts {
			if o.Kind == a.Kind && o.Name == a.Name {
				for _, f := range o.Files {
					prev[f.Path] = f.Content
				}
			}
		}
		var files []contract.ArtifactFile
		for _, f := range a.Files {
			if was, ok := prev[f.Path]; !ok || !bytes.Equal(was, f.Content) {
				files = append(files, f)
			}
		}
		if len(files) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s %s, new or changed files:\n", escapeControl(a.Kind), escapeControl(fmt.Sprintf("%q", a.Name)))
		printApprovalFiles(w, a, files, true)
	}
}

func joinProblems(probs []string) string {
	out := ""
	for i, p := range probs {
		if i > 0 {
			out += "; "
		}
		out += p
	}
	return out
}

func pluginEnable(args []string) int {
	c, pos, code := newLifecycle("enable", args, 1, 1, false)
	if code >= 0 {
		return code
	}
	name := pos[0]
	return c.locked(func(cfg *clientconfig.Config) int {
		e, ok := cfg.Plugin(name)
		if !ok {
			return unknownPlugin(name)
		}
		if e.Enabled && e.Approved != "" {
			fmt.Fprintf(c.out, "%s is already enabled\n", name)
			c.emit(pluginResult{Name: name, State: string(core.StatusActive)})
			return 0
		}
		if e.Approved == "" {
			return pluginFail(1, "%s is pending approval: run `cartographer plugin approve %s`", name, name)
		}
		probe := e
		probe.Enabled = true
		st, p := core.State(name, probe, c.store, pluginOpts())
		if p == nil {
			return pluginFail(1, "%s is %s: its approved tree cannot be used; run `cartographer plugin update %s`", name, st, name)
		}
		if unmet := unmetDepends(cfg, c.store, name, *p); len(unmet) > 0 {
			for _, u := range unmet {
				fmt.Fprintln(os.Stderr, "Error:", escapeControl(u))
			}
			return 1
		}
		e.Enabled = true
		if err := cfg.SetPlugin(name, e); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		if err := clientconfig.Save(c.dir, cfg); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		registerPluginProviders(os.Stderr)
		fmt.Fprintf(c.out, "Enabled %s %s\n", name, p.Manifest.Version)
		c.emit(pluginResult{Name: name, Changed: true, State: string(core.StatusActive)})
		return 0
	})
}

func pluginDisable(args []string) int {
	c, pos, code := newLifecycle("disable", args, 1, 1, false)
	if code >= 0 {
		return code
	}
	name := pos[0]
	return c.locked(func(cfg *clientconfig.Config) int {
		e, ok := cfg.Plugin(name)
		if !ok {
			return unknownPlugin(name)
		}
		if !e.Enabled {
			fmt.Fprintf(c.out, "%s is already disabled\n", name)
			c.emit(pluginResult{Name: name, State: string(core.StatusDisabled)})
			return 0
		}
		if deps := dependents(cfg, c.store, name); len(deps) > 0 {
			return pluginFail(1, "%s is needed by enabled %s: disable that first", name, escapeControl(joinProblems(deps)))
		}
		e.Enabled = false
		if err := cfg.SetPlugin(name, e); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		if err := clientconfig.Save(c.dir, cfg); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		registerPluginProviders(os.Stderr)
		fmt.Fprintf(c.out, "Disabled %s; it stays installed and its contributions are retracted at the next sync\n", name)
		c.emit(pluginResult{Name: name, Changed: true, State: string(core.StatusDisabled)})
		return 0
	})
}

// pluginProviderNames are the providers the approved tree of name declares.
func pluginProviderNames(t core.Plugin) []string {
	var out []string
	for _, c := range t.Contributions["providers"] {
		out = append(out, c.Name)
	}
	sort.Strings(out)
	return out
}

// pluginRemove retires what the plugin installed, then forgets it, in an order
// a failure can be retried from: (1) its providers through the disconnect path,
// (2) its artifacts in every other provider section, pruned from the lockfile's
// own entries (never from paths computed from a tree), (3) the config entry and
// the stored trees. A plugin whose approved tree cannot be read is refused: its
// providers are unknown, so nothing it installed could be retired.
func pluginRemove(args []string) int {
	c, pos, code := newLifecycle("remove", args, 1, 1, false)
	if code >= 0 {
		return code
	}
	name := pos[0]
	rc := c.locked(func(cfg *clientconfig.Config) int {
		e, ok := cfg.Plugin(name)
		if !ok {
			return unknownPlugin(name)
		}
		if deps := dependents(cfg, c.store, name); len(deps) > 0 {
			return pluginFail(1, "%s is needed by enabled %s: disable or remove that first", name, escapeControl(joinProblems(deps)))
		}
		var providers []string
		// treeless: the approved tree cannot be read (not fetched, modified, no
		// store), so what the plugin installed is retired from what the lockfile
		// records for it and nothing else (#2136).
		treeless := false
		if e.Approved != "" {
			t, err := c.store.Open(name, e.Approved, pluginOpts())
			if errors.Is(err, core.ErrInvalid) {
				// A tree the running version is outside the range of is readable,
				// and its providers are known: read it past the range and register
				// them inactive for this command, so they can be retired (#2089).
				// Any other reason it is invalid keeps refusing, and says which.
				o := pluginOpts()
				o.IgnoreRange = true
				if t, err = c.store.Open(name, e.Approved, o); err == nil {
					// Discarded: the registration at process start already printed
					// every warning of every plugin; this one only re-registers.
					registerPluginProvidersIgnoring(io.Discard, name)
				} else if errors.Is(err, core.ErrInvalid) {
					return pluginFail(1, "%s is invalid (%s), so what it installed cannot be retired; fix it with `cartographer plugin update %s`, then remove it", name, escapeControl(err.Error()), name)
				}
			}
			if err != nil {
				treeless = true
				fmt.Fprintf(os.Stderr, "note: the approved tree of %s cannot be read (%s): removing it with what the lockfile records for it\n", name, escapeControl(err.Error()))
			}
			if !treeless {
				registered := map[string]bool{}
				for _, rp := range configurator.RegisteredPlugins() {
					if rp.Spec.Origin == name {
						registered[rp.Spec.Name] = true
					}
				}
				for _, pn := range pluginProviderNames(t) {
					if !registered[pn] {
						return pluginFail(1, "the provider %s of %s is not registered this run (see the warnings above), so it cannot be retired; nothing was removed", escapeControl(pn), name)
					}
					providers = append(providers, pn)
				}
			}
		}
		var pruned, removedRoots []string
		failed := false
		// (1) providers: MCP entry, managed files, lock section.
		if len(providers) > 0 {
			res, err := doDisconnectLocked(disconnectOptions{Providers: providers, Dir: c.dir, KeepToken: true})
			if err != nil {
				return pluginFail(1, "%s", escapeControl(err.Error()))
			}
			for _, pr := range res.Providers {
				for _, f := range pr.Pruned {
					pruned = append(pruned, pr.Provider+": "+filepathSlash(f.Path))
				}
				for _, r := range pr.RemovedRoots {
					removedRoots = append(removedRoots, fmt.Sprintf("[%s] removed empty directory %s", escapeControl(pr.Provider), escapeControl(r)))
				}
				for _, w := range pr.Refused {
					failed = true
					fmt.Fprintf(os.Stderr, "[%s] kept connected: %s\n", escapeControl(pr.Provider), escapeControl(w))
				}
			}
		}
		if failed {
			return pluginFail(1, "%s was not removed: fix the refusals above and run the command again", name)
		}
		// (2) the plugin's artifacts in every provider section.
		lockPath := lockFilePath(c.dir)
		lf, err := provisioning.ReadLockFile(lockPath)
		if err != nil {
			return pluginFail(1, "read lockfile: %s", escapeControl(err.Error()))
		}
		changed := false
		var retired []string      // providers of a treeless plugin whose lock section is gone
		var sweeps []func() error // the copies of what left, once the lockfile is saved
		// The configuration, not the lockfile, says which workspaces are ours.
		cfgNow, err := clientconfig.Load(c.dir)
		if err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		for _, key := range lf.Projections() {
			lock := lf.ForProjection(key)
			if why := untrustedSection(cfgNow, key, lock, c.dir); why != "" {
				fmt.Fprintf(os.Stderr, "[%s] kept: %s\n", escapeControl(key.Provider), escapeControl(why))
				continue
			}
			// A plugin provider's own section is retired whole when our sync
			// recorded it as this plugin's (Lock.Plugin). One attributed only by
			// inference (an older lockfile, pluginOfSection) loses just the
			// entries sourced from the plugin, and goes when nothing else is left.
			ownSection, inferred := false, false
			if treeless {
				var who string
				who, inferred = pluginOfSection(cfg, lock, key.Provider, c.store)
				ownSection = who == name && !inferred
				inferred = who == name && inferred
			}
			var own []provisioning.ManagedFile
			for _, mf := range lock.Managed {
				if ownSection || provisioning.PluginName(mf.Source) == name {
					own = append(own, mf)
				}
			}
			if treeless && !ownSection && !inferred && key.Global() && lock.Plugin == "" {
				if _, known := configurator.Lookup(configurator.Provider(key.Provider)); !known {
					fmt.Fprintf(os.Stderr, "[%s] kept: the lockfile does not say this provider is from %s alone\n", escapeControl(key.Provider), name)
				}
			}
			if len(own) == 0 && !ownSection && !inferred {
				continue
			}
			label := key.Provider
			if !key.Global() {
				label += " (" + key.Workspace + ")"
			}
			rep, err := provisioning.PruneManagedReport(own, provisioning.LockBaseDir(lock, c.dir), false)
			done := rep.Pruned
			for _, r := range rep.RemovedRoots {
				removedRoots = append(removedRoots, fmt.Sprintf("[%s] removed empty directory %s", escapeControl(label), escapeControl(r)))
			}
			var refused *provisioning.PruneRefusedError
			if err != nil && !errors.As(err, &refused) {
				return pluginFail(1, "prune %s for %s: %s", escapeControl(label), name, escapeControl(err.Error()))
			}
			gone := map[string]bool{}
			for _, mf := range done {
				gone[mf.Kind+"\x00"+mf.Name+"\x00"+mf.Path] = true
				pruned = append(pruned, label+": "+filepathSlash(mf.Path))
			}
			previous := lock.Managed
			kept := lock.Managed[:0:0]
			for _, mf := range lock.Managed {
				if !gone[mf.Kind+"\x00"+mf.Name+"\x00"+mf.Path] {
					kept = append(kept, mf)
				}
			}
			lock.Managed = kept
			if refused != nil {
				failed = true
				fmt.Fprintf(os.Stderr, "[%s] kept: %s\n", escapeControl(label), escapeControl(refused.Error()))
			}
			// An inferred section goes only when this run emptied it: one that
			// was already empty says nothing about the plugin.
			retire := (ownSection || inferred && len(own) > 0 && len(lock.Managed) == 0) && refused == nil
			root := filepath.Join(c.dir, provisioning.BackupDirName)
			if retire {
				sweeps = append(sweeps, func() error { return provisioning.SweepBackups(root, key.Provider, key.Workspace, nil) })
				lf.RemoveProjection(key)
				retired = append(retired, key.Provider)
			} else {
				if inferred && refused == nil {
					fmt.Fprintf(os.Stderr, "[%s] kept: the lockfile does not say the rest of this section is from %s\n", escapeControl(label), name)
				}
				lf.SetProjection(key, lock)
				sweeps = append(sweeps, func() error {
					return provisioning.SweepLeftBackups(root, key.Provider, key.Workspace, previous, kept)
				})
			}
			changed = changed || len(done) > 0 || retire
		}
		if changed {
			if err := provisioning.WriteLockFile(lockPath, lf); err != nil {
				return pluginFail(1, "write lockfile: %s", escapeControl(err.Error()))
			}
			// No later sync sees these artifacts leave the lock.
			for _, sweep := range sweeps {
				if err := sweep(); err != nil {
					fmt.Fprintf(os.Stderr, "warning: stale copies not removed: %s\n", escapeControl(err.Error()))
				}
			}
		}
		for _, l := range pruned {
			fmt.Fprintf(c.out, "pruned %s\n", escapeControl(l))
		}
		for _, l := range removedRoots {
			fmt.Fprintln(c.out, l)
		}
		if failed {
			// Nothing after the prune is done: the next run retries the rest.
			return pluginFail(1, "%s was not removed: some of its files sit behind a symlink; fix that and run the command again", name)
		}
		// (3) the entry (reloaded: the disconnect saved the config) and the stored trees.
		fresh, err := clientconfig.Load(c.dir)
		if err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		fresh.RemovePlugin(name)
		// A provider retired from the lock alone leaves the connected agents
		// and its bindings with it (doDisconnectLocked does the same).
		// Only when no section of the provider is left, global or workspace:
		// one that stays (it holds other sources) keeps the agent connected.
		left := map[string]bool{}
		for _, key := range lf.Projections() {
			left[key.Provider] = true
		}
		retired = slices.DeleteFunc(retired, func(p string) bool { return left[p] })
		fresh.Agents = removeStrings(fresh.Agents, retired)
		for _, rp := range retired {
			delete(fresh.Workspaces, rp)
			delete(fresh.Scopes, rp)
		}
		// The binding and the unbound mode of every provider the plugin declared go
		// too (disconnect keeps them for a reconnect, but this provider is gone for
		// good): left behind they make the next load report a "no longer supported"
		// client whose files remove already pruned (#2199).
		for _, rp := range append(slices.Clone(providers), retired...) {
			delete(fresh.Clients, rp)
			delete(fresh.UnboundModes, rp)
		}
		if err := clientconfig.Save(c.dir, fresh); err != nil {
			return pluginFail(1, "%s", escapeControl(err.Error()))
		}
		gcStore(c, fresh)
		fmt.Fprintf(c.out, "Removed %s\n", name)
		c.emit(pluginResult{Name: name, Changed: true, Pruned: pruned})
		return 0
	})
	if rc == 0 {
		registerPluginProviders(os.Stderr)
	}
	return rc
}

func filepathSlash(p string) string {
	out := []byte(p)
	for i, b := range out {
		if b == '\\' {
			out[i] = '/'
		}
	}
	return string(out)
}
