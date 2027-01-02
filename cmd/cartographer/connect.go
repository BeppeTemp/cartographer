package main

import (
	"bufio"
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	xterm "github.com/charmbracelet/x/term"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/defaults"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/service"
)

type repeatedString []string

func (r *repeatedString) String() string         { return strings.Join(*r, ",") }
func (r *repeatedString) Set(value string) error { *r = append(*r, value); return nil }

// splitCommaList flattens a repeatable flag that also accepts comma-separated
// values, so --kb a --kb b and --kb a,b are the same selection. An empty
// element is preserved rather than dropped: `--kb ""` asked for something and
// the caller must be able to reject it, not silently receive "nothing given".
func splitCommaList(values []string) []string {
	var out []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			out = append(out, strings.TrimSpace(part))
		}
	}
	return out
}

// kbSelectionAll is the sentinel that selects every mounted KB. A provider
// connect binds with it records the `kbs: all` marker (clientconfig BindAll),
// which follows the server; only a workspace binding, which is fail-closed,
// keeps the names mounted now.
const kbSelectionAll = "all"

// isAllSelection reports whether the --kb (or form) choice is the sentinel.
func isAllSelection(selection []string) bool {
	return len(selection) == 1 && selection[0] == kbSelectionAll
}

// resolveKBSelection turns the operator's --kb (or form) choice into the list
// of KBs this connect may deliver, validated against what the server actually
// mounts (D190).
//
// selection empty is "not chosen", which is an error with two or more KBs
// mounted: defaulting to all of them is the over-exposure this exists to close,
// and it is sticky, because "all known" silently grows with the server.
func resolveKBSelection(selection, mounted []string, listed bool) ([]string, error) {
	if len(selection) == 0 {
		switch {
		case !listed || len(mounted) == 0:
			// The server did not answer, or mounts nothing: there is no
			// catalogue to narrow and nothing to materialize either.
			return nil, nil
		case len(mounted) == 1:
			return append([]string(nil), mounted...), nil
		default:
			return nil, fmt.Errorf("this server mounts %d KBs (%s): choose which ones this client receives with --kb <name> (repeatable, or comma-separated), or --kb all",
				len(mounted), strings.Join(mounted, ", "))
		}
	}

	if len(selection) == 1 && selection[0] == kbSelectionAll {
		if !listed {
			return nil, fmt.Errorf("--kb all needs the server's KB list, which could not be read: name the KBs explicitly")
		}
		return append([]string(nil), mounted...), nil
	}

	seen := map[string]bool{}
	var out []string
	for _, name := range selection {
		if name == "" {
			return nil, fmt.Errorf("--kb was given an empty name: pass a KB name, or --kb all")
		}
		if name == kbSelectionAll {
			return nil, fmt.Errorf("--kb all cannot be combined with a KB name: it already means every mounted KB")
		}
		if listed && !slices.Contains(mounted, name) {
			if len(mounted) == 0 {
				return nil, fmt.Errorf("--kb %q: this server mounts no KB", name)
			}
			return nil, fmt.Errorf("--kb %q: this server mounts %s", name, strings.Join(mounted, ", "))
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

// probeTimeout bounds probeServer's anonymous reachability probe (D64; the
// authenticated /health call that follows takes the client's own timeout): short enough
// that a down server fails fast in the interactive form/CLI, well under the
// client package's normal 30s HTTP timeout used for the real sync_pull calls.
const probeTimeout = 5 * time.Second

type probeState int

const (
	// probeReady is zero so existing asynchronous success messages that do not
	// carry an explicit state remain successful.
	probeReady probeState = iota
	probeUnreachable
	probeNoKB
)

// probeServer checks /health before writing anything to disk. It distinguishes
// an unreachable server, a reachable server with no mounted KB, and a usable
// server. Health parsing accepts pre-D84 servers: without ready, only an
// explicitly present empty kbs list is treated as no KB.
func probeServer(opts connectOptions) (probeState, error) {
	token := ""
	if opts.Auth {
		token = tokenSpecValue(opts.Token)
	}
	view, err := laterView(opts)
	if err != nil {
		return probeUnreachable, err
	}
	c := client.New(opts.ServerURL, token).WithInsecureHTTP(opts.insecureHTTPAllowed())
	if view != nil {
		c = probeClientFor(view, opts.AddServer)
	}
	health, err := c.Health(probeTimeout)
	if err != nil {
		return probeUnreachable, err
	}
	if health.Ready != nil && !*health.Ready {
		return probeNoKB, nil
	}
	if health.Ready == nil && health.KBs != nil && len(*health.KBs) == 0 {
		return probeNoKB, nil
	}
	return probeReady, nil
}

// probeErrorMessage renders a probe result for display, distinguishing the
// first-KB onboarding case from auth and network failures.
func probeErrorMessage(state probeState, err error) string {
	if state == probeNoKB {
		return "server is up but no KB is mounted — create one with: cartographer kb create <name> --remote <url> " +
			"(or --no-remote for a local-only KB that is neither backed up nor synchronized), then: cartographer service restart"
	}
	if errors.Is(err, client.ErrUnauthorized) {
		return fmt.Sprintf("server reached but the token was rejected (check Token env var / Auth): %v", err)
	}
	if client.IsPlainHTTP(err) {
		return fmt.Sprintf("the server answered but speaks plain HTTP on that port: %v", err)
	}
	if re := (*client.RemoteError)(nil); errors.As(err, &re) && !isTransportErr(err) {
		return fmt.Sprintf("the server answered but the probe failed: %v", err)
	}
	if isUnknownAuthority(err) {
		return fmt.Sprintf("%v%s", err, unknownAuthorityHint)
	}
	if isSlowErr(err) {
		return fmt.Sprintf("%s: %v", slowServerText, err)
	}
	return fmt.Sprintf("server unreachable: %v", err)
}

// unknownAuthorityHint is appended to a failure whose cause is a server
// certificate no CA of this machine signed. "accepts", not "trusts": the text
// is printed, never written to a client file.
const unknownAuthorityHint = "; the server's certificate is not signed by a CA this machine accepts: pass --ca-file <pem> to connect, or set CARTOGRAPHER_CA_FILE"

// isUnknownAuthority reports whether err comes from a TLS handshake that found
// no root for the server's certificate. The macOS system verifier fails with an
// untyped error ("certificate is not trusted") inside a
// *tls.CertificateVerificationError, so that type counts too, unless its cause
// is a wrong name or an expired or otherwise invalid certificate: a CA file
// would not fix those.
func isUnknownAuthority(err error) bool {
	var ua x509.UnknownAuthorityError
	if errors.As(err, &ua) {
		return true
	}
	var cv *tls.CertificateVerificationError
	if !errors.As(err, &cv) {
		return false
	}
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	return !errors.As(cv.Err, &he) && !errors.As(cv.Err, &ci)
}

// isLoopbackURL reports whether rawURL's host is loopback (client.IsLoopbackHost) —
// used to decide whether an unreachable server is plausibly this machine's
// own cartographer service (worth offering to install), as opposed to a
// remote server the user doesn't control.
func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return client.IsLoopbackHost(u.Hostname())
}

// shouldOfferServiceInstall decides whether cmdConnect should offer to
// install+start the local cartographer service after a failed probe: the
// server URL must be loopback, and no service may be installed yet: one that is
// installed and still unreachable is running with a wrong port or firewalled
// (installing again wouldn't help) or was stopped on purpose, which a reinstall
// would silently undo.
func shouldOfferServiceInstall(loopback bool, installed bool) bool {
	return loopback && !installed && connectServiceBackend() != service.BackendNone
}

// connectOffersInstall is the decision cmdConnect takes once a loopback server
// did not answer: a denied health probe (a sandbox without network access)
// means the server was never measured, so it is neither offered an install nor
// reported as down (#2165).
func connectOffersInstall(st service.Status) bool {
	return st.HealthSkipReason != service.HealthSkipDenied && shouldOfferServiceInstall(true, st.Installed)
}

// connectServiceBackend is the backend an install would use; a seam for tests.
var connectServiceBackend = func() service.Backend { return service.NewManager().Backend() }

// connectPull is the sync_pull step of connect; a test replaces it to keep a
// connect on the default endpoint off a local server (#2852).
var connectPull = manifestsForProjections

// installService installs the service and prints Install's warnings (a cron
// host without a running crond must hear that the server will not survive a
// reboot).
var installService = func(mgr *service.Manager, opts service.InstallOptions) error {
	warnings, err := mgr.Install(opts)
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "Warning:", escapeControl(w))
	}
	return err
}

// installedForeignListenerError names the probed address (the health listener
// when TLS is on), not the public one.
func installedForeignListenerError(st service.Status) error {
	return fmt.Errorf("service installed but %s", foreignListenerLine(st.ProbeTarget()))
}

// installServiceAndWaitHealthy installs+starts the local cartographer
// service with default options (mirroring `cartographer service install`
// with no flags) and polls its /health endpoint until it responds or
// timeout elapses. Returns the first error encountered (install failure, or
// "still unhealthy after timeout").
func installServiceAndWaitHealthy(mgr *service.Manager, timeout time.Duration) error {
	if err := installService(mgr, service.InstallOptions{DataDir: defaultDataDir(), HTTPAddr: defaults.DefaultListenAddress}); err != nil {
		return fmt.Errorf("service install: %w", err)
	}

	deadline := time.Now().Add(timeout)
	for {
		st, err := mgr.Status("")
		if err == nil && st.Healthy {
			return nil
		}
		// Waiting out the timeout cannot help: the probe never ran (#2165).
		if err == nil && st.HealthSkipReason == service.HealthSkipDenied {
			return fmt.Errorf("service installed but its health was not checked: %s", service.DeniedMessage(st.HTTPAddr))
		}
		if time.Now().After(deadline) {
			if err == nil && st.ForeignListener {
				return installedForeignListenerError(st)
			}
			return fmt.Errorf("service installed but not healthy after %s", timeout)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// promptYesNo prints prompt, reads a line from stdin, and reports whether the
// (trimmed, case-insensitive) answer is "y"/"yes". Anything else — including
// a blank line — is "no", the safe default.
func promptYesNo(prompt string) bool {
	fmt.Fprint(os.Stdout, prompt)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes"
}

// isTerminal reports whether the file descriptor fd is attached to a
// terminal. It is a var, not a plain function call, so tests can substitute
// it to force TTY on/off without a real terminal (see connect_test.go).
var isTerminal = func(fd uintptr) bool {
	return xterm.IsTerminal(fd)
}

// connectFormFlagNames are the `connect` flags the interactive form
// (connectform.go) collects itself: server URL, name, auth, token env. If the
// user passed any of these explicitly, cmdConnect treats that as an explicit
// choice and skips the form even in a TTY. Behavior flags (--dry-run) are
// orthogonal to the form and don't suppress it.
var connectFormFlagNames = map[string]bool{
	"server-url":          true,
	"server-name":         true,
	"auth":                true,
	"allow-insecure-http": true,
	"ca-file":             true,
	"token-env":           true,
	"agents":              true,
}

// wantsConnectForm decides whether cmdConnect should open the interactive
// connect form: true iff noInput is false, none of the form flags
// (connectFormFlagNames) were passed explicitly on fs, and both stdin and
// stdout are a TTY (isTerminal, injectable for tests). fs must already have
// been Parse'd.
func wantsConnectForm(fs *flag.FlagSet, noInput bool) bool {
	if noInput {
		return false
	}
	formFlagPassed := false
	fs.Visit(func(f *flag.Flag) {
		if connectFormFlagNames[f.Name] {
			formFlagPassed = true
		}
	})
	if formFlagPassed {
		return false
	}
	return isTerminal(os.Stdin.Fd()) && isTerminal(os.Stdout.Fd())
}

// connectSettings holds the connect parameters that live in .cartographer.yaml
// and follow flag > config > default precedence.
type connectSettings struct {
	ServerURL string
	Auth      bool
	// Token is the token spec (`token` in .cartographer.yaml): "${NAME}" or a
	// literal. Only a literal already in the file reaches here as a literal:
	// no flag takes one, so a token never lands in argv (D906).
	Token string
	Name  string
}

// validateTokenEnvName refuses a --token-env or form value that is not the NAME
// of an environment variable. It is stored as ${<value>}: `$MY_TOKEN`, `my-token`
// or a pasted token became a literal bearer token (a 401), and a pasted token
// was saved in clear text in the file. The value is never echoed: it may be the
// token itself.
func validateTokenEnvName(v string) error {
	if clientconfig.IsEnvRef(clientconfig.EnvRefToken(v)) {
		return nil
	}
	return fmt.Errorf("not an environment variable name (letters, digits and _, not starting with a digit): give the NAME of the variable that holds the token, without a leading $, never the token itself")
}

// resolveConnectSettings applies flag > config > default precedence for the
// settings persisted in .cartographer.yaml. A form flag NOT passed explicitly
// (absent from passed) inherits the value already in existing rather than the
// hard-coded flag default — so a bare `connect <agent>` on a machine already
// pointed at a remote server never silently rewrites server.url/auth/token
// to the local default / auth:false. existing is nil on a first-ever
// connect, where the flag defaults (and Name "cartographer") apply as-is. The
// interactive form, when opened, overrides ServerURL/Auth/Token afterwards with
// the user's input.
func resolveConnectSettings(passed map[string]bool, flagURL string, flagAuth bool, flagTokenEnv string, existing *clientconfig.Config) connectSettings {
	s := connectSettings{
		ServerURL: flagURL,
		Auth:      flagAuth,
		Token:     clientconfig.EnvRefToken(flagTokenEnv),
		Name:      "cartographer",
	}
	if existing == nil {
		// A first connect with no --server-url honours CARTOGRAPHER_SERVER_URL,
		// as the interactive form does through clientconfig.Default() and as
		// docs/deployment.md promises: a scripted `connect --no-input` on a new
		// machine otherwise targets the local default, defers the sync as
		// "server unreachable" and exits 0. An explicit flag still wins.
		if !passed["server-url"] {
			s.ServerURL = clientconfig.Default().ServerURL
		}
		return s
	}
	if existing.ServerName != "" {
		s.Name = existing.ServerName
	}
	if !passed["server-url"] && existing.ServerURL != "" {
		s.ServerURL = existing.ServerURL
	}
	if !passed["auth"] {
		s.Auth = existing.Auth
	}
	if !passed["token-env"] && existing.Token != "" {
		s.Token = existing.Token
	}
	return s
}

// cmdConnect generates the MCP client config (HTTP transport only, D37) for
// the requested agent provider(s) — default "all" = every agent
// detected on this machine (internal/agents.Detect) — materializes skills via
// sync_pull, and records the connection in .cartographer.yaml.
//
// If the server is unreachable, the MCP configs are still written and
// .cartographer.yaml still updated; skill materialization is skipped with a
// warning (exit 0) — run `cartographer sync` once the server is up.
//
// If none of the form flags (--server-url/--auth/--token-env) were
// passed explicitly and both stdin and stdout are a TTY, cmdConnect opens the
// interactive connect form (connectform.go)
// instead of using the flag defaults — pass --no-input to force the
// non-interactive behavior regardless of TTY.
func cmdConnect(args []string) int {
	var target string

	fs := flag.NewFlagSet("connect", flag.ExitOnError)
	serverURL := fs.String("server-url", defaults.DefaultMCPURL, "Cartographer server URL")
	serverName := fs.String("server-name", "", "Server of the client file to connect: a name not listed yet adds the server (with --server-url); default the first")
	auth := fs.Bool("auth", false, "Enable bearer-token auth in generated configs")
	tokenEnv := fs.String("token-env", "CARTOGRAPHER_TOKENS", "Env var holding the bearer token")
	dryRun := fs.Bool("dry-run", false, "Print what would be written without writing")
	autoTrust := fs.Bool("auto-trust", false, "Removed (D906): accepted and ignored")
	var pinKeys repeatedString
	fs.Var(&pinKeys, "pin-key", "Pin a KB Ed25519 public key as KB=PUBLIC_KEY (repeatable)")
	var unpinKeys repeatedString
	fs.Var(&unpinKeys, "unpin-key", "Remove the pinned public keys of a KB (repeatable); applied before --pin-key, an unknown KB is an error")
	noInput := fs.Bool("no-input", false, "Never open the interactive form, even in a TTY")
	agentsCSV := fs.String("agents", "", "Comma-separated agent subset: claude,codex")
	var kbSel repeatedString
	fs.Var(&kbSel, "kb", "KB this client may receive (repeatable, or comma-separated; 'all' records kbs: all and follows every KB the server mounts, now and later)")
	noLineage := fs.Bool("no-lineage", false, "With --kb: follow no lineage relation (the KBs the named ones depend on)")
	var excludeKBs repeatedString
	fs.Var(&excludeKBs, "exclude", "With --kb: KBs lineage must not bring (repeatable, or comma-separated)")
	allowInsecure := fs.Bool("allow-insecure-http", false, "Accept a plain http:// server URL that is not loopback (the bearer token then travels in clear)")
	caFile := fs.String("ca-file", "", "PEM file of the private CA that signed the https:// server certificate (persisted as servers[].ca_file; trusted for the server host only)")
	accessFlag := fs.String("access", "", "Connection profile: read-min (read-only, minimal tool list; routed server only). Empty keeps the persisted value; clear it by removing providers.<provider>.access and providers.<provider>.tools")
	workspaceFlag := fs.String("workspace", "", "Project the selected KBs into this repository instead of the global catalogue (D193)")
	var pluginSrcs repeatedString
	fs.Var(&pluginSrcs, "plugin", "Install a plugin (git URL[@ref] or folder) before the agents are resolved (repeatable)")
	noTray := fs.Bool("no-tray", false, "Do not install the status icon (tray); remembered until 'service tray install'")
	approvePlugins := fs.Bool("approve-plugins", false, "Approve the plugins installed by this run, after printing what each one runs")
	if code := bindTargetPositional("connect", parseFlagsAnywhere(fs, args), &target); code != 0 {
		return code
	}
	warnRemovedAutoTrust(*autoTrust)
	if err := validateTokenEnvName(*tokenEnv); err != nil {
		fmt.Fprintln(os.Stderr, "Error: --token-env:", err)
		return 2
	}

	exclude := dedupe(nonEmpty(splitCommaList(excludeKBs)))
	if *noLineage || len(exclude) > 0 {
		sel := splitCommaList(kbSel)
		if len(sel) == 0 || slices.Contains(sel, kbSelectionAll) {
			fmt.Fprintln(os.Stderr, "Error: --no-lineage and --exclude need --kb with KB names (not --kb all): there is nothing to follow without them")
			return 2
		}
		if code := checkLineageFlags(sel, exclude, false, *noLineage); code != 0 {
			return code
		}
	}

	interactive := wantsConnectForm(fs, *noInput)

	passed := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { passed[f.Name] = true })
	if passed["server-name"] && !configurator.ValidServerName(*serverName) {
		fmt.Fprintf(os.Stderr, "Error: --server-name %q is not valid: only letters, digits, - and _\n", *serverName)
		return 2
	}

	// Plugins first: the providers they bring are registered by now, so the
	// resolution below sees them.
	if code := preparePlugins(pluginPrep{Sources: pluginSrcs, Approve: *approvePlugins, Ask: !*noInput, DryRun: *dryRun}); code != 0 {
		return code
	}

	providers, err := resolveTargetProviders(target, *agentsCSV)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if len(providers) == 0 {
		fmt.Fprintf(os.Stderr, "No agent detected on this machine; nothing to connect (pass an explicit provider name to force it: %s).\n", providerNamesJoined())
		return 1
	}

	dir, err := clientconfig.TargetDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}

	// The name the server is registered under in the MCP configs is the one in
	// .cartographer.yaml, else --server-name, else "cartographer".
	// A long --token-env argument that names no set variable is a pasted token:
	// say so before the run, as `call` does (#2822), never echoing it.
	if passed["token-env"] && len(*tokenEnv) >= tokenEnvValueLen && os.Getenv(*tokenEnv) == "" {
		fmt.Fprintln(os.Stderr, "Error: --token-env:", unsetTokenEnvError(*tokenEnv))
		return 2
	}

	var existing *clientconfig.Config
	if c, err := loadConfigForWrite(dir); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	} else if _, statErr := os.Stat(clientconfig.Path(dir)); statErr == nil {
		existing = c
	}
	added, loaded := false, existing
	if existing != nil {
		if existing, added, err = connectTarget(existing, *serverName, *serverURL, passed["server-url"]); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
	}
	settings := resolveConnectSettings(passed, *serverURL, *auth, *tokenEnv, existing)
	if *serverName != "" {
		settings.Name = *serverName
	}

	opts := connectOptions{
		Providers: providers,
		Dir:       dir,
		ServerURL: settings.ServerURL,
		Name:      settings.Name,
		AddServer: added,
		Auth:      settings.Auth,
		Token:     settings.Token,
		DryRun:    *dryRun,
		// The key survives a re-run without the flag; the flag only adds it.
		AllowInsecureHTTP: *allowInsecure || (existing != nil && existing.AllowInsecureHTTP),
		CAFile:            connectCAFile(*caFile, existing),
		PinKeys:           pinKeys,
		UnpinKeys:         unpinKeys,
		KBs:               splitCommaList(kbSel),
		NoLineage:         *noLineage,
		Exclude:           exclude,
		Workspace:         *workspaceFlag,
		Access:            *accessFlag,
		NoTray:            *noTray,
		// The placeholder step is a question, so it follows the same rule as
		// every other connect question: a terminal on both ends, and no
		// --no-input. A dry run has nothing to re-materialize.
		PromptPaths: !*noInput && !*dryRun && isTerminal(os.Stdin.Fd()) && isTerminal(os.Stdout.Fd()),
	}

	if interactive {
		prefill, err := loadConfigForWrite(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
		title := fmt.Sprintf("Connect %s", strings.Join(providers, ", "))
		formPrefill := connectOptions{Providers: providers, ServerURL: prefill.ServerURL, Name: prefill.ServerName, Auth: prefill.Auth, Token: prefill.Token}
		errMsg := ""

		// Loop: form → probe (with a y/N override) → doConnect. A failure at
		// either the probe or doConnect redisplays the form precompiled with
		// the values just entered plus an inline error, instead of losing them
		// (D64) — esc/ctrl+c inside runConnectForm is the only way out.
		for {
			formOpts, ok, err := runConnectForm(title, formPrefill, errMsg)
			if err != nil {
				fmt.Fprintln(os.Stderr, "Error:", err)
				return 2
			}
			if !ok {
				fmt.Println("cancelled")
				return 1
			}

			if len(formOpts.Providers) == 0 {
				formPrefill, errMsg = formOpts, "select at least one agent"
				continue
			}

			formOpts.AllowInsecureHTTP = opts.AllowInsecureHTTP
			// The form has no CA field: the flag (or the existing key) still
			// applies to the probes below and to the connect that follows.
			formOpts.CAFile = opts.CAFile
			if err := registerServerCA(&clientconfig.Config{ServerURL: formOpts.ServerURL, CAFilePath: formOpts.CAFile}); err != nil {
				formPrefill, errMsg = formOpts, err.Error()
				continue
			}
			if err := client.CheckServerURL(formOpts.ServerURL, formOpts.insecureHTTPAllowed()); err != nil {
				formPrefill, errMsg = formOpts, err.Error()
				continue
			}
			if formOpts, err = formTarget(loaded, formOpts, passed["server-name"]); err != nil {
				formPrefill, errMsg = formOpts, err.Error()
				continue
			}
			state, perr := probeServer(formOpts)
			if state != probeReady {
				msg := probeErrorMessage(state, perr)
				fmt.Fprintln(os.Stderr, "Warning:", msg)

				recovered := false
				if state == probeUnreachable && isTransportErr(perr) && isLoopbackURL(formOpts.ServerURL) {
					mgr := service.NewManager()
					st, statusErr := mgr.Status("")
					if statusErr == nil && !st.Installed && printWslServerHint(os.Stderr) {
						// The server is WSL's: a native one would compete for the port.
					} else if statusErr == nil && st.HealthSkipReason == service.HealthSkipDenied {
						// The probe was refused, not answered: the server may be up, and
						// an install would act on a measurement that was never made.
						fmt.Fprintln(os.Stderr, "Note:", service.DeniedMessage(st.HTTPAddr), "- the service was not offered for install")
					} else if statusErr == nil && connectOffersInstall(st) {
						if promptYesNo("The local server is not responding. Install and start the cartographer service on this machine? [y/N] ") {
							if instErr := installServiceAndWaitHealthy(mgr, 10*time.Second); instErr != nil {
								fmt.Fprintln(os.Stderr, "Error:", instErr)
							} else if state2, perr2 := probeServer(formOpts); state2 != probeReady {
								msg = probeErrorMessage(state2, perr2)
								fmt.Fprintln(os.Stderr, "Warning:", msg)
							} else {
								fmt.Println("service installed and started")
								recovered = true
							}
						}
					}
				}

				if !recovered {
					if !promptYesNo("Proceed anyway? The configuration may be correct even if the probe fails. [y/N] ") {
						formPrefill, errMsg = formOpts, msg
						continue
					}
					fmt.Println("proceeding anyway (probe overridden)")
				}
			}

			providers = formOpts.Providers
			opts.Providers, opts.ServerURL, opts.Name, opts.Auth, opts.Token =
				providers, formOpts.ServerURL, formOpts.Name, formOpts.Auth, formOpts.Token
			if loaded != nil && len(loaded.ServerNames()) > 1 {
				opts.AddServer = formOpts.AddServer
			}

			// The KB choice (D190) comes after the probe, because that is when
			// the names exist, and before doConnect, because that is when the
			// first artifact would be written. Only asked when there is a
			// choice to make and the operator has not already made it.
			if len(opts.KBs) == 0 {
				facts, ferr := connectFacts(opts)
				if ferr == nil && facts.Listed && len(facts.Names) > 1 && !allProvidersBound(existingOrDefault(dir), providers) {
					selection, ok, err := runKBSelectForm(facts.Names)
					if err != nil {
						fmt.Fprintln(os.Stderr, "Error:", err)
						return 2
					}
					if !ok {
						fmt.Println("cancelled")
						return 1
					}
					opts.KBs = selection
				}
			}

			res, err := doConnect(opts)
			if err != nil {
				formPrefill = formOpts
				errMsg = fmt.Sprintf("connect failed: %v (connect is idempotent: no need to disconnect — fix the values and press Connect again, esc to quit)", err)
				fmt.Fprintln(os.Stderr, "Error:", errMsg)
				continue
			}

			return printConnectResult(dir, providers, opts, res)
		}
	}

	res, err := doConnect(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	if res.Deferred && isLoopbackURL(opts.ServerURL) {
		state, probeErr := probeServer(opts)
		switch state {
		case probeNoKB:
			fmt.Fprintln(os.Stderr, "hint:", probeErrorMessage(state, nil))
		case probeUnreachable:
			// Only a server that did not answer: a health endpoint that
			// replied (a 404 on a /mcp/<segment> URL, a 5xx) is running (#1299).
			if isRefusedErr(probeErr) && !printWslServerHint(os.Stderr) {
				fmt.Fprintln(os.Stderr, loopbackSetupHint)
			}
		}
	}
	return printConnectResult(dir, providers, opts, res)
}

// loopbackSetupHint is the hint of a loopback server nothing listens on.
const loopbackSetupHint = "hint: the local server isn't responding — run `cartographer setup` (server, first KB and agents), or `cartographer service install` for the server alone"

// wsaeConnRefused is Windows' WSAECONNREFUSED: Go's syscall.ECONNREFUSED on
// Windows is a different, invented number, so errors.Is would not match it.
const wsaeConnRefused = 10061

// isRefusedErr reports whether err is a refused connection: nothing listens on
// the port. A slow server (it accepted the request) and a TLS or certificate
// failure (it answered) are running, so `setup` is not their fix (#2444).
func isRefusedErr(err error) bool {
	if err == nil || isSlowErr(err) || isUnknownAuthority(err) {
		return false
	}
	var cv *tls.CertificateVerificationError
	var ua x509.UnknownAuthorityError
	var rh tls.RecordHeaderError
	if errors.As(err, &cv) || errors.As(err, &ua) || errors.As(err, &rh) {
		return false
	}
	if !isTransportErr(err) {
		return false
	}
	var errno syscall.Errno
	return errors.Is(err, syscall.ECONNREFUSED) || (errors.As(err, &errno) && uintptr(errno) == wsaeConnRefused)
}

// slowServerText is the short reason of a server that accepted the request and
// did not answer in time: it is up, so never "unreachable" (#2425). The
// wrapped error carries the full sentence, so it is said once there.
const slowServerText = "server slow"

// plainHTTPText is the short reason of an https:// URL a plain-HTTP server
// answered: it is up, so never "unreachable" (#2463); the wrapped error names
// the http:// URL to use.
const plainHTTPText = "the server speaks plain HTTP on that port"

// isSlowErr reports whether err is that failure (client.RemoteError.Slow).
func isSlowErr(err error) bool {
	var re *client.RemoteError
	return errors.As(err, &re) && re.Slow
}

// isTransportErr reports whether err is a failure to reach the server at all
// (dial, DNS, timeout before any answer), as opposed to a server that
// answered with something unusable (#1299). A body read failure after the
// answer started (CodeHTTPFailed, no status) is deliberately not transport: the
// server was reached, and so was a plain-HTTP server dialed over https (#2463).
func isTransportErr(err error) bool {
	var re *client.RemoteError
	return errors.As(err, &re) && (re.Code == client.CodeUnreachable || re.Code == client.CodeDNSFailed) && !client.IsPlainHTTP(err)
}

// isRejectedCredential reports whether the server answered 401 or 403.
func isRejectedCredential(err error) bool {
	var re *client.RemoteError
	return errors.Is(err, client.ErrUnauthorized) || (errors.As(err, &re) && re.HTTPStatus == http.StatusForbidden)
}

// rejectedTokenError words a 401/403 of the server: where the token that was
// sent came from, and the flags that fix it. There is no --token flag: the
// token is read from the variable --token-env names (default
// CARTOGRAPHER_TOKENS), and only --auth sends it.
func rejectedTokenError(auth bool, token string, cause error) error {
	cfg := &clientconfig.Config{Auth: auth, Token: token}
	env := tokenEnvName(cfg)
	if env == "" {
		env = "CARTOGRAPHER_TOKENS"
	}
	fix := fmt.Sprintf("pass --auth and export the token in $%s (--token-env names another variable)", env)
	switch {
	case auth && tokenEnvName(cfg) == "":
		fix = "fix the literal token connect was given"
	case auth:
		fix = fmt.Sprintf("export a valid token in $%s (--token-env names another variable)", env)
	}
	return fmt.Errorf("the server rejected the token (%s); %s, then run connect again: %w; the server is reachable; nothing was written", tokenSourceName(cfg), fix, cause)
}

// checkServerURLTarget refuses a server URL that is not an MCP endpoint of the
// server it reached, once the server's own KB list is known: a /mcp/<kb> naming
// a KB it does not mount, or a path that is neither /mcp, /mcp/routed nor
// /mcp/<kb>. Written as it was, every later sync fails with an HTTP 400/404
// while connect said "connected" (#2195). The server not listing its KBs (an
// older one) is not verified, as before.
func checkServerURLTarget(serverURL string, facts serverFacts) error {
	if !facts.Listed {
		return nil
	}
	u, err := url.Parse(serverURL)
	if err != nil {
		return nil // CheckServerURL already judged the URL
	}
	mounted := "this server mounts no KB"
	if len(facts.Names) > 0 {
		mounted = "this server mounts " + strings.Join(facts.Names, ", ")
	}
	if kb := client.PerKBName(serverURL); kb != "" && !strings.HasSuffix(u.Path, "/") {
		if !slices.Contains(facts.Names, kb) {
			return fmt.Errorf("--server-url %s names the KB %q, which the server does not mount: %s; use http(s)://<host>/mcp with --kb <name>, or /mcp/<name> of a mounted KB", serverURL, kb, mounted)
		}
		return nil
	}
	// A trailing slash is its own failure: /mcp/ is served as a KB with no name.
	if p := u.Path; strings.HasSuffix(p, "/mcp") || strings.HasSuffix(p, "/mcp/routed") {
		return nil
	}
	return fmt.Errorf("--server-url %s is not an MCP endpoint of the server (its path %q does not end in /mcp, with no trailing slash): %s; use %s", serverURL, u.Path, mounted, suggestServerURL(u))
}

// suggestServerURL is the URL to use instead of u: the same one without a
// trailing slash when that names an endpoint (/mcp/kb-a/ -> /mcp/kb-a), else
// the generic form.
func suggestServerURL(u *url.URL) string {
	if strings.HasSuffix(u.Path, "/") {
		c := *u
		c.Path = strings.TrimRight(u.Path, "/")
		c.RawPath = ""
		if strings.HasSuffix(c.Path, "/mcp") || strings.Contains(c.Path, "/mcp/") {
			return c.String()
		}
	}
	return "http(s)://<host>/mcp"
}

// tokenSourceName says where the token that was sent came from.
func tokenSourceName(cfg *clientconfig.Config) string {
	switch {
	case !cfg.Auth:
		return "no token was sent: auth is off"
	case tokenEnvName(cfg) != "":
		return "from $" + tokenEnvName(cfg)
	default:
		return "the literal token given to connect"
	}
}

// deferralReason words why a skill sync was deferred: "server unreachable" is
// only true of a transport failure.
func deferralReason(err error) string {
	if isUnknownAuthority(err) {
		return strings.TrimPrefix(unknownAuthorityHint, "; ")
	}
	if isSlowErr(err) {
		return slowServerText
	}
	if client.IsPlainHTTP(err) {
		return plainHTTPText
	}
	if isTransportErr(err) {
		return "server unreachable"
	}
	return "the server did not serve the skills"
}

// printConnectResult prints the standard `connect` output (configs written,
// apply summary or deferral warning, per-provider "connected:" lines) —
// factored out so both the non-interactive path and the interactive retry
// loop in cmdConnect (D64) share exactly one rendering of a successful result.
// It returns the exit code: exitPartiallyConnected when a provider ended
// partially or not connected (D148, #1693), 0 otherwise.
func printConnectResult(dir string, providers []string, opts connectOptions, res connectResult) int {
	code := 0
	printMCPEntryLines(os.Stdout, providers, res.MCPEntries, opts.DryRun)
	for _, p := range res.ConfigsWritten {
		if opts.DryRun {
			fmt.Printf("[dry-run] would write %s\n", p)
		} else {
			fmt.Printf("wrote %s\n", p)
		}
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", escapeControl(w))
	}

	if res.Deferred {
		fmt.Fprintf(os.Stderr, "Warning: skill sync deferred, %s: %v\n", deferralReason(res.DeferredErr), res.DeferredErr)
	} else if !res.Synced {
		printApplySummary(os.Stdout, dir, res.Applied, opts.DryRun, nil)
	}

	if opts.DryRun {
		for _, p := range providers {
			fmt.Printf("[dry-run] would connect: %s\n", p)
		}
	} else {
		code = cmp.Or(printProviderStatuses(os.Stdout, providers, res.Skipped, res.Applied, res.CorruptMCP, filepath.Join(dir, provisioning.BackupDirName)), res.SyncExit)
	}
	if !opts.DryRun {
		printRestartHints(os.Stdout, providers)
		if isLoopbackURL(opts.ServerURL) && !opts.Auth {
			ensureLocalGitIdentity(os.Stdout, "", true)
		}
		// Deferred or not: the owner does not depend on the skill sync (#2143).
		if isLoopbackURL(opts.ServerURL) {
			recordWslServerOwner(os.Stdout, os.Stderr)
		}
		printWslWindowsHint(os.Stdout)
	}
	if res.Deferred {
		fmt.Printf("warning: skill sync deferred (%s); run `cartographer sync` once the server is up\n", deferralReason(res.DeferredErr))
	}
	if !opts.DryRun {
		ensureSyncTimer(dir, providers, false)
		removeLegacyDoctorTimer()
		ensureClientTray(opts, res)
	} else {
		ensureSyncTimer(dir, providers, true)
		if wouldInstallClientTray(opts, res) {
			fmt.Println("[dry-run] would install the status icon")
		}
	}
	if !opts.DryRun {
		ackSessionHookLimit(dir, providers)
		// doConnect released the client lock; connect, the interactive retry and
		// reconnect all pass here. A connect has no lock snapshot to tell an
		// update from an install, so what it wrote counts as installed.
		if cfg, err := clientconfig.Load(dir); err == nil && len(cfg.Plugins) > 0 {
			var errs []string
			if res.Deferred && res.DeferredErr != nil {
				errs = append(errs, res.DeferredErr.Error())
			}
			errs = append(errs, res.Warnings...)
			// A partial connect fires too, with the providers that connected:
			// the ones the write guard skipped are not among them.
			connected := slices.DeleteFunc(slices.Clone(providers), func(p string) bool { _, skipped := res.Skipped[p]; return skipped })
			firePluginEvent(cfg, eventConnectAfter, eventFields(eventConnectAfter, connected, nil, res.Applied, errs), os.Stderr)
		}
	}
	return code
}

// ackSessionHookLimit records, for every provider whose session hook fires only
// in some sessions (SessionHookLimit, D300), that connect has just shown the
// operator that limit (D320): `status` then stops repeating it. Best effort —
// a lockfile that cannot be read or written only means the hint is shown
// again, which is the pre-D320 behaviour.
func ackSessionHookLimit(dir string, providers []string) {
	path := lockFilePath(dir)
	lf, err := provisioning.ReadLockFile(path)
	if err != nil {
		return
	}
	changed := false
	for _, p := range providers {
		if provisioning.SessionHookLimit(configurator.Provider(p)) == "" {
			continue
		}
		lock := lf.ForProvider(p)
		if lock.SessionHookLimitAcked || lock.Provider == "" {
			continue
		}
		lock.SessionHookLimitAcked = true
		lf.SetProvider(p, lock)
		changed = true
	}
	if changed {
		_ = provisioning.WriteLockFile(path, lf)
	}
}

// hooklessProviders returns the providers among those given that have no
// session-start hook, or one that fires only in some of their sessions
// (provisioning.SessionHookLimit — Kiro, D300): not covered by a trigger in
// every session. Pure — it never looks at the timer.
func hooklessProviders(providers []string) []string {
	var hookless []string
	for _, p := range providers {
		provider := configurator.Provider(p)
		if !provisioning.SupportsSessionHook(provider) || provisioning.SessionHookLimit(provider) != "" {
			hookless = append(hookless, p)
		}
	}
	return hookless
}

// providersNeedingSyncTimer returns the hookless providers (hooklessProviders)
// that the scheduled timer does not yet cover: nil when every provider has a
// hook, and also nil when the timer is installed, since that is what covers the
// hook-less ones (D140). The timer status is returned alongside so a caller can
// name its path.
//
// One predicate, three callers — ensureSyncTimer (connect), printSyncTimerHint
// (status) and doctor's checkTriggerCoverage — because two copies of it
// disagreed: the hint never consulted the timer, so it advised installing a
// trigger that was already installed and running. Disconnect must NOT use this
// one to decide whether the timer is still needed: an installed timer makes it
// return nil, which would read as "nobody needs it"; it uses hooklessProviders.
func providersNeedingSyncTimer(providers []string) ([]string, service.SyncTimerStatus) {
	hookless := hooklessProviders(providers)
	if len(hookless) == 0 {
		return nil, service.SyncTimerStatus{}
	}
	// A status that cannot be read is not evidence the timer is there, so the
	// caller still warns.
	st, err := syncTimerStatusFn()
	if err == nil && st.Installed {
		return nil, st
	}
	return hookless, st
}

// removeLegacyDoctorTimer removes the scheduled headless doctor job that 0.22
// and 0.23 installed (D369, D690): Cartographer no longer starts an agent by
// itself (D704), and the job would fire a `doctor run` that no longer exists.
// Called by connect, sync and upgrade-repair; best effort, it never fails either.
func removeLegacyDoctorTimer() {
	removed, err := removeLegacyDoctorTimerFn()
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "warning: removing the old scheduled doctor job failed: %v\n", err)
	case removed:
		fmt.Println("removed the old scheduled doctor job: cartographer-kb-doctor sessions now start only when you ask an agent for one")
	}
}

// loadConfigForWrite loads the client config for a command that will save it.
// Only a missing file means "first connect" and gives Default(); any other
// error (malformed YAML, a rejected key, EACCES) stops the command before any
// write, because Save from Default() would replace pins, identities and
// approvals no default can rebuild (D1514).
func loadConfigForWrite(dir string) (*clientconfig.Config, error) {
	cfg, err := clientconfig.LoadOrDefault(dir)
	if err == nil {
		return cfg, nil
	}
	var cae *client.CAFileError
	if errors.As(err, &cae) {
		return nil, fmt.Errorf("%s, nothing was changed (the client config %s was not touched): %w", caFileProblem(cae), clientconfig.Path(dir), err)
	}
	return nil, fmt.Errorf("the client config cannot be read, nothing was changed (fix it, or move %s aside; it is never deleted for you): %w", clientconfig.Path(dir), err)
}

// caFileProblem words an unusable CA file: which file, where the path was set,
// and what to change. It is the head of every message about such a Load error.
func caFileProblem(e *client.CAFileError) string {
	fix := "fix the file or unset " + e.Source
	if e.Source == clientconfig.CAFileEnv {
		fix = "fix the file or unset the variable"
	}
	return fmt.Sprintf("the CA file %s (%s) cannot be used (%s)", e.Path, e.Source, fix)
}

// ensureSyncTimer installs the scheduled trigger when a provider being
// configured has no reliable session-start hook and the timer is not already
// there (D325, revising D140's opt-in): left to a hint, that client drifts
// silently. An explicit `service sync-timer uninstall` is remembered
// (clientconfig.SyncTimerOptOut) and respected. The opt-out is read BEFORE
// anything is installed, and a config that cannot be read counts as opted out:
// a corrupt file must never be the reason a background job appears. A dry run
// takes the same decision and prints the same notes, then says `[dry-run] would
// install` instead of installing (#2833).
func ensureSyncTimer(dir string, providers []string, dryRun bool) {
	hookless, _ := providersNeedingSyncTimer(providers)
	if len(hookless) == 0 {
		return // every provider has a hook, or the timer already covers them
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Printf("note: %s, but the client config cannot be read (%v) — not installing the sync timer\n", describeHookless(hookless), err)
		return
	}
	if cfg != nil && cfg.SyncTimerOptOut {
		fmt.Printf("note: %s, but the sync timer was explicitly uninstalled — not reinstalling (reset with `cartographer service sync-timer install`)\n", describeHookless(hookless))
		return
	}
	if dryRun {
		fmt.Printf("[dry-run] would install the sync timer: %s\n", describeHookless(hookless))
		return
	}
	fmt.Printf("installing the sync timer: %s\n", describeHookless(hookless))
	if err := syncTimerInstallFn(service.DefaultSyncInterval); err != nil {
		if errors.Is(err, service.ErrSandboxHome) {
			// A refusal on purpose (#683), normal under a test or e2e HOME: not a failure.
			fmt.Printf("sync timer not installed: HOME is not this account's home (expected in tests)\n")
			return
		}
		fmt.Fprintf(os.Stderr, "warning: sync timer install failed: %v; install it manually with `cartographer service sync-timer install`\n", err)
		return
	}
	fmt.Printf("sync timer installed (every %s); opt out with `cartographer service sync-timer uninstall`\n", service.DefaultSyncInterval)
}

// printSyncTimerHint names the scheduled trigger when a connected provider has
// no reliable session hook and the timer is not installed. `status` only
// reports (D325): installing is connect's and setup's job, never a read's.
func printSyncTimerHint(providers []string) {
	hookless, _ := providersNeedingSyncTimer(providers)
	if len(hookless) == 0 {
		return
	}
	fmt.Printf("%s: it syncs only on demand — install the scheduled trigger with `cartographer service sync-timer install`\n",
		describeHookless(hookless))
}

// describeHookless names the providers providersNeedingSyncTimer returned, each
// with the reason it needs the timer: no session-start hook at all, or one that
// fires only in the sessions SessionHookLimit names. Saying "no hook" of a
// client whose hook is installed would be false; saying nothing would hide the
// sessions it never fires in.
func describeHookless(hookless []string) string {
	var none, partial []string
	for _, p := range hookless {
		if limit := provisioning.SessionHookLimit(configurator.Provider(p)); limit != "" {
			partial = append(partial, fmt.Sprintf("%s's session-start hook fires only in `%s`", p, limit))
		} else {
			none = append(none, p)
		}
	}
	var parts []string
	if len(none) > 0 {
		parts = append(parts, strings.Join(none, ", ")+" has no session-start hook")
	}
	return strings.Join(append(parts, partial...), "; ")
}

// connectOptions bundles the parameters of a connect operation, shared by the
// CLI `connect` subcommand and the connect form (connectform.go, run by cmdConnect).
type connectOptions struct {
	// FileWarned: the warning about a client file that cannot be rewritten
	// was printed; shared by the steps of one command so it is said once.
	FileWarned *bool
	// Out is where doConnect reports what it would otherwise print (the KB
	// scope note, the unsupported-client notice, the portability warnings). Nil
	// is the process: stdout for the note, stderr for the notices. A caller
	// that must keep the terminal clean passes a buffer.
	Out       io.Writer
	Providers []string
	Dir       string
	ServerURL string
	Name      string
	// AddServer says Name is a server to append to the client file's list
	// (--server-name with a name it does not hold).
	AddServer bool
	Auth      bool
	// Token is the token spec persisted as `token` (see connectSettings.Token).
	Token   string
	DryRun  bool
	PinKeys []string
	// UnpinKeys are the KBs whose pins are removed before PinKeys apply (#1282).
	UnpinKeys []string
	// AllowInsecureHTTP is the persisted opt-in to a non-loopback http://
	// server URL (D1023); the env var also allows a run (insecureHTTPAllowed).
	AllowInsecureHTTP bool
	// CAFile is server.ca_file, from --ca-file or the existing config.
	CAFile string
	// KBs is the operator's explicit KB selection for this connect (D190),
	// from --kb or the form. Empty means "not chosen": with two or more KBs
	// mounted and no existing binding that is an error, not a silent
	// fall-back to all of them. The single sentinel "all" records the
	// `kbs: all` marker (BindAll): the provider follows the server, so a KB
	// mounted later reaches it too. Only a --workspace binding keeps the
	// names mounted now.
	KBs []string
	// NoLineage and Exclude are the lineage opt-outs recorded with KBs; the
	// binding is replaced whole, so a connect without them turns them off.
	NoLineage bool
	Exclude   []string
	// Workspace, when set, makes this connect a WORKSPACE binding rather than
	// a provider-global one (D193): the selected KBs are projected into that
	// repository's own project-local directories and nothing KB-sourced is
	// written to the global catalogue. It is offered at connect because the
	// choice between the two has to be made *before the first write*: a
	// provider-global connect materializes every selected KB's artifacts into
	// $HOME, and moving them afterwards is a migration rather than a choice.
	Workspace string
	// Access is the connection profile of --access (D1184): "" keeps what the
	// config already persists for each provider, clientconfig.AccessReadMin sets
	// it for the providers of this run.
	Access string
	// PromptPaths opens the placeholder step (D262, pathsform.go) after the
	// first materialization when some key the bound KBs cite did not
	// resolve. Set by cmdConnect only on a TTY without --no-input; a
	// non-interactive run reports the keys through printApplySummary instead.
	PromptPaths bool
	// NoTray is --no-tray: the status icon is not installed and the choice is
	// remembered (TrayOptOut).
	NoTray bool
}

// connectResult is the outcome of doConnect: which providers were connected, the
// per-provider materialization result (nil when Deferred), the deferral error
// if the server was unreachable during skill materialization, the
// absolute MCP config paths written (or that would be written, in DryRun) by
// configurator.Apply, and the non-fatal warnings it produced — callers render
// their own "wrote <path>" output from this (cmdConnect for the CLI).
type connectResult struct {
	Providers      []string
	Applied        map[string]provisioning.AppliedResult
	Deferred       bool
	DeferredErr    error
	ConfigsWritten []string
	MCPEntries     []string
	Warnings       []string
	// Skipped: per provider, the parts of its wiring the write guard refused
	// (D148, #1693): what the status lines and the exit code report.
	Skipped map[string][]string
	// CorruptMCP are the providers whose MCP entry was refused for a corrupted
	// marker block, which the status line must not call a link.
	CorruptMCP []string
	// Synced says a whole sync did the writing and printed its own report
	// (several servers); SyncExit is that run's exit code.
	Synced   bool
	SyncExit int
}

// anyMachineWide reports whether at least one provider projects its KBs
// machine-wide (not workspace-scoped).
func anyMachineWide(cfg *clientconfig.Config, providers []string) bool {
	for _, p := range providers {
		if cfg.WorkspaceScope(p) != clientconfig.ScopeWorkspace {
			return true
		}
	}
	return false
}

func (o connectOptions) out() io.Writer {
	if o.Out == nil {
		return os.Stdout
	}
	return o.Out
}

// errw is where the notices that belong on stderr go: the process's, unless Out
// redirects the whole run.
func (o connectOptions) errw() io.Writer {
	if o.Out == nil {
		return os.Stderr
	}
	return o.Out
}

// connectCAFile is the CA file this connect persists: the flag, else the one
// already in the file (a re-run without the flag keeps it, as for the opt-in).
func connectCAFile(flagValue string, existing *clientconfig.Config) string {
	if flagValue != "" {
		return flagValue
	}
	if existing != nil {
		return existing.CAFilePath
	}
	return ""
}

func init() { clientconfig.OnLoad = registerServerCA }

// registerServerCA is clientconfig.OnLoad: it hands the CA file to the client
// package, so every command that loads the config trusts it for the server.
func registerServerCA(cfg *clientconfig.Config) error {
	var views []*clientconfig.Config
	for i, name := range cfg.ServerNames() {
		view := cfg
		if i > 0 {
			var err error
			if view, err = cfg.ForServer(name); err != nil {
				return err
			}
		}
		views = append(views, view)
	}
	// Withdrawals first: two servers may share a host, and one without a CA
	// file must not withdraw the other's.
	slices.SortStableFunc(views, func(a, b *clientconfig.Config) int { return cmp.Compare(len(a.CAFilePath), len(b.CAFilePath)) })
	for _, view := range views {
		if err := registerOneCA(view); err != nil {
			return err
		}
	}
	return nil
}

// registerOneCA is registerServerCA for the server cfg is the view of.
func registerOneCA(cfg *clientconfig.Config) error {
	p, err := cfg.CAFile()
	if err != nil {
		return err
	}
	if p == "" {
		// Only the config that registered the host's CA withdraws it; another
		// directory's config without a CA file (a workspace's) leaves it be.
		if src := cfg.SourcePath(); src != "" {
			client.ReleaseServerCA(src, cfg.ServerURL)
		}
		return nil
	}
	err = client.SetServerCAFrom(cfg.SourcePath(), p, cfg.ServerURL)
	var cae *client.CAFileError
	if errors.As(err, &cae) {
		cae.Source = cfg.CAFileSource()
	}
	return err
}

// insecureHTTPAllowed reports whether this connect may reach a non-loopback
// http:// URL: the opt-in, or CARTOGRAPHER_ALLOW_INSECURE_HTTP.
func (o connectOptions) insecureHTTPAllowed() bool {
	return (&clientconfig.Config{AllowInsecureHTTP: o.AllowInsecureHTTP}).InsecureHTTPAllowed()
}

// doConnect runs the connect flow for opts.Providers against opts.Dir: writes the
// MCP client configs (HTTP transport only), best-effort materializes skills via
// sync_pull (deferred, not fatal, if the server is unreachable), and persists
// .cartographer.yaml. It is the single source of truth for "connect" business
// logic, used by cmdConnect.
//
// It holds the client lock (D172) from the first read of .cartographer.yaml to
// the last write, so a sync started by the timer or a session hook meanwhile
// waits instead of losing a lockfile entry or being overwritten by connect's
// final Save. A dry run writes nothing and takes none. The placeholder prompt
// (PromptPaths) runs under the lock: a sync that waits longer than the lock
// timeout reports it and is retried by the next trigger.
func doConnect(opts connectOptions) (connectResult, error) {
	if len(opts.Providers) == 0 {
		return connectResult{}, fmt.Errorf("no providers to connect")
	}
	if !opts.DryRun {
		release, err := lockClient(opts.Dir)
		if err != nil {
			return connectResult{}, err
		}
		defer release()
	}
	return doConnectLocked(opts)
}

// doConnectLocked is doConnect for a caller that already holds the client lock
// (reconnect, which spans disconnect and connect with one).
func doConnectLocked(opts connectOptions) (connectResult, error) {
	if opts.FileWarned == nil {
		opts.FileWarned = new(bool)
	}
	if len(opts.Providers) == 0 {
		return connectResult{}, fmt.Errorf("no providers to connect")
	}
	// --ca-file is not in the config Load registered yet: trust it for the probes below.
	if err := registerServerCA(&clientconfig.Config{ServerURL: opts.ServerURL, CAFilePath: opts.CAFile}); err != nil {
		return connectResult{}, err
	}
	// The pre-#329 default is migrated when passed explicitly too: it reaches
	// here from old scripts and docs, and on Windows it points at ::1, where
	// the local service does not listen (D231).
	opts.ServerURL = defaults.MigrateLegacyMCPURL(opts.ServerURL)
	// Refused before anything is read or written: a bearer token never leaves
	// for a cleartext non-loopback URL without the opt-in (D1023).
	if err := client.CheckServerURL(opts.ServerURL, opts.insecureHTTPAllowed()); err != nil {
		return connectResult{}, err
	}
	// The KB is chosen with --kb or /mcp/<kb>: a kb parameter in the URL would
	// meet the one every request adds and the server answers 400 (#2217).
	if u, perr := url.Parse(opts.ServerURL); perr == nil && u.Query().Has("kb") {
		return connectResult{}, fmt.Errorf("--server-url %s carries a kb query parameter: drop it and choose the KB with --kb <name>, or use http(s)://<host>/mcp/<name>; nothing was written", u.Redacted())
	}
	// Literal 127.0.0.1 for a WSL server: [::1] is not forwarded to the distro.
	if err := refuseIPv6LoopbackForWsl(opts.ServerURL); err != nil {
		return connectResult{}, err
	}

	// 1. Discover mounted KBs before generating MCP entries. A down server
	// deliberately falls back to the historical bare entry, so connection can
	// still be recorded and materialized later with `cartographer sync`.
	existing, err := loadConfigForWrite(opts.Dir)
	if err != nil {
		return connectResult{}, err
	}
	// A token file a kill left under a name is not for a server added under it,
	// and not while a listed server reads it (AC-no-lost-data-11, -12).
	var leftover string
	if opts.AddServer && !slices.Contains(existing.ServerNames(), opts.Name) {
		if reader := serverReadingTokenFile(existing, opts.Name); reader != "" {
			return connectResult{}, fmt.Errorf("the token file %s is the one %s reads: run `cartographer sync` to move it, then repeat; nothing was written", clientconfig.ServerTokenPath(opts.Dir, opts.Name), reader)
		}
		leftover = opts.Name
	}
	// With several servers connect sets one entry of the list, in memory until
	// the sync below; view is that server.
	var view *clientconfig.Config
	if opts.AddServer || len(existing.ServerNames()) > 1 {
		if view, err = putConnectServer(existing, opts); err != nil {
			return connectResult{}, err
		}
	}
	if _, statErr := os.Stat(clientconfig.Path(opts.Dir)); statErr == nil {
		// connect saves the config itself, which drops the name; the lockfile
		// section goes with the next sync.
		handleUnsupportedProviders(opts.errw(), opts.Dir, existing, false, nil)
	}
	// A client that installed nothing yet has no pre-approval install for the
	// first sync to migrate: connect writes the marker itself, so that sync
	// does not rewrite .cartographer.yaml (#1302).
	if len(existing.Agents) == 0 && lockHoldsNothing(opts.Dir) {
		existing.ApprovalsMigrated = true
	}
	for _, kbName := range opts.UnpinKeys {
		if !existing.RemoveSigningKeys(kbName) {
			return connectResult{}, fmt.Errorf("invalid --unpin-key %q: no key is pinned for that KB", kbName)
		}
	}
	for _, pin := range opts.PinKeys {
		kbName, key, found := strings.Cut(pin, "=")
		if !found {
			return connectResult{}, fmt.Errorf("invalid --pin-key %q (want KB=PUBLIC_KEY)", pin)
		}
		if err := existing.AddSigningKey(kbName, key); err != nil {
			return connectResult{}, fmt.Errorf("invalid --pin-key %q: %w", pin, err)
		}
	}
	var facts serverFacts
	var healthErr error
	if view == nil || view.TokenServer() == "" {
		facts, healthErr = enumerateKBs(opts.ServerURL, opts.Auth, opts.Token, opts.insecureHTTPAllowed())
	} else {
		// A later server: its own variable and token file, or none while a name is being added.
		facts, healthErr = factsFrom(probeClientFor(view, leftover != ""))
		if isRejectedCredential(healthErr) {
			return connectResult{}, fmt.Errorf("server %s rejected the token read from $%s: export a valid one there, then run connect again: %w; nothing was written", opts.Name, view.TokenEnv(), healthErr)
		}
	}
	// A name that could pass for another server's is never bound.
	if view != nil && healthErr == nil && facts.health != nil {
		if err := usableKBList(facts.health); err != nil && !errors.Is(err, errUnlisted) {
			return connectResult{}, fmt.Errorf("server %s %w; nothing was written", opts.Name, err)
		}
	}
	kbs := facts.Names
	// A refused credential is said as such, before the KB selection can hide
	// it behind "the KB list could not be read" (#2195).
	if isRejectedCredential(healthErr) {
		return connectResult{}, rejectedTokenError(opts.Auth, opts.Token, healthErr)
	}
	if healthErr == nil {
		if err := checkServerURLTarget(opts.ServerURL, facts); err != nil {
			return connectResult{}, err
		}
		// A server with auth answers /health to any token and lists its KBs only
		// to a valid one: --kb all has no name to pull a manifest for, so the
		// credential is tried on its own (#2217).
		if opts.Auth && !facts.Listed && len(opts.KBs) == 1 && opts.KBs[0] == kbSelectionAll {
			probe := func() error { return probeCredential(opts.ServerURL, opts.Token, opts.insecureHTTPAllowed()) }
			if view != nil && view.TokenServer() != "" {
				probe = func() error { return probeClientFor(view, leftover != "").Ping(probeTimeout) }
			}
			if perr := probe(); isRejectedCredential(perr) {
				return connectResult{}, rejectedTokenError(opts.Auth, opts.Token, perr)
			}
		}
	}

	// 1a. Resolve and persist the KB selection BEFORE the first MCP entry or
	// artifact is written (D190). `client bind` can only narrow a provider
	// after it is connected, so any ordering of the old commands delivered
	// every skill, agent, hook, instructions block and MCP descriptor of every
	// known KB first. The window is closed by making the choice part of
	// connect, not by moving bind earlier.
	selected, err := resolveConnectKBs(existing, opts, facts, healthErr)
	if err != nil {
		return connectResult{}, err
	}
	all := isAllSelection(opts.KBs)
	if !all {
		existing.AcceptMoves(nil, opts.KBs) // a name typed here is taken from who has it
	}
	if selected != nil || all {
		// In memory in every mode, including --dry-run: the projection the run
		// reports must be the one the selection produces. The write itself is
		// already guarded at step 3.
		for _, provider := range opts.Providers {
			if all && opts.Workspace != "" {
				// A workspace binding is a snapshot list (below); the provider's
				// global binding is not touched by it.
				continue
			}
			names, follow := selected, all
			if view != nil {
				names, follow = listedSelection(existing, opts.Name, provider, facts, selected, all)
			}
			existing.ResetBinding(provider)
			if follow {
				if opts.NoLineage || len(opts.Exclude) > 0 {
					return connectResult{}, fmt.Errorf("--no-lineage and --exclude need KB names (not --kb all): there is nothing to follow without them")
				}
				if err := existing.BindAll(provider); err != nil {
					return connectResult{}, err
				}
				continue
			}
			for _, kb := range names {
				if err := existing.Bind(provider, kb); err != nil {
					return connectResult{}, err
				}
			}
			// With --workspace the options belong to the workspace binding below.
			if opts.Workspace == "" && (opts.NoLineage || len(opts.Exclude) > 0) {
				if err := existing.SetProviderLineage(provider, opts.NoLineage, opts.Exclude); err != nil {
					return connectResult{}, err
				}
			}
		}
	}
	// D193: --workspace turns the selection into a workspace binding instead of
	// a global one. It is decided here, before step 3 writes anything, because
	// a provider-global connect materializes every selected KB into $HOME and
	// undoing that afterwards is a migration, not a choice.
	if opts.Workspace != "" {
		if all && !opts.DryRun {
			fmt.Fprintln(opts.out(), "note: --kb all in a workspace binds the KBs mounted now; the folder does not follow later changes")
		}
		for _, provider := range opts.Providers {
			p := configurator.Provider(provider)
			if !provisioning.SupportsProjectScope(p) {
				return connectResult{}, fmt.Errorf("%s cannot be scoped to a workspace: %s; drop %s from --agents to connect the others to the workspace, and connect %s on its own without --workspace",
					provider, provisioning.ProjectScopeUnsupportedReason(p), provider, provider)
			}
			// An existing binding keeps its mode (absent too); a new one is local.
			instructions := clientconfig.InstructionsLocal
			if old, ok := existing.StoredWorkspace(provider, opts.Workspace); ok {
				instructions = old.Instructions
			}
			names := selected
			if view != nil {
				names = listedWorkspaceSelection(existing, opts.Name, provider, opts.Workspace, facts, selected)
			}
			if err := existing.BindWorkspaceWith(provider, opts.Workspace, names, clientconfig.BindOptions{NoLineage: opts.NoLineage, Exclude: opts.Exclude, Instructions: instructions}); err != nil {
				return connectResult{}, err
			}
			switched := existing.WorkspaceScope(provider) != clientconfig.ScopeWorkspace
			if err := existing.SetWorkspaceScope(provider, clientconfig.ScopeWorkspace); err != nil {
				return connectResult{}, err
			}
			if switched && !opts.DryRun {
				warnNoWorkspaceDestination(os.Stderr, provider)
			}
		}
	} else if len(selected) > 0 && len(kbs) > 1 && !opts.DryRun && anyMachineWide(existing, opts.Providers) {
		// Name the alternative once, where the operator is deciding. Silence
		// here is how a machine-wide catalogue becomes the default nobody chose.
		// A provider already in workspace scope projects into its workspaces
		// only, so the note would be false for it (#2858).
		fmt.Fprintln(opts.out(), "note: these KBs will be readable from every directory on this machine.")
		fmt.Fprintln(opts.out(), "      pass --workspace <repo> to confine them to one repository instead (docs/sync.md §Workspace scope).")
	}

	if view != nil {
		routed := ""
		if healthErr == nil {
			routed = facts.RoutedPath
		}
		if err := applyConnectAccess(existing, opts, routed); err != nil {
			return connectResult{}, err
		}
		if leftover != "" {
			// Every refusal that says nothing was written is behind: the leftover goes now, and only now (AC-no-lost-data-11).
			variable := ""
			if view.Auth {
				variable = view.TokenEnv()
			}
			if err := removeTokenFile(opts.out(), opts.errw(), opts.Dir, leftover, variable, opts.DryRun); err != nil {
				return connectResult{}, err
			}
		}
		return connectListed(opts, existing)
	}

	// entryKBs stays the server's full mount list: it tells entriesForKBs that
	// the endpoint must be scoped with ?kb= at all. Which of them this provider
	// receives comes from the binding persisted just above — passing the
	// selection here instead would collapse a single-KB choice to the bare,
	// unscoped entry, which reaches every KB on the server.
	entryKBs := kbs
	if healthErr != nil || !facts.Listed {
		entryKBs = nil
	}
	// D187: a routed server collapses the entry set to one, whatever the
	// binding says — the KB travels in each tool call now, not in the URL. A
	// server that is unreachable keeps the historical shape: routing is only
	// ever asserted from evidence.
	routedPath := ""
	if healthErr == nil {
		routedPath = facts.RoutedPath
	}
	existing.ServerRoutedPath = routedPath
	existing.ServerMountMode = ""
	if routedPath != "" {
		existing.ServerMountMode = "routed"
	}
	if err := applyConnectAccess(existing, opts, routedPath); err != nil {
		return connectResult{}, err
	}
	entriesByProvider, err := entriesByProviderForKBs(existing, opts.Providers, opts.Name, opts.ServerURL, entryKBs, routedPath)
	if err != nil {
		return connectResult{}, err
	}
	claudeDirs, claudeDirWarnings := claudeConfigDirs(opts.Dir, existing)
	// 2. Fetch and verify the manifest BEFORE anything is written (best-effort:
	// a server that is down defers the sync and still lets connect write). A bad
	// signature pin or a rejected token used to be found after the agents' MCP
	// entries had been removed and rewritten and the bootstrap hook installed,
	// leaving the agents on the new server while the config still named the old
	// one, with the message saying only that .cartographer.yaml was not updated.
	pullKBs := existing.KnownKBs
	if healthErr == nil {
		pullKBs = kbs
	}
	// Clients travels with it: connecting a provider must not pull or
	// materialize a KB it is not bound to (D170).
	pullCfg := connectPullConfig(existing, opts, pullKBs)
	// The holds sync applies (heldKBs): a KB the server could not mount now is
	// kept, not pruned, and out of the pull set.
	var held []heldKB
	if healthErr == nil && facts.health != nil {
		held = heldKBs(existing.KnownKBs, kbs, facts.health.SkippedKBs, declaredTransversal(pullCfg, opts.Providers))
		pullCfg.HeldKBs = heldNames(held)
	}
	// A provider whose projections cannot be resolved (an explicit workspace
	// that is gone) costs only itself, as in sync (#1502).
	// A bare name another server had holds its provider, as in sync.
	if _, moved := holdBare(pullCfg, map[string][]string{opts.Name: pullKBs}, opts.Providers, nil, nil); len(moved) > 0 {
		return connectResult{}, fmt.Errorf("%s: %w; nothing was written", moved[0].Provider, moved[0].Err)
	}
	projections, providerFailures := allProjectionsPartial(pullCfg, opts.Providers, opts.Dir)
	var holdWarnings []string
	for _, f := range providerFailures {
		holdWarnings = append(holdWarnings, fmt.Sprintf("%s: not projected: %v", f.Provider, f.Err))
	}
	manifests, pullErr := connectPull(pullCfg, projections)
	if errors.Is(pullErr, provisioning.ErrSignature) {
		// The server answered; what failed is a pin. Nothing was written, so the
		// wrong key is not kept in .cartographer.yaml (#1282).
		return connectResult{}, fmt.Errorf("skill signatures do not verify against the pinned keys (fix or remove the pin with --pin-key / --unpin-key <kb>; knowledge_bases.<kb>.signing_keys in %s); the server is reachable; nothing was written: %w", clientconfig.FileName, pullErr)
	} else if isRejectedCredential(pullErr) {
		// The server answered and refused the credential: not "unreachable", and
		// saving a config that cannot sync would hide it (#1299).
		return connectResult{}, rejectedTokenError(opts.Auth, opts.Token, pullErr)
	}

	var retainedKBs []string
	// persist writes .cartographer.yaml and the token file. It runs once before
	// the first provider file is written and again at the end: a connect that
	// fails part-way (a config dir that is not writable) then leaves the client
	// config naming the providers it started on, so `status`, `sync` and a
	// second `connect` see what is there instead of "no client config found"
	// beside half-written provider files (#2195).
	persist := func(early bool) error {
		existing.ServerURL, existing.ServerName, existing.Auth, existing.Token = opts.ServerURL, opts.Name, opts.Auth, opts.Token
		// Set on purpose, even when equal to the default Load applied.
		existing.Assigned("server.url", "server.name", "server.token")
		existing.AllowInsecureHTTP = opts.AllowInsecureHTTP
		existing.CAFilePath = opts.CAFile
		// The early save keeps the previous list: the refusals below read it to
		// know which KBs still have a stale entry of ours.
		if healthErr == nil && !early {
			existing.KnownKBs = withRetainedKBs(kbs, retainedKBs)
		}
		for _, p := range opts.Providers {
			existing.AddAgent(p)
		}
		if healthErr == nil && !early { // the first connect records each owner
			existing.NoteBound(map[string][]string{opts.Name: kbs})
		}
		if opts.DryRun {
			return nil
		}
		if err := saveKeepingForm(opts.errw(), opts.Dir, existing, opts.FileWarned); err != nil {
			return err
		}
		return syncTokenFile(opts)
	}
	// partial words an error after the first write: what is on disk and how to resume.
	partial := func(err error) error {
		if opts.DryRun || err == nil {
			return err
		}
		return fmt.Errorf("%w\nconnect stopped part-way: %s is saved in %s, and the MCP entries of %s may be written in part; fix the cause and run `cartographer connect --agents %s` again to finish (`cartographer disconnect --agents %[5]s` undoes it)",
			err, clientconfig.FileName, opts.Dir, strings.Join(opts.Providers, ", "), strings.Join(opts.Providers, ","))
	}

	if err := persist(true); err != nil {
		return connectResult{}, err
	}
	// A symlinked config file or directory is refused for its provider only
	// (D148): the refusal is a warning, the other providers proceed.
	var refusalNotes []string
	noteOnDiskBridgeCommand(opts.Providers, entriesByProvider, opts.Dir, claudeDirs)
	if _, _, err := removeMCPEntries(opts.Name, existing.KnownKBs, providersToClear(opts.Providers, entriesByProvider), opts.Dir, claudeDirs, opts.Auth, opts.tokenEnvName(), opts.DryRun, entriesByProvider); provisioning.IsRefusal(err) {
		refusalNotes = refusalWarnings(err)
		// Their stale entries stay, so these KBs stay in known_kbs (as in sync).
		retainedKBs = refusedEntryKBs(err, opts.Name, existing.KnownKBs)
	} else if err != nil {
		return connectResult{}, partial(err)
	}
	authorWarnings := setEntryAuthors(existing, entriesByProvider, globalIdentFn)
	configsWritten, configWarnings, refusedMCP, corruptMCP, unusableMCP, err := applyMCPEntriesRefusals(entriesByProvider, opts.Providers, opts.Dir, claudeDirs, opts.Auth, opts.tokenEnvName(), opts.DryRun)
	if err != nil {
		return connectResult{}, partial(err)
	}
	configWarnings = appendUnique(append(configWarnings, authorWarnings...), refusalNotes...)
	// A routed server writes one entry per provider, and one entry cannot
	// collide with itself: the flat-namespace warning (D102) has nothing to
	// warn about and firing it would be noise.
	if routedPath == "" {
		if w := kiroFlatNamespaceWarning(opts.Providers, entriesByProvider, effectiveToolPrefixes(facts, healthErr), healthErr); w != "" {
			configWarnings = append(configWarnings, w)
		}
	}
	if w := toolIdentifierBudgetWarning(opts.Providers, entriesByProvider, facts, healthErr); w != "" {
		configWarnings = append(configWarnings, w)
	}
	if slices.Contains(opts.Providers, string(configurator.ProviderClaudeCode)) {
		configWarnings = append(configWarnings, claudeDirWarnings...)
	}
	if w := literalTokenWarning(opts.Auth, opts.Token); w != "" {
		configWarnings = append(configWarnings, w)
	}

	// 1b. Ensure the bootstrap hook (D60): purely local, independent of the
	// server manifest fetched in step 2 above. It is installed only after that
	// fetch has ruled out a signature failure and a rejected token (nothing is
	// written on those), but still when the fetch is deferred (server down at
	// connect time), since it is exactly what lets a later session self-heal once
	// the server comes back.
	warnDroppedEntries(opts.errw(), opts.Dir)
	hookWarnings, hookRefused, err := ensureBootstrapRefusals(opts.Providers, opts.Dir, opts.DryRun)
	if err != nil {
		return connectResult{}, partial(fmt.Errorf("ensure bootstrap hook: %w", err))
	}
	configWarnings = appendUnique(configWarnings, hookWarnings...)

	// 2b. Materialize what step 2 fetched (before any write, above).
	// An entry whose provider's config was refused was not written: not announced.
	written := map[string][]mcpEntry{}
	for p, es := range entriesByProvider {
		if !slices.Contains(refusedMCP, p) {
			written[p] = es
		}
	}
	mcpEntries := allEntryNames(written)
	res := connectResult{Providers: opts.Providers, ConfigsWritten: configsWritten, MCPEntries: mcpEntries, Warnings: append(slices.Clone(configWarnings), holdWarnings...)}
	if pullErr != nil {
		res.Deferred = true
		res.DeferredErr = pullErr
	} else {
		materialize := func() (map[string]provisioning.AppliedResult, error) {
			// The placeholder step below fills existing.Paths after the pull.
			pullCfg.Paths = existing.Paths
			var pruneDenied []string
			var writeDenied []writeDenial
			heldTransversal := map[string][]string{}
			for _, p := range opts.Providers {
				if names := pullCfg.HeldTransversalKBs(p); len(names) > 0 {
					heldTransversal[p] = names
				}
			}
			port := portabilityFor(pullCfg, syncStreams{Out: opts.Out, Err: opts.Out}, held, followingProviders(pullCfg, opts.Providers), heldTransversal).collecting(&pruneDenied, &writeDenied)
			out, err := materializeForProviders(manifests, projections, opts.Dir, facts.Version, opts.DryRun, false /* noHeal */, port, kbOrderForProviders(pullCfg, opts.Providers), existing.ApprovedMCPHashes())
			if len(pruneDenied) > 0 {
				res.Warnings = appendUnique(res.Warnings, "could not remove files of unbound workspaces (permission denied; retried next sync): "+escapeControl(strings.Join(pruneDenied, ", ")))
			}
			if len(writeDenied) > 0 {
				res.Warnings = appendUnique(res.Warnings, writeDeniedSummary(denialLines(writeDenied)))
			}
			return out, err
		}
		applied, err := materialize()
		if err != nil {
			return connectResult{}, partial(err)
		}
		// The placeholder step (D262): the keys are only known now, after the
		// pull, so this is where they can be asked for. Answers go into
		// existing.Paths — saved with the rest of the config below — and the
		// instructions block is materialized once more so its table carries
		// them; everything else is already in place and is a no-op.
		if opts.PromptPaths && !opts.DryRun {
			if rows := unresolvedRowsOf(applied, existing.IgnoredPaths); len(rows) > 0 {
				answers, err := runPathsForm(rows)
				if err != nil {
					return connectResult{}, partial(fmt.Errorf("placeholder step: %w", err))
				}
				if len(answers) > 0 {
					if existing.Paths == nil {
						existing.Paths = map[string]string{}
					}
					for id, path := range answers {
						key, kind := pathsConfigKey(id)
						for _, w := range pathWarnings(kind, path) {
							res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %s", id, w))
						}
						existing.Paths[key] = path
					}
					if applied, err = materialize(); err != nil {
						return connectResult{}, partial(err)
					}
				}
			}
		}
		dropPullDuplicates(applied, manifests)
		res.Applied = applied
		// What the server left out of its catalogue (#1775), once per run.
		res.Warnings = appendUnique(res.Warnings, manifestIssues(manifests)...)
	}
	res.Skipped = markUnusable(skippedParts(refusedMCP, hookRefused, res.Applied), unusableMCP)
	res.CorruptMCP = corruptMCP

	// 3. Persist .cartographer.yaml (again: it was saved before the first write).
	if err := persist(false); err != nil {
		return connectResult{}, err
	}

	return res, nil
}

// syncTokenFile keeps the private token file (D699) in step with connect: with
// auth on and the env var set, the file gets a copy for unattended runs; with
// auth off, a stale copy goes away and its removal is named. With auth on and the
// variable unset (a reconnect from a bare shell) the existing file is left alone.
func syncTokenFile(opts connectOptions) error {
	if !opts.Auth || strings.TrimSpace(opts.Token) == "" {
		return removeTokenFile(opts.out(), opts.errw(), opts.Dir, "", "", false)
	}
	// A literal token is in .cartographer.yaml (mode 0600) and wins over the
	// file: nothing to copy, and an old copy is left as it is (D906).
	if (&clientconfig.Config{Token: opts.Token}).LiteralToken() != "" {
		return nil
	}
	if tok := tokenSpecValue(opts.Token); tok != "" {
		return clientconfig.WriteToken(opts.Dir, tok)
	}
	return nil
}

// literalTokenWarning tells the person that a literal token does not reach the
// agents: their MCP entries can only name an environment variable, and nothing
// exports it for a literal. "" when auth is off or the token is a reference.
func literalTokenWarning(auth bool, token string) string {
	return literalTokenWarningFor(&clientconfig.Config{Auth: auth, Token: token})
}

// literalTokenWarningFor is literalTokenWarning for the server c is the view
// of, whose variable is its own.
func literalTokenWarningFor(c *clientconfig.Config) string {
	if !c.Auth || c.LiteralToken() == "" {
		return ""
	}
	return fmt.Sprintf("the token in %s is a literal: it reaches cartographer's own sync, but the agents' MCP entries read $%s, which nothing sets for them. Export $%[2]s in the environment that starts your agents, or use token: ${NAME} (the literal is never written into an agent's config)", clientconfig.FileName, c.TokenEnv())
}

// tokenEnvName is the environment variable the agents' MCP entries reference
// for this connect: the NAME of a `${NAME}` token, the default name for a
// literal one, which an entry cannot carry (D906).
func (o connectOptions) tokenEnvName() string {
	return (&clientconfig.Config{Token: o.Token}).TokenEnv()
}

// printMCPEntryLines reports the MCP entries emitted for providers, in the
// conditional under dryRun. Shared by connect and sync because both derive
// entries from the client config alone: without scoping to the providers that
// actually have an emitter, either would announce a write into a file it does
// not name and cannot have touched (D147).
func printMCPEntryLines(w io.Writer, providers, entries []string, dryRun bool) {
	for _, entry := range entries {
		if dryRun {
			fmt.Fprintf(w, "[dry-run] would write MCP entry %s\n", entry)
		} else {
			fmt.Fprintf(w, "wrote MCP entry %s\n", entry)
		}
	}
}

// printMCPEntryRemovals reports the MCP entries reconciliation removes.
// Only the ones NOT being rewritten are worth a line: an entry that is
// removed and immediately re-applied is an implementation detail of the
// rewrite, and printing it as a removal would make a no-op sync look
// destructive. Under --dry-run this is the half of the plan that was missing
// entirely (D172 WP4).
func printMCPEntryRemovals(w io.Writer, providers []string, removed map[string][]string, applied []string, dryRun bool) {
	keep := make(map[string]bool, len(applied))
	for _, name := range applied {
		keep[name] = true
	}
	seen := map[string]bool{}
	var gone []string
	for _, p := range providers {
		for _, name := range removed[p] {
			if keep[name] || seen[name] {
				continue
			}
			seen[name] = true
			gone = append(gone, name)
		}
	}
	sort.Strings(gone)
	for _, name := range gone {
		if dryRun {
			fmt.Fprintf(w, "[dry-run] would remove MCP entry %s\n", name)
		} else {
			fmt.Fprintf(w, "removed MCP entry %s\n", name)
		}
	}
}

// printKnownKBsChange reports the rewrite of .cartographer.yaml's known_kbs.
// A dry run that showed every artifact and every MCP entry but not this was
// an incomplete plan: the persisted KB list is what the next run reconciles
// against (D172 WP4).
func printKnownKBsChange(w io.Writer, previous, current []string, dryRun bool) {
	if sameStringSet(previous, current) {
		return
	}
	verb := "updated"
	if dryRun {
		verb = "[dry-run] would update"
	}
	fmt.Fprintf(w, "%s known_kbs: %s → %s\n", verb, kbListLabel(previous), kbListLabel(current))
}

// kbListLabel renders a KB list for a one-line diff, sorted so the two sides
// are comparable at a glance.
func kbListLabel(kbs []string) string {
	if len(kbs) == 0 {
		return "(none)"
	}
	out := append([]string(nil), kbs...)
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// sameStringSet compares two lists as sets: known_kbs order is not meaningful
// and reordering it is not a change worth reporting.
func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
		if seen[s] < 0 {
			return false
		}
	}
	return true
}

// resolveConnectKBs decides which KBs this connect binds the target providers
// to (D190).
//
// A provider that already carries an explicit binding is not a first connect:
// its recorded choice stands, and a `reconnect` or a re-run never silently
// re-opens a catalogue the operator narrowed. Only a provider with no binding
// yet must choose, and only when there is something to choose between.
func resolveConnectKBs(cfg *clientconfig.Config, opts connectOptions, facts serverFacts, healthErr error) ([]string, error) {
	if len(opts.KBs) == 0 && allProvidersBound(cfg, opts.Providers) {
		// Every target already declared its own binding: preserve it verbatim.
		return nil, nil
	}
	mounted := facts.Names
	listed := healthErr == nil && facts.Listed
	out, err := resolveKBSelection(opts.KBs, mounted, listed)
	if err == nil && listed {
		// A name in --exclude the server does not mount excludes nothing: a typo,
		// refused like a bound one (#2430).
		for _, name := range opts.Exclude {
			if !slices.Contains(mounted, name) {
				return nil, fmt.Errorf("the server does not mount KB %q in --exclude (mounted: %s)", name, formatKBList(mounted))
			}
		}
	}
	if err != nil && !listed && !opts.Auth && len(opts.KBs) == 1 && opts.KBs[0] == kbSelectionAll {
		// An anonymous /health lists no KB of a server that wants a token.
		err = fmt.Errorf("%w (a server with auth lists its KBs only to a token: pass --auth, with the token in $CARTOGRAPHER_TOKENS or the variable --token-env names)", err)
	}
	return out, err
}

// allProvidersBound reports whether every provider already has a binding
// recorded: a named list, or the all marker (a declared choice that resolves
// like the default, so BoundKBs alone does not tell it from "never chose") —
// the difference between "chosen" and "whatever is known", which BoundKBs is
// the only place allowed to resolve.
func allProvidersBound(cfg *clientconfig.Config, providers []string) bool {
	for _, p := range providers {
		if _, explicit := cfg.BoundKBs(p); !explicit && !cfg.FollowsServer(p) {
			return false
		}
	}
	return true
}

// existingOrDefault loads the client config for dir, falling back to the
// defaults when there is none yet — a first connect has no file, and that is
// exactly the case the KB selection exists for.
func existingOrDefault(dir string) *clientconfig.Config {
	if c, err := clientconfig.Load(dir); err == nil {
		return c
	}
	return clientconfig.Default()
}

// applyConnectAccess records --access for the providers of this run (D1184),
// in memory like the KB selection (the save is guarded by the dry run). The
// profile lives on the routed mount only and the workspace bridge does not
// carry it, so both cases are refused with the fix named. An empty opts.Access
// changes nothing: the persisted value stays.
func applyConnectAccess(cfg *clientconfig.Config, opts connectOptions, routedPath string) error {
	if opts.Access == "" {
		return nil
	}
	if opts.Access != clientconfig.AccessReadMin {
		return fmt.Errorf("--access %q: the only value is %q", opts.Access, clientconfig.AccessReadMin)
	}
	if routedPath == "" {
		return fmt.Errorf("--access %s: the read-only profile needs the routed mount, and this server does not offer it (or did not answer): point --server-url at a server with the routed endpoint", opts.Access)
	}
	for _, provider := range opts.Providers {
		if cfg.UsesBridge(provider, routedPath) {
			return fmt.Errorf("--access %s: %s runs through the bridge (%s), which does not carry the read-only profile: a read-only agent runs on the provider-global scope (remove the binding with `cartographer workspace unbind`, or connect another provider)", opts.Access, provider, bridgeReason(cfg, provider, routedPath))
		}
		if err := cfg.SetAccess(provider, opts.Access); err != nil {
			return err
		}
	}
	return nil
}

// bridgeReason says why provider's entry is the bridge: a workspace binding, an
// active plugin's tools, or both.
func bridgeReason(cfg *clientconfig.Config, provider, routedPath string) string {
	switch {
	case cfg.PluginOnlyBridge(provider, routedPath):
		return "an active plugin provides tools"
	case cfg.PluginProvidesTools():
		return "it has a workspace binding and an active plugin provides tools"
	}
	return "it has a workspace binding"
}

// lockHoldsNothing reports whether dir's lockfile records no projection: absent
// or empty mean no earlier install to migrate (#1302). An unreadable or
// unparseable lock may hide one, so it answers false and the first sync keeps
// the pre-approval migration (D1166).
func lockHoldsNothing(dir string) bool {
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	return err == nil && len(lf.Projections()) == 0
}

// printRestartHints says which sessions to restart: the MCP tools only exist
// for a provider that got an MCP entry, a cli provider loads the skills and
// instructions, and a provider with neither gets no line.
func printRestartHints(w io.Writer, providers []string) {
	var mcp, cli []string
	for _, p := range providers {
		switch {
		case usesCLI(configurator.Provider(p)):
			cli = append(cli, p)
		case !skipsMCPEntry(p):
			mcp = append(mcp, p)
		}
	}
	if len(mcp) > 0 {
		fmt.Fprintf(w, "restart the %s sessions to load the MCP tools\n", strings.Join(mcp, ", "))
	}
	if len(cli) > 0 {
		fmt.Fprintf(w, "restart the %s sessions to load the skills and instructions\n", strings.Join(cli, ", "))
	}
}

// connectPullConfig is the configuration the connect half projects and pulls
// from: a copy of the one loaded, with the server settings of this run and the
// KBs it pulls. It is a copy and not a hand-picked subset: a field the
// projections read (the scope, the workspace bindings, the derived state, the
// KB options) that was left out made connect and reconnect project a
// workspace-scoped provider at user scope until the next sync (#2845).
func connectPullConfig(existing *clientconfig.Config, opts connectOptions, pullKBs []string) *clientconfig.Config {
	pull := *existing
	pull.ServerURL, pull.ServerName, pull.Auth, pull.Token = opts.ServerURL, opts.Name, opts.Auth, opts.Token
	pull.AllowInsecureHTTP, pull.CAFilePath = opts.AllowInsecureHTTP, opts.CAFile
	pull.KnownKBs = pullKBs
	return &pull
}
