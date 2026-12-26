package clientconfig

import (
	"os"
	"slices"
	"testing"
)

const cacheServers = `servers:
  - name: one
    url: https://one.example.com/mcp
  - name: two
    url: https://two.example.com/mcp
`

func loadWith(t *testing.T, dir, yamlText, state string) *Config {
	t.Helper()
	if err := os.WriteFile(Path(dir), []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	if state != "" {
		if err := os.WriteFile(StatePath(dir), []byte(state), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func viewOf(t *testing.T, cfg *Config, name string) *Config {
	t.Helper()
	v, err := cfg.ForServer(name)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestForServer_ViewHasItsCache(t *testing.T) {
	cfg := loadWith(t, t.TempDir(), cacheServers, `{"servers":{
		"one":{"known_kbs":["kb-a"],"server_mount_mode":"routed","server_routed_path":"/mcp"},
		"two":{"known_kbs":["work-kb"],"kb_change":{"at":"2026-01-02T03:04:05Z"}}}}`)
	two := viewOf(t, cfg, "two")
	if !slices.Equal(two.KnownKBs, []string{"work-kb"}) || two.KBChange == nil || two.ServerMountMode != "" || two.ServerRoutedPath != "" {
		t.Errorf("view of two: %+v", two.cache())
	}
	back := viewOf(t, two, "one")
	if !slices.Equal(back.KnownKBs, []string{"kb-a"}) || back.KBChange != nil || back.ServerRoutedPath != "/mcp" {
		t.Errorf("view of one: %+v", back.cache())
	}
}

// AC-client-multi-server-3
func TestState_OldStateFileReadAsFirstServer(t *testing.T) {
	dir := t.TempDir()
	cfg := loadWith(t, dir, cacheServers, `{"known_kbs":["kb-a"],"server_mount_mode":"routed","server_routed_path":"/mcp"}`)
	if !slices.Equal(cfg.KnownKBs, []string{"kb-a"}) || cfg.ServerRoutedPath != "/mcp" {
		t.Errorf("first server: %+v", cfg.cache())
	}
	if two := viewOf(t, cfg, "two"); len(two.KnownKBs) != 0 || two.ServerMountMode != "" {
		t.Errorf("second server took the old cache: %+v", two.cache())
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	s, _ := loadState(dir)
	if !slices.Equal(s.KnownKBs, []string{"kb-a"}) || !slices.Equal(s.Servers["one"].KnownKBs, []string{"kb-a"}) || s.Servers["one"].ServerRoutedPath != "/mcp" {
		t.Errorf("state: %+v", s)
	}
}

// AC-client-multi-server-3
func TestState_PerServerCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := loadWith(t, dir, cacheServers, `{"known_kbs":["kb-a"]}`)
	two := viewOf(t, cfg, "two")
	two.KnownKBs, two.ServerMountMode = []string{"work-kb"}, "routed"
	// Saving the view of the second server must not make its cache the first's.
	if err := Save(dir, two); err != nil {
		t.Fatal(err)
	}
	s, _ := loadState(dir)
	if !slices.Equal(s.KnownKBs, []string{"kb-a"}) || s.ServerMountMode != "" {
		t.Errorf("top-level keys are not the first server's: %+v", s)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if v := viewOf(t, got, "two"); !slices.Equal(v.KnownKBs, []string{"work-kb"}) || v.ServerMountMode != "routed" {
		t.Errorf("two: %+v", v.cache())
	}

	// A removed server loses its entry, and a new first one does not take the
	// old first one's top-level keys.
	cfg = loadWith(t, dir, "servers:\n  - name: new\n    url: https://new.example.com/mcp\n  - name: two\n    url: https://two.example.com/mcp\n", "")
	if len(cfg.KnownKBs) != 0 {
		t.Errorf("new first server took another's cache: %v", cfg.KnownKBs)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	s, _ = loadState(dir)
	if _, ok := s.Servers["one"]; ok || len(s.Servers) != 1 {
		t.Errorf("servers: %+v", s.Servers)
	}
}

// An empty list of ancestors is written and read back; no list stays no list.
// A sole server's file never has one.
func TestState_EmptyAncestorsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := loadWith(t, dir, cacheServers, `{"servers":{"one":{"known_kbs":["kb-a"],"ancestors":[]},"two":{"known_kbs":["kb-b"]}}}`)
	for range 2 {
		if got := viewOf(t, cfg, "one").Ancestors; got == nil || len(got) != 0 {
			t.Fatalf("one: ancestors = %#v, want empty", got)
		}
		if got := viewOf(t, cfg, "two").Ancestors; got != nil {
			t.Fatalf("two: ancestors = %#v, want none", got)
		}
		if err := Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
		var err error
		if cfg, err = Load(dir); err != nil {
			t.Fatal(err)
		}
	}

	dir = t.TempDir()
	cfg = loadWith(t, dir, "servers:\n  - name: one\n    url: https://one.example.com/mcp\n", `{"known_kbs":["kb-a"]}`)
	written := func() string {
		t.Helper()
		if err := Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(StatePath(dir))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	was := written()
	cfg.Ancestors = []string{}
	if got := written(); got != was {
		t.Errorf("state = %s, want %s", got, was)
	}
}
