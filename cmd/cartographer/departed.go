package main

// The MCP entries of a server that is leaving: disconnect --server, a server
// taken out of servers: by hand, a disconnect of a provider.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

func dryPrefix(dryRun bool) string {
	if dryRun {
		return "[dry-run] "
	}
	return ""
}

// namesOfOthers are the entry names the listed servers, but for skip, may own.
func namesOfOthers(cfg *clientconfig.Config, skip string) map[string]bool {
	out := map[string]bool{}
	for server, kbs := range cachedKBs(cfg) {
		if server != skip {
			for _, n := range managedEntryNames(server, kbs) {
				out[n] = true
			}
		}
	}
	return out
}

// removeNamedEntry removes the one entry name of provider under base. Codex keeps
// every entry in one block, which configurator.Remove takes out whole: here the
// other servers' tables stay.
func removeNamedEntry(provider, name, base string, dryRun bool) (bool, error) {
	if provider == string(configurator.ProviderCodex) {
		if !configurator.CodexHasEntry(name, base) {
			return false, nil
		}
		return configurator.RemoveCodexServer(name, base, dryRun)
	}
	return configurator.Remove(&configurator.ServerConfig{Name: name}, configurator.Provider(provider), base, dryRun)
}

// entryOwner reports whether provider's config under base has an entry name, and
// whether it is the server's at serverURL: a url under it, or our stdio bridge.
func entryOwner(provider, name, base, serverURL string) (present, ours bool) {
	d, ok := configurator.Lookup(configurator.Provider(provider))
	if !ok {
		return false, false
	}
	for _, file := range d.MCPFiles(base) {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var entryURL string
		if d.MCPFormat == configurator.FormatTOMLBlock {
			body, found := configurator.CodexMCPTable(string(data), name)
			if !found {
				continue
			}
			entryURL, _ = configurator.CodexTableStringValue(body, "url")
		} else {
			var root map[string]any
			if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &root) != nil {
				continue
			}
			entry, found := configurator.MCPServerEntry(root, configurator.Provider(provider), name)
			if !found {
				continue
			}
			m, _ := entry.(map[string]any)
			for _, key := range []string{"url", "serverUrl", "httpUrl"} {
				if v, ok := m[key].(string); ok {
					entryURL = v
				}
			}
		}
		present = true
		if _, bridge := bridgeCommandOnDisk(d, data, name, provider); !bridge && !urlUnder(entryURL, serverURL) {
			return true, false
		}
		ours = true
	}
	return present, ours
}

// urlUnder reports whether entry is server's url, or a path below it.
func urlUnder(entry, server string) bool {
	e, eerr := url.Parse(entry)
	s, serr := url.Parse(server)
	if eerr != nil || serr != nil || s.Host == "" || e.Scheme != s.Scheme || !strings.EqualFold(e.Host, s.Host) {
		return false
	}
	base := strings.TrimSuffix(s.Path, "/")
	return strings.TrimSuffix(e.Path, "/") == base || strings.HasPrefix(e.Path, base+"/")
}

// servedNow is what each listed server serves as this sync knows it, the held
// KBs included. A server with no cache that did not list its KBs has no entry.
// previous is the cache of a sole server, as it was before the sync asked.
func servedNow(cfg *clientconfig.Config, fleet *serverFleet, one serverFactsResult, previous []string) map[string][]string {
	served := map[string][]string{}
	add := func(server string, previous []string, answer serverFactsResult, kbs []string) {
		if k := kbListAnswer(answer.facts, answer.healthErr); previous != nil || k == kbAnswerListed || k == kbAnswerEmpty {
			served[server] = append([]string{}, kbs...)
			// A KB the server could not mount is still its own.
			if h := answer.facts.health; h != nil {
				for _, kb := range h.SkippedKBs {
					served[server] = append(served[server], kb.Name)
				}
			}
		}
	}
	if fleet == nil {
		add(cfg.ServerName, previous, one, withRetainedKBs(cfg.KnownKBs, heldNames(one.held)))
		return served
	}
	for _, s := range fleet.servers {
		add(s.view.ServerName, s.previous, s.answer, fleet.perServer[s.view.ServerName])
	}
	return served
}

// unbindDeparted drops from the bindings the KBs that left with a server, which
// would stop their provider's sync for ever. An emptied list means no KBs. A
// bare name stays while a listed server is not in served (or is nil there): it
// may serve it, so the departed server is kept for a sync that knows.
func unbindDeparted(out io.Writer, cfg *clientconfig.Config, served map[string][]string, dryRun bool) {
	still := slices.Concat(slices.Collect(maps.Values(served))...)
	// A KB handed down as an ancestor is there, listed or not.
	still = append(still, slices.Concat(slices.Collect(maps.Values(cachedAncestors(cfg)))...)...)
	unknown := slices.ContainsFunc(cfg.ServerNames(), func(s string) bool { return served[s] == nil })
	drop := func(kbs []string, from string) []string {
		return slices.DeleteFunc(slices.Clone(kbs), func(kb string) bool {
			server, _, qualified := clientconfig.SplitQualified(kb)
			left := false
			for i, d := range cfg.Departed {
				switch {
				case qualified:
					left = left || d.Name == server && !slices.Contains(cfg.ServerNames(), server)
				case !slices.Contains(d.KBs, kb) || slices.Contains(still, kb):
				case unknown:
					cfg.Departed[i].Pending = true
				default:
					left = true
				}
			}
			if left {
				fmt.Fprintf(out, "%sunbound %s from %s: its server left servers:\n", dryPrefix(dryRun), escapeControl(kb), escapeControl(from))
			}
			return left
		})
	}
	for _, p := range slices.Sorted(maps.Keys(cfg.Clients)) {
		if b := cfg.Clients[p]; len(b.KBs) > 0 {
			if kept := drop(b.KBs, p); len(kept) < len(b.KBs) {
				b.KBs, b.KBsSet = kept, true
				cfg.Clients[p] = b
			}
		}
	}
	for p, folders := range cfg.Workspaces {
		for i, w := range folders {
			folders[i].KBs = drop(w.KBs, p+" in "+w.Path)
		}
	}
}

// removeDepartedEntries removes, from providers, the MCP entries of the servers
// that left the list, and their token files. An entry that is not under the
// removed server's url is left and named. A server stays in cfg.Departed, for
// the next run, while a connected provider was not covered or refused, or a
// bare binding of its KBs is Pending.
func removeDepartedEntries(out io.Writer, cfg *clientconfig.Config, providers []string, dir string, claudeDirs []string, dryRun bool) error {
	prefix := dryPrefix(dryRun)
	all := !slices.ContainsFunc(cfg.Agents, func(p string) bool { return !slices.Contains(providers, p) })
	var left []clientconfig.DepartedServer
	for _, gone := range cfg.Departed {
		server := escapeControl(gone.Name)
		if !gone.Announced {
			fmt.Fprintf(out, "%s[%s] no longer in servers: its entries are removed\n", prefix, server)
			gone.Announced = true
		}
		claimed := namesOfOthers(cfg, gone.Name)
		done := all
		for _, p := range providers {
			if unregisteredReason(p) != "" || skipsMCPEntry(p) {
				continue
			}
			for _, name := range managedEntryNames(gone.Name, gone.KBs) {
				if claimed[name] {
					continue
				}
				for _, base := range providerBaseDirs(p, dir, claudeDirs) {
					present, ours := entryOwner(p, name, base, gone.URL)
					if !present {
						continue
					}
					if !ours {
						fmt.Fprintf(out, "%s[%s] left the entry %s of %s: its url is not the server's\n", prefix, server, escapeControl(name), p)
						continue
					}
					removed, err := removeNamedEntry(p, name, base, dryRun)
					if provisioning.IsRefusal(err) {
						done = false
						fmt.Fprintf(out, "%s[%s] left the entry %s of %s: %s\n", prefix, server, escapeControl(name), p, escapeControl(err.Error()))
						continue
					}
					if err != nil {
						return fmt.Errorf("remove config for %s: %w", p, err)
					}
					if removed {
						fmt.Fprintf(out, "%s[%s] removed the entry %s of %s\n", prefix, server, escapeControl(name), p)
					}
				}
			}
		}
		// A name that is not ours to write never becomes part of a path.
		if !dryRun && configurator.ValidServerName(gone.Name) {
			if err := clientconfig.RemoveServerToken(dir, gone.Name); err != nil {
				return err
			}
		}
		if !done || gone.Pending {
			left = append(left, gone)
		}
	}
	if !dryRun {
		cfg.Departed = left
	}
	return nil
}

// disconnectServerEntries is `disconnect <provider> --server <name>`: the
// provider stays connected and the server stays in the list.
func disconnectServerEntries(dir, server string, providers []string, dryRun bool) error {
	if !dryRun {
		release, err := lockClient(dir)
		if err != nil {
			return err
		}
		defer release()
	}
	cfg, err := loadConfigForWrite(dir)
	if err != nil {
		return err
	}
	view, err := cfg.ForServer(server)
	if err != nil {
		return err
	}
	claudeDirs, _ := claudeConfigDirs(dir, cfg)
	claimed := namesOfOthers(cfg, server)
	for _, p := range providers {
		if unregisteredReason(p) != "" || skipsMCPEntry(p) {
			continue
		}
		for _, name := range managedEntryNames(server, view.KnownKBs) {
			if claimed[name] {
				continue
			}
			for _, base := range providerBaseDirs(p, dir, claudeDirs) {
				removed, err := removeNamedEntry(p, name, base, dryRun)
				if err != nil {
					return fmt.Errorf("remove config for %s: %w", p, err)
				}
				if removed {
					fmt.Printf("%s[%s] removed the entry %s of %s\n", dryPrefix(dryRun), escapeControl(server), escapeControl(name), p)
				}
			}
		}
	}
	fmt.Printf("%s is still in servers: the next sync writes its entries again\n", escapeControl(server))
	return nil
}

// disconnectServer is `disconnect --server <name>` with several servers: its
// entries, list entry, cache and token file go, then a sync of the servers left
// prunes what it had installed.
func disconnectServer(dir, server string, dryRun bool) (code int, err error) {
	if !dryRun {
		release, err := lockClient(dir)
		if err != nil {
			return 2, err
		}
		defer release()
	}
	cfg, err := loadConfigForWrite(dir)
	if err != nil {
		return 2, err
	}
	wasFirst := server == cfg.ServerName
	if err := cfg.RemoveServer(server); err != nil {
		return 2, err
	}
	// The new first server's token file takes the unsuffixed name.
	var moved string
	if wasFirst {
		if moved, err = clientconfig.ReadServerToken(dir, cfg.ServerName); err != nil {
			return 2, err
		}
	}
	claudeDirs, _ := claudeConfigDirs(dir, cfg)
	// What to unbind is decided by the sync below, on what the servers answer
	// now: a cache is older than a KB moved since.
	for i := range cfg.Departed {
		cfg.Departed[i].Pending = true
	}
	if err := removeDepartedEntries(os.Stdout, cfg, cfg.Agents, dir, claudeDirs, dryRun); err != nil {
		return 2, err
	}
	if dryRun {
		fmt.Printf("[dry-run] would remove server %s from %s, with its token file and what it installed\n", escapeControl(server), clientconfig.Path(dir))
		return 0, nil
	}
	// The removed server's token goes before the save and the new first's one
	// moves after it: a failure leaves a token missing, never misplaced.
	if wasFirst {
		if err := clientconfig.RemoveToken(dir); err != nil {
			return 2, err
		}
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		return 2, err
	}
	if moved != "" {
		if err := clientconfig.WriteToken(dir, moved); err != nil {
			return 2, err
		}
		if err := clientconfig.RemoveServerToken(dir, cfg.ServerName); err != nil {
			return 2, err
		}
	}
	fmt.Printf("removed server %s\n", escapeControl(server))
	if len(cfg.Agents) == 0 {
		return 0, nil
	}
	if cfg, err = clientconfig.Load(dir); err != nil {
		return 2, err
	}
	synced, err := runSync(dir, cfg, syncOptions{Locked: true})
	if err != nil {
		return 1, fmt.Errorf("%w\n%s is removed; what it installed leaves at the next `cartographer sync`", err, escapeControl(server))
	}
	return syncRefusedExit(os.Stderr, synced), nil
}

// moveServerTokens moves the token file of a server that was renamed, or became
// the first, to the name it is read under now. A file already there stays.
func moveServerTokens(dir string, cfg *clientconfig.Config) error {
	names := cfg.ServerNames()
	move := func(from, to string) error {
		if from == to || !configurator.ValidServerName(cmp.Or(from, to)) {
			return nil
		}
		if _, err := os.Lstat(clientconfig.ServerTokenPath(dir, to)); err == nil {
			return nil
		}
		err := os.Rename(clientconfig.ServerTokenPath(dir, from), clientconfig.ServerTokenPath(dir, to))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, d := range cfg.Departed {
		if i := slices.Index(names, d.RenamedTo); i >= 0 {
			from, to := d.Name, d.RenamedTo
			if d.First {
				from = ""
			}
			if i == 0 {
				to = ""
			}
			if err := move(from, to); err != nil {
				return err
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	return move(names[0], "")
}
