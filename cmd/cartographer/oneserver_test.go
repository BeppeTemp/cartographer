package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// What is stored under <server>/<kb> still applies once the other server left,
// however it left.
func TestSync_QualifiedSettingsOutliveTheOtherServer(t *testing.T) {
	for name, leave := range map[string]func(t *testing.T, dir string){
		"disconnect": func(t *testing.T, dir string) {
			withStdout(t, func() {
				if code := cmdDisconnect([]string{"--server", "s1"}); code != 0 {
					t.Fatalf("disconnect: exit %d", code)
				}
			})
		},
		"by hand": func(t *testing.T, dir string) { dropServer(t, dir, "s1") },
	} {
		t.Run(name, func(t *testing.T) {
			a, b := newPullFixture(t, nil, "shared"), newPullFixture(t, nil, "shared")
			a.url, b.url, b.skill = a.url+"/mcp", b.url+"/mcp", "other"
			dir, _ := fleetSync(t, a, b)
			sync := syncCommand(t, dir)
			editConfig(t, dir, func(c *clientconfig.Config) {
				off := false
				c.KBOptions = map[string]clientconfig.KBOption{"s2/shared": {Artifacts: &off}}
				c.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"s2/shared"}, KBsSet: true}}
			})
			wantSynced(t, sync)
			leave(t, dir)
			wantSynced(t, sync)
			if found, _ := filepath.Glob(filepath.Join(dir, ".claude", "skills", "tool*")); len(found) > 0 {
				t.Errorf("artifacts: false installed %v", found)
			}
			// read needs a routed server to sync, which the fixture is not.
			editConfig(t, dir, func(c *clientconfig.Config) {
				o := c.KBOptions["s2/shared"]
				o.Access = clientconfig.KBAccessRead
				c.KBOptions["s2/shared"] = o
			})
			for _, kb := range []string{"shared", "s2/shared"} {
				out := withStdout(t, func() { run([]string{"client", "kb", kb}) })
				if !strings.Contains(out, "read") || !strings.Contains(out, "false") {
					t.Errorf("client kb %s:\n%s", kb, out)
				}
			}
		})
	}
}

// Only what a person types forgets who had a bare name, and the bind that takes
// it from another server says so.
func TestConnect_KeepsTheOwnerOfABareName(t *testing.T) {
	a, b, dir, sync := boundNotes(t)
	c := newPullFixture(t, nil, "kb-c")
	b.set(func() { b.kbs = []string{"notes"} })
	// The ordinary setup: the new server already lists the name.
	// Both serve it, so the connect's sync holds claude.
	_, _ = connectServer(dir, "s3", c.url+"/mcp", true)
	if got := loadFor(t, dir).BoundAt["notes"]; got != "s1" {
		t.Fatalf("after connect the owner of notes = %q, want s1", got)
	}
	// The move, and an unrelated connect over it.
	a.set(func() { a.kbs = []string{"kb-a"} })
	wantHeld(t, sync, "(for every provider)")
	_, _ = connectServer(dir, "s3", c.url+"/mcp", false)
	wantHeld(t, sync, "was served by s1")
	var out string
	out = withStdout(t, func() { run([]string{"client", "bind", "claude", "notes"}) })
	if !strings.Contains(out, "notes is now taken from s2") || strings.Contains(out, "already bound") {
		t.Errorf("bind:\n%s", out)
	}
	wantSynced(t, sync)
}

// With one server left, connect honours the hold as sync does.
func TestConnect_OneServerHonoursTheHold(t *testing.T) {
	a, b, dir, sync := boundNotes(t)
	a.set(func() { a.kbs = []string{"kb-a"} })
	b.set(func() { b.kbs = []string{"notes"} })
	dropServer(t, dir, "s1")
	wantHeld(t, sync, "was served by s1")
	out, err := connectServer(dir, "s2", b.url, false)
	if err == nil || !strings.Contains(err.Error(), "was served by s1") {
		t.Errorf("connect = %v\n%s", err, out)
	}
	if found, _ := filepath.Glob(filepath.Join(dir, ".claude", "skills", "other*")); len(found) > 0 {
		t.Errorf("installed %v", found)
	}
	// Typed, the name is taken from the server that has it now.
	if out, err := connectServer(dir, "s2", b.url, false, "notes"); err != nil {
		t.Fatal(err, out)
	}
	wantSynced(t, sync)
}

// The first connect records who has each bare name.
func TestConnect_FirstRecordsTheOwner(t *testing.T) {
	a := newPullFixture(t, nil, "notes")
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	if out, err := connectServer(dir, "s1", a.url+"/mcp", false, "notes"); err != nil {
		t.Fatal(err, out)
	}
	if got := loadFor(t, dir).BoundAt["notes"]; got != "s1" {
		t.Errorf("owner of notes = %q", got)
	}
}

func TestDisconnect_RetriedAfterAFailedSaveUnbinds(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that refuses writes")
	}
	_, _, dir, _ := syncedFleet(t)
	providerKBs(t, dir, "kb-a", "kb-b")
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(clientconfig.Path(dir), filepath.Join(locked, "cfg")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(locked, "cfg"), clientconfig.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if code := cmdDisconnect([]string{"--server", "s1"}); code == 0 {
		t.Fatal("the save succeeded")
	}
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if code := cmdDisconnect([]string{"--server", "s1"}); code != 0 {
		t.Fatalf("retry: exit %d", code)
	}
	if got := loadFor(t, dir).Clients["claude"].KBs; len(got) != 1 || got[0] != "kb-b" {
		t.Errorf("bound = %v, want kb-b alone", got)
	}
}

func TestConnect_ANewServerDoesNotTakeALeftoverToken(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	writeTokens(t, dir, map[string]string{"s3": "leftover"})
	t.Setenv("TOKEN_THREE", "")
	var said bytes.Buffer
	_, _ = doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, Name: "s3", ServerURL: c.url + "/mcp",
		AddServer: true, Auth: true, Token: clientconfig.EnvRefToken("TOKEN_THREE"), Out: &said})
	if got := readToken(t, dir, "s3"); got != "" || sawToken(c, "leftover") {
		t.Errorf("s3's file = %q, sent to it: %t\n%s", got, sawToken(c, "leftover"), said.String())
	}
}
