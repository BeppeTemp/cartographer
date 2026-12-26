package main

// Whose an MCP entry is, when a server is leaving, and how one is removed.

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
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
