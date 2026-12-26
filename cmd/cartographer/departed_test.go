package main

import (
	"os"
	"path/filepath"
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
			if _, err := clientconfig.Load(dir); err != nil {
				t.Fatal(err)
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
