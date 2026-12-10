package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/plugin/star"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

const calleeScript = `def own(a):
    return {"env": env.get("BEE_VAR"), "n": a.get("n", 0) + 1}

def peek(a):
    return env.get("A_VAR")

def reach(a):
    return http.request("GET", "https://a.example.com/")

def write(a):
    return kb.call("concept_write", kb="k", id="x")

def nokb(a):
    return kb.call("concept_read", kb="k", id="x")

export("own", own, "Own env.", params={"type": "object", "properties": {"n": {"type": "integer"}}})
export("peek", peek, "Read the caller's env.")
export("reach", reach, "Reach the caller's host.")
export("write", write, "Write.", writes=True)
export("nokb", nokb, "Read with no kb permission.")
tool("self", own, "A tool of the callee.")
`

const callerScript = `def own(args):
    return str(plugins.call("bee", "own", {"n": 2}))

def peek(args):
    return str(plugins.call("bee", "peek"))

def reach(args):
    return str(plugins.call("bee", "reach"))

def bad(args):
    return str(plugins.call("bee", "own", {"n": "x"}))

def missing(args):
    return str(plugins.call("bee", "nope"))

def mine(args):
    return str(env.get("A_VAR"))

command("own", own, "o")
command("peek", peek, "p")
command("reach", reach, "r")
command("bad", bad, "b")
command("missing", missing, "m")
command("mine", mine, "m")
`

func exportsManifest(name, version, extra string) string {
	return "schema: 1\nname: " + name + "\nversion: " + version + "\ndisplay_name: " + name + "\ndescription: Exports.\ncartographer: \">=0.28.0\"\n" + extra
}

// installPair installs bee, which exports, and a-user, which calls it, both approved.
func installPair(t *testing.T) (home string) {
	t.Helper()
	home = pluginFixture(t)
	t.Setenv("BEE_VAR", "from-bee")
	t.Setenv("A_VAR", "from-a")
	bee := writePlugin(t, "bee", map[string]string{
		"cartographer-plugin.yaml": exportsManifest("bee", "1.0.0", "permissions:\n  env: [BEE_VAR]\n  net: [b.example.com]\n  kb: write\n"),
		"plugin.star":              calleeScript,
	})
	if code, out := runPlugin(t, "install", bee, "--yes"); code != 0 {
		t.Fatalf("install bee: %d\n%s", code, out)
	}
	user := writePlugin(t, "a-user", map[string]string{
		"cartographer-plugin.yaml": exportsManifest("a-user", "1.0.0", "permissions:\n  env: [A_VAR]\n  net: [a.example.com]\ndepends:\n  bee: \">=1.0.0\"\n"),
		"plugin.star":              callerScript,
	})
	if code, out := runPlugin(t, "install", user, "--yes"); code != 0 {
		t.Fatalf("install a-user: %d\n%s", code, out)
	}
	return home
}

// AC-PSS-39: a callee reaches only the hosts and env of its own manifest, never
// the caller's, never the union.
func TestPluginsCallRunsTheCalleeWithItsOwnPermissions(t *testing.T) {
	installPair(t)
	code, _, out, errOut := runCmd(t, "a-user", "own")
	if code != 0 || !strings.Contains(out, "from-bee") || !strings.Contains(out, "'n': 3") && !strings.Contains(out, `"n": 3`) {
		t.Fatalf("own: exit %d\n%s\n%s", code, out, errOut)
	}
	// The caller's env is not the callee's, and the callee's is not the caller's.
	code, _, _, errOut = runCmd(t, "a-user", "peek")
	if code != 1 || !strings.Contains(errOut, "permissions.env") {
		t.Errorf("the callee read the caller's variable: exit %d %q", code, errOut)
	}
	_, _, out, _ = runCmd(t, "a-user", "mine")
	if !strings.Contains(out, "from-a") {
		t.Errorf("the caller's own env: %q", out)
	}
	// The caller lists a.example.com; the callee does not, so it is refused before any dial.
	code, _, _, errOut = runCmd(t, "a-user", "reach")
	if code != 1 || !strings.Contains(errOut, "a.example.com") || !strings.Contains(errOut, "permissions.net") {
		t.Errorf("the callee reached the caller's host: exit %d %q", code, errOut)
	}
}

// AC-PSS-41 and the call-time refusals: disabling or updating the dependency
// changes nothing of the caller, and a call to one that is not active is
// refused at that call.
func TestPluginsCallStateOfTheDependency(t *testing.T) {
	home := installPair(t)
	for cmd, want := range map[string]string{"bad": "invalid arguments", "missing": `has no export "nope"`} {
		if code, _, _, errOut := runCmd(t, "a-user", cmd); code != 1 || !strings.Contains(errOut, want) {
			t.Errorf("%s: exit %d %q, want %q", cmd, code, errOut, want)
		}
	}
	cfg := mustCfg(t, home)
	before := loadEntry(t, home, "a-user")
	bee := loadEntry(t, home, "bee")

	// A newer tree installed but not approved: the approved one keeps running.
	bee.Installed = strings.Repeat("a", 64)
	_ = cfg.SetPlugin("bee", bee)
	_ = clientconfig.Save(home, cfg)
	if code, _, out, errOut := runCmd(t, "a-user", "own"); code != 0 || !strings.Contains(out, "from-bee") {
		t.Errorf("update pending: exit %d %q %q", code, out, errOut)
	}
	// Disabled (by hand: `plugin disable` refuses while a-user needs it).
	bee.Enabled = false
	_ = cfg.SetPlugin("bee", bee)
	_ = clientconfig.Save(home, cfg)
	code, _, _, errOut := runCmd(t, "a-user", "own")
	if code != 1 || !strings.Contains(errOut, "plugin bee is disabled") {
		t.Errorf("disabled dependency: exit %d %q", code, errOut)
	}
	if after := loadEntry(t, home, "a-user"); !reflect.DeepEqual(after, before) {
		t.Errorf("the caller's entry changed: %+v -> %+v", before, after)
	}
	// An unmet range is refused at the call too.
	bee.Enabled = true
	_ = cfg.SetPlugin("bee", bee)
	_ = clientconfig.Save(home, cfg)
	r := pluginCaller(mustCfg(t, home), func(scripted) star.KBCaller { return nil })
	_, err := r.Call(context.Background(), starcore.PluginCall{Caller: "a-user", Dep: "bee", Export: "own", Range: ">=2.0.0", Args: []byte(`{}`)})
	if err == nil || !strings.Contains(err.Error(), "does not meet >=2.0.0") {
		t.Errorf("unmet range: %v", err)
	}
}

type writeProbeKB struct{ calls []string }

func (k *writeProbeKB) Call(_ context.Context, tool string, _ map[string]any) (string, error) {
	k.calls = append(k.calls, tool)
	return "{}", nil
}
func (k *writeProbeKB) ReadOnly(_ context.Context, tool string) (bool, error) {
	return tool == "concept_read", nil
}

// AC-PSS-40: the callee's kb permission is its own, and a read-only caller or a
// writes=False export keeps it from writing.
func TestPluginsCallKBPermissionIsTheCalleesOwn(t *testing.T) {
	home := installPair(t)
	// cee has no kb permission although its caller could have one.
	cee := writePlugin(t, "cee", map[string]string{
		"cartographer-plugin.yaml": exportsManifest("cee", "1.0.0", ""),
		"plugin.star":              "def f(a):\n    return kb.call(\"concept_read\", kb=\"k\", id=\"x\")\n\nexport(\"f\", f, \"Read.\")\n",
	})
	if code, out := runPlugin(t, "install", cee, "--yes"); code != 0 {
		t.Fatalf("install cee: %d\n%s", code, out)
	}
	cfg := mustCfg(t, home)
	for _, c := range []struct {
		name, export string
		ro, kbro     bool
		wantErr      string
		wantWrite    bool
	}{
		{"bee", "write", false, false, "", true},
		{"bee", "write", true, false, "not a read-only tool", false},
		{"bee", "write", false, true, "not a read-only tool", false},
		{"bee", "nokb", true, false, "", false},
		{"cee", "f", false, false, "permissions.kb", false},
	} {
		probe := &writeProbeKB{}
		r := pluginCaller(cfg, func(scripted) star.KBCaller { return probe })
		_, err := r.Call(context.Background(), starcore.PluginCall{Caller: "a-user", Dep: c.name, Export: c.export, Range: ">=1.0.0", Args: []byte(`{}`), ReadOnly: c.ro, KBReadOnly: c.kbro})
		if (c.wantErr == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%+v: err = %v", c, err)
		}
		wrote := false
		for _, t := range probe.calls {
			wrote = wrote || t == "concept_write"
		}
		if wrote != c.wantWrite {
			t.Errorf("%+v: wrote %v, calls %v", c, wrote, probe.calls)
		}
	}
	// A writes=False export is read-only even for a caller that is not: bee's
	// "nokb" is registered so, and it reads, so it runs.
	probe := &writeProbeKB{}
	r := pluginCaller(cfg, func(scripted) star.KBCaller { return probe })
	if _, err := r.Call(context.Background(), starcore.PluginCall{Caller: "a-user", Dep: "bee", Export: "nokb", Range: ">=1.0.0", Args: []byte(`{}`)}); err != nil || len(probe.calls) != 1 {
		t.Errorf("a read through a writes=False export: %v %v", err, probe.calls)
	}
}

// AC-PSS-42: the preview of the caller lists the exports of each installed
// dependency and the permissions they run with, and says whose they are.
func TestPluginPreviewListsTheDependencysExports(t *testing.T) {
	home := pluginFixture(t)
	if code, out := runPlugin(t, "install", writePlugin(t, "bee", map[string]string{
		"cartographer-plugin.yaml": exportsManifest("bee", "1.0.0", "permissions:\n  env: [BEE_VAR]\n  kb: write\n"),
		"plugin.star":              calleeScript,
	}), "--yes"); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	user := writePlugin(t, "a-user", map[string]string{
		"cartographer-plugin.yaml": exportsManifest("a-user", "1.0.0", "depends:\n  bee: \">=1.0.0\"\n"),
		"plugin.star":              callerScript,
	})
	code, out := runPlugin(t, "install", user)
	if code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, want := range []string{
		"depends on bee >=1.0.0: installed 1.0.0, met",
		"exports (they run with bee's own approved permissions, not this plugin's):",
		"own", "write (writes)", "\n    permissions of bee:", "\n      may read environment variables: BEE_VAR", "\n      may read and write KB content",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
	// The exports are no tools of the callee: only its tool is.
	if e := loadEntry(t, home, "bee"); len(e.Tools) != 1 || e.Tools[0] != "bee_self" {
		t.Errorf("the tools of bee: %v", e.Tools)
	}
}

// The export a bridge tool calls gets its own KB access, held to the KBs the
// client serves as CLI and event plugins are: a KB outside the set is refused,
// and a callee with no kb permission gets none.
func TestBridgeCalleeHonoursTheClientsKBSet(t *testing.T) {
	home := installPair(t)
	cfg := mustCfg(t, home)
	cfg.KnownKBs = []string{"k"}
	probe := &writeProbeKB{}
	bee, _ := scriptedByName(cfg, "bee")
	kb := bridgeKBFor(cfg, bee, probe)
	if kb == nil {
		t.Fatal("bee has a kb permission and got no KB access")
	}
	if _, err := kb.Call(context.Background(), "concept_read", map[string]any{"kb": "k", "id": "x"}); err != nil {
		t.Errorf("a KB of the set: %v", err)
	}
	if _, err := kb.Call(context.Background(), "concept_read", map[string]any{"kb": "other", "id": "x"}); err == nil || !strings.Contains(err.Error(), "not one of the KBs this client serves") {
		t.Errorf("a KB outside the set: %v", err)
	}
	if len(probe.calls) != 1 {
		t.Errorf("the refused call reached the server: %v", probe.calls)
	}
	user, _ := scriptedByName(cfg, "a-user")
	if got := bridgeKBFor(cfg, user, probe); got != nil {
		t.Errorf("a callee with no kb permission got %T", got)
	}
}

// kb_status's plugins reach kb.call through the client's adapters: the MCP
// adapter parses them, and the scoped adapter asks only about the client's KBs.
func TestScopedKBServerPluginsAreHeldToTheClientsKBs(t *testing.T) {
	probe := &listerKB{}
	s := scopedKB{KBCaller: probe, allowed: []string{"kb-a"}}
	if _, err := s.ServerPlugins(context.Background(), "kb-b"); err == nil || len(probe.asked) != 0 {
		t.Errorf("a KB outside the set was asked about: %v %v", err, probe.asked)
	}
	got, err := s.ServerPlugins(context.Background(), "kb-a")
	if err != nil || len(got) != 1 || got[0].Name != "acme-svc" || len(probe.asked) != 1 {
		t.Errorf("%v %v %v", got, err, probe.asked)
	}
	if _, err := (scopedKB{KBCaller: &recordingKB{}, allowed: []string{"kb-a"}}).ServerPlugins(context.Background(), "kb-a"); err == nil {
		t.Error("an adapter that cannot list answered")
	}
}

type listerKB struct {
	recordingKB
	asked []string
}

func (l *listerKB) ServerPlugins(_ context.Context, kb string) ([]starcore.ServerPlugin, error) {
	l.asked = append(l.asked, kb)
	return []starcore.ServerPlugin{{Name: "acme-svc", Version: "1.0.0", Tools: []string{"acme_svc_x"}}}, nil
}

// Every KBCaller adapter a client plugin gets lists the served plugins, so the
// closed server_depends check (starcore.KBState) never refuses for want of one.
var (
	_ starcore.ServerPluginLister = scopedKB{}
	_ starcore.ServerPluginLister = (*star.MCPKB)(nil)
)

func TestClientKBAdaptersAreServerPluginListers(t *testing.T) {
	cfg := mustCfg(t, installPair(t))
	cfg.KnownKBs = []string{"k"}
	bee, _ := scriptedByName(cfg, "bee")
	for name, kb := range map[string]star.KBCaller{"cliKB": cliKB(cfg), "bee.kbFor": bee.kbFor(cfg), "bridge": bridgeKBFor(cfg, bee, star.NewMCPKB(nil))} {
		if _, ok := kb.(starcore.ServerPluginLister); !ok {
			if _, unreachable := kb.(unreachableKB); !unreachable {
				t.Errorf("%s is %T: not a ServerPluginLister", name, kb)
			}
		}
	}
}
