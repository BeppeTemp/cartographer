package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

func sawToken(f *pullFixture, token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.seen, func(line string) bool { return strings.Contains(line, token) })
}

// The first server's token never reaches a server being added.
func TestConnect_AddedServerIsProbedWithItsOwnToken(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	t.Setenv("CARTOGRAPHER_TOKENS", "token-one")
	t.Setenv("THIRD_TOKEN", "token-three")
	editConfig(t, dir, func(cfg *clientconfig.Config) {
		cfg.Auth, cfg.Token, cfg.Servers[0].Auth, cfg.Servers[0].Token = true, "token-one", true, "token-one"
	})
	c.set(func() { c.unlisted = true })
	opts := connectOptions{Providers: []string{"claude"}, Dir: dir, Name: "s3", ServerURL: c.url + "/mcp", AddServer: true,
		Auth: true, Token: "${THIRD_TOKEN}", KBs: []string{kbSelectionAll}, DryRun: true, Out: &strings.Builder{}}
	_, _ = doConnect(opts)
	_, _ = probeServer(opts)
	if len(c.seen) == 0 || sawToken(c, "token-one") {
		t.Errorf("s3 received %q", c.seen)
	}

	// The form: another url typed over the first server's is no probe of it.
	loaded := loadFor(t, dir)
	form := connectOptions{Dir: dir, Name: "s1", ServerURL: c.url + "/mcp", Auth: true, Token: loaded.Token}
	if _, err := formTarget(loaded, form, false); err == nil || !strings.Contains(err.Error(), "--server-name <name>") {
		t.Errorf("form with no name: %v", err)
	}
	form.Name = "s3"
	got, err := formTarget(loaded, form, false)
	if err != nil || !got.AddServer || got.Token == loaded.Token {
		t.Fatalf("form adding s3: %+v %v", got, err)
	}
	c.mu.Lock()
	c.seen = nil
	c.mu.Unlock()
	_, _ = probeServer(got)
	if len(c.seen) == 0 || sawToken(c, "token-one") {
		t.Errorf("s3 received %q from the form", c.seen)
	}
}

func TestConnect_AddedServerListingAQualifiedNameIsRefused(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "s1/kb-a")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	before := readFile(t, clientconfig.Path(dir))
	out, err := connectServer(dir, "s3", c.url+"/mcp", true)
	if err == nil || !strings.Contains(err.Error(), "not a plain name") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if got := readFile(t, clientconfig.Path(dir)); got != before {
		t.Errorf("the client file changed:\n%s", got)
	}
}

func TestConnect_AddedServerURLIsStoredWithoutUserinfo(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	url := strings.Replace(c.url, "http://", "http://user:s3cret@", 1) + "/mcp"
	out, err := connectServer(dir, "s3", url, true)
	if err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, out, "added server s3 ("+c.url+"/mcp)")
	if state := readFile(t, clientconfig.StatePath(dir)); strings.Contains(out+state, "s3cret") {
		t.Errorf("the password is kept or printed:\n%s\n%s", out, state)
	}
	s := serversStatus(t, dir)
	if len(s.Servers) != 3 || slices.ContainsFunc(s.Servers, func(v statusServer) bool { return strings.Contains(v.URL, "s3cret") }) {
		t.Errorf("status servers = %+v", s.Servers)
	}
}

func readToken(t *testing.T, dir, server string) string {
	t.Helper()
	token, err := clientconfig.ReadServerToken(dir, server)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func writeTokens(t *testing.T, dir string, tokens map[string]string) {
	t.Helper()
	for server, token := range tokens {
		if err := clientconfig.WriteServerToken(dir, server, token); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDisconnect_FailedSaveNeverMisplacesAToken(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that refuses writes")
	}
	_, _, dir, _ := syncedFleet(t)
	writeTokens(t, dir, map[string]string{"": "token-one", "s2": "token-two"})
	// The client file is a link into a directory that takes no new file.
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
	if got := readToken(t, dir, ""); got == "token-two" {
		t.Errorf("s1, still first, holds the token of s2")
	}
	if got := readToken(t, dir, "s2"); got != "token-two" {
		t.Errorf("s2's file = %q", got)
	}
}

func TestDisconnect_KBMovedSinceTheLastSyncStaysBound(t *testing.T) {
	for name, move := range map[string]func(a *pullFixture){
		"listed":  func(a *pullFixture) { a.kbs = []string{"kb-a", "kb-b"} },
		"skipped": func(a *pullFixture) { a.skipped = []string{"kb-b"} },
	} {
		t.Run(name, func(t *testing.T) {
			a, b, dir, run := syncedFleet(t)
			editConfig(t, dir, func(cfg *clientconfig.Config) {
				for _, kb := range []string{"kb-a", "kb-b"} {
					if err := cfg.Bind("claude", kb); err != nil {
						t.Fatal(err)
					}
				}
			})
			if out, err := run(); err != nil {
				t.Fatal(err, out)
			}
			a.set(func() { move(a) })
			b.set(func() { b.kbs = nil })
			cmdDisconnect([]string{"--server", "s2"})
			if got := loadFor(t, dir).Clients["claude"].KBs; !slices.Contains(got, "kb-b") {
				t.Errorf("binding = %v", got)
			}
		})
	}
}

func TestReconnect_AfterAServerLeftByHand(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	a.url, b.url = a.url+"/mcp", b.url+"/mcp"
	dir, run := fleetSync(t, a, b)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	if out, err := connectServer(dir, "s3", c.url+"/mcp", true); err != nil {
		t.Fatal(err, out)
	}
	providerKBs(t, dir, "kb-a", "kb-c")
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	dropServer(t, dir, "s3")
	before := claudeJSON(t, dir)
	_, err := doReconnect(reconnectOptions{Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "run `cartographer sync` first") {
		t.Fatalf("reconnect = %v", err)
	}
	if got := claudeJSON(t, dir); got != before {
		t.Errorf("the provider was touched:\n%s", got)
	}
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, claudeJSON(t, dir), a.url)
	if _, err := doReconnect(reconnectOptions{Dir: dir}); err != nil {
		t.Errorf("reconnect after the sync: %v", err)
	}
}

// rewriteServers edits the client file's text, as a person would.
func rewriteServers(t *testing.T, dir, old, new string) {
	t.Helper()
	text := readFile(t, clientconfig.Path(dir))
	if !strings.Contains(text, old) {
		t.Fatalf("no %q in\n%s", old, text)
	}
	if err := os.WriteFile(clientconfig.Path(dir), []byte(strings.Replace(text, old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSync_RenamedServerKeepsBindingsOptionsAndToken(t *testing.T) {
	_, _, dir, run := syncedFleet(t)
	editConfig(t, dir, func(cfg *clientconfig.Config) {
		if err := cfg.Bind("claude", "s2/kb-b"); err != nil {
			t.Fatal(err)
		}
		cfg.SetKBArtifacts("s2/kb-b", false)
	})
	writeTokens(t, dir, map[string]string{"s2": "token-two"})
	rewriteServers(t, dir, "name: s2\n", "name: work\n")
	out, err := run()
	if err != nil {
		t.Fatal(err, out)
	}
	cfg := loadFor(t, dir)
	if got := cfg.Clients["claude"].KBs; !slices.Equal(got, []string{"work/kb-b"}) {
		t.Errorf("binding = %v\n%s", got, out)
	}
	if _, old := cfg.KBOptions["s2/kb-b"]; old || cfg.KBArtifacts("work/kb-b") {
		t.Errorf("options = %+v", cfg.KBOptions)
	}
	if readToken(t, dir, "work") != "token-two" || readToken(t, dir, "s2") != "" {
		t.Error("the token file did not move")
	}
}

// A new name with a new url is another server, the first of the list too.
func TestSync_ReplacedFirstServerIsADeparture(t *testing.T) {
	a, _, dir, run := syncedFleet(t)
	providerKBs(t, dir, "s1/kb-a")
	c := newPullFixture(t, nil, "kb-a")
	rewriteServers(t, dir, "name: s1\n", "name: work\n")
	rewriteServers(t, dir, a.url, c.url+"/mcp")
	out, err := run()
	if err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, out, "[s1] no longer in servers", "unbound s1/kb-a")
	if got := loadFor(t, dir).Clients["claude"].KBs; len(got) != 0 {
		t.Errorf("binding = %v", got)
	}
}

func TestServerTokenFiles_FirstDeletedByHandAndFullDisconnect(t *testing.T) {
	_, _, dir, run := syncedFleet(t)
	writeTokens(t, dir, map[string]string{"s2": "token-two"})
	dropServer(t, dir, "s1")
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	if readToken(t, dir, "") != "token-two" || readToken(t, dir, "s2") != "" {
		t.Errorf("unsuffixed = %q, suffixed = %q", readToken(t, dir, ""), readToken(t, dir, "s2"))
	}
	writeTokens(t, dir, map[string]string{"s2": "stale"})
	if code := cmdDisconnect([]string{"claude"}); code != 0 {
		t.Fatal(code)
	}
	if readToken(t, dir, "") != "" || readToken(t, dir, "s2") != "" {
		t.Error("a token file stayed")
	}
}

func TestSync_BareBindingIsNotRePointedToAnotherServer(t *testing.T) {
	a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "kb-b")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	providerKBs(t, dir, "notes")
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	managed := managedSet(t, dir)
	a.set(func() { a.kbs = []string{"kb-a"} })
	b.set(func() { b.kbs = []string{"kb-b", "notes"} })
	for range 2 {
		out, err := run()
		if err == nil {
			t.Fatalf("the provider was not held:\n%s", out)
		}
		wantAll(t, out+err.Error(), "use s1/notes or s2/notes")
		if got := managedSet(t, dir); !slices.Equal(got, managed) {
			t.Errorf("lock entries = %q, want %q", got, managed)
		}
	}
	// What the bridge, call and the KB commands resolve with.
	if _, _, err := loadFor(t, dir).Resolve("notes", map[string][]string{"s2": {"notes"}}); err == nil {
		t.Error("the bare name moved to the other server")
	}
	// Once s1 is gone the binding follows.
	dropServer(t, dir, "s1")
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
}
