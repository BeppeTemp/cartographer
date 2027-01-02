package main

import (
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"gopkg.in/yaml.v3"
)

// syncedFleet is claude following two servers, synced, with an entry of the
// user's own beside theirs.
func syncedFleet(t *testing.T) (a, b *pullFixture, dir string, run func() (string, error)) {
	t.Helper()
	a, b = newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	a.url, b.url = a.url+"/mcp", b.url+"/mcp"
	dir, run = fleetSync(t, a, b)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(`{"mcpServers":{"mine":{"type":"http","url":"https://example.com/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	return a, b, dir, run
}

func claudeJSON(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// dropServer edits servers: by hand, as a person would.
func dropServer(t *testing.T, dir, name string) {
	t.Helper()
	data, err := os.ReadFile(clientconfig.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var kept []any
	for _, s := range doc["servers"].([]any) {
		if s.(map[string]any)["name"] != name {
			kept = append(kept, s)
		}
	}
	doc["servers"] = kept
	if data, err = yaml.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientconfig.Path(dir), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// AC-client-multi-server-27
func TestSync_ServerTakenOutOfTheListLeavesNoEntry(t *testing.T) {
	a, b, dir, run := syncedFleet(t)
	wantAll(t, claudeJSON(t, dir), a.url, b.url, "mine")
	dropServer(t, dir, "s2")
	out, err := run()
	if err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, out, "[s2] no longer in servers: its entries are removed")
	got := readAll(t, dir)
	if strings.Contains(got, b.url) || strings.Contains(got, "tool-kb-b") {
		t.Errorf("s2 left something:\n%s", got)
	}
	wantAll(t, got, a.url, "tool-kb-a", "https://example.com/mcp")
	if out, err = run(); err != nil || strings.Contains(out, "no longer") {
		t.Errorf("second sync: %v\n%s", err, out)
	}
}

// AC-client-multi-server-19
func TestDisconnect_OneServerRemovesItsEntriesOnly(t *testing.T) {
	for _, gone := range []string{"s1", "s2"} {
		t.Run(gone, func(t *testing.T) {
			a, b, dir, _ := syncedFleet(t)
			left := a
			if gone == "s1" {
				a, b, left = b, a, b
			}
			// The first server's token file has no suffix.
			for server, token := range map[string]string{"": "token-one", "s2": "token-two"} {
				if err := clientconfig.WriteServerToken(dir, server, token); err != nil {
					t.Fatal(err)
				}
			}
			if code := cmdDisconnect(nil); code != 2 {
				t.Fatalf("bare disconnect = %d, want 2", code)
			}
			if code := cmdDisconnect([]string{"--server", gone}); code != 0 {
				t.Fatalf("disconnect --server = %d", code)
			}
			got := readAll(t, dir)
			if strings.Contains(got, b.url) || strings.Contains(got, "tool-"+map[string]string{"s1": "kb-a", "s2": "kb-b"}[gone]) {
				t.Errorf("%s left something:\n%s", gone, got)
			}
			wantAll(t, got, left.url, "https://example.com/mcp")
			cfg, err := clientconfig.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			// The server left is the first now, with its own token unsuffixed.
			want := map[string]string{"s1": "token-two", "s2": "token-one"}[gone]
			if tok, err := clientconfig.ReadServerToken(dir, ""); err != nil || tok != want {
				t.Errorf("token left = %q (%v), want %q", tok, err, want)
			}
			if _, err := os.Lstat(clientconfig.ServerTokenPath(dir, "s2")); !os.IsNotExist(err) {
				t.Errorf("suffixed token file left (%v)", err)
			}
			state, err := os.ReadFile(filepath.Join(dir, clientconfig.StateFileName))
			if err != nil {
				t.Fatal(err)
			}
			if kb := map[string]string{"s1": "kb-a", "s2": "kb-b"}[gone]; strings.Contains(string(state), kb) || slices.Contains(cfg.ServerNames(), gone) {
				t.Errorf("cache of %s left:\n%s", gone, state)
			}
		})
	}
}

// AC-client-multi-server-19
func TestDisconnect_ProviderActsOnEveryServer(t *testing.T) {
	a, b, dir, run := syncedFleet(t)
	if code := cmdDisconnect([]string{"claude", "--server", "s2"}); code != 0 {
		t.Fatalf("disconnect --server = %d", code)
	}
	if got := claudeJSON(t, dir); strings.Contains(got, b.url) || !strings.Contains(got, a.url) {
		t.Errorf("only s2's entry should be gone:\n%s", got)
	}
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, claudeJSON(t, dir), b.url)
	if code := cmdDisconnect([]string{"claude"}); code != 0 {
		t.Fatalf("disconnect claude = %d", code)
	}
	if got := claudeJSON(t, dir); strings.Contains(got, a.url) || strings.Contains(got, b.url) || !strings.Contains(got, "mine") {
		t.Errorf("entries after disconnect claude:\n%s", got)
	}
}

func TestDisconnect_RemovesEntriesOfEveryServer(t *testing.T) {
	a, b, dir, _ := syncedFleet(t)
	for _, server := range []string{"", "s2"} {
		if err := clientconfig.WriteServerToken(dir, server, "token"); err != nil {
			t.Fatal(err)
		}
	}
	// s2 was taken out by hand and no sync has run since.
	dropServer(t, dir, "s2")
	if code := cmdDisconnect([]string{"--all"}); code != 0 {
		t.Fatalf("disconnect --all = %d", code)
	}
	if got := claudeJSON(t, dir); strings.Contains(got, a.url) || strings.Contains(got, b.url) {
		t.Errorf("entries left:\n%s", got)
	}
	for _, server := range []string{"", "s2"} {
		if _, err := os.Lstat(clientconfig.ServerTokenPath(dir, server)); !os.IsNotExist(err) {
			t.Errorf("token file of %q left (%v)", server, err)
		}
	}
}

// The bridge's entry has no url: it is ours by its arguments.
func TestEntryOwner_RecognisesTheBridgeEntry(t *testing.T) {
	for provider, file := range map[string]struct{ name, body string }{
		"claude": {".claude.json", `{"mcpServers":{"s1":{"type":"stdio","command":"cartographer","args":["mcp","--provider","claude"]}}}`},
		"codex":  {filepath.Join(".codex", "config.toml"), "[mcp_servers.s1]\ncommand = \"cartographer\"\nargs = [\"mcp\", \"--provider\", \"codex\"]\n"},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, file.name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if present, ours := entryOwner(provider, "s1", dir, "https://example.com/mcp"); !present || !ours {
			t.Errorf("%s: present=%v ours=%v", provider, present, ours)
		}
	}
}

// A provider bound by name to a KB of the server that leaves still syncs, and
// loses what that server installed: by disconnect --server and by hand.
func TestServerLeaving_UnbindsItsKBs(t *testing.T) {
	for _, how := range []string{"disconnect", "hand"} {
		for _, bound := range [][]string{{"kb-a", "kb-b"}, {"kb-b"}} {
			t.Run(how+" "+strings.Join(bound, ","), func(t *testing.T) {
				_, _, dir, run := syncedFleet(t)
				cfg, err := clientconfig.Load(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, kb := range bound {
					if err := cfg.Bind("claude", kb); err != nil {
						t.Fatal(err)
					}
				}
				if err := clientconfig.Save(dir, cfg); err != nil {
					t.Fatal(err)
				}
				if out, err := run(); err != nil {
					t.Fatal(err, out)
				}
				if how == "disconnect" {
					if code := cmdDisconnect([]string{"--server", "s2"}); code != 0 {
						t.Fatalf("disconnect --server = %d", code)
					}
				} else {
					dropServer(t, dir, "s2")
				}
				if out, err := run(); err != nil {
					t.Fatal(err, out)
				}
				if got := readAll(t, dir); strings.Contains(got, "tool-kb-b") {
					t.Errorf("s2 left something:\n%s", got)
				}
				if cfg, err = clientconfig.Load(dir); err != nil {
					t.Fatal(err)
				}
				// An emptied list stays a list: no KBs, not every KB.
				if b := cfg.Clients["claude"]; !b.Explicit() || !slices.Equal(b.KBs, slices.DeleteFunc(slices.Clone(bound), func(k string) bool { return k == "kb-b" })) {
					t.Errorf("binding = %+v", b)
				}
			})
		}
	}
}

// Folder bindings and qualified names unbind too; a name a server left still
// serves stays.
func TestUnbindDeparted_FoldersAndQualifiedNames(t *testing.T) {
	cfg := &clientconfig.Config{
		ServerName: "s1",
		Workspaces: map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: "/w", KBs: []string{"s2/shared", "shared", "kb-b", "kb-a"}}}},
		Departed:   []clientconfig.DepartedServer{{Name: "s2", KBs: []string{"shared", "kb-b"}}},
	}
	unbindDeparted(io.Discard, cfg, map[string][]string{"s1": {"kb-a", "shared"}}, false)
	if got := cfg.Workspaces["claude"][0].KBs; !slices.Equal(got, []string{"shared", "kb-a"}) {
		t.Errorf("KBs = %v", got)
	}
}

// A server still in the list that no sync has heard from may serve the name: it
// stays bound, and the sync that knows every server decides.
func TestServerLeaving_KeepsABareNameWhileAServerIsUnknown(t *testing.T) {
	for _, c := range []struct {
		name, serves string
		want         []string
	}{
		{"the newcomer does not serve it", "kb-c", []string{"kb-a"}},
		{"the newcomer serves it", "kb-b", []string{"kb-a", "kb-b"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, dir, run := syncedFleet(t)
			third := newPullFixture(t, nil, c.serves)
			third.url, third.instructions, third.skill, third.down = third.url+"/mcp", true, "third", true
			editConfig(t, dir, func(cfg *clientconfig.Config) {
				for _, kb := range []string{"kb-a", "kb-b", "s2/kb-b"} {
					if err := cfg.Bind("claude", kb); err != nil {
						t.Fatal(err)
					}
				}
				if err := cfg.PutServer(clientconfig.Server{Name: "s3", URL: third.url}); err != nil {
					t.Fatal(err)
				}
			})
			dropServer(t, dir, "s2")
			bound := func() []string {
				t.Helper()
				cfg, err := clientconfig.Load(dir)
				if err != nil {
					t.Fatal(err)
				}
				return cfg.Clients["claude"].KBs
			}
			for range 2 {
				out, _ := run() // the kept name may stop the provider's sync
				if got := bound(); !slices.Contains(got, "kb-b") {
					t.Fatalf("binding = %v, want kb-b kept\n%s", got, out)
				}
			}
			third.set(func() { third.down = false })
			out, err := run()
			if err != nil {
				t.Fatal(err, out)
			}
			got := bound()
			// The qualified name of the server that left goes at once.
			if slices.Contains(got, "s2/kb-b") || !slices.Equal(got, c.want) {
				t.Errorf("binding = %v, want %v\n%s", got, c.want, out)
			}
			if out, err = run(); err != nil || strings.Contains(out, "no longer") {
				t.Errorf("the departed server is not forgotten: %v\n%s", err, out)
			}
		})
	}
}

// A KB a listed server hands down as an ancestor is still there.
func TestUnbindDeparted_AnAncestorIsStillThere(t *testing.T) {
	cfg := &clientconfig.Config{
		ServerName: "s1",
		Ancestors:  []string{"base"},
		Clients:    map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"base", "kb-b"}}},
		Departed:   []clientconfig.DepartedServer{{Name: "s2", KBs: []string{"base", "kb-b"}}},
	}
	unbindDeparted(io.Discard, cfg, map[string][]string{"s1": {"kb-a"}}, false)
	if got := cfg.Clients["claude"].KBs; !slices.Equal(got, []string{"base"}) {
		t.Errorf("KBs = %v", got)
	}
}

// all, absent and empty name no KB: they stay as they were.
func TestUnbindDeparted_ListsThatNameNoKBStay(t *testing.T) {
	dir := t.TempDir()
	file := "server:\n  name: s1\n  url: https://example.com/mcp\nproviders:\n" +
		"  claude:\n    kbs: all\n  codex:\n    kbs: []\n  kiro: {}\n"
	if err := os.WriteFile(clientconfig.Path(dir), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Departed = []clientconfig.DepartedServer{{Name: "s2", KBs: []string{"kb-b"}}}
	before := maps.Clone(cfg.Clients)
	unbindDeparted(io.Discard, cfg, map[string][]string{"s1": {"kb-a"}}, false)
	if !reflect.DeepEqual(cfg.Clients, before) {
		t.Errorf("bindings = %+v, were %+v", cfg.Clients, before)
	}
}

// AC-token-file-own-server-7
func TestDeparted_ARenameOnlyInCaseSavedBeforeTheSyncKeepsTheToken(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, _ := renamedServerDir(t, a, b, "S2", "s2")
	if err := clientconfig.Save(dir, loadFor(t, dir)); err != nil {
		t.Fatal(err)
	}
	syncListed(t, dir)
	if got, err := clientconfig.ReadServerToken(dir, "S2"); err != nil || got != "secret-two" {
		t.Errorf("the token of S2 is %q, %v", got, err)
	}
}

// AC-token-file-own-server-8
func TestDeparted_AServerReplacedByOneDifferingInCaseLosesItsFile(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	writeTokens(t, dir, map[string]string{"s2": "secret-two"})
	editByHand(t, dir, "s2", "S2", b.url, c.url)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	for name, content := range treeSnapshot(t, dir) {
		if strings.HasPrefix(name, clientconfig.TokenFileName) && strings.Contains(content, "secret-two") {
			t.Errorf("%s still holds the token of s2", name)
		}
	}
}

// AC-token-file-own-server-9
func TestDeparted_AnAddedServerDifferingInCaseKeepsItsOwnToken(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	writeTokens(t, dir, map[string]string{"s2": "secret-two"})
	// s2 is the last entry of the list.
	raw, err := os.ReadFile(clientconfig.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	cut := strings.LastIndex(string(raw), "- url: "+b.url)
	if cut < 0 {
		t.Fatalf("no entry of s2 in %s", raw)
	}
	cut = strings.LastIndex(string(raw[:cut]), "\n") + 1
	if err := os.WriteFile(clientconfig.Path(dir), raw[:cut], 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARTOGRAPHER_TEST_TOKEN", "token-of-the-new")
	if out, err := connectServerAuthed(dir, "S2", c.url+"/mcp", true); err != nil {
		t.Fatal(err, out)
	}
	t.Setenv("CARTOGRAPHER_TEST_TOKEN", "")
	c.set(func() { c.seen = nil })
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	if !sawToken(c, "token-of-the-new") || sawToken(c, "secret-two") {
		t.Errorf("S2 received %q", c.seen)
	}
}

// editByHand replaces strings in the client file as a person would: a Load and a
// Save would forget the server that left.
func editByHand(t *testing.T, dir string, oldnew ...string) {
	t.Helper()
	raw, err := os.ReadFile(clientconfig.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientconfig.Path(dir), []byte(strings.NewReplacer(oldnew...).Replace(string(raw))), 0o600); err != nil {
		t.Fatal(err)
	}
}
