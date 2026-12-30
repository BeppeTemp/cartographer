package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func loadAuthYAML(t *testing.T, body string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestLoadRefusesUnknownAuthKey(t *testing.T) {
	cases := map[string]struct{ yaml, key string }{
		"scope for scopes": {"auth:\n  tokens:\n    - {token: abc, scope: [\"kb:docs:r\"]}\n", "scope"},
		"role for roles":   {"auth:\n  tokens:\n    - {token: abc, role: reader}\n", "role"},
		"map for maps":     {"auth:\n  roles:\n    - name: r\n      rules:\n        - {kb: docs, access: r, map: [infra]}\n", "map"},
		"auth level":       {"auth:\n  mod: \"on\"\n", "mod"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadAuthYAML(t, c.yaml)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), `"`+c.key+`"`) || !strings.Contains(err.Error(), "line") {
				t.Errorf("error should name the key %q and its line: %v", c.key, err)
			}
		})
	}
}

func TestLoadAcceptsKnownAuthKeys(t *testing.T) {
	cfg, err := loadAuthYAML(t, `auth:
  mode: "on"
  roles:
    - name: r
      rules:
        - {kb: docs, access: r, maps: [infra], types: [Runbook]}
        - {kb: docs, access: r, journals: [j]}
  tokens:
    - plain
    - {token: abc, id: ci, scopes: ["kb:docs:r"], roles: [r]}
`)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Auth.Tokens) != 2 || len(cfg.Auth.Roles) != 1 {
		t.Errorf("tokens=%d roles=%d", len(cfg.Auth.Tokens), len(cfg.Auth.Roles))
	}
}

func TestUnknownKeyOutsideAuthStaysLenient(t *testing.T) {
	if _, err := loadAuthYAML(t, "retired_key: 1\n"); err != nil {
		t.Fatalf("a key outside auth must not stop the load: %v", err)
	}
}

func TestAuthKeysThroughMergeKeys(t *testing.T) {
	for name, y := range map[string]string{
		"sequence merge": "x: &a {scope: [\"kb:a:r\"]}\nauth:\n  tokens:\n    - {<<: [*a], token: t1}\n",
		"single merge":   "x: &a {scope: [\"kb:a:r\"]}\nauth:\n  tokens:\n    - {<<: *a, token: t1}\n",
		"root merge":     "base: &b\n  auth:\n    tokens:\n      - {token: t1, scope: [\"kb:a:r\"]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			// the root-merge case needs the merge at the root
			if name == "root merge" {
				y = "base: &b\n  auth:\n    tokens:\n      - {token: t1, scope: [\"kb:a:r\"]}\n<<: *b\n"
			}
			_, err := loadAuthYAML(t, y)
			if err == nil || !strings.Contains(err.Error(), `"scope"`) {
				t.Fatalf("want an error naming scope, got %v", err)
			}
		})
	}
}

func TestMisspelledTopLevelSectionIsRefused(t *testing.T) {
	for _, y := range []string{
		"Auth:\n  tokens: [abc]\n",
		"tokens: [abc]\n",
		"roles: []\n",
	} {
		if _, err := loadAuthYAML(t, y); err == nil {
			t.Errorf("%q: expected an error", y)
		}
	}
}

func TestEmptyScopeListIsNotAdmin(t *testing.T) {
	for name, y := range map[string]string{
		"empty list": "auth:\n  tokens:\n    - {token: abc, scopes: []}\n",
		"null":       "auth:\n  tokens:\n    - {token: abc, scopes: }\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadAuthYAML(t, y)
			if err == nil {
				err = ValidateAuth(cfg.Auth)
			}
			if err == nil {
				t.Fatal("expected an error")
			}
		})
	}
	// The admin token stays expressible: no scopes, no roles at all.
	cfg, err := loadAuthYAML(t, "auth:\n  tokens:\n    - abc\n    - {token: def}\n    - {token: ghi, scopes: [], roles: []}\n")
	if err == nil {
		err = ValidateAuth(cfg.Auth)
	}
	if err == nil || !strings.Contains(err.Error(), "empty scope or role list") {
		t.Fatalf("explicit empty lists must be refused, got %v", err)
	}
	cfg, err = loadAuthYAML(t, "auth:\n  tokens:\n    - abc\n    - {token: def}\n")
	if err != nil || ValidateAuth(cfg.Auth) != nil {
		t.Fatalf("admin tokens must load: %v", err)
	}
}

func TestEnvTokenEmptyScopesAndSpaces(t *testing.T) {
	for _, v := range []string{"tok|", "tok|;", "tok| ; "} {
		specs := parseTokenSpecs(v)
		if len(specs) != 1 || ValidateAuth(AuthConfig{Tokens: specs}) == nil {
			t.Errorf("%q: want one token refused by ValidateAuth, got %+v", v, specs)
		}
	}
	specs := parseTokenSpecs("tok| kb:a:r ; kb:b:rw, adm")
	if len(specs) != 2 || len(specs[0].Scopes) != 2 || specs[0].Scopes[0] != "kb:a:r" || specs[0].Scopes[1] != "kb:b:rw" {
		t.Fatalf("spaces around scopes must be trimmed: %+v", specs)
	}
	if specs[1].Token != "adm" || len(specs[1].Scopes) != 0 || specs[1].ScopesDeclared {
		t.Errorf("bare token is the admin form: %+v", specs[1])
	}
	if err := ValidateAuth(AuthConfig{Tokens: specs}); err != nil {
		t.Error(err)
	}
}

func TestEmptyRoleListAndMergedEmptyListsAreNotAdmin(t *testing.T) {
	for name, y := range map[string]string{
		"empty roles":         "auth:\n  tokens:\n    - {token: t, roles: []}\n",
		"merged empty scopes": "x: &a {scopes: []}\nauth:\n  tokens:\n    - {<<: *a, token: t1}\n",
		"merged empty roles":  "x: &a {roles: []}\nauth:\n  tokens:\n    - {<<: [*a], token: t1}\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadAuthYAML(t, y)
			if err == nil {
				err = ValidateAuth(cfg.Auth)
			}
			if err == nil || !strings.Contains(err.Error(), "empty scope or role list") {
				t.Fatalf("want the empty list refused, got %v", err)
			}
		})
	}
}

func TestLoadRefusesEmptyRoleSelectors(t *testing.T) {
	for _, key := range []string{"maps", "journals", "types"} {
		for name, val := range map[string]string{"empty list": " []", "bare key": ""} {
			body := "auth:\n  roles:\n    - name: r\n      rules:\n        - kb: kb-a\n          access: r\n          " + key + ":" + val + "\n"
			_, err := loadAuthYAML(t, body)
			if err == nil {
				t.Errorf("%s as %s: want an error", key, name)
				continue
			}
			for _, want := range []string{`"r"`, "rule 0", key} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s as %s: error %q lacks %q", key, name, err, want)
				}
			}
		}
	}
	// Omitted keys still mean "all"; a non-empty list is fine.
	ok := "auth:\n  roles:\n    - name: r\n      rules:\n        - kb: kb-a\n          access: r\n        - kb: kb-b\n          access: rw\n          maps: [infra]\n"
	if _, err := loadAuthYAML(t, ok); err != nil {
		t.Fatalf("omitted selectors must load: %v", err)
	}
}

// AC-draft-only-token-1: another value of writes is refused naming the role
// and the rule index.
func TestLoadRefusesUnknownWritesValue(t *testing.T) {
	body := "auth:\n  roles:\n    - name: r\n      rules:\n        - kb: kb-a\n          access: rw\n          writes: some\n"
	_, err := loadAuthYAML(t, body)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{`"r"`, "rule 0", "writes"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if _, err := loadAuthYAML(t, strings.Replace(body, "some", "drafts", 1)); err != nil {
		t.Fatalf("writes: drafts must load: %v", err)
	}
}

func TestLoadRefusesMisspelledAuthSection(t *testing.T) {
	for _, key := range []string{"auht", "authentication", "auth_tokens", "token", "Auth", "authz", "auths", "aut"} {
		_, err := loadAuthYAML(t, key+":\n  mode: on\n")
		if err == nil || !strings.Contains(err.Error(), `did you mean "auth"`) {
			t.Errorf("top-level %q: want a did-you-mean error, got %v", key, err)
		}
	}
	for _, key := range []string{"retired_key", "audit_extra", "web_ui"} {
		if _, err := loadAuthYAML(t, key+": 1\n"); err != nil {
			t.Errorf("top-level %q must stay lenient: %v", key, err)
		}
	}
}

// tokenFileLine matches a token_file key of a documented example, up to its value.
var tokenFileLine = regexp.MustCompile(`(token_file:\s*)/\S+`)

func TestShippedAuthExamplesLoad(t *testing.T) {
	t.Setenv("CARTOGRAPHER_TOKEN", "example-token")
	if _, err := Load(filepath.Join("..", "..", "config.example.yaml")); err != nil {
		t.Fatalf("config.example.yaml: %v", err)
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "deployment.md"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, blk := range strings.Split(string(doc), "```yaml\n")[1:] {
		body, _, _ := strings.Cut(blk, "```")
		if !strings.Contains(body, "\nauth:") && !strings.HasPrefix(body, "auth:") {
			continue
		}
		n++
		body = strings.NewReplacer("[...]", "[]").Replace(body)
		// The documented token_file is a POSIX path (/etc/...), which is not
		// absolute on Windows, where the validator rightly refuses it, and the
		// file must exist to load. The example is loaded with each value replaced
		// by a token file of the temp dir; single quotes keep the backslashes of a
		// Windows path literal in YAML.
		body = tokenFileLine.ReplaceAllStringFunc(body, func(m string) string {
			f := filepath.Join(t.TempDir(), "example.auth-token")
			if err := os.WriteFile(f, []byte("example-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return tokenFileLine.ReplaceAllString(m, "${1}'"+f+"'")
		})
		if _, err := loadAuthYAML(t, body); err != nil {
			t.Errorf("docs/deployment.md auth example %d does not load: %v\n%s", n, err, body)
		}
	}
	if n == 0 {
		t.Fatal("no auth example found in docs/deployment.md")
	}
}

func TestRuleArtifactsKey(t *testing.T) {
	role := func(rule string) string {
		return "auth:\n  roles:\n    - name: w\n      rules:\n        - " + rule + "\n  tokens:\n    - {token: abc, roles: [w]}\n"
	}
	for rule, ok := range map[string]bool{
		"{kb: kb-a, access: rw, artifacts: r}":                true,
		"{kb: kb-a, access: rw, artifacts: rw}":               true,
		"{kb: kb-a, access: rw}":                              true,
		"{kb: kb-a, access: r, artifacts: r}":                 true,
		"{kb: kb-a, access: rw, maps: [m], artifacts: r}":     true,
		"{kb: kb-a, access: rw, secrets: none}":               true,
		"{kb: kb-a, access: r, secrets: none}":                true,
		"{kb: kb-a, access: rw, artifacts: r, secrets: none}": true,
		"{kb: kb-a, access: rw, secrets: r}":                  false,
		"{kb: kb-a, access: rw, secrets: rw}":                 false,
		"{kb: kb-a, access: r, artifacts: rw}":                false,
		"{kb: kb-a, access: rw, artifacts: write}":            false,
		"{kb: kb-a, access: rw, artefacts: r}":                false,
	} {
		cfg, err := loadAuthYAML(t, role(rule))
		if err == nil {
			err = ValidateAuth(cfg.Auth)
		}
		if (err == nil) != ok {
			t.Errorf("%s: err = %v, want ok=%v", rule, err, ok)
		}
	}
}

func TestLoadAcceptsTokenKindKeys(t *testing.T) {
	cfg, err := loadAuthYAML(t, "auth:\n  tokens:\n    - {token: abc, id: s1, kind: surveyor, expires_at: \"2999-01-01T00:00:00Z\", scopes: [\"kb:docs:rw\"]}\n")
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Auth.Tokens[0]
	if got.Kind != "surveyor" || got.ExpiresAt != "2999-01-01T00:00:00Z" {
		t.Errorf("kind/expiry not decoded: %+v", got)
	}
	if _, err := loadAuthYAML(t, "auth:\n  tokens:\n    - {token: abc, expire: \"2999-01-01T00:00:00Z\"}\n"); err == nil {
		t.Error("a misspelled expires_at must refuse start")
	}
}

func TestLoadAcceptsProxyIdentityKeysAndRefusesTypos(t *testing.T) {
	ok := "auth:\n  roles:\n    - {name: r, rules: [{kb: docs, access: r}]}\n  proxy_identity:\n    trusted_addresses: [192.0.2.1]\n    user_header: X-User\n    groups_header: X-Groups\n    groups_separator: \";\"\n    require_user: false\n    group_roles: {staff: [r]}\n  tokens:\n    - {token: abc, proxy: true, roles: [r]}\n"
	cfg, err := loadAuthYAML(t, ok)
	if err != nil || cfg.Auth.ProxyIdentity == nil || !cfg.Auth.Tokens[0].Proxy || cfg.Auth.ProxyIdentity.RequiresUser() {
		t.Fatalf("known keys refused or lost: %v", err)
	}
	if _, err := loadAuthYAML(t, strings.Replace(ok, "user_header", "user_hdr", 1)); err == nil || !strings.Contains(err.Error(), `"user_hdr"`) {
		t.Errorf("a misspelled proxy_identity key must be refused: %v", err)
	}
}

// AC-grants-hook-9, AC-grants-hook-10: the prefix is judged, and group_roles may
// be empty only with another source of grants, at start and on a rotation.
func TestProxyIdentityGrantSources(t *testing.T) {
	head := "auth:\n  tokens:\n    - {token: abc, proxy: true, scopes: [\"kb:docs:rw\"]}\n  proxy_identity:\n    trusted_addresses: [192.0.2.1]\n    user_header: X-User\n"
	hook := hookPlugins(t.TempDir()) + "hooks:\n  - {name: acme/forge, point: grants, plugin: acme, url: \"https://hooks.example.com/g\", credential: acme.token, failure_policy: fail_closed}\n"
	for name, c := range map[string]struct{ body, want string }{
		"convention":  {head + "    group_grants: {prefix: \"kb:\"}\n", ""},
		"hook":        {hook + head, ""},
		"no source":   {head, "group_roles maps no group to a role, group_grants is not set and no grants hook"},
		"empty":       {head + "    group_grants: {prefix: \"\"}\n", "group_grants.prefix"},
		"no prefix":   {head + "    group_grants: {}\n", "group_grants.prefix"},
		"whitespace":  {head + "    group_grants: {prefix: \"kb \"}\n", "group_grants.prefix"},
		"angle":       {head + "    group_grants: {prefix: \"<kb\"}\n", "group_grants.prefix"},
		"too long":    {head + "    group_grants: {prefix: " + strings.Repeat("k", 65) + "}\n", "group_grants.prefix"},
		"unknown key": {head + "    group_grants: {prefix: \"kb:\", sufix: x}\n", `"sufix"`},
	} {
		cfg, err := loadAuthYAML(t, c.body)
		if err == nil {
			err = ValidateAuth(cfg.Auth)
		}
		if c.want == "" && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: want %q, got %v", name, c.want, err)
		}
	}
}

// A token bound to a plugin: pinned and enabled plugin, kind client, expiring,
// never proxy; the plugin: id prefix is reserved.
func TestLoadPluginTokens(t *testing.T) {
	pins := hookPlugins(t.TempDir())
	roles := "auth:\n  roles:\n    - {name: r, rules: [{kb: docs, access: rw}]}\n  tokens:\n"
	ok := "    - {token: abc, id: bot, kind: client, plugin: acme, expires_at: \"2999-01-01T00:00:00Z\", roles: [r]}\n"
	cfg, err := loadAuthYAML(t, pins+roles+ok)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.Tokens[0].Plugin != "acme" {
		t.Errorf("plugin not decoded: %+v", cfg.Auth.Tokens[0])
	}
	for name, tc := range map[string]struct{ body, want string }{
		"not pinned":  {roles + ok, `plugin "acme" is not pinned`},
		"human":       {pins + roles + "    - {token: abc, plugin: acme, roles: [r]}\n", "kind client"},
		"surveyor":    {pins + roles + "    - {token: abc, kind: surveyor, plugin: acme, expires_at: \"2999-01-01T00:00:00Z\", roles: [r]}\n", "kind client"},
		"no expiry":   {pins + roles + "    - {token: abc, kind: client, plugin: acme, roles: [r]}\n", "expires_at"},
		"admin":       {pins + "auth:\n  tokens:\n    - {token: abc, kind: client, plugin: acme, expires_at: \"2999-01-01T00:00:00Z\"}\n", "never admin"},
		"reserved id": {pins + roles + "    - {token: abc, id: \"plugin:acme/x\", roles: [r]}\n", "reserved"},
		"misspelled":  {pins + roles + "    - {token: abc, kind: client, plugn: acme, expires_at: \"2999-01-01T00:00:00Z\", roles: [r]}\n", "plugn"},
	} {
		cfg, err := loadAuthYAML(t, tc.body)
		if err == nil {
			err = PluginTokensPinned(cfg.Auth.Tokens, cfg.Plugins)
		}
		if err == nil {
			err = ValidateAuth(cfg.Auth)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tc.want)
		}
	}
}

func TestPluginTokenNameHasNoSeparator(t *testing.T) {
	a := AuthConfig{Roles: []RoleSpec{{Name: "r", Rules: []RuleSpec{{KB: "docs", Access: "rw"}}}},
		Tokens: []TokenSpec{{Token: "abc", Kind: "client", Plugin: "a/b", ExpiresAt: "2999-01-01T00:00:00Z", Roles: []string{"r"}}}}
	if err := ValidateAuth(a); err == nil || !strings.Contains(err.Error(), "plugin name") {
		t.Errorf("err = %v", err)
	}
}

// AC-sso-metadata-1: the example loads, and an unknown key under the section
// stops the load and names its line.
func TestLoadResourceMetadata(t *testing.T) {
	const example = "auth:\n  resource_metadata:\n    public_url: https://kb.example.com\n    authorization_servers: [https://login.example.com/realms/staff]\n    scopes_supported: [openid, profile]\n"
	cfg, err := loadAuthYAML(t, example)
	if err != nil {
		t.Fatal(err)
	}
	want := &ResourceMetadataSpec{
		PublicURL:            "https://kb.example.com",
		AuthorizationServers: []string{"https://login.example.com/realms/staff"},
		ScopesSupported:      []string{"openid", "profile"},
	}
	if !reflect.DeepEqual(cfg.Auth.ResourceMetadata, want) {
		t.Errorf("loaded %+v", cfg.Auth.ResourceMetadata)
	}
	if _, err := loadAuthYAML(t, example+"    resource_name: x\n"); err == nil || !strings.Contains(err.Error(), "resource_name") || !strings.Contains(err.Error(), "line 6") {
		t.Errorf("an unknown key: %v", err)
	}
}
