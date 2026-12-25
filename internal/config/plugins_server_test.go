package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// storeDir is an absolute path on every OS (a POSIX literal is not one on Windows).
var storeDir = filepath.Join(os.TempDir(), "store")

func pinBody(extra string) string {
	return "plugins_dir: " + storeDir + "\nplugins:\n  alpha:\n    digest: " + goodDigest + "\n" + extra
}

func TestServerPinKeysAreRead(t *testing.T) {
	cfg, err := loadComponents(t, pinBody("    kbs: [a, b]\n    allow_hosts: [api.example.org, \"*.example.net\"]\n    allow_private_hosts: [db.example.org]\n    allow_insecure_http: true\n    call_timeout: 30s\n"))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Plugins["alpha"]
	if len(p.KBs) != 2 || len(p.AllowHosts) != 2 || len(p.AllowPrivateHosts) != 1 || !p.AllowInsecureHTTP || p.CallTimeout != 30*time.Second {
		t.Fatalf("%+v", p)
	}
	cfg, err = loadComponents(t, pinBody(""))
	if err != nil || cfg.Plugins["alpha"].KBs != nil || cfg.Plugins["alpha"].CallTimeout != 0 {
		t.Fatalf("absent keys are zero: %+v %v", cfg.Plugins["alpha"], err)
	}
	if _, err := loadComponents(t, pinBody("    kb: [a]\n")); err == nil || !strings.Contains(err.Error(), `unknown key "kb"`) {
		t.Fatalf("a misspelt key is still refused: %v", err)
	}
}

// AC-PSS-5: a bad host, a call_timeout out of range and a duplicated kbs name are
// refused naming the key path.
func TestServerPinShapes(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"empty kbs":       {"    kbs: []\n", "plugins.alpha.kbs: lists no KB"},
		"empty name":      {"    kbs: [\"\"]\n", "plugins.alpha.kbs: an empty KB name"},
		"duplicate kbs":   {"    kbs: [a, a]\n", `plugins.alpha.kbs: "a" is listed twice`},
		"bad host":        {"    allow_hosts: [\"not a host\"]\n", "plugins.alpha.allow_hosts:"},
		"ip host":         {"    allow_hosts: [\"10.0.0.1\"]\n", "plugins.alpha.allow_hosts:"},
		"duplicate host":  {"    allow_hosts: [a.example.org, a.example.org]\n", "plugins.alpha.allow_hosts:"},
		"wildcard priv":   {"    allow_private_hosts: [\"*.example.org\"]\n", "plugins.alpha.allow_private_hosts:"},
		"too many priv":   {"    allow_private_hosts: [" + manyHosts(17) + "]\n", "plugins.alpha.allow_private_hosts: 17 hosts, at most 16"},
		"timeout syntax":  {"    call_timeout: soon\n", "plugins.alpha.call_timeout:"},
		"timeout low":     {"    call_timeout: 500ms\n", "plugins.alpha.call_timeout:"},
		"timeout high":    {"    call_timeout: 6m\n", "plugins.alpha.call_timeout:"},
		"insecure string": {"    allow_insecure_http: maybe\n", "cannot unmarshal"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadComponents(t, pinBody(tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func manyHosts(n int) string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("h%d.example.org", i))
	}
	return strings.Join(out, ", ")
}

func TestUnmountedPluginKBs(t *testing.T) {
	pins := map[string]PluginPin{
		"alpha": {Enabled: true, KBs: []string{"a", "gone"}, Line: 4},
		"beta":  {Enabled: false, KBs: []string{"gone"}},
	}
	got, pending := UnmountedPluginKBs(pins, []string{"a", "b"}, nil, false)
	if len(got) != 1 || !strings.Contains(got[0], `plugins.alpha.kbs (line 4): names "gone"`) || len(pending) != 0 {
		t.Fatalf("%q %q", got, pending)
	}
	// A configured KB the bootstrap skipped is pending, not unknown: the start
	// goes on and warns; a name that is no KB at all still stops it.
	got, pending = UnmountedPluginKBs(pins, []string{"a"}, []string{"gone"}, false)
	if len(got) != 0 || len(pending) != 1 || !strings.Contains(pending[0], `names "gone", a KB that is skipped at start`) {
		t.Fatalf("%q %q", got, pending)
	}
	if got, _ = UnmountedPluginKBs(pins, []string{"a"}, []string{"other"}, false); len(got) != 1 {
		t.Fatalf("a name that is no KB passed: %q", got)
	}
	// With a registry the name may be mounted later: a warning, never a stop.
	got, pending = UnmountedPluginKBs(pins, []string{"a"}, nil, true)
	if len(got) != 0 || len(pending) != 1 || !strings.Contains(pending[0], `names "gone"`) {
		t.Fatalf("live: %q %q", got, pending)
	}
}

// AC-PSS-6: the settings schema lists the five rows (TestSchemaMatchesStructs and
// TestExampleIsUpToDate hold the registry and the example to it).
func TestSchemaListsTheServerPinKeys(t *testing.T) {
	have := map[string]bool{}
	for _, k := range Schema.Keys {
		have[k.Path] = true
	}
	for k := range serverPinKeys {
		if !have["plugins.{name}."+k] {
			t.Errorf("the schema has no row for plugins.{name}.%s", k)
		}
	}
}
