package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/settingschema"
)

func loadRegistry(t *testing.T, yaml string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, cfg.RegistryErr
}

const registryBlock = "registry:\n  kb: kb-a\n  remotes: [\"https://git.example.com/projects\"]\n"

// AC-kb-registry-1
func TestRegistryLoad(t *testing.T) {
	cfg, err := loadRegistry(t, registryBlock)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Registry.KB != "kb-a" || cfg.Registry.Interval != 30*time.Second || len(cfg.Registry.Remotes) != 1 {
		t.Errorf("registry = %+v", cfg.Registry)
	}
	_, err = loadRegistry(t, registryBlock+"  interval: 2s\n")
	if err == nil || !strings.Contains(err.Error(), "registry.interval: must be a duration of at least 5s") {
		t.Errorf("interval 2s: %v", err)
	}
	if cfg, err = loadRegistry(t, "data: x\n"); err != nil || cfg.Registry.KB != "" || cfg.Registry.Interval != 0 {
		t.Errorf("absent block: %+v, %v", cfg.Registry, err)
	}
}

// AC-kb-registry-2
func TestRegistryLoadErrors(t *testing.T) {
	for _, c := range []struct{ yaml, want string }{
		{"registry: {}\n", "registry: kb is required"},
		{"registry:\n", "registry: kb is required"},
		{"registry: ~\ndata: x\n", "registry: kb is required"},
		{"registry: kb-a\n", "registry: yaml: unmarshal errors:"},
		{"registry:\n  kb: \"bad name\"\n", `registry.kb: invalid KB name "bad name": only letters, digits, '-', and '_' are allowed`},
		{"registry:\n  kb: kb-a\n", "registry: remotes is required (the remote prefixes an entry may name)"},
		{registryBlock + "  interval: soon\n", "registry.interval: must be a duration of at least 5s"},
		{registryBlock + "  remote: x\n", `unknown key "remote" under registry`},
	} {
		_, err := loadRegistry(t, c.yaml)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want %q", c.yaml, err, c.want)
		}
	}
}

// AC-kb-registry-3
func TestRegistryListingShowsTheDefaultInterval(t *testing.T) {
	cfg, err := loadRegistry(t, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cfg.Settings(nil).Server {
		if s.Key == "registry.interval" && s.Value != "30s" {
			t.Errorf("listing: %+v", s)
		}
	}
}

func TestRegistrySchemaAndListing(t *testing.T) {
	cfg, err := loadRegistry(t, registryBlock)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, k := range Schema.Keys {
		switch k.Path {
		case "registry.kb", "registry.interval", "registry.remotes":
			found++
			if k.Scope != settingschema.ScopeServer || !k.Restart || k.Description == "" {
				t.Errorf("%s: %+v", k.Path, k)
			}
		}
	}
	if found != 3 {
		t.Errorf("%d registry keys in the schema, want 3", found)
	}
	for _, s := range cfg.Settings(nil).Server {
		if s.Key == "registry.kb" {
			if s.Value != "kb-a" || s.Origin != OriginFile {
				t.Errorf("listing: %+v", s)
			}
			return
		}
	}
	t.Error("the config listing has no registry.kb")
}
