package configurator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC-client-multi-server-21
func TestApply_TwoManagedEntriesCoexistPerProvider(t *testing.T) {
	for _, d := range Providers() {
		if d.MCPMode != "" {
			continue // no MCP entry for this provider
		}
		t.Run(string(d.Provider), func(t *testing.T) {
			dir := t.TempDir()
			emit := func(name string) *EmitResult {
				r, err := Emit(&ServerConfig{Name: name, URL: "https://" + name + ".example.com/mcp"}, d.Provider)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			// The user's own entry, outside any block of ours.
			foreign := emit("foreign-entry")
			var own []string
			for _, l := range strings.Split(string(foreign.Content), "\n") {
				if !strings.HasPrefix(l, "#") {
					own = append(own, l)
				}
			}
			path := filepath.Join(dir, foreign.FilePath)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Join(own, "\n")), 0o600); err != nil {
				t.Fatal(err)
			}
			results := []*EmitResult{emit("server-one"), emit("server-two")}
			if strings.HasSuffix(foreign.FilePath, ".toml") {
				// One managed block holds every entry: the bodies are joined.
				joined := *results[0]
				joined.Content = append(append(append([]byte(nil), results[0].Content...), '\n'), results[1].Content...)
				results = []*EmitResult{&joined}
			}
			if _, err := Apply(results, dir, false); err != nil {
				t.Fatal(err)
			}
			check := func(want map[string]bool) {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for name, present := range want {
					if strings.Contains(string(data), name) != present {
						t.Errorf("%s present != %v:\n%s", name, present, data)
					}
				}
			}
			check(map[string]bool{"server-one": true, "server-two": true, "foreign-entry": true})
			// Codex keeps one block: with another entry staying, the client
			// cuts the departing table alone (removeMCPEntries).
			var err error
			if d.Provider == ProviderCodex {
				_, err = RemoveCodexServer("server-one", dir, false)
			} else {
				_, err = Remove(&ServerConfig{Name: "server-one"}, d.Provider, dir, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			check(map[string]bool{"server-one": false, "server-two": true, "foreign-entry": true})
		})
	}
}
