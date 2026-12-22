package provisioning

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
)

// leftFixture is the state v0.33.0 leaves after two hooks move to a workspace:
// the global lock records neither, the workspace records both, and the home's
// scripts are gone.
func leftFixture(t *testing.T, provider configurator.Provider) (home, ws string, lf LockFile) {
	t.Helper()
	root := t.TempDir()
	home = filepath.Join(root, "sp stable d'u")
	ws = filepath.Join(root, "project")
	dir := ".claude"
	if provider == configurator.ProviderCodex {
		dir = ".codex"
	}
	var managed []ManagedFile
	for _, n := range []string{"e-hook", "e-hook2"} {
		rel := dir + "/hooks/" + n + "/"
		command := "./run.sh"
		if n == "e-hook2" {
			command = "./run.sh --quiet"
		}
		matcher := ""
		if n == "e-hook2" {
			matcher = `,"matcher":"Bash"`
		}
		writeOwnerFile(t, filepath.Join(ws, filepath.FromSlash(rel), "hook.json"), `{"event":"Stop","command":"`+command+`"`+matcher+`}`)
		writeOwnerFile(t, filepath.Join(ws, filepath.FromSlash(rel), "run.sh"), "#!/bin/sh\n")
		for _, f := range []string{"hook.json", "run.sh"} {
			managed = append(managed, ManagedFile{Kind: "hook", Name: n, Path: rel + f})
		}
	}
	lf.SetProvider(string(provider), Lock{})
	lf.SetProjection(Projection{Provider: string(provider), Workspace: ws}, Lock{BaseDir: ws, Managed: managed})
	return home, ws, lf
}

func settingsWith(t *testing.T, path string, commands []string) {
	t.Helper()
	var groups []any
	for _, c := range commands {
		groups = append(groups, map[string]any{"hooks": []any{map[string]any{"type": "command", "command": c}}})
	}
	data, err := json.Marshal(map[string]any{"hooks": map[string]any{"Stop": groups}})
	if err != nil {
		t.Fatal(err)
	}
	writeOwnerFile(t, path, string(data))
}

func commandsIn(t *testing.T, path string) []string {
	t.Helper()
	settings, err := loadJSONObject(path)
	if err != nil {
		t.Fatal(err)
	}
	return ownedHookCommands(settings, "")
}

// group is one matcher group as it stands in a settings file.
func group(command, matcher string, extra map[string]any, more ...string) map[string]any {
	entry := map[string]any{"type": "command", "command": command}
	for k, v := range extra {
		entry[k] = v
	}
	entries := []any{entry}
	for _, c := range more {
		entries = append(entries, map[string]any{"type": "command", "command": c})
	}
	g := map[string]any{"hooks": entries}
	if matcher != "-" {
		g["matcher"] = matcher
	}
	return g
}

func writeGroups(t *testing.T, path, event string, groups []any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"hooks": map[string]any{event: groups}})
	if err != nil {
		t.Fatal(err)
	}
	writeOwnerFile(t, path, string(data))
}

func groupsIn(t *testing.T, path string) string {
	t.Helper()
	settings, err := loadJSONObject(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// #2938: the entries v0.33.0 left, in the form it wrote them on each host, go;
// whatever differs from them by anything is the user's and stays.
func TestRemoveLeftHookEntries(t *testing.T) {
	for name, tc := range map[string]struct {
		windows  bool
		provider configurator.Provider
		file     string
	}{
		"claude posix":   {provider: configurator.ProviderClaudeCode, file: ".claude/settings.json"},
		"claude windows": {windows: true, provider: configurator.ProviderClaudeCode, file: ".claude/settings.json"},
		"codex windows":  {windows: true, provider: configurator.ProviderCodex, file: ".codex/hooks.json"},
	} {
		t.Run(name, func(t *testing.T) {
			if !tc.windows && runtime.GOOS == "windows" {
				t.Skip("the posix form needs posix paths")
			}
			pretendWindows(t, tc.windows)
			home, _, lf := leftFixture(t, tc.provider)
			dir := strings.SplitN(tc.file, "/", 2)[0]
			slash := filepath.ToSlash(home) + "/" + dir + "/hooks/"
			// What v0.33.0 wrote.
			written := func(script, args string) string {
				switch {
				case !tc.windows:
					return `'` + strings.ReplaceAll(slash+script, `'`, `'\''`) + `'` + args
				case tc.provider == configurator.ProviderCodex:
					return `"` + strings.ReplaceAll(slash+script, "/", `\`) + `"` + args
				}
				return `"` + slash + script + `"` + args
			}
			one, two := written("e-hook/run.sh", ""), written("e-hook2/run.sh", " --quiet")
			ours := []any{group(one, "-", nil), group(two, "Bash", nil)}
			theirs := []any{
				group(written("e-hook/run.sh", " --mine"), "-", nil),
				group(written("e-hook2/run.sh", " --QUIET"), "Bash", nil),
				group(written("e-hook/other.sh", ""), "-", nil),
				group(written("e-hook3/run.sh", ""), "-", nil),
				group("sh "+one, "-", nil),
				group(one+" && echo done", "-", nil),
				group(`"/work/repo/`+dir+`/hooks/e-hook/run.sh"`, "-", nil),
				group(slash+"e-hook/run.sh", "-", nil),
				group(one, "-", map[string]any{"timeout": 30}),
				group(one, "-", map[string]any{"async": true}),
				group(one, "", nil),
				group(one, "Edit", nil),
				group(two, "-", nil),
				group(one, "-", nil, "echo mine"),
			}
			path := filepath.Join(home, filepath.FromSlash(tc.file))
			writeGroups(t, path, "Stop", append(slices.Clone(ours), theirs...))
			other := filepath.Join(t.TempDir(), "want.json")
			writeGroups(t, other, "Stop", theirs)

			records := HookRecords(lf, home)
			if left := LeftHookEntries(records, lf, home, ""); len(left) != 2 {
				t.Fatalf("found = %+v, want our two", left)
			}
			if removed, err := RemoveLeftHookEntries(records, lf, home, ""); err != nil || len(removed) != 2 {
				t.Fatalf("removed = %+v, %v", removed, err)
			}
			if got, want := groupsIn(t, path), groupsIn(t, other); got != want {
				t.Fatalf("%s:\n%s\nwant:\n%s", tc.file, got, want)
			}
		})
	}
}

// No entry goes without the evidence.
func TestLeftHookEntries_NeedsEvidence(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, home string, lf *LockFile){
		"the script is there": func(t *testing.T, home string, _ *LockFile) {
			writeOwnerFile(t, filepath.Join(home, ".claude", "hooks", "e-hook", "run.sh"), "mine\n")
		},
		"the directory installs the hook": func(_ *testing.T, _ string, lf *LockFile) {
			lf.SetProvider(string(configurator.ProviderClaudeCode), Lock{Managed: []ManagedFile{{Kind: "hook", Name: "e-hook", Path: ".claude/hooks/e-hook/run.sh"}}})
		},
		"no record": func(_ *testing.T, _ string, lf *LockFile) { lf.Workspaces = nil },
		"the hooks folder is a dangling link": func(t *testing.T, home string, _ *LockFile) {
			if err := os.Symlink(filepath.Join(home, "gone"), filepath.Join(home, ".claude", "hooks")); err != nil {
				t.Skip("symlinks unavailable:", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, _, lf := leftFixture(t, configurator.ProviderClaudeCode)
			command := quoteHookBin(filepath.Join(home, ".claude", "hooks", "e-hook", "run.sh"), hookHostWindows)
			writeGroups(t, claudeSettingsPath(home), "Stop", []any{group(command, "-", nil)})
			prepare(t, home, &lf)
			if left := LeftHookEntries(HookRecords(lf, home), lf, home, ""); len(left) != 0 {
				t.Fatalf("found = %+v", left)
			}
		})
	}
}

// Under a path with no blank and no quote v0.33.0 left nothing: the entry is
// only named.
func TestLeftHookEntries_PlainBaseIsOnlyReported(t *testing.T) {
	home, _, lf := leftFixture(t, configurator.ProviderClaudeCode)
	plain := filepath.Join(filepath.Dir(home), "plain")
	if strings.ContainsAny(plain, " '") {
		t.Skip("the temporary directory needs quoting")
	}
	command := filepath.ToSlash(filepath.Join(plain, ".claude", "hooks", "e-hook", "run.sh"))
	writeGroups(t, claudeSettingsPath(plain), "Stop", []any{group(command, "-", nil)})
	if left := LeftHookEntries(HookRecords(lf, plain), lf, plain, ""); len(left) != 0 {
		t.Fatalf("found = %+v", left)
	}
	if missing := MissingHookScripts(lf, plain); len(missing) != 1 || missing[0].Command != command {
		t.Fatalf("missing = %+v", missing)
	}
}

// A repository git cannot answer for is not edited.
func TestLeftHookEntries_BrokenRepositoryIsNotEdited(t *testing.T) {
	_, _, lf := leftFixture(t, configurator.ProviderClaudeCode)
	repo := filepath.Join(t.TempDir(), "a repo")
	lf.SetProjection(Projection{Provider: string(configurator.ProviderClaudeCode), Workspace: repo}, Lock{BaseDir: repo})
	command := quoteHookBin(filepath.Join(repo, ".claude", "hooks", "e-hook", "run.sh"), hookHostWindows)
	writeGroups(t, claudeSettingsPath(repo), "Stop", []any{group(command, "-", nil)})
	records := HookRecords(lf, t.TempDir())
	if len(LeftHookEntries(records, lf, t.TempDir(), "")) != 1 {
		t.Fatal("the entry is not found outside a repository")
	}
	writeOwnerFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeOwnerFile(t, filepath.Join(repo, ".git", "config"), "[broken\n")
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(repo, ".git", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if left := LeftHookEntries(records, lf, t.TempDir(), ""); len(left) != 0 {
		t.Fatalf("found = %+v", left)
	}
}

// A settings file this version creates still goes with its last hook, also
// under a path with a blank and a quote.
func TestPruneManaged_RemovesAFileWeCreatedUnderAQuotedBase(t *testing.T) {
	_, ws, lf := leftFixture(t, configurator.ProviderClaudeCode)
	base := ws + " d'u"
	if err := os.Rename(ws, base); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"e-hook", "e-hook2"} {
		if _, ok, err := registerHookSettings(base, "", n, filepath.Join(base, ".claude", "hooks", n)); err != nil || !ok {
			t.Fatalf("register = %v, %v", ok, err)
		}
	}
	managed := lf.Workspaces[ws].Providers[string(configurator.ProviderClaudeCode)].Managed
	if _, err := PruneManaged(managed, base, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(claudeSettingsPath(base)); !os.IsNotExist(err) {
		t.Errorf("settings.json is left: %v", err)
	}
}
