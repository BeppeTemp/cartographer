package clientconfig_test

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/settingschema"
	"gopkg.in/yaml.v3"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// WP4: a comment a person wrote survives a save that changes something else.
func TestSavePreservesUserCommentsAndUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "# my machine\nserver_url: http://127.0.0.1:39273/mcp\nserver_name: cartographer\nauth: false\ntoken_env: CARTOGRAPHER_TOKENS\nagents:\n  - claude\n# I bind by hand\nclients:\n  claude:\n    kbs:\n      - alpha\ntrust: true\nmy_extension: 1 # note\nsearch_roots:\n  - ~/Documents\n")
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Bind("claude", "beta"); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	raw := readFile(t, clientconfig.Path(dir))
	for _, want := range []string{"# my machine", "# I bind by hand\nproviders:", "my_extension: 1 # note", "- beta"} {
		if !strings.Contains(raw, want) {
			t.Errorf("lost %q:\n%s", want, raw)
		}
	}
	if strings.Contains(raw, "# The settings of each connected provider") {
		t.Errorf("documented a key the user had commented:\n%s", raw)
	}
	again, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if kbs, _ := again.BoundKBs("claude"); strings.Join(kbs, ",") != "alpha,beta" {
		t.Errorf("binding = %v", kbs)
	}
}

// A key the user had as a commented-out line, now set by Save, is not listed twice.
func TestSaveRemovesNewlySetKeyFromTheCommentedBlock(t *testing.T) {
	dir := t.TempDir()
	cfg := clientconfig.Default()
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	raw := readFile(t, clientconfig.Path(dir))
	if !strings.Contains(raw, "#   search_roots:") {
		t.Fatalf("an unset key should be listed commented out:\n%s", raw)
	}
	cfg.SearchRoots = []string{"~/work"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	raw = readFile(t, clientconfig.Path(dir))
	if strings.Contains(raw, "#   search_roots:") {
		t.Errorf("search_roots is set and still listed as available:\n%s", raw)
	}
	if !strings.Contains(raw, "\n  search_roots:") {
		t.Errorf("search_roots not written:\n%s", raw)
	}
	// One block per mapping that has unset keys: placeholders and the root.
	if strings.Count(raw, "# --- available settings: uncomment a key to set it ---") != 2 {
		t.Errorf("want one block per mapping:\n%s", raw)
	}
}

// A file written by the previous version (no comments, caches inside) gains the
// comments on the next save, loses the caches to the state file, and loads to
// the same Config.
func TestUpgradeFromUncommentedFileWithLegacyCaches(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "server_url: http://127.0.0.1:39273/mcp\nserver_name: cartographer\nauth: false\ntoken_env: CARTOGRAPHER_TOKENS\nagents:\n- claude\nknown_kbs:\n- alpha\nserver_mount_mode: routed\nserver_routed_path: /mcp\ntrust: true\nsearch_roots:\n- ~/Documents\n")
	before, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if before.ServerMountMode != "routed" || len(before.KnownKBs) != 1 {
		t.Fatalf("legacy caches not read: %+v", before)
	}
	if err := clientconfig.Save(dir, before); err != nil {
		t.Fatal(err)
	}
	before.Warnings = nil // the legacy keys it warned of are gone now
	raw := readFile(t, clientconfig.Path(dir))
	for _, gone := range []string{"known_kbs", "server_mount_mode", "server_routed_path"} {
		if hasKey(raw, gone) {
			t.Errorf("%s still in the user file:\n%s", gone, raw)
		}
	}
	if !strings.Contains(raw, "# Default:") {
		t.Errorf("the file gained no comments:\n%s", raw)
	}
	after, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	after.Assigned("server.token") // the entry leaves the default token out
	if !reflect.DeepEqual(before, after) {
		t.Errorf("Config changed across the upgrade:\n%+v\n%+v", before, after)
	}
	if _, err := os.Stat(clientconfig.StatePath(dir)); err != nil {
		t.Errorf("state file not written: %v", err)
	}
}

// WP3: a sync that only refreshes the caches writes the state file and leaves
// .cartographer.yaml alone.
func TestCacheOnlySaveLeavesTheUserFileUntouched(t *testing.T) {
	dir := t.TempDir()
	cfg := clientconfig.Default()
	cfg.Agents = []string{"claude"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(clientconfig.Path(dir), old, old); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, clientconfig.Path(dir))

	loaded, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	loaded.KnownKBs = []string{"alpha", "beta"}
	loaded.ServerMountMode = "routed"
	loaded.ServerRoutedPath = "/mcp"
	if err := clientconfig.Save(dir, loaded); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(clientconfig.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(old) || readFile(t, clientconfig.Path(dir)) != before {
		t.Errorf("a cache-only save rewrote .cartographer.yaml (mtime %v, want %v)", st.ModTime(), old)
	}
	again, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(again.KnownKBs, ",") != "alpha,beta" || again.ServerMountMode != "routed" || again.ServerRoutedPath != "/mcp" {
		t.Errorf("caches not persisted: %+v", again)
	}
}

// A corrupt state file is a cache that went bad: Load ignores it and falls back.
func TestCorruptStateFileIsTreatedAsAbsent(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "server_url: http://127.0.0.1:39273/mcp\nknown_kbs:\n- legacy\n")
	if err := os.WriteFile(clientconfig.StatePath(dir), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("Load must survive a corrupt state file: %v", err)
	}
	if strings.Join(cfg.KnownKBs, ",") != "legacy" {
		t.Errorf("KnownKBs = %v, want the legacy fallback", cfg.KnownKBs)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if s := readFile(t, clientconfig.StatePath(dir)); !strings.Contains(s, "legacy") {
		t.Errorf("the next save did not rebuild the state file:\n%s", s)
	}
}

// Dropping a removed key does not take a person's comment with it.
func TestRemovedKeyKeepsItsUserComment(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "server_url: http://127.0.0.1:39273/mcp\n# keep me\nsearch_depth: 6\ntrust: true\n")
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if raw := readFile(t, clientconfig.Path(dir)); !strings.Contains(raw, "# keep me") || hasKey(raw, "search_depth") {
		t.Errorf("want the comment kept and the key gone:\n%s", raw)
	}
}

// A key Save drops hands its comment to the next key only when a person wrote
// it. The comment the schema generated goes with its key, in the wording this
// version writes and in the one every file written before it carries.
func TestDroppedKeyTakesItsGeneratedCommentInAnyWording(t *testing.T) {
	sk, ok := clientconfig.Schema.Lookup("placeholders.paths")
	if !ok {
		t.Fatal("placeholders.paths is not in the schema")
	}
	current := strings.Join(settingschema.Comment(sk), "\n")
	for name, comment := range map[string]string{
		"current wording": current,
		"old wording":     current + "\n# Default: {}.",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeConfigFile(t, dir, "server:\n  url: http://127.0.0.1:39273/mcp\nplaceholders:\n"+comment+"\n  paths:\n    work-tools: /x\n  ignored:\n    - repo:a\n")
			cfg, err := clientconfig.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Paths = nil
			if err := clientconfig.Save(dir, cfg); err != nil {
				t.Fatal(err)
			}
			var doc yaml.Node
			raw := readFile(t, clientconfig.Path(dir))
			if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
				t.Fatal(err)
			}
			group := doc.Content[0].Content[pairIdx(doc.Content[0], "placeholders")+1]
			for i := 0; i+1 < len(group.Content); i += 2 {
				if k := group.Content[i]; k.Value == "ignored" && strings.Contains(k.HeadComment, "Manual name-to-directory") {
					t.Errorf("the comment of the dropped key moved to ignored as if a person wrote it:\n%s", raw)
				}
			}
			if strings.Contains(raw, "\n  paths:") {
				t.Errorf("paths was not dropped:\n%s", raw)
			}
		})
	}
}

// #1356: unbound_access round-trips, drops unknown providers (keeping default),
// and a file without the key stays without it.
func TestSaveUnboundAccessRoundTrip(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "server_url: http://127.0.0.1:39273/mcp\nserver_name: cartographer\nauth: false\ntoken_env: CARTOGRAPHER_TOKENS\nagents:\n  - claude\nunbound_access:\n  default: write\n  claude: read\n  nobody-client: write\n")
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m, o := cfg.UnboundAccess("claude"); m != "read" || o != "providers.claude.unbound_access" {
		t.Errorf("claude = %s/%s", m, o)
	}
	if m, _ := cfg.UnboundAccess("codex"); m != "write" {
		t.Errorf("codex = %s, want write", m)
	}
	if _, ok := cfg.UnboundModes["nobody-client"]; ok {
		t.Error("an unknown provider entry was kept")
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	again, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.UnboundModes, map[string]string{"default": "write", "claude": "read"}) {
		t.Errorf("round trip = %v", again.UnboundModes)
	}

	dir2 := t.TempDir()
	writeConfigFile(t, dir2, "server_url: http://127.0.0.1:39273/mcp\nserver_name: cartographer\nauth: false\ntoken_env: CARTOGRAPHER_TOKENS\nagents:\n  - claude\n")
	c2, err := clientconfig.Load(dir2)
	if err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir2, c2); err != nil {
		t.Fatal(err)
	}
	if raw := readFile(t, clientconfig.Path(dir2)); strings.Contains(raw, "unbound_access:\n  ") {
		t.Errorf("a file without the key gained one:\n%s", raw)
	}
}

func pairIdx(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}
