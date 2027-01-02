package main

// connect on a client file with several servers, or one that gains its second:
// it sets one entry of servers: and leaves the writing to sync, which already
// merges the servers, holds the ones that do not answer and writes nothing
// before every manifest is in hand.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/defaults"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// connectTarget is the server of existing that the flags of a connect mean: the
// view whose settings they override (nil for a server to add). With no
// --server-name it is the first, which a --server-url moves (D73) only while it
// is the only one.
func connectTarget(existing *clientconfig.Config, name, serverURL string, urlGiven bool) (view *clientconfig.Config, add bool, err error) {
	names := existing.ServerNames()
	switch {
	case name == "":
		same := func(u string) string { return strings.TrimRight(defaults.MigrateLegacyMCPURL(u), "/") }
		if len(names) > 1 && urlGiven && same(serverURL) != same(existing.ServerURL) {
			return nil, false, fmt.Errorf("the client file lists several servers (%s): add it with --server-name <name>, or name the one --server-url moves", strings.Join(names, ", "))
		}
		return existing, false, nil
	case slices.Contains(names, name):
		view, err = existing.ForServer(name)
		return view, false, err
	case !urlGiven:
		return nil, false, fmt.Errorf("no server named %q (the servers are %s): pass --server-url to add it", name, strings.Join(names, ", "))
	}
	return nil, true, nil
}

// putConnectServer sets the server opts describes in cfg's list, validated, and
// returns its view. Nothing is written.
func putConnectServer(cfg *clientconfig.Config, opts connectOptions) (*clientconfig.Config, error) {
	if !opts.AddServer && !slices.Contains(cfg.ServerNames(), opts.Name) {
		return nil, fmt.Errorf("the client file lists several servers and none is named %q: add it with --server-name", opts.Name)
	}
	err := cfg.PutServer(clientconfig.Server{Name: opts.Name, URL: opts.ServerURL, Auth: opts.Auth, Token: opts.Token,
		AllowInsecureHTTP: opts.AllowInsecureHTTP, CAFile: opts.CAFile})
	if err != nil {
		return nil, err
	}
	if err := registerServerCA(cfg); err != nil {
		return nil, err
	}
	return cfg.ForServer(opts.Name)
}

// listedKBs is every server's KBs as this connect knows them (the cache, and for
// server what it just answered), with where each merged name lives.
func listedKBs(cfg *clientconfig.Config, server string, facts serverFacts) (perServer map[string][]string, names []string, home map[string]serverKB) {
	perServer = cachedKBs(cfg)
	if facts.Listed {
		perServer[server] = facts.Names
	}
	names, home = kbHome(perServer, cachedAncestors(cfg))
	return perServer, names, home
}

// otherServersKBs are the names of bound that are not server's. A bare name two
// servers serve stays as typed: sync holds it, it is never re-pointed.
func otherServersKBs(cfg *clientconfig.Config, server string, perServer map[string][]string, bound []string) []string {
	var out []string
	for _, n := range bound {
		if s, _, err := cfg.Resolve(n, perServer); err != nil || s != server {
			out = append(out, n)
		}
	}
	return out
}

// spelledFor is kbs, bare names of server, as a binding stores them.
func spelledFor(server string, home map[string]serverKB, kbs []string) []string {
	var out []string
	for _, kb := range kbs {
		if _, _, ok := clientconfig.SplitQualified(kb); !ok {
			if q := clientconfig.QualifiedName(server, kb); home[q].KB != "" {
				kb = q
			}
		}
		out = append(out, kb)
	}
	return out
}

// listedSelection turns a --kb choice, which is about server only, into the
// provider's whole binding: what it received from the other servers stays.
// follow says to record kbs: all.
func listedSelection(cfg *clientconfig.Config, server, provider string, facts serverFacts, selected []string, all bool) (names []string, follow bool) {
	perServer, merged, home := listedKBs(cfg, server, facts)
	bound, explicit := cfg.BoundOwnKBs(provider)
	if all {
		if !explicit {
			return nil, true
		}
		selected = perServer[server]
	}
	var keep []string
	switch {
	case explicit:
		keep = otherServersKBs(cfg, server, perServer, bound)
	case cfg.HasAgent(provider):
		for _, n := range merged {
			if home[n].Server != server {
				keep = append(keep, n)
			}
		}
	}
	return appendUnique(keep, spelledFor(server, home, selected)...), false
}

// listedWorkspaceSelection is listedSelection for the binding of one folder.
func listedWorkspaceSelection(cfg *clientconfig.Config, server, provider, path string, facts serverFacts, selected []string) []string {
	perServer, _, home := listedKBs(cfg, server, facts)
	var keep []string
	if old, ok := cfg.StoredWorkspace(provider, path); ok {
		keep = otherServersKBs(cfg, server, perServer, old.OwnKBs())
	}
	return appendUnique(keep, spelledFor(server, home, selected)...)
}

// connectListed saves the list and the bindings, then syncs.
func connectListed(opts connectOptions, cfg *clientconfig.Config) (connectResult, error) {
	res := connectResult{Providers: opts.Providers, Synced: true}
	for _, p := range opts.Providers {
		cfg.AddAgent(p)
	}
	if opts.Name == cfg.ServerName {
		cfg.Assigned("server.url", "server.name", "server.token")
	}
	if opts.AddServer {
		prefix := ""
		if opts.DryRun {
			prefix = "[dry-run] would have "
		}
		fmt.Fprintf(opts.out(), "%sadded server %s (%s)\n", prefix, opts.Name, escapeControl(clientconfig.PublicURL(opts.ServerURL)))
	}
	run := syncOptions{DryRun: opts.DryRun, Locked: true, Streams: syncStreams{Out: opts.Out, Err: opts.Out}}
	var before []byte
	if !opts.DryRun {
		// The single-server form is rewritten here, with its backup.
		if !*opts.FileWarned {
			_, *opts.FileWarned = realignClientConfig(opts.Dir)
		}
		var err error
		if before, err = os.ReadFile(clientconfig.Path(opts.Dir)); err != nil {
			return res, err
		}
		if err := saveKeepingForm(opts.errw(), opts.Dir, cfg, opts.FileWarned); err != nil {
			return res, err
		}
		if cfg, err = clientconfig.Load(opts.Dir); err != nil {
			return res, err
		}
		view, err := cfg.ForServer(opts.Name)
		if err != nil {
			return res, err
		}
		if err := syncServerTokenFile(opts.errw(), opts.Dir, view); err != nil {
			return res, err
		}
	}
	run.ClientFileWarned = opts.FileWarned != nil && *opts.FileWarned
	synced, err := runSync(opts.Dir, cfg, run)
	if errors.Is(err, provisioning.ErrSignature) && before != nil {
		// A wrong pin is not kept, as with one server (#1282).
		if rerr := clientconfig.RestoreFile(opts.Dir, before); rerr != nil {
			return res, errors.Join(err, rerr)
		}
		return res, err
	}
	if err != nil {
		if opts.DryRun {
			return res, err
		}
		return res, fmt.Errorf("%w\nthe server list is saved in %s: fix the cause and run `cartographer sync`", err, clientconfig.Path(opts.Dir))
	}
	res.Applied = synced.Applied
	res.Skipped = markUnusable(synced.Refused, synced.UnusableConfig)
	res.CorruptMCP = synced.CorruptMCP
	if !opts.DryRun {
		res.SyncExit = syncUnreadableExit(os.Stderr, synced)
	}
	return res, nil
}

// syncServerTokenFile is syncTokenFile for the server view is the view of.
func syncServerTokenFile(w io.Writer, dir string, view *clientconfig.Config) error {
	server := view.TokenServer()
	if !view.Auth || view.Token == "" {
		return removeTokenFile(w, w, dir, server, "", false)
	}
	if view.LiteralToken() == "" {
		if tok := os.Getenv(view.TokenEnv()); tok != "" {
			return clientconfig.WriteServerToken(dir, server, tok)
		}
	}
	return nil
}

// serverReadingTokenFile is the listed server that still reads the token file
// under name, or "" when none does: a rename the config has not saved yet
// leaves TokenFileFrom pointing at the old name (AC-no-lost-data-12). The names
// are compared the way a file system reads them, case folded where it folds there.
func serverReadingTokenFile(cfg *clientconfig.Config, name string) string {
	for _, s := range cfg.ServerNames() {
		from := cfg.TokenFileFrom(s)
		if from == "" || from == s {
			continue
		}
		if configurator.SameSegment(from, name) {
			return s
		}
	}
	return ""
}

// removeTokenFile deletes dir's token file of server and says so, $variable when
// the server has authentication on; the token is never printed (AC-no-lost-data-13).
func removeTokenFile(out, errw io.Writer, dir, server, variable string, dryRun bool) error {
	path := clientconfig.ServerTokenPath(dir, server)
	if _, err := os.Lstat(path); err != nil {
		return nil
	}
	if dryRun {
		fmt.Fprintf(out, "[dry-run] would remove the token file %s\n", path)
		return nil
	}
	if err := clientconfig.RemoveServerToken(dir, server); err != nil {
		return err
	}
	if variable != "" {
		fmt.Fprintf(errw, "warning: removed the token file %s: the server reads $%s, which an unattended run needs\n", path, variable)
		return nil
	}
	fmt.Fprintf(errw, "warning: removed the token file %s\n", path)
	return nil
}

// probeClientFor is the client a probe made before anything is written talks through:
// no file token for a server being added, whose file may be a leftover or another server's (AC-no-lost-data-12).
func probeClientFor(view *clientconfig.Config, adding bool) *client.MCPClient {
	if adding && view.Auth && view.LiteralToken() == "" && os.Getenv(view.TokenEnv()) == "" {
		return client.New(view.ServerURL, "").WithInsecureHTTP(view.InsecureHTTPAllowed()).WithTokenEnv(view.TokenEnv())
	}
	return serverClient(view)
}

// laterView is the view of the server of the list opts connects to when that is
// not the first: its token variable and file are its own, so it is never probed
// with the settings as typed, which are read as the first server's. nil else.
func laterView(opts connectOptions) (*clientconfig.Config, error) {
	if opts.Dir == "" {
		return nil, nil
	}
	cfg, err := loadConfigForWrite(opts.Dir)
	if err != nil || !opts.AddServer && len(cfg.ServerNames()) < 2 {
		return nil, err
	}
	view, err := putConnectServer(cfg, opts)
	if err != nil || view.TokenServer() == "" {
		return nil, err
	}
	return view, nil
}

// connectFacts is enumerateKBs for the server opts connects to.
func connectFacts(opts connectOptions) (serverFacts, error) {
	view, err := laterView(opts)
	if err != nil {
		return serverFacts{}, err
	}
	if view != nil {
		return factsFrom(probeClientFor(view, opts.AddServer))
	}
	return enumerateKBs(opts.ServerURL, opts.Auth, opts.Token, opts.insecureHTTPAllowed())
}

// formTarget is connectTarget on what the form says, with several servers: the
// first server's name, not given as a flag, means no --server-name, and its
// token setting, left as prefilled, never goes to another.
func formTarget(loaded *clientconfig.Config, opts connectOptions, named bool) (connectOptions, error) {
	if loaded == nil || len(loaded.ServerNames()) < 2 {
		return opts, nil
	}
	name := opts.Name
	if name == loaded.ServerName && !named {
		name = ""
	}
	view, add, err := connectTarget(loaded, name, opts.ServerURL, true)
	if err != nil {
		return opts, err
	}
	opts.AddServer = add
	if name == "" {
		opts.Name = loaded.ServerName
	}
	if opts.Name != loaded.ServerName && opts.Token == loaded.Token {
		opts.Token = clientconfig.EnvRefToken(clientconfig.DefaultTokenEnv)
		if view != nil {
			opts.Token = view.Token
		}
	}
	return opts, nil
}
