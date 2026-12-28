package main

import (
	"bytes"
	"github.com/BeppeTemp/cartographer/internal/config"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

func sinkRegistry(t *testing.T, blocking bool) *hooks.Registry {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "acme.token"), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := hooks.NewRegistry([]hooks.Hook{{
		Name: "acme/siem", Point: hooks.PointAuditSink, Plugin: "acme", URL: "http://127.0.0.1:1/sink",
		Credential: "acme.token", FailurePolicy: hooks.FailOpen, Blocking: blocking,
	}}, hooks.Options{CredentialsDir: dir, Approved: func(string, string) bool { return true }, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// AC-grants-hook-7, AC-grants-malformed-is-a-failure-3
func TestBuildServerHooksGrants(t *testing.T) {
	grants := hooks.Hook{Name: "acme/forge", Point: hooks.PointGrants}
	second := hooks.Hook{Name: "acme/idp", Point: hooks.PointGrants}
	proxy := config.AuthConfig{ProxyIdentity: &config.ProxyIdentitySpec{}}
	for _, c := range []struct {
		cfg  config.Config
		want string
	}{
		{config.Config{CredentialsDir: t.TempDir(), Auth: proxy, Hooks: []hooks.Hook{grants, second}}, "2 grants hooks (" + grants.Name + ", " + second.Name + "): at most one serves the point"},
		{config.Config{CredentialsDir: t.TempDir(), Auth: proxy, Hooks: []hooks.Hook{
			{Name: "acme/who", Point: hooks.PointIdentity}, {Name: "acme/also", Point: hooks.PointIdentity},
		}}, "2 identity hooks (acme/who, acme/also): at most one serves the point"},
		{config.Config{CredentialsDir: t.TempDir(), Hooks: []hooks.Hook{grants}}, "a grants hook needs auth.proxy_identity"},
	} {
		if _, err := buildServerHooks(&c.cfg, nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("want %q, got %v", c.want, err)
		}
	}
}

func TestBuildServerHooksDeclaredPoints(t *testing.T) {
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "acme.token"), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := func(name, point string) hooks.Hook {
		return hooks.Hook{Name: "acme/" + name, Point: point, Plugin: "acme", URL: "http://127.0.0.1:1/x",
			Credential: "acme.token", FailurePolicy: hooks.FailClosed}
	}
	build := func(declared []string, entries ...hooks.Hook) (*hooks.Registry, string, error) {
		p := &core.Plugin{Manifest: core.Manifest{Name: "acme", Components: map[core.Side]core.Component{core.SideServer: {Hooks: declared}}}}
		var buf bytes.Buffer
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)
		reg, err := buildServerHooks(&config.Config{CredentialsDir: creds, Hooks: entries}, []*core.Plugin{p})
		return reg, buf.String(), err
	}
	sink := entry("siem", hooks.PointAuditSink)

	// AC-manifest-hooks-5
	reg, out, err := build([]string{hooks.PointAuditSink}, sink)
	if err != nil || reg.Len() != 1 || out != "" {
		t.Errorf("declared: %v, log %q", err, out)
	}
	// AC-manifest-hooks-6
	reg, out, err = build(nil, sink)
	want := "warning: hook acme/siem: plugin acme declares no hooks list under components.server; a later release will refuse to start without it: add hooks: [audit_sink] there, set cartographer: \">=0.34.0\", then vendor the plugin again and pin the new digest"
	if err != nil || reg.Len() != 1 || strings.Count(out, "warning:") != 1 || !strings.Contains(out, want) {
		t.Errorf("no key: %v, log %q", err, out)
	}
	// One line per hook, and the advice names every configured point.
	_, out, err = build(nil, sink, entry("vault", hooks.PointSecretResolver))
	if err != nil || strings.Count(out, "add hooks: [audit_sink, secret_resolver]") != 2 {
		t.Errorf("two hooks, no key: %v, log %q", err, out)
	}
	// AC-manifest-hooks-7
	_, _, err = build([]string{hooks.PointWriteVeto, hooks.PointIdentity}, sink)
	want = `config: hooks: hook "acme/siem": plugin "acme" does not implement point "audit_sink": its manifest lists write_veto, identity`
	if err == nil || err.Error() != want {
		t.Errorf("other points: %v", err)
	}
	// AC-manifest-hooks-8
	reg, out, err = build([]string{hooks.PointAuditSink, hooks.PointWriteVeto}, sink)
	if err != nil || reg.Len() != 1 || len(reg.ForPoint(hooks.PointWriteVeto)) != 0 || out != "" {
		t.Errorf("declared, not configured: %v, log %q", err, out)
	}
	reg, out, err = build([]string{hooks.PointAuditSink})
	if err != nil || reg != nil || out != "" {
		t.Errorf("no entry: %v %v, log %q", reg, err, out)
	}
}

// An audit_sink without an audit log refuses the start; with one, the sinks
// start and stop, and only the blocking ones reach the KB servers.
func TestStartAuditSinks(t *testing.T) {
	if _, err := startAuditSinks(sinkRegistry(t, false), nil, ""); err == nil || !strings.Contains(err.Error(), "keeps no audit log") {
		t.Fatalf("no audit log: %v", err)
	}
	stop, err := startAuditSinks(nil, nil, "")
	if err != nil || serverBlockingSinks != nil {
		t.Fatalf("no hooks: %v", err)
	}
	stop()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := audit.OpenWithOptions(path, audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	stop, err = startAuditSinks(sinkRegistry(t, true), l, path)
	if err != nil || len(serverBlockingSinks) != 1 {
		t.Fatalf("blocking: %v, %d", err, len(serverBlockingSinks))
	}
	stop()
	serverBlockingSinks = nil
}
