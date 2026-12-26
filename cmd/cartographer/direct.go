package main

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpbridge"
)

// direct.go: the target of `call` and `mcp` from flags and environment, with or
// without a client config. Nothing here writes: no client config, no state
// file, no token file, no lock.
//
// A fixed-scope run (directMode) never reads the config, so a broken file does
// not block a CI job, and it never consults the token file either: the bearer
// is sent only for an explicit --token-env. CARTOGRAPHER_TOKENS is not read
// implicitly, because on a host that also runs the server it is the whole
// token table, and it would go to --url as a bearer.

// directFlags are the flags both commands register beside --provider.
type directFlags struct {
	URL           string
	TokenEnv      string
	CAFile        string
	AllowInsecure bool
	KBs           repeatedString
	// PickServer is set by call and watch: with several servers the run reaches
	// the one that serves the KB named (KBArg, else the first --kb).
	PickServer bool
	KBArg      string
}

// addDirectFlags registers --url, --token-env, --kb, --ca-file and
// --allow-insecure-http on fs. The token is read from the variable named; no
// flag takes a token.
func addDirectFlags(fs *flag.FlagSet) *directFlags {
	f := &directFlags{}
	fs.StringVar(&f.URL, "url", "", "server URL: run with no client config (also CARTOGRAPHER_SERVER_URL when no config file exists)")
	fs.StringVar(&f.TokenEnv, "token-env", "", "NAME of the environment variable that holds the bearer token (never the token itself)")
	fs.Var(&f.KBs, "kb", "KB to serve (repeatable, or comma-separated): with a client config it only narrows the folder's KBs")
	fs.StringVar(&f.CAFile, "ca-file", "", "PEM file of the private CA that signed the https:// server certificate")
	fs.BoolVar(&f.AllowInsecure, "allow-insecure-http", false, "accept a plain http:// server URL that is not loopback (the bearer token then travels in clear)")
	return f
}

// directMode is the one definition of a fixed-scope run: --url given, or no
// config file and CARTOGRAPHER_SERVER_URL set. With a config file the
// environment URL is ignored (it seeds a first `connect` only, D64): a
// different server needs --url.
func directMode(f *directFlags, home string) bool {
	if strings.TrimSpace(f.URL) != "" {
		return true
	}
	if strings.TrimSpace(os.Getenv("CARTOGRAPHER_SERVER_URL")) == "" {
		return false
	}
	return !configFileExists(home)
}

// configFileExists is false only when the file is absent: any other error
// (permissions, a directory) leaves the run a config run, which reports it.
func configFileExists(home string) bool {
	_, err := os.Stat(clientconfig.Path(home))
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

// target is what a session needs: the config (in memory only), the token, and
// the scope the flags ask for.
type target struct {
	Cfg   *clientconfig.Config
	Token string
	// Fixed is the scope of a fixed-scope run (mcpbridge.FixedScope); nil with a
	// config, where the bridge resolves the scope itself.
	Fixed *mcpbridge.Scope
	// Narrow is --kb of a config run, already checked against the resolved scope.
	Narrow []string
	// Plugins is true when the run loads the plugins of the client config: only
	// a config run does.
	Plugins bool
	// TokenErr is why the token file of a config run was not usable (unsafe
	// mode, symlink): call refuses it, mcp ignores it, as before.
	TokenErr error
	// View is Cfg seen as the server the run reaches.
	View *clientconfig.Config
	// Server is that server, when it was picked from several.
	Server string
}

const directInsecureHint = " (for call and mcp: pass --allow-insecure-http or set CARTOGRAPHER_ALLOW_INSECURE_HTTP=1)"

// routedDiscoveryTimeout bounds the one /health request of the discovery.
const routedDiscoveryTimeout = 10 * time.Second

// resolveTarget turns flags, environment and (maybe) the config into the
// target. provider and dir are those of a config run; a fixed-scope run needs
// neither.
func resolveTarget(f *directFlags, provider, dir string) (*target, error) {
	home, err := clientconfig.TargetDir()
	if err != nil {
		return nil, err
	}
	kbs, err := directKBNames(f.KBs)
	if err != nil {
		return nil, err
	}
	if directMode(f, home) {
		return resolveFixedTarget(f, kbs)
	}
	if strings.TrimSpace(os.Getenv("CARTOGRAPHER_SERVER_URL")) == "" && !configFileExists(home) {
		return nil, errors.New("no server: pass --url, set CARTOGRAPHER_SERVER_URL, or run cartographer connect")
	}
	return resolveConfigTarget(f, kbs, provider, dir)
}

// directKBNames flattens --kb: an empty name or `all` is refused (omit the
// flag to serve every KB the token reads).
func directKBNames(sel repeatedString) ([]string, error) {
	names := splitCommaList(sel)
	for _, n := range names {
		switch strings.TrimSpace(n) {
		case "":
			return nil, errors.New("--kb was given an empty name: pass a KB name, or omit --kb")
		case kbSelectionAll:
			return nil, errors.New("--kb all is not accepted here: omit --kb to serve every KB the token reads")
		}
	}
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	return names, nil
}

// tokenEnvValueLen is the length from which an unset --token-env argument is
// said to look like a pasted token rather than a variable name.
const tokenEnvValueLen = 24

// unsetTokenEnvError words an unset or empty --token-env variable for every
// subcommand that takes the flag (call, mcp, connect). It never prints the
// argument: a pasted token can pass the name check.
func unsetTokenEnvError(name string) error {
	msg := "the variable given to --token-env is unset or empty, so no bearer token would be sent: --token-env takes the NAME of a variable that holds the token"
	if len(name) >= tokenEnvValueLen {
		msg += "; the argument is long and looks like a token value, not a variable name"
	}
	return errors.New(msg)
}

// tokenFromEnv validates --token-env and reads it. An empty variable is an
// error that does not repeat the argument (a pasted token may pass the name
// check).
func tokenFromEnv(name string) (string, error) {
	if err := validateTokenEnvName(name); err != nil {
		return "", fmt.Errorf("--token-env: %w", err)
	}
	v := os.Getenv(name)
	if v == "" {
		// Never the argument: a pasted token can pass the name check.
		return "", unsetTokenEnvError(name)
	}
	return v, nil
}

func resolveFixedTarget(f *directFlags, kbs []string) (*target, error) {
	raw := strings.TrimSpace(f.URL)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("CARTOGRAPHER_SERVER_URL"))
	}
	// The KB is --kb: a kb parameter in the URL would meet the one every
	// request adds (the connect rule), and a password in it is a credential in
	// argv.
	if u, perr := url.Parse(raw); perr == nil {
		if u.Query().Has("kb") {
			return nil, fmt.Errorf("--url %s carries a kb query parameter: drop it and choose the KB with --kb <name>", u.Redacted())
		}
		if u.User != nil {
			if _, has := u.User.Password(); has {
				return nil, fmt.Errorf("--url %s carries a password: pass the token with --token-env <VAR>", u.Redacted())
			}
		}
	}
	cfg := &clientconfig.Config{
		ServerURL:         raw,
		ServerName:        "cartographer",
		AllowInsecureHTTP: f.AllowInsecure,
		CAFilePath:        f.CAFile,
	}
	t := &target{Cfg: cfg, View: cfg}
	if f.TokenEnv != "" {
		tok, err := tokenFromEnv(f.TokenEnv)
		if err != nil {
			return nil, err
		}
		cfg.Auth, cfg.Token, t.Token = true, clientconfig.EnvRefToken(f.TokenEnv), tok
	}
	sc := mcpbridge.FixedScope(kbs)
	t.Fixed = &sc
	if err := finishTarget(cfg, t.Token, true); err != nil {
		return nil, err
	}
	return t, nil
}

// configLoadError is a client config that could not be loaded: cmdMCP keeps
// its old exit code 1 for it.
type configLoadError struct{ err error }

func (e *configLoadError) Error() string { return e.err.Error() }
func (e *configLoadError) Unwrap() error { return e.err }

func resolveConfigTarget(f *directFlags, kbs []string, provider, dir string) (*target, error) {
	_, cfg, err := loadWorkspaceConfig()
	if err != nil {
		return nil, &configLoadError{err}
	}
	t := &target{Cfg: cfg, View: cfg, Plugins: true}
	// scoped is cfg as the bridge scopes the folder: every server's KBs.
	scoped := cfg
	if f.PickServer && len(cfg.ServerNames()) > 1 {
		perServer := cachedKBs(cfg)
		name := f.KBArg
		if name == "" && len(kbs) > 0 {
			name = kbs[0]
		}
		t.Server = pickServer(cfg, perServer, name)
		merged, qualified := clientconfig.KBNames(perServer)
		all := *cfg
		all.MergeServers(nil, merged, perServer)
		scoped = &all
		// A bare --kb that several servers serve is the picked server's.
		for i, kb := range kbs {
			if q := clientconfig.QualifiedName(t.Server, kb); qualified[q] != "" {
				kbs[i] = q
			}
		}
		fmt.Fprintf(os.Stderr, "server: %s\n", t.Server)
	}
	// In memory only: nothing below saves the config.
	if t.View, err = serverView(cfg, t.Server); err != nil {
		return nil, err
	}
	if f.AllowInsecure {
		t.View.AllowInsecureHTTP = true
	}
	if f.CAFile != "" {
		t.View.CAFilePath = f.CAFile
	}
	// The bridge builds its own views from the list.
	for i := range cfg.Servers {
		if cfg.Servers[i].Name == t.Server {
			cfg.Servers[i].AllowInsecureHTTP, cfg.Servers[i].CAFile = t.View.AllowInsecureHTTP, t.View.CAFilePath
		}
	}
	if f.TokenEnv != "" {
		tok, err := tokenFromEnv(f.TokenEnv)
		if err != nil {
			return nil, err
		}
		t.View.Auth, t.View.Token, t.Token = true, clientconfig.EnvRefToken(f.TokenEnv), tok
	} else {
		// As before: call refuses an unusable token file (TokenErr), mcp ignores
		// it and lets each request report the missing token.
		t.Token, t.TokenErr = resolveTokenErr(t.View)
	}
	if len(kbs) > 0 {
		// --kb only narrows: the resolved scope keeps its read-only KBs, its
		// binding and everything a sibling adds (Scope.Narrow).
		if _, err := mcpbridge.Resolve(scoped, provider, dir).Narrow(kbs, scoped.KnownKBs); err != nil {
			return nil, err
		}
		t.Narrow = kbs
	}
	// A config run keeps what it did before: a server that is down, not routed or
	// refused by the transport gate is reported by each request, not at start-up
	// (strict false). Only an explicit --ca-file that cannot be read is fatal.
	if f.CAFile != "" {
		if err := registerServerCA(t.View); err != nil {
			return nil, caFlagError(t.View, err)
		}
	}
	if err := finishTarget(t.View, t.Token, false); err != nil {
		return nil, err
	}
	return t, nil
}

// pickServer is the server call and watch reach for name: the one a qualified
// name says, else the first of the list that serves it, else the first. Here a
// name several servers serve is not an error.
func pickServer(cfg *clientconfig.Config, perServer map[string][]string, name string) string {
	names := cfg.ServerNames()
	if s, _, ok := clientconfig.SplitQualified(name); ok && slices.Contains(names, s) {
		return s
	}
	for _, s := range names {
		if slices.Contains(perServer[s], name) {
			return s
		}
	}
	return names[0]
}

// kbServer is the view of the server that serves the KB a command names, and
// the KB's name there. server is --server and decides when given; without a
// name, or for one no server lists, it is the first server.
func kbServer(cfg *clientconfig.Config, server, name string) (*clientconfig.Config, string, error) {
	if s, kb, ok := clientconfig.SplitQualified(name); ok && slices.Contains(cfg.ServerNames(), s) {
		if server != "" && server != s {
			return nil, "", fmt.Errorf("%s is a KB of the server %s, not of --server %s", name, s, server)
		}
		server, name = s, kb
	} else if server == "" && name != "" && len(cfg.ServerNames()) > 1 {
		s, _, err := cfg.Resolve(name, cachedKBs(cfg))
		if err != nil {
			return nil, "", err
		}
		server = s
	}
	view, err := serverView(cfg, server)
	if err != nil {
		return nil, "", err
	}
	if view != cfg {
		if err := registerServerCA(view); err != nil {
			return nil, "", err
		}
	}
	return view, name, nil
}

// loopbackView is the first server of the list on this machine, nil if none is.
func loopbackView(cfg *clientconfig.Config) *clientconfig.Config {
	for _, s := range cfg.ServerNames() {
		if view, err := serverView(cfg, s); err == nil && isLoopbackURL(view.ServerURL) {
			return view
		}
	}
	return nil
}

// finishTarget is what both runs share: the CA for the host, the transport
// gate, and the routed path learned from /health (in memory) when the config
// records none. It also fixes a hand-written config that has server.url and no
// state file.
//
// mcp exec and the plugin runner still need a recorded routed path: they call
// NoRoutedEndpointError themselves, and are out of scope here.
//
// strict is a fixed-scope run: every failure is returned. A config run
// (strict false) only tries the discovery and leaves a failure to the requests.
func finishTarget(cfg *clientconfig.Config, token string, strict bool) error {
	if strict {
		if err := registerServerCA(cfg); err != nil {
			return caFlagError(cfg, err)
		}
	}
	if err := client.CheckServerURL(cfg.ServerURL, cfg.InsecureHTTPAllowed()); err != nil {
		if !strict {
			return nil
		}
		if strings.Contains(err.Error(), "plain http://") {
			return errors.New(err.Error() + directInsecureHint)
		}
		return err
	}
	if cfg.ServerRoutedPath != "" {
		return nil
	}
	h, err := client.New(cfg.ServerURL, token).WithInsecureHTTP(cfg.InsecureHTTPAllowed()).Health(routedDiscoveryTimeout)
	if err != nil {
		if !strict {
			return nil
		}
		if token == "" && errors.Is(err, client.ErrUnauthorized) {
			// A fixed-scope run sends a bearer only for an explicit --token-env.
			return fmt.Errorf("%w (no token was sent: pass --token-env <VAR>)", err)
		}
		return err
	}
	if !h.Routed() {
		if !strict {
			return nil
		}
		return clientconfig.NoRoutedEndpointError(cfg)
	}
	cfg.ServerRoutedPath = h.RoutedPath
	return nil
}

// caFlagError words a CA file failure, naming --ca-file when no config file
// gave the path.
func caFlagError(cfg *clientconfig.Config, err error) error {
	var cae *client.CAFileError
	if errors.As(err, &cae) {
		if cae.Source == "server.ca_file" && cfg.SourcePath() == "" {
			cae.Source = "--ca-file"
		}
		return errors.New(caFileProblem(cae) + ": " + err.Error())
	}
	return err
}

// fixedRun is directMode before the flag set is resolved: it answers whether
// the run needs a --provider. A home that cannot be found leaves it a config
// run unless --url was given.
func fixedRun(f *directFlags) bool {
	if strings.TrimSpace(f.URL) != "" {
		return true
	}
	home, err := clientconfig.TargetDir()
	if err != nil {
		return false
	}
	return directMode(f, home)
}

// directFlagsUsed is the flags of a fixed-scope run as a command line, for the
// hint of describeTools: --url and --kb as given, --token-env as the
// placeholder <VAR> (the argument is never echoed).
func directFlagsUsed(f *directFlags) string {
	var parts []string
	if u := strings.TrimSpace(f.URL); u != "" {
		if pu, err := url.Parse(u); err == nil {
			u = pu.Redacted()
		}
		parts = append(parts, "--url "+u)
	}
	if f.TokenEnv != "" {
		// Never the argument: a pasted token can pass the name check.
		parts = append(parts, "--token-env <VAR>")
	}
	for _, k := range splitCommaList(f.KBs) {
		parts = append(parts, "--kb "+k)
	}
	return strings.Join(parts, " ")
}
