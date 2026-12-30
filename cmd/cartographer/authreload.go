package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// tokenFilePoll is config.TokenFilePollInterval; a variable so a test can run
// the poll fast.
var tokenFilePoll = config.TokenFilePollInterval

// authReload is what serve hands serveHTTP to reload auth on a running server:
// the loader that repeats startup's configuration resolution, and the config
// file to watch (empty: env and flags only, SIGHUP is the only trigger).
type authReload struct {
	Load func() (config.AuthConfig, error)
	Path string
	// Addr is the listen address, set by serveHTTP: it cannot change on a
	// reload, so the admin-exposure line (adminExposureLine) uses this one.
	Addr string
	// Files is the token_file state Load resolves against (serve creates it at
	// start): the reloader watches its paths. Nil: no token files.
	Files *config.TokenFileState
	// Started is the auth configuration the server started with: the base a
	// rotation of token files is applied to when the configuration file cannot
	// be loaded (see rotateOnly).
	Started config.AuthConfig
	// Health receives the secret files kept on their previous value (nil: not
	// reported).
	Health *authReloadHealth
	// Secrets announces the client tokens that leave secrets implicit (nil: no
	// announcement); serveHTTP has run it on the start configuration.
	Secrets *secretsWarner
	// Grants is the registry's overlay on the roles, which Load applies.
	Grants *grantOverlay
	// running is the reloader start made.
	running *authReloader
}

// Reloader is the reloader of the running server, nil before start: with
// authentication off there is none.
func (a *authReload) Reloader() *authReloader { return a.running }

// authReloadHealth is the holder between the reloader, which writes it after
// every reload, and /health, which reads it (mcpserver.AuthReloadHealth).
type authReloadHealth struct {
	mu sync.Mutex
	h  mcpserver.AuthReloadHealth
}

func (a *authReloadHealth) set(h mcpserver.AuthReloadHealth) {
	a.mu.Lock()
	a.h = h
	a.mu.Unlock()
}

func (a *authReloadHealth) get() mcpserver.AuthReloadHealth {
	a.mu.Lock()
	defer a.mu.Unlock()
	return mcpserver.AuthReloadHealth{TokenFiles: append([]string(nil), a.h.TokenFiles...), HookCredentials: append([]string(nil), a.h.HookCredentials...)}
}

// start runs the reloader for the life of the server: SIGHUP, the poll of the
// config file every interval, and the poll of the token files and hook
// credential files every config.TokenFilePollInterval; interval zero stops both
// polls (SIGHUP still reloads). The returned function stops it.
func (a *authReload) start(store *auth.TokenStore, started []auth.ScopedToken, proxy *auth.ProxyConfig, mode string, interval time.Duration) func() {
	r := newAuthReloader(store, a.Load, a.Path, started, proxy, mode)
	a.running = r
	r.addr = a.Addr
	r.files, r.hooks, r.health = a.Files, serverHooks, a.Health
	r.secrets = a.Secrets
	base := a.Started
	r.last = &base
	r.rebase()
	r.afterReload("start", false)
	var tick <-chan time.Time
	stopTick := func() {}
	if interval > 0 && a.Path != "" {
		t := time.NewTicker(interval)
		tick, stopTick = t.C, t.Stop
	}
	if interval > 0 {
		t := time.NewTicker(tokenFilePoll)
		r.fileTick = t.C
		prev := stopTick
		stopTick = func() { prev(); t.Stop() }
	}
	sig, stopSig := watchReloadSignal()
	stop := make(chan struct{})
	go r.run(tick, sig, stop)
	return func() { close(stop); stopTick(); stopSig() }
}

// authReloader applies a changed auth section (tokens, roles) to a running
// server without a restart. It owns no policy: it re-runs the same loading and
// compile path as startup (loadServeConfig, resolveAuth, scopedTokensWithRoles)
// and swaps the result into the store, so a reloaded token set is exactly what
// a restart would have produced. Every failure keeps the tokens in force.
type authReloader struct {
	store *auth.TokenStore
	// load re-reads the configuration the way startup did (YAML, env, flags,
	// validation).
	load func() (config.AuthConfig, error)
	// path is the config file watched; empty when the server runs on env and
	// flags alone, in which case only SIGHUP reloads.
	path string
	now  func() time.Time

	// mode is the auth mode the server started with; a reload that names
	// another one is refused (switching on/auto/off needs a restart).
	mode string
	// addr is the listen address of the running server ("" when unknown:
	// no admin-exposure line).
	addr string
	// admins is the fingerprint set of the usable admin tokens in force, so a
	// reload says it again only when that set changed.
	admins map[string]string

	mu     sync.Mutex // serialises reloads: a signal racing a tick
	tokens map[string]string
	// proxy is the digest of the proxy identity section in force.
	proxy string
	// rate is the digest of the rate limit configuration in force.
	rate string
	// resource is the digest of the resource_metadata section in force.
	resource string
	// fileHash is the content last applied (or found to change nothing); a
	// refused content is not recorded, so the poll retries it. refused is the
	// last refused content, so the retry does not repeat the log line.
	fileHash [sha256.Size]byte
	refused  [sha256.Size]byte
	missing  bool
	other    [sha256.Size]byte

	// The secret files: token_file paths (files) and the hooks' credential
	// files (hooks) are digested through their paths on every poll, so a swap of
	// a projected volume is a change whatever happened to inodes and mtimes.
	// fileHash is then the digest of the config bytes and of the files, fileOnly
	// the config's alone (to name what changed) and filesSeen the files' alone
	// (an unreadable config does not block the pickup of a rotated file).
	files     *config.TokenFileState
	hooks     *hooks.Registry
	health    *authReloadHealth
	secrets   *secretsWarner
	fileTick  <-chan time.Time
	fileOnly  [sha256.Size]byte
	filesSeen [sha256.Size]byte
	// keptTokens (id -> class) and hookKey are the states last logged, so a bad
	// file is logged once per state and again only after recovery.
	keptTokens map[string]string
	hookKey    string
	// last is the configuration last loaded (or started with), before the
	// expired tokens were dropped: the base of rotateOnly.
	last *config.AuthConfig
}

// newAuthReloader records the state of the tokens and of the file the server
// started with.
func newAuthReloader(store *auth.TokenStore, load func() (config.AuthConfig, error), path string, started []auth.ScopedToken, proxy *auth.ProxyConfig, mode string) *authReloader {
	r := &authReloader{store: store, load: load, path: path, now: time.Now, mode: mode, tokens: tokenFingerprints(started), proxy: proxyFingerprint(proxy)}
	r.rate = rateLimitFingerprint(store.RateLimitConfig())
	r.resource = resourceMetadataFingerprint(store.ResourceMetadataConfig())
	r.admins = tokenFingerprints(adminTokens(started, r.now()))
	r.rebase()
	return r
}

// rebase records the config bytes and the watched files as they are now as the
// state in force.
func (r *authReloader) rebase() {
	file, other, _ := readConfigHashes(r.path)
	files := r.filesDigest()
	r.fileOnly, r.filesSeen, r.other = file, files, other
	r.fileHash = combineDigests(file, files)
}

func combineDigests(a, b [sha256.Size]byte) [sha256.Size]byte {
	return sha256.Sum256(append(a[:], b[:]...))
}

// watchedFiles is the token_file paths of the configuration last resolved and
// the hooks' credential files.
func (r *authReloader) watchedFiles() []string {
	var paths []string
	if r.files != nil {
		paths = append(paths, r.files.Paths()...)
	}
	return append(paths, r.hooks.CredentialFiles()...)
}

// filesDigest digests the bytes of every watched file read through its path
// (bounded, regular files only: hooks.ReadBoundedFile); a file that cannot be
// read contributes its class, so "still missing" is no change and a file that
// reappears is. Never a mtime, an inode or an inotify watch.
func (r *authReloader) filesDigest() [sha256.Size]byte {
	h := sha256.New()
	tokenPaths := map[string]bool{}
	if r.files != nil {
		for _, p := range r.files.Paths() {
			tokenPaths[p] = true
		}
	}
	for _, p := range r.watchedFiles() {
		h.Write([]byte(p))
		h.Write([]byte{0})
		max := int64(hooks.CredentialMaxBytes)
		if tokenPaths[p] {
			max = config.TokenFileMaxBytes
		}
		b, err := hooks.ReadBoundedFile(p, max)
		if err != nil {
			h.Write([]byte("!" + err.Error()))
		} else {
			h.Write(b)
		}
		h.Write([]byte{0})
	}
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

// run reloads on every tick (when the poll is on) and on every signal until
// stop closes. A nil tick or signal channel never fires.
func (r *authReloader) run(tick <-chan time.Time, sig <-chan struct{}, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-tick:
			r.poll()
		case <-r.fileTick:
			r.poll()
		case <-sig:
			r.Reload("SIGHUP")
		}
	}
}

// poll reloads when the config file bytes or a watched secret file changed
// since the last look. An unreadable or missing config file keeps the store and
// is logged once per change of state, not once per tick; it does not block the
// pickup of a rotated token file.
func (r *authReloader) poll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	file, other, err := readConfigHashes(r.path)
	broken := r.path != "" && err != nil
	if broken {
		if !r.missing {
			log.Printf("auth reload: config file unreadable, keeping the tokens in force: %v", err)
			r.missing = true
		}
	} else {
		r.missing = false
	}
	files := r.filesDigest()
	filesChanged := files != r.filesSeen
	r.filesSeen = files
	key := combineDigests(file, files)
	if broken {
		if !filesChanged {
			return
		}
	} else if key == r.fileHash {
		return
	}
	why := "config file changed"
	if broken || file == r.fileOnly {
		why = "secret file changed"
	}
	r.fileOnly = file
	r.reloadLocked(why, key, other, false)
}

// Reload applies the configuration now (the SIGHUP path), refused content
// included: it is the operator (or the registry) asking again. It reports
// whether a freshly loaded configuration is now in force: false also when only
// the token files were applied to the last one.
func (r *authReloader) Reload(why string) bool { return r.reload(why, true) }

// reload is Reload; force false is a retry, which logs a refusal or a kept
// secret file only if it was not logged already.
func (r *authReloader) reload(why string, force bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	file, other, _ := readConfigHashes(r.path)
	files := r.filesDigest()
	r.fileOnly, r.filesSeen = file, files
	return r.reloadLocked(why, combineDigests(file, files), other, force)
}

// refuse logs a refusal and keeps the tokens in force. The poll retries a
// refused content on the next tick without repeating the line; the content is
// retried until it changes, so a half-saved file that is completed applies.
func (r *authReloader) refuse(file [sha256.Size]byte, force bool, why, msg string, args ...any) {
	if force || file != r.refused {
		log.Printf("auth reload (%s) refused, keeping the tokens in force: %s", why, fmt.Sprintf(msg, args...))
	}
	r.refused = file
}

// reloadLocked applies the tokens, then rereads the hooks' credentials and
// reports what kept its previous value; the second part runs whatever became of
// the first (a refused or unchanged token swap included).
func (r *authReloader) reloadLocked(why string, file, other [sha256.Size]byte, force bool) bool {
	applied := r.reloadTokens(why, file, other, force)
	r.afterReload(why, force)
	return applied
}

// afterReload logs, once per state (always on a forced reload), the token files
// and hook credentials that kept their previous value, and again only after
// they recover, then refreshes the health holder. No value, no path: the id or
// hook name and the class.
func (r *authReloader) afterReload(why string, force bool) {
	kept := map[string]string{}
	if r.files != nil {
		for _, res := range r.files.Results() {
			if !res.Kept {
				continue
			}
			id := res.ID
			if id == "" {
				id = fmt.Sprintf("#%d", res.Index)
			}
			kept[id] = res.Class
		}
	}
	ids := make([]string, 0, len(kept))
	for id, class := range kept {
		ids = append(ids, id)
		if force || r.keptTokens[id] != class {
			log.Printf("auth reload (%s): token_file for %s kept the previous token: %s (%s)", why, id, class, config.TokenFileRule(class))
		}
	}
	configured := map[string]bool{}
	if r.last != nil {
		for i, t := range r.last.Tokens {
			if t.TokenFile == "" {
				continue
			}
			id := t.ID
			if id == "" {
				id = fmt.Sprintf("#%d", i)
			}
			configured[id] = true
		}
	}
	for id := range r.keptTokens {
		if _, still := kept[id]; still {
			continue
		}
		if configured[id] {
			log.Printf("auth reload (%s): token_file for %s is valid again", why, id)
		} else {
			log.Printf("auth reload (%s): token_file for %s is no longer configured", why, id)
		}
	}
	r.keptTokens = kept
	sort.Strings(ids)

	err := r.hooks.ReloadCredentials()
	degraded := r.hooks.DegradedCredentials()
	key := strings.Join(degraded, "\x00")
	switch {
	case err != nil && (force || key != r.hookKey):
		log.Printf("auth reload (%s): hook credentials kept the previous value: %v", why, err)
	case err == nil && r.hookKey != "":
		log.Printf("auth reload (%s): hook credentials are valid again", why)
	}
	r.hookKey = key

	if r.health != nil {
		r.health.set(mcpserver.AuthReloadHealth{TokenFiles: ids, HookCredentials: degraded})
	}
}

func (r *authReloader) reloadTokens(why string, file, other [sha256.Size]byte, force bool) bool {
	cfg, err := r.load()
	// The grants hook is built at start only: one this load merely declares
	// cannot be what lets group_roles be empty.
	if err == nil && cfg.GrantsHook && serverGrantsHook == nil {
		cfg.GrantsHook = false
		if err = config.ValidateAuthAt(cfg, time.Time{}); err != nil {
			err = fmt.Errorf("%w (a grants hook added to the file needs a restart)", err)
		}
	}
	fresh := err == nil
	if err != nil {
		// A configuration that cannot be loaded (a half-saved edit, a file
		// gone) must not hold back the rotation of a token file: the files are
		// resolved again against the configuration in force.
		rotated, ok := r.rotateOnly()
		if !ok {
			r.refuse(file, force, why, "%v", err)
			return false
		}
		r.refuse(file, force, why, "%v (the token files were re-resolved against the configuration in force)", err)
		cfg = rotated
	} else {
		last := cfg
		last.Tokens = append([]config.TokenSpec(nil), cfg.Tokens...)
		r.last = &last
	}
	on, err := resolveAuth(cfg)
	if err != nil {
		r.refuse(file, force, why, "%v", err)
		return false
	}
	if !on {
		r.refuse(file, force, why, "the new configuration turns authentication off; that needs a restart")
		return false
	}
	if cfg.Mode != r.mode {
		r.refuse(file, force, why, "auth.mode is %q, the running server started with %q; changing the mode needs a restart", cfg.Mode, r.mode)
		return false
	}
	// A token whose expires_at has passed since startup is not an error: the
	// store already refuses it at lookup, and the edit that removes a leaked
	// token must not be blocked by one that merely ran out. It is dropped
	// from the new set, by id.
	asWritten := cfg
	cfg.Tokens = r.dropExpired(cfg.Tokens, !force && file == r.refused)
	// The registry's grants are added by load, after ExpandPluginRoles, never
	// here in the token compile: rotateOnly's last configuration has them.
	scoped := scopedTokensWithRoles(cfg.Tokens, cfg.Roles)
	next := tokenFingerprints(scoped)
	added, removed, changed := diffFingerprints(r.tokens, next)
	// The proxy identity block reloads with tokens and roles (the group map
	// is compiled from the roles), in the same snapshot as the tokens.
	proxy := proxyConfigFrom(cfg.ProxyIdentity, cfg.Roles)
	proxyNext := proxyFingerprint(proxy)
	proxyChanged := proxyNext != r.proxy
	// The brake's configuration is part of the auth section: an edit of only
	// auth.rate_limit is an applied change, not "only non-auth keys".
	rate := rateLimitFrom(cfg.RateLimit)
	rateChanged := rateLimitFingerprint(rate) != r.rate
	resource := resourceMetadataFrom(cfg.ResourceMetadata)
	resourceNext := resourceMetadataFingerprint(resource)
	resourceChanged := resourceNext != r.resource
	if added+removed+changed == 0 && !proxyChanged && !rateChanged && !resourceChanged {
		if other != r.other {
			log.Printf("auth reload (%s): only non-auth keys changed, restart required for non-auth keys", why)
			r.other = other
		}
		r.fileHash = file
		// Only the token files applied: the refusal stands, not to be logged again.
		if fresh {
			r.refused = [sha256.Size]byte{}
		}
		r.secrets.check(asWritten)
		return fresh
	}
	if err := r.store.ReplaceAll(scoped, proxy); err != nil {
		r.refuse(file, force, why, "%v", err)
		return false
	}
	r.store.SetRateLimit(rate)
	r.store.SetResourceMetadata(resource)
	r.resource = resourceNext
	r.tokens, r.proxy, r.rate = next, proxyNext, rateLimitFingerprint(rate)
	r.other = other
	r.fileHash = file
	if fresh {
		r.refused = [sha256.Size]byte{}
	}
	log.Printf("auth reloaded (%s): %d token(s) added, %d removed, %d changed; %d in force; proxy identity changed: %t, rate limit changed: %t, login metadata changed: %t", why, added, removed, changed, r.store.TokenCount(), proxyChanged, rateChanged, resourceChanged)
	logExpiringTokens(scoped, r.now())
	// The admin-exposure warning (R171) and the implicit-secrets warning are
	// hooked here, after a successful reload (or one that found nothing to
	// swap, above): a refused reload runs neither.
	r.secrets.check(asWritten)
	admins := tokenFingerprints(adminTokens(scoped, r.now()))
	if add, rem, chg := diffFingerprints(r.admins, admins); add+rem+chg > 0 {
		if line := adminExposureLine(r.addr, len(admins)); line != "" {
			log.Print(line)
		}
	}
	r.admins = admins
	return fresh
}

// rotateOnly is the configuration in force with its token files read again
// (keep mode: a bad file keeps its previous token); false when there is none or
// it names no token file.
func (r *authReloader) rotateOnly() (config.AuthConfig, bool) {
	if r.last == nil || r.files == nil || len(config.TokenFilePaths(r.last.Tokens)) == 0 {
		return config.AuthConfig{}, false
	}
	c := *r.last
	toks, _, commit, err := config.ResolveTokenFilesCandidate(c.Tokens, r.files, false)
	if err != nil {
		return config.AuthConfig{}, false
	}
	c.Tokens = toks
	// The normal load refuses a value equal to another entry's token; a
	// rotation must not get past what a restart would refuse. The class is
	// logged by the caller's refusal, never a value.
	if err := config.ValidateAuthAt(c, time.Time{}); err != nil {
		log.Printf("auth reload: the rotated token files make the configuration in force invalid (%v), keeping the tokens in force", err)
		return config.AuthConfig{}, false
	}
	commit()
	return c, true
}

// dropExpired removes the tokens already past expires_at, logging each id.
func (r *authReloader) dropExpired(specs []config.TokenSpec, quiet bool) []config.TokenSpec {
	now := r.now()
	kept := make([]config.TokenSpec, 0, len(specs))
	for i, t := range specs {
		if t.ExpiresAt != "" {
			if exp, err := time.Parse(time.RFC3339, t.ExpiresAt); err == nil && !exp.After(now) {
				id := t.ID
				if id == "" {
					id = fmt.Sprintf("#%d", i)
				}
				if !quiet {
					log.Printf("auth reload: token %q expired at %s, left out of the new set", id, exp.UTC().Format(time.RFC3339))
				}
				continue
			}
		}
		kept = append(kept, t)
	}
	return kept
}

// tokenFingerprints maps each token's id to a digest of everything it grants
// (value included, hashed), so a reload can count additions, removals and
// changes without ever printing a value. A token with no id is keyed by the
// digest of its value, as the store names it.
func tokenFingerprints(tokens []auth.ScopedToken) map[string]string {
	out := make(map[string]string, len(tokens))
	for _, t := range tokens {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%#v", t)))
		id := t.Principal
		if id == "" {
			v := sha256.Sum256([]byte(t.Token))
			id = fmt.Sprintf("token-%x", v[:8])
		}
		out[id] = fmt.Sprintf("%x", sum)
	}
	return out
}

// proxyFingerprint digests the compiled proxy identity section ("" when off).
func proxyFingerprint(p *auth.ProxyConfig) string {
	if p == nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%#v", *p))))
}

// resourceMetadataFingerprint digests the compiled resource_metadata section
// ("" when absent).
func resourceMetadataFingerprint(m *auth.ResourceMetadata) string {
	if m == nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%#v", *m))))
}

// rateLimitFingerprint digests the compiled rate limit configuration.
func rateLimitFingerprint(rl auth.RateLimit) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%#v", rl))))
}

func diffFingerprints(old, next map[string]string) (added, removed, changed int) {
	for id, fp := range next {
		prev, ok := old[id]
		switch {
		case !ok:
			added++
		case prev != fp:
			changed++
		}
	}
	for id := range old {
		if _, ok := next[id]; !ok {
			removed++
		}
	}
	return
}

// readConfigHashes returns the digest of the file bytes and the digest of the
// file without its auth section, so a change outside auth is told apart.
func readConfigHashes(path string) (file, other [sha256.Size]byte, err error) {
	if path == "" {
		return file, other, fmt.Errorf("no config file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return file, other, err
	}
	file = sha256.Sum256(data)
	var doc map[string]any
	if yaml.Unmarshal(data, &doc) != nil {
		other = file // unparsable: any change counts as outside auth
		return file, other, nil
	}
	delete(doc, "auth")
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	for _, k := range keys {
		b, _ := yaml.Marshal(map[string]any{k: doc[k]})
		buf.Write(b)
	}
	other = sha256.Sum256(buf.Bytes())
	return file, other, nil
}
