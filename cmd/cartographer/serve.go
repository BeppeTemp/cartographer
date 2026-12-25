package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/BeppeTemp/cartographer/internal/artifactsig"
	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/feedback"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/pluginserver"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
	"github.com/BeppeTemp/cartographer/internal/service"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
	"github.com/BeppeTemp/cartographer/internal/sops"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
	"github.com/BeppeTemp/cartographer/internal/webui"
)

// shutdownPushFlushTimeout bounds how long serve waits, at shutdown, for a
// pending async push (D76/WP4) to complete on any given KB before giving up
// and exiting anyway. Generous relative to pushFlushTimeout in mcpserver
// (per-request flushes) because this only runs once, at process exit.
const shutdownPushFlushTimeout = 10 * time.Second

// pushFlusher is what the shutdown needs of a KB; *kb.KB satisfies it.
type pushFlusher interface {
	FlushPush(timeout time.Duration) error
}

// namedFlusher carries the KB name with its flusher, so the log always names it.
type namedFlusher struct {
	name string
	f    pushFlusher
}

// flushPushes flushes every KB's pending push in parallel under ONE overall
// budget: all flushers start together and share it, so N KBs behind a slow
// remote cost one budget, not N (a sequential loop could outlast the k8s grace
// period or the service stop timeout and lose the very pushes D76/WP4 meant to
// save). The timeout is computed once, before any goroutine starts, so a late
// scheduled one never gets zero. It returns when every flusher has.
func flushPushes(flushers []namedFlusher, budget time.Duration) {
	remaining := budget
	var wg sync.WaitGroup
	for _, nf := range flushers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := nf.f.FlushPush(remaining); err != nil {
				log.Printf("flush pending push for KB %s: %v", nf.name, err)
			}
		}()
	}
	wg.Wait()
}

// shutdownHTTPTimeout bounds how long the HTTP server waits for in-flight
// requests to finish during a graceful shutdown before forcing close.
const shutdownHTTPTimeout = 10 * time.Second

// shutdownBackgroundTimeout is the ONE budget of the two waits after the drain
// (the bootstrap, then its background work). The supervisors stop a server in
// 30s (systemd TimeoutStopSec) or SIGKILL it at 20s (the cron backend,
// docs/deployment.md): drain + this + the push flush must fit under 20s. A var
// so a test shortens it.
var shutdownBackgroundTimeout = 5 * time.Second

// cmdServe runs the MCP server (stdio or HTTP), resolving configuration
// from --config/CARTOGRAPHER_CONFIG YAML, CARTOGRAPHER_* environment
// variables, and CLI flags (flag > env > YAML > default).
func cmdServe(args []string) int {
	// Name this build before anything can replace the file on disk: /health
	// reports it, and a hash taken after a swap would describe the new file.
	buildid.Self()
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	kbFlag := fs.String("kb", "", "Folder(s) of KB(s) to mount, comma-separated (or CARTOGRAPHER_KB); such a folder syncs only if it has a git remote")
	dataFlag := fs.String("data", "", "Directory whose direct subdirs are each a separate KB (or CARTOGRAPHER_DATA)")
	httpFlag := fs.String("http", "", "HTTP listen address, e.g. :39273 (or CARTOGRAPHER_HTTP)")
	tokensFlag := fs.String("tokens", "", "Comma-separated bearer tokens (or CARTOGRAPHER_TOKENS)")
	configFlag := fs.String("config", "", "Path to a YAML config file (or CARTOGRAPHER_CONFIG)")
	tlsEnabledFlag := fs.Bool("tls-enabled", false, "Serve HTTP over TLS 1.3 with tls.crt and tls.key of the credentials directory (or CARTOGRAPHER_TLS_ENABLED)")
	webEnabledFlag := fs.Bool("web-enabled", true, "Serve the embedded read-only Atlas UI at /ui/ and its API at /api/ui/v1 in HTTP mode (or CARTOGRAPHER_WEB_ENABLED)")
	apiEnabledFlag := fs.Bool("api-enabled", false, "Serve the public read-only API at /api/v1 in HTTP mode (or CARTOGRAPHER_API_ENABLED)")
	updateCheckFlag := fs.Bool("update-check", true, "Look up the latest release once a day and report it in /health and kb_status when newer, and let the Atlas read the release history on demand; off, neither call is made (or CARTOGRAPHER_UPDATE_CHECK)")
	logFileFlag := fs.String("log-file", "", "Append the server log to this file instead of stderr (created if absent; never rotated)")
	supervisedFlag := fs.Bool("supervised", false, "Say that a service manager restarts this process when it exits non-zero (release candidates' Windows task passed it; now the service env file carries the marker; or CARTOGRAPHER_SUPERVISED=1)")
	envFileFlag := fs.String("env-file", "", "File of NAME=value lines holding the proxy and CA variables the service records (HTTPS_PROXY, HTTP_PROXY, NO_PROXY, SSL_CERT_FILE and lowercase forms); any other line is ignored")
	fs.Parse(dropRemovedFlags(args))
	if *supervisedFlag {
		os.Setenv(supervisedEnv, "1")
	}

	// Before anything else can log: a service definition that names a log file
	// expects everything in it, the startup lines included.
	if *logFileFlag != "" {
		f, err := redirectServerLog(*logFileFlag)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		// The service shape: close the console window a Scheduled Task
		// opens, which would otherwise stop the server when closed (D1479).
		detachOwnConsole()
	}

	// The env file `service install` wrote beside the config is read without
	// being named (#2094): a flag in the service definition would make a
	// downgraded service exit 2. --env-file stays for the definitions release
	// candidates wrote. It comes before the config load and the retry logic:
	// the supervision marker it carries decides whether a failed clone exits.
	if p := serviceEnvFile(*envFileFlag, envFallback(*configFlag, "CARTOGRAPHER_CONFIG")); p != "" {
		applyEnvFile(p, *envFileFlag == "")
	}

	overrides := config.FlagOverrides{
		HTTP:        httpFlag,
		KB:          kbFlag,
		Data:        dataFlag,
		Tokens:      tokensFlag,
		WebEnabled:  webEnabledFlag,
		TLSEnabled:  tlsEnabledFlag,
		APIEnabled:  apiEnabledFlag,
		UpdateCheck: updateCheckFlag,
	}
	// The strict resolution of every token_file seeds tokenFiles with the value
	// each path had at start: the reload (below) keeps it when the file is bad.
	tokenFiles := config.NewTokenFileState()
	cfg, err := loadServeConfigState(fs, overrides, *configFlag, false, tokenFiles)
	if err != nil {
		log.Fatal(err)
	}
	announceConfig(cfg, envFallback(*configFlag, "CARTOGRAPHER_CONFIG"))
	// The pins are checked before anything is mounted or listened on. Their
	// roles expand into auth.roles (the reload applies the same plugins)
	// and their presets feed preset_list.
	serverPlugins, atlasOnes, err := loadPinnedPlugins(cfg)
	if err != nil {
		log.Fatal(err)
	}
	// A view over a route that is not a public GET stops the start.
	if err := mcpserver.ValidateAtlasPlugins(atlasOnes); err != nil {
		log.Fatal(err)
	}
	atlasPlugins = atlasOnes
	if atlasPages, err = pinnedPages(cfg, atlasOnes); err != nil {
		log.Fatal(err)
	}
	if cfg.Auth, err = config.ExpandPluginRoles(cfg.Auth, serverPlugins, time.Time{}); err != nil {
		log.Fatal(err)
	}
	serverPresets = presetEntries(serverPlugins)
	if err := installPersonalData(serverPlugins); err != nil {
		log.Fatal(err)
	}
	if serverPluginTools, err = pluginTools(cfg, serverPlugins); err != nil {
		log.Fatal(err)
	}
	logServerPlugins(serverPlugins, serverPluginTools)
	if serverBranding, err = pluginserver.ActiveBranding(atlasOnes); err != nil {
		log.Fatalf("config: plugins: %v", err)
	}
	logServerBranding(serverBranding, cfg.Web.Enabled)
	if serverHooks, err = buildServerHooks(cfg, serverPlugins); err != nil {
		log.Fatal(err)
	}
	logServerHooks(serverHooks)
	serverIdentityHook = identityHookFrom(serverHooks)
	serverGrantsHook = grantsHookFrom(serverHooks)

	configPath := envFallback(*configFlag, "CARTOGRAPHER_CONFIG")
	runServe(cfg, &authReload{
		Path:  configPath,
		Files: tokenFiles,
		Load: func() (config.AuthConfig, error) {
			c, err := loadServeConfigState(fs, overrides, *configFlag, true, tokenFiles)
			if err != nil {
				return config.AuthConfig{}, err
			}
			return config.ExpandPluginRoles(c.Auth, serverPlugins, time.Time{})
		},
	})
	return 0
}

// loadServeConfig resolves the effective *config.Config for `serve`:
// YAML (if a config path is given) → env overrides → explicit flag overrides.
// Flags are applied only for those actually passed on the command line
// (fs.Visit), so unset flags never clobber env/YAML values.
//
// A token whose expires_at is already past does not stop the start (D2110):
// it stays in the set, the store refuses it at lookup and logExpiredTokens
// names it, so a pod restarting after an expiry is not a crash loop and an
// all-expired set still enforces authentication. An unparseable expires_at
// stays an error.
func loadServeConfig(fs *flag.FlagSet, overrides config.FlagOverrides, configFlagVal string) (*config.Config, error) {
	return loadServeConfigAt(fs, overrides, configFlagVal, false)
}

// loadServeConfigAt is loadServeConfig with a reload flag. Neither start nor
// reload judges expires_at against the clock (zero time, see above; the reload
// drops it, authReloader.dropExpired). A reload also drops a token of an
// unpinned plugin instead of refusing the file.
func loadServeConfigAt(fs *flag.FlagSet, overrides config.FlagOverrides, configFlagVal string, reload bool) (*config.Config, error) {
	return loadServeConfigState(fs, overrides, configFlagVal, reload, config.NewTokenFileState())
}

// loadServeConfigState is loadServeConfigAt with the token_file state of the
// caller (see config.ResolveTokenFiles): a start resolves every file strictly,
// for every transport and every auth.mode, and records what it read; a reload
// keeps, per entry, the previous token of a file that is bad now.
func loadServeConfigState(fs *flag.FlagSet, overrides config.FlagOverrides, configFlagVal string, reload bool, tokenFiles *config.TokenFileState) (*config.Config, error) {
	configPath := envFallback(configFlagVal, "CARTOGRAPHER_CONFIG")

	var cfg *config.Config
	if configPath != "" {
		c, err := config.Load(configPath)
		if err != nil {
			return nil, fmt.Errorf("config load %q: %w", configPath, err)
		}
		cfg = c
	} else {
		cfg = config.Default()
	}

	if err := config.FromEnv(cfg); err != nil {
		return nil, err
	}

	explicit := config.FlagOverrides{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "http":
			explicit.HTTP = overrides.HTTP
		case "kb":
			explicit.KB = overrides.KB
		case "data":
			explicit.Data = overrides.Data
		case "tokens":
			explicit.Tokens = overrides.Tokens
		case "web-enabled":
			explicit.WebEnabled = overrides.WebEnabled
		case "tls-enabled":
			explicit.TLSEnabled = overrides.TLSEnabled
		case "api-enabled":
			explicit.APIEnabled = overrides.APIEnabled
		case "update-check":
			explicit.UpdateCheck = overrides.UpdateCheck
		}
	})
	config.ApplyFlags(cfg, explicit)

	// Validate the configuration that will actually be served, not just the
	// YAML: environment- and flag-supplied tokens reach the listener too, and
	// an invalid one used to widen access rather than stop startup (D179).
	// A token bound to a plugin must name a pinned one. Judged on the effective
	// set, after the overrides. A reload (zero time) drops the token instead of
	// refusing the file: unpinning a plugin must revoke its token at once, not
	// leave it valid until restart behind a refused reload.
	if reload {
		var dropped []string
		cfg.Auth.Tokens, dropped = config.DropUnpinnedPluginTokens(cfg.Auth.Tokens, cfg.Plugins)
		for _, d := range dropped {
			log.Printf("auth reload: token %s dropped: its plugin is no longer pinned and enabled in plugins", d)
		}
	} else if err := config.PluginTokensPinned(cfg.Auth.Tokens, cfg.Plugins); err != nil {
		return nil, fmt.Errorf("config: auth: %w", err)
	}
	if err := config.ValidateTokenFileNames(cfg.Auth.Tokens, cfg.CredentialsPath()); err != nil {
		return nil, fmt.Errorf("config: auth: %w", err)
	}
	resolved, _, commitFiles, err := config.ResolveTokenFilesCandidate(cfg.Auth.Tokens, tokenFiles, !reload)
	if err != nil {
		return nil, fmt.Errorf("config: auth: %w", err)
	}
	cfg.Auth.Tokens = resolved
	if err := config.ValidateAuthAt(cfg.Auth, time.Time{}); err != nil {
		return nil, fmt.Errorf("config: auth: %w", err)
	}
	// A configuration that asks for the server git profile, or still names a
	// kbs[].git_branch (both removed, D903; the second is now spelled
	// kbs[].branch, D1093), stops here, before anything is realigned or
	// mounted: ignoring either would send writes to another branch, the one the
	// operator had protected or the remote's default. The refusal says to rename.
	if err := cfg.RefusalError(); err != nil {
		return nil, err
	}
	// The registry block needs a restart and must not refuse a token reload.
	refused := ""
	if err := kbregistry.CheckConfig(cfg); err != nil {
		if !reload {
			return nil, fmt.Errorf("config: %w", err)
		}
		if refused = err.Error(); refused != registryRefused {
			log.Printf("auth reload: %v; keeping the registry in force", err)
		}
	}
	registryRefused = refused

	// The token file state follows the configuration only once it is accepted:
	// a refused reload leaves the values and paths in force as they were.
	commitFiles()
	return cfg, nil
}

// registryRefused is the registry error last logged, so a poll that retries a
// refused file does not repeat it. Reloads are serialised (authReloader.mu).
var registryRefused string

// kbMount pairs a resolved filesystem path and resolved name with the
// config.KBSpec it came from, so each KB carries its own policy through the
// open/init step. Name is resolved once via resolveKBName (D53) — before the
// files named after the KB in the credentials directory are looked up (D905) —
// so it is used verbatim afterwards instead of being re-derived. KBs
// auto-discovered from --data have a zero-value Spec; their Name is just the
// directory basename (no config.KBSpec to carry an override).
type kbMount struct {
	Path string
	Name string
	Spec config.KBSpec
	// Discovered marks a KB found by scanning Data rather than declared in a
	// kbs[] entry: it has no KBSpec, so remote, name and branch are at their
	// zero value and only an entry can set them (D151, D1093). Carried
	// explicitly rather than inferred from an empty Spec, because an operator
	// who writes kbs: [{path: ...}] with no options also has a zero Spec, and
	// that KB is configured — it chose the defaults.
	Discovered bool
	// Judged marks a mount whose tree is checked for being a foreign code
	// repository (kb.CheckForeignTree): a discovered folder and a remote clone.
	// A --kb folder is the operator's explicit choice and is never judged.
	Judged bool
}

// judgeMount is kb.CheckForeignTree for a Judged mount, the zero verdict for
// any other.
func judgeMount(m kbMount) kb.ForeignVerdict {
	if !m.Judged {
		return kb.ForeignVerdict{}
	}
	return kb.CheckForeignTree(m.Path)
}

// foreignReasonFor is the refusal of a Judged mount that is a code repository
// holding only the skeleton of a KB, "" when it is to be mounted (not foreign,
// has pages, or allowed by kbs[].allow_foreign). The reason names the manifest
// and no path: it is shown to clients.
func foreignReasonFor(cfg *config.Config, m kbMount, v kb.ForeignVerdict) string {
	if cfg.AllowForeign(m.Name) || !v.Foreign || !v.ScaffoldOnly {
		return ""
	}
	return fmt.Sprintf("foreign_tree: a code repository (%s) with only the skeleton of a KB; set kbs[].allow_foreign: true to serve it", strings.Join(v.Manifests, ", "))
}

// mountRootKey is the identity of a mounted directory: absolute, symlinks
// resolved when the path exists, so two spellings of one directory compare equal.
func mountRootKey(path string) string {
	abs := absPath(path)
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

// stdioMountsError refuses a stdio server asked to mount several KBs: stdio
// serves exactly one, and silently serving the first would hide the rest.
func stdioMountsError(mounts []kbMount) error {
	if len(mounts) <= 1 {
		return nil
	}
	seen := make(map[string]bool, len(mounts))
	var names []string
	for _, m := range mounts {
		key := mountRootKey(m.Path)
		if seen[key] {
			continue
		}
		seen[key] = true
		names = append(names, fmt.Sprintf("%s (%s)", m.Name, m.Path))
	}
	if len(names) <= 1 {
		return nil
	}
	return fmt.Errorf("the stdio transport serves exactly one KB, but %d are configured: %s; pick one with --kb <path>, or serve over HTTP (--http)", len(names), strings.Join(names, ", "))
}

// kbBootstrap is what bootstrapKBs hands to the transport: the mounted KBs and
// their per-KB wiring, index-aligned (D348).
type kbBootstrap struct {
	kbs             []*kb.KB
	names           []string
	artifactSigners []ed25519.PrivateKey
	sqlIdxs         map[string]*sqlindex.Index
	// skipped are the KBs that could not be mounted (#1963); retries are the
	// clones among them that are attempted again (skippedkbs.go).
	skipped *mcpserver.SkippedKBs
	retries []cloneRetry
}

// bootstrapKBs clones remote KBs, opens every mount, wires it and reconciles
// its SQL index. It is the slow part of startup: in HTTP mode it runs after
// the listener is up (D348), in stdio before the transport. phase reports
// "cloning", "mounting" and "indexing" for /health. Over HTTP a KB that
// cannot be cloned or opened is skipped and reported (#1963); over stdio, and
// for any other failure, it is fatal, as it always was.
func bootstrapKBs(cfg *config.Config, phase func(string)) kbBootstrap {
	// Collect all KB mounts: explicit KBSpec paths first (local, then
	// remote clones — each carrying its own spec), then auto-discovered from
	// Data (zero-value spec). A KB's credentials are files named after it in
	// the credentials directory, whatever its origin (D905).
	phase, endPhases := timedPhases(phase, time.Now)
	phase("cloning")
	credDir := cfg.CredentialsPath()
	skipped := mcpserver.NewSkippedKBs()
	var retries []cloneRetry
	var firstOpenErr error // the first KB that would not open, for the fatal when none mounts
	var mounts []kbMount
	// The clones run first, several at a time; their results are applied below in
	// the order of kbs[], so mounts, skips and retries do not depend on timing.
	var remotes []config.KBSpec
	var cloneKeys []string
	for _, spec := range cfg.KBs {
		if spec.Remote != "" {
			remotes = append(remotes, spec)
			// Lower-cased: a case-insensitive filesystem makes "A" and "a" one directory.
			cloneKeys = append(cloneKeys, strings.ToLower(resolveKBName(spec, "")))
		}
	}
	clones := runCloneJobs(maxParallelClones, cfg.HTTP == "", cloneKeys, func(i int) cloneOutcome {
		spec := remotes[i]
		name := resolveKBName(spec, "")
		missing := !isGitRepoDir(filepath.Join(cfg.Data, name))
		start := time.Now()
		dest, err := ensureClonedKBOn(spec.Remote, name, cfg.Data, spec.BranchOverride, gitEnvForKB(name, credDir)...)
		if err == nil && missing {
			log.Printf("KB %q: clone finished in %s", name, time.Since(start).Round(time.Millisecond))
		}
		return cloneOutcome{dest: dest, err: err}
	})
	for _, spec := range cfg.KBs {
		if spec.Remote != "" {
			name := resolveKBName(spec, "")
			dest, err := clones[0].dest, clones[0].err
			clones = clones[1:]
			if err != nil {
				reason := skipReason(err)
				if hint := credentialHint(spec.Remote, name, credDir); hint != "" {
					err = fmt.Errorf("%w\n%s", err, hint)
				}
				if cfg.HTTP == "" {
					log.Fatalf("KB remote %q: %v", gitx.RedactRemoteURL(spec.Remote), err)
				}
				// The others still serve (#1963): this one is reported and the clone retried.
				log.Printf("ERROR: KB %q (remote %s) is skipped, the clone failed: %v", name, gitx.RedactRemoteURL(spec.Remote), err)
				skipped.Set(mcpserver.SkippedKB{Name: name, Reason: reason, Retrying: true})
				retries = append(retries, cloneRetry{spec: spec, name: name})
				continue
			}
			mounts = append(mounts, kbMount{Path: dest, Name: name, Spec: spec, Judged: true})
			continue
		}
		if spec.Path != "" {
			mounts = append(mounts, kbMount{Path: spec.Path, Name: resolveKBName(spec, spec.Path), Spec: spec})
		}
	}
	if cfg.Data != "" {
		discovered, err := discoverKBPaths(cfg.Data, cfg.CredentialsPath())
		if err != nil {
			log.Fatalf("--data discovery failed: %v", err)
		}
		// Skip paths already mounted explicitly: a remote KB cloned under
		// Data (ensureClonedKB) would otherwise be re-discovered here and only
		// discarded downstream by the name dedup, with a spurious collision warning.
		mounted := make(map[string]bool, len(mounts))
		for _, m := range mounts {
			mounted[mountRootKey(m.Path)] = true
		}
		for _, p := range discovered {
			if mounted[mountRootKey(p)] {
				continue
			}
			mounts = append(mounts, kbMount{Path: p, Name: filepath.Base(p), Discovered: true, Judged: true})
		}
	}

	if len(mounts) == 0 {
		// A configured-but-empty data dir is a legitimate fresh state for the
		// native local service (`cartographer service install` on a new
		// machine): in HTTP mode start with zero KBs — /health stays up, KBs
		// appear at the next restart. Stdio needs exactly one KB, and with no
		// KB source configured at all the fail-fast still applies.
		if cfg.Data == "" || cfg.HTTP == "" {
			fmt.Fprintln(os.Stderr, "Error: no KBs configured (--kb/CARTOGRAPHER_KB, --data/CARTOGRAPHER_DATA, or kbs:/data: in the YAML config)")
			os.Exit(1)
		}
		log.Printf("warning: data dir %s has no KBs yet — serving 0 KBs; create a subdirectory (or add kbs: entries) and restart", cfg.Data)
	}

	if cfg.HTTP == "" {
		if err := stdioMountsError(mounts); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	}

	phase("mounting")
	local := localServer(cfg)
	seenNames := make(map[string]string) // name → first path seen
	seenRoots := make(map[string]string) // effective root → name of the first mount
	var kbs []*kb.KB
	var kbNames []string                       // index-aligned with kbs
	var kbArtifactSigners []ed25519.PrivateKey // index-aligned with kbs
	var refused []mcpserver.SkippedKB          // listed after the loop, unless the name is mounted
	for _, m := range mounts {
		// The same directory spelled two ways (a relative path, a symlink) is one
		// KB: mounting it twice would open its index.db twice and leave the first
		// handle open in sqlIdxs.
		if first, ok := seenRoots[mountRootKey(m.Path)]; ok {
			log.Printf("warning: KB %q (%s) is the same directory as KB %q — mounting it once", m.Name, m.Path, first)
			continue
		}
		// The foreign check runs BEFORE openMountedKB: kb.Open writes into
		// .git/info/exclude of whatever it opens, which would touch the code
		// repository this check exists to leave alone.
		foreignVerdict := judgeMount(m)
		if reason := foreignReasonFor(cfg, m, foreignVerdict); reason != "" {
			if cfg.HTTP == "" {
				log.Fatalf("KB %q (%s): %s", m.Name, m.Path, reason)
			}
			log.Printf("ERROR: KB %q (%s) is skipped: %s", m.Name, m.Path, reason)
			skipped.Set(mcpserver.SkippedKB{Name: m.Name, Reason: reason})
			continue
		}
		var k *kb.KB
		var err error
		k, err = openMountedKB(m.Path)
		if err != nil {
			if cfg.HTTP == "" {
				log.Fatal(err)
			}
			// The others still serve (#1963): this one is reported, not hidden.
			reason := "the path is not a KB: create it with `cartographer kb create`, or fix kbs[].path"
			if _, statErr := os.Stat(m.Path); statErr != nil {
				reason = "path missing: moved? update kbs[].path"
			}
			log.Printf("ERROR: KB %q (%s) is skipped: %s: %v", m.Name, m.Path, reason, err)
			skipped.Set(mcpserver.SkippedKB{Name: m.Name, Reason: reason})
			if firstOpenErr == nil {
				firstOpenErr = err
			}
			continue
		}
		k.SetForeignTree(foreignVerdict, cfg.AllowForeign(m.Name))
		k.SyncInWindow = kb.DefaultSyncInWindow
		k.SyncOutDebounce = kb.SyncOutDebounceFor(os.Getenv)
		k.GitEnv = gitEnvForKB(m.Name, credDir)
		if n, e, ok := cfg.IdentityFor(m.Name); ok {
			k.SetDefaultIdentity(n, e)
		} else if local && !cfg.HasIdentityEntry(m.Name) {
			// A personal install commits as the user who runs it, never as the
			// technical local-admin identity (D1974); with none
			// to derive, a write to a KB with a remote is refused.
			k.SetIdentityRequired(true)
			if n, e, ok := localIdentFn(m.Path); ok {
				k.SetDefaultIdentity(n, e)
				log.Printf("KB %q commits as %s <%s>, the git identity of the user running the server", m.Name, n, e)
			} else if _, remote := k.HasRemote(); remote {
				// Only a KB with a remote refuses a write for the missing identity
				// (IdentityRefusal): for one without, the warning would be false.
				log.Printf("warning: KB %q has no git identity: %s", m.Name, kb.IdentityMissingMessage)
			}
		}
		k.SetBranchOverride(m.Spec.BranchOverride)
		kbName := m.Name
		k.SetSopsAgeKeyResolver(func() string { return resolveSopsAgeKeyFile(credDir, kbName) })
		k.CredentialsDir = credDir
		// The KB's settings.yaml is brought up to date first (D903): a retired
		// key is dropped, in one commit of its own, and a KB that still asks for
		// the server git profile does not mount at all.
		if refusal := realignKBSettings(k, m.Name); refusal != "" {
			log.Printf("ERROR: KB %q (%s) refuses to mount: %s", m.Name, m.Path, refusal)
			refused = append(refused, mcpserver.SkippedKB{Name: m.Name, Reason: refusal})
			continue
		}
		// The KB's own settings.yaml wins over kbs[] (D746): resolve it first,
		// then every policy read below sees the effective spec. A later pull
		// or edit re-resolves through k.SettingsReload.
		serverSpec, mountName := m.Spec, m.Name
		m.Spec = applyKBPolicy(k, cfg, serverSpec, mountName, false)
		k.SettingsReload = func(k *kb.KB) { applyKBPolicy(k, cfg, serverSpec, mountName, true) }
		k.Discovered = m.Discovered
		name := m.Name
		if name == strings.TrimPrefix(mcpserver.RoutedMountPath, "/mcp/") {
			// The routed endpoint's own path (D288): a KB with this name would
			// be unreachable through /mcp/<name> and ambiguous next to it.
			log.Printf("ERROR: KB %q (%s) collides with the routed endpoint %s — skipping it; rename the KB", name, m.Path, mcpserver.RoutedMountPath)
			skipped.Set(mcpserver.SkippedKB{Name: name, Reason: reservedNameReason})
			continue
		}
		if prev, ok := seenNames[name]; ok {
			log.Printf("warning: KB name collision %q (first: %s, duplicate: %s) — skipping duplicate", name, prev, m.Path)
			continue
		}
		if m.Spec.Remote != "" {
			warnRemoteChanged(k, name, m.Spec.Remote)
		}
		seenNames[name] = m.Path
		seenRoots[mountRootKey(m.Path)] = name
		artifactSigner, signed, err := loadArtifactSigner(credDir, name)
		if err != nil {
			log.Fatalf("KB %q artifact signing seed invalid: %v", name, err)
		}
		if signed {
			log.Printf("KB %q provisioning artifact signing enabled (key ID %s)", name, artifactsig.KeyID(artifactSigner.Public().(ed25519.PublicKey)))
		}
		if _, scanErr := contract.BuildManifest(nil, map[string]string{name: k.Root}, contract.BuildOptions{
			SkillDiagnostic: func(message string) { log.Printf("warning: %s", message) },
		}); scanErr != nil {
			log.Printf("warning: KB %q MCP descriptor scan: %v", name, scanErr)
		}
		kbs = append(kbs, k)
		kbNames = append(kbNames, name)
		kbArtifactSigners = append(kbArtifactSigners, artifactSigner)
		// A KB discovered under data: is the documented default layout, so start-up
		// says nothing about it. What D151 needed stays visible where it is looked
		// for: `cartographer doctor` reports the capability as discovered, and its
		// policy comes from its own settings.yaml (D746).
	}

	for _, row := range refused {
		if _, taken := seenNames[row.Name]; !taken {
			skipped.Set(row)
		}
	}

	if len(kbs) == 0 && (cfg.Data == "" || cfg.HTTP == "") && len(retries) == 0 {
		// Nothing is left to serve and no clone will come: failing at once is
		// the old answer, and it names the cause when a KB was skipped.
		if firstOpenErr != nil {
			log.Fatal(firstOpenErr)
		}
		log.Fatal("no KBs specified")
	}

	log.Printf("cartographer %s — %d KB(s) mounted", version, len(kbs))
	logSharedAgeKeys(kbs, kbNames)

	phase("indexing")
	// Open per-KB SQLite search index (best-effort; falls back to in-memory).
	sqlIdxs := make(map[string]*sqlindex.Index, len(kbs))
	for _, k := range kbs {
		sqlPath := filepath.Join(k.Root, ".cartographer", "index.db")
		ix, err := sqlindex.Open(sqlPath)
		if err != nil {
			log.Printf("sqlindex: open %s: %v (falling back to in-memory)", sqlPath, err)
			continue
		}
		sqlIdxs[filepath.Clean(k.Root)] = ix
		log.Printf("sqlindex: opened %s", sqlPath)

		// Best-effort reconciliation with out-of-band changes.
		if stats, err := mcpserver.EnsureSQLIndexFresh(k, ix); err != nil {
			log.Printf("sqlindex: reconcile %s: %v", sqlPath, err)
		} else if stats.Indexed > 0 || stats.Updated > 0 || stats.Removed > 0 {
			log.Printf("sqlindex: reconciled at startup: indexed=%d updated=%d removed=%d", stats.Indexed, stats.Updated, stats.Removed)
		}
	}
	endPhases(len(kbs))
	return kbBootstrap{kbs: kbs, names: kbNames, artifactSigners: kbArtifactSigners, sqlIdxs: sqlIdxs, skipped: skipped, retries: retries}
}

// reservedNameReason is why a KB named like the routed endpoint is skipped;
// `doctor` tells it apart to print the fix.
const reservedNameReason = "its name is the path of the routed endpoint: rename the KB"

// warnRemoteChanged says that the clone's origin is not the configured remote.
// The change is not applied: re-pointing the clone could leave its unpushed
// commits behind, or meet another history. Both names are redacted and then
// normalized; a local path has no normalized form and is not compared. When the
// redaction of either cannot be trusted, the line shows neither.
func warnRemoteChanged(k *kb.KB, name, remote string) {
	// A local path (a Windows one would read as the scp form of a host "c").
	// Windows gives "x:token@host/…" a volume name too: with an "@" it is not
	// taken for a drive, so it is said, as on the other systems.
	driveRelative := filepath.VolumeName(remote) != "" && !strings.Contains(remote, "@")
	if filepath.IsAbs(remote) || driveRelative || !strings.ContainsAny(remote, ":@") {
		return
	}
	// Redact first: on a malformed remote NormalizeRemote takes part of the
	// userinfo for the host or the path.
	redacted := gitx.RedactRemoteURL(remote)
	want, err := repoindex.NormalizeRemote(redacted)
	origin, ok := k.NormalizedOrigin()
	if !ok || (err == nil && origin == string(want)) {
		return
	}
	const ways = "it keeps syncing with that one: " +
		"set the clone's origin with `git remote set-url origin <url>`, or move the folder away and restart to clone it again"
	// The origin is read raw for this check alone: it goes nowhere else.
	rawOrigin, _, originErr := gitx.RemoteURLIfConfigured(k.Root, "origin")
	if originErr != nil || !remoteCanBeNamed(remote) || !remoteCanBeNamed(rawOrigin) {
		log.Printf("WARN: KB %q: kbs[].remote is not the origin of its clone, and %s", name, ways)
		return
	}
	log.Printf("WARN: KB %q: kbs[].remote is %s but its clone has origin %s, and %s", name, want, origin, ways)
}

// remoteCanBeNamed reports whether the normalized form of a raw remote is safe to
// log: it parses, redaction takes no "@" out of it (a lost one may have cut a
// password in two), and none is left in the name (it may follow a credential: a
// one-letter user with no scheme reads as a drive letter).
func remoteCanBeNamed(raw string) bool {
	redacted := gitx.RedactRemoteURL(raw)
	if _, err := repoindex.NormalizeRemote(raw); err != nil ||
		strings.Count(redacted, "@") < strings.Count(raw, "@") {
		return false
	}
	name, err := repoindex.NormalizeRemote(redacted)
	return err == nil && !strings.Contains(string(name), "@")
}

// applyKBPolicy lays the KB's own settings.yaml over its server spec (D746) and
// copies the effective policy onto the mounted KB. It returns the effective
// spec. refresh is true for a re-resolution after a pull: it logs only what
// changed. Never fatal: a bad KB file costs its entries, not the server.
func applyKBPolicy(k *kb.KB, cfg *config.Config, server config.KBSpec, name string, refresh bool) config.KBSpec {
	k.MarkSettingsSeen()
	st, err := k.ReadSettings()
	if err != nil {
		log.Printf("warning: KB %q: %v — settings.yaml ignored", name, err)
		st = kb.SettingsState{}
	}
	eff, info := config.ResolveKBSettings(server, st)
	prev := k.SettingsInfo()
	k.SetSettingsInfo(info)
	cfg.RecordKBSettings(name, eff, info.FromKB)

	// Validated by config.Load and by ResolveKBSettings; a zero spec yields the default.
	var pol kb.Policy
	pol.UsageStaleDays = eff.UsageStale()
	pol.ArtifactPrefix = eff.ArtifactPrefix
	pol.Language = st.Settings.Language()
	k.SetPolicy(pol)

	if refresh && fmt.Sprint(prev) == fmt.Sprint(info) {
		return eff
	}
	for _, f := range info.Findings {
		log.Printf("warning: KB %q: %s: %s", name, kb.SettingsFile, f)
	}
	if sops.Declared(k.Root) && k.SopsAgeKey() == "" {
		log.Print(missingAgeKeyWarning(name, cfg.CredentialsPath()))
	}
	if refresh {
		log.Printf("KB %q: settings.yaml changed, effective settings re-resolved (git workflow keys apply at the next start)", name)
	}
	return eff
}

// missingAgeKeyWarning is the log line of a KB with sops files and no age key.
// It names the directory the server reads keys from, absolute, because with
// --kb <folder> that is not the folder `kb secrets init --data <dir>` wrote to
// (#2861); the MCP error never carries it (a server path is not the caller's
// to know), it points here instead. A folder session has no such directory.
func missingAgeKeyWarning(name, credDir string) string {
	if credDir == "" {
		return fmt.Sprintf("warning: KB %q holds sops files under secrets/ but no age key is configured for it: this session (--kb with no data) has no credentials directory; start with --data <dir> (key in <dir>/credentials/%s.age) or set credentials_dir", name, name)
	}
	if abs, err := filepath.Abs(credDir); err == nil {
		credDir = abs
	}
	return fmt.Sprintf("warning: KB %q holds sops files under secrets/ but no age key is configured for it: this server reads keys from %s (create %s.age or default.age there)", name, credDir, name)
}

// runServe opens/bootstraps all configured KBs and starts the server.
func runServe(cfg *config.Config, reload *authReload) {
	if err := checkTLSConfig(cfg); err != nil {
		log.Fatal(err)
	}
	if err := checkCredentialsDir(cfg); err != nil {
		log.Fatal(err)
	}
	auditLog, err := openAuditLog(cfg)
	if err != nil {
		log.Fatal(err)
	}
	stopSinks, err := startAuditSinks(serverHooks, auditLog, cfg.AuditLogPath())
	if err != nil {
		log.Fatal(err)
	}

	if err := setupGitSSH(cfg.CredentialsPath()); err != nil {
		log.Fatalf("git SSH setup: %v", err)
	}

	latestVersion := startServerUpdateCheck(cfg, version)
	bootCtx, stopBoot := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	bootstrapContext = bootCtx
	if cfg.HTTP != "" {
		// serveHTTP installs its own signal handler; the context only stops a
		// bootstrap clone when the server is asked to end.
		err := serveHTTP(cfg.HTTP, func(phase func(string)) kbBootstrap { return bootstrapKBs(cfg, phase) }, cfg.Auth, reload, cfg.Web.Enabled, auditLog, latestVersion, cfg, cfg.TLS)
		stopSinks()
		if err != nil {
			if errors.Is(err, errRestartToMount) {
				// Non-zero: launchd/systemd restart a failed process, and the
				// restart mounts the KB that was cloned.
				os.Exit(restartToMountExit)
			}
			log.Fatalf("HTTP server error: %v", err)
		}
	} else {
		bs := bootstrapKBs(cfg, func(string) {})
		// Bootstrap is over: give Ctrl-C back its default effect.
		stopBoot()
		// Over stdio one KB is served: a pin naming a name that is no KB of the
		// config stops the start as over HTTP, and one naming another KB of the
		// config warns that its tools are not served here.
		unknown, _ := config.UnmountedPluginKBs(cfg.Plugins, bs.names, bs.skipped.Names())
		if len(unknown) > 0 {
			log.Fatalf("config: %s", strings.Join(unknown, "; "))
		}
		elsewhere, _ := config.UnmountedPluginKBs(cfg.Plugins, []string{bs.kbs[0].AuthName}, nil)
		for _, l := range elsewhere {
			log.Printf("WARN: %s (over stdio only %s is served)", l, bs.kbs[0].AuthName)
		}
		serveStdio(bs.kbs[0], bs.artifactSigners[0], bs.sqlIdxs, auditLog, latestVersion, cfg.FeedbackDestination(), stopSinks)
	}
}

func serveStdio(k *kb.KB, artifactSigner ed25519.PrivateKey, sqlIdxs map[string]*sqlindex.Index, auditLog *audit.Log, latestVersion func() string, fb feedback.Destination, stopSinks func()) {
	if auditLog != nil {
		log.Printf("audit log active")
	}
	sqlIdx := sqlIdxs[filepath.Clean(k.Root)]
	s := mcpserver.New(version)
	mcpserver.RegisterKBTools(s, k, mcpserver.Deps{SQLIndex: sqlIdx, BundleFS: skillbundle.FS, ArtifactSigner: artifactSigner, Presets: serverPresets, PluginTools: pluginToolsFor(serverPluginTools, k.AuthName)})
	s.SetToolsProfile(toolsProfile)
	s.SetAuditLog(auditLog)
	s.SetHooks(serverHooks)
	s.SetBlockingAuditSinks(serverBlockingSinks)
	s.SetKBName(k.AuthName)
	s.SetTransport("stdio")
	s.SetLatestVersionSource(latestVersion)
	s.SetFeedback(fb)
	log.Printf("stdio transport, KB: %s", k.Root)
	// s.Run blocks on the stdio read loop and returns when the client closes
	// stdin (or on a transport error) — that return is stdio's natural
	// shutdown point. Flush any pending async push (D76/WP4) before exiting
	// so a debounced push is not lost when the process ends.
	stopPushRetry := mcpserver.StartPushRetry(k)
	runErr := s.Run(os.Stdin, os.Stdout)
	stopPushRetry()
	s.FlushReadAccess() // a session shorter than the log's flush interval would otherwise record nothing (D1529)
	if fErr := k.FlushPush(shutdownPushFlushTimeout); fErr != nil {
		log.Printf("flush pending push at shutdown: %v", fErr)
	}
	stopSinks()
	if runErr != nil {
		log.Fatalf("server error: %v", runErr)
	}
}

// wireMounts gives every KB the set of its siblings (kb.Mounts; byName and
// names are the one mounted set the caller built), with the
// kb_aliases of the server state so an old name keeps resolving after
// `kb rename`. An unreadable alias list is logged and means no aliases, as at
// the routed mount. The map is fixed at start ("a restart to apply", D772).
// Single-KB stdio never calls it: its KB keeps nil mounts.
func wireMounts(kbs []*kb.KB, byName map[string]*kb.KB, names []string, cfg *config.Config) {
	aliasMap := map[string]string{}
	if cfg != nil {
		aliases, err := cfg.KBAliases()
		if err != nil {
			log.Printf("warning: kb_aliases are not applied to cross-KB lookups: %v", err)
		}
		for _, a := range aliases {
			aliasMap[a.From] = a.To
		}
	}
	m := kb.NewMounts(byName, names, aliasMap)
	for _, k := range kbs {
		k.SetMounts(m)
		// Warm the memory a request reads a KB it cannot read whole from
		// (KB.PeekRelations), off this path, one refresh per KB.
		k.RefreshRelationsAsync()
	}
}

// serveHTTP binds the port first and bootstraps the KBs in the background
// (D348): until boot returns and the real handler is built, a BootGate answers
// /health (live, bootstrapping) and /ready (503) and refuses everything else
// with a retryable 503. A bad auth configuration still fails before the
// listener starts; a failure inside boot stays fatal. The port is bound
// synchronously, before boot is started: a second serve on a taken port returns
// the error at once, without cloning, committing or indexing anything.
func serveHTTP(addr string, boot func(phase func(string)) kbBootstrap, authCfg config.AuthConfig, reload *authReload, webEnabled bool, auditLog *audit.Log, latestVersion func() string, settingsCfg *config.Config, tlsCfg config.TLSConfig) error {
	// The certificate is loaded before anything binds: a server asked for TLS
	// whose pair is missing, unreadable or mismatched stops here, so no port
	// ever opens in clear text (the error is returned, not logged and ignored).
	var tlsRel *tlsReloader
	if tlsCfg.Enabled {
		credDir := ""
		if settingsCfg != nil {
			credDir = settingsCfg.CredentialsPath()
		}
		r, err := newTLSReloader(credDir)
		if err != nil {
			return fmt.Errorf("tls.enabled: %w", err)
		}
		tlsRel = r
		defer r.start(tlsCfg.ReloadInterval)()
	}
	if auditLog != nil {
		log.Printf("audit log active")
	}

	authOn, err := resolveAuth(authCfg)
	if err != nil {
		log.Fatal(err)
	}
	if err := checkListenSafety(addr, authOn); err != nil {
		log.Fatal(err)
	}

	var store *auth.TokenStore
	var reloadHealth *authReloadHealth
	if authOn {
		// RequireAuth carries the decision explicitly (D179). Without it the
		// middleware re-derived enforcement from the token count, which is not
		// the count resolveAuth decided on: the store drops unusable entries,
		// so a configuration that asked for authentication could produce an
		// empty store and serve every request as a local admin.
		scoped := scopedTokensWithRoles(authCfg.Tokens, authCfg.Roles)
		proxy := proxyConfigFrom(authCfg.ProxyIdentity, authCfg.Roles)
		store = auth.NewScopedTokenStore(scoped).SetProxy(proxy).RequireAuth()
		store.SetRateLimit(rateLimitFrom(authCfg.RateLimit))
		if auditLog != nil {
			store.OnLockout(func(ev auth.LockoutEvent) { mcpserver.AuditAuthLockout(auditLog, ev) })
		}
		logExpiredTokens(scoped, time.Now())
		logExpiringTokens(scoped, time.Now())
		secretsWarn := newSecretsWarner()
		secretsWarn.check(authCfg)
		if store.TokenCount() == 0 {
			log.Fatal("auth is enabled but no usable token was configured (see auth.tokens, CARTOGRAPHER_TOKENS or --tokens)")
		}
		log.Printf("HTTP auth enabled (%d token(s))", store.TokenCount())
		if line := adminExposureLine(addr, adminTokenCount(scoped, time.Now())); line != "" {
			log.Print(line)
		}
		if reload != nil {
			reload.Addr = addr
			// Tokens and roles are applied to the running store when the config
			// file changes or on SIGHUP; stopped with the server. What a bad
			// secret file kept on its previous value is reported to /health.
			reloadHealth = &authReloadHealth{}
			reload.Health = reloadHealth
			reload.Started = authCfg
			reload.Secrets = secretsWarn
			defer reload.start(store, scoped, proxy, authCfg.Mode, authCfg.ReloadInterval)()
		}
	} else {
		store = auth.NewTokenStore(nil)
		if len(authCfg.Tokens) > 0 {
			// auth.mode "off" with tokens configured: the case of a local
			// service whose generated config pins "off" while a
			// CARTOGRAPHER_TOKENS meant for another server reached its
			// environment (D268). Said out loud so an operator who did mean
			// the tokens sees why they are not enforced.
			log.Printf("HTTP auth disabled: auth.mode is \"off\", ignoring %d configured token(s) (CARTOGRAPHER_TOKENS/--tokens/auth.tokens)", len(authCfg.Tokens))
		} else {
			log.Print("HTTP auth disabled")
		}
	}

	scheme := "http"
	if tlsCfg.Enabled {
		scheme = "https"
	}
	gate := mcpserver.NewBootGate(version)
	// The background repair (D323) of every mounted KB stops with the server:
	// cancelled before the drain, so no run starts while it shuts down.
	repairCtx, stopRepair := context.WithCancel(context.Background())
	defer stopRepair()

	// Timeouts are set explicitly: http.Server's zero value has none, so a
	// client that opens a connection and never finishes its request headers
	// holds a goroutine and a file descriptor indefinitely (the classic
	// Slowloris exhaustion). ReadHeaderTimeout bounds that handshake;
	// ReadTimeout and IdleTimeout bound the slow-body and keep-alive variants.
	// There is deliberately no WriteTimeout: it would also cap the duration of
	// a legitimately slow tool call (a large reindex, a git sync), and those
	// are already bounded per-operation.
	// A loopback listener with authentication off also requires a loopback Host
	// on every route (hardening of the same-origin rule, D906): outermost, so
	// the boot gate's own routes are covered too.
	innerHandler := withLoopbackHostGuard(gate.Handler(), addr, authOn)
	rootHandler := tlsHSTS(innerHandler, tlsCfg)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           rootHandler,
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Graceful shutdown (D76/WP4): on SIGINT/SIGTERM, stop accepting new
	// connections, let in-flight requests finish, then flush any pending
	// async push on every mounted KB before the process exits — otherwise a
	// debounced push could be lost on a pod restart. No such hook existed
	// before D76/WP4 (the server previously just blocked in ListenAndServe
	// with no signal handling); this is the minimal addition needed.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	// On Windows there is no CLI-deliverable SIGTERM, so the same shutdown is
	// also reachable through a named event (D217). Off Windows the channel is
	// nil and its select arm can never fire.
	// Created only after the port is bound: a failed Listen returns before the
	// named event (a Windows handle nothing here closes) exists.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		signal.Stop(sigCh)
		return listenError(addr, err)
	}
	// The loopback health listener of a TLS server (the probes that stay in
	// clear). A failed bind releases the public port: nothing is left bound.
	var healthSrv *http.Server
	if tlsCfg.Enabled {
		healthLn, herr := listenHealth(config.TLSHealthAddr(addr, tlsCfg))
		if herr != nil {
			ln.Close()
			signal.Stop(sigCh)
			return herr
		}
		if healthLn != nil {
			healthSrv = newHealthServer(healthLn.Addr().String(), innerHandler)
			logHealthListener(healthLn)
			go func() {
				if err := healthSrv.Serve(healthLn); err != nil && err != http.ErrServerClosed {
					log.Printf("health listener: %v", err)
				}
			}()
		}
	}
	eventCh := watchShutdownEvent()
	serveErrCh := make(chan error, 1)
	if tlsRel != nil {
		// TLS-only public address: a plain request gets Go's own 400, nothing
		// is sniffed, redirected or served in clear.
		ln = tls.NewListener(ln, newServerTLSConfig(tlsRel))
	}
	go func() {
		if tlsRel != nil {
			log.Printf("HTTPS server listening on %s (TLS 1.3)", ln.Addr())
		} else {
			log.Printf("HTTP server listening on %s", ln.Addr())
		}
		serveErrCh <- httpSrv.Serve(ln)
	}()

	// published for the shutdown flush; nil until the bootstrap has finished.
	var mounted atomic.Pointer[[]*kb.KB]
	var multiMounted atomic.Pointer[mcpserver.MultiKBServer]
	// restartCh is fed by retryClones when a KB skipped at start was cloned at
	// last: the server ends so its supervisor starts it with that KB mounted.
	restartCh := make(chan struct{}, 1)
	bootDone := make(chan struct{})
	go func() {
		defer close(bootDone)
		bs := boot(gate.SetPhase)
		if repairCtx.Err() != nil {
			return // shut down while it ran: start nothing on the KBs it produced
		}
		kbs, names, artifactSigners, sqlIdxs := bs.kbs, bs.names, bs.artifactSigners, bs.sqlIdxs
		multi := mcpserver.NewMultiKBServer(version)
		multi.SetAPIAuditLog(auditLog) // the API reads not tied to a KB, with or without a KB mounted
		multi.SetLatestVersionSource(latestVersion)
		if store != nil {
			multi.SetTokenRoster(store.Roster)
		}
		if reloadHealth != nil {
			multi.SetAuthReloadHealth(reloadHealth.get)
		}
		multi.SetSkippedKBs(bs.skipped)
		multi.SetFeedback(settingsCfg.FeedbackDestination()) // before MountKB: every server and routed view inherits it
		multi.SetSettings(settingsCfg, string(updateChannelFn()))
		if settingsCfg != nil { // a folder session has no data directory: the history stays in memory
			multi.SetRunHistory(settingsCfg.Data)
		}
		if err := multi.SetAtlasPlugins(atlasPlugins); err != nil {
			log.Fatal(err)
		}
		multi.SetBranding(serverBranding)
		multi.SetPluginPages(atlasPages)
		multi.SetReleasesSource(serverReleasesSource(settingsCfg, version))
		// serverInfo.name (D102) identifies the mounted KB only when more than
		// one is mounted — a single-KB HTTP server keeps the historical bare
		// "cartographer" (asserted verbatim in server_test.go).
		multiKB := len(kbs) > 1
		// Each KB learns its siblings' roots for lint's cross_kb_path (D316).
		if multiKB {
			for i, k := range kbs {
				siblings := make(map[string]string, len(kbs)-1)
				for j, other := range kbs {
					if j != i {
						siblings[names[j]] = other.Root
					}
				}
				k.SiblingRoots = siblings
			}
		}
		// maintenance.auto_repair (default on) switches the background repair timer
		// only; repair on write and the write gate do not depend on it.
		autoRepair := settingsCfg == nil || settingsCfg.Maintenance.AutoRepair
		if !autoRepair {
			log.Printf("background repair is off (maintenance.auto_repair: false): repair on write still runs")
		}
		byName := make(map[string]*kb.KB, len(kbs))
		for i, k := range kbs {
			byName[names[i]] = k
		}
		signerByName := make(map[string]ed25519.PrivateKey, len(kbs))
		for i := range kbs {
			signerByName[names[i]] = artifactSigners[i]
		}
		signerFor := func(n string) ed25519.PrivateKey { return signerByName[n] }
		kbByName := func(n string) (*kb.KB, bool) { k, ok := byName[n]; return k, ok } // concept_transfer (D760)
		// A plugin pin naming a KB that is no KB of this server stops the start:
		// an operator who mistyped a KB would otherwise be served nothing in
		// silence. One that is configured but skipped (a clone being retried)
		// only warns: stopping would restart the server in a loop.
		if settingsCfg != nil {
			unknown, pending := config.UnmountedPluginKBs(settingsCfg.Plugins, names, bs.skipped.Names())
			for _, l := range pending {
				log.Printf("WARN: %s", l)
			}
			if len(unknown) > 0 {
				log.Fatalf("config: %s", strings.Join(unknown, "; "))
			}
		}
		wireMounts(kbs, byName, names, settingsCfg) // cross-KB lookups (D772 aliases), before any KB serves
		for i, k := range kbs {
			k := k
			name := names[i]
			// The unattended repair leaves alone a type a role rule selects by.
			k.RoleTypes = func() []string { return store.SelectedTypes(name) }
			multi.MountKB(name, func(s *mcpserver.Server) {
				if multiKB {
					s.SetDisplayName("cartographer:" + name)
				}
				sqlIdx := sqlIdxs[filepath.Clean(k.Root)]
				mcpserver.RegisterKBTools(s, k, mcpserver.Deps{SQLIndex: sqlIdx, BundleFS: skillbundle.FS, ArtifactSigner: artifactSigners[i], SignerFor: signerFor, RoutedMount: true, KBByName: kbByName, CallKB: multi.CallKB, Presets: serverPresets, PluginTools: pluginToolsFor(serverPluginTools, name)})
				s.SetToolsProfile(toolsProfile)
				s.SetAuditLog(auditLog)
				s.SetHooks(serverHooks)
				s.SetBlockingAuditSinks(serverBlockingSinks)
				s.SetKBName(name)
				s.SetTransport("http")
				s.SetLatestVersionSource(latestVersion)
				s.SetAutoRepairEnabled(autoRepair)
				if autoRepair {
					// A live Surveyor that repairs this KB owns it: the timer
					// skips its runs meanwhile (D1892).
					s.SetRepairDelegation(multi.RepairDelegation(name, s))
					s.SetRepairLimiter(multi.RepairLimiter())
					s.StartAutoRepair(repairCtx)
				}
			})
			log.Printf("mounted KB %q at %s", name, k.Root)
		}

		// The registry of expected components (components:). An entry naming a
		// KB that is not mounted is said loudly and kept: a KB that failed to
		// mount must not become an outage of every other one.
		if settingsCfg != nil {
			for _, line := range config.UnmountedComponentKBs(settingsCfg.Components, names) {
				log.Printf("warning: %s", line)
			}
			multi.SetComponents(settingsCfg.Components)
		}

		// D187/D288: the routed mount is the one agent-facing topology, always
		// served. The per-KB endpoints above stay as plumbing (the routed mount
		// dispatches into them) and for clients not yet re-synced. It is enabled
		// after every KB is mounted because it registers the union of what they
		// registered. A server with no KB yet has nothing to route: the next
		// restart, with KBs, serves it.
		if len(names) > 0 {
			if settingsCfg != nil {
				aliases, err := settingsCfg.KBAliases()
				if err != nil {
					// The state file is the server's own: a damaged one costs the
					// old URLs of renamed KBs, not the start.
					log.Printf("warning: kb_aliases are not applied: %v", err)
				}
				multi.SetKBAliases(aliases)
			}
			err := multi.EnableRoutedMount(version, func(s *mcpserver.Server) {
				s.SetToolsProfile(toolsProfile)
				s.SetTransport("http")
				s.SetRefusalAuditLog(auditLog)
			})
			if err != nil {
				log.Fatal(err)
			}
			log.Printf("routed mount enabled at %s (%d KB(s), one copy of the tools, kb as a tool argument)",
				mcpserver.RoutedMountPath, len(names))
		}

		// The first open of a KB in the Atlas answers from a cache filled now,
		// in the background (D2077).
		if repairCtx.Err() != nil {
			return // shut down while mounting: WarmUI and the refresher start nothing (they also refuse once WaitBackground ran)
		}
		multi.WarmUI()

		// /health reports the push state of each KB from memory; this fills it.
		multi.StartPushHealthRefresher(repairCtx)

		// The read-only Atlas UI (D227). Mounted only in HTTP mode and only when
		// enabled: with web.enabled off, /ui/ and /api/ui/v1 are not routed at all
		// and the HTTP surface is byte-identical to what it was before the UI.
		webMounted := false
		if webEnabled {
			static, err := webui.Handler()
			if err != nil {
				// The bundle is embedded at build time, so a failure here means a
				// broken binary rather than a misconfiguration: serving the rest
				// without the UI is better than refusing to start.
				log.Printf("warning: the embedded web UI is unusable, serving without it: %v", err)
			} else {
				multi.EnableWeb(static)
				webMounted = true
				log.Printf("Atlas UI on %s://%s%s", scheme, displayAddr(addr), webui.MountPath)
				// kb_status reports the Atlas link only for a loopback or wildcard
				// bind, and only to a local caller (#1945); the reason is said
				// here, on the server host, never in an MCP answer.
				if !multi.SetAtlasAddr(addr, tlsCfg.Enabled) {
					log.Printf("kb_status omits ui_url: %s is not a loopback address, and reporting it would tell every caller where the server listens", addr)
				}
			}
		}

		// The public read-only API (/api/v1): opt-in, independent of web.enabled.
		if settingsCfg != nil && settingsCfg.API.Enabled {
			multi.EnableAPI(mcpserver.APIConfig{
				CORSOrigins:        settingsCfg.API.CORSOrigins,
				MaxStreamsPerToken: settingsCfg.API.MaxStreamsPerToken,
				MaxStreams:         settingsCfg.API.MaxStreams,
			})
			log.Printf("public API on %s://%s%s", scheme, displayAddr(addr), mcpserver.APIPrefix)
		}

		// The origin check sits outside authentication (D128): a page that is not
		// allowed to talk to this server should be turned away before its token is
		// looked at.
		//
		// TRAP: APICORS sits inside OriginGuard and OUTSIDE the token middleware,
		// because a CORS preflight carries no Authorization header and would be a
		// 401 behind it. It touches /api/v1 only, and only with api.enabled.
		authed := store.Middleware(multi.Handler())
		if settingsCfg != nil && settingsCfg.API.Enabled {
			authed = mcpserver.APICORS(settingsCfg.API.CORSOrigins, authed)
		}
		handler := mcpserver.OriginGuard(authed)
		if webMounted {
			// Outside the auth chain: the browser that types the bare address has
			// no token yet (webui.RedirectRoot).
			handler = mcpserver.OriginGuard(webui.RedirectRoot(authed))
		}

		// The handler is complete before the gate opens, so no request can
		// reach a half-mounted server.
		mounted.Store(&kbs)
		multiMounted.Store(multi)
		gate.Open(handler)
		log.Printf("bootstrap complete: %d KB(s) ready", len(kbs))
		go retryClones(repairCtx, settingsCfg, bs.retries, bs.skipped, func(name string) { requestRestartToMount(name, supervisedProcess(os.Getenv), restartCh) })
	}()

	// One shutdown path, whatever asked for it: a second copy is how the drain
	// and the push flush come to differ between a signal and an event.
	shutdown := func() {
		stopRepair()
		// Event streams never finish by themselves: end them first, or Shutdown
		// waits for them until its timeout.
		if m := multiMounted.Load(); m != nil {
			m.CloseStreams()
		}
		ctx, cancel := context.WithTimeout(context.Background(), shutdownHTTPTimeout)
		defer cancel()
		if healthSrv != nil {
			// Its own short budget: a lingering probe connection must not eat
			// the public listener's drain time.
			hctx, hcancel := context.WithTimeout(context.Background(), healthShutdownTimeout)
			if err := healthSrv.Shutdown(hctx); err != nil {
				log.Printf("health listener shutdown: %v", err)
			}
			hcancel()
		}
		if err := httpSrv.Shutdown(ctx); err != nil {
			log.Printf("HTTP server shutdown: %v", err)
		}
	}

	restarting := false
	select {
	case err := <-serveErrCh:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("received %s, shutting down gracefully", sig)
		shutdown()
	case <-eventCh:
		log.Printf("received shutdown event, shutting down gracefully")
		shutdown()
	case <-restartCh:
		log.Printf("restarting: the KB skipped at start was cloned and the server mounts KBs only at start; shutting down gracefully with exit status %d, for its supervisor to start it again", restartToMountExit)
		shutdown()
		restarting = true
	}

	// The bootstrap and the background work it started (warm-up, push-health
	// refresher) end before serve returns: a caller that removes the data
	// directory (a test's TempDir) must not race a clone or a git run still
	// writing there (#2646). One short shared deadline: a clone in flight must
	// not hold up a supervisor's stop, nor eat the push flush's time.
	stopRepair() // every exit path: the loops stop before the waits
	bgDeadline := time.Now().Add(shutdownBackgroundTimeout)
	select {
	case <-bootDone:
	case <-time.After(time.Until(bgDeadline)):
		log.Printf("shutdown: the bootstrap is still running after %s", shutdownBackgroundTimeout)
	}
	// Also closes the door: after this no background work starts, whatever the
	// bootstrap goroutine still does.
	if m := multiMounted.Load(); m != nil && !m.WaitBackground(max(time.Until(bgDeadline), 0)) {
		log.Printf("shutdown: background work is still running after %s", shutdownBackgroundTimeout)
	}

	// Nil while bootstrapping: nothing was mounted, so nothing to flush. The
	// listener has drained, so no request can stamp a read after this (D1529).
	if m := multiMounted.Load(); m != nil {
		m.FlushReadAccess()
	}
	if kbs := mounted.Load(); kbs != nil {
		flushers := make([]namedFlusher, len(*kbs))
		for i, k := range *kbs {
			flushers[i] = namedFlusher{name: k.Root, f: k}
		}
		flushPushes(flushers, shutdownPushFlushTimeout)
	}
	if restarting {
		return errRestartToMount
	}
	return nil
}

// scopedTokensWithRoles additionally compiles the named roles of D118 into an
// immutable per-token policy. Roles and legacy scopes are unioned, so a
// deployment can migrate one token at a time.
func scopedTokensWithRoles(specs []config.TokenSpec, roles []config.RoleSpec) []auth.ScopedToken {
	byName := make(map[string]config.RoleSpec, len(roles))
	for _, r := range roles {
		byName[r.Name] = r
	}
	out := make([]auth.ScopedToken, len(specs))
	for i, spec := range specs {
		var scopes []auth.KBScope
		for _, s := range spec.Scopes {
			scopes = append(scopes, auth.ParseScopes(s)...)
		}
		// The warning this replaces (D118) named the right hazard — a token
		// whose scopes all failed to parse ended up with full admin access —
		// but a warning cannot stop a listener from starting. config.ValidateAuth
		// now refuses the configuration outright (D179), so reaching this point
		// with unparsed scopes is impossible.
		var policy auth.Policy
		kind, _ := auth.ParseKind(spec.Kind) // config.ValidateAuth refused an unknown one
		var expires time.Time
		if spec.ExpiresAt != "" {
			expires, _ = time.Parse(time.RFC3339, spec.ExpiresAt) // validated likewise
		}
		policy.Permissions = rolePermissions(byName, spec.Roles)
		principal := principalID(spec)
		if spec.Plugin != "" {
			// A plugin's artifact write is explicit (artifacts: rw), never the
			// default of a write rule; secrets are withheld by the token store.
			policy.Permissions = pluginPermissions(byName, spec.Roles)
			// Forced whatever id says: a token cannot claim another identity.
			principal = auth.PluginPrefix + spec.Plugin + "/" + principalID(spec)
		}
		// The pre-scopes admin token is DECLARED here, not inferred downstream
		// (D179): only this layer can tell "the operator wrote no restriction"
		// apart from "the restrictions the operator wrote produced nothing".
		if len(spec.Scopes) == 0 && len(spec.Roles) == 0 {
			policy.Admin = true
		}
		out[i] = auth.ScopedToken{
			Token:     spec.Token,
			Scopes:    scopes,
			Principal: principal,
			Policy:    policy,
			Kind:      kind,
			ExpiresAt: expires,
			Proxy:     spec.Proxy,
			Plugin:    spec.Plugin,
		}
	}
	return out
}

// pluginPermissions is rolePermissions for a token bound to a plugin: a rule
// that does not say artifacts: rw withholds the artifact write tools.
func pluginPermissions(byName map[string]config.RoleSpec, names []string) []auth.Permission {
	perms := rolePermissions(byName, names)
	i := 0
	for _, name := range names {
		for _, rule := range byName[name].Rules {
			perms[i].ReadOnlyArtifacts = rule.Artifacts != "rw"
			i++
		}
	}
	return perms
}

// rolePermissions compiles the named roles into the union of their rules.
func rolePermissions(byName map[string]config.RoleSpec, names []string) []auth.Permission {
	var perms []auth.Permission
	for _, name := range names {
		for _, rule := range byName[name].Rules {
			perms = append(perms, auth.Permission{
				KB:       rule.KB,
				Write:    rule.Access == "rw",
				Maps:     rule.Maps,
				Journals: rule.Journals,
				Types:    rule.Types,

				ReadOnlyArtifacts: rule.Artifacts == "r",
				NoSecrets:         rule.Secrets == "none",
				SecretsAllowed:    rule.Secrets == "allow",
				DraftsOnly:        rule.Writes == "drafts",
			})
		}
	}
	return perms
}

// proxyConfigFrom compiles auth.proxy_identity (nil when off) with the roles
// its groups map to; config.ValidateAuth refused a malformed one.
func proxyConfigFrom(spec *config.ProxyIdentitySpec, roles []config.RoleSpec) *auth.ProxyConfig {
	if spec == nil {
		return nil
	}
	byName := make(map[string]config.RoleSpec, len(roles))
	for _, r := range roles {
		byName[r.Name] = r
	}
	trusted, _ := auth.ParseTrustedAddresses(spec.TrustedAddresses)
	pc := &auth.ProxyConfig{
		Trusted:         trusted,
		UserHeader:      spec.UserHeader,
		GroupsHeader:    spec.GroupsHeader,
		GroupsSeparator: spec.GroupsSeparator,
		GroupPolicies:   make(map[string]auth.Policy, len(spec.GroupRoles)),
		Hook:            serverIdentityHook,
		Grants:          serverGrantsHook,
		RequireUser:     spec.RequiresUser(),
	}
	for g, names := range spec.GroupRoles {
		pc.GroupPolicies[g] = auth.Policy{Permissions: rolePermissions(byName, names)}
	}
	if spec.GroupGrants != nil {
		pc.GroupGrantPrefix = spec.GroupGrants.Prefix
	}
	return pc
}

// logExpiredTokens names (id and date, never a value) each token whose
// expires_at is already past at start: the store refuses it with a 401, and
// the operator is told to remove or renew it.
func logExpiredTokens(tokens []auth.ScopedToken, now time.Time) {
	for _, t := range tokens {
		if !t.ExpiresAt.IsZero() && !t.ExpiresAt.After(now) {
			log.Printf("auth: token %q expired at %s, refused until renewed or removed from auth.tokens", t.Principal, t.ExpiresAt.UTC().Format(time.RFC3339))
		}
	}
}

// logExpiringTokens names (id and date, never a value) each token that expires
// within 14 days, so a rotation is not found out by a 401.
func logExpiringTokens(tokens []auth.ScopedToken, now time.Time) {
	for _, t := range tokens {
		if !t.ExpiresAt.IsZero() && t.ExpiresAt.After(now) && t.ExpiresAt.Before(now.AddDate(0, 0, 14)) {
			log.Printf("auth: token %q expires at %s", t.Principal, t.ExpiresAt.UTC().Format(time.RFC3339))
		}
	}
}

// principalID returns a stable, non-secret identifier for logs and audit
// records: the operator-chosen ID when present, otherwise a short digest of
// the token. A plaintext token prefix is never used — it would leak key
// material into logs an operator reasonably treats as non-sensitive.
func principalID(spec config.TokenSpec) string {
	if spec.ID != "" {
		return spec.ID
	}
	sum := sha256.Sum256([]byte(spec.Token))
	return "tok-" + hex.EncodeToString(sum[:4])
}

// openMountedKB opens the KB at path for serve. serve never creates one (D906,
// the --init flag is gone): a path that is not a KB is an error that names the
// command that makes it.
func openMountedKB(path string) (*kb.KB, error) {
	k, err := kb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("KB open %q failed: %v\n(a KB that does not exist is created with `cartographer kb create`)", path, err)
	}
	// The one place that sweeps temp files orphaned by a killed write: a CLI
	// command that opens a KB for a moment must not walk it or take its lock.
	k.SweepStaleTempFiles()
	// A git killed with the server leaves .git/index.lock and every later commit
	// fails on it; at start no git of ours runs, so the leftover is cleared.
	k.ClearStaleIndexLock()
	return k, nil
}

// toolsProfile is what every server passes to Server.SetToolsProfile: tools/list
// shows the core set and the advanced tools stay callable by name (D906).
const toolsProfile = "agent"

// checkListenSafety refuses a server that would listen beyond this machine
// with authentication off (D906): addr is the listen address and authOn the
// outcome of resolveAuth. Loopback is a host in 127.0.0.0/8, ::1 or localhost
// (service.IsLoopbackListenAddr); an empty host (":39273") listens on every interface and is not loopback. The
// local service pins auth off and listens on 127.0.0.1, so it is unaffected.
func checkListenSafety(addr string, authOn bool) error {
	if err := checkListenAddr(addr); err != nil {
		return err
	}
	if authOn || service.IsLoopbackListenAddr(addr) {
		return nil
	}
	return fmt.Errorf("refusing to listen on %q with authentication off: that address is reachable beyond this machine and would serve every KB, writes included, to anyone who can connect. "+
		"Configure a token (auth.tokens, CARTOGRAPHER_TOKENS or --tokens), or listen on a loopback address such as 127.0.0.1:39273", addr)
}

// checkListenAddr refuses an address that is not host:port with a port in
// 0..65535, before the auth check can mislead about it.
func checkListenAddr(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid listen address %q: want host:port, such as 127.0.0.1:39273 or :39273", addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("invalid listen address %q: the port must be a number from 0 to 65535", addr)
	}
	return nil
}

// withLoopbackHostGuard installs mcpserver.LoopbackHostGuard around h when the
// server listens on a loopback address with authentication off, and returns h
// unchanged otherwise.
func withLoopbackHostGuard(h http.Handler, addr string, authOn bool) http.Handler {
	if authOn || !service.IsLoopbackListenAddr(addr) {
		return h
	}
	return mcpserver.LoopbackHostGuard(h)
}

// rateLimitFrom compiles auth.rate_limit for the store; a zero number is the
// default, and the addresses were validated by config.ValidateAuth.
func rateLimitFrom(spec config.RateLimitSpec) auth.RateLimit {
	rl := auth.RateLimit{Off: spec.Off, Failures: spec.Failures, Window: spec.Window}
	if rl.Failures == 0 {
		rl.Failures = config.DefaultRateLimitFailures
	}
	if rl.Window == 0 {
		rl.Window = config.DefaultRateLimitWindow
	}
	if len(spec.SharedAddresses) > 0 {
		rl.Shared, _ = auth.ParseAddressList("auth.rate_limit.shared_addresses", spec.SharedAddresses)
	}
	return rl
}

// resolveAuth determines whether auth should be enforced.
// Mode "on"  → enforce (fatal if no tokens configured)
// Mode "off" → disable regardless of tokens
// Mode "auto" (or empty) → enabled if tokens are present
func resolveAuth(authCfg config.AuthConfig) (bool, error) {
	switch authCfg.Mode {
	case "off":
		return false, nil
	case "on":
		if len(authCfg.Tokens) == 0 {
			return false, fmt.Errorf("auth mode is \"on\" but no tokens configured (--tokens, CARTOGRAPHER_TOKENS, or auth.tokens)")
		}
		return true, nil
	default:
		return len(authCfg.Tokens) > 0, nil
	}
}

// discoverKBPaths scans dataDir and returns the paths of its direct
// subdirectories (dotfiles excluded), except the server's own and credDir, the
// credentials directory ("" for none). A missing dataDir is tolerated: it is
// created and treated as empty (0 KB, matching D73's "empty data dir" case)
// rather than failing the whole server startup.
func discoverKBPaths(dataDir, credDir string) ([]string, error) {
	entries, err := os.ReadDir(dataDir)
	if os.IsNotExist(err) {
		if mkErr := os.MkdirAll(dataDir, 0o755); mkErr != nil {
			return nil, fmt.Errorf("create missing data dir %q: %w", dataDir, mkErr)
		}
		fmt.Fprintf(os.Stderr, "data dir %q did not exist, created\n", dataDir)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read dir %q: %w", dataDir, err)
	}
	var paths []string
	for _, e := range entries {
		path := filepath.Join(dataDir, e.Name())
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || serverOwnDataDir(path) ||
			(credDir != "" && absPath(path) == absPath(credDir)) {
			continue
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// serverOwnDataDir says whether a subdirectory of data is one the server keeps
// for itself (credentials) and not a KB: discovery leaves it alone. One that
// holds a KB is a KB, and the server then refuses to put its own files in it.
func serverOwnDataDir(path string) bool {
	if !config.IsReservedDataName(filepath.Base(path)) {
		return false
	}
	_, err := os.Stat(filepath.Join(path, "data", "index.md"))
	return err != nil
}

// auditOptions maps the operator-facing audit configuration onto the package
// options. The server is always the single writer of its log: a second process
// on the same file would fork the hash chain.
func auditOptions(c config.AuditConfig) audit.Options {
	return audit.Options{
		Mode:          c.Mode,
		MaxBytes:      c.MaxSegmentBytes,
		RetentionDays: c.RetentionDays,
		ArchiveDir:    c.ArchiveDir,
		SingleWriter:  true,
	}
}

// openAuditLog opens the audit log, which is always on (D905): audit.log, or
// <data>/audit/audit.log, signed with audit.key from the credentials directory,
// generated at the first start. What cannot be had is one loud warning in
// best_effort mode, and the server runs on: unsigned when the key cannot be
// read or written, without a log when the log cannot be opened, which is also
// the case of a second process on a log another one writes. In required mode
// each of them refuses the start, the error naming the file.
func openAuditLog(cfg *config.Config) (*audit.Log, error) {
	path := cfg.AuditLogPath()
	opts := auditOptions(cfg.Audit)
	required := audit.IsRequired(opts.Mode)
	if path == "" {
		// A session on --kb folders without data has no directory for a log:
		// it runs without one unless audit.log says where.
		if required {
			return nil, errors.New("audit log not started: audit.mode is required and a session on --kb folders without data has no audit.log")
		}
		log.Printf("audit log: off (--kb session without data; set audit.log to keep one)")
		return nil, nil
	}

	kp, generated, keyErr := loadAuditKey(cfg.CredentialsPath())
	if keyErr != nil {
		if required {
			return nil, fmt.Errorf("audit log not started: audit.mode is required and the signing key is unusable: %w", keyErr)
		}
		log.Printf("WARNING: the audit log is NOT signed: %v. Create %s with a 64-character hexadecimal seed, or make the directory writable so the server generates it.",
			keyErr, filepath.Join(cfg.CredentialsPath(), config.AuditKeyFile))
	}

	var (
		l   *audit.Log
		err error
	)
	if err = os.MkdirAll(filepath.Dir(path), 0o750); err == nil {
		if keyErr == nil {
			l, err = audit.OpenWithKeyAndOptions(path, kp, opts)
		} else {
			l, err = audit.OpenWithOptions(path, opts)
		}
	}
	if err != nil {
		if required {
			return nil, fmt.Errorf("audit log not started: audit.mode is required: %w", err)
		}
		log.Printf("WARNING: this process runs WITHOUT an audit log: %v", err)
		return nil, nil
	}

	if generated {
		log.Printf("audit key generated: %s", filepath.Join(cfg.CredentialsPath(), config.AuditKeyFile))
	}
	if keyErr == nil {
		log.Printf("audit log: %s (mode %s, signed; verify with --public-key %s)", path, l.ModeName(), hex.EncodeToString(kp.Public))
	} else {
		log.Printf("audit log: %s (mode %s, unsigned)", path, l.ModeName())
	}
	return l, nil
}

// displayAddr turns a listen address into something a person can paste into a
// browser: a bare ":39273" means "every interface", which is not a hostname.
// It never prints a token, because the log is the one place a credential must
// not end up.
func displayAddr(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return "localhost" + addr
	}
	if strings.HasPrefix(addr, "0.0.0.0:") {
		return "localhost" + strings.TrimPrefix(addr, "0.0.0.0")
	}
	return addr
}

// serviceEnvFile is the env file this start reads: the one --env-file names,
// else the one beside the config when it exists, else none.
func serviceEnvFile(flagPath, configPath string) string {
	if flagPath != "" {
		return flagPath
	}
	if configPath == "" {
		return ""
	}
	p := service.EnvFilePath(configPath)
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// applyEnvFile sets the proxy and CA variables recorded by `service install`
// (#1966) before anything reads the environment. Only the listed names are
// honoured; an ignored line is logged by its key alone, never its value, which
// may be a credential. An unreadable file is logged and the server starts
// without it: a missing proxy fails visibly on its first call, a refused start
// would hide the cause.
func applyEnvFile(path string, keepExisting bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		log.Printf("env file %s: %v", path, err)
		return
	}
	env, ignored := service.ParseEnvFile(data)
	for _, e := range env {
		// The marker never overrides one the process was started with.
		if e.Name == supervisedEnv && os.Getenv(supervisedEnv) != "" {
			continue
		}
		// The implicit read (no --env-file) keeps what the process already
		// has: a hand-run serve beside an installed service must not lose
		// its shell's proxy settings. An explicit --env-file replaces.
		if keepExisting && os.Getenv(e.Name) != "" {
			continue
		}
		if err := os.Setenv(e.Name, e.Value); err != nil {
			log.Printf("env file %s: cannot set %s", path, e.Name)
		}
	}
	for _, k := range ignored {
		log.Printf("env file %s: ignored %s", path, k)
	}
}

// tlsHSTS adds Strict-Transport-Security to every response of the public
// handler when TLS is on and tls.hsts_max_age is positive: no includeSubDomains,
// no preload. It is installed on the TLS public listener only, so a plain
// response never carries it.
func tlsHSTS(next http.Handler, tlsCfg config.TLSConfig) http.Handler {
	secs := int64(tlsCfg.HSTSMaxAge / time.Second)
	if !tlsCfg.Enabled || secs <= 0 {
		return next
	}
	value := fmt.Sprintf("max-age=%d", secs)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", value)
		next.ServeHTTP(w, r)
	})
}
