package mcpserver

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/lint"
)

const escapedFixturePage = "---\ntype: Note\ntitle: Esc\n---\n# Esc\n\nIntro.\\n\\n## Setup\\n\\nRun \\\"it\\\".\\n\\n- one\\n- two\\n"

func escapedKB(t *testing.T) (*Server, func(id string) string) {
	t.Helper()
	k, s := repairKB(t, 0)
	driftWrite(t, k, "ops/esc.md", escapedFixturePage)
	driftWrite(t, k, "ops/path.md", "---\ntype: Note\ntitle: Path\n---\n# Path\n\nOpen C:\\data\\new\\notes and $\\nabla f$.\n")
	return s, func(id string) string { return readRaw(t, k, id) }
}

// AC-write-guards-3: named, the check plans then rewrites; a second run is a no-op.
func TestKBRepair_EscapedNewlinesNamedAppliesOnce(t *testing.T) {
	t.Parallel()
	s, read := escapedKB(t)
	before := read("ops/esc")
	dry := repairCall(t, s, `{"check":"escaped_newlines"}`)
	if dry["planned_total"].(float64) != 1 || read("ops/esc") != before {
		t.Fatalf("dry = %v", dry)
	}
	out := repairApply(t, s, "escaped_newlines")
	if out["applied"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	got := read("ops/esc")
	if strings.Contains(got, `\n`) || strings.Contains(got, `\"`) || !strings.Contains(got, "\n## Setup\n\nRun \"it\".\n\n- one\n- two") {
		t.Fatalf("page:\n%s", got)
	}
	if again := repairApply(t, s, "escaped_newlines"); again["applied"].(float64) != 0 {
		t.Fatalf("second run = %v", again)
	}
	// AC-write-guards-16: the page with a path and LaTeX has no finding, so it is left as written.
	if p := read("ops/path"); !strings.Contains(p, `C:\data\new\notes`) {
		t.Fatalf("path page: %s", p)
	}
}

// AC-write-guards-17: "*" leaves the check out, naming it does not.
func TestKBRepair_StarSkipsEscapedNewlines(t *testing.T) {
	t.Parallel()
	s, read := escapedKB(t)
	dry := repairCall(t, s, `{"check":"*"}`)
	for _, e := range dry["checks"].([]any) {
		if e.(map[string]any)["check"] == "escaped_newlines" {
			t.Fatalf("planned by *: %v", dry)
		}
	}
	repairCall(t, s, `{"check":"*","dry_run":false}`)
	// Other checks may touch the page (its heading); its literal breaks stay.
	if !strings.Contains(read("ops/esc"), `\n\n## Setup\n`) {
		t.Fatalf("* unescaped the page:\n%s", read("ops/esc"))
	}
	listed := repairCall(t, s, `{"check":["escaped_newlines"]}`)
	if listed["planned_total_all"].(float64) != 1 {
		t.Fatalf("named in a list: %v", listed)
	}
	res := callTool(t, s, "kb_repair", `{"check":"nope"}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "escaped_newlines (only when named)") {
		t.Fatalf("unknown-check error: %v", res.Content)
	}
}

// AC-write-guards-4: no write applies the fix by itself.
func TestEscapedNewlinesIsNotRepairedOnWrite(t *testing.T) {
	t.Parallel()
	for _, c := range repairOnWriteChecks() {
		if c == "escaped_newlines" {
			t.Fatal("in repairOnWriteChecks")
		}
	}
	for _, c := range lint.AutoRepairChecks() {
		if c == "escaped_newlines" {
			t.Fatal("auto repair")
		}
	}
}
