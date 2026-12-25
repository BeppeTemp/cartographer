package config

import (
	"fmt"
	"sort"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"gopkg.in/yaml.v3"
)

// ImplicitSecretClients names the kind: client tokens that no longer hold the
// secret authority or secret-file visibility of a rule that does not say
// "allow" or "none": the default of a client token is none, and this is its
// migration list (D2785). A token is named by its
// id, or "#<index>" (its place in auth.tokens) when it has none, because the
// derived id needs the token value, which a lenient reader never has.
//
// It answers, for every KB, whether writing "allow" on the token's implicit
// unselected rules (secrets omitted, legacy scopes included) would change what
// Policy.AllowsSecrets (an unselected write rule that is not drafts-only) or
// Policy.SecretsVisible (an unselected rule of any mode) report; an "allow" rule
// of the same KB that keeps them makes the implicit one irrelevant. A rule
// scoped to maps, journals or types holds neither, so it contributes nothing.
// A role that still takes its rules from a plugin ("from") contributes nothing:
// call it after ExpandPluginRoles. human, surveyor and plugin-bound tokens are
// not looked at: the first is the operator's own, the others are forced to
// "none" whatever the key says (D1894).
func ImplicitSecretClients(a AuthConfig) []string {
	roles := make(map[string][]RuleSpec, len(a.Roles))
	for _, r := range a.Roles {
		roles[r.Name] = r.Rules
	}
	var out []string
	for i, tok := range a.Tokens {
		if tok.Kind != string(auth.KindClient) || tok.Plugin != "" {
			continue
		}
		var rules []RuleSpec
		for _, name := range tok.Roles {
			rules = append(rules, roles[name]...)
		}
		for _, s := range tok.Scopes {
			for _, sc := range auth.ParseScopes(s) {
				access := "r"
				if sc.Write {
					access = "rw"
				}
				rules = append(rules, RuleSpec{KB: sc.KB, Access: access})
			}
		}
		if rulesLeaveSecretsImplicit(rules) {
			name := tok.ID
			if name == "" {
				name = fmt.Sprintf("#%d", i)
			}
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// rulesLeaveSecretsImplicit is the per-KB test of ImplicitSecretClients.
func rulesLeaveSecretsImplicit(rules []RuleSpec) bool {
	type reach struct{ authority, visible, authorityAllow, visibleAllow bool }
	byKB := map[string]*reach{}
	for _, r := range rules {
		if len(r.Maps) > 0 || len(r.Journals) > 0 || len(r.Types) > 0 || r.Secrets == "none" {
			continue
		}
		c := byKB[r.KB]
		if c == nil {
			c = &reach{}
			byKB[r.KB] = c
		}
		write := r.Access == "rw" && r.Writes != "drafts"
		c.visible = true
		c.authority = c.authority || write
		if r.Secrets == "allow" {
			c.visibleAllow = true
			c.authorityAllow = c.authorityAllow || write
		}
	}
	for _, c := range byKB {
		if c.authority != c.authorityAllow || c.visible != c.visibleAllow {
			return true
		}
	}
	return false
}

// AuthTokensFromYAML reads the tokens and roles of the `auth:` block of a
// server config.yaml leniently, for doctor and the audit command: no ${NAME}
// expansion (an unset variable is not an error here), no validation and no
// other section. A missing block is an empty AuthConfig.
func AuthTokensFromYAML(data []byte) (AuthConfig, error) {
	var doc struct {
		Auth struct {
			Tokens []TokenSpec `yaml:"tokens"`
			Roles  []RoleSpec  `yaml:"roles"`
		} `yaml:"auth"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return AuthConfig{}, fmt.Errorf("config: auth: %w", err)
	}
	return AuthConfig{Tokens: doc.Auth.Tokens, Roles: doc.Auth.Roles}, nil
}
