package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// multiKBServer supplies the two client endpoints exercised by connect: /health
// enumerates the KBs and each sync_pull call returns an empty valid manifest.
func multiKBServer(t *testing.T, health string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(health))
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": `{"revision":"test","artifacts":[]}`}},
		}})
	}))
}

func TestEnumerateKBs_HealthShapes(t *testing.T) {
	for _, tc := range []struct {
		name, health string
		present      bool
		want         []string
	}{
		{"present", `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"}]}`, true, []string{"alpha", "beta"}},
		{"absent", `{"status":"ok"}`, false, nil},
		{"empty", `{"status":"ok","kbs":[]}`, true, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := multiKBServer(t, tc.health)
			defer srv.Close()
			facts, err := enumerateKBs(srv.URL+"/mcp", false, "", false)
			if err != nil || facts.Listed != tc.present || strings.Join(facts.Names, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("enumerateKBs = (%v, %v, %v), want (%v, %v, nil)", facts.Names, facts.Listed, err, tc.want, tc.present)
			}
		})
	}
}

func TestDoConnect_PerKBEntries_AllProviders(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"},{"name":"gamma"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	providers := []string{"claude", "codex", "kiro", "opencode"}
	// D190: a first multi-KB connect must name its KBs; "all" is the explicit
	// way to say "every mounted one", which is what this case is about.
	res, err := doConnect(connectOptions{Providers: providers, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}", KBs: []string{"all"}})
	if err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if got, want := strings.Join(res.MCPEntries, ","), "cartographer-alpha,cartographer-beta,cartographer-gamma"; got != want {
		t.Fatalf("MCPEntries = %q, want %q", got, want)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || strings.Join(cfg.KnownKBs, ",") != "alpha,beta,gamma" {
		t.Fatalf("persisted KBs = %v, err=%v", cfg.KnownKBs, err)
	}
	for _, provider := range providers {
		r, err := configurator.Emit(&configurator.ServerConfig{Name: "placeholder"}, configurator.Provider(provider))
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, r.FilePath))
		if err != nil {
			t.Fatalf("%s config: %v", provider, err)
		}
		for _, kb := range []string{"alpha", "beta", "gamma"} {
			name := "cartographer-" + kb
			if !strings.Contains(string(data), name) || !strings.Contains(string(data), "kb="+kb) {
				t.Errorf("%s missing scoped %s entry: %s", provider, name, data)
			}
		}
	}
}

// TestKiroFlatNamespaceWarning covers the D152 rework: the warning fires only
// when a flat-namespace provider would receive >=2 KBs that register their tools
// **unprefixed**, reading the effective prefixes /health advertises (D120). The
// pre-D152 version was unconditional on >=2 entries and fired on every sync of a
// deployment where nothing was wrong.
func TestKiroFlatNamespaceWarning(t *testing.T) {
	twoEntries := []mcpEntry{{Name: "cartographer-alpha", KBName: "alpha"}, {Name: "cartographer-beta", KBName: "beta"}}
	threeEntries := append(append([]mcpEntry{}, twoEntries...), mcpEntry{Name: "cartographer-gamma", KBName: "gamma"})
	oneEntry := []mcpEntry{{Name: "cartographer", KBName: "alpha"}}
	bothUnprefixed := map[string]string{"alpha": "", "beta": ""}
	bothPrefixed := map[string]string{"alpha": "a", "beta": "b"}
	// Three KBs, only one unprefixed: safe, and the case that produced the
	// reported false positive on every sync.
	oneUnprefixed := map[string]string{"alpha": "", "beta": "b", "gamma": "g"}

	t.Run("two unprefixed KBs warn and are named", func(t *testing.T) {
		w := kiroFlatNamespaceWarning([]string{"kiro"}, map[string][]mcpEntry{"kiro": twoEntries}, bothUnprefixed, nil)
		if w == "" {
			t.Fatal("expected a warning")
		}
		for _, name := range []string{"alpha", "beta"} {
			if !strings.Contains(w, name) {
				t.Errorf("warning %q does not name %q", w, name)
			}
		}
		if !strings.Contains(w, "tool_prefix_mode: kb-name") {
			t.Errorf("warning %q does not offer the global remedy", w)
		}
	})

	t.Run("a single unprefixed KB is safe", func(t *testing.T) {
		if w := kiroFlatNamespaceWarning([]string{"kiro"}, map[string][]mcpEntry{"kiro": threeEntries}, oneUnprefixed, nil); w != "" {
			t.Errorf("expected silence with one unprefixed KB, got %q", w)
		}
	})

	t.Run("all prefixed is silent", func(t *testing.T) {
		if w := kiroFlatNamespaceWarning([]string{"kiro"}, map[string][]mcpEntry{"kiro": twoEntries}, bothPrefixed, nil); w != "" {
			t.Errorf("expected silence, got %q", w)
		}
	})

	t.Run("unverifiable prefixes still warn, and say why", func(t *testing.T) {
		w := kiroFlatNamespaceWarning([]string{"kiro"}, map[string][]mcpEntry{"kiro": twoEntries}, nil, errors.New("connection refused"))
		if w == "" {
			t.Fatal("expected a warning when the prefixes cannot be read")
		}
		if !strings.Contains(w, "connection refused") {
			t.Errorf("warning %q does not say why the prefixes are unknown", w)
		}
	})

	t.Run("a single entry is silent", func(t *testing.T) {
		if w := kiroFlatNamespaceWarning([]string{"kiro"}, map[string][]mcpEntry{"kiro": oneEntry}, bothUnprefixed, nil); w != "" {
			t.Errorf("expected no warning for a single entry, got %q", w)
		}
	})

	t.Run("no flat-namespace provider is silent", func(t *testing.T) {
		if w := kiroFlatNamespaceWarning([]string{"claude", "codex", "opencode"}, map[string][]mcpEntry{"kiro": twoEntries}, bothUnprefixed, nil); w != "" {
			t.Errorf("expected no warning without a flat-namespace provider, got %q", w)
		}
	})
}

// TestToolIdentifierBudgetWarning pins D201 against issue #273: Antigravity
// drops a tool whose "mcp_<server>_<tool>" identifier exceeds 64 characters.
func TestToolIdentifierBudgetWarning(t *testing.T) {
	listed := func(kbs ...client.HealthKB) serverFacts { return serverFacts{Listed: true, KBs: kbs} }
	issueFacts := listed(
		client.HealthKB{Name: "morbos-agentic-wiki", ToolPrefix: "morbos_agentic_wiki"},
		client.HealthKB{Name: "server-casa-kb", ToolPrefix: "server_casa_kb"},
	)
	issueEntries := []mcpEntry{
		{Name: "cartographer-morbos-agentic-wiki", KBName: "morbos-agentic-wiki"},
		{Name: "cartographer-server-casa-kb", KBName: "server-casa-kb"},
	}
	// The longest prefix the server's 48-char budget admits (48 - "__" - 20).
	longPrefix := strings.Repeat("p", 26)

	t.Run("issue #273 entries warn with the computed length", func(t *testing.T) {
		w := toolIdentifierBudgetWarning([]string{"antigravity"}, map[string][]mcpEntry{"antigravity": issueEntries}, issueFacts, nil)
		// 4 + 32 + 1 + len("morbos_agentic_wiki__git_conflict_resolve") = 78, as the issue measured.
		for _, want := range []string{`"cartographer-morbos-agentic-wiki" (up to 78)`, `"cartographer-server-casa-kb" (up to 68)`, "mount_mode: routed", "tool_prefix"} {
			if !strings.Contains(w, want) {
				t.Errorf("warning %q does not contain %q", w, want)
			}
		}
	})

	t.Run("short prefixes fit and are silent", func(t *testing.T) {
		facts := listed(client.HealthKB{Name: "a", ToolPrefix: "a"}, client.HealthKB{Name: "b", ToolPrefix: "b"})
		entries := []mcpEntry{{Name: "cartographer-a", KBName: "a"}, {Name: "cartographer-b", KBName: "b"}}
		if w := toolIdentifierBudgetWarning([]string{"antigravity"}, map[string][]mcpEntry{"antigravity": entries}, facts, nil); w != "" {
			t.Errorf("expected silence, got %q", w)
		}
	})

	t.Run("a single-KB bare entry carries that KB's prefix", func(t *testing.T) {
		facts := listed(client.HealthKB{Name: "kb", ToolPrefix: longPrefix})
		entries := []mcpEntry{{Name: "cartographer"}}
		if w := toolIdentifierBudgetWarning([]string{"antigravity"}, map[string][]mcpEntry{"antigravity": entries}, facts, nil); !strings.Contains(w, "(up to 65)") {
			t.Errorf("expected a 65-char overflow warning, got %q", w)
		}
	})

	t.Run("a routed entry carries unprefixed tools and is silent", func(t *testing.T) {
		facts := issueFacts
		facts.RoutedPath = "/mcp/routed"
		entries := []mcpEntry{{Name: "cartographer"}}
		if w := toolIdentifierBudgetWarning([]string{"antigravity"}, map[string][]mcpEntry{"antigravity": entries}, facts, nil); w != "" {
			t.Errorf("expected silence for a routed entry, got %q", w)
		}
	})

	t.Run("a provider without a limit is silent", func(t *testing.T) {
		if w := toolIdentifierBudgetWarning([]string{"claude", "kiro"}, map[string][]mcpEntry{"claude": issueEntries, "kiro": issueEntries}, issueFacts, nil); w != "" {
			t.Errorf("expected silence without a limited provider, got %q", w)
		}
	})

	t.Run("unknown prefixes are silent", func(t *testing.T) {
		byProvider := map[string][]mcpEntry{"antigravity": issueEntries}
		if w := toolIdentifierBudgetWarning([]string{"antigravity"}, byProvider, issueFacts, errors.New("unreachable")); w != "" {
			t.Errorf("expected silence on a health error, got %q", w)
		}
		if w := toolIdentifierBudgetWarning([]string{"antigravity"}, byProvider, serverFacts{}, nil); w != "" {
			t.Errorf("expected silence when /health lists no KBs, got %q", w)
		}
	})
}

// TestDoConnect_Kiro_MultiKB_WarnsFlatNamespace exercises the warning through
// doConnect end-to-end: connecting kiro to a 2-KB server surfaces the
// warning in connectResult.Warnings (rendered on stderr by
// printConnectResult).
func TestDoConnect_Kiro_MultiKB_WarnsFlatNamespace(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	res, err := doConnect(connectOptions{Providers: []string{"kiro"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}", KBs: []string{"all"}})
	if err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "flat MCP tool namespace") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a flat-namespace warning in %v", res.Warnings)
	}
}

func TestEntriesForKBs_SingleStaysBare(t *testing.T) {
	entries, err := entriesForKBs("wiki", "https://example.test/mcp", []string{"only"}, []string{"only"}, "", false)
	if err != nil || len(entries) != 1 || entries[0].Name != "wiki" || entries[0].URL != "https://example.test/mcp" {
		t.Fatalf("entriesForKBs = %+v, %v; want one bare entry", entries, err)
	}
}

func TestDoConnect_SingleKB_BareEntry_AllProviders(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"only"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	providers := []string{"claude", "codex", "kiro", "opencode"}
	res, err := doConnect(connectOptions{Providers: providers, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.MCPEntries, ","); got != "cartographer" {
		t.Fatalf("MCPEntries = %q, want bare cartographer", got)
	}
	for _, provider := range providers {
		r, _ := configurator.Emit(&configurator.ServerConfig{Name: "placeholder"}, configurator.Provider(provider))
		data, err := os.ReadFile(filepath.Join(dir, r.FilePath))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "cartographer") || strings.Contains(string(data), "cartographer-only") {
			t.Errorf("%s did not retain exactly the bare entry: %s", provider, data)
		}
	}
}

func TestRemoveMCPEntries_RemovesEveryManagedEntry(t *testing.T) {
	dir := t.TempDir()
	entries, err := entriesForKBs("wiki", "https://example.test/mcp", []string{"a", "b"}, []string{"a", "b"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := applyMCPEntries(sameEntriesFor([]string{"claude", "codex", "kiro", "opencode"}, entries), []string{"claude", "codex", "kiro", "opencode"}, dir, nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := removeMCPEntries("wiki", []string{"a", "b"}, []string{"claude", "codex", "kiro", "opencode"}, dir, nil, false, "", false, nil); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"claude", "codex", "kiro", "opencode"} {
		r, _ := configurator.Emit(&configurator.ServerConfig{Name: "placeholder"}, configurator.Provider(provider))
		data, err := os.ReadFile(filepath.Join(dir, r.FilePath))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "wiki-a") || strings.Contains(string(data), "wiki-b") {
			t.Errorf("%s still contains managed multi-KB entry: %s", provider, data)
		}
	}
}

func TestCmdSync_ReconcilesOneToManyAndBack(t *testing.T) {
	health := `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"}]}`
	srv := multiKBServer(t, health)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)

	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"claude"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	bare, _ := entriesForKBs("wiki", cfg.ServerURL, cfg.KnownKBs, cfg.KnownKBs, "", false)
	if _, _, err := applyMCPEntries(sameEntriesFor(cfg.Agents, bare), cfg.Agents, dir, nil, false, "", false); err != nil {
		t.Fatal(err)
	}

	if code := cmdSync(nil); code != 0 {
		t.Fatalf("sync 1→2 = %d", code)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil || !strings.Contains(string(data), "wiki-alpha") || !strings.Contains(string(data), "wiki-beta") || strings.Contains(string(data), `"wiki":`) {
		t.Fatalf("1→2 entries = %s, err=%v", data, err)
	}
	updated, err := clientconfig.Load(dir)
	if err != nil || strings.Join(updated.KnownKBs, ",") != "alpha,beta" {
		t.Fatalf("1→2 persisted KBs = %v, err=%v", updated.KnownKBs, err)
	}

	// A fresh server instance is enough to model a KB disappearing while
	// keeping the same client configuration and provider files.
	srv.Close()
	srv = multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	updated.ServerURL = srv.URL + "/mcp"
	if err := clientconfig.Save(dir, updated); err != nil {
		t.Fatal(err)
	}
	if code := cmdSync(nil); code != 0 {
		t.Fatalf("sync 2→1 = %d", code)
	}
	data, err = os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil || !strings.Contains(string(data), `"wiki":`) || strings.Contains(string(data), "wiki-alpha") || strings.Contains(string(data), "wiki-beta") {
		t.Fatalf("2→1 entries = %s, err=%v", data, err)
	}
}

func TestDoDisconnect_RemovesPersistedPerKBEntries(t *testing.T) {
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: "https://example.test/mcp", ServerName: "wiki", Agents: []string{"claude"}, KnownKBs: []string{"alpha", "beta"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	entries, _ := entriesForKBs("wiki", cfg.ServerURL, cfg.KnownKBs, cfg.KnownKBs, "", false)
	if _, _, err := applyMCPEntries(sameEntriesFor(cfg.Agents, entries), cfg.Agents, dir, nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := doDisconnect(disconnectOptions{Providers: []string{"claude"}, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if os.IsNotExist(err) {
		return // nothing else in it: the file went with the entries (#1269)
	}
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "wiki-alpha") || strings.Contains(string(data), "wiki-beta") {
		t.Errorf("disconnect left a per-KB entry: %s", data)
	}
}

func TestCmdSync_ServerDownKeepsMCPEntriesAndKBs(t *testing.T) {
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: "http://127.0.0.1:1/mcp", ServerName: "wiki", Agents: []string{"claude"}, KnownKBs: []string{"alpha", "beta"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	entries, _ := entriesForKBs("wiki", cfg.ServerURL, cfg.KnownKBs, cfg.KnownKBs, "", false)
	if _, _, err := applyMCPEntries(sameEntriesFor(cfg.Agents, entries), cfg.Agents, dir, nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	beforeConfig, err := os.ReadFile(clientconfig.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	beforeMCP, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if code := cmdSync(nil); code != 2 {
		t.Fatalf("sync against down server = %d, want 2", code)
	}
	afterConfig, _ := os.ReadFile(clientconfig.Path(dir))
	afterMCP, _ := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if string(afterConfig) != string(beforeConfig) || string(afterMCP) != string(beforeMCP) {
		t.Error("server-down sync changed persisted KBs or MCP entries")
	}
}

func TestDoConnect_Codex_RepairsConfigDuplicatedByCodexRewrite(t *testing.T) {
	// Acceptance for D99: connect on a config.toml Codex rewrote (markers gone,
	// our table left behind) must leave a single [mcp_servers.cartographer],
	// keep every unrelated user section, and say why the file changed.
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"only"}]}`)
	defer srv.Close()

	dir := t.TempDir()
	configPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	broken := `model = "gpt-5.6-terra"

[mcp_servers.cartographer]
bearer_token_env_var = "CARTOGRAPHER_TOKENS"
url = "https://cartographer.example.test/mcp"

[mcp_servers.openaiDeveloperDocs]
url = "https://developers.openai.com/mcp"

[mcp_servers.cartographer]
url = "https://cartographer.example.test/mcp"
bearer_token_env_var = "CARTOGRAPHER_TOKENS"
`
	if err := os.WriteFile(configPath, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := doConnect(connectOptions{Providers: []string{"codex"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"})
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if n := strings.Count(got, "[mcp_servers.cartographer]"); n != 1 {
		t.Errorf("expected exactly 1 [mcp_servers.cartographer] after connect, found %d:\n%s", n, got)
	}
	for _, want := range []string{`model = "gpt-5.6-terra"`, "[mcp_servers.openaiDeveloperDocs]"} {
		if !strings.Contains(got, want) {
			t.Errorf("unrelated content %q lost:\n%s", want, got)
		}
	}
	if len(res.Warnings) == 0 {
		t.Error("the adopted duplicates must be reported through connectResult.Warnings")
	}
}

// sameEntriesFor is the pre-D170 shape — every provider receiving the same MCP
// entry set — for tests that do not exercise bindings.
func sameEntriesFor(providers []string, entries []mcpEntry) map[string][]mcpEntry {
	out := make(map[string][]mcpEntry, len(providers))
	for _, p := range providers {
		out[p] = entries
	}
	return out
}

// --- D170: entry shape vs entry set ---

// TestEntriesForKBs_ShapeFromServerSetFromBinding pins the trap: bare /mcp
// auto-routes only when the SERVER mounts one KB, so a client bound to one of
// four still needs ?kb=. Deriving the shape from the binding's length would
// hand that client a bare entry the server answers with 400.
func TestEntriesForKBs_ShapeFromServerSetFromBinding(t *testing.T) {
	cases := []struct {
		name      string
		mounted   []string
		bound     []string
		wantNames []string
		wantQuery bool
	}{
		{
			name:      "single-KB server: bare entry, whatever the binding says",
			mounted:   []string{"only"},
			bound:     []string{"only"},
			wantNames: []string{"wiki"},
		},
		{
			name:      "multi-KB server, bound to all: one entry per KB",
			mounted:   []string{"a", "b"},
			bound:     []string{"a", "b"},
			wantNames: []string{"wiki-a", "wiki-b"},
			wantQuery: true,
		},
		{
			name:      "multi-KB server, bound to one: still a scoped entry",
			mounted:   []string{"a", "b", "c", "d"},
			bound:     []string{"b"},
			wantNames: []string{"wiki-b"},
			wantQuery: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries, err := entriesForKBs("wiki", "https://example.test/mcp", tc.mounted, tc.bound, "", false)
			if err != nil {
				t.Fatalf("entriesForKBs: %v", err)
			}
			if got := strings.Join(entryNames(entries), ","); got != strings.Join(tc.wantNames, ",") {
				t.Errorf("names = %q, want %q", got, strings.Join(tc.wantNames, ","))
			}
			for _, e := range entries {
				if strings.Contains(e.URL, "kb=") != tc.wantQuery {
					t.Errorf("URL %q: kb= present = %v, want %v", e.URL, !tc.wantQuery, tc.wantQuery)
				}
			}
		})
	}
}

// TestEntriesByProviderForKBs_EmptyBindingGetsNoEntry: a provider explicitly
// bound to nothing must not be handed a way in.
func TestEntriesByProviderForKBs_EmptyBindingGetsNoEntry(t *testing.T) {
	cfg := &clientconfig.Config{
		ServerName: "wiki", Agents: []string{"claude", "codex"},
		KnownKBs: []string{"a", "b"},
		Clients: map[string]clientconfig.ClientBinding{
			"claude": {KBsSet: true},
			"codex":  {KBs: []string{"a"}},
		},
	}
	byProvider, err := entriesByProviderForKBs(cfg, cfg.Agents, "wiki", "https://example.test/mcp", cfg.KnownKBs, "")
	if err != nil {
		t.Fatalf("entriesByProviderForKBs: %v", err)
	}
	if len(byProvider["claude"]) != 0 {
		t.Errorf("claude got %+v, want no entry", byProvider["claude"])
	}
	if got := strings.Join(entryNames(byProvider["codex"]), ","); got != "wiki-a" {
		t.Errorf("codex got %q, want wiki-a", got)
	}
}

// TestManagedEntryNamesCoversEveryKnownKB pins the second trap: removal must be
// driven by the union of known KBs, never by a provider's filtered binding, or
// an unbound KB's entry is orphaned forever.
func TestManagedEntryNamesCoversEveryKnownKB(t *testing.T) {
	names := managedEntryNames("wiki", []string{"a", "b", "c"})
	for _, want := range []string{"wiki", "wiki-a", "wiki-b", "wiki-c"} {
		found := false
		for _, n := range names {
			if n == want {
				found = true
			}
		}
		if !found {
			t.Errorf("managedEntryNames missing %q: %v", want, names)
		}
	}
}

// --- least-privilege first connect (D190) ---

func TestResolveKBSelection(t *testing.T) {
	mounted := []string{"alpha", "beta", "gamma"}
	for _, tc := range []struct {
		name      string
		selection []string
		mounted   []string
		listed    bool
		want      []string
		wantErr   string
	}{
		{name: "one KB needs no choice", mounted: []string{"alpha"}, listed: true, want: []string{"alpha"}},
		{name: "several KBs and no choice is an error", mounted: mounted, listed: true,
			wantErr: "choose which ones this client receives"},
		{name: "all is explicit and expands to the mounted names", selection: []string{"all"},
			mounted: mounted, listed: true, want: mounted},
		{name: "named KBs", selection: []string{"alpha", "gamma"}, mounted: mounted, listed: true,
			want: []string{"alpha", "gamma"}},
		{name: "duplicates collapse", selection: []string{"alpha", "alpha"}, mounted: mounted, listed: true,
			want: []string{"alpha"}},
		{name: "unknown KB names the mounted ones", selection: []string{"delta"}, mounted: mounted, listed: true,
			wantErr: "this server mounts alpha, beta, gamma"},
		{name: "empty value is an error, not none", selection: []string{""}, mounted: mounted, listed: true,
			wantErr: "empty name"},
		{name: "all cannot be combined", selection: []string{"all", "alpha"}, mounted: mounted, listed: true,
			wantErr: "cannot be combined"},
		{name: "all needs a KB list", selection: []string{"all"}, mounted: nil, listed: false,
			wantErr: "could not be read"},
		{name: "unreachable server with no selection is not an error", mounted: nil, listed: false},
		{name: "an unlisted server does not validate names", selection: []string{"alpha"}, listed: false,
			want: []string{"alpha"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveKBSelection(tc.selection, tc.mounted, tc.listed)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected an error containing %q, got %v", tc.wantErr, got)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v; want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("selection = %v; want %v", got, tc.want)
			}
		})
	}
}

// The core guarantee: no ordering of commands can materialize an artifact from
// a KB the operator did not name. A scripted first connect against a multi-KB
// server fails, and writes nothing at all.
func TestDoConnect_MultiKB_WithoutSelection_FailsAndWritesNothing(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"},{"name":"gamma"}]}`)
	defer srv.Close()
	dir := t.TempDir()

	_, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"})
	if err == nil {
		t.Fatal("a first multi-KB connect with no --kb must fail")
	}
	for _, want := range []string{"alpha", "beta", "gamma", "--kb"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error must name %q: %v", want, err)
		}
	}

	if names := dirEntries(t, dir); len(names) != 0 {
		t.Errorf("nothing may be written before the choice is made, found: %v", names)
	}
}

func TestDoConnect_KBSelection_BindsOnlyWhatWasNamed(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"},{"name":"gamma"}]}`)
	defer srv.Close()
	dir := t.TempDir()

	res, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}", KBs: []string{"beta"}})
	if err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if got, want := strings.Join(res.MCPEntries, ","), "cartographer-beta"; got != want {
		t.Errorf("MCPEntries = %q, want %q", got, want)
	}

	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	bound, explicit := cfg.BoundKBs("claude")
	if !explicit {
		t.Fatal("the binding must be explicit, not the implicit 'all known' default")
	}
	if strings.Join(bound, ",") != "beta" {
		t.Errorf("bound = %v; want [beta]", bound)
	}
}

// A single-KB server needs no flag: there is nothing to choose.
func TestDoConnect_SingleKB_NeedsNoSelection(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()

	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"}); err != nil {
		t.Fatalf("doConnect on a single-KB server: %v", err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if bound, explicit := cfg.BoundKBs("claude"); !explicit || strings.Join(bound, ",") != "alpha" {
		t.Errorf("bound = %v (explicit=%v); want an explicit [alpha]", bound, explicit)
	}
}

// An already-bound provider is not a first connect: its recorded choice stands
// and a re-run never re-opens a catalogue the operator narrowed.
func TestDoConnect_ExistingBinding_IsPreserved(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"},{"name":"gamma"}]}`)
	defer srv.Close()
	dir := t.TempDir()

	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}", KBs: []string{"beta"}}); err != nil {
		t.Fatalf("first doConnect: %v", err)
	}
	// The same command again, with no --kb: it must neither fail nor widen.
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"}); err != nil {
		t.Fatalf("second doConnect: %v", err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if bound, _ := cfg.BoundKBs("claude"); strings.Join(bound, ",") != "beta" {
		t.Errorf("bound = %v; want it unchanged at [beta]", bound)
	}
}

func TestDoConnect_UnknownKB_FailsBeforeAnyWrite(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"}]}`)
	defer srv.Close()
	dir := t.TempDir()

	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}", KBs: []string{"delta"}}); err == nil {
		t.Fatal("an unmounted KB name must fail")
	}
	if names := dirEntries(t, dir); len(names) != 0 {
		t.Errorf("a rejected selection must write nothing, found %v", names)
	}
}

// TestEntriesForKBs_Routed_OneEntry is D187's client-side acceptance: a server
// with three KBs produces ONE MCP entry, pointing at the routed endpoint, with
// no ?kb= in the URL — the KB now travels in each tool call.
func TestEntriesForKBs_Routed_OneEntry(t *testing.T) {
	entries, err := entriesForKBs("wiki", "https://example.test/mcp", []string{"a", "b", "c"}, []string{"a", "b", "c"}, "/mcp/routed", false)
	if err != nil {
		t.Fatalf("entriesForKBs: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("routed server produced %d entries, want 1: %+v", len(entries), entries)
	}
	if entries[0].Name != "wiki" {
		t.Errorf("entry name = %q, want the bare server name", entries[0].Name)
	}
	if !strings.HasSuffix(entries[0].URL, "/mcp/routed?provisioned=1") {
		t.Errorf("entry URL = %q, want the routed path", entries[0].URL)
	}
	if strings.Contains(entries[0].URL, "kb=") {
		t.Errorf("entry URL carries a kb selector: %q", entries[0].URL)
	}
}

// TestEntriesForKBs_Routed_ExplicitBindingTravelsInTheURL (D288): an explicit
// binding is one entry whose URL carries ?kbs=, sorted and comma-joined; a
// name the server no longer mounts is left out, because the server refuses an
// unknown name with a 400.
func TestEntriesForKBs_Routed_ExplicitBindingTravelsInTheURL(t *testing.T) {
	entries, err := entriesForKBs("wiki", "https://example.test/mcp", []string{"a", "b", "c"}, []string{"c", "a", "gone"}, "/mcp/routed", true)
	if err != nil {
		t.Fatalf("entriesForKBs: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "wiki" {
		t.Fatalf("entries = %+v, want the single routed entry", entries)
	}
	if want := "https://example.test/mcp/routed?kbs=a,c&provisioned=1"; entries[0].URL != want {
		t.Errorf("entry URL = %q, want %q", entries[0].URL, want)
	}
}

// TestEntriesForKBs_Routed_DefaultBindingHasNoKBS: the default binding means
// "every KB the server mounts", so a KB added later reaches the provider
// without a rewrite.
func TestEntriesForKBs_Routed_DefaultBindingHasNoKBS(t *testing.T) {
	entries, err := entriesForKBs("wiki", "https://example.test/mcp", []string{"a", "b"}, []string{"a", "b"}, "/mcp/routed", false)
	if err != nil {
		t.Fatalf("entriesForKBs: %v", err)
	}
	if len(entries) != 1 || entries[0].URL != "https://example.test/mcp/routed?provisioned=1" {
		t.Fatalf("entries = %+v, want the bare routed URL", entries)
	}
}

// TestEntriesByProviderForKBs_Routed_PerProviderBinding: two providers with
// different bindings against one routed server get one entry each, each with
// its own ?kbs=; a provider bound only to vanished KBs gets none.
func TestEntriesByProviderForKBs_Routed_PerProviderBinding(t *testing.T) {
	cfg := &clientconfig.Config{
		ServerURL: "https://example.test/mcp", ServerName: "wiki", KnownKBs: []string{"a", "b", "c"},
		Clients: map[string]clientconfig.ClientBinding{
			"claude": {KBs: []string{"b"}},
			"codex":  {KBs: []string{"a", "b"}},
			"kiro":   {KBs: []string{"gone"}},
		},
	}
	got, err := entriesByProviderForKBs(cfg, []string{"claude", "codex", "kiro", "opencode"}, "wiki", cfg.ServerURL, []string{"a", "b", "c"}, "/mcp/routed")
	if err != nil {
		t.Fatalf("entriesByProviderForKBs: %v", err)
	}
	want := map[string]string{
		"claude":   "https://example.test/mcp/routed?kbs=b&provisioned=1",
		"codex":    "https://example.test/mcp/routed?kbs=a,b&provisioned=1",
		"opencode": "https://example.test/mcp/routed?provisioned=1",
	}
	for p, url := range want {
		if len(got[p]) != 1 || got[p][0].URL != url {
			t.Errorf("%s entries = %+v, want one at %s", p, got[p], url)
		}
	}
	if len(got["kiro"]) != 0 {
		t.Errorf("kiro bound only to a vanished KB got %+v, want none", got["kiro"])
	}
}

// TestManagedEntryNames_CoversModeSwitch: switching a deployment between the
// two topologies must not leave orphan entries behind. The removal set has to
// name both shapes, because a reconnect removes what the client owned before
// it writes what it owns now.
func TestManagedEntryNames_CoversModeSwitch(t *testing.T) {
	names := managedEntryNames("wiki", []string{"a", "b"})
	want := map[string]bool{"wiki": false, "wiki-a": false, "wiki-b": false}
	for _, n := range names {
		if _, ok := want[n]; ok {
			want[n] = true
		}
	}
	for n, seen := range want {
		if !seen {
			t.Errorf("managedEntryNames does not cover %q: a %s entry would survive a mode switch", n, n)
		}
	}
}

func TestApplyRemoveMCPEntries_EveryDeclaredClaudeDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home, extra := t.TempDir(), t.TempDir()
	cfg := &clientconfig.Config{Clients: map[string]clientconfig.ClientBinding{"claude": {ConfigDirs: []string{extra, extra, home}}}}
	dirs, warns := claudeConfigDirs(home, cfg)
	if len(dirs) != 1 || dirs[0] != extra || len(warns) != 0 {
		t.Fatalf("dirs=%v warns=%v, want [%s] and none (dedupe, home folded)", dirs, warns, extra)
	}
	old, _ := entriesForKBs("wiki", "https://old.example.test/mcp", []string{"a"}, []string{"a"}, "", false)
	if _, _, err := applyMCPEntries(sameEntriesFor([]string{"claude"}, old), []string{"claude"}, home, dirs, false, "", false); err != nil {
		t.Fatal(err)
	}
	// Rename scenario: remove the old name, write the new URL; both files follow.
	cur, _ := entriesForKBs("wiki", "https://new.example.test/mcp", []string{"b"}, []string{"b"}, "", false)
	if _, _, err := removeMCPEntries("wiki", []string{"a"}, []string{"claude"}, home, dirs, false, "", false, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := applyMCPEntries(sameEntriesFor([]string{"claude"}, cur), []string{"claude"}, home, dirs, false, "", false); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, extra} {
		data, err := os.ReadFile(filepath.Join(d, ".claude.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "new.example.test") || strings.Contains(string(data), "old.example.test") {
			t.Errorf("%s/.claude.json not rewritten: %s", d, data)
		}
	}
}

func TestClaudeConfigDirs_Warnings(t *testing.T) {
	home, undeclared := t.TempDir(), t.TempDir()
	missing := filepath.Join(t.TempDir(), "absent")
	t.Setenv("CLAUDE_CONFIG_DIR", undeclared)
	cfg := &clientconfig.Config{Clients: map[string]clientconfig.ClientBinding{"claude": {ConfigDirs: []string{missing, "relative/dir"}}}}
	dirs, warns := claudeConfigDirs(home, cfg)
	if len(dirs) != 0 || len(warns) != 3 {
		t.Fatalf("dirs=%v warns=%v, want no dirs and 3 warnings", dirs, warns)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("a missing declared dir must never be created")
	}
	if !strings.Contains(warns[2], "providers.claude.config_dirs") || !strings.Contains(warns[2], undeclared) {
		t.Errorf("undeclared env warning = %q", warns[2])
	}
	if _, err := os.Stat(filepath.Join(undeclared, ".claude.json")); err == nil {
		t.Error("an undeclared env dir must stay untouched")
	}
}

// An entry names a writer only when every KB it can write to agrees on one
// (D904): each KB's identities entry decides, else the global git identity,
// and an entry open to KBs mounted later answers for every KB identities names.
func TestSetEntryAuthorsNeedsEveryReachedKBToAgree(t *testing.T) {
	const (
		git  = "Git Person <git@example.test>"
		work = "Work Person <work@example.test>"
		def  = "Default Person <default@example.test>"
	)
	for _, tc := range []struct {
		name              string
		identities        map[string]string
		mounted, bound    []string
		routed            string
		explicit          bool
		global            string
		perFolder, askGit bool
		want              []string
		warning           string
	}{
		{name: "git for every KB", mounted: []string{"a", "b"}, routed: "/mcp/routed", global: git, askGit: true, want: []string{git}},
		{name: "default before git", identities: map[string]string{"default": def}, mounted: []string{"a"}, routed: "/mcp/routed", global: git, want: []string{def}},
		{name: "a KB mounted later splits an open entry", identities: map[string]string{"work": work}, mounted: []string{"personal"}, routed: "/mcp/routed", global: git, askGit: true, want: []string{""}, warning: "(personal, work, any other KB)"},
		{name: "a KB outside the binding does not", identities: map[string]string{"work": work}, mounted: []string{"personal", "work"}, bound: []string{"personal"}, routed: "/mcp/routed", explicit: true, global: git, askGit: true, want: []string{git}},
		{name: "one entry per KB, one writer each", identities: map[string]string{"work": work}, mounted: []string{"personal", "work"}, bound: []string{"personal", "work"}, global: git, askGit: true, want: []string{git, work}},
		{name: "a KB kept authorless", identities: map[string]string{"work": ""}, mounted: []string{"work"}, global: git, want: []string{""}},
		{name: "a server naming no KB", identities: map[string]string{"work": work}, global: git, askGit: true, want: []string{""}, warning: "(work, any other KB)"},
		{name: "git by folder", mounted: []string{"a"}, bound: []string{"a"}, routed: "/mcp/routed", explicit: true, perFolder: true, askGit: true, want: []string{""}, warning: "includeIf"},
		{name: "git by folder, none on purpose", identities: map[string]string{"default": ""}, mounted: []string{"a"}, routed: "/mcp/routed", perFolder: true, want: []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound := tc.bound
			if bound == nil {
				bound = tc.mounted
			}
			entries, err := entriesForKBs("cartographer", "https://example.test/mcp", tc.mounted, bound, tc.routed, tc.explicit)
			if err != nil {
				t.Fatal(err)
			}
			byProvider := map[string][]mcpEntry{"claude": entries, "codex": append([]mcpEntry(nil), entries...)}
			asked := 0
			warnings := setEntryAuthors(&clientconfig.Config{Identities: tc.identities}, byProvider, func() (string, bool) {
				asked++
				return tc.global, tc.perFolder
			})
			if want := map[bool]int{true: 1, false: 0}[tc.askGit]; asked != want {
				t.Errorf("git asked %d times, want %d", asked, want)
			}
			for _, p := range []string{"claude", "codex"} {
				var got []string
				for _, e := range byProvider[p] {
					got = append(got, e.Author)
				}
				if strings.Join(got, "|") != strings.Join(tc.want, "|") {
					t.Errorf("%s authors = %q, want %q", p, got, tc.want)
				}
			}
			if tc.warning == "" && len(warnings) != 0 || tc.warning != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], tc.warning)) {
				t.Errorf("warnings = %q, want one holding %q", warnings, tc.warning)
			}
		})
	}
}

// A symlinked client config (D148) is refused for its provider alone: connect
// and sync still write every other provider, and report the refusal.
// openCodeConfig is OpenCode's global config file under dir, its parent
// directory created so a test can put a link in its place.
// #2055: when OpenCode 2.x left a native mcp.servers entry for the same name, it
// wins over the flat one, so a sync that wrote only the flat entry never reached
// the client. The apply converges on the native shape.
func TestApplyMCPEntries_OpenCodeNativeEntryIsReplacedNotShadowed(t *testing.T) {
	dir := t.TempDir()
	path := openCodeConfig(t, dir)
	const stale = `{"mcp":{"servers":{"cartographer":{"type":"remote","url":"https://stale.example.com/mcp"}}}}`
	if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	entries := map[string][]mcpEntry{"opencode": {{Name: "cartographer", URL: "https://new.example.com/mcp"}}}
	if _, _, err := applyMCPEntries(entries, []string{"opencode"}, dir, nil, false, "", false); err != nil {
		t.Fatalf("applyMCPEntries: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	entry, ok := configurator.MCPServerEntry(root, configurator.ProviderOpenCode, "cartographer")
	if !ok {
		t.Fatalf("no cartographer entry after apply: %s", data)
	}
	if got := entry.(map[string]any)["url"]; got != "https://new.example.com/mcp" {
		t.Errorf("url = %v, want the freshly emitted one: %s", got, data)
	}
	if _, flat := root["mcp"].(map[string]any)["cartographer"]; flat {
		t.Errorf("a flat entry was written beside the native one: %s", data)
	}
}

func TestApplyMCPEntries_OpenCode1WritesTheV1Shape(t *testing.T) {
	restore := openCodeMajorForEmit
	openCodeMajorForEmit = func() int { return 1 }
	t.Cleanup(func() { openCodeMajorForEmit = restore })

	dir := t.TempDir()
	path := openCodeConfig(t, dir)
	entries := map[string][]mcpEntry{"opencode": {{Name: "cartographer", URL: "https://mcp.example.com/mcp"}}}
	if _, _, err := applyMCPEntries(entries, []string{"opencode"}, dir, nil, true, "CARTOGRAPHER_TOKENS", false); err != nil {
		t.Fatalf("applyMCPEntries: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	mcp := root["mcp"].(map[string]any)
	if _, has := mcp["servers"]; has {
		t.Errorf("1.x must not get mcp.servers: %s", data)
	}
	entry, ok := mcp["cartographer"].(map[string]any)
	if !ok {
		t.Fatalf("no flat cartographer entry: %s", data)
	}
	if entry["enabled"] != true {
		t.Errorf("enabled = %v, want true (V1)", entry["enabled"])
	}
}

func openCodeConfig(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(configurator.OpenCodeConfigPath))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDoConnect_ASymlinkedProviderConfigDoesNotStopTheOtherProviders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "opencode.json")
	const original = `{"mcp":{"kept":{"type":"remote"}}}`
	if err := os.WriteFile(target, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, openCodeConfig(t, dir)); err != nil {
		t.Fatal(err)
	}
	res, err := doConnect(connectOptions{Providers: []string{"opencode", "claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"})
	if err != nil {
		t.Fatalf("doConnect = %v, want the refusal as a warning", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude.json")); err != nil {
		t.Errorf(".claude.json not written: %v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != original {
		t.Errorf("the link target changed: %s", b)
	}
	var named int
	for _, w := range res.Warnings {
		if strings.Contains(w, openCodeConfig(t, dir)) {
			named++
		}
	}
	if named != 1 {
		t.Errorf("warnings = %v, want exactly one naming the opencode.json link", res.Warnings)
	}
}

func TestCmdSync_ASymlinkedProviderConfigDoesNotStopTheOtherProviders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"},{"name":"beta"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"opencode", "claude"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "opencode.json")
	const original = `{"mcp":{"kept":{"type":"remote"}}}`
	if err := os.WriteFile(target, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, openCodeConfig(t, dir)); err != nil {
		t.Fatal(err)
	}
	if code := cmdSync(nil); code != exitPartiallyConnected {
		t.Fatalf("sync = %d, want 3 (a refused write, #2099) and the other providers still written", code)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil || !strings.Contains(string(data), "wiki-alpha") || !strings.Contains(string(data), "wiki-beta") {
		t.Fatalf("claude entries = %s, err=%v", data, err)
	}
	if b, _ := os.ReadFile(target); string(b) != original {
		t.Errorf("the link target changed: %s", b)
	}
}

// A stale per-KB entry that could not be removed (its config is behind a
// symlink) keeps its KB in known_kbs, or the next sync would no longer know the
// entry is ours to remove.
func TestCmdSync_ARefusedStaleEntryRemovalKeepsItsKBInKnownKBs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"opencode"}, KnownKBs: []string{"alpha", "beta"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	both, _ := entriesForKBs("wiki", cfg.ServerURL, cfg.KnownKBs, cfg.KnownKBs, "", false)
	if _, _, err := applyMCPEntries(sameEntriesFor(cfg.Agents, both), cfg.Agents, dir, nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "opencode.json")
	if err := os.Rename(openCodeConfig(t, dir), target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, openCodeConfig(t, dir)); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(target)

	if code := cmdSync(nil); code != exitPartiallyConnected {
		t.Fatalf("sync = %d, want 3 (a refused write, #2099) and the other providers still written", code)
	}
	if after, _ := os.ReadFile(target); string(after) != string(before) {
		t.Errorf("the link target changed:\n%s", after)
	}
	got, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.KnownKBs, ",") != "alpha,beta" {
		t.Errorf("known_kbs = %v, want beta kept so the next sync retries its removal", got.KnownKBs)
	}
}

// Only the KBs whose stale entry was refused stay in known_kbs; one whose entry
// was removed from the providers that hold it goes.
func TestCmdSync_OnlyTheKBsWhoseEntryWasRefusedAreRetained(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"opencode", "claude"}, KnownKBs: []string{"alpha", "beta", "gamma"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	entries := func(kbs ...string) []mcpEntry {
		e, _ := entriesForKBs("wiki", cfg.ServerURL, kbs, kbs, "", false)
		return e
	}
	// opencode holds beta (and alpha), claude holds gamma (and alpha).
	if _, _, err := applyMCPEntries(map[string][]mcpEntry{"opencode": entries("alpha", "beta"), "claude": entries("alpha", "gamma")}, cfg.Agents, dir, nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "opencode.json")
	if err := os.Rename(openCodeConfig(t, dir), target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, openCodeConfig(t, dir)); err != nil {
		t.Fatal(err)
	}

	if code := cmdSync(nil); code != exitPartiallyConnected {
		t.Fatalf("sync = %d, want 3 (a refused write, #2099) and the other providers still written", code)
	}
	got, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.KnownKBs, ",") != "alpha,beta" {
		t.Errorf("known_kbs = %v, want alpha and beta (refused) but not gamma (removed)", got.KnownKBs)
	}
}

func TestDoConnect_ARefusedStaleEntryRemovalKeepsItsKBInKnownKBs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"opencode"}, KnownKBs: []string{"alpha", "beta"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	both, _ := entriesForKBs("cartographer", cfg.ServerURL, cfg.KnownKBs, cfg.KnownKBs, "", false)
	if _, _, err := applyMCPEntries(sameEntriesFor(cfg.Agents, both), cfg.Agents, dir, nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "opencode.json")
	if err := os.Rename(openCodeConfig(t, dir), target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, openCodeConfig(t, dir)); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(target)

	if _, err := doConnect(connectOptions{Providers: []string{"opencode"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"alpha"}}); err != nil {
		t.Fatalf("doConnect = %v, want the refusal as a warning", err)
	}
	if after, _ := os.ReadFile(target); string(after) != string(before) {
		t.Errorf("the link target changed:\n%s", after)
	}
	got, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.KnownKBs, ",") != "alpha,beta" {
		t.Errorf("known_kbs = %v, want beta kept so the stale entry is still recognised as ours", got.KnownKBs)
	}
}

// A linked .git costs the exclude block a warning, not the projection.
func TestPrepareWorkspace_ALinkedGitDirIsAWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	real := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", real).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	ws := t.TempDir()
	if err := os.Symlink(filepath.Join(real, ".git"), filepath.Join(ws, ".git")); err != nil {
		t.Fatal(err)
	}
	exclude := filepath.Join(real, ".git", "info", "exclude")
	before, _ := os.ReadFile(exclude)
	p := syncProjection{Provider: "claude", Workspace: ws, BaseDir: ws, Scope: contract.ScopeProject}
	if err := prepareWorkspace(syncStreams{}, p, []string{"claude"}, false, rootsOwned); err != nil {
		t.Fatalf("prepareWorkspace = %v, want the refusal as a warning", err)
	}
	if after, _ := os.ReadFile(exclude); string(after) != string(before) {
		t.Errorf("the exclude file changed through the link:\n%s", after)
	}
}

// A provider whose client directory is a symlink (D148) has its bootstrap hook
// refused; the plain provider still gets its hook and lockfile entry, and the
// refused one is a warning naming the path, not a fatal error.
func symlinkedCodexDir(t *testing.T, dir string) string {
	t.Helper()
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(dir, ".codex")); err != nil {
		t.Fatal(err)
	}
	return elsewhere
}

func assertBootstrapOnlyForClaude(t *testing.T, dir, elsewhere string) {
	t.Helper()
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var claude bool
	for _, mf := range lf.ForProvider("claude").Managed {
		if mf.Name == contract.BootstrapHookName {
			claude = true
		}
	}
	if !claude {
		t.Errorf("the plain provider got no bootstrap hook: %+v", lf.ForProvider("claude").Managed)
	}
	for _, mf := range lf.ForProvider("codex").Managed {
		if mf.Name == contract.BootstrapHookName {
			t.Errorf("the refused provider is recorded as installed: %+v", mf)
		}
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("a write went through the link: %v", entries)
	}
}

func TestDoConnect_ARefusedProviderDirectoryDoesNotStopTheBootstrapOfTheOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	elsewhere := symlinkedCodexDir(t, dir)
	res, err := doConnect(connectOptions{Providers: []string{"codex", "claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"})
	if err != nil {
		t.Fatalf("doConnect = %v, want the refusal as a warning", err)
	}
	var named bool
	for _, w := range res.Warnings {
		if strings.Contains(w, "bootstrap hook not installed") && strings.Contains(w, filepath.Join(dir, ".codex")) {
			named = true
		}
	}
	if !named {
		t.Errorf("warnings = %v, want one naming the .codex link", res.Warnings)
	}
	assertBootstrapOnlyForClaude(t, dir, elsewhere)
}

func TestCmdSync_ARefusedProviderDirectoryDoesNotStopTheBootstrapOfTheOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"codex", "claude"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	elsewhere := symlinkedCodexDir(t, dir)
	if code := cmdSync(nil); code != exitPartiallyConnected {
		t.Fatalf("sync = %d, want 3 (a refused write, #2099) and the other providers still written", code)
	}
	assertBootstrapOnlyForClaude(t, dir, elsewhere)
}

// D1184: access=read-min follows kbs= and precedes provisioned=1, for the
// provider that has it only.
func TestEntriesForKBs_Routed_AccessProfile(t *testing.T) {
	mounted := []string{"a", "b", "c"}
	for _, tc := range []struct {
		explicit bool
		bound    []string
		want     string
	}{
		{false, mounted, "https://example.test/mcp/routed?access=read-min&provisioned=1"},
		{true, []string{"c", "a"}, "https://example.test/mcp/routed?kbs=a,c&access=read-min&provisioned=1"},
	} {
		entries, err := entriesForKBsAccess("wiki", "https://example.test/mcp", mounted, tc.bound, "/mcp/routed", tc.explicit, "read-min", nil)
		if err != nil || len(entries) != 1 || entries[0].URL != tc.want {
			t.Errorf("explicit=%v: %+v %v, want %s", tc.explicit, entries, err, tc.want)
		}
	}
	cfg := &clientconfig.Config{
		ServerURL: "https://example.test/mcp", ServerName: "wiki", KnownKBs: mounted,
		Clients: map[string]clientconfig.ClientBinding{"claude": {Access: clientconfig.AccessReadMin}},
	}
	got, err := entriesByProviderForKBs(cfg, []string{"claude", "codex"}, "wiki", cfg.ServerURL, mounted, "/mcp/routed")
	if err != nil {
		t.Fatal(err)
	}
	if got["claude"][0].URL != "https://example.test/mcp/routed?access=read-min&provisioned=1" || got["codex"][0].URL != "https://example.test/mcp/routed?provisioned=1" {
		t.Errorf("claude=%+v codex=%+v", got["claude"], got["codex"])
	}
}

// #1409: readonly=<names> follows kbs= and access= and precedes provisioned=1,
// limited to the KBs the entry reaches, and is absent by default.
func TestEntriesForKBs_Routed_ReadOnlyKBs(t *testing.T) {
	mounted := []string{"a", "b", "c d"}
	const base = "https://example.test/mcp"
	for _, tc := range []struct {
		name     string
		explicit bool
		bound    []string
		access   string
		ro       []string
		want     string
	}{
		{"default", false, mounted, "", nil, base + "/routed?provisioned=1"},
		{"open entry", false, mounted, "", []string{"b", "gone"}, base + "/routed?readonly=b&provisioned=1"},
		{"escaped and not mounted left out", false, mounted, "", []string{"a", "c d", "zzz"}, base + "/routed?readonly=a,c+d&provisioned=1"},
		{"bound: only the reached", true, []string{"a", "b"}, "", []string{"b", "c d"}, base + "/routed?kbs=a,b&readonly=b&provisioned=1"},
		{"bound, none reached", true, []string{"a"}, "", []string{"b"}, base + "/routed?kbs=a&provisioned=1"},
		{"read-min wins", true, []string{"a", "b"}, "read-min", []string{"b"}, base + "/routed?kbs=a,b&access=read-min&provisioned=1"},
	} {
		entries, err := entriesForKBsAccess("wiki", base, mounted, tc.bound, "/mcp/routed", tc.explicit, tc.access, tc.ro)
		if err != nil || len(entries) != 1 || entries[0].URL != tc.want {
			t.Errorf("%s: %+v %v, want %s", tc.name, entries, err, tc.want)
		}
	}
}

func TestEntriesByProvider_ReadOnlyKBsPerProviderAndNonRouted(t *testing.T) {
	mounted := []string{"a", "b"}
	cfg := &clientconfig.Config{
		ServerURL: "https://example.test/mcp", ServerName: "wiki", KnownKBs: mounted,
		Clients: map[string]clientconfig.ClientBinding{"claude": {Access: clientconfig.AccessReadMin}, "codex": {KBs: []string{"a"}, KBsSet: true}},
	}
	if err := cfg.SetKBAccess("b", "read"); err != nil {
		t.Fatal(err)
	}
	got, err := entriesByProviderForKBs(cfg, []string{"claude", "codex", "kiro"}, "wiki", cfg.ServerURL, mounted, "/mcp/routed")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"claude": "https://example.test/mcp/routed?access=read-min&provisioned=1",
		"codex":  "https://example.test/mcp/routed?kbs=a&provisioned=1", // does not receive b
		"kiro":   "https://example.test/mcp/routed?readonly=b&provisioned=1",
	}
	for p, u := range want {
		if got[p][0].URL != u {
			t.Errorf("%s = %s, want %s", p, got[p][0].URL, u)
		}
	}
	// No routed endpoint: refuse, naming the KB, the key and the fix; a provider
	// that does not receive the KB is not in the way.
	if _, err := entriesByProviderForKBs(cfg, []string{"kiro"}, "wiki", cfg.ServerURL, mounted, ""); err == nil ||
		!strings.Contains(err.Error(), "knowledge_bases.b.access") || !strings.Contains(err.Error(), "routed") {
		t.Errorf("non-routed refusal = %v", err)
	}
	if _, err := entriesByProviderForKBs(cfg, []string{"codex"}, "wiki", cfg.ServerURL, mounted, ""); err != nil {
		t.Errorf("codex does not receive b: %v", err)
	}
	// Default config: not a byte of difference.
	plain := &clientconfig.Config{ServerURL: cfg.ServerURL, ServerName: "wiki", KnownKBs: mounted}
	got, err = entriesByProviderForKBs(plain, []string{"kiro"}, "wiki", cfg.ServerURL, mounted, "/mcp/routed")
	if err != nil || got["kiro"][0].URL != "https://example.test/mcp/routed?provisioned=1" {
		t.Errorf("default = %+v %v", got["kiro"], err)
	}
}

// A provider explicitly bound to no KBs gets no entry whatever the server
// mounts: a bare entry on an empty or one-KB server would be open and route to
// the next KB mounted.
func TestExplicitEmptyBindingGetsNoEntryOnAnySmallServer(t *testing.T) {
	cfg := &clientconfig.Config{Clients: map[string]clientconfig.ClientBinding{"codex": {KBsSet: true}}}
	for _, mounted := range [][]string{nil, {"a"}, {"a", "b"}} {
		got, err := entriesByProviderForKBs(cfg, []string{"codex"}, "wiki", "https://example.test/mcp", mounted, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(got["codex"]) != 0 {
			t.Errorf("mounted %v: entries = %+v, want none", mounted, got["codex"])
		}
	}
}

// #2056 review: the OpenCode version probe must not run for a client that does
// not write OpenCode's MCP section. A sync from a hook on a Claude-only machine
// would otherwise start whatever binary the repository's PATH calls `opencode`.
func TestOpenCodeMajorFor_ProbesOnlyForOpenCodeShape(t *testing.T) {
	restore := openCodeMajorForEmit
	t.Cleanup(func() { openCodeMajorForEmit = restore })
	calls := 0
	openCodeMajorForEmit = func() int { calls++; return 2 }

	if got := openCodeMajorFor("claude"); got != 0 || calls != 0 {
		t.Fatalf("claude: got %d with %d probe calls, want 0 with none", got, calls)
	}
	if got := openCodeMajorFor("opencode"); got != 2 || calls != 1 {
		t.Fatalf("opencode: got %d with %d probe calls, want 2 and one", got, calls)
	}
}

// One client config that is not JSON refuses its provider alone: the others are
// still written, sync exits 3, and the advice never says to delete the file.
func TestCmdSync_AnUnparsableProviderConfigDoesNotStopTheOtherProviders(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"opencode", "claude"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	const broken = `{"mcp": {`
	if err := os.WriteFile(openCodeConfig(t, dir), []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	errOut := withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	if code != exitPartiallyConnected {
		t.Fatalf("sync = %d, want 3 and the other providers still written", code)
	}
	for _, want := range []string{"sync refused to write: opencode", openCodeConfig(t, dir), "move it aside"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "allow_symlinks") {
		t.Errorf("an unparsable file got the symlink hint:\n%s", errOut)
	}
	if b, _ := os.ReadFile(openCodeConfig(t, dir)); string(b) != broken {
		t.Errorf("the broken file changed: %s", b)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil || !strings.Contains(string(data), srv.URL) {
		t.Fatalf("claude entries = %s, err=%v", data, err)
	}
}
