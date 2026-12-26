package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

const (
	appToken   = "tok-app-0123456789"
	otherToken = "tok-other-0123456789"
)

// grantFixture is the registry follower with an auth reload behind a server.
type grantFixture struct {
	*followFixture
	auth   *authReloader
	store  *auth.TokenStore
	config string
	secret string // the token_file of the token "rot"
	srv    *httptest.Server
}

func grantConfig(secret string, roles string, extraToken bool) string {
	s := "auth:\n  mode: on\n  tokens:\n" +
		"    - {id: app, token: " + appToken + ", roles: [app]}\n" +
		"    - {id: other, token: " + otherToken + ", roles: [other]}\n" +
		"    - {id: rot, token_file: '" + filepath.ToSlash(secret) + "', roles: [other]}\n"
	if extraToken {
		s += "    - {id: gone, token: tok-gone-0123456789, roles: [app]}\n"
	}
	return s + "  roles:\n" + roles +
		"    - {name: other, rules: [{kb: kb-a, access: r}]}\n"
}

const appRole = "    - {name: app, rules: [{kb: kb-a, access: rw}]}\n"

func newGrantFixture(t *testing.T) *grantFixture {
	t.Helper()
	t.Setenv("CARTOGRAPHER_TOKENS", "")
	t.Setenv("CARTOGRAPHER_AUTH", "")
	t.Setenv("CARTOGRAPHER_CONFIG", "")
	f := &grantFixture{followFixture: newFollowFixture(t)}
	dir := t.TempDir()
	f.config, f.secret = filepath.Join(dir, "config.yaml"), filepath.Join(dir, "rot")
	f.write(t, f.secret, "tok-rot1-0123456789")
	f.write(t, f.config, grantConfig(f.secret, appRole, true))

	files := config.NewTokenFileState()
	cfg, err := loadServeConfigState(serveFlagSet(), config.FlagOverrides{}, f.config, false, files)
	if err != nil {
		t.Fatal(err)
	}
	overlay := newGrantOverlay(cfg.Auth)
	load := func() (config.AuthConfig, error) {
		c, err := loadServeConfigState(serveFlagSet(), config.FlagOverrides{}, f.config, true, files)
		if err != nil {
			return config.AuthConfig{}, err
		}
		return overlay.apply(c.Auth), nil
	}
	scoped := scopedTokensWithRoles(cfg.Auth.Tokens, cfg.Auth.Roles)
	f.store = auth.NewScopedTokenStore(scoped).RequireAuth()
	f.auth = newAuthReloader(f.store, load, f.config, scoped, nil, cfg.Auth.Mode)
	f.auth.files = files
	last := cfg.Auth
	f.auth.last = &last
	f.auth.rebase()

	f.cfg.Auth = cfg.Auth
	f.start(t)
	f.follower.overlay, f.follower.reloader = overlay, f.auth
	f.srv = httptest.NewServer(f.store.Middleware(f.lm.multi.Handler()))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *grantFixture) write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// call runs a tool on a KB as token and returns the status and the body.
func (f *grantFixture) call(t *testing.T, token, kbName, tool, args string) (int, string) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
	req, err := http.NewRequest(http.MethodPost, f.srv.URL+"/mcp/"+kbName, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(out)
}

// access is what token holds on kbName through the grants.
func (f *grantFixture) access(t *testing.T, token, kbName string) string {
	t.Helper()
	p, ok := f.store.PrincipalOf(token)
	if !ok {
		return "no token"
	}
	got := ""
	for _, perm := range p.Policy.Permissions {
		if perm.KB != kbName {
			continue
		}
		if !perm.NoSecrets {
			t.Errorf("a granted rule on %s does not withhold secrets", kbName)
		}
		if perm.Write {
			return "rw"
		}
		got = "r"
	}
	return got
}

func (f *grantFixture) want(t *testing.T, step, want string) {
	t.Helper()
	if got := f.access(t, appToken, "kb-p1"); got != want {
		t.Errorf("%s: access %q, want %q", step, got, want)
	}
}

func TestGrantOverlayAppendsRules(t *testing.T) {
	roles := []config.RoleSpec{{Name: "app", Rules: []config.RuleSpec{{KB: "kb-a", Access: "rw"}}}}
	o := newGrantOverlay(config.AuthConfig{Roles: roles})
	o.set(map[string][]kbregistry.Grant{"kb-p1": {{Role: "app", Access: "r"}, {Role: "ghost", Access: "rw"}}})
	got := o.apply(config.AuthConfig{Roles: roles})
	// AC-kb-registry-35: a role is never created.
	if len(got.Roles) != 1 || len(got.Roles[0].Rules) != 2 {
		t.Fatalf("roles %+v", got.Roles)
	}
	r := got.Roles[0].Rules[1]
	if r.KB != "kb-p1" || r.Access != "r" || r.Secrets != "none" || r.Maps != nil || r.Journals != nil || r.Types != nil {
		t.Errorf("rule %+v", r)
	}
	if len(roles[0].Rules) != 1 {
		t.Error("apply changed the configuration it was given")
	}
}

func TestReconcileGrantsApplyWithoutRestart(t *testing.T) {
	f := newGrantFixture(t)
	logs := captureLog(t)
	remote := f.remote(t, "kb-p1")
	// AC-kb-registry-31
	if code, body := f.call(t, appToken, "kb-p1", "concept_list", `{}`); code != http.StatusNotFound {
		t.Fatalf("before the entry: %d %s", code, body)
	}
	f.entry(t, "kb-p1", remoteLine(remote), `grants: ["app:r"]`)
	if code, body := f.call(t, appToken, "kb-p1", "concept_list", `{}`); code != http.StatusOK || strings.Contains(body, `"isError":true`) {
		t.Fatalf("read: %d %s", code, body)
	}
	if code, body := f.call(t, otherToken, "kb-p1", "concept_list", `{}`); code != http.StatusNotFound {
		t.Errorf("a token with no grant: %d %s", code, body)
	}
	const write = `{"id":"notes/first","content":"---\ntype: note\ntitle: First\n---\n\n# First\n"}`
	// AC-kb-registry-32
	refused := func(step, tool, args, code string) {
		t.Helper()
		if _, body := f.call(t, appToken, "kb-p1", tool, args); !strings.Contains(body, code) {
			t.Errorf("%s: %s: %s", step, tool, body)
		}
	}
	refused("r", "concept_write", write, "read_only_token")
	refused("r", "secret_resolve", `{"id":"notes/first"}`, "forbidden")
	f.entry(t, "kb-p1", remoteLine(remote), `grants: ["app:rw"]`)
	if _, body := f.call(t, appToken, "kb-p1", "concept_write", write); strings.Contains(body, `"isError":true`) || strings.Contains(body, "forbidden") {
		t.Errorf("rw write: %s", body)
	}
	refused("rw", "secret_resolve", `{"id":"notes/first"}`, "secrets_restricted")
	refused("rw", "secret_set", `{"id":"notes/first"}`, "secrets_restricted")
	for _, line := range []string{`registry: granted role "app" r on KB "kb-p1"`, `registry: withdrew role "app" r on KB "kb-p1"`, `registry: granted role "app" rw on KB "kb-p1"`} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("not logged: %s\n%s", line, logs)
		}
	}
}

// AC-kb-registry-33
func TestGrantOverlaySurvivesReload(t *testing.T) {
	f := newGrantFixture(t)
	f.entry(t, "kb-p1", remoteLine(f.remote(t, "kb-p1")), `grants: ["app:rw", "other:r"]`)
	f.want(t, "granted", "rw")
	f.auth.Reload("SIGHUP")
	f.want(t, "SIGHUP", "rw")
	f.write(t, f.config, grantConfig(f.secret, appRole, false))
	f.auth.poll()
	f.want(t, "config edit", "rw")
	if got := f.access(t, "tok-gone-0123456789", "kb-p1"); got != "no token" {
		t.Errorf("the removed token: %q", got)
	}
	f.write(t, f.secret, "tok-rot2-0123456789")
	f.auth.poll()
	if got := f.access(t, "tok-rot2-0123456789", "kb-p1"); got != "r" {
		t.Errorf("rotated token: %q", got)
	}
	// A configuration that cannot be loaded: rotation keeps the grants.
	f.write(t, f.config, "auth: [")
	f.write(t, f.secret, "tok-rot3-0123456789")
	f.auth.poll()
	if got := f.access(t, "tok-rot3-0123456789", "kb-p1"); got != "r" {
		t.Errorf("rotateOnly: %q", got)
	}
	if f.auth.Reload("registry") {
		t.Error("a reload that could not load the configuration reports success")
	}

	noApp := "    - {name: unused, rules: [{kb: kb-a, access: r}]}\n"
	f.write(t, f.config, strings.ReplaceAll(grantConfig(f.secret, noApp, false), "roles: [app]", "roles: [unused]"))
	f.auth.poll()
	f.follower.pass()
	f.want(t, "role removed", "")
	if got := f.codes("kb-p1"); len(got) != 1 || got[0] != "unknown_role" {
		t.Errorf("findings %v", got)
	}
	f.write(t, f.config, grantConfig(f.secret, appRole, false))
	f.auth.poll()
	f.follower.pass()
	f.want(t, "role restored", "rw")
}

// A refused reload is tried again at the next pass.
func TestGrantOverlayRetriesARefusedReload(t *testing.T) {
	f := newGrantFixture(t)
	logs := captureLog(t)
	good := grantConfig(f.secret, appRole, true)
	f.write(t, f.config, "auth: [")
	f.entry(t, "kb-p1", remoteLine(f.remote(t, "kb-p1")), `grants: ["app:rw"]`)
	f.want(t, "refused", "")
	f.follower.pass()
	f.follower.pass()
	if n := strings.Count(logs.String(), "auth reload (registry) refused"); n != 1 {
		t.Errorf("refusal logged %d times\n%s", n, logs)
	}
	f.write(t, f.config, good)
	f.follower.pass()
	f.want(t, "next pass", "rw")
}

// AC-kb-registry-34
func TestGrantOverlayWithdrawnOnArchive(t *testing.T) {
	f := newGrantFixture(t)
	logs := captureLog(t)
	remote := f.remote(t, "kb-p1")
	active := []string{remoteLine(remote), `grants: ["app:rw"]`}
	for _, lifecycle := range []string{"archived", "revoked", ""} {
		f.entry(t, "kb-p1", active...)
		f.want(t, "active", "rw")
		f.entry(t, "kb-p1", append(active, "visibility: nobody")...)
		f.want(t, "invalid edit", "rw")
		n := strings.Count(logs.String(), "auth reloaded (registry)")
		if lifecycle == "" {
			f.entry(t, "kb-p1") // deleted
		} else {
			f.entry(t, "kb-p1", append(active, "lifecycle: "+lifecycle)...)
		}
		f.want(t, "withdrawn "+lifecycle, "")
		if got := strings.Count(logs.String(), "auth reloaded (registry)") - n; got != 1 {
			t.Errorf("%q: %d reloads", lifecycle, got)
		}
	}
}

// AC-kb-registry-35
func TestGrantOverlayUnknownRoleWarns(t *testing.T) {
	f := newGrantFixture(t)
	logs := captureLog(t)
	f.entry(t, "kb-p1", remoteLine(f.remote(t, "kb-p1")), `grants: ["ghost:r"]`)
	if got := f.codes("kb-p1"); !f.mounted("kb-p1") || len(got) != 1 || got[0] != "unknown_role" {
		t.Fatalf("mounted %v, findings %v", f.mounted("kb-p1"), got)
	}
	f.want(t, "unknown role", "")
	if strings.Contains(logs.String(), "auth reloaded") {
		t.Errorf("a token changed:\n%s", logs)
	}
}

// AC-kb-registry-44
func TestGrantOverlayOnlyOnRegistryKBs(t *testing.T) {
	f := newGrantFixture(t)
	grants := `grants: ["app:rw"]`
	// not_registry_kb, remote_mismatch, remote_not_allowed, shadowed_by_config.
	remote, dir := f.discovered(t, "kb-p1")
	f.mountAt(t, "kb-p1", dir)
	f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: archived", grants)
	f.want(t, "not_registry_kb", "")
	f.entry(t, "kb-p1", remoteLine(f.remote(t, "elsewhere")), grants)
	f.want(t, "remote_mismatch", "")
	f.entry(t, "kb-p1", "remote: https://other.example.com/kb-p1", grants)
	f.want(t, "remote_not_allowed", "")
	f.follower.configured["kb-p1"] = true
	f.entry(t, "kb-p1", remoteLine(remote), grants)
	f.want(t, "shadowed_by_config", "")
	delete(f.follower.configured, "kb-p1")

	// Fail static on a KB of the registry.
	f.entry(t, "kb-p1", remoteLine(remote), grants, "owner: user")
	f.want(t, "adopted", "rw")
	for _, bad := range []string{remoteLine(f.remote(t, "moved")), "remote: https://other.example.com/kb-p1"} {
		f.entry(t, "kb-p1", bad, `grants: ["app:r"]`)
		f.want(t, bad, "rw")
	}
}

func TestReconcileGrantsAuthOffIsMoot(t *testing.T) {
	f := newFollowFixture(t)
	f.cfg.Auth.Roles = []config.RoleSpec{{Name: "app"}}
	logs := captureLog(t)
	f.start(t)
	f.entry(t, "kb-p1", remoteLine(f.remote(t, "kb-p1")), `grants: ["app:rw"]`)
	f.entry(t, "kb-p2", remoteLine(f.remote(t, "kb-p2")), `grants: ["app:r"]`)
	deadline := time.Now().Add(time.Second)
	for !f.mounted("kb-p2") && time.Now().Before(deadline) {
		f.follower.pass()
	}
	if n := strings.Count(logs.String(), "registry: grants are not applied: authentication is off"); n != 1 || !f.mounted("kb-p1") {
		t.Errorf("logged %d times\n%s", n, logs)
	}
}
