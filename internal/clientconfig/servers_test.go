package clientconfig

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const twoServers = `# my machine
servers:
  # the team one
  - name: work
    url: https://work.example.com/mcp
    auth: true
    token: ${WORK_TOKEN} # from the shell
    my_note: keep
  - name: home
    url: https://home.example.com/mcp
    auth: true
    token: s3cr3t-literal
    allow_insecure_http: true
    ca_file: ~/ca.pem
`

func loadString(t *testing.T, body string) (string, *Config, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(dir)
	return dir, cfg, err
}

// AC-client-multi-server-1
func TestServers_LoadTwoEntries(t *testing.T) {
	_, cfg, err := loadString(t, twoServers)
	if err != nil {
		t.Fatal(err)
	}
	want := []Server{
		{URL: "https://work.example.com/mcp", Name: "work", Auth: true, Token: "${WORK_TOKEN}"},
		{URL: "https://home.example.com/mcp", Name: "home", Auth: true, Token: "s3cr3t-literal", AllowInsecureHTTP: true, CAFile: "~/ca.pem"},
	}
	if !slices.Equal(cfg.Servers, want) {
		t.Fatalf("Servers = %+v", cfg.Servers)
	}
	if cfg.ServerName != "work" || cfg.ServerURL != want[0].URL {
		t.Errorf("scalars do not mirror the first server: %q %q", cfg.ServerName, cfg.ServerURL)
	}
}

// AC-client-multi-server-1
func TestForServer_ViewMirrorsEntry(t *testing.T) {
	_, cfg, err := loadString(t, twoServers)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ServerNames(); !slices.Equal(got, []string{"work", "home"}) {
		t.Fatalf("ServerNames = %v", got)
	}
	for _, s := range cfg.Servers {
		v, err := cfg.ForServer(s.Name)
		if err != nil {
			t.Fatal(err)
		}
		got := Server{URL: v.ServerURL, Name: v.ServerName, Auth: v.Auth, Token: v.Token, AllowInsecureHTTP: v.AllowInsecureHTTP, CAFile: v.CAFilePath}
		if got != s {
			t.Errorf("view of %s = %+v", s.Name, got)
		}
	}
	if v, err := cfg.ForServer(""); err != nil || v.ServerName != "work" {
		t.Errorf("ForServer(\"\") = %v, %v", v, err)
	}
	if _, err := cfg.ForServer("nope"); err == nil {
		t.Error("an unknown server is no error")
	}
}

// AC-client-multi-server-2
func TestServers_DuplicateNameRefused(t *testing.T) {
	for body, want := range map[string]string{
		"servers:\n- {name: a, url: http://h1/mcp}\n- {name: a, url: http://h2/mcp}\n":  `"a"`,
		"servers:\n- {name: a, url: http://h1/mcp}\n- {name: b, url: http://h1/mcp/}\n": `"b"`,
		"servers:\n- {name: 'a/b', url: http://h1/mcp}\n":                               `"a/b"`,
		"servers:\n- {name: a, url: http://h1/mcp}\n- {url: http://h2/mcp}\n":           "servers[1]",
		"servers:\n- {name: a, url: ''}\n":                                              `"a"`,
		"servers:\n- http://h1/mcp\n":                                                   "servers[0] is not a mapping",
		"servers: []\n":                                                                 "at least one",
		"servers: http://h1/mcp\n":                                                      "must be a list",
	} {
		if _, _, err := loadString(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error = %v, want one naming %s", body, err, want)
		}
	}
}

// AC-client-multi-server-2
func TestServers_SoleEntryNameDefaults(t *testing.T) {
	dir, cfg, err := loadString(t, "servers:\n  - url: http://127.0.0.1:1/mcp\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerName != "cartographer" || cfg.Token != EnvRefToken(DefaultTokenEnv) {
		t.Fatalf("defaults = %q %q", cfg.ServerName, cfg.Token)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(Path(dir))
	for _, key := range []string{"name:", "token:", "auth:", "server:", "server.url"} {
		if strings.Contains(strings.SplitN(string(got), "\ndefaults:", 2)[0], "    "+key) || strings.Contains(string(got), "\nserver:") {
			t.Errorf("a defaulted key was written (%s):\n%s", key, got)
		}
	}
}

func TestServers_ConflictWithServerGroupRefused(t *testing.T) {
	list := "servers:\n- {name: a, url: http://h1/mcp}\n"
	for _, old := range []string{"server: {url: http://h2/mcp}\n", "server_name: b\n"} {
		if _, _, err := loadString(t, list+old); err == nil || !strings.Contains(err.Error(), "disagree") {
			t.Errorf("%q: error = %v", old, err)
		}
	}
	// The same content twice loads, but is never rewritten: nothing says which
	// of the two the person means to keep.
	body := list + "server: {url: http://h1/mcp, name: a}\n"
	dir, cfg, err := loadString(t, body)
	if err != nil {
		t.Fatalf("the same content twice: %v", err)
	}
	if err := Save(dir, cfg); err == nil {
		t.Error("Save folded server: beside servers:")
	}
	if got, _ := os.ReadFile(Path(dir)); string(got) != body {
		t.Errorf("the file changed:\n%s", got)
	}
}

func TestSave_ServersKeepsCommentsAndUnknownKeys(t *testing.T) {
	dir, cfg, err := loadString(t, twoServers)
	if err != nil {
		t.Fatal(err)
	}
	// What a command that knows one server changes is the first one's.
	cfg.ServerURL = "https://new.example.com/mcp"
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(Path(dir))
	for _, want := range []string{"# my machine", "# the team one", "# from the shell", "my_note: keep", "https://new.example.com/mcp", "s3cr3t-literal", "ca_file: ~/ca.pem"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("%q is gone:\n%s", want, got)
		}
	}
	if strings.Contains(string(got), "server:") {
		t.Errorf("a server: group, set or commented out, beside the list:\n%s", got)
	}
	again, err := Load(dir)
	if err != nil || len(again.Servers) != 2 || again.Servers[1] != cfg.Servers[1] {
		t.Fatalf("reload = %+v, %v", again, err)
	}
	if err := Save(dir, again); err != nil {
		t.Fatal(err)
	}
	if twice, _ := os.ReadFile(Path(dir)); string(twice) != string(got) {
		t.Errorf("a second save rewrote the file:\n%s", twice)
	}
	if _, _, err := RealignFile(dir, "0.0.0"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(Path(dir)); string(after) != string(got) {
		t.Errorf("the realignment rewrote the file:\n%s", after)
	}
}

func TestSave_SecondServerWritesTheList(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.Servers = []Server{{}, {Name: "home", URL: "http://127.0.0.1:2/mcp"}}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	again, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.ServerNames(); !slices.Equal(got, []string{"cartographer", "home"}) {
		t.Errorf("ServerNames = %v", got)
	}
}

func TestReport_ServersPaths(t *testing.T) {
	dir, _, err := loadString(t, twoServers+"#  - token: old-literal\n")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Report(dir, "v")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]ReportEntry{}
	for _, e := range r.Entries {
		by[e.Key] = e
	}
	if _, ok := by["server.url"]; ok {
		t.Error("server.url reported for a list")
	}
	if by["servers[].token"].Value != SecretSet || by["servers[].url"].Origin != "file" || r.ServerURL != "https://work.example.com/mcp" {
		t.Errorf("token = %+v, url = %+v, ServerURL = %q", by["servers[].token"], by["servers[].url"], r.ServerURL)
	}
	for _, secret := range []string{"s3cr3t-literal", "old-literal", "WORK_TOKEN}"} {
		if strings.Contains(r.YAML, secret) {
			t.Errorf("%s is in the reported file:\n%s", secret, r.YAML)
		}
	}
	// With no file the entry keys are listed at their defaults.
	template := Template()
	if template.ServerURL == "" || !slices.ContainsFunc(template.Entries, func(e ReportEntry) bool { return e.Key == "servers[].url" && e.Origin == "default" }) {
		t.Errorf("template = %q %+v", template.ServerURL, template.Entries)
	}
}

// AC-client-multi-server-5
func TestServers_SoleServerRoundTripIsStable(t *testing.T) {
	dir := t.TempDir()
	if err := Save(dir, Default()); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(Path(dir))
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(Path(dir))
	if string(after) != string(before) || !strings.Contains(string(after), "servers:") {
		t.Errorf("a one-server file changed or lost the list:\n%s", after)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != cfg.ServerName {
		t.Errorf("Servers = %+v", cfg.Servers)
	}
}

func TestForServer_LaterServerHasItsOwnTokenVariable(t *testing.T) {
	c := &Config{ServerName: "s1", ServerURL: "http://127.0.0.1:1/mcp", Token: "literal-one", Servers: []Server{
		{Name: "s1", Token: "literal-one"},
		{Name: "lit-two", Token: "literal-two"},
		{Name: "default", Token: EnvRefToken(DefaultTokenEnv)},
		{Name: "own", Token: "${OWN}"},
	}}
	for name, want := range map[string]string{
		"s1":      DefaultTokenEnv,
		"lit-two": DefaultTokenEnv + "_LIT_TWO",
		"default": DefaultTokenEnv + "_DEFAULT",
		"own":     "OWN",
	} {
		v, err := c.ForServer(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := v.TokenEnv(); got != want {
			t.Errorf("TokenEnv of %s = %q, want %q", name, got, want)
		}
	}
}

func TestServers_NamesSharingATokenVariableRefused(t *testing.T) {
	dir := t.TempDir()
	body := "servers:\n  - name: a-b\n    url: http://127.0.0.1:1/mcp\n  - name: A_B\n    url: http://127.0.0.1:2/mcp\n"
	if err := os.WriteFile(Path(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "A_B") {
		t.Errorf("Load = %v, want a refusal naming A_B", err)
	}
}

func TestKBOptions_SurviveACollisionStartingOrEnding(t *testing.T) {
	off := false
	opt := KBOption{Artifacts: &off, Access: KBAccessRead, Transversal: true}
	two := []Server{{Name: "s1"}, {Name: "s2"}}
	cache := serverState{KnownKBs: []string{"shared"}}
	// Written bare, asked under the qualified name; and the reverse.
	for _, c := range []struct {
		key, ask string
		caches   map[string]serverState
	}{
		{"shared", "s1/shared", map[string]serverState{"s1": cache, "s2": cache}},
		{"s1/shared", "shared", map[string]serverState{"s1": cache}},
	} {
		cfg := &Config{ServerName: "s1", Servers: two, merged: true, caches: c.caches, KBOptions: map[string]KBOption{c.key: opt}}
		if cfg.KBArtifacts(c.ask) || cfg.KBAccess(c.ask) != KBAccessRead || !cfg.KBTransversal(c.ask) {
			t.Errorf("option under %q is lost for %q", c.key, c.ask)
		}
		if got := cfg.ReadOnlyKBs(); !slices.Contains(got, c.ask) {
			t.Errorf("ReadOnlyKBs = %q, want %q in it", got, c.ask)
		}
	}
}

// AC-token-file-own-server-4
func TestPutServer_AServerPutBackUnderANewNameReadsItsOldFile(t *testing.T) {
	dir := t.TempDir()
	first := Server{Name: "s1", URL: "https://one.example.com/mcp"}
	second := Server{Name: "s2", URL: "https://two.example.com/mcp", Auth: true}
	cfg := &Config{Servers: []Server{first, second}, ServerName: first.Name, ServerURL: first.URL, Agents: []string{"claude"}}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := WriteServerToken(dir, "s2", "secret-two"); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers = cfg.Servers[:1]
	second.Name = "other"
	if err := cfg.PutServer(second); err != nil {
		t.Fatal(err)
	}
	view, err := cfg.ForServer("other")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := view.ReadTokenFile(dir); err != nil || got != "secret-two" {
		t.Errorf("token = %q, %v", got, err)
	}
}
