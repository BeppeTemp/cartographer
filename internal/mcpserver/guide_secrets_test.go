package mcpserver

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func guideFor(t *testing.T, h *resolverHarness, p auth.Principal) string {
	t.Helper()
	return guideForCtx(t, h, auth.ContextWithPrincipal(context.Background(), p))
}

func guideForCtx(t *testing.T, h *resolverHarness, ctx context.Context) string {
	t.Helper()
	g, ok := GuideKB(ctx, h.k, "kb-a")
	if !ok {
		t.Fatal("no guide")
	}
	return contract.RenderGuide([]contract.GuideKB{g}, contract.GuideOptions{Operator: addressesOperator(ctx)})
}

// AC-secrets-discovery-15: a KB with sops files and an authorised caller carries
// the authority line naming secret_list; a KB without secrets carries none.
// AC-secrets-discovery-16: one row per caller, each getting its own text.
func TestGuide_SecretsLinePerCaller(t *testing.T) {
	t.Parallel()
	h := secretListHarness(t)
	pol := func(rules ...auth.Permission) auth.Principal {
		return auth.Principal{ID: "user", Policy: auth.Policy{Permissions: rules}}
	}
	const (
		authority  = "This KB has secrets: secret_list shows which concepts declare them and their names; secret_resolve reads them"
		restricted = "This KB has secrets your token holds no authority over: secret_resolve and secret_set refuse it."
		readOnly   = "This KB has secrets: secret_list shows which concepts declare them; reading their values needs a read-write token"
	)
	rows := []struct {
		name    string
		p       auth.Principal
		want    string // substring, "" = no secrets line
		listing bool   // the line names secret_list
	}{
		{"admin", resolverAdmin, authority, true},
		{"secrets none whole-KB writer", pol(auth.Permission{KB: "kb-a", Write: true, NoSecrets: true}), restricted[:len(restricted)-1] + "; secret_list shows", true},
		{"scoped writer", pol(auth.Permission{KB: "kb-a", Write: true, Maps: []string{"x"}}), restricted, false},
		{"scoped writer plus an unselected read rule", pol(auth.Permission{KB: "kb-a", Write: true, Maps: []string{"x"}}, auth.Permission{KB: "kb-a"}), restricted[:len(restricted)-1] + "; secret_list shows", true},
		{"read-only whole-KB reader", pol(auth.Permission{KB: "kb-a"}), readOnly, true},
		{"read-only scoped reader", pol(auth.Permission{KB: "kb-a", Maps: []string{"x"}}), "", false},
	}
	for _, r := range rows {
		got := guideFor(t, h, r.p)
		if r.want == "" {
			if strings.Contains(got, "This KB has secrets") {
				t.Errorf("%s: carries a secrets line:\n%s", r.name, got)
			}
			continue
		}
		if !strings.Contains(got, r.want) {
			t.Errorf("%s: missing %q in:\n%s", r.name, r.want, got)
		}
		if n := strings.Count(got, "This KB has secrets"); n != 1 {
			t.Errorf("%s: %d secrets lines, want 1", r.name, n)
		}
		if has := strings.Contains(got, "secret_list"); has != r.listing {
			t.Errorf("%s: names secret_list = %v, want %v", r.name, has, r.listing)
		}
		if strings.Contains(got, "cartographer secret") {
			t.Errorf("%s: names a CLI command", r.name)
		}
	}
	// #2825: a provisioned connection is steered to `cartographer run` before
	// reveal, the last resort; a generic one gets the last-resort wording and no
	// CLI command (D1101).
	got := guideForCtx(t, h, withProvisioned(auth.ContextWithPrincipal(context.Background(), resolverAdmin)))
	run, reveal := strings.Index(got, "`cartographer run`"), strings.Index(got, "`reveal: true`")
	if run < 0 || reveal < run || !strings.Contains(got, "a last resort") || !strings.Contains(got, "`run_env`") {
		t.Errorf("provisioned authority line does not steer to cartographer run before reveal as a last resort:\n%s", got)
	}
	generic := guideFor(t, h, resolverAdmin)
	if !strings.Contains(generic, "`reveal: true` prints the values into the transcript, a last resort") {
		t.Errorf("generic authority line lacks the last-resort wording:\n%s", generic)
	}
	assertNoCLICommand(t, "generic secrets line", generic)
	// A KB that declares no secrets carries none, whoever asks.
	none := &resolverHarness{k: setupTestKB(t)}
	none.k.AuthName = "kb-a"
	if got := guideFor(t, none, resolverAdmin); strings.Contains(got, "This KB has secrets") {
		t.Errorf("a KB without sops files carries a secrets line:\n%s", got)
	}
}

// AC-secrets-discovery-17: every tool a secrets line names is registered, and
// the lines stay short (they are paid by a handshake).
func TestGuide_SecretsLinesNameRealTools(t *testing.T) {
	t.Parallel()
	tools := fullRegistry(t)
	word := regexp.MustCompile(`\bsecret_[a-z]+\b`)
	for c := contract.SecretsAuthority; c <= contract.SecretsReadOnlyWhole; c++ {
		text := contract.RenderGuide([]contract.GuideKB{{Name: "kb-a", Secrets: c}}, contract.GuideOptions{})
		for _, n := range word.FindAllString(text, -1) {
			if tools[n] == nil {
				t.Errorf("case %d names %q, which is not a registered tool", c, n)
			}
		}
	}
}
