package config

import (
	"strings"
	"testing"
)

// TestValidateAuthRolesRejectsSilentlyBrokenPolicy covers the configurations
// that would otherwise compile into broader or empty access than written.
func TestValidateAuthRolesRejectsSilentlyBrokenPolicy(t *testing.T) {
	ok := RuleSpec{KB: "docs", Access: "r"}
	cases := map[string]AuthConfig{
		"duplicate role": {Roles: []RoleSpec{
			{Name: "a", Rules: []RuleSpec{ok}},
			{Name: "a", Rules: []RuleSpec{ok}},
		}},
		"role without name":  {Roles: []RoleSpec{{Rules: []RuleSpec{ok}}}},
		"role without rules": {Roles: []RoleSpec{{Name: "a"}}},
		"empty kb":           {Roles: []RoleSpec{{Name: "a", Rules: []RuleSpec{{Access: "r"}}}}},
		"invalid access":     {Roles: []RoleSpec{{Name: "a", Rules: []RuleSpec{{KB: "docs", Access: "write"}}}}},
		"empty selector":     {Roles: []RoleSpec{{Name: "a", Rules: []RuleSpec{{KB: "docs", Access: "r", Maps: []string{""}}}}}},
		"traversal selector": {Roles: []RoleSpec{{Name: "a", Rules: []RuleSpec{{KB: "docs", Access: "r", Maps: []string{"../etc"}}}}}},
		"parent selector":    {Roles: []RoleSpec{{Name: "a", Rules: []RuleSpec{{KB: "docs", Access: "r", Journals: []string{".."}}}}}},
		"map and journal": {Roles: []RoleSpec{{Name: "a", Rules: []RuleSpec{
			{KB: "docs", Access: "r", Maps: []string{"x"}, Journals: []string{"x"}},
		}}}},
		"maps and journals in one rule": {Roles: []RoleSpec{{Name: "a", Rules: []RuleSpec{
			{KB: "docs", Access: "r", Maps: []string{"runbook"}, Journals: []string{"log"}},
		}}}},
		"writes other": {Roles: []RoleSpec{{Name: "a", Rules: []RuleSpec{{KB: "docs", Access: "rw", Writes: "all"}}}}},
		"unknown role reference": {
			Roles:  []RoleSpec{{Name: "a", Rules: []RuleSpec{ok}}},
			Tokens: []TokenSpec{{Token: "t", Roles: []string{"b"}}},
		},
		"duplicate principal id": {
			Tokens: []TokenSpec{{Token: "t1", ID: "same"}, {Token: "t2", ID: "same"}},
		},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateAuthRoles(cfg); err == nil {
				t.Fatal("accepted an invalid configuration")
			}
		})
	}
}

// TestValidateAuthRolesAcceptsLegacyAndFineGrained keeps both the pre-D118
// shape and the new one valid.
func TestValidateAuthRolesAcceptsLegacyAndFineGrained(t *testing.T) {
	for name, cfg := range map[string]AuthConfig{
		"legacy scopes only":           {Tokens: []TokenSpec{{Token: "t", Scopes: []string{"kb:docs:rw"}}}},
		"unscoped admin":               {Tokens: []TokenSpec{{Token: "t"}}},
		"writes drafts":                {Roles: []RoleSpec{{Name: "d", Rules: []RuleSpec{{KB: "docs", Access: "rw", Writes: "drafts"}}}}},
		"writes drafts on a read rule": {Roles: []RoleSpec{{Name: "d", Rules: []RuleSpec{{KB: "docs", Access: "r", Writes: "drafts"}}}}},
		"roles": {
			Roles: []RoleSpec{{Name: "editor", Rules: []RuleSpec{
				{KB: "docs", Access: "rw", Maps: []string{"infra"}, Types: []string{"Runbook"}},
			}}},
			Tokens: []TokenSpec{{Token: "t", ID: "ci", Roles: []string{"editor"}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateAuthRoles(cfg); err != nil {
				t.Fatalf("rejected a valid configuration: %v", err)
			}
		})
	}
}

// TestValidateAuthRolesErrorsNeverContainTokens keeps bearer secrets out of
// startup diagnostics an operator may paste into an issue.
func TestValidateAuthRolesErrorsNeverContainTokens(t *testing.T) {
	cfg := AuthConfig{Tokens: []TokenSpec{{Token: "super-secret", Roles: []string{"missing"}}}}
	err := ValidateAuthRoles(cfg)
	if err == nil {
		t.Fatal("expected an error")
	}
	if contains(err.Error(), "super-secret") {
		t.Fatalf("error leaks the token: %v", err)
	}
}

func contains(h, n string) bool {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return true
		}
	}
	return false
}

// TestValidateAuthRolesRefusesMapsAndJournalsInOneRule pins #2508: a concept
// lies in a map or in a journal, never both, and the selectors of a rule are
// intersected, so a rule naming both granted nothing without a word. The load
// refuses it and the message says how to split it.
func TestValidateAuthRolesRefusesMapsAndJournalsInOneRule(t *testing.T) {
	err := ValidateAuthRoles(AuthConfig{Roles: []RoleSpec{{Name: "ops", Rules: []RuleSpec{
		{KB: "docs", Access: "r", Maps: []string{"runbook"}, Journals: []string{"log"}},
	}}}})
	if err == nil {
		t.Fatal("accepted a rule that names both maps and journals")
	}
	for _, want := range []string{`role "ops" rule 0`, "maps and journals", "split"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should contain %q", err, want)
		}
	}
	for _, rule := range []RuleSpec{
		{KB: "docs", Access: "r", Maps: []string{"runbook"}, Types: []string{"Runbook"}},
		{KB: "docs", Access: "r", Journals: []string{"log"}, Types: []string{"Entry"}},
	} {
		if err := ValidateAuthRoles(AuthConfig{Roles: []RoleSpec{{Name: "ops", Rules: []RuleSpec{rule}}}}); err != nil {
			t.Errorf("refused a rule with one collection selector: %v", err)
		}
	}
}

// AC-draft-only-token-4: a proxy token's role is the ceiling of every person
// behind it; a status-scoped ceiling bounds nothing, so it is refused.
func TestValidateAuthRefusesDraftsOnlyRoleOnProxyToken(t *testing.T) {
	cfg := AuthConfig{
		Roles:  []RoleSpec{{Name: "a", Rules: []RuleSpec{{KB: "docs", Access: "rw", Writes: "drafts"}}}},
		Tokens: []TokenSpec{{Token: "t", Proxy: true, Roles: []string{"a"}}},
	}
	err := ValidateAuth(cfg)
	if err == nil || !strings.Contains(err.Error(), "writes: drafts") {
		t.Fatalf("err = %v", err)
	}
}
