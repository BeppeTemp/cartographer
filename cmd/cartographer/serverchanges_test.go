package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"gopkg.in/yaml.v3"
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
	a, b, dir, sync := boundNotes(t)
	managed := managedSet(t, dir)
	a.set(func() { a.kbs = []string{"kb-a"} })
	b.set(func() { b.kbs = []string{"kb-b", "notes"} })
	for range 2 {
		out := wantHeld(t, sync, "served by s1 and is now served by s2")
		if strings.Contains(out, "s1/notes") {
			t.Errorf("a server that no longer has it is suggested:\n%s", out)
		}
		if got := managedSet(t, dir); !slices.Equal(got, managed) {
			t.Errorf("lock entries = %q, want %q", got, managed)
		}
	}
	// What the bridge, call and the KB commands resolve with.
	if _, _, err := loadFor(t, dir).ResolveTyped("notes", map[string][]string{"s2": {"notes"}}); err == nil {
		t.Error("the bare name moved to the other server")
	}
	// The printed command accepts the server that has it now.
	runPrinted(t, wantHeld(t, sync, "client bind claude notes"))
	wantSynced(t, sync)
}

// boundNotes is claude bound to the bare notes, served by s1, synced.
func boundNotes(t *testing.T) (a, b *pullFixture, dir string, sync func() (int, string)) {
	t.Helper()
	a, b = newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "kb-b")
	a.url, b.url, b.skill = a.url+"/mcp", b.url+"/mcp", "other"
	dir, _ = fleetSync(t, a, b)
	sync = syncCommand(t, dir)
	providerKBs(t, dir, "notes")
	wantSynced(t, sync)
	return a, b, dir, sync
}

// syncCommand is `cartographer sync` on dir's client file.
func syncCommand(t *testing.T, dir string) func() (int, string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	return func() (code int, out string) {
		var errOut string
		out = withStdout(t, func() { errOut = withStderr(t, func() { code = cmdSync(nil) }) })
		return code, out + errOut
	}
}

func wantSynced(t *testing.T, sync func() (int, string)) {
	t.Helper()
	if code, out := sync(); code != 0 {
		t.Fatalf("sync: exit %d\n%s", code, out)
	}
}

func wantHeld(t *testing.T, sync func() (int, string), want string) string {
	t.Helper()
	code, out := sync()
	if code == 0 || !strings.Contains(out, want) {
		t.Fatalf("sync: exit %d, want a refusal with %q\n%s", code, want, out)
	}
	return out
}

// runPrinted runs the commands out prints between backticks, in order, up to
// the first alternative.
func runPrinted(t *testing.T, out string) {
	t.Helper()
	_, rest, found := strings.Cut(out, "run `")
	if !found {
		t.Fatalf("no command in\n%s", out)
	}
	rest = "`" + rest
	rest, _, _ = strings.Cut(rest, "`, or ")
	line, _, _ := strings.Cut(rest, "\n")
	parts := strings.Split(line, "`")
	for i := 1; i < len(parts); i += 2 {
		fields := strings.Fields(parts[i])
		for j := range fields {
			fields[j] = strings.Trim(fields[j], "'")
		}
		var code int
		said := withStdout(t, func() { said := withStderr(t, func() { code = run(fields[1:]) }); fmt.Print(said) })
		if code != 0 {
			t.Fatalf("%s: exit %d\n%s", parts[i], code, said)
		}
	}
}

// addServer adds a server to the client file as a person would, above the
// others or below them.
func addServer(t *testing.T, dir string, above bool, entry map[string]any) {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(readFile(t, clientconfig.Path(dir))), &doc); err != nil {
		t.Fatal(err)
	}
	list := doc["servers"].([]any)
	if above {
		doc["servers"] = append([]any{entry}, list...)
	} else {
		doc["servers"] = append(list, entry)
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientconfig.Path(dir), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Each printed remedy ends the hold, a qualified one too, in a list or a folder.
func TestSync_BareBindingRemedies(t *testing.T) {
	t.Run("qualified after unbind", func(t *testing.T) {
		a, b, _, sync := boundNotes(t)
		a.set(func() { a.kbs = []string{"kb-a"} })
		b.set(func() { b.kbs = []string{"kb-b", "notes"} })
		wantHeld(t, sync, "now served by s2")
		for _, args := range [][]string{{"client", "unbind", "claude", "notes"}, {"client", "bind", "claude", "s2/notes"}} {
			var code int
			out := withStdout(t, func() { code = run(args) })
			if code != 0 {
				t.Fatal(args, code, out)
			}
		}
		wantSynced(t, sync)
		wantSynced(t, sync)
	})
	t.Run("a server not heard from", func(t *testing.T) {
		a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "notes")
		a.url, b.url, b.skill = a.url+"/mcp", b.url+"/mcp", "other"
		dir, _ := fleetSync(t, a, b)
		sync := syncCommand(t, dir)
		providerKBs(t, dir, "notes")
		a.set(func() { a.down = true })
		wantHeld(t, sync, "client unbind claude notes")
		for _, args := range [][]string{{"client", "unbind", "claude", "notes"}, {"client", "bind", "claude", "s2/notes"}} {
			var code int
			out := withStdout(t, func() { code = run(args) })
			if code != 0 {
				t.Fatal(args, code, out)
			}
		}
		// The silent server still fails the run; the provider is synced.
		if _, out := sync(); strings.Contains(out, "bound without its server") || !strings.Contains(out, "synced to revision") {
			t.Errorf("still held:\n%s", out)
		}
	})
	t.Run("two serve it", func(t *testing.T) {
		_, b, _, sync := boundNotes(t)
		b.set(func() { b.kbs = []string{"kb-b", "notes"} })
		runPrinted(t, wantHeld(t, sync, "bind s1/notes or s2/notes"))
		wantSynced(t, sync)
	})
	t.Run("folder", func(t *testing.T) {
		a, b, dir, sync := boundNotes(t)
		folder := t.TempDir()
		editConfig(t, dir, func(cfg *clientconfig.Config) {
			if err := cfg.BindWorkspace("claude", folder, []string{"notes"}); err != nil {
				t.Fatal(err)
			}
			cfg.ResetBinding("claude")
		})
		wantSynced(t, sync)
		a.set(func() { a.kbs = []string{"kb-a"} })
		b.set(func() { b.kbs = []string{"kb-b", "notes"} })
		runPrinted(t, wantHeld(t, sync, "workspace bind claude"))
		wantSynced(t, sync)
	})
}

// The owner of a bare name is known from the single server on, through a
// rename and through a departure.
func TestSync_TheOwnerOfABareNameIsNeverForgotten(t *testing.T) {
	t.Run("owner known from the single server", func(t *testing.T) {
		a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "notes")
		a.url, b.url, b.skill = a.url+"/mcp", b.url+"/mcp", "other"
		dir := t.TempDir()
		cfg := &clientconfig.Config{ServerURL: a.url, ServerName: "s1", Agents: []string{"claude"}}
		if err := clientconfig.Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
		sync := syncCommand(t, dir)
		providerKBs(t, dir, "notes")
		wantSynced(t, sync)
		addServer(t, dir, false, map[string]any{"name": "s2", "url": b.url})
		wantHeld(t, sync, "s1/notes or s2/notes")
		a.set(func() { a.kbs = []string{"kb-a"} })
		wantHeld(t, sync, "served by s1 and is now served by s2")
	})
	t.Run("rename", func(t *testing.T) {
		a, b, dir, sync := boundNotes(t)
		// The name moves before the first sync after the rename.
		rewriteServers(t, dir, "name: s1\n", "name: work\n")
		a.set(func() { a.kbs = []string{"kb-a"} })
		b.set(func() { b.kbs = []string{"kb-b", "notes"} })
		wantHeld(t, sync, "served by work and is now served by s2")
	})
	for name, leave := range map[string]func(t *testing.T, dir string){
		"disconnect": func(t *testing.T, _ string) {
			withStdout(t, func() { withStderr(t, func() { cmdDisconnect([]string{"--server", "s1"}) }) })
		},
		"by hand": func(t *testing.T, dir string) { dropServer(t, dir, "s1") },
	} {
		t.Run(name, func(t *testing.T) {
			_, b, dir, sync := boundNotes(t)
			b.set(func() { b.kbs = []string{"kb-b", "notes"} })
			wantHeld(t, sync, "s1/notes or s2/notes")
			leave(t, dir)
			for range 2 {
				wantHeld(t, sync, "served by s1 and is now served by s2")
			}
			if got := loadFor(t, dir).Clients["claude"].KBs; !slices.Equal(got, []string{"notes"}) {
				t.Errorf("binding = %v", got)
			}
			runPrinted(t, wantHeld(t, sync, "client bind claude notes"))
			wantSynced(t, sync)
			wantSynced(t, sync)
		})
	}
}

// A disconnect of everything after a removal by hand keeps what the next sync
// needs to unbind the removed server's KBs.
func TestDisconnect_AllAfterAServerLeftByHand(t *testing.T) {
	a, _, dir, _ := syncedFleet(t)
	sync := syncCommand(t, dir)
	providerKBs(t, dir, "kb-a", "kb-b")
	wantSynced(t, sync)
	dropServer(t, dir, "s2")
	var code int
	out := withStdout(t, func() { code = cmdDisconnect([]string{"--all"}) })
	if code != 0 {
		t.Fatal(code, out)
	}
	if out, err := connectServer(dir, "s1", a.url, false); err != nil {
		t.Fatal(err, out)
	}
	wantSynced(t, sync)
	if got := loadFor(t, dir).Clients["claude"].KBs; !slices.Equal(got, []string{"kb-a"}) {
		t.Errorf("binding = %v", got)
	}
}

// What was approved under <server>/<kb> follows a rename.
func TestSync_RenameKeepsApprovals(t *testing.T) {
	a, b := newPullFixture(t, nil, "company"), newPullFixture(t, nil, "company")
	a.url, b.url, a.gated, b.skill = a.url+"/mcp", b.url+"/mcp", true, "other"
	dir, _ := fleetSync(t, a, b)
	sync := syncCommand(t, dir)
	wantSynced(t, sync)
	withStdout(t, func() { gatedApprove(t, "s1/company") })
	wantSynced(t, sync)
	wantGated(t, dir)
	rewriteServers(t, dir, "name: s1\n", "name: work\n")
	wantSynced(t, sync)
	approvedUnder(t, dir, "work/company")
	wantGated(t, dir)
}

// tokenFleet is two servers that take a token from their files only.
func tokenFleet(t *testing.T) (a, b *pullFixture, dir string, sync func() (int, string)) {
	t.Helper()
	a, b = newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	a.url, b.url, b.skill = a.url+"/mcp", b.url+"/mcp", "other"
	dir, _ = fleetSync(t, a, b)
	sync = syncCommand(t, dir)
	t.Setenv("TOKEN_ONE", "")
	t.Setenv("TOKEN_TWO", "")
	editConfig(t, dir, func(cfg *clientconfig.Config) {
		cfg.Auth, cfg.Token = true, "${TOKEN_ONE}"
		cfg.Servers[0].Auth, cfg.Servers[0].Token = true, "${TOKEN_ONE}"
		cfg.Servers[1].Auth, cfg.Servers[1].Token = true, "${TOKEN_TWO}"
	})
	writeTokens(t, dir, map[string]string{"": "secret-a", "s2": "secret-b"})
	wantSynced(t, sync)
	return a, b, dir, sync
}

func forget(fixtures ...*pullFixture) {
	for _, f := range fixtures {
		f.set(func() { f.seen = nil })
	}
}

func TestSync_RenamedServerWithATokenFileOnly(t *testing.T) {
	_, b, dir, sync := tokenFleet(t)
	rewriteServers(t, dir, "name: s2\n", "name: work\n")
	forget(b)
	wantSynced(t, sync)
	if !sawToken(b, "secret-b") || readToken(t, dir, "work") != "secret-b" || readToken(t, dir, "s2") != "" {
		t.Errorf("s2's token did not follow it: %q", b.seen)
	}
	wantSynced(t, sync)
}

func TestSync_FirstDeletedByHandWithATokenFileOnly(t *testing.T) {
	_, b, dir, sync := tokenFleet(t)
	dropServer(t, dir, "s1")
	// What the refusal asks: the removed server's token file goes.
	wantHeld(t, sync, "remove that file")
	if err := clientconfig.RemoveToken(dir); err != nil {
		t.Fatal(err)
	}
	forget(b)
	wantSynced(t, sync)
	if !sawToken(b, "secret-b") || readToken(t, dir, "") != "secret-b" || readToken(t, dir, "s2") != "" {
		t.Errorf("s2's token did not follow it: %q", b.seen)
	}
}

func TestSync_AFailedSyncThenUndoneMovesNoToken(t *testing.T) {
	a, b, dir, sync := tokenFleet(t)
	before := readFile(t, clientconfig.Path(dir))
	dropServer(t, dir, "s1")
	if err := clientconfig.RemoveToken(dir); err != nil {
		t.Fatal(err)
	}
	// The variable lets this run get as far as the server, which fails it.
	t.Setenv("TOKEN_TWO", "secret-b")
	b.set(func() { b.down = true })
	if code, out := sync(); code == 0 {
		t.Fatalf("the sync did not fail:\n%s", out)
	}
	t.Setenv("TOKEN_TWO", "")
	b.set(func() { b.down = false })
	if err := os.WriteFile(clientconfig.Path(dir), []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	forget(a, b)
	sync()
	if sawToken(a, "secret-b") || sawToken(b, "secret-a") {
		t.Errorf("a token went to the other server: s1 %q, s2 %q", a.seen, b.seen)
	}
}

// A server added above the only one, by hand, is not sent its token.
func TestSync_AServerAddedAboveTheSoleOneGetsNoToken(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	a.url, b.url, a.skill = a.url+"/mcp", b.url+"/mcp", "other"
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: b.url, ServerName: "s2", Auth: true, Token: "${TOKEN_TWO}", Agents: []string{"claude"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOKEN_TWO", "")
	t.Setenv("TOKEN_ZERO", "secret-zero")
	writeTokens(t, dir, map[string]string{"": "secret-b"})
	sync := syncCommand(t, dir)
	wantSynced(t, sync)
	addServer(t, dir, true, map[string]any{"name": "s0", "url": a.url, "auth": true, "token": "${TOKEN_ZERO}"})
	forget(a)
	wantHeld(t, sync, "still holds the token of s2: remove that file, or put s2 first again")
	if len(a.seen) != 0 {
		t.Errorf("s0 was asked: %q", a.seen)
	}
	// The second remedy.
	dropServer(t, dir, "s0")
	addServer(t, dir, false, map[string]any{"name": "s0", "url": a.url, "auth": true, "token": "${TOKEN_ZERO}"})
	wantSynced(t, sync)
	if sawToken(a, "secret-b") {
		t.Errorf("s0 was sent the token of s2: %q", a.seen)
	}
}

// Names shifted among the later servers hand no token over.
func TestSync_ShiftedNamesHandNoTokenOver(t *testing.T) {
	_, b, dir, sync := tokenFleet(t)
	c := newPullFixture(t, nil, "kb-c")
	c.url, c.skill = c.url+"/mcp", "third"
	t.Setenv("TOKEN_THREE", "")
	addServer(t, dir, false, map[string]any{"name": "s3", "url": c.url, "auth": true, "token": "${TOKEN_THREE}"})
	writeTokens(t, dir, map[string]string{"s3": "secret-c"})
	wantSynced(t, sync)
	before := readFile(t, clientconfig.Path(dir))
	rewriteServers(t, dir, "name: s3\n", "name: s4\n")
	rewriteServers(t, dir, "name: s2\n", "name: s3\n")
	forget(b, c)
	wantHeld(t, sync, "still holds the token of")
	if len(b.seen)+len(c.seen) != 0 {
		t.Errorf("requests before the refusal: %q %q", b.seen, c.seen)
	}
	// The second remedy: the names back.
	if err := os.WriteFile(clientconfig.Path(dir), []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	wantSynced(t, sync)
}
