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
	Departed []DepartedServer `json:"departed_servers,omitempty"`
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
	return out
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

// NoteBound remembers, with two servers or more, which one each bare bound name
// resolves to (perServer, what each serves): Resolve refuses it on another
// while that one is listed. A name no longer bound is forgotten.
func (c *Config) NoteBound(perServer map[string][]string) {
	var names []string
	for _, b := range c.Clients {
		names = append(names, b.KBs...)
	}
	for _, ws := range c.Workspaces {
		for _, w := range ws {
			names = append(names, w.KBs...)
		}
	}
	bound := map[string]string{}
	for _, n := range names {
		if _, _, ok := SplitQualified(n); ok || len(c.ServerNames()) < 2 {
			continue
		}
		s, _, err := c.Resolve(n, perServer)
		if err != nil || s == "" {
			s = c.BoundAt[n]
		}
		if s != "" {
			bound[n] = s
		}
	}
	c.BoundAt = bound
}

// checkFirstServer refuses a first entry that was not the first while the old
// first's token file is there, or one that was a later one and would be sent
// $CARTOGRAPHER_TOKENS. The file counts whatever the environment holds: the
// save forgets the order, and a later run without the variable would read it.
// A renamed server is told by its url.
func (c *Config) checkFirstServer(dir string, state stateFile) error {
	names := state.ServerNames
	if len(names) < 2 {
		return nil
	}
	was := c.ServerName
	if !slices.Contains(names, was) {
		was = ""
		for _, n := range names {
			if sameURL(state.ServerURLs[n], c.ServerURL) {
				was = n
			}
		}
	}
	if was == names[0] {
		return nil
	}
	if _, err := os.Lstat(TokenPath(dir)); err == nil {
		return fmt.Errorf("[%s] is now the first of servers: and %s still holds the token of %s: remove that file, or put %s first again", c.ServerName, TokenPath(dir), names[0], names[0])
	}
	if was == "" || !c.Auth || c.TokenEnv() != DefaultTokenEnv || c.LiteralToken() != "" {
		return nil
	}
	return fmt.Errorf("[%s] is now the first of servers: and would be sent the token of %s: put %s first again, or give %s its own token: ${NAME}", c.ServerName, names[0], names[0], c.ServerName)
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
		if s, ok := state.Servers[name]; ok {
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
	var boundAt map[string]string
	if names != nil {
		boundAt = cfg.BoundAt
	}
	s := stateFile{BoundAt: boundAt, Servers: caches, ServerNames: names, ServerURLs: urls, Departed: departed, KnownKBs: first.KnownKBs, KBChange: first.KBChange, UnnamedKBs: cfg.UnnamedKBs, UnnamedLoggedKBs: cfg.UnnamedLoggedKBs, ServerMountMode: first.ServerMountMode, ServerRoutedPath: first.ServerRoutedPath, SyncTimerOptOut: cfg.SyncTimerOptOut, TrayOptOut: cfg.TrayOptOut}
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
