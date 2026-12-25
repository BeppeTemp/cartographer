package provisioning

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

type jsonWriter struct {
	name  string
	file  string // relative to the base dir
	write func(base string) error
}

func jsonWriters() []jsonWriter {
	hookDir := func(base, rel string) (string, error) {
		dir := filepath.Join(base, rel, "hooks", "notify")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		spec := `{"event":"PreToolUse","matcher":"Bash","command":"echo hi"}`
		return dir, os.WriteFile(filepath.Join(dir, "hook.json"), []byte(spec), 0o644)
	}
	hook := func(rel string, register func(base, name, dir string) (string, bool, error)) func(string) error {
		return func(base string) error {
			dir, err := hookDir(base, rel)
			if err != nil {
				return err
			}
			_, _, err = register(base, "notify", dir)
			return err
		}
	}
	claude := func(base, name, dir string) (string, bool, error) {
		return registerHookSettings(base, "", name, dir)
	}
	return []jsonWriter{
		{"claude", ".claude/settings.json", hook(".claude", claude)},
		{"codex", ".codex/hooks.json", hook(".codex", registerCodexHook)},
		{"antigravity", antigravityGlobalHooksRel, hook(".gemini", registerAntigravityHook)},
		{"crush", configurator.CrushConfigPath, hook(".config/crush", registerCrushHook)},
		{"mcp", ".claude.json", func(base string) error {
			_, _, err := registerMCPServer(base, "wiki", configurator.ServerSpec{Type: "http", URL: "https://example.com/mcp"},
				configurator.ProviderClaudeCode, contract.ScopeGlobal, 0)
			return err
		}},
	}
}

// clientSaves makes the next n reads of a client JSON file be followed by the
// client saving path, and returns what it last saved.
func clientSaves(t *testing.T, path string, n int) *string {
	t.Helper()
	last := new(string)
	saved := 0
	previous := AfterJSONRead
	AfterJSONRead = func() {
		if saved >= n {
			return
		}
		saved++
		*last = fmt.Sprintf("{\n  \"model\": \"m%d\"\n}\n", saved)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(*last), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { AfterJSONRead = previous })
	return last
}

// AC-client-respects-project-5
func TestRegistrations_KeepClientSave(t *testing.T) {
	for _, w := range jsonWriters() {
		t.Run(w.name, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, filepath.FromSlash(w.file))
			clientSaves(t, path, 1)
			if err := w.write(base); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got["model"] != "m1" {
				t.Errorf("the client's save was lost: %s", data)
			}
			marker := "notify"
			if w.name == "mcp" {
				marker = "example.com/mcp"
			}
			// The Claude, Codex and Antigravity entries name the hook once in
			// their command or key, Crush in its name.
			if n := strings.Count(string(data), marker); n != 1 {
				t.Errorf("registration present %d times: %s", n, data)
			}
		})
	}
}

// AC-client-respects-project-6
func TestRegistrations_SecondChangeRefuses(t *testing.T) {
	for _, w := range jsonWriters() {
		t.Run(w.name, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, filepath.FromSlash(w.file))
			last := clientSaves(t, path, 2)
			err := w.write(base)
			if !errors.Is(err, configurator.ErrConfigChanged) || !IsRefusal(err) || !strings.Contains(err.Error(), path) {
				t.Fatalf("err = %v, want the changed-file refusal naming %s", err, path)
			}
			if data, _ := os.ReadFile(path); string(data) != *last {
				t.Errorf("file = %q, want the client's bytes %q", data, *last)
			}
		})
	}
}

// AC-client-respects-project-7
func TestRegistrations_UnchangedFileIsNotTouched(t *testing.T) {
	for _, w := range jsonWriters() {
		t.Run(w.name, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, filepath.FromSlash(w.file))
			if err := w.write(base); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-time.Hour).Truncate(time.Second)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			if err := w.write(base); err != nil {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(path)
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) || !info.ModTime().Equal(old) {
				t.Errorf("an unchanged registration rewrote the file")
			}
		})
	}
}

func TestInstructionsBlock_KeepsConcurrentSave(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "CLAUDE.md")
	if err := os.WriteFile(path, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved := false
	previous := afterInstructionsRead
	afterInstructionsRead = func() {
		if saved {
			return
		}
		saved = true
		if err := os.WriteFile(path, []byte("mine, edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { afterInstructionsRead = previous })

	if err := writeInstructionsBlock(base, path, "body"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "mine, edited") || !strings.Contains(string(data), "body") {
		t.Errorf("file = %q", data)
	}

	saved = false
	if err := removeInstructionsBlock(base, path); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "mine, edited\n" {
		t.Errorf("after removal = %q", data)
	}
}

// A table the user saves under the server's name between the check and the
// write is theirs: the retry refuses, it does not adopt it as an orphan.
func TestRegisterCodexMCP_RefusesEntrySavedMeanwhile(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("model = \"a\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved := "[mcp_servers.wiki]\ncommand = \"mine\"\n"
	previous := afterCodexCheck
	afterCodexCheck = func() {
		afterCodexCheck = func() {}
		if err := os.WriteFile(path, []byte(saved), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { afterCodexCheck = previous })

	_, _, err := registerMCPServerOwned(base, "wiki", configurator.ServerSpec{Type: "http", URL: "https://example.com/mcp"},
		configurator.ProviderCodex, contract.ScopeGlobal, 0, false, mcpSameTarget(Lock{}, contract.Artifact{}, "", false, new(string)))
	if !errors.Is(err, ErrForeignDestination) {
		t.Fatalf("err = %v, want ErrForeignDestination", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != saved {
		t.Errorf("the user's save was touched: %s", data)
	}
}

// A write refused because the file changed keeps that cause on the result.
func TestRefuse_RecordsAChangedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	a := contract.Artifact{Kind: "hook", Name: "extra"}
	var result AppliedResult
	err := configurator.ChangedRefusal(path, safewrite.ErrChangedUnderneath)
	if !refuse(&result, a, fmt.Errorf("register: %w", err)) || len(result.RefusedChanged) != 1 || result.ChangedFile != path {
		t.Errorf("result = %+v", result)
	}
}

// Registering a Codex hook over an invalid config.toml that still holds an old
// registration names that file: it is one to correct, not a link.
func TestRefuse_AHookOverAnInvalidConfigTomlNamesTheFile(t *testing.T) {
	begin, end := codexHookMarkers("notify")
	for name, content := range map[string]string{
		"markers":    begin + "\n[[hooks.Stop]]\ncommand = \"x\"\n" + end + "\n[broken\n",
		"no markers": "[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ncommand = \".codex/hooks/notify/run.sh\"\n[broken\n",
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			dir := filepath.Join(base, ".codex", "hooks", "notify")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "hook.json"), []byte(`{"event":"Stop","command":"run.sh"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(base, ".codex", "config.toml")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err := registerCodexHook(base, "notify", dir)
			var result AppliedResult
			a := contract.Artifact{Kind: "hook", Name: "notify"}
			if !refuse(&result, a, err) || len(result.RefusedChanged) != 1 || result.InvalidFile != path || result.ChangedFile != "" {
				t.Errorf("err = %v, result = %+v", err, result)
			}
			if data, readErr := os.ReadFile(path); readErr != nil || string(data) != content {
				t.Errorf("file changed: %v\n%s", readErr, data)
			}
		})
	}
}

// A config.toml that is not TOML is left byte for byte: no entry appended, no
// block of ours taken out of it.
func TestCodexMCP_AnInvalidConfigTomlIsLeftAsItIs(t *testing.T) {
	spec := configurator.ServerSpec{Type: "http", URL: "https://example.com/mcp"}
	begin, end := mcpServerMarkers("extra")
	block := begin + "\n[mcp_servers.extra]\nurl = \"https://example.com/mcp\"\n" + end + "\n"
	hookBegin, hookEnd := codexHookMarkers("extra")
	for name, tc := range map[string]struct {
		content string
		run     func(base string) error
	}{
		"register": {"model = \"x\"\n[broken\n", func(base string) error {
			_, _, err := registerMCPServer(base, "extra", spec, configurator.ProviderCodex, contract.ScopeGlobal, 0)
			return err
		}},
		"remove": {block + "[broken\n", func(base string) error {
			return removeMCPServer(base, "extra", configurator.ProviderCodex, ".codex/config.toml", nil)
		}},
		"legacy hook": {hookBegin + "\n[[hooks.Stop]]\ncommand = \"x\"\n" + hookEnd + "\n[broken\n", func(base string) error {
			return removeCodexHook(base, "extra")
		}},
		// Codex's rewrite drops the markers: the orphan copy stays where it is.
		"legacy hook without markers": {"[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ncommand = \".codex/hooks/extra/run.sh\"\n[broken\n", func(base string) error {
			return removeCodexHook(base, "extra")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, ".codex", "config.toml")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			err := tc.run(base)
			data, readErr := os.ReadFile(path)
			if readErr != nil || !errors.Is(err, configurator.ErrUnusableConfig) || string(data) != tc.content {
				t.Errorf("err = %v, file:\n%s", err, data)
			}
		})
	}
}
