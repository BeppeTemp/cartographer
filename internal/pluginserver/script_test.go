package pluginserver

import (
	"context"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

const twoTools = `def lookup(args):
    return {"q": args["q"]}

def note(args):
    return {}

tool("lookup", lookup, "Look a term up.", params={"type": "object", "properties": {"q": {"type": "string"}}})
tool("note", note, "Write a note.", writes=True)
`

func scriptFiles(script string) []core.TreeFile {
	return []core.TreeFile{{Path: core.ServerScript, Content: []byte(script)}}
}

// AC-plugin-services-1: server.star registers tools by the client's rule, and
// Tools lists them by name with what the preview needs.
func TestLoadRegistersTools(t *testing.T) {
	prog, err := LoadScript(scriptFiles(twoTools))
	if err != nil || prog == nil {
		t.Fatalf("Load: %v, %v", prog, err)
	}
	tools := prog.Tools()
	if len(tools) != 2 || tools[0].Name != "lookup" || tools[1].Name != "note" {
		t.Fatalf("tools: %+v", tools)
	}
	if tools[0].Writes || !tools[1].Writes {
		t.Errorf("writes: %v %v", tools[0].Writes, tools[1].Writes)
	}
	if tools[0].Pos != "server.star:7" || !strings.Contains(string(tools[0].Params), `"q"`) {
		t.Errorf("lookup: pos %q params %s", tools[0].Pos, tools[0].Params)
	}
}

// A tree without server.star is not a server script plugin, and the other
// sides' scripts are never handed to it.
func TestLoadReadsServerStarAlone(t *testing.T) {
	prog, err := LoadScript([]core.TreeFile{
		{Path: core.ScriptEntry, Content: []byte("syntax error (")},
		{Path: "lib/x.star", Content: []byte("x = 1\n")},
	})
	if prog != nil || err != nil {
		t.Errorf("Load of a tree without server.star: %v, %v", prog, err)
	}
}

// AC-plugin-services-2: a server script loads no file, not even a lib/ file of
// its own tree; the error names server.star and the position.
func TestServerScriptLoadsNoFile(t *testing.T) {
	problems := CheckScript(core.SideServer, []core.TreeFile{
		{Path: core.ServerScript, Content: []byte("load(\"lib/x.star\", \"x\")\n")},
		{Path: "lib/x.star", Content: []byte("x = 1\n")},
	})
	if len(problems) != 1 || !strings.HasPrefix(problems[0], "server.star:1:") || !strings.Contains(problems[0], "lib/x.star") {
		t.Errorf("problems: %v", problems)
	}
}

func TestCheckRefusesWhatTheClientRefuses(t *testing.T) {
	for name, script := range map[string]string{
		"bad name":         "def f(a):\n    return {}\ntool(\"Bad\", f, \"d\")\n",
		"twice":            "def f(a):\n    return {}\ntool(\"x\", f, \"d\")\ntool(\"x\", f, \"d\")\n",
		"empty desc":       "def f(a):\n    return {}\ntool(\"x\", f, \"\")\n",
		"params not dict":  "def f(a):\n    return {}\ntool(\"x\", f, \"d\", params=[1])\n",
		"no command":       "def f(a):\n    return {}\ncommand(\"x\", f, \"h\")\n",
		"no event handler": "def f():\n    pass\non(\"sync.after\", f)\n",
	} {
		if p := CheckScript(core.SideServer, scriptFiles(script)); len(p) == 0 {
			t.Errorf("%s: no problem", name)
		}
	}
	if p := CheckScript(core.SideServer, scriptFiles(twoTools)); len(p) != 0 {
		t.Errorf("valid script: %v", p)
	}
	if p := CheckScript(core.SideClient, scriptFiles("syntax error (")); p != nil {
		t.Errorf("another side is not checked here: %v", p)
	}
}

// A server script registers exports beside its tools: RunExport answers JSON,
// and an export is no tool.
func TestServerScriptExports(t *testing.T) {
	prog, err := LoadScript(scriptFiles("def f(a):\n    return {\"n\": 1}\n\nexport(\"f\", f, \"F.\")\ntool(\"t\", f, \"T.\")\n"))
	if err != nil || prog == nil {
		t.Fatal(prog, err)
	}
	if len(prog.Tools()) != 1 || len(prog.Exports()) != 1 || prog.Exports()[0].Name != "f" {
		t.Fatalf("tools %v exports %v", prog.Tools(), prog.Exports())
	}
	out, err := prog.RunExport(context.Background(), Request{Plugin: "acme", Version: "1.0.0", Tool: "f", Params: []byte(`{}`)})
	if err != nil || out != `{"n":1}` {
		t.Errorf("%q %v", out, err)
	}
}

// AC-plugin-page-calls-1: atlas=True registers on a server tool, needs writes=False,
// and is not a keyword of export. The client's tool lacks it (star's load test).
func TestAtlasToolRegistration(t *testing.T) {
	prog, err := LoadScript(scriptFiles("def f(args):\n    return {}\n\ntool(\"a\", f, \"A.\", atlas=True)\ntool(\"b\", f, \"B.\")\n"))
	if err != nil {
		t.Fatal(err)
	}
	tools := prog.Tools()
	if len(tools) != 2 || !tools[0].Atlas || tools[1].Atlas {
		t.Fatalf("tools: %+v", tools)
	}
	for src, want := range map[string]string{
		`tool("a", f, "A.", atlas=True, writes=True)`: "atlas=True needs writes=False",
		`export("a", f, "A.", atlas=True)`:            "atlas",
	} {
		_, err := LoadScript(scriptFiles("def f(args):\n    return {}\n\n" + src + "\n"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want one naming %q", src, err, want)
		}
	}
}

// A list whose schema gives one schema per position, a boolean among them,
// still has the names of its objects judged.
func TestUncallableParamsOfPositionalItems(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"prefixItems", "items"} {
		src := "def f(a):\n    return {}\ntool(\"t\", f, \"d\", params={\"type\": \"object\", \"properties\": {\"rows\": {\"type\": \"array\", \"" + key + "\": [True, {\"type\": \"object\", \"properties\": {\"rowId\": {}}}]}}})\n"
		p, err := LoadScript([]core.TreeFile{{Path: core.ServerScript, Content: []byte(src)}})
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if got := p.UncallableParams(); len(got) != 1 || !strings.Contains(got[0], `"rowId" of the items of "rows"`) {
			t.Errorf("%s: %v", key, got)
		}
	}
}
