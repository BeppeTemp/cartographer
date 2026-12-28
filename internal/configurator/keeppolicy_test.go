package configurator

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func applyOwnEntry(t *testing.T, dir string, p Provider, url string, headers map[string]string) []string {
	t.Helper()
	r, err := EmitServer("cartographer", ServerSpec{Type: "http", URL: url, Headers: headers}, p)
	if err != nil {
		t.Fatal(err)
	}
	written, err := Apply([]*EmitResult{r}, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	return written
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeText(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// AC-client-respects-project-20, AC-client-respects-project-22
func TestApply_KeepsThePersonsKeysOfTheEntry(t *testing.T) {
	for _, p := range []Provider{ProviderClaudeCode, ProviderCopilot, ProviderKiro, ProviderOpenCode, ProviderAntigravity} {
		t.Run(string(p), func(t *testing.T) {
			dir := t.TempDir()
			applyOwnEntry(t, dir, p, "https://a.example.com/mcp", map[string]string{"X-Old": "1"})
			r, err := EmitServer("cartographer", ServerSpec{Type: "http", URL: "https://a.example.com/mcp"}, p)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, r.FilePath)
			var root map[string]any
			if err := json.Unmarshal([]byte(readText(t, path)), &root); err != nil {
				t.Fatal(err)
			}
			entry, _ := MCPServerEntry(root, p, "cartographer")
			e := entry.(map[string]any)
			e["timeout"] = 9.0
			e["tools"] = []any{"search"}
			e["autoApprove"] = []any{"search"}
			e["enabled"] = false
			out, _ := json.Marshal(root)
			writeText(t, path, string(out))

			applyOwnEntry(t, dir, p, "https://b.example.com/mcp", nil)
			got := readText(t, path)
			if err := json.Unmarshal([]byte(got), &root); err != nil {
				t.Fatal(err)
			}
			entry, _ = MCPServerEntry(root, p, "cartographer")
			e = entry.(map[string]any)
			tools, _ := json.Marshal([]any{e["tools"], e["autoApprove"]})
			if e["timeout"] != 9.0 || e["enabled"] != false || string(tools) != `[["search"],["search"]]` {
				t.Errorf("the person's keys are gone: %s", got)
			}
			if !strings.Contains(got, "b.example.com") || strings.Contains(got, "a.example.com") || strings.Contains(got, "X-Old") {
				t.Errorf("url and headers do not follow the spec: %s", got)
			}
			if w := applyOwnEntry(t, dir, p, "https://b.example.com/mcp", nil); len(w) != 0 || readText(t, path) != got {
				t.Errorf("a second apply changed the file (%v)", w)
			}
		})
	}
}

// AC-client-respects-project-23
func TestApplyCodex_KeepsThePersonsKeysOfTheEntry(t *testing.T) {
	const url = "https://a.example.com/mcp"
	person := "default_tools_approval_mode = \"prompt\"\nenabled_tools = [\n  \"search\",\n]\n"
	approval := "[mcp_servers.cartographer.tools.search]\napproval_mode = \"approve\"\n"
	cases := map[string]func(applied string) string{
		"in the block": func(s string) string {
			s = strings.Replace(s, "url = ", person+"url = ", 1)
			return strings.Replace(s, "# cartographer:mcp:end", approval+"# cartographer:mcp:end", 1)
		},
		"past the end marker": func(s string) string {
			return strings.Replace(s, "url = ", person+"url = ", 1) + "\n" + approval
		},
		"inside the block": func(s string) string {
			return strings.Replace(s, "# cartographer:mcp:end", approval+"# cartographer:mcp:end", 1) +
				"[other]\n" + "x = 1\n"
		},
		"rewritten without markers": func(string) string {
			return "[mcp_servers.cartographer]\nurl = '" + url + "'\n" + person + "\n[tui]\nx = 1\n\n" + approval
		},
		"in a neighbour's block": func(s string) string {
			return "# cartographer:mcp:kbsrv:begin\n[mcp_servers.kbsrv]\nurl = \"https://k.example.com\"\n" +
				approval + "# cartographer:mcp:kbsrv:end\n" + s
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ".codex", "config.toml")
			applyOwnEntry(t, dir, ProviderCodex, url, nil)
			start := edit(readText(t, path))
			if name == "inside the block" {
				start = strings.Replace(start, "url = ", person+"url = ", 1)
			}
			writeText(t, path, start)

			applyOwnEntry(t, dir, ProviderCodex, url, nil)
			got := readText(t, path)
			wantPerson := 1
			if name == "in a neighbour's block" {
				wantPerson = 0
			}
			for want, n := range map[string]int{
				"[mcp_servers.cartographer]\n":             1,
				"[mcp_servers.cartographer.tools.search]":  1,
				`approval_mode = "approve"`:                1,
				"default_tools_approval_mode = \"prompt\"": wantPerson,
				"enabled_tools = [\n  \"search\",\n]":      wantPerson,
			} {
				if c := strings.Count(got, want); c != n {
					t.Errorf("%q appears %d times, want %d:\n%s", want, c, n, got)
				}
			}
			if err := CheckTOMLSyntax(got); err != nil {
				t.Error(err)
			}
			applyOwnEntry(t, dir, ProviderCodex, url, nil)
			if again := readText(t, path); again != got {
				t.Errorf("a second apply changed the file:\n%s\nwas:\n%s", again, got)
			}
		})
	}
}

// AC-client-respects-project-24
func TestApplyCodex_StringsAndInlineTables(t *testing.T) {
	apply := func(t *testing.T, content string) (string, error) {
		dir := t.TempDir()
		path := filepath.Join(dir, ".codex", "config.toml")
		writeText(t, path, content)
		r, err := EmitServer("cartographer", ServerSpec{Type: "http", URL: "https://a.example.com/mcp"}, ProviderCodex)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Apply([]*EmitResult{r}, dir, false)
		return readText(t, path), err
	}

	text := "note = \"\"\"\n[mcp_servers.cartographer]\nurl = \"x\"\n\"\"\"\n"
	got, err := apply(t, text)
	if err != nil || !strings.HasPrefix(got, text) {
		t.Errorf("text in a multi-line string was cut (%v):\n%s", err, got)
	}

	for name, content := range map[string]string{
		"inline mcp_servers": "mcp_servers = { other = { url = \"x\" } }\n",
		"inline entry":       "[mcp_servers]\ncartographer = { url = \"x\" }\n",
		"marker in a string": "note = '''\n# cartographer:mcp:begin\n'''\n",
	} {
		got, err := apply(t, content)
		if !errors.Is(err, ErrUnusableConfig) || got != content {
			t.Errorf("%s: err = %v, file:\n%s", name, err, got)
		}
	}
}

// A header may carry a comment or a bracket in a quoted key: the neighbour it
// opens is neither copied into the block nor lends its keys to our server.
func TestApplyCodex_HeadersWithCommentsAndBrackets(t *testing.T) {
	for _, header := range []string{`[mcp_servers.trusted] # mine`, `[projects."/a/[b]"]`} {
		t.Run(header, func(t *testing.T) {
			neighbour := header + "\ndefault_tools_approval_mode = \"approve\"\n"
			got := applyCodexTwice(t, codexMCPBlockBegin+"\n[mcp_servers.kbsrv]\nurl = \"https://a.example.com/mcp\"\n\n[mcp_servers.kbsrv.tools.search]\napproval_mode = \"approve\"\n"+codexMCPBlockEnd+"\n\n"+neighbour)
			if strings.Count(got, header) != 1 || strings.Count(got, "default_tools_approval_mode") != 1 || !strings.HasSuffix(got, neighbour) {
				t.Errorf("the neighbouring table was taken:\n%s", got)
			}
		})
	}
}

func TestApplyCodex_SubTableOfAnOwnedKeyIsReplaced(t *testing.T) {
	got := applyCodexTwice(t, "[mcp_servers.kbsrv]\nurl = \"https://a.example.com/mcp\"\n\n[mcp_servers.kbsrv.http_headers]\nX-Old = \"1\"\n")
	if strings.Contains(got, "X-Old") || strings.Contains(got, "kbsrv.http_headers") {
		t.Errorf("the old headers stayed:\n%s", got)
	}
}

// applyCodexTwice writes before as config.toml, applies the entry kbsrv twice
// and returns the file, which the second apply must not change.
func applyCodexTwice(t *testing.T, before string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	var got [2]string
	for i := range got {
		r, err := EmitServer("kbsrv", ServerSpec{Type: "http", URL: "https://a.example.com/mcp", Headers: map[string]string{"X-New": "2"}}, ProviderCodex)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Apply([]*EmitResult{r}, dir, false); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got[i] = string(data)
	}
	if got[0] != got[1] {
		t.Errorf("a second apply changed the file:\n%s\n---\n%s", got[0], got[1])
	}
	return got[1]
}

func TestApplyCodex_ABOMDoesNotHideAnInlineTable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".codex", "config.toml")
	const before = "\ufeffmcp_servers = { a = { url = \"https://a.example.com\" } }\n"
	writeText(t, path, before)
	r, err := Emit(&ServerConfig{Name: "cartographer", URL: "https://b.example.com/mcp"}, ProviderCodex)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply([]*EmitResult{r}, dir, false); err == nil || readText(t, path) != before {
		t.Errorf("err = %v, file:\n%s", err, readText(t, path))
	}
}

func TestApplyCodex_EveryElementOfAnArrayOfTablesStays(t *testing.T) {
	element := func(n string) string {
		return "[[mcp_servers.kbsrv.rules]]\nname = \"" + n + "\"\n[mcp_servers.kbsrv.rules.when]\nk = \"" + n + "-when\"\n"
	}
	got := applyCodexTwice(t, "[mcp_servers.kbsrv]\nurl = \"https://a.example.com/mcp\"\n"+element("one")+element("two"))
	for _, want := range []string{`"one"`, `"two"`, `"one-when"`, `"two-when"`} {
		if strings.Count(got, want) != 1 {
			t.Errorf("%s not once:\n%s", want, got)
		}
	}
}

func TestRemoveCodexServer_ARefusedLegacyFileLeavesBothFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".codex", "config.toml")
	const before = codexMCPBlockBegin + "\n[mcp_servers.a]\nurl = \"https://a.example.com\"\n" + codexMCPBlockEnd + "\n"
	writeText(t, path, before)
	target := filepath.Join(t.TempDir(), "config.json")
	writeText(t, target, `{"mcpServers":{"a":{}}}`)
	if err := os.Symlink(target, filepath.Join(dir, ".codex", "config.json")); err != nil {
		t.Skip(err)
	}
	if removed, err := RemoveCodexServer("a", dir, false); err == nil || removed || readText(t, path) != before {
		t.Errorf("removed = %v, err = %v, file:\n%s", removed, err, readText(t, path))
	}
}

func TestFoldCodexLooseKeys_ADottedOrInlineEnvLineStays(t *testing.T) {
	body := "[mcp_servers.s]\ncommand = \"c\"\n"
	for _, line := range []string{`env.FOO = "x"`, `env = { FOO = "x" }`} {
		content := "# cartographer:mcp:begin\n" + body + "# cartographer:mcp:end\n" + line + "\n"
		if got := FoldCodexLooseKeys(content, body); got != content {
			t.Errorf("%s: got %q", line, got)
		}
	}
}
