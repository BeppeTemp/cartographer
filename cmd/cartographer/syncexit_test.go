package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func syncExitFixture(t *testing.T, agents ...string) string {
	t.Helper()
	srv := multiKBServer(t, `{"status":"ok","version":"9","kbs":[{"name":"alpha"}]}`)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: agents, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	return dir
}

func syncCode(t *testing.T, args ...string) (code int, stderr string) {
	t.Helper()
	stderr = withStderr(t, func() { withStdout(t, func() { code = cmdSync(args) }) })
	return code, stderr
}

// #2099: a write the guard refused is not a clean sync. connect exits 3 for the
// same refusal (D1722); a dry run writes nothing and reports none.
func TestCmdSync_ARefusedMCPEntryExits3(t *testing.T) {
	dir := syncExitFixture(t, "opencode")
	symlinkedOpenCodeDir(t, dir)
	code, stderr := syncCode(t, "--dry-run")
	if code != 0 {
		t.Errorf("--dry-run = %d, want 0 (stderr %q)", code, stderr)
	}
	code, stderr = syncCode(t)
	if code != exitPartiallyConnected {
		t.Fatalf("sync = %d, want %d (stderr %q)", code, exitPartiallyConnected, stderr)
	}
	if !strings.Contains(stderr, "sync refused to write: opencode (MCP entry skipped)") {
		t.Errorf("stderr = %q, want the line naming provider and part", stderr)
	}
}

func TestCmdSync_ACleanSyncExits0(t *testing.T) {
	syncExitFixture(t, "claude")
	if code, stderr := syncCode(t); code != 0 {
		t.Errorf("sync = %d, want 0 (stderr %q)", code, stderr)
	}
}

// AC-refusals-name-their-cause-1
func TestSyncRefusedExit_NamesTheCause(t *testing.T) {
	skill := contract.Artifact{Kind: "skill", Name: "s", Source: "kb:kb-a"}
	rules := contract.Artifact{Kind: "instructions", Name: "i", Source: "kb:kb-a"}
	applied := map[string]provisioning.AppliedResult{"claude": {
		Refused:     []contract.Artifact{skill, rules},
		RefusedCopy: []contract.Artifact{skill},
	}}
	copies := filepath.Join(t.TempDir(), "copies")
	var w strings.Builder
	code := syncRefusedExit(&w, syncResult{Applied: applied, Refused: skippedParts(nil, nil, applied), BackupDir: copies})
	want := "Error: sync refused to write: claude (skills skipped) (the edited files could not be copied: close the program that holds them, or check space and write access in " + copies + ", then sync again)\n" +
		"Error: sync refused to write: claude (instructions skipped)\n"
	if code != exitPartiallyConnected || w.String() != want {
		t.Errorf("exit %d, lines %q, want %q", code, w.String(), want)
	}
}

// A refused instructions write (a symlinked CLAUDE.md, no allow list) reaches
// syncResult.Refused and from there the exit code.
func TestSyncRefusedExit_ARefusedInstructionsWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(t.TempDir(), "CLAUDE.md")
	if err := os.WriteFile(real, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, ".claude", "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	m := instructionsManifest("kb-a", "body\n")
	applied, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", false, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := syncResult{Applied: applied, Refused: skippedParts(nil, nil, applied)}
	var w strings.Builder
	if code := syncRefusedExit(&w, res); code != exitPartiallyConnected {
		t.Fatalf("exit = %d, want %d (applied %+v)", code, exitPartiallyConnected, applied["claude"])
	}
	if !strings.Contains(w.String(), "claude (instructions") {
		t.Errorf("line = %q", w.String())
	}
	var none strings.Builder
	if code := syncRefusedExit(&none, syncResult{}); code != 0 || none.Len() != 0 {
		t.Errorf("clean result: exit %d, line %q", code, none.String())
	}
}

// #2453: the end marker Codex's rewrite leaves alone below an unrelated table,
// with Cartographer's table moved to the end: sync removes the lone line, adopts
// the table and writes the block; a second sync changes nothing.
func TestCmdSync_HealsALoneMarkerLeftByCodex(t *testing.T) {
	dir := syncExitFixture(t, "codex")
	cfgPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	shape := "[projects.\"/home/user/a\"]\ntrust_level = \"trusted\"\n# cartographer:mcp:end\n\n" +
		"[projects.\"/home/user/b\"]\ntrust_level = \"trusted\"\n\n[mcp_servers.wiki]\nurl = \"http://old.example.com/mcp\"\n"
	if err := os.WriteFile(cfgPath, []byte(shape), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stderr := syncCode(t); code != 0 {
		t.Fatalf("sync = %d, want 0 (stderr %q)", code, stderr)
	}
	first, _ := os.ReadFile(cfgPath)
	if n := strings.Count(string(first), "[mcp_servers.wiki]"); n != 1 || strings.Count(string(first), "# cartographer:mcp:end") != 1 ||
		!strings.Contains(string(first), "# cartographer:mcp:begin") || strings.Contains(string(first), "old.example.com") {
		t.Fatalf("not healed:\n%s", first)
	}
	if code, stderr := syncCode(t); code != 0 {
		t.Fatalf("second sync = %d (stderr %q)", code, stderr)
	}
	if again, _ := os.ReadFile(cfgPath); string(again) != string(first) {
		t.Errorf("second sync changed the file:\n%s", again)
	}
}

// #2422: a config whose marker block lost its begin line is refused for that
// reason; the final line must not send the operator after a link.
func TestCmdSync_ACorruptedMarkerBlockIsNotBlamedOnASymlink(t *testing.T) {
	dir := syncExitFixture(t, "codex")
	cfgPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Two end lines: a lone one would be repaired (#2453).
	if err := os.WriteFile(cfgPath, []byte("model = \"x\"\n# cartographer:mcp:end\n# cartographer:mcp:end\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stderr := syncCode(t)
	if code != exitPartiallyConnected {
		t.Fatalf("sync = %d, want %d (stderr %q)", code, exitPartiallyConnected, stderr)
	}
	if strings.Contains(stderr, "allow_symlinks") {
		t.Errorf("stderr = %q, want no symlink hint", stderr)
	}
	if !strings.Contains(stderr, "sync refused to write: codex (MCP entry skipped) (fix the markers by hand") {
		t.Errorf("stderr = %q, want the markers hint", stderr)
	}
}
