package core

import (
	"fmt"
	"strings"
	"testing"
)

// AC-PSS-49: server_depends is validated like depends: a plugin name, a version
// range and at most as many entries, in both schemas.
func TestServerDependsIsValidatedLikeDepends(t *testing.T) {
	ok := map[string]string{
		"schema 1": validManifest + "server_depends:\n  acme-svc: \">=1.0.0\"\n",
		"schema 2": v2With("components:\n  client:\n    sdk: {artifacts: 1}\n") + "server_depends:\n  acme-svc: \">=1.0.0\"\n",
	}
	for name, in := range ok {
		opts := testOpts
		if strings.HasPrefix(in, "schema: 2") || name == "schema 2" {
			opts = v2Opts
		}
		m, probs := ParseManifest([]byte(in), opts)
		if len(probs) != 0 || m.ServerDepends["acme-svc"] != ">=1.0.0" {
			t.Errorf("%s: %v %v", name, m.ServerDepends, probs)
		}
	}
	var many strings.Builder
	for i := 0; i <= maxList; i++ {
		fmt.Fprintf(&many, "  svc-%d: \">=1.0.0\"\n", i)
	}
	for name, c := range map[string]struct{ in, want string }{
		"bad range": {validManifest + "server_depends:\n  acme-svc: latest\n", "server_depends.acme-svc:"},
		"bad name":  {validManifest + "server_depends:\n  Acme: \">=1.0.0\"\n", "server_depends:"},
		"too many":  {validManifest + "server_depends:\n" + many.String(), "server_depends: "},
	} {
		_, probs := ParseManifest([]byte(c.in), testOpts)
		if !strings.Contains(strings.Join(probs, "\n"), c.want) {
			t.Errorf("%s: %v, want %q", name, probs, c.want)
		}
	}
}
