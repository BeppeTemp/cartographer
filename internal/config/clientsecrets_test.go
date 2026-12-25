package config

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// storePolicy compiles a token's rules as the server does and reads the policy
// through the token store, so buildSnapshot applies the default of its kind.
// With allow set, every rule that leaves secrets implicit says "allow" (a legacy
// scope cannot, so it becomes a rule that does).
func storePolicy(a AuthConfig, tok TokenSpec, allow bool) auth.Policy {
	byName := map[string]RoleSpec{}
	for _, r := range a.Roles {
		byName[r.Name] = r
	}
	var p auth.Policy
	for _, name := range tok.Roles {
		for _, r := range byName[name].Rules {
			p.Permissions = append(p.Permissions, auth.Permission{
				KB: r.KB, Write: r.Access == "rw", Maps: r.Maps, Journals: r.Journals, Types: r.Types,
				NoSecrets:      r.Secrets == "none",
				SecretsAllowed: r.Secrets == "allow" || (allow && r.Secrets == ""),
				DraftsOnly:     r.Writes == "drafts",
			})
		}
	}
	var scopes []auth.KBScope
	for _, s := range tok.Scopes {
		for _, sc := range auth.ParseScopes(s) {
			if allow {
				p.Permissions = append(p.Permissions, auth.Permission{KB: sc.KB, Write: sc.Write, SecretsAllowed: true})
			} else {
				scopes = append(scopes, sc)
			}
		}
	}
	store := auth.NewScopedTokenStore([]auth.ScopedToken{{Token: "t1", Kind: auth.Kind(tok.Kind), Policy: p, Scopes: scopes}})
	principal, _ := store.PrincipalOf("t1")
	return principal.Policy
}

func policyChanges(a AuthConfig, tok TokenSpec, kbs ...string) bool {
	before, after := storePolicy(a, tok, false), storePolicy(a, tok, true)
	for _, kb := range kbs {
		if before.AllowsSecrets(kb) != after.AllowsSecrets(kb) || before.SecretsVisible(kb) != after.SecretsVisible(kb) {
			return true
		}
	}
	return false
}

// AC-auth-hardening-2, AC-secrets-default-deny-9: the helper lists a client
// token exactly when writing "allow" on its implicit rules changes the policy
// the token store gives it, so it cannot drift from the code that enforces the
// default.
func TestImplicitSecretClients(t *testing.T) {
	rule := func(kb, access, secrets string) RuleSpec { return RuleSpec{KB: kb, Access: access, Secrets: secrets} }
	role := func(name string, rules ...RuleSpec) RoleSpec { return RoleSpec{Name: name, Rules: rules} }
	scoped := RuleSpec{KB: "kb-a", Access: "rw", Maps: []string{"infra"}}
	drafts := RuleSpec{KB: "kb-a", Access: "rw", Writes: "drafts"}
	draftsAllow := RuleSpec{KB: "kb-a", Access: "rw", Writes: "drafts", Secrets: "allow"}
	rows := []struct {
		name   string
		role   []RoleSpec
		tok    TokenSpec
		listed bool
	}{
		{"implicit rw", []RoleSpec{role("r", rule("kb-a", "rw", ""))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, true},
		{"implicit r", []RoleSpec{role("r", rule("kb-a", "r", ""))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, true},
		{"allow rw", []RoleSpec{role("r", rule("kb-a", "rw", "allow"))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, false},
		{"allow on another KB only", []RoleSpec{role("r", rule("kb-a", "rw", "allow"), rule("kb-b", "r", ""))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, true},
		{"none only", []RoleSpec{role("r", rule("kb-a", "rw", "none"))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, false},
		{"implicit and none on one KB", []RoleSpec{role("r", rule("kb-a", "rw", ""), rule("kb-a", "rw", "none"))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, true},
		{"allow and implicit on one KB", []RoleSpec{role("r", rule("kb-a", "rw", "allow"), rule("kb-a", "rw", ""))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, false},
		{"allow read and implicit write on one KB", []RoleSpec{role("r", rule("kb-a", "r", "allow"), rule("kb-a", "rw", ""))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, true},
		{"legacy rw scope", nil, TokenSpec{ID: "svc", Kind: "client", Scopes: []string{"kb:kb-a:rw"}}, true},
		{"legacy r scope", nil, TokenSpec{ID: "svc", Kind: "client", Scopes: []string{"kb:kb-a:r"}}, true},
		{"legacy scope and allow on the KB", []RoleSpec{role("r", rule("kb-a", "rw", "allow"))}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}, Scopes: []string{"kb:kb-a:rw"}}, false},
		{"scoped rule", []RoleSpec{role("r", scoped)}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, false},
		{"plugin-bound", []RoleSpec{role("r", rule("kb-a", "rw", ""))}, TokenSpec{ID: "svc", Kind: "client", Plugin: "team-data", Roles: []string{"r"}}, false},
		{"human", []RoleSpec{role("r", rule("kb-a", "rw", ""))}, TokenSpec{ID: "svc", Roles: []string{"r"}}, false},
		{"surveyor", []RoleSpec{role("r", rule("kb-a", "rw", ""))}, TokenSpec{ID: "svc", Kind: "surveyor", Roles: []string{"r"}}, false},
		{"drafts implicit", []RoleSpec{role("r", drafts)}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, true},
		{"drafts with allow", []RoleSpec{role("r", draftsAllow)}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, false},
		{"no id", []RoleSpec{role("r", rule("kb-a", "rw", ""))}, TokenSpec{Kind: "client", Roles: []string{"r"}}, true},
		{"unexpanded plugin role", []RoleSpec{{Name: "r", From: "team-data/editor", KBs: []string{"kb-a"}}}, TokenSpec{ID: "svc", Kind: "client", Roles: []string{"r"}}, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			// A first token that is never listed fixes "#<index>" for the second.
			a := AuthConfig{Roles: row.role, Tokens: []TokenSpec{{Token: "t0", ID: "admin"}, row.tok}}
			want := ""
			if row.listed {
				want = row.tok.ID
				if want == "" {
					want = "#1"
				}
			}
			got := ImplicitSecretClients(a)
			if row.listed && !reflect.DeepEqual(got, []string{want}) || !row.listed && len(got) != 0 {
				t.Fatalf("ImplicitSecretClients = %v, want [%q]", got, want)
			}
			// The pin, for the rows the policy can express.
			if row.tok.Kind == "client" && row.tok.Plugin == "" && !strings.Contains(row.name, "unexpanded") {
				if c := policyChanges(a, row.tok, "kb-a", "kb-b"); c != row.listed {
					t.Fatalf("compiled policy changes under allow = %v, helper listed = %v", c, row.listed)
				}
			}
		})
	}
}

func TestImplicitSecretClientsIsSortedAndStable(t *testing.T) {
	a := AuthConfig{
		Roles: []RoleSpec{{Name: "r", Rules: []RuleSpec{{KB: "kb-a", Access: "r"}}}},
		Tokens: []TokenSpec{
			{ID: "zeta", Kind: "client", Roles: []string{"r"}},
			{Kind: "client", Roles: []string{"r"}},
			{ID: "alpha", Kind: "client", Roles: []string{"r"}},
		},
	}
	if got, want := ImplicitSecretClients(a), []string{"#1", "alpha", "zeta"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// AC-auth-hardening-3: a file whose token values are unset ${NAME} references
// decodes, which Load refuses.
func TestAuthTokensFromYAMLKeepsUnsetReferences(t *testing.T) {
	t.Setenv("CARTO_TEST_UNSET_TOKEN", "")
	data := []byte(`
data: /srv/data
auth:
  mode: "on"
  roles:
    - name: svc
      rules:
        - kb: kb-a
          access: rw
          secrets: allow
  tokens:
    - token: ${CARTO_TEST_UNSET_TOKEN}
      id: ci
      kind: client
      roles: [svc]
    - plain-admin
`)
	a, err := AuthTokensFromYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Tokens) != 2 || a.Tokens[0].ID != "ci" || a.Tokens[0].Token != "${CARTO_TEST_UNSET_TOKEN}" || a.Tokens[1].Token != "plain-admin" {
		t.Fatalf("tokens = %+v", a.Tokens)
	}
	if len(a.Roles) != 1 || a.Roles[0].Rules[0].Secrets != "allow" {
		t.Fatalf("roles = %+v", a.Roles)
	}
	if got := ImplicitSecretClients(a); len(got) != 0 {
		t.Fatalf("allow was written, listed %v", got)
	}
	if _, err := AuthTokensFromYAML([]byte("data: [")); err == nil {
		t.Fatal("a syntax error is an error")
	}
	if a, err := AuthTokensFromYAML([]byte("data: /srv/data\n")); err != nil || len(a.Tokens) != 0 {
		t.Fatalf("no auth block: %+v, %v", a, err)
	}
}

// AC-auth-hardening-1: secrets: allow validates on a write rule, on a read
// rule, with writes: drafts and in a plugin role; anything else is refused with
// the role and the rule named.
func TestSecretsAllowValidates(t *testing.T) {
	for name, r := range map[string]RuleSpec{
		"rw":     {KB: "kb-a", Access: "rw", Secrets: "allow"},
		"r":      {KB: "kb-a", Access: "r", Secrets: "allow"},
		"drafts": {KB: "kb-a", Access: "rw", Writes: "drafts", Secrets: "allow"},
	} {
		if err := ValidateAuthRoles(AuthConfig{Roles: []RoleSpec{{Name: "svc", Rules: []RuleSpec{r}}}}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, bad := range []string{"Allow", "maybe", "ALLOW"} {
		err := ValidateAuthRoles(AuthConfig{Roles: []RoleSpec{{Name: "svc", Rules: []RuleSpec{{KB: "kb-a", Access: "rw"}, {KB: "kb-a", Access: "rw", Secrets: bad}}}}})
		if err == nil || !strings.Contains(err.Error(), `role "svc" rule 1`) || !strings.Contains(err.Error(), bad) {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
	plugins := []*core.Plugin{pluginWithRole("team-data", core.RoleRule{Access: "r", Secrets: "allow"})}
	a := AuthConfig{
		Roles:  []RoleSpec{{Name: "ops", From: "team-data/editor", KBs: []string{"kb-a"}}},
		Tokens: []TokenSpec{{Token: "t", ID: "ci", Roles: []string{"ops"}}},
	}
	got, err := ExpandPluginRoles(a, plugins, time.Now())
	if err != nil || got.Roles[0].Rules[0].Secrets != "allow" {
		t.Fatalf("plugin role with allow: %+v, %v", got.Roles, err)
	}
}
