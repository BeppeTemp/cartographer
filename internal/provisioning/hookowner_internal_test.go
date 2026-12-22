package provisioning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
)

func writeOwnerFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A user's config.toml table running a hook of the same name in another
// directory is neither removed nor counted as ours; what an earlier version
// wrote for this projection still is, quoted and with Windows separators.
func TestRemoveCodexHook_LeavesAUsersTableOfTheSameName(t *testing.T) {
	for name, windows := range map[string]bool{"posix": false, "windows": true} {
		t.Run(name, func(t *testing.T) {
			pretendWindows(t, windows)
			base := filepath.Join(t.TempDir(), "First Last")
			script := filepath.ToSlash(base) + "/.codex/hooks/notify/run.sh"
			if windows {
				script = strings.ReplaceAll(script, "/", `\`)
			}
			table := func(command string) string {
				return "[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = " + configurator.QuoteTOMLString(command) + "\n"
			}
			theirs := table("/work/repo/.codex/hooks/notify/run.sh")
			path := codexConfigTOMLPath(base)
			writeOwnerFile(t, path, theirs+"\n"+table(quoteHookBin(script, windows)))

			if _, stray, err := HookRegistrations(base, configurator.ProviderCodex, "notify"); err != nil || stray != 1 {
				t.Fatalf("stray = %d, %v, want our table only", stray, err)
			}
			if err := removeCodexHook(base, "notify"); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(got), "/work/repo/") || strings.Contains(string(got), "First Last") {
				t.Fatalf("config.toml = %s", got)
			}
		})
	}
}

// A user's entry of the same name elsewhere does not say ours is registered,
// and is not counted as one Cartographer wrote.
func TestClaudeHookOwnership_ForeignEntryOfTheSameName(t *testing.T) {
	base := filepath.Join(t.TempDir(), "First Last")
	entry := func(command string) string {
		return `{"hooks":[{"type":"command","command":"` + command + `"}]}`
	}
	settings := claudeSettingsPath(base)
	theirs := entry("/work/repo/.claude/hooks/notify/run.sh")
	writeOwnerFile(t, settings, `{"hooks":{"Stop":[`+theirs+`]}}`)
	if claudeHookRegisteredIn(base, claudeSettingsFiles[0], "notify") {
		t.Error("a user's entry counted as ours being registered")
	}
	if n, err := ClaudeSettingsHookEntries(base, []string{"notify"}); err != nil || n != 0 {
		t.Errorf("entries = %d, %v, want 0", n, err)
	}

	ours := entry("'" + filepath.ToSlash(base) + "/.claude/hooks/notify/run.sh'")
	comment := entry("jq . # cartographer-hook: .claude/hooks/other/")
	writeOwnerFile(t, settings, `{"hooks":{"Stop":[`+theirs+`,`+ours+`,`+comment+`]}}`)
	if !claudeHookRegisteredIn(base, claudeSettingsFiles[0], "notify") {
		t.Error("our quoted entry not recognised")
	}
	if n, err := ClaudeSettingsHookEntries(base, []string{"notify"}); err != nil || n != 2 {
		t.Errorf("entries = %d, %v, want 2", n, err)
	}
}
