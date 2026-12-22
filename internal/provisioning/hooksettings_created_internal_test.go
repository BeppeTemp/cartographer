package provisioning

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
)

// #1269: a settings file the user already had, even `{}`, survives the removal
// of our hook; one we created is deleted, with its ledger.
func TestRemoveHookEntries_DeletesOnlyAFileWeCreated(t *testing.T) {
	for name, tc := range map[string]struct {
		pre      string
		wantFile bool
	}{
		"user own {}": {pre: "{}", wantFile: true},
		"created":     {pre: "", wantFile: false},
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			settings := filepath.Join(base, ".claude", "settings.json")
			if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.pre != "" {
				if err := os.WriteFile(settings, []byte(tc.pre), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			hookDir := filepath.Join(base, "hook-src")
			if err := os.MkdirAll(hookDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(hookDir, "hook.json"), []byte(`{"event":"PostToolUse","command":"./notify.sh"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := registerHookSettings(base, "", "notify", hookDir); err != nil || !ok {
				t.Fatalf("register = %v, %v", ok, err)
			}
			if err := removeHookEntries(base, "notify", ".claude/settings.json"); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(settings)
			if (err == nil) != tc.wantFile {
				t.Errorf("settings.json exists=%v, want %v", err == nil, tc.wantFile)
			}
			if !tc.wantFile {
				if _, err := os.Stat(filepath.Join(base, ".cartographer-created.json")); !os.IsNotExist(err) {
					t.Errorf("ledger left behind: %v", err)
				}
			}
		})
	}
}

// Provenance ends with our last hook: a created file kept because it gained a
// key, then recreated by the user as `{}`, is theirs.
func TestRemoveHookEntries_StaleProvenanceKeepsUsersFile(t *testing.T) {
	base := t.TempDir()
	settings := filepath.Join(base, ".claude", "settings.json")
	hookDir := filepath.Join(base, "hook-src")
	for _, d := range []string{filepath.Dir(settings), hookDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.json"), []byte(`{"event":"PostToolUse","command":"./notify.sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registerHookSettings(base, "", "notify", hookDir); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(settings)
	if err := os.WriteFile(settings, append([]byte(`{"model":"opus",`), data[1:]...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeHookEntries(base, "notify", ".claude/settings.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registerHookSettings(base, "", "notify", hookDir); err != nil {
		t.Fatal(err)
	}
	if err := removeHookEntries(base, "notify", ".claude/settings.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(settings); err != nil {
		t.Fatalf("the user's own settings.json must stay: %v", err)
	}
}

// A recreated user file that merely mentions the hook's name (here in an
// env value) holds no entry of ours: the stale provenance still ends, so the
// file stays once it is `{}` after our removal.
func TestRegisterHookSettings_NameMentionIsNotOwnership(t *testing.T) {
	base := t.TempDir()
	settings := filepath.Join(base, ".claude", "settings.json")
	hookDir := filepath.Join(base, "hook-src")
	for _, d := range []string{filepath.Dir(settings), hookDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.json"), []byte(`{"event":"PostToolUse","command":"./notify.sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registerHookSettings(base, "", "notify", hookDir); err != nil {
		t.Fatal(err)
	}
	// The user deletes the file we created and writes their own.
	if err := os.WriteFile(settings, []byte(`{"env":{"NOTE":"notify"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registerHookSettings(base, "", "notify", hookDir); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	data, _ := os.ReadFile(settings)
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "env")
	data, _ = json.Marshal(m)
	if err := os.WriteFile(settings, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeHookEntries(base, "notify", ".claude/settings.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(settings); err != nil {
		t.Fatalf("the user's own settings.json must stay: %v", err)
	}
}

// #2237: a pass that removed the settings file we created but could not write
// the ledger (read-only base dir) leaves the record behind; the retry, which
// finds the file gone, drops it and deletes the ledger.
func TestRemoveHookEntries_RetryDropsTheLedgerOfAGoneFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a read-only directory does not deny the owner on Windows or as root")
	}
	base := t.TempDir()
	hookDir := filepath.Join(base, "hook-src")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.json"), []byte(`{"event":"PostToolUse","command":"./notify.sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := registerHookSettings(base, "", "notify", hookDir); err != nil || !ok {
		t.Fatalf("register = %v, %v", ok, err)
	}
	// The ledger also records the .claude root register made; it would keep the
	// ledger file alive (and writable in place) in a read-only base, which is not
	// what this test pins, so forget it: the ledger holds the file entry only.
	if err := configurator.ForgetCreatedDir(base, ".claude"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(base, 0o755) })
	if err := removeHookEntries(base, "notify", ".claude/settings.json"); err == nil {
		t.Fatal("the ledger write should have been refused")
	}
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := removeHookEntries(base, "notify", ".claude/settings.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, ".cartographer-created.json")); !os.IsNotExist(err) {
		t.Errorf("ledger left behind: %v", err)
	}
}

// #2919: an earlier version forgot it had created a settings file under a home
// with a space, and appended a copy of its hooks per sync. The removal still
// deletes such a file, and no file of the user's.
func TestRemoveHookEntries_AdoptsAFileAnEarlierVersionForgot(t *testing.T) {
	for name, tc := range map[string]struct {
		ourDir, userKey, duplicate, unrecorded, wantFile bool
	}{
		"created by us":           {ourDir: true, duplicate: true},
		"directory not ours":      {duplicate: true, wantFile: true},
		"the user added a key":    {ourDir: true, duplicate: true, userKey: true, wantFile: true},
		"no trace of the version": {ourDir: true, wantFile: true},
		"hooks of the user's own": {ourDir: true, duplicate: true, unrecorded: true, wantFile: true},
	} {
		t.Run(name, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "First Last")
			settings := filepath.Join(base, ".claude", "settings.json")
			if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.ourDir {
				if err := configurator.NoteCreatedDirs(base, []string{".claude"}); err != nil {
					t.Fatal(err)
				}
			}
			var groups []any
			names := []string{"notify", "other"}
			if tc.duplicate {
				names = append(names, "other")
			}
			for _, n := range names {
				command := quoteHookBin(filepath.ToSlash(filepath.Join(base, ".claude", "hooks", n, "run.sh")), hookHostWindows)
				groups = append(groups, map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command}}})
			}
			doc := map[string]any{"hooks": map[string]any{"PostToolUse": groups}}
			if tc.userKey {
				doc["model"] = "opus"
			}
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(settings, data, 0o644); err != nil {
				t.Fatal(err)
			}
			var managed []ManagedFile
			for _, n := range []string{"notify", "other"} {
				if !tc.unrecorded {
					managed = append(managed, ManagedFile{Kind: "hook", Name: n, Path: ".claude/hooks/" + n + "/hook.json"})
				}
			}
			if err := adoptCreatedSettings(base, managed); err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{"notify", "other"} {
				if err := removeHookEntries(base, n, ".claude/settings.json"); err != nil {
					t.Fatal(err)
				}
			}
			_, err = os.Stat(settings)
			if (err == nil) != tc.wantFile {
				t.Errorf("settings.json exists=%v, want %v", err == nil, tc.wantFile)
			}
		})
	}
}
