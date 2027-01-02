package clientconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// StateFileName is the machine-written cache next to .cartographer.yaml (D747),
// in the same directory as the client lock files. It holds what the server
// advertised at the last connect or sync, so that a sync that only refreshes
// the cache never touches the file a person edits. Never hand-edited.
const StateFileName = ".cartographer-state.json"

// stateFile is the JSON shape of StateFileName: the server-owned caches and, since
// D906, the list of connected agents, which a person never edits. The two
// opt-outs below were here before the machine file (D1728): the
// machine file is their source of truth, and they are still written here, a copy
// for the older clients that read them from here, until the minor after the one
// that introduced it.
type stateFile struct {
	// Servers is each server's cache, by server name, written when there are
	// two servers or more. The first server's is
	// also in the four top-level keys below (KnownKBs, KBChange and the mount
	// topology), a copy for the clients that read them, until the minor after
	// the one that introduced the map.
	Servers map[string]serverState `json:"servers,omitempty"`
	// ServerNames is the list in order, with two servers or more (checkFirstServer).
	ServerNames []string `json:"server_names,omitempty"`
	// ServerURLs is each listed server's url, with two servers or more: what
	// tells the MCP entries of a server that left the list from anybody else's.
	ServerURLs map[string]string `json:"server_urls,omitempty"`
	// Departed are the servers that left the list and whose entries are still to
	// be removed.
	Departed   []DepartedServer `json:"departed_servers,omitempty"`
	SoleServer *soleServer      `json:"sole_server,omitempty"`
	// BoundAt is the server each bare bound name last resolved to.
	BoundAt map[string]string `json:"bound_at,omitempty"`
	// KnownKBs is the KB names advertised at the last successful connect/sync.
	KnownKBs []string `json:"known_kbs"`
	// KBChange is the last sync that changed KnownKBs. Absent in a state file
	// written before it, and while nothing was recorded.
	KBChange *KBChange `json:"kb_change,omitempty"`
	// UnnamedKBs are the KBs seen only by a `sync --client` or an unattended
	// run: the next sync somebody reads still has to name the ones no agent
	// receives.
	UnnamedKBs []string `json:"unnamed_kbs,omitempty"`
	// UnnamedLoggedKBs are those of UnnamedKBs an unattended run has logged.
	UnnamedLoggedKBs []string `json:"unnamed_logged_kbs,omitempty"`
	// ServerMountMode and ServerRoutedPath record the mount topology (D187).
	ServerMountMode  string `json:"server_mount_mode,omitempty"`
	ServerRoutedPath string `json:"server_routed_path,omitempty"`
	// Agents are the connected provider names. A pointer, so an absent key (a
	// state file from before D906: read the YAML's list) is told from an empty
	// list (every client disconnected).
	Agents *[]string `json:"agents,omitempty"`
	// SyncTimerOptOut is the operator's `service sync-timer uninstall` (D325).
	// A copy: the machine file holds it now.
	SyncTimerOptOut bool `json:"sync_timer_opt_out,omitempty"`
	// TrayOptOut is the operator's `service tray uninstall` or `service install
	// --no-tray` (D1482): upgrade-repair then does not bring the tray back.
	// A copy, like SyncTimerOptOut.
	TrayOptOut bool `json:"tray_opt_out,omitempty"`
}

// soleServer is the name and url of the only server of a list.
type soleServer struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// NoAuth says the server is not sent a token: no later list is refused over it.
	NoAuth bool `json:"no_auth,omitempty"`
	// unsaid says the file names none: the default one, or one of an older state file.
	unsaid bool
}

// DepartedServer is what is remembered of a server that left the list.
type DepartedServer struct {
	Name string   `json:"name"`
	URL  string   `json:"url,omitempty"`
	KBs  []string `json:"known_kbs,omitempty"`
	// First says it was the first of the list: its token file has no suffix.
	First bool `json:"first,omitempty"`
	// RenamedTo is the newly listed name that has its url: it was renamed.
	RenamedTo string `json:"renamed_to,omitempty"`
	// Announced says a run has already said its entries are removed.
	Announced bool `json:"announced,omitempty"`
	// Sole says a different server took its place: only its entries go (Moved, boundDeparted, QualifyApprovals).
	Sole bool `json:"sole,omitempty"`
	// Pending says a bare binding of one of KBs waits for a server nothing is
	// known of; it is set by the run that looked, never stored.
	Pending bool `json:"-"`
}

// departed are the servers the file no longer lists, of those the state knows.
// One whose url a newly listed name has was renamed (RenamedTo).
func (s stateFile) departed(list []Server) []DepartedServer {
	var out []DepartedServer
	seen := map[string]bool{}
	listed := func(name string) bool {
		return slices.ContainsFunc(list, func(e Server) bool { return e.Name == name })
	}
	add := func(d DepartedServer) {
		if seen[d.Name] || listed(d.Name) {
			return
		}
		if !listed(d.RenamedTo) {
			d.RenamedTo = ""
			for _, e := range list {
				if !slices.Contains(s.ServerNames, e.Name) && sameURL(e.URL, d.URL) {
					d.RenamedTo = e.Name
				}
			}
		}
		out, seen[d.Name] = append(out, d), true
	}
	for _, d := range s.Departed {
		add(d)
	}
	for i, n := range s.ServerNames {
		add(DepartedServer{Name: n, URL: s.ServerURLs[n], KBs: s.Servers[n].KnownKBs, First: i == 0})
	}
	// A sole server leaves no name in ServerNames; its KBs are the top-level cache's.
	if sole := s.SoleServer; sole != nil && s.soleRenamed(list) {
		add(DepartedServer{Name: sole.Name, URL: sole.URL, KBs: s.KnownKBs, First: !sole.NoAuth, Announced: sole.unsaid})
	}
	return out
}

// soleRenamed says a new name of the list has the sole server's url.
func (s stateFile) soleRenamed(list []Server) bool {
	return slices.ContainsFunc(list, func(e Server) bool {
		return !slices.Contains(s.ServerNames, e.Name) && sameURL(e.URL, s.SoleServer.URL)
	})
}

// replaced is the sole server whose name and url both left the list: only its
// entries go, and its KBs' bindings are held by nothing.
func (s stateFile) replaced(list []Server) []DepartedServer {
	sole := s.SoleServer
	if sole == nil || s.soleRenamed(list) || slices.ContainsFunc(list, func(e Server) bool { return e.Name == sole.Name }) {
		return nil
	}
	return []DepartedServer{{Name: sole.Name, URL: sole.URL, KBs: s.KnownKBs, Announced: sole.unsaid, Sole: true}}
}

// named are the servers the state knows, which the token files are named after.
func (s stateFile) named() []DepartedServer {
	var out []DepartedServer
	for i, n := range s.ServerNames {
		out = append(out, DepartedServer{Name: n, URL: s.ServerURLs[n], First: i == 0})
	}
	return append(out, s.Departed...)
}

// TokenFileFrom is the name whose token file holds the token of the listed
// server name since before a rename, or before it became the first; "" when
// there is none. The file moves only once the config is saved.
func (c *Config) TokenFileFrom(name string) string {
	all := c.entries()
	i := slices.IndexFunc(all, func(e Server) bool { return e.Name == name })
	if i < 0 {
		return ""
	}
	same := func(d DepartedServer) bool { return sameURL(d.URL, all[i].URL) }
	for _, match := range []func(DepartedServer) bool{
		func(d DepartedServer) bool { return d.Name == name && same(d) },
		same,
		func(d DepartedServer) bool { return d.Name == name },
	} {
		if k := slices.IndexFunc(c.named, match); k >= 0 {
			// The first's file has no suffix, and no later server reads it.
			if d := c.named[k]; !d.First && (d.Name != name || i == 0) && configurator.ValidServerName(d.Name) {
				return d.Name
			}
			return ""
		}
	}
	if i == 0 && configurator.ValidServerName(name) {
		return name
	}
	return ""
}

// ReadTokenFile is the token in the file of the server c views.
func (c *Config) ReadTokenFile(dir string) (string, error) {
	var tok string
	var err error
	// A file under the name of a server being added is not its token: a
	// leftover, which the real run removes before the save. A dry run removes
	// nothing, so the file is skipped here to answer as the real run does.
	if c.added == "" || c.ServerName != c.added {
		tok, err = ReadServerToken(dir, c.TokenServer())
	}
	if from := c.TokenFileFrom(c.ServerName); tok == "" && err == nil && from != "" {
		return ReadServerToken(dir, from)
	}
	return tok, err
}

// moveTokenFiles names every token file after the server that reads it now,
// once nothing remembers the old names. A file already there stays.
func (c *Config) moveTokenFiles(dir string) error {
	names := c.ServerNames()
	moves := map[string]string{} // old path to new, "" for a stale one
	// Planned before any is moved, so that none is moved twice.
	for i, n := range names {
		from, to := c.TokenFileFrom(n), n
		if from == "" {
			continue
		}
		if i == 0 {
			to = ""
		}
		old, now := ServerTokenPath(dir, from), ServerTokenPath(dir, to)
		was, err := os.Lstat(old)
		if err != nil {
			continue
		}
		// Where the file system ignores the case, a rename only in case finds
		// its own file at the new path: it takes the new spelling, and removing
		// it as stale would lose the token.
		is, err := os.Lstat(now)
		if errors.Is(err, os.ErrNotExist) || (err == nil && os.SameFile(was, is)) {
			moves[old] = now
		} else if !slices.Contains(names, from) {
			moves[old] = ""
		}
	}
	for old, now := range moves {
		var err error
		if now == "" {
			err = os.Remove(old)
		} else {
			err = os.Rename(old, now)
		}
		if err != nil {
			return fmt.Errorf("clientconfig: move the token file %s: %w", old, err)
		}
	}
	c.named = nil
	return nil
}

// ApplyRenames spells with the new name everything the file keys by
// <old>/<kb>, for each server that was renamed.
func (c *Config) ApplyRenames() {
	for _, d := range c.Departed {
		if d.RenamedTo == "" {
			continue
		}
		to := func(name string) string {
			if s, kb, ok := SplitQualified(name); ok && s == d.Name {
				return QualifiedName(d.RenamedTo, kb)
			}
			return name
		}
		list := func(in []string) []string {
			out := slices.Clone(in)
			for i, n := range out {
				out[i] = to(n)
			}
			return out
		}
		for p, b := range c.Clients {
			b.KBs, b.Exclude = list(b.KBs), list(b.Exclude)
			c.Clients[p] = b
		}
		for _, ws := range c.Workspaces {
			for i := range ws {
				ws[i].KBs, ws[i].Exclude = list(ws[i].KBs), list(ws[i].Exclude)
			}
		}
		rekey(c.KBOptions, to)
		rekey(c.Identities, to)
		rekey(c.SigningKeys, to)
		rekey(c.MCPApprovals, to)
		for name, s := range c.BoundAt {
			if s == d.Name {
				c.BoundAt[name] = d.RenamedTo
			}
		}
		c.UnnamedKBs, c.UnnamedLoggedKBs = list(c.UnnamedKBs), list(c.UnnamedLoggedKBs)
		// Kept apart from the config file, so Save writes them after it.
		for _, kb := range d.KBs {
			was, now := QualifiedName(d.Name, kb), QualifiedName(d.RenamedTo, kb)
			c.renamedConsent = c.RenameConsentKB(was, now) || c.renamedConsent
			c.renamedDerived = c.RenameDerivedKB(was, now) || c.renamedDerived
		}
	}
}

func rekey[V any](m map[string]V, to func(string) string) {
	for k, v := range maps.Clone(m) {
		if n := to(k); n != k {
			delete(m, k)
			m[n] = v
		}
	}
}

// typedBare are the KB names the bindings hold with no server, as typed.
func (c *Config) typedBare() []string {
	var names []string
	for _, b := range c.Clients {
		names = append(names, b.KBs...)
	}
	for _, ws := range c.Workspaces {
		for _, w := range ws {
			names = append(names, w.KBs...)
		}
	}
	return slices.DeleteFunc(names, func(n string) bool { return strings.Contains(n, "/") })
}

// NoteBound remembers which server each bare bound name resolves to (perServer,
// what each serves), so that Moved can tell when another one has it. A name no
// longer bound is forgotten.
func (c *Config) NoteBound(perServer map[string][]string) {
	bound := map[string]string{}
	for _, n := range c.typedBare() {
		s, _, err := c.Resolve(n, perServer)
		if err != nil || s == "" || c.Moved(n, perServer) != nil {
			s = c.BoundAt[n]
		}
		if s != "" {
			bound[n] = s
		}
	}
	c.BoundAt = bound
}

// checkFirstServer refuses a list under which a token would be read by another
// server than its own. A first entry that was not the first while the old
// first's token file is there, or one that was a later one and would be sent
// $CARTOGRAPHER_TOKENS. The file counts whatever the environment holds: the
// save forgets the order, and a later run without the variable would read it.
// A later server whose url another name had, or has now, while a token file
// still carries its name. A renamed server is told by its url. While the state
// remembers a departed first server, $CARTOGRAPHER_TOKENS is its token.
func (c *Config) checkFirstServer(dir string, state stateFile) error {
	names, urls := state.ServerNames, state.ServerURLs
	// An auth-less sole server is not remembered above a new first: no token is behind it to refuse over.
	if s := state.SoleServer; len(names) == 0 && s != nil && !s.NoAuth && len(c.entries()) > 1 {
		names, urls = []string{s.Name}, map[string]string{s.Name: s.URL}
	}
	// $CARTOGRAPHER_TOKENS is the token of the first server that left, while the
	// state remembers it: also when the save that removed it failed after the
	// state file, so the names above no longer say who was first. A removal that
	// went through gave the new first a variable of its own.
	back := false // the departed first is listed first, with its own token
	if i := slices.IndexFunc(state.Departed, func(d DepartedServer) bool { return d.First }); i >= 0 {
		gone := state.Departed[i]
		if sameURL(gone.URL, c.ServerURL) {
			// Still listed first: a token file that is there is another's, below.
			_, err := os.Lstat(TokenPath(dir))
			back = errors.Is(err, os.ErrNotExist)
		} else if c.readsTokenVariable() {
			return fmt.Errorf("[%s] is now the first of servers: and would be sent the token of %s: give %s its own token: ${NAME}, or put %s first again", c.ServerName, gone.Name, c.ServerName, gone.Name)
		}
	}
	if len(names) == 0 {
		if back {
			return nil
		}
		return c.checkUnnamedToken(dir)
	}
	was := c.ServerName
	if !slices.Contains(names, was) {
		was = ""
		for _, n := range names {
			if sameURL(urls[n], c.ServerURL) {
				was = n
			}
		}
	}
	if was != names[0] && !back {
		if _, err := os.Lstat(TokenPath(dir)); err == nil {
			return fmt.Errorf("[%s] is now the first of servers: and %s still holds the token of %s: remove that file, or put %s first again (without the file, give %s its own token: ${NAME})", c.ServerName, TokenPath(dir), names[0], names[0], c.ServerName)
		}
		// An unknown new first takes the variable too, while the old one stays.
		listed := slices.ContainsFunc(c.entries()[1:], func(e Server) bool { return e.Name == names[0] || sameURL(e.URL, urls[names[0]]) })
		if (was != "" || listed) && c.readsTokenVariable() {
			return fmt.Errorf("[%s] is now the first of servers: and would be sent the token of %s: put %s first again, or give %s its own token: ${NAME}", c.ServerName, names[0], names[0], c.ServerName)
		}
	}
	list := c.entries()
	for _, e := range list[1:] {
		old, known := urls[e.Name]
		if !known || sameURL(old, e.URL) {
			continue
		}
		moved := slices.ContainsFunc(names, func(n string) bool { return n != e.Name && sameURL(urls[n], e.URL) }) ||
			slices.ContainsFunc(list, func(l Server) bool { return l.Name != e.Name && sameURL(l.URL, old) })
		path := ServerTokenPath(dir, e.Name)
		if _, err := os.Lstat(path); moved && err == nil {
			return fmt.Errorf("[%s] has the url of another name and %s still holds the token of %s: remove that file, or put the names back", e.Name, path, PublicURL(old))
		}
	}
	return nil
}

// readsTokenVariable says that c is sent $CARTOGRAPHER_TOKENS.
func (c *Config) readsTokenVariable() bool {
	return c.Auth && c.TokenEnv() == DefaultTokenEnv && c.LiteralToken() == ""
}

// checkUnnamedToken refuses several servers when the state names none (a sole
// server with auth: false, or an older state) and there is a token whose server
// is unknown: the first would be sent it.
func (c *Config) checkUnnamedToken(dir string) error {
	if len(c.entries()) < 2 {
		return nil
	}
	if _, err := os.Lstat(TokenPath(dir)); err == nil {
		return fmt.Errorf("servers: lists several and the client does not know whose token %s holds: remove that file, or list only its server and run `cartographer sync` first", TokenPath(dir))
	}
	if c.readsTokenVariable() && os.Getenv(DefaultTokenEnv) != "" {
		return fmt.Errorf("servers: lists several and the client does not know whose token $%s holds: give %s its own token: ${NAME}, or list only its server and run `cartographer sync` first", DefaultTokenEnv, c.ServerName)
	}
	return nil
}

// serverState is what the client remembers of one server.
type serverState struct {
	KnownKBs         []string  `json:"known_kbs"`
	KBChange         *KBChange `json:"kb_change,omitempty"`
	ServerMountMode  string    `json:"server_mount_mode,omitempty"`
	ServerRoutedPath string    `json:"server_routed_path,omitempty"`
	// Ancestors are the bare names of the KBs the last pull handed down by
	// lineage, listed or not. nil (no key) says nothing is known of them; a
	// pull that handed down nothing writes [].
	Ancestors []string `json:"ancestors,omitzero"`
}

func (s serverState) empty() bool {
	return len(s.KnownKBs) == 0 && s.KBChange == nil && s.ServerMountMode == "" && s.ServerRoutedPath == "" && s.Ancestors == nil
}

// cache is the scalar cache fields of c: those of the server c is the view of.
func (c *Config) cache() serverState {
	return serverState{c.KnownKBs, c.KBChange, c.ServerMountMode, c.ServerRoutedPath, c.Ancestors}
}

func (c *Config) setCache(s serverState) {
	c.KnownKBs, c.KBChange, c.ServerMountMode, c.ServerRoutedPath = s.KnownKBs, s.KBChange, s.ServerMountMode, s.ServerRoutedPath
	c.Ancestors = s.Ancestors
}

// serverCaches is the cache of every listed server, by name: the scalar fields
// for the one c is the view of. A renamed or removed server is left out.
func (c *Config) serverCaches() map[string]serverState {
	out := map[string]serverState{}
	for i, s := range c.entries() {
		if i == c.view && !c.merged {
			out[s.Name] = c.cache()
		} else {
			out[s.Name] = c.caches[s.Name]
		}
	}
	return out
}

// readCaches sets the caches of c, the view of the first server, from the state
// file. The top-level keys are the first server's when the map holds no listed
// server (a state file from before the map, or a sole server renamed). Once it
// holds another one, they may be that server's, from when it was first.
func (c *Config) readCaches(state stateFile) {
	c.caches = nil
	for _, name := range c.ServerNames() {
		s, ok := state.Servers[name]
		// Departed and listed still: a save that failed after the state file. Its
		// KBs are what the retried removal unbinds.
		if i := slices.IndexFunc(state.Departed, func(d DepartedServer) bool { return d.Name == name }); !ok && i >= 0 {
			s, ok = serverState{KnownKBs: state.Departed[i].KBs}, len(state.Departed[i].KBs) > 0
		}
		if ok {
			if c.caches == nil {
				c.caches = map[string]serverState{}
			}
			c.caches[name] = s
		}
	}
	first, ok := c.caches[c.ServerName]
	if !ok && len(c.caches) == 0 {
		first = serverState{KnownKBs: state.KnownKBs, KBChange: state.KBChange, ServerMountMode: state.ServerMountMode, ServerRoutedPath: state.ServerRoutedPath}
	}
	c.setCache(first)
}

// KBChange records what the last sync that changed the KBs the server mounts
// (known_kbs) added and removed. Server-owned, like KnownKBs: written by the sync
// in the save that writes known_kbs, never by a person.
type KBChange struct {
	// At is the time of that sync, RFC 3339.
	At      string   `json:"at"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// StatePath returns the full path to the state file inside dir.
func StatePath(dir string) string { return filepath.Join(dir, StateFileName) }

// loadState reads the state file. ok is false when it is absent or cannot be
// read or parsed: it is a cache, so the caller falls back to the legacy keys of
// the YAML file and the next sync rebuilds it. A corrupt file is reported once
// on stderr rather than failing the command.
func loadState(dir string) (s stateFile, ok bool) {
	data, err := os.ReadFile(StatePath(dir))
	if err == nil {
		if err = json.Unmarshal(data, &s); err == nil {
			if s.SoleServer == nil && len(s.ServerNames) == 0 {
				s.SoleServer = &soleServer{Name: defaultServerName, URL: defaultServerURL(), NoAuth: true, unsaid: true}
			}
			return s, true
		}
	}
	if !errors.Is(err, os.ErrNotExist) {
		// Not "the next sync rebuilds it": since D906 the file holds the
		// connected agents, which no sync can rebuild. The next save keeps a copy
		// as .bak before replacing it. The opt-outs are in the machine file.
		fmt.Fprintf(os.Stderr, "clientconfig: ignoring %s (%v); the known KBs come back with the next sync, but the connected agents it held do not: run `cartographer connect` again (a copy is kept as %s.bak)\n", StatePath(dir), err, StateFileName)
	}
	return stateFile{}, false
}

// writeState writes the state file when it differs from what is on disk. A
// machine that has never synced, and has no state file yet, gets none.
func writeState(dir string, cfg *Config) error {
	_, err := writeStateChanged(dir, cfg)
	return err
}

// writeStateChanged is writeState and says whether it wrote anything.
func writeStateChanged(dir string, cfg *Config) (bool, error) {
	// The top-level keys are the first server's, whichever server cfg views.
	caches := cfg.serverCaches()
	first := caches[cfg.entries()[0].Name]
	for name, c := range caches {
		if c.empty() {
			delete(caches, name)
		} else if c.KnownKBs == nil {
			c.KnownKBs = []string{}
			caches[name] = c
		}
	}
	// A sole server's cache is the top-level keys: its file stays as it was.
	names := cfg.ServerNames()
	var urls map[string]string
	if len(names) < 2 {
		caches, names = nil, nil
	} else {
		urls = map[string]string{}
		for _, e := range cfg.entries() {
			urls[e.Name] = PublicURL(e.URL)
		}
	}
	// A server listed again has not left.
	departed := slices.DeleteFunc(slices.Clone(cfg.Departed), func(d DepartedServer) bool { return slices.Contains(cfg.ServerNames(), d.Name) })
	// A sole server's name and url: what tells that another one was later added above it.
	var sole *soleServer
	if first := cfg.entries()[0]; names == nil && (first.Auth || first.Name != defaultServerName || first.URL != defaultServerURL()) {
		sole = &soleServer{Name: first.Name, URL: PublicURL(first.URL), NoAuth: !first.Auth}
	}
	s := stateFile{BoundAt: cfg.BoundAt, SoleServer: sole, Servers: caches, ServerNames: names, ServerURLs: urls, Departed: departed, KnownKBs: first.KnownKBs, KBChange: first.KBChange, UnnamedKBs: cfg.UnnamedKBs, UnnamedLoggedKBs: cfg.UnnamedLoggedKBs, ServerMountMode: first.ServerMountMode, ServerRoutedPath: first.ServerRoutedPath, SyncTimerOptOut: cfg.SyncTimerOptOut, TrayOptOut: cfg.TrayOptOut}
	if cfg.Agents != nil {
		agents := cfg.Agents
		s.Agents = &agents
	}
	if s.KnownKBs == nil {
		s.KnownKBs = []string{}
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return false, fmt.Errorf("clientconfig: marshal state: %w", err)
	}
	data = append(data, '\n')
	old, readErr := os.ReadFile(StatePath(dir))
	if readErr != nil && len(s.Servers) == 0 && len(s.KnownKBs) == 0 && s.ServerMountMode == "" && s.ServerRoutedPath == "" && s.KBChange == nil && len(s.UnnamedKBs) == 0 && s.Agents == nil && len(s.Departed) == 0 && !s.SyncTimerOptOut && !s.TrayOptOut {
		return false, nil
	}
	if bytes.Equal(old, data) {
		return false, nil
	}
	// An unreadable state is about to be replaced by what this save knows,
	// which lacks what only it held: keep the bytes for the operator.
	if readErr == nil && !json.Valid(old) {
		if err := writeAtomic(dir, StateFileName+".bak", old); err != nil {
			return false, err
		}
	}
	return true, writeAtomic(dir, StateFileName, data)
}

// writeAtomic replaces dir/name with data through a temp file and a rename.
func writeAtomic(dir, name string, data []byte) error {
	return writeAtomicMode(dir, name, data, 0o644, false)
}

// writeAtomicMode replaces dir/name through a temp file in the same directory
// and a rename, after an fsync of the temp file, so a crash leaves the old file
// or the new one and never an empty one.
//
// A dotfile manager (stow, yadm) keeps the file as a symlink into its
// repository, and that is the documented case: the link is resolved and the
// target replaced, so the link survives and the repository sees the change.
// This is the operator's own file, written on their own command, unlike the
// client directories of internal/provisioning, where a link is refused because
// it can divert a write into somebody else's checkout (D148).
//
// The mode of an existing file is kept: a file the operator closed to 0600 is
// never loosened. newMode is only for a file that does not exist yet. private
// (the file carries a literal token) takes group and other access away, never
// gives any.
func writeAtomicMode(dir, name string, data []byte, newMode os.FileMode, private bool) error {
	path := filepath.Join(dir, name)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	mode := newMode
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if private {
		mode &^= 0o077
		if mode == 0 {
			mode = 0o600
		}
	}
	safewrite.RemoveStaleTemps(filepath.Dir(path), name+".tmp-")
	tmp, err := os.CreateTemp(filepath.Dir(path), name+".tmp-*")
	if err != nil {
		return fmt.Errorf("clientconfig: create temp: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("clientconfig: write temp: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("clientconfig: chmod temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("clientconfig: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("clientconfig: close temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("clientconfig: replace %s: %w", path, err)
	}
	return nil
}

// MergeServers gives c, the view of the first server, the merged KB names of
// every server as its KnownKBs. Each server's own cache, taken from its view,
// is what a save writes from then on: the union is never stored. serves is each
// server's bare names in this run, held ones included, for the KB options.
func (c *Config) MergeServers(views []*Config, known []string, serves map[string][]string) {
	c.caches = c.serverCaches()
	c.merged, c.serves, c.handed = true, serves, map[string][]string{}
	for _, v := range views {
		c.KeepServerCache(v)
	}
	c.KnownKBs = known
	c.renameSeedsToRun()
}

// AncestorsOf are the ancestors the cache holds for server.
func (c *Config) AncestorsOf(server string) []string { return c.serverCaches()[server].Ancestors }

// NoteHandedDown records ancestors a pull of this run got from server, and
// HandedDown is every one noted. Only MergeServers makes room for them.
func (c *Config) NoteHandedDown(server string, names []string) {
	if c.handed == nil {
		return
	}
	for _, n := range names {
		if !slices.Contains(c.handed[server], n) {
			c.handed[server] = append(c.handed[server], n)
		}
	}
}

// HandedDown is the ancestors server's pulls handed down in this run.
func (c *Config) HandedDown(server string) []string {
	return slices.Sorted(slices.Values(c.handed[server]))
}

// KeepServerCache records the cache of view, a ForServer view, in c, which
// MergeServers has merged.
func (c *Config) KeepServerCache(view *Config) { c.caches[view.ServerName] = view.cache() }
