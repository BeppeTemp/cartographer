package clientconfig

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/defaults"
	"gopkg.in/yaml.v3"
)

// Server is one server of the client file: an entry of servers:, or the server:
// group of a single-server file.
type Server struct {
	URL               string `yaml:"url"`
	Name              string `yaml:"name"`
	Auth              bool   `yaml:"auth"`
	Token             string `yaml:"token"`
	AllowInsecureHTTP bool   `yaml:"allow_insecure_http,omitempty"`
	CAFile            string `yaml:"ca_file,omitempty"`
}

const defaultServerName = "cartographer"

// PublicURL is raw without userinfo, query and fragment: what is stored beside
// the client file and printed about a server of the list.
func PublicURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User, u.RawQuery, u.Fragment, u.ForceQuery = nil, "", "", false
	return u.String()
}

// sameURL says whether two urls name one server.
func sameURL(a, b string) bool {
	return a != "" && b != "" && strings.TrimRight(PublicURL(a), "/") == strings.TrimRight(PublicURL(b), "/")
}

// entries is the servers of c, with the scalar fields, which a command may have
// changed, written over the one c is the view of.
func (c *Config) entries() []Server {
	out := slices.Clone(c.Servers)
	if len(out) == 0 {
		out = []Server{{}}
	}
	out[c.view] = Server{URL: c.ServerURL, Name: c.ServerName, Auth: c.Auth, Token: c.Token,
		AllowInsecureHTTP: c.AllowInsecureHTTP, CAFile: c.CAFilePath}
	return out
}

// ServerNames are the names of the servers, in file order.
func (c *Config) ServerNames() []string {
	var names []string
	for _, s := range c.entries() {
		names = append(names, s.Name)
	}
	return names
}

// ForServer is a copy of c whose scalar server fields are those of the server
// called name; "" is the first. Its cache fields are that server's too. The
// copy shares c's maps.
func (c *Config) ForServer(name string) (*Config, error) {
	all := c.entries()
	i := 0
	if name != "" {
		i = slices.IndexFunc(all, func(s Server) bool { return s.Name == name })
	}
	if i < 0 {
		return nil, fmt.Errorf("clientconfig: no server named %q (the servers are %s)", name, strings.Join(c.ServerNames(), ", "))
	}
	v, s := *c, all[i]
	v.Servers, v.view, v.loadDefaulted = all, i, maps.Clone(c.loadDefaulted)
	v.ServerURL, v.ServerName, v.Auth, v.Token = s.URL, s.Name, s.Auth, s.Token
	v.AllowInsecureHTTP, v.CAFilePath = s.AllowInsecureHTTP, s.CAFile
	v.caches, v.merged = c.serverCaches(), false
	v.setCache(v.caches[s.Name])
	return &v, nil
}

// PutServer sets the entry called s.Name to s, appending it when none has that
// name, and refuses a list that Load would not take back. Nothing is changed on
// an error. c is the view of the first server.
func (c *Config) PutServer(s Server) error {
	all := c.entries()
	i := slices.IndexFunc(all, func(e Server) bool { return e.Name == s.Name })
	appended := i < 0
	if appended {
		i, all = len(all), append(all, s)
	}
	all[i] = s
	var doc yaml.Node
	if err := doc.Encode(yamlConfig{Servers: all}); err != nil {
		return fmt.Errorf("clientconfig: encode servers: %w", err)
	}
	checked, err := readServers(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{&doc}}, all, all[0])
	if err != nil {
		return err
	}
	c.Servers = checked
	if appended {
		c.added = s.Name
	}
	f := checked[c.view]
	c.ServerURL, c.ServerName, c.Auth, c.Token = f.URL, f.Name, f.Auth, f.Token
	c.AllowInsecureHTTP, c.CAFilePath = f.AllowInsecureHTTP, f.CAFile
	return nil
}

// RemoveServer drops the entry called name and records it as departed. A new
// first server keeps reading its own variable: DefaultTokenEnv was the removed
// one's. c is the view of the first server.
func (c *Config) RemoveServer(name string) error {
	all := c.entries()
	i := slices.IndexFunc(all, func(e Server) bool { return e.Name == name })
	if i < 0 || len(all) < 2 {
		return fmt.Errorf("clientconfig: cannot remove server %q (the servers are %s)", name, strings.Join(c.ServerNames(), ", "))
	}
	c.QualifyApprovals() // while the cache of name is still there
	caches := c.serverCaches()
	gone := DepartedServer{Name: name, URL: PublicURL(all[i].URL), KBs: caches[name].KnownKBs, First: i == 0}
	if i == 0 {
		next, err := c.ForServer(all[1].Name)
		if err != nil {
			return err
		}
		if next.Auth && next.LiteralToken() == "" && next.TokenEnv() != "" {
			all[1].Token = EnvRefToken(next.TokenEnv())
		}
	}
	all = slices.Delete(all, i, i+1)
	delete(caches, name)
	f := all[0]
	c.Servers, c.caches, c.view = all, caches, 0
	c.ServerURL, c.ServerName, c.Auth, c.Token = f.URL, f.Name, f.Auth, f.Token
	c.AllowInsecureHTTP, c.CAFilePath = f.AllowInsecureHTTP, f.CAFile
	c.setCache(caches[f.Name])
	c.Assigned("server.url", "server.name", "server.token")
	c.Departed = append(c.Departed, gone)
	return nil
}

// RestoreFile puts data, the bytes a command read before saving, back as the
// client file of dir.
func RestoreFile(dir string, data []byte) error { return writeAtomic(dir, FileName, data) }

// ListsSeveralServers reports a client file in dir with two servers or more,
// without loading it: a Load says what is wrong with the state, once is enough.
func ListsSeveralServers(dir string) bool {
	var f struct {
		Servers []any `yaml:"servers"`
	}
	data, err := os.ReadFile(Path(dir))
	return err == nil && yaml.Unmarshal(data, &f) == nil && len(f.Servers) > 1
}

// TokenServer is the server argument of the token file functions for the server
// c is the view of: "" for the first.
func (c *Config) TokenServer() string {
	if c.view == 0 {
		return ""
	}
	return c.ServerName
}

// holdsLiteralToken reports whether any server's token is written in the file.
func (c *Config) holdsLiteralToken() bool {
	return slices.ContainsFunc(c.entries(), func(s Server) bool { return (&Config{Token: s.Token}).LiteralToken() != "" })
}

// checkServerList refuses a servers: that is not a list of mappings, before the
// decoder does with an error that names no entry.
func checkServerList(doc *yaml.Node) error {
	list := lookup(doc, "servers")
	if list == nil {
		return nil
	}
	if list.Kind != yaml.SequenceNode || len(list.Content) == 0 {
		return fmt.Errorf("servers: must be a list with at least one entry")
	}
	for i, item := range list.Content {
		if item.Kind == yaml.AliasNode {
			item = item.Alias
		}
		if item.Kind != yaml.MappingNode {
			return fmt.Errorf("servers[%d] is not a mapping", i)
		}
	}
	return nil
}

// readServers validates the servers: list of doc and applies the defaults. old
// is the server: group (or the flat keys): beside the list it must say what the
// first entry says.
func readServers(doc *yaml.Node, list []Server, old Server) ([]Server, error) {
	out := slices.Clone(list)
	names, urls, vars := map[string]bool{}, map[string]bool{}, map[string]bool{}
	items := lookup(doc, "servers").Content
	for i := range out {
		s := &out[i]
		if s.URL == "" && len(out) == 1 && lookup(items[i], "url") == nil {
			s.URL = defaultServerURL()
		}
		if s.URL == "" {
			return nil, fmt.Errorf("servers[%d] %q has no url", i, s.Name)
		}
		s.URL = defaults.MigrateLegacyMCPURL(s.URL)
		if s.Name == "" {
			if len(out) > 1 {
				return nil, fmt.Errorf("servers[%d] (url %s) has no name: with two or more servers each needs one", i, s.URL)
			}
			s.Name = defaultServerName
		}
		if !configurator.ValidServerName(s.Name) {
			return nil, fmt.Errorf("servers[%d]: name %q is not valid: only letters, digits, - and _", i, s.Name)
		}
		if names[s.Name] {
			return nil, fmt.Errorf("servers[%d]: the name %q is already used by another entry", i, s.Name)
		}
		if vars[envSuffix(s.Name)] {
			return nil, fmt.Errorf("servers[%d]: the name %q differs from another only in case or in - and _, so they would share a token variable", i, s.Name)
		}
		vars[envSuffix(s.Name)] = true
		u := strings.TrimRight(s.URL, "/")
		if urls[u] {
			return nil, fmt.Errorf("servers[%d] %q: its url is already listed by another entry", i, s.Name)
		}
		names[s.Name], urls[u] = true, true
		if lookup(items[i], "token") == nil {
			s.Token = EnvRefToken(DefaultTokenEnv)
		}
	}
	first := out[0]
	for _, k := range []struct {
		key, flat string
		same      bool
	}{
		{"url", "server_url", defaults.MigrateLegacyMCPURL(old.URL) == first.URL},
		{"name", "server_name", old.Name == first.Name},
		{"auth", "auth", old.Auth == first.Auth},
		{"token", "token", old.Token == first.Token},
		{"allow_insecure_http", "allow_insecure_http", old.AllowInsecureHTTP == first.AllowInsecureHTTP},
		{"ca_file", "", old.CAFile == first.CAFile},
	} {
		if !k.same && (lookup(doc, "server."+k.key) != nil || (k.flat != "" && lookup(doc, k.flat) != nil)) {
			return nil, fmt.Errorf("servers: and the single-server keys disagree on %s: keep servers: and remove the other", k.key)
		}
	}
	return out, nil
}

// mergeServers writes want into the servers: sequence seq, entry by entry, so
// that comments and unknown keys stay with their server. An entry is matched by
// name, else by url, else by position. A key an entry does not carry is not
// added to hold its default.
func mergeServers(doc, seq *yaml.Node, want []Server) error {
	old := seq.Content
	items := make([]*yaml.Node, len(want))
	used := map[*yaml.Node]bool{}
	value := func(item *yaml.Node, key string) string {
		if n := lookup(item, key); n != nil {
			return strings.TrimRight(n.Value, "/")
		}
		return ""
	}
	for _, match := range []func(i int, item *yaml.Node) bool{
		func(i int, item *yaml.Node) bool { return value(item, "name") == want[i].Name },
		func(i int, item *yaml.Node) bool { return value(item, "url") == strings.TrimRight(want[i].URL, "/") },
		func(i int, item *yaml.Node) bool { return i < len(old) && item == old[i] },
	} {
		for i := range want {
			for _, item := range old {
				if items[i] == nil && !used[item] && item.Kind == yaml.MappingNode && match(i, item) {
					items[i], used[item] = item, true
				}
			}
		}
	}
	for i, s := range want {
		item, fresh := items[i], items[i] == nil
		if fresh {
			item = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			items[i] = item
		}
		var typed yaml.Node
		if err := typed.Encode(s); err != nil {
			return fmt.Errorf("clientconfig: encode server: %w", err)
		}
		isDefault := map[string]bool{
			"name":  len(want) == 1 && s.Name == defaultServerName,
			"auth":  !s.Auth,
			"token": s.Token == EnvRefToken(DefaultTokenEnv),
		}
		for _, key := range []string{"url", "name", "auth", "token", "allow_insecure_http", "ca_file"} {
			j, t := pairIndex(item, key), pairIndex(&typed, key)
			switch {
			case j >= 0 && t >= 0:
				mergeNode(item.Content[j+1], typed.Content[t+1])
			case j >= 0:
				// Left out of the encoding: empty. An explicit empty line stays.
				if v := item.Content[j+1].Value; v != "" && v != "false" {
					removePair(doc, item, j)
				}
			case t >= 0 && (fresh || !isDefault[key]) && typed.Content[t+1].Value != "":
				item.Content = append(item.Content, scalarKey(key), typed.Content[t+1])
			}
		}
	}
	seq.Kind, seq.Tag, seq.Content = yaml.SequenceNode, "!!seq", items
	return nil
}
