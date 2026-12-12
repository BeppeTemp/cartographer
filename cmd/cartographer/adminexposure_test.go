package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
)

const adminSentinel = "tok-sentinel-0123456789"

func specsCount(t *testing.T, specs []config.TokenSpec) int {
	t.Helper()
	return adminTokenCount(scopedTokensWithRoles(specs, nil), time.Now())
}

// AC-ops-warnings-9: only a usable admin token counts.
func TestAdminTokenCountUsableOnly(t *testing.T) {
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	cases := []struct {
		name string
		spec config.TokenSpec
		want int
	}{
		{"admin", config.TokenSpec{Token: "a", ID: "a"}, 1},
		{"admin not yet expired", config.TokenSpec{Token: "a", ID: "a", ExpiresAt: future}, 1},
		{"scoped", config.TokenSpec{Token: "a", Scopes: []string{"kb:kb-a:rw"}}, 0},
		{"role-bound", config.TokenSpec{Token: "a", Roles: []string{"reader"}}, 0},
		{"surveyor with roles", config.TokenSpec{Token: "a", Kind: "surveyor", Roles: []string{"reader"}, ExpiresAt: future}, 0},
		{"plugin-bound", config.TokenSpec{Token: "a", Kind: "client", Plugin: "p", ExpiresAt: future}, 0},
		{"proxy", config.TokenSpec{Token: "a", Proxy: true}, 0},
		{"expired admin", config.TokenSpec{Token: "a", ExpiresAt: past}, 0},
		{"empty value", config.TokenSpec{}, 0},
	}
	for _, c := range cases {
		if got := specsCount(t, []config.TokenSpec{c.spec}); got != c.want {
			t.Errorf("%s: count = %d, want %d", c.name, got, c.want)
		}
	}
	if got := specsCount(t, []config.TokenSpec{{Token: "a", ID: "a"}, {Token: "b", ID: "b"}, {Token: "c", Scopes: []string{"kb:x:r"}}}); got != 2 {
		t.Errorf("mixed count = %d, want 2", got)
	}
}

// AC-ops-warnings-10: the line is empty without exposure and never holds a value.
func TestAdminExposureLine(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:39273", "localhost:1", "[::1]:1"} {
		if got := adminExposureLine(addr, 2); got != "" {
			t.Errorf("loopback %s: %q", addr, got)
		}
	}
	if got := adminExposureLine(":39273", 0); got != "" {
		t.Errorf("no admin: %q", got)
	}
	got := adminExposureLine("0.0.0.0:39273", 2)
	if !strings.HasPrefix(got, "warning: 2 admin token(s)") || !strings.Contains(got, "0.0.0.0:39273") {
		t.Errorf("line = %q", got)
	}
	cfg := []config.TokenSpec{{Token: adminSentinel, ID: "adm"}}
	if line := adminExposureLine(":1", specsCount(t, cfg)); line == "" || strings.Contains(line, adminSentinel) {
		t.Errorf("line with sentinel config = %q", line)
	}
}

const reloadAdm = "    - token: tok-adm-0123456789\n      id: adm\n"

// AC-ops-warnings-12: the reload says it again when the admin set changes.
func TestAuthReloadAdminExposure(t *testing.T) {
	r, _, path := reloadFixture(t, reloadBase)
	r.addr = ":9090"
	buf := reloadLog(t)
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		r.poll()
	}
	count := func() int { return strings.Count(buf.String(), "admin token(s)") }

	write(reloadBase + reloadAdm)
	if count() != 1 || !strings.Contains(buf.String(), "warning: 1 admin token(s)") {
		t.Fatalf("adding an admin did not log the line once:\n%s", buf)
	}
	if strings.Contains(buf.String(), "tok-adm") {
		t.Error("the log shows a token value")
	}

	// A reload that changes only a scoped token says nothing about admins.
	buf.Reset()
	write(reloadBase + reloadAdm + "    - token: tok-bbbb-0123456789\n      id: b\n      scopes: [kb:kb-a:r]\n")
	if count() != 0 {
		t.Errorf("a non-admin change logged the line:\n%s", buf)
	}

	// Removing the admin logs nothing (no admin left); adding it back does.
	buf.Reset()
	write(reloadBase)
	if count() != 0 {
		t.Errorf("removing the admin logged the line:\n%s", buf)
	}
	write(reloadBase + reloadAdm)
	if count() != 1 {
		t.Errorf("adding the admin back did not log the line:\n%s", buf)
	}

	// On a loopback listener the line is never logged.
	r2, _, path2 := reloadFixture(t, reloadBase)
	r2.addr = "127.0.0.1:9090"
	buf2 := reloadLog(t)
	if err := os.WriteFile(path2, []byte(reloadBase+reloadAdm), 0o600); err != nil {
		t.Fatal(err)
	}
	r2.poll()
	if strings.Contains(buf2.String(), "admin token(s)") {
		t.Errorf("loopback logged the line:\n%s", buf2)
	}
}

func adminConfig(t *testing.T, body string) {
	t.Helper()
	doctorStubs(t, nil, false)
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	serverConfigPathFn = func() string { return p }
}

// AC-ops-warnings-13: the one firing case, and what stays silent.
func TestDoctorAdminTokenExposure(t *testing.T) {
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	tok := func(extra string) string {
		return "  tokens:\n    - token: " + adminSentinel + "\n      id: x\n" + extra
	}
	cases := []struct {
		name, body string
		want       int
	}{
		{"fires", "http: \":39273\"\nauth:\n" + tok(""), 1},
		{"fires, mode on", "http: \"0.0.0.0:39273\"\nauth:\n  mode: on\n" + tok(""), 1},
		{"env token not set", "http: \":39273\"\nauth:\n  tokens:\n    - token: ${NOT_SET_TOKEN}\n", 1},
		{"loopback", "http: \"127.0.0.1:39273\"\nauth:\n" + tok(""), 0},
		{"no http", "auth:\n" + tok(""), 0},
		{"mode off", "http: \":39273\"\nauth:\n  mode: off\n" + tok(""), 0},
		{"role-bound", "http: \":39273\"\nauth:\n  roles:\n    - name: reader\n" + tok("      roles: [reader]\n"), 0},
		{"scoped", "http: \":39273\"\nauth:\n" + tok("      scopes: [\"kb:a:r\"]\n"), 0},
		{"proxy", "http: \":39273\"\nauth:\n" + tok("      proxy: true\n"), 0},
		{"expired", "http: \":39273\"\nauth:\n" + tok("      expires_at: \""+past+"\"\n"), 0},
		{"expiring later", "http: \":39273\"\nauth:\n" + tok("      expires_at: \""+future+"\"\n"), 1},
	}
	for _, c := range cases {
		adminConfig(t, c.body)
		got := checkAdminTokenExposure()
		if len(got) != c.want {
			t.Errorf("%s: findings = %+v, want %d", c.name, got, c.want)
			continue
		}
		for _, f := range got {
			if f.Check != "admin-token-exposed" || f.Severity != doctorWarning || f.Path == "" {
				t.Errorf("%s: finding = %+v", c.name, f)
			}
		}
	}
}

// AC-ops-warnings-14: a config that fails to decode gives no finding, and a
// token value reaches no output of doctor.
func TestDoctorAdminTokenNeverEchoesAValue(t *testing.T) {
	adminConfig(t, "http: \":39273\"\nauth: [unterminated\n  tokens:\n    - token: "+adminSentinel+"\n")
	if got := checkAdminTokenExposure(); len(got) != 0 {
		t.Errorf("bad YAML gave %+v", got)
	}
	adminConfig(t, "http: \":39273\"\nauth:\n  tokens:\n    - token: "+adminSentinel+"\n      id: x\n")
	got := checkAdminTokenExposure()
	if len(got) != 1 {
		t.Fatalf("findings = %+v", got)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), adminSentinel) {
		t.Errorf("the finding shows the token value: %s", raw)
	}
	report := runDoctor(doctorFixture(t, "claude"), "")
	raw, _ = json.Marshal(report)
	if strings.Contains(string(raw), adminSentinel) {
		t.Error("the doctor report shows the token value")
	}
	if len(findingsFor(report, "admin-token-exposed")) != 1 {
		t.Errorf("runDoctor findings = %+v", findingsFor(report, "admin-token-exposed"))
	}
}

// AC-ops-warnings-15: the docs carry the paragraph and the limit.
func TestAdminExposureDocs(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if !strings.Contains(read("deployment.md"), "Least-privilege git token") {
		t.Error("docs/deployment.md lacks the least-privilege git token paragraph")
	}
	if !strings.Contains(read("transport-auth.md"), "admin-token-exposed") {
		t.Error("docs/transport-auth.md does not name the doctor check and its limit")
	}
}
