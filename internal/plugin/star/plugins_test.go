package star

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

// fakePlugins records what the module hands the host and answers with out.
type fakePlugins struct {
	calls []starcore.PluginCall
	out   string
	err   error
}

func (f *fakePlugins) Call(_ context.Context, c starcore.PluginCall) (json.RawMessage, error) {
	f.calls = append(f.calls, c)
	return json.RawMessage(f.out), f.err
}

const callerSrc = `
def go(a):
    return plugins.call(a["dep"], a.get("export", "x"), {"n": 1}, extra="y")

def loop(a):
    for i in range(10):
        for j in range(10):
            plugins.call("b", "x")
    return None

def bad(a):
    return plugins.call("b", "x", {"f": go})

def badkey(a):
    return plugins.call("b", "x", {"d": {1: 2}})

def bad_set(a):
    return plugins.call("b", "x", {"s": set([1])})

tool("go", go, "go")
tool("loop", loop, "loop")
tool("bad", bad, "bad")
tool("badkey", badkey, "badkey")
tool("bad_set", bad_set, "bad set")
export("e", go, "an export")
export("w", go, "a writing export", writes=True)
`

func pluginReq(name, params string, f *fakePlugins) Request {
	return Request{Kind: KindTool, Name: name, Plugin: "a", Params: []byte(params),
		Depends: map[string]string{"b": ">=1.0.0"}, Host: Host{Plugins: f}}
}

// AC-PSS-34: a plugin that is not in depends is denied naming depends, and the
// resolver is never reached.
func TestPluginsCallNeedsDepends(t *testing.T) {
	f := &fakePlugins{out: `{}`}
	p := mustLoad(t, callerSrc)
	_, err := p.Call(context.Background(), pluginReq("go", `{"dep":"zz"}`, f))
	ce := callErr(t, err, starcore.Denied)
	if !strings.Contains(ce.Msg, "depends") || len(f.calls) != 0 {
		t.Errorf("msg %q, resolver reached %d times", ce.Msg, len(f.calls))
	}
	res, err := p.Call(context.Background(), pluginReq("go", `{"dep":"b"}`, f))
	if err != nil || !strings.Contains(res.Text, "{}") {
		t.Fatalf("%v %v", res, err)
	}
	c := f.calls[0]
	if c.Caller != "a" || c.Dep != "b" || c.Export != "x" || c.Range != ">=1.0.0" || string(c.Args) != `{"extra":"y","n":1}` {
		t.Errorf("call = %+v %s", c, c.Args)
	}
}

// AC-PSS-35: a call to oneself and a cycle are refused.
func TestPluginsCallRefusesSelfAndCycles(t *testing.T) {
	f := &fakePlugins{out: `{}`}
	p := mustLoad(t, callerSrc)
	req := pluginReq("go", `{"dep":"a"}`, f)
	req.Depends["a"] = "*"
	_, err := p.Call(context.Background(), req)
	if ce := callErr(t, err, starcore.Denied); !strings.Contains(ce.Msg, "itself") {
		t.Errorf("self: %q", ce.Msg)
	}
	// b was called by a, and now calls back a: the chain holds a.
	req = pluginReq("go", `{"dep":"a"}`, f)
	req.Name, req.Plugin, req.Depends = "e", "b", map[string]string{"a": "*"}
	req.Kind, req.Chain = KindExport, []starcore.ChainFrame{{Plugin: "a", Name: "go"}}
	_, err = p.Call(context.Background(), req)
	if ce := callErr(t, err, starcore.Denied); !strings.Contains(ce.Msg, "already running") {
		t.Errorf("cycle: %q", ce.Msg)
	}
	if len(f.calls) != 0 {
		t.Error("the resolver was reached")
	}
}

// AC-PSS-36: five hops are refused and four work, in a chain of distinct plugins.
func TestPluginsCallDepth(t *testing.T) {
	p := mustLoad(t, callerSrc)
	for hops, wantOK := range map[int]bool{4: true, 5: false} {
		f := &fakePlugins{out: `{}`}
		// the running call is the (hops)th plugin of a chain that began at p1.
		var chain []starcore.ChainFrame
		for i := 1; i < hops; i++ {
			chain = append(chain, starcore.ChainFrame{Plugin: "p" + string(rune('0'+i)), Name: "e"})
		}
		req := pluginReq("go", `{"dep":"b"}`, f)
		req.Kind, req.Name, req.Chain = KindExport, "e", chain
		_, err := p.Call(context.Background(), req)
		if wantOK != (err == nil) {
			t.Errorf("hop %d: err = %v", hops, err)
		}
		if !wantOK && !strings.Contains(err.Error(), "deep") {
			t.Errorf("hop %d: %v", hops, err)
		}
	}
}

// AC-PSS-36: the 51st call of a loop is refused.
func TestPluginsCallCount(t *testing.T) {
	f := &fakePlugins{out: `{}`}
	_, err := mustLoad(t, callerSrc).Call(context.Background(), pluginReq("loop", `{}`, f))
	callErr(t, err, starcore.LimitExceeded)
	if len(f.calls) != starcore.MaxPluginCalls {
		t.Errorf("%d calls reached the host, want %d", len(f.calls), starcore.MaxPluginCalls)
	}
}

// The count is the chain's: a callee seeded with the caller's counter spends
// from the same budget, so a fan-out at every level cannot multiply it.
func TestPluginsCallCountIsSharedAlongTheChain(t *testing.T) {
	f := &fakePlugins{out: `{}`}
	used := starcore.MaxPluginCalls - 3 // the callers above this one spent these
	req := pluginReq("loop", `{}`, f)
	req.PluginCalls = &used
	_, err := mustLoad(t, callerSrc).Call(context.Background(), req)
	callErr(t, err, starcore.LimitExceeded)
	if len(f.calls) != 3 {
		t.Errorf("%d calls reached the host, want the 3 that were left", len(f.calls))
	}
	for _, c := range f.calls {
		if c.Calls != &used {
			t.Fatal("the call does not carry the chain's counter for the callee")
		}
	}
	if used != starcore.MaxPluginCalls {
		t.Errorf("counter = %d", used)
	}
}

// AC-PSS-37: arguments and results that are not JSON are refused.
func TestPluginsCallJSONOnly(t *testing.T) {
	p := mustLoad(t, callerSrc)
	for _, tool := range []string{"bad", "badkey", "bad_set"} {
		f := &fakePlugins{out: `{}`}
		if _, err := p.Call(context.Background(), pluginReq(tool, `{}`, f)); err == nil || len(f.calls) != 0 {
			t.Errorf("%s: err %v, host reached %d", tool, err, len(f.calls))
		}
	}
	for _, out := range []string{`not json`, `{"a":1} {"b":2}`} {
		_, err := p.Call(context.Background(), pluginReq("go", `{"dep":"b"}`, &fakePlugins{out: out}))
		if err == nil || !strings.Contains(err.Error(), "not JSON") {
			t.Errorf("result %q: %v", out, err)
		}
	}
	big := `"` + strings.Repeat("x", starcore.MaxResultBytes) + `"`
	_, err := p.Call(context.Background(), pluginReq("go", `{"dep":"b"}`, &fakePlugins{out: big}))
	callErr(t, err, starcore.LimitExceeded)
	// a host error is the script's error, with the host's words.
	_, err = p.Call(context.Background(), pluginReq("go", `{"dep":"b"}`, &fakePlugins{err: errors.New("b is not enabled")}))
	if err == nil || !strings.Contains(err.Error(), "b is not enabled") {
		t.Errorf("host error: %v", err)
	}
}

// AC-PSS-38: the narrowing of the caller reaches the resolver, and nothing the
// script passes clears it.
func TestPluginsCallPassesNarrowingOn(t *testing.T) {
	p := mustLoad(t, callerSrc)
	for _, tc := range []struct{ ro, kbro bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		f := &fakePlugins{out: `{}`}
		req := pluginReq("go", `{"dep":"b"}`, f)
		req.ReadOnly, req.KBReadOnly = tc.ro, tc.kbro
		if _, err := p.Call(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if c := f.calls[0]; c.ReadOnly != tc.ro || c.KBReadOnly != tc.kbro {
			t.Errorf("%+v reached the host as %v %v", tc, c.ReadOnly, c.KBReadOnly)
		}
	}
}

// An export is registered like a tool, called with validated JSON and answers
// JSON; it is no tool and no command.
func TestExportsAreRegisteredAndCalledAsJSON(t *testing.T) {
	p := mustLoad(t, `
def double(a):
    return {"twice": a["n"] * 2}
export("double", double, "Double n.", params={"type": "object", "properties": {"n": {"type": "integer"}}, "required": ["n"]})
tool("t", double, "t")
`)
	ex := p.Exports()
	if len(ex) != 1 || ex[0].Name != "double" || Line(ex[0], "acme") != "export acme double" {
		t.Fatalf("exports = %+v", ex)
	}
	res, err := p.Call(context.Background(), Request{Kind: KindExport, Name: "double", Plugin: "acme", Params: []byte(`{"n":4}`)})
	if err != nil || res.Text != `{"twice":8}` {
		t.Fatalf("%q %v", res.Text, err)
	}
	if _, err := p.Call(context.Background(), Request{Kind: KindExport, Name: "double", Plugin: "acme", Params: []byte(`{"n":"x"}`)}); err == nil {
		t.Error("an argument against the schema was accepted")
	}
	if _, err := Load(entry("def f(a):\n    pass\nexport(\"f\", f, \"d\")\nexport(\"f\", f, \"d\")\n")); err == nil {
		t.Error("an export registered twice loads")
	}
}
