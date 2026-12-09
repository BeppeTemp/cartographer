package pluginserver

import (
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

// Until Meridian serves the tools, the build does not offer the server scripts
// family (plugin-services: a PR shows nothing half-built): a server side that
// declares it is unsupported, server.star is a stored entry no family claims
// and no check loads, and the server side's permissions stay refused.
func TestServerScriptsAreNotOfferedYet(t *testing.T) {
	if core.ServerScriptsOn() {
		t.Fatal("the server scripts family is registered: this test and the test registrations of core.ServerScriptsFamily go with the change that switches it on")
	}
	manifest := "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n    sdk: {scripts: 1}\n"
	checked := false
	p, probs := core.ReadTree([]core.TreeFile{
		{Path: core.ManifestFile, Content: []byte(manifest)},
		{Path: core.ServerScript, Content: []byte("syntax error (")},
	}, core.Options{RunningVersion: "0.29.0", CheckScripts: func(core.Side, []core.TreeFile) []string { checked = true; return nil }})
	if len(probs) != 0 || checked {
		t.Errorf("problems %v, script checked %v", probs, checked)
	}
	if p.Unsupported[core.SideServer] != "unknown family scripts" {
		t.Errorf("server side: %q", p.Unsupported[core.SideServer])
	}
	_, probs = core.ParseManifest([]byte(manifest+"    permissions: {kb: read, operator_hosts: true}\n"), core.Options{RunningVersion: "0.29.0"})
	if got := strings.Join(probs, "\n"); !strings.Contains(got, "permissions.kb: not allowed on the server side") || !strings.Contains(got, `permissions.operator_hosts: unknown key "operator_hosts"`) || strings.Contains(got, "scripts family") {
		t.Errorf("permissions: %v", probs)
	}
}
