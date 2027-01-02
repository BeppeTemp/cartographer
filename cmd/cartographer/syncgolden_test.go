package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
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
	// The bytes written, as digests. .cartographer.yaml is left out: the plan
	// changes its form, which the realignment tests pin.
	files := treeSnapshot(t, dir)
	stamp := regexp.MustCompile(`"at": "[^"]*"`)
	var digests strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if name == clientconfig.FileName {
			continue
		}
		sum := sha256.Sum256([]byte(stamp.ReplaceAllString(clean(files[name]), `"at": "AT"`)))
		fmt.Fprintf(&digests, "%s %x\n", filepath.ToSlash(name), sum[:8])
	}
	// The hook registration and script differ per platform.
	if got := digests.String(); runtime.GOOS != "windows" && got != goldenSyncFiles {
		t.Errorf("files changed:\n%s", got)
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

// The state file's digest moved with AC-no-lost-data-4: a sole server that is
// not sent a token is recorded in sole_server too, so that a hand-rename of it
// still leaves a departed entry for the cleanup to find.
const goldenSyncFiles = `.cartographer-created.json 94b1be7b7d370529
.cartographer-machine.json 3e1721ada2301e34
.cartographer-state.json 0a65714807b2616a
.cartographer-sync.lock.json 3383fe22639d2af3
.claude.json 040ce8e62564e3b0
.claude/hooks/cartographer-bootstrap/bootstrap.sh 64a4698eb55384e2
.claude/hooks/cartographer-bootstrap/hook.json f9b809f04605d8ed
.claude/hooks/cartographer-write-findings/hook.json 078fd581d5b06d61
.claude/hooks/cartographer-write-findings/write-findings.sh e225de01f62d9e32
.claude/settings.json 65215589f2c735f0
.claude/skills/skill-one/SKILL.md 36fd5bd23b800a95
.claude/skills/skill-one/SOURCE.env 2a56d9738f57e625
.claude/skills/skill-two/SKILL.md bfcd7270b0e7e961
.claude/skills/skill-two/SOURCE.env 88c43271b0a4c772
`
