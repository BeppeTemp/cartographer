package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
)

const warnBase = "http: \"127.0.0.1:9090\"\nauth:\n  mode: on\n  roles:\n    - name: svc\n      rules:\n        - kb: kb-a\n          access: rw\n  tokens:\n    - token: tok-aaaa-0123456789\n      id: a\n      scopes: [kb:kb-a:rw]\n    - token: tok-svc0-0123456789\n      id: svc-1\n      kind: client\n      expires_at: 2999-01-01T00:00:00Z\n      roles: [svc]\n"

const warnLine = "client token(s) \"svc-1\" lack secret authority or secret-file visibility on at least one KB"

func rewriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// AC-auth-hardening-4, AC-secrets-default-deny-7: one warning at start, again only when a reload changes
// the set, nothing for an unchanged set or an unrelated reload, a refused
// reload does not run it, and no line holds a token value.
func TestSecretsWarnerLogsOnceAndOnChange(t *testing.T) {
	r, _, path := reloadFixture(t, warnBase)
	buf := reloadLog(t)
	w := newSecretsWarner()
	r.secrets = w
	cfg, err := r.load()
	if err != nil {
		t.Fatal(err)
	}
	w.check(cfg) // what serveHTTP does at start
	if n := strings.Count(buf.String(), warnLine); n != 1 || !strings.Contains(buf.String(), "0.34") || !strings.Contains(buf.String(), "secrets: allow") || !strings.Contains(buf.String(), "secrets: none") || !strings.Contains(buf.String(), "replaced by a role") {
		t.Fatalf("start: %d warning(s):\n%s", n, buf)
	}

	// An unrelated change (a new human token) leaves the set as it was.
	rewriteFile(t, path, warnBase+"    - token: tok-bbbb-0123456789\n      id: b\n      scopes: [kb:kb-a:r]\n")
	r.poll()
	if n := strings.Count(buf.String(), warnLine); n != 1 {
		t.Fatalf("an unrelated reload logged again:\n%s", buf)
	}
	// A refused reload (a token with an unknown role) runs nothing.
	rewriteFile(t, path, warnBase+"    - token: tok-cccc-0123456789\n      id: c\n      roles: [missing]\n")
	r.poll()
	if strings.Contains(buf.String(), "no client token is left") || strings.Count(buf.String(), warnLine) != 1 {
		t.Fatalf("a refused reload ran the warner:\n%s", buf)
	}
	// A second implicit client changes the set: one more line, both named.
	rewriteFile(t, path, warnBase+"    - token: tok-dddd-0123456789\n      kind: client\n      expires_at: 2999-01-01T00:00:00Z\n      scopes: [kb:kb-a:r]\n")
	r.poll()
	if !strings.Contains(buf.String(), `"#2", "svc-1"`) {
		t.Fatalf("the grown set was not announced with its names:\n%s", buf)
	}
	// secrets: allow on the role empties it.
	rewriteFile(t, path, strings.Replace(warnBase, "access: rw\n", "access: rw\n          secrets: allow\n", 1))
	r.poll()
	if !strings.Contains(buf.String(), "auth: no client token is left without secrets by an omitted key") {
		t.Fatalf("the emptied set was not announced:\n%s", buf)
	}
	for _, v := range []string{"tok-aaaa", "tok-svc0", "tok-bbbb", "tok-dddd"} {
		if strings.Contains(buf.String(), v) {
			t.Fatalf("the log shows a token value (%s):\n%s", v, buf)
		}
	}
	// A nil warner is a no-op.
	var none *secretsWarner
	none.check(config.AuthConfig{})
}

// AC-secrets-default-deny-1, AC-secrets-default-deny-6: secrets: allow keeps what the omitted key gave
// before the default moved, the omitted key gives a client token neither, and a
// reload sees the edit as a changed token.
func TestSecretsAllowKeepsWhatTheOmittedKeyNoLongerGives(t *testing.T) {
	role := func(secrets string) config.AuthConfig {
		return config.AuthConfig{
			Roles:  []config.RoleSpec{{Name: "svc", Rules: []config.RuleSpec{{KB: "kb-a", Access: "rw", Secrets: secrets}, {KB: "kb-b", Access: "r", Secrets: secrets}}}},
			Tokens: []config.TokenSpec{{Token: "tok-svc0-0123456789", ID: "svc-1", Kind: "client", ExpiresAt: "2999-01-01T00:00:00Z", Roles: []string{"svc"}}},
		}
	}
	implicit, allow := role(""), role("allow")
	a, b := scopedTokensWithRoles(implicit.Tokens, implicit.Roles), scopedTokensWithRoles(allow.Tokens, allow.Roles)
	if tokenFingerprints(a)["svc-1"] == tokenFingerprints(b)["svc-1"] {
		t.Error("a reload would not see the key as a change of what the token grants")
	}
	for allowed, tokens := range map[bool][]auth.ScopedToken{false: a, true: b} {
		p, ok := auth.NewScopedTokenStore(tokens).PrincipalOf("tok-svc0-0123456789")
		if !ok || p.Policy.AllowsSecrets("kb-a") != allowed || p.Policy.SecretsVisible("kb-b") != allowed {
			t.Errorf("allow %v: principal %+v", allowed, p)
		}
	}
}

// AC-auth-hardening-5, AC-secrets-default-deny-8: doctor names the implicit client tokens of the local
// server config, also when a token value is an unset ${NAME}, and says nothing
// once secrets: allow or none is written.
func TestCheckClientTokenSecrets(t *testing.T) {
	doctorStubs(t, nil, false)
	t.Setenv("CARTO_TEST_UNSET_SVC", "")
	path := filepath.Join(t.TempDir(), "config.yaml")
	serverConfigPathFn = func() string { return path }
	body := "auth:\n  mode: on\n  roles:\n    - name: svc\n      rules:\n        - kb: kb-a\n          access: rw\n  tokens:\n    - token: ${CARTO_TEST_UNSET_SVC}\n      kind: client\n      roles: [svc]\n    - token: tok-bbbb-0123456789\n      id: svc-2\n      kind: client\n      roles: [svc]\n"
	rewriteFile(t, path, body)
	got := checkClientTokenSecrets()
	if len(got) != 1 || got[0].Check != "client-token-secrets" || got[0].Severity != doctorWarning || got[0].Path != path ||
		!strings.Contains(got[0].Message, `"#0", "svc-2"`) || !strings.Contains(got[0].Fix, "secrets: allow") || !strings.Contains(got[0].Fix, "replaced by a role") {
		t.Fatalf("findings = %+v", got)
	}
	if strings.Contains(got[0].Message+got[0].Fix, "tok-bbbb") {
		t.Error("the finding shows a token value")
	}
	rewriteFile(t, path, strings.Replace(body, "access: rw\n", "access: rw\n          secrets: allow\n", 1))
	if got := checkClientTokenSecrets(); len(got) != 0 {
		t.Fatalf("allow was written, findings = %+v", got)
	}
	rewriteFile(t, path, strings.Replace(body, "access: rw\n", "access: rw\n          secrets: none\n", 1))
	if got := checkClientTokenSecrets(); len(got) != 0 {
		t.Fatalf("none was written, findings = %+v", got)
	}
	serverConfigPathFn = func() string { return filepath.Join(t.TempDir(), "absent.yaml") }
	if got := checkClientTokenSecrets(); len(got) != 0 {
		t.Fatalf("an absent file is another check's finding: %+v", got)
	}
	rewriteFile(t, path, "auth: [")
	serverConfigPathFn = func() string { return path }
	if got := checkClientTokenSecrets(); len(got) != 0 {
		t.Fatalf("an undecodable file is another check's finding: %+v", got)
	}
}
