package clientconfig

import (
	"os"
	"slices"
	"testing"
	"time"
)

const twinRemote = "https://git.example.com/r"

// twinSetting is one setting keyed by a KB's name: set stores it under key, on
// gives whether it applies to name.
type twinSetting struct {
	name string
	set  func(c *Config, key string)
	on   func(c *Config, name string) bool
}

func twinSettings() []twinSetting {
	option := func(o KBOption) func(*Config, string) {
		return func(c *Config, key string) {
			if c.KBOptions == nil {
				c.KBOptions = map[string]KBOption{}
			}
			c.KBOptions[key] = o
		}
	}
	off := false
	listed := func(of func(*Config, string) []string, name string, c *Config) bool {
		return slices.Contains(of(c, "claude"), c.RunName(name))
	}
	return []twinSetting{
		{"artifacts", option(KBOption{Artifacts: &off}), func(c *Config, n string) bool { return !c.KBArtifacts(n) }},
		{"access", option(KBOption{Access: KBAccessRead}), func(c *Config, n string) bool { return c.KBAccess(n) == KBAccessRead }},
		{"transversal", option(KBOption{Transversal: true}), func(c *Config, n string) bool {
			return c.KBTransversal(n) && listed((*Config).DeclaredTransversalKBs, n, c)
		}},
		{"trade", option(KBOption{Trade: true}), func(c *Config, n string) bool {
			return c.KBTrade(n) && listed((*Config).DeclaredTradeKBs, n, c)
		}},
		{"identity", func(c *Config, key string) { c.Identities = map[string]string{key: "Work <user@example.com>"} },
			func(c *Config, n string) bool { got, _, _ := c.Identity(n); return got == "Work <user@example.com>" }},
		{"signing keys", func(c *Config, key string) { c.SigningKeys = map[string][]string{key: {"pin"}} },
			func(c *Config, n string) bool { return len(c.PinsFor()[c.RunName(n)]) == 1 }},
	}
}

func twinConfig(servers ...string) *Config {
	c := &Config{ServerName: servers[0], ServerURL: "https://" + servers[0] + ".example.com/mcp",
		Scopes: map[string]string{"claude": ScopeWorkspace}}
	for _, s := range servers {
		c.Servers = append(c.Servers, Server{Name: s, URL: "https://" + s + ".example.com/mcp"})
	}
	return c
}

// With one server listed, <server>/<kb> and <kb> are one KB for every setting.
func TestOneServer_EverySettingFollowsBothSpellings(t *testing.T) {
	for _, s := range twinSettings() {
		for _, key := range []string{"b/shared", "shared"} {
			c := twinConfig("b")
			c.KnownKBs = []string{"shared"}
			s.set(c, key)
			for _, name := range []string{"shared", "b/shared"} {
				if !s.on(c, name) {
					t.Errorf("%s stored under %s does not apply to %s", s.name, key, name)
				}
			}
		}
	}
}

// One server to two: a bare entry keeps protecting both KBs of its name.
func TestSecondServer_ABareSettingProtectsBoth(t *testing.T) {
	for _, s := range twinSettings() {
		c := twinConfig("b", "a")
		c.serves = map[string][]string{"a": {"shared"}, "b": {"shared"}}
		c.KnownKBs, c.merged = []string{"b/shared", "a/shared"}, true
		s.set(c, "shared")
		for _, name := range []string{"a/shared", "b/shared"} {
			if !s.on(c, name) {
				t.Errorf("%s stored under shared does not apply to %s", s.name, name)
			}
		}
	}
}

// Both spellings written with one server: the stricter value wins.
func TestOneServer_TheStricterValueWins(t *testing.T) {
	on, off := true, false
	for _, keys := range [][2]string{{"shared", "b/shared"}, {"b/shared", "shared"}} {
		c := twinConfig("b")
		c.KBOptions = map[string]KBOption{
			keys[0]: {Access: KBAccessRead, Artifacts: &off, TransversalOff: true},
			keys[1]: {Access: KBAccessWrite, Artifacts: &on, Transversal: true},
		}
		if c.KBAccess("shared") != KBAccessRead || c.KBArtifacts("shared") || c.KBTransversal("shared") {
			t.Errorf("%s is the strict one: access %s, artifacts %t, transversal %t", keys[0],
				c.KBAccess("shared"), c.KBArtifacts("shared"), c.KBTransversal("shared"))
		}
	}
}

// Bindings, consent, approvals and a pin added later, under either spelling.
func TestOneServer_BindingsConsentApprovalsAndPins(t *testing.T) {
	ws := t.TempDir()
	c := twinConfig("b")
	c.Clients = map[string]ClientBinding{"claude": {KBs: []string{"b/shared", "shared"}, KBsSet: true}}
	if got, _ := c.BoundKBs("claude"); !slices.Equal(got, []string{"shared"}) {
		t.Errorf("bound = %v", got)
	}
	if err := c.Unbind("claude", "shared"); err != nil || len(c.Clients["claude"].KBs) != 0 {
		t.Errorf("unbind left %v (%v)", c.Clients["claude"].KBs, err)
	}
	c.consent = []DerivedConsent{{KB: "b/shared", Path: ws, Remote: twinRemote}}
	if !c.consented("shared", ws, twinRemote) {
		t.Error("the consent given to b/shared is lost")
	}
	for _, stored := range []string{"b/shared", "shared"} {
		c.MCPApprovals = map[string]map[string]MCPApproval{stored: {"srv": {ContentHash: "h", ApprovedAt: time.Now()}}}
		for _, name := range []string{"shared", "b/shared"} {
			if _, _, ok := c.ApprovalFor(name, "srv"); !ok || c.ApprovedMCPHashes()["kb:"+name+"\x00srv"] != "h" {
				t.Errorf("the approval under %s does not reach %s", stored, name)
			}
		}
	}
	const key = "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c"
	c.SigningKeys = map[string][]string{"b/shared": {"old"}}
	if err := c.AddSigningKey("shared", key); err != nil {
		t.Fatal(err)
	}
	if got := c.PinsFor()["shared"]; len(got) != 2 {
		t.Errorf("a new pin hid the old one: %v", got)
	}
}

// A hand rename not synced yet is the same server; another one taking the name
// over is not.
func TestMoved_ARenamedServerIsTheSameOne(t *testing.T) {
	c := twinConfig("prod", "b")
	c.BoundAt = map[string]string{"notes": "good"}
	c.Departed = []DepartedServer{{Name: "good", RenamedTo: "prod"}}
	if err := c.Moved("notes", map[string][]string{"prod": {"notes"}}); err != nil {
		t.Error(err)
	}
	if c.Moved("notes", map[string][]string{"b": {"notes"}}) == nil {
		t.Error("b took the name and nothing says so")
	}
}

// A new first server is not sent a token that may be another one's.
func TestLoad_ATokenOfAnotherServerRefuses(t *testing.T) {
	const good, evil = "  - {name: good, url: \"https://good.example.com/mcp\"", "  - {name: evil, url: \"https://evil.example.com/mcp\", auth: true}\n"
	for name, c := range map[string]struct {
		auth, env, file bool
		below           bool
	}{
		"unknown new first, variable":        {auth: true, env: true},
		"state names no server, variable":    {env: true},
		"state names no server, token file":  {file: true},
		"state names no server, added below": {file: true, below: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv(DefaultTokenEnv, "")
			write := func(list string) {
				if err := os.WriteFile(Path(dir), []byte("servers:\n"+list), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			first := good + ", auth: false}\n"
			if c.auth {
				first = good + ", auth: true}\n"
			}
			write(first)
			cfg, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			cfg.KnownKBs = []string{"kb-a"}
			if err := Save(dir, cfg); err != nil {
				t.Fatal(err)
			}
			if c.env {
				t.Setenv(DefaultTokenEnv, "secret")
			}
			if c.file {
				if err := os.WriteFile(TokenPath(dir), []byte("secret\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.below {
				write(first + evil)
			} else {
				write(evil + first)
			}
			if _, err := Load(dir); err == nil {
				t.Error("loaded: the token would leave for another server")
			}
		})
	}
}

// What a sync derived as <server>/<kb> is <kb>'s once the other server left, and
// an explicit false beside the other spelling is kept.
func TestLoad_OneServerReadsWhatTwoWrote(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte("servers:\n  - {name: b, url: \"https://b.example.com/mcp\"}\n"+
		"knowledge_bases:\n  shared: {transversal: true}\n  b/shared: {transversal: false}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveDerived(dir, DerivedState{Lineage: map[string]DerivedLineage{"b/shared": {Closure: []string{"base"}}}}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Lineage("shared").Closure; !slices.Equal(got, []string{"base"}) {
		t.Errorf("lineage of shared = %v", got)
	}
	if cfg.KBTransversal("shared") {
		t.Error("the explicit transversal: false of b/shared is lost")
	}
}

// AC-no-lost-data-4: a sole server renamed by hand. The state file keeps the
// sole server's name and url while it is sent a token, so the old name is a
// departed server like any other's, with the top-level cache's KBs and the new
// name as its RenamedTo: its entries are removed by the next sync or
// disconnect instead of being left live in the client.
func TestLoad_ARenamedSoleServerDeparts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DefaultTokenEnv, "")
	const url = "https://wiki.example.com/mcp"
	write := func(name string) {
		if err := os.WriteFile(Path(dir), []byte("servers:\n  - {name: "+name+", url: \""+url+"\", auth: true}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("wiki")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Departed) != 0 {
		t.Fatalf("Departed = %v, want none while the sole server is listed", cfg.Departed)
	}
	cfg.KnownKBs = []string{"kb-a"}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	write("wiki2")
	cfg, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Departed) != 1 {
		t.Fatalf("Departed = %v, want the sole server that left the list", cfg.Departed)
	}
	if d := cfg.Departed[0]; d.Name != "wiki" || d.RenamedTo != "wiki2" || !d.First || !slices.Equal(d.KBs, []string{"kb-a"}) {
		t.Errorf("Departed[0] = %+v, want {Name: wiki, RenamedTo: wiki2, First: true, KBs: [kb-a]}", d)
	}
}

// The converse of the rename: a sole server replaced by hand, another name and
// another url, is not the old one under a new name and does not depart. Were it
// added, a disconnect would keep and store it as a departed first whose url is
// another's, and the next load would refuse the list (checkFirstServer): the
// config would no longer load.
func TestLoad_AReplacedSoleServerDoesNotDepart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DefaultTokenEnv, "")
	const oldURL = "https://wiki.example.com/mcp"
	const newURL = "https://work.example.com/mcp"
	write := func(name, url string) {
		if err := os.WriteFile(Path(dir), []byte("servers:\n  - {name: "+name+", url: \""+url+"\", auth: true}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("wiki", oldURL)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"kb-a"}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	write("work", newURL)
	cfg, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Departed) != 0 {
		t.Fatalf("Departed = %v, want none: the replaced server is not the old one renamed", cfg.Departed)
	}
	// What disconnect does before it removes: every departed server is marked,
	// and the save stores them. The config still loads after it.
	for i := range cfg.Departed {
		cfg.Departed[i].Pending = true
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err != nil {
		t.Fatalf("the config no longer loads after a disconnect: %v", err)
	}
}

// AC-no-lost-data-4: a sole server not sent a token, renamed by hand, departs
// as no First: nothing of it is in the token file or the variable for a new
// first to take by mistake. A server sent a token taking the list over is not
// refused over the renamed one (checkFirstServer): the config keeps loading.
func TestLoad_ARenamedSoleServerWithoutAuthIsNoFirst(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DefaultTokenEnv, "")
	const url = "https://wiki.example.com/mcp"
	const otherURL = "https://work.example.com/mcp"
	write := func(list string) {
		if err := os.WriteFile(Path(dir), []byte("servers:\n"+list), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("  - {name: wiki, url: \"" + url + "\", auth: false}\n")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = []string{"kb-a"}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	write("  - {name: wiki2, url: \"" + url + "\", auth: false}\n")
	cfg, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Departed) != 1 {
		t.Fatalf("Departed = %v, want the sole server that left the list", cfg.Departed)
	}
	if d := cfg.Departed[0]; d.Name != "wiki" || d.First {
		t.Errorf("Departed[0] = %+v, want the renamed sole server and no First", d)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	write("  - {name: work, url: \"" + otherURL + "\", auth: true}\n" +
		"  - {name: wiki2, url: \"" + url + "\", auth: false}\n")
	if _, err := Load(dir); err != nil {
		t.Fatalf("the config no longer loads: %v", err)
	}
}
