package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// D1894 Secrets: a rule with secrets: none withholds every tool that reveals
// or changes a secret, and the concept fields that point at one. Add a new
// secret-touching tool to this table.
func TestSecretsNoneTools(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	plain := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}}
	none := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, NoSecrets: true}}}
	// A second, unrestricted write rule restores the authority (union).
	union := auth.Policy{Permissions: []auth.Permission{
		{KB: "docs", Write: true, NoSecrets: true}, {KB: "docs", Write: true},
	}}
	// Mixed rules: a scoped rule without the key does not undo the whole-KB
	// restriction; an unselected one does.
	scoped := auth.Policy{Permissions: []auth.Permission{
		{KB: "docs", Write: true, NoSecrets: true}, {KB: "docs", Write: true, Maps: []string{"x"}},
	}}
	if !scoped.WithholdsSecrets("docs") || union.WithholdsSecrets("docs") || plain.WithholdsSecrets("docs") || !none.WithholdsSecrets("docs") {
		t.Error("WithholdsSecrets on mixed rules")
	}
	if err := authorizeTool(scoped, k, "docs", "concept_write", []byte(`{"id":"a/b","frontmatter":{"secret_refs":{}}}`)); err == nil || !strings.Contains(err.Error(), "secrets_restricted") {
		t.Errorf("whole-KB none plus a scoped plain rule: %v", err)
	}
	// A token that writes the KB only through scoped rules holds no secrets authority.
	byMap := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"x"}}}}
	byType := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Types: []string{"Note"}}}}
	byJournal := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Journals: []string{"j"}}}}
	readOnly := auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}
	for name, p := range map[string]auth.Policy{"maps": byMap, "types": byType, "journals": byJournal} {
		if !p.WithholdsSecrets("docs") || p.WithholdsSecrets("other") {
			t.Errorf("%s-scoped writer: WithholdsSecrets", name)
		}
		if err := authorizeTool(p, k, "docs", "concept_write", []byte(`{"id":"a/b","frontmatter":{"secret_refs":{}}}`)); err == nil || !strings.Contains(err.Error(), "secrets_restricted") {
			t.Errorf("%s-scoped writer, secret_refs: %v", name, err)
		}
	}
	if readOnly.WithholdsSecrets("docs") || (auth.Policy{Admin: true}).WithholdsSecrets("docs") {
		t.Error("a read-only or admin policy is not restricted by this check")
	}
	stranger := auth.Policy{Permissions: []auth.Permission{{KB: "other", Write: true, NoSecrets: true}}}
	cases := []struct {
		tool, args string
	}{
		{"secret_resolve", `{"concept_id":"a/b"}`},
		{"secret_set", `{"path":"secrets/x.sops.yaml","pointer":"/a","value":"v"}`},
		{"secrets_init", `{"recipient":"age1x"}`},
		{"service_get", `{"service_id":"s","resolve_secrets":true}`},
		{"concept_write", `{"id":"a/b","body":"x","frontmatter":{"secret_refs":{"k":"secrets/x.sops.yaml#/a"}}}`},
		{"concept_write", `{"id":"a/b","body":"---\nsecrets_source: secrets/x.sops.yaml\n---\n"}`},
		{"concept_new", `{"id":"a/b","template":"t","fields":{"secret_refs":[]}}`},
		{"concept_patch", `{"id":"a/b","new_string":"secret_refs: x"}`},
		{"concept_batch", `{"operations":[{"op":"write","id":"a/b","frontmatter":{"secrets_source":"x"}}]}`},
		// AC-import-session-21: staging is a write of frontmatter like concept_batch.
		{"import_session", `{"action":"add","session":"s","operations":[{"op":"write","id":"a/b","frontmatter":{"secrets_source":"x"}}]}`},
		{"concept_patch", `{"id":"a/b","frontmatter":{"secret_refs":{"k":"secrets/x.sops.yaml#/a"}}}`},
		{"concept_patch", `{"id":"a/b","frontmatter_append":{"secret_refs":["k"]}}`},
		{"concept_merge", `{"id":"a/b","satellite_id":"a/b","frontmatter":{"secrets_source":"x"}}`},
		{"concept_merge", `{"id":"a/b","satellite_id":"a/b","secret_refs":{}}`},
		{"concept_expand", `{"id":"a/b","secret_refs":{}}`},
		{"artifact_write", `{"path":"templates/t.md","content":"---\ntype: Note\nsecret_refs:\n  K: secrets/x.sops.yaml#/a\n---\n"}`},
		{"artifact_write", `{"path":"templates/t.md","encoding":"base64","content":"LS0tCnR5cGU6IE5vdGUKc2VjcmV0X3JlZnM6CiAgSzogc2VjcmV0cy94LnNvcHMueWFtbCMvYQotLS0K"}`},
		{"git_conflict_resolve", `{"concept_id":"a/b.md","strategy":"edit","body":"---\ntype: Note\nsecrets_source: secrets/x.sops.yaml\n---\n"}`},
	}
	for _, c := range cases {
		err := authorizeTool(none, k, "docs", c.tool, []byte(c.args))
		if err == nil || !strings.Contains(err.Error(), "secrets_restricted") {
			t.Errorf("%s with secrets: none: %v, want secrets_restricted", c.tool, err)
		}
		if err := authorizeTool(union, k, "docs", c.tool, []byte(c.args)); err != nil && strings.Contains(err.Error(), "secrets_restricted") {
			t.Errorf("%s with a union rule: %v", c.tool, err)
		}
		if err := authorizeTool(plain, k, "docs", c.tool, []byte(c.args)); err != nil && strings.Contains(err.Error(), "secrets_restricted") {
			t.Errorf("%s with a plain rw token: %v", c.tool, err)
		}
		// Non-disclosure: no access to the KB never reads as secrets_restricted.
		if err := authorizeTool(stranger, k, "docs", c.tool, []byte(c.args)); err != nil && strings.Contains(err.Error(), "secrets_restricted") {
			t.Errorf("%s without KB access: %v", c.tool, err)
		}
	}
	// Ordinary content writes and reads stay allowed.
	if err := authorizeTool(none, k, "docs", "concept_write", []byte(`{"id":"a/b","body":"x"}`)); err != nil && strings.Contains(err.Error(), "secrets_restricted") {
		t.Errorf("plain concept_write: %v", err)
	}
	// secret_list is not a secretTool: a `secrets: none` caller reads the names
	// through concept_read already, so it is allowed and told authority:false
	// (TestSecretList_Callers), never refused as secrets_restricted.
	if err := authorizeTool(none, k, "docs", "secret_list", []byte(`{}`)); err != nil {
		t.Errorf("secret_list with secrets: none: %v, want allowed", err)
	}
	if none.AllowsSecrets("docs") || !plain.AllowsSecrets("docs") || none.AllowsSecrets("other") {
		t.Error("AllowsSecrets")
	}
}

// AC-secrets-default-deny-1, AC-secrets-default-deny-3,
// AC-secrets-default-deny-6: the default of a client token, through the
// token store (an auth.Policy literal skips the compile that applies it).
func TestSecretsDefaultOfClientToken(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	omitted := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}}
	allow := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, SecretsAllowed: true}}}
	legacy := []auth.KBScope{{KB: "docs", Write: true}}
	store := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "omitted-value", Kind: auth.KindClient, Policy: omitted},
		{Token: "allow-value", Kind: auth.KindClient, Policy: allow},
		{Token: "legacy-value", Kind: auth.KindClient, Scopes: legacy},
		{Token: "both-value", Kind: auth.KindClient, Policy: allow, Scopes: legacy},
	})
	calls := map[string]string{
		"secret_resolve": `{"concept_id":"a/b"}`,
		"secret_set":     `{"path":"secrets/x.sops.yaml","pointer":"/a","value":"v"}`,
		"service_get":    `{"service_id":"s","resolve_secrets":true}`,
	}
	for token, allowed := range map[string]bool{"omitted-value": false, "allow-value": true, "legacy-value": false, "both-value": true} {
		p, ok := store.PrincipalOf(token)
		if !ok {
			t.Fatalf("%s: unknown token", token)
		}
		if p.Policy.SecretsVisible("docs") != allowed {
			t.Errorf("%s: SecretsVisible = %v", token, !allowed)
		}
		for tool, args := range calls {
			err := authorizeTool(p.Policy, k, "docs", tool, []byte(args))
			refused := err != nil && strings.Contains(err.Error(), "secrets_restricted")
			if refused == allowed {
				t.Errorf("%s, %s: %v, allowed want %v", token, tool, err, allowed)
			}
			if refused && (!strings.Contains(err.Error(), "kind: client") || !strings.Contains(err.Error(), "add secrets: allow") || strings.Contains(err.Error(), token)) {
				t.Errorf("%s, %s: hint %v", token, tool, err)
			}
		}
	}
}

func TestSecretsVisibleFollowsTheRule(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	for _, tc := range []struct {
		name string
		perm auth.Permission
		want bool
	}{
		{"rw", auth.Permission{KB: "docs", Write: true}, true},
		{"r", auth.Permission{KB: "docs"}, true},
		{"rw none", auth.Permission{KB: "docs", Write: true, NoSecrets: true}, false},
		{"r none", auth.Permission{KB: "docs", NoSecrets: true}, false},
	} {
		ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "t", Policy: auth.Policy{Permissions: []auth.Permission{tc.perm}}})
		if got := SecretsVisible(ctx, k); got != tc.want {
			t.Errorf("%s: SecretsVisible = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// concept_new copies the template's frontmatter: a template that holds secret
// fields is unusable to a token with no secrets authority.
func TestSecretsNoneConceptNewTemplateWithSecretFields(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	dir := filepath.Join(k.Root, "templates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tpl := "---\ntype: Note\nsecret_refs:\n  K: secrets/x.sops.yaml#/a\n---\n# T\n"
	if err := os.WriteFile(filepath.Join(dir, "sec.md"), []byte(tpl), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []byte(`{"id":"a/b","template":"sec"}`)
	none := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, NoSecrets: true}}}
	plain := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}}
	if err := authorizeTool(none, k, "docs", "concept_new", args); err == nil || !strings.Contains(err.Error(), "secrets_restricted") {
		t.Errorf("none: %v, want secrets_restricted", err)
	}
	if err := authorizeTool(plain, k, "docs", "concept_new", args); err != nil && strings.Contains(err.Error(), "secrets_restricted") {
		t.Errorf("plain: %v", err)
	}
}

// artifact_move carries templates verbatim: a target that withholds secrets
// takes none whose frontmatter names the secret fields.
func TestSecretsNoneArtifactMoveTemplateWithSecretFields(t *testing.T) {
	t.Parallel()
	src := setupTestKB(t)
	dir := filepath.Join(src.Root, "templates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"sec.md":   "---\ntype: Note\nsecret_refs:\n  K: secrets/x.sops.yaml#/a\n---\n# T\n",
		"plain.md": "---\ntype: Note\n---\n# T\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := func(nosec bool) context.Context {
		p := auth.Policy{Permissions: []auth.Permission{{KB: "dst", Write: true, NoSecrets: nosec}}}
		return auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "w", Policy: p})
	}
	if err := authorizeArtifactMoveTarget(ctx(true), src, "dst", []string{"templates/sec.md"}); err == nil || !strings.Contains(err.Error(), "secrets_restricted") {
		t.Errorf("secret template, secrets: none: %v", err)
	}
	for _, p := range []string{"skills/../templates/sec.md", "a/../templates/sec.md", ".//templates/sec.md", "./templates/sec.md", "templates//sec.md", "Templates/../templates/sec.md"} {
		if err := authorizeArtifactMoveTarget(ctx(true), src, "dst", []string{p}); err == nil || !strings.Contains(err.Error(), "secrets_restricted") {
			t.Errorf("secret template as %q, secrets: none: %v", p, err)
		}
	}
	if err := authorizeArtifactMoveTarget(ctx(true), src, "dst", []string{"templates/missing.md"}); err == nil || !strings.Contains(err.Error(), "secrets_restricted") {
		t.Errorf("unreadable template, secrets: none: %v", err)
	}
	if err := authorizeArtifactMoveTarget(ctx(true), src, "dst", []string{"templates/plain.md"}); err != nil {
		t.Errorf("plain template, secrets: none: %v", err)
	}
	if err := authorizeArtifactMoveTarget(ctx(false), src, "dst", []string{"templates/sec.md"}); err != nil {
		t.Errorf("secret template, plain token: %v", err)
	}
}
