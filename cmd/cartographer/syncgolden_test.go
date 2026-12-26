package main

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// AC-client-multi-server-16: what a single-server sync prints and the files it
// writes, as they were before several servers.
func TestSync_SingleServerOutputUnchanged(t *testing.T) {
	srv := syncPullServer(t, func(kb string) (string, bool) { return syncPullPayload(t, kb, "skill-"+kb), false })
	defer srv.Close()
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	if _, err := runSync(dir, cfg, syncOptions{Streams: syncStreams{Out: &out, Err: &errw}}); err != nil {
		t.Fatal(err)
	}
	clean := strings.NewReplacer(srv.URL, "URL", dir, "DIR").Replace
	t.Logf("STDOUT\n%sSTDERR\n%s", clean(out.String()), clean(errw.String()))
	files := treeSnapshot(t, dir)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		t.Logf("FILE %s\n%s", clean(name), clean(files[name]))
	}
	if got := clean(out.String()); got != goldenSyncOut {
		t.Errorf("stdout changed:\n%q", got)
	}
	if got := clean(errw.String()); got != goldenSyncErr {
		t.Errorf("stderr changed:\n%q", got)
	}
}

const goldenSyncOut = `wrote MCP entry cartographer-one
wrote MCP entry cartographer-two
updated known_kbs: (none) → one, two
one mounted: added for claude
two mounted: added for claude
[claude] wrote .claude/skills/skill-one/SKILL.md
[claude] wrote .claude/skills/skill-one/SOURCE.env
[claude] wrote .claude/skills/skill-two/SKILL.md
[claude] wrote .claude/skills/skill-two/SOURCE.env
this sync widened what is bound: 2 KB(s) mounted; review with cartographer status
synced to revision e2e5503eb72d37b7be92f7496b4b888b35003ec0bff3db0a8293bd0f856c8810
`

const goldenSyncErr = ""
