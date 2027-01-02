package main

import (
	"bytes"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// connectServer runs a connect of claude against one server of dir's list.
func connectServer(dir, name, url string, add bool, kbs ...string) (string, error) {
	var out bytes.Buffer
	_, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, Name: name, ServerURL: url,
		AddServer: add, KBs: kbs, Out: &out})
	return out.String(), err
}

// connectServerAuthed is connectServer with authentication on, so the server it
// connects to has a token of its own and a variable to name.
func connectServerAuthed(dir, name, url string, add bool) (string, error) {
	var out bytes.Buffer
	_, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, Name: name, ServerURL: url,
		AddServer: add, Auth: true, Token: "${CARTOGRAPHER_TEST_TOKEN}", Out: &out})
	return out.String(), err
}

func loadFor(t *testing.T, dir string) *clientconfig.Config {
	t.Helper()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// AC-client-multi-server-18
func TestConnect_ServerNameNotInListAdds(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	out, err := connectServer(dir, "s3", c.url+"/mcp", true)
	if err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, out, "added server s3 ("+c.url+"/mcp)")
	wantAll(t, readAll(t, dir), "tool-kb-a", "tool-kb-b", "tool-kb-c")
	if got := loadFor(t, dir).ServerNames(); strings.Join(got, " ") != "s1 s2 s3" {
		t.Errorf("servers = %v", got)
	}
	// An existing name updates its entry.
	moved := newPullFixture(t, nil, "kb-c")
	if out, err = connectServer(dir, "s3", moved.url+"/mcp", false); err != nil {
		t.Fatal(err, out)
	}
	view, err := loadFor(t, dir).ForServer("s3")
	if err != nil || view.ServerURL != moved.url+"/mcp" || len(view.ServerNames()) != 3 || strings.Contains(out, "added server") {
		t.Errorf("update: %v %v\n%s", view, err, out)
	}
}

// AC-client-multi-server-18
func TestConnect_NoServerNameTargetsFirst(t *testing.T) {
	cfg := twoServers(&pullFixture{url: "http://127.0.0.1:1/mcp"}, &pullFixture{url: "http://127.0.0.1:2/mcp"})
	view, add, err := connectTarget(cfg, "", "", false)
	if err != nil || add || view.ServerName != "s1" {
		t.Fatal(view, add, err)
	}
	cfg.Servers = cfg.Servers[:1]
	if _, add, err = connectTarget(cfg, "", "http://127.0.0.1:9/mcp", true); err != nil || add {
		t.Errorf("a sole server still moves: %v %v", add, err)
	}
}

// AC-client-multi-server-18
func TestConnect_SeveralServersNoNameIsError(t *testing.T) {
	cfg := twoServers(&pullFixture{url: "http://127.0.0.1:1/mcp"}, &pullFixture{url: "http://127.0.0.1:2/mcp"})
	_, _, err := connectTarget(cfg, "", "http://127.0.0.1:9/mcp", true)
	if err == nil {
		t.Fatal("accepted")
	}
	wantAll(t, err.Error(), "s1, s2", "--server-name <name>")
}

func TestConnect_LeavesTheOtherServersAlone(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b", "kb-x")
	dir, run := fleetSync(t, a, b)
	cfg := loadFor(t, dir)
	if err := cfg.Bind("claude", "kb-a"); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	if out, err := connectServer(dir, "s2", b.url+"/mcp", false, "kb-x"); err != nil {
		t.Fatal(err, out)
	}
	bound, _ := loadFor(t, dir).BoundOwnKBs("claude")
	if strings.Join(bound, " ") != "kb-a kb-x" {
		t.Errorf("bound = %v", bound)
	}
	got := readAll(t, dir)
	wantAll(t, got, "tool-kb-a", "tool-kb-x")
	if strings.Contains(got, "tool-kb-b") {
		t.Error("a KB outside the binding arrived")
	}
}

func TestConnect_NeverSavesAListThatDoesNotLoad(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	before := treeSnapshot(t, dir)
	for name, url := range map[string]string{"s3": a.url, "S1": "http://127.0.0.1:1/mcp"} {
		if out, err := connectServer(dir, name, url, true); err == nil {
			t.Errorf("%s accepted: %s", name, out)
		}
	}
	after := treeSnapshot(t, dir)
	delete(before, ".cartographer.lock")
	delete(after, ".cartographer.lock")
	if !maps.Equal(before, after) {
		t.Error("a refused connect wrote")
	}
}

// AC-no-lost-data-11
// A name that differs from a listed one only in case is refused, for the two
// would share a token variable. A file left under that name by a killed run is
// not the listed server's — on a filesystem that folds case it is its token —
// and a refused entry changes no file: the removal waits for the entry to be
// accepted.
func TestConnect_ANameDifferingOnlyInCaseKeepsEveryTokenFile(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	const listed, left = "secret-of-s1", "left-by-a-killed-run"
	if err := clientconfig.WriteServerToken(dir, "s1", listed); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.WriteServerToken(dir, "S1", left); err != nil {
		t.Fatal(err)
	}
	// A filesystem that folds case holds the two names as one file, so the two
	// writes leave one value there and the other nowhere: what the files hold is
	// read from the disk and not taken from the two calls. Where the names are
	// two files, that reading is the two values written.
	before := map[string]string{}
	for _, server := range []string{"s1", "S1"} {
		tok, rerr := clientconfig.ReadServerToken(dir, server)
		if rerr != nil {
			t.Errorf("the token file of %s: %v", server, rerr)
		}
		before[server] = tok
	}
	if got := before["s1"]; got != listed && got != left {
		t.Errorf("before the command the token file of s1 holds neither of the two written tokens: %q", got)
	}
	if before["s1"] != before["S1"] && (before["s1"] != listed || before["S1"] != left) {
		t.Errorf("before the command the two token files do not hold %q and %q: s1 %q, S1 %q",
			listed, left, before["s1"], before["S1"])
	}
	out, err := connectServer(dir, "S1", c.url+"/mcp", true)
	if err == nil {
		t.Fatalf("S1 was accepted: %s", out)
	}
	wantAll(t, err.Error(), `"S1"`, "only in case")
	for server, want := range before {
		if got, rerr := clientconfig.ReadServerToken(dir, server); rerr != nil || got != want {
			t.Errorf("the token file of %s is %q after the refused connect and was %q before it, %v",
				server, got, want, rerr)
		}
	}
}

// renamedServerDir is a directory whose second server was renamed by hand in
// .cartographer.yaml to listed and has not been synced since: the state file
// still names it by old, so the renamed server reads the token file under that
// old name and no other file holds its token. It returns the directory and the
// old name, and the token is "secret-two".
func renamedServerDir(t *testing.T, a, b *pullFixture, listed, old string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := twoServers(a, b)
	cfg.Servers[1].Name = old
	cfg.Agents = []string{"claude"}
	cfg.Servers[0].Auth, cfg.Servers[1].Auth, cfg.Auth = false, false, false
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.WriteServerToken(dir, old, "secret-two"); err != nil {
		t.Fatal(err)
	}
	// The rename is in the file a person edits; the state file keeps the old
	// name until a sync saves the config.
	raw, err := os.ReadFile(clientconfig.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.ReplaceAll(string(raw), old, listed)
	if edited == string(raw) {
		t.Fatalf("nothing named %q in %s to rename", old, clientconfig.Path(dir))
	}
	if err := os.WriteFile(clientconfig.Path(dir), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadFor(t, dir).TokenFileFrom(listed); got != old {
		t.Fatalf("TokenFileFrom(%s) = %q, want %q", listed, got, old)
	}
	return dir, old
}

// AC-no-lost-data-12
// A server renamed by hand and not yet synced reads the token file under its old
// name, so adding a server under that name costs it the token: the command is
// refused, naming the file and the server that reads it, and nothing is written.
// A sync names the file after the server that reads it now, and the same command
// then adds the server.
func TestConnect_AServerUnderTheOldNameOfARenamedOne(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, old := renamedServerDir(t, a, b, "s2", "s2-old")
	out, err := connectServer(dir, old, c.url+"/mcp", true)
	if err == nil {
		t.Fatalf("%s was accepted: %s", old, out)
	}
	wantAll(t, err.Error(), clientconfig.ServerTokenPath(dir, old), "s2", "cartographer sync")
	if got, rerr := clientconfig.ReadServerToken(dir, old); rerr != nil || got != "secret-two" {
		t.Errorf("the token s2 reads holds %q, %v", got, rerr)
	}
	if _, rerr := os.Lstat(clientconfig.ServerTokenPath(dir, "s2")); !os.IsNotExist(rerr) {
		t.Errorf("a second token file appeared: %v", rerr)
	}
	var sync bytes.Buffer
	cfg := loadFor(t, dir)
	if _, serr := runSync(dir, cfg, syncOptions{Streams: syncStreams{Out: &sync, Err: &sync}}); serr != nil {
		t.Fatal(serr, sync.String())
	}
	if got, rerr := clientconfig.ReadServerToken(dir, "s2"); rerr != nil || got != "secret-two" {
		t.Errorf("after the sync the token of s2 holds %q, %v", got, rerr)
	}
	if out, err = connectServer(dir, old, c.url+"/mcp", true); err != nil {
		t.Fatalf("the same command after the sync: %v\n%s", err, out)
	}
	if got := strings.Join(loadFor(t, dir).ServerNames(), " "); !strings.Contains(got, old) {
		t.Errorf("servers = %s", got)
	}
	if got, rerr := clientconfig.ReadServerToken(dir, "s2"); rerr != nil || got != "secret-two" {
		t.Errorf("the renamed server lost its token: %q, %v", got, rerr)
	}
}

// AC-no-lost-data-12
// The old name of a renamed server is not read only as it is spelled: where a
// filesystem folds case, the file under a name differing from it only in case is
// the same file, so adding that name is refused as well, naming the server that
// reads the file. Where case is not folded the refusal costs a sync and nothing
// else: the token stays where it is and the command writes no file.
func TestConnect_ANameDifferingOnlyInCaseFromTheOldNameOfARenamedOne(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, old := renamedServerDir(t, a, b, "two", "s2")
	before := treeSnapshot(t, dir)
	// What the path S2 names before the command: where a filesystem folds case
	// it is the renamed server's own token file, which is there and must hold
	// the same token after the refused connect; where case is not folded no
	// file is there and none may appear. What the file holds is read from the
	// disk and not taken from the platform.
	s2Before, serr := clientconfig.ReadServerToken(dir, "S2")
	if serr != nil {
		t.Fatal(serr)
	}
	out, err := connectServer(dir, "S2", c.url+"/mcp", true)
	if err == nil {
		t.Fatalf("S2 was accepted: %s", out)
	}
	wantAll(t, err.Error(), clientconfig.ServerTokenPath(dir, "S2"), "two", "cartographer sync")
	if got, rerr := clientconfig.ReadServerToken(dir, old); rerr != nil || got != "secret-two" {
		t.Errorf("the token the renamed server reads holds %q, %v", got, rerr)
	}
	if got, rerr := clientconfig.ReadServerToken(dir, "S2"); rerr != nil || got != s2Before {
		t.Errorf("the token file named after S2 holds %q after the refused connect and held %q before it, %v",
			got, s2Before, rerr)
	}
	after := treeSnapshot(t, dir)
	delete(before, ".cartographer.lock")
	delete(after, ".cartographer.lock")
	if !maps.Equal(before, after) {
		t.Error("a refused connect wrote")
	}
}

// AC-no-lost-data-13
// A token file a killed run left under a name the connect adds is removed, and
// the removal says which file went and which variable the server reads, so the
// person knows what an unattended run needs. The token itself is not printed.
func TestConnect_NamesTheTokenFileItRemoves(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	t.Setenv("CARTOGRAPHER_TEST_TOKEN", "secret-of-the-server-added")
	const left = "secret-left-in-a-killed-run"
	if err := clientconfig.WriteServerToken(dir, "s3", left); err != nil {
		t.Fatal(err)
	}
	out, err := connectServerAuthed(dir, "s3", c.url+"/mcp", true)
	if err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, out, clientconfig.ServerTokenPath(dir, "s3"), "$CARTOGRAPHER_TEST_TOKEN")
	if strings.Contains(out, left) {
		t.Error("the output holds the token that was in the file")
	}
	// The warning is the proof the file went: it is written only after the
	// removal. The name is the new server's, so the file comes back with the
	// new server's token and not with the one that was in it.
	if got, rerr := clientconfig.ReadServerToken(dir, "s3"); rerr != nil || got != "secret-of-the-server-added" {
		t.Errorf("the file the warning names holds %q, %v", got, rerr)
	}
}

// AC-no-lost-data-11
// A connect refused after the probe says nothing was written, and the token
// file a kill left under the name the connect adds is not touched: the removal
// waits for the refusal it would contradict to be behind it, and the probe
// never reads the leftover as the new server's token.
func TestConnect_ARefusedConnectLeavesTheLeftoverTokenAlone(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	// The probe's file fallback reads the real home, so the leftover has to sit
	// where the probe looks for it.
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	const left = "secret-left-in-a-killed-run"
	writeTokens(t, dir, map[string]string{"s3": left})
	t.Setenv("TOKEN_THREE", "")
	var said bytes.Buffer
	_, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, Name: "s3", ServerURL: c.url + "/mcp",
		AddServer: true, Auth: true, Token: clientconfig.EnvRefToken("TOKEN_THREE"), KBs: []string{"nosuchkb"}, Out: &said})
	if err == nil || !strings.Contains(err.Error(), "nosuchkb") {
		t.Fatalf("the connect was refused for another reason, or not at all: %v\n%s", err, said.String())
	}
	if got := readToken(t, dir, "s3"); got != left {
		t.Errorf("the refused connect left s3's token file holding %q", got)
	}
	if sawToken(c, left) {
		t.Error("the probe sent the leftover token to the server being added")
	}
}

// The probe of a server being added reads no token file under its name: a
// leftover of a killed run, or the token of a listed server after a rename, is
// not the new server's, and the interactive form probes before doConnect's
// guard runs. The variable is still named, so a 401 says which one to set.
func TestConnect_ProbeOfAnAddedServerReadsNoTokenFile(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	// The probe's file fallback reads the real home, so the leftover has to sit
	// where the probe looks for it.
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	const left = "secret-left-in-a-killed-run"
	writeTokens(t, dir, map[string]string{"s3": left})
	t.Setenv("TOKEN_THREE", "")
	opts := connectOptions{Providers: []string{"claude"}, Dir: dir, Name: "s3", ServerURL: c.url + "/mcp",
		AddServer: true, Auth: true, Token: clientconfig.EnvRefToken("TOKEN_THREE")}
	if _, err := probeServer(opts); err != nil {
		t.Fatal(err)
	}
	if _, err := connectFacts(opts); err != nil {
		t.Fatal(err)
	}
	if len(c.seen) == 0 {
		t.Fatal("the probe never reached the server")
	}
	if sawToken(c, left) {
		t.Errorf("s3 received %q", c.seen)
	}
}

// dryRunAdd is two synced servers, a token file left under s3 in the home, which
// is where it is looked for, and the options of a dry run that adds s3 with
// authentication on.
func dryRunAdd(t *testing.T) (dir, left string, b, c *pullFixture, opts connectOptions) {
	t.Helper()
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	left = "secret-left-in-a-killed-run"
	writeTokens(t, dir, map[string]string{"s3": left})
	opts = connectOptions{Providers: []string{"claude"}, Dir: dir, Name: "s3", ServerURL: c.url + "/mcp",
		AddServer: true, Auth: true, Token: clientconfig.EnvRefToken("TOKEN_THREE"), DryRun: true, Out: &bytes.Buffer{}}
	return dir, left, b, c, opts
}

// AC-token-file-own-server-1
func TestConnect_DryRunOfAnAddedServerReadsNoTokenFile(t *testing.T) {
	dir, left, _, c, opts := dryRunAdd(t)
	t.Setenv("TOKEN_THREE", "")
	_, dryErr := doConnect(opts)
	if dryErr == nil {
		t.Fatal("the dry run ended with no error")
	}
	wantAll(t, dryErr.Error(), "TOKEN_THREE")
	if sawToken(c, left) {
		t.Errorf("s3 received %q", c.seen)
	}
	if got, err := clientconfig.ReadServerToken(dir, "s3"); err != nil || got != left {
		t.Errorf("the dry run changed the file: %q, %v", got, err)
	}
	opts.DryRun = false
	_, realErr := doConnect(opts)
	if realErr == nil || !strings.HasPrefix(realErr.Error(), dryErr.Error()) {
		t.Errorf("real run: %v\ndry run: %v", realErr, dryErr)
	}
}

// AC-token-file-own-server-2
func TestConnect_DryRunOfAnAddedServerUsesItsVariable(t *testing.T) {
	_, left, _, c, opts := dryRunAdd(t)
	t.Setenv("TOKEN_THREE", "token-three")
	if _, err := doConnect(opts); err != nil {
		t.Fatal(err)
	}
	if !sawToken(c, "token-three") || sawToken(c, left) {
		t.Errorf("s3 received %q", c.seen)
	}
}

// AC-token-file-own-server-3
func TestConnect_AListedServerStillReadsItsTokenFile(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("TOKEN_TWO", "")
	editConfig(t, dir, func(cfg *clientconfig.Config) {
		cfg.Servers[1].Auth, cfg.Servers[1].Token = true, clientconfig.EnvRefToken("TOKEN_TWO")
	})
	writeTokens(t, dir, map[string]string{"s2": "token-of-the-file"})
	for name, do := range map[string]func() (string, error){
		"connect": func() (string, error) {
			var out bytes.Buffer
			_, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, Name: "s2", ServerURL: b.url + "/mcp",
				Auth: true, Token: clientconfig.EnvRefToken("TOKEN_TWO"), Out: &out})
			return out.String(), err
		},
		"sync": run,
	} {
		b.set(func() { b.seen = nil })
		if out, err := do(); err != nil {
			t.Fatal(name, err, out)
		}
		if !sawToken(b, "token-of-the-file") {
			t.Errorf("%s: s2 received %q", name, b.seen)
		}
	}
}

// AC-token-file-own-server-5
func TestSync_ARenameOnlyInCaseKeepsTheTokenFile(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, _ := renamedServerDir(t, a, b, "S2", "s2")
	for i := range 2 {
		syncListed(t, dir)
		if got, err := clientconfig.ReadServerToken(dir, "S2"); err != nil || got != "secret-two" {
			t.Fatalf("after sync %d the token of S2 is %q, %v", i+1, got, err)
		}
	}
}

// AC-token-file-own-server-6
func TestSync_ARenameMovesTheTokenFile(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, old := renamedServerDir(t, a, b, "other", "s2")
	syncListed(t, dir)
	if got, err := clientconfig.ReadServerToken(dir, "other"); err != nil || got != "secret-two" {
		t.Errorf("the token of other is %q, %v", got, err)
	}
	if _, err := os.Lstat(clientconfig.ServerTokenPath(dir, old)); !os.IsNotExist(err) {
		t.Errorf("a file is left under the old name: %v", err)
	}
}

func syncListed(t *testing.T, dir string) {
	t.Helper()
	var out bytes.Buffer
	if _, err := runSync(dir, loadFor(t, dir), syncOptions{Streams: syncStreams{Out: &out, Err: &out}}); err != nil {
		t.Fatal(err, out.String())
	}
}
