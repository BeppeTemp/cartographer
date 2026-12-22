package provisioning

// D216 WP3: the hook command line must be executable as written, on both
// platforms. These are internal tests because resolveHookCommand is where the
// two defects lived — a split on the first space and a "/"-only notion of
// relative — and both are invisible from outside: the malformed command reaches
// settings.json looking plausible and fails only at session start.
//
// Where the assertion is about a path, the hook directory is built with
// filepath.Join so it carries the host's separators: commandOwnedBy reads
// backslashes as separators only when hookHostWindows says so, so a hard-coded
// `C:\…` literal would test a translation that only happens on Windows and fail
// here for a reason that has nothing to do with the code (hookshell_internal_test.go
// pins the Windows reading by setting the seam). A directory segment containing a
// space is the part that reproduces the real defect, and it reproduces it on
// every host.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// hookDirWithASpace is the shape that broke: a hook materialized under a home
// directory named after a person ("C:\Users\Nome Cognome\…" is the Windows
// original), in the host's own spelling.
func hookDirWithASpace(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "Nome Cognome", ".claude", "hooks", "notify")
}

// hookDir is a materialized hook directory in the host's own spelling, drive and
// all. A hard-coded "/home/…" literal is not one on Windows: filepath.Join makes
// it "\home\…", which is rooted but has no volume, so neither filepath.IsAbs
// nor isAbsCommandPath calls it absolute and a second pass joins it again. That
// is a property of the literal, not of the code — a real base dir is derived from
// the home directory and always carries a drive — so the cases that exercise
// joining use a real one.
func hookDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), ".claude", "hooks", "notify")
}

func TestResolveHookCommand(t *testing.T) {
	// Left-alone cases only: nothing is joined to this, so its spelling is inert.
	const posixDir = "/home/beppe/.claude/hooks/notify"
	baseDir := hookDir(t)
	spacedDir := hookDirWithASpace(t)

	cases := []struct {
		name    string
		command string
		hookDir string
		want    string
	}{
		{
			name:    "relative slash command is resolved against the hook dir",
			command: "./notify.sh",
			hookDir: baseDir,
			want:    filepath.Join(baseDir, "notify.sh"),
		},
		{
			// Before, "relative" meant "contains a /", so this was left verbatim
			// and the hook never ran. filepath.Join keeps the host's separators —
			// what matters is that it was joined at all.
			name:    "a backslash-declared command is relative too",
			command: `scripts\run.sh`,
			hookDir: baseDir,
			want:    filepath.Join(baseDir, `scripts\run.sh`),
		},
		{
			name:    "a bare name is left to PATH",
			command: "jq",
			hookDir: posixDir,
			want:    "jq",
		},
		{
			name:    "a $VAR reference is left alone",
			command: "$HOME/bin/notify.sh --flag",
			hookDir: posixDir,
			want:    "$HOME/bin/notify.sh --flag",
		},
		{
			name:    "arguments survive verbatim",
			command: "./notify.sh --one --two=x",
			hookDir: baseDir,
			want:    filepath.Join(baseDir, "notify.sh") + " --one --two=x",
		},
		{
			// The defect: the resolved path contains a space, and the old code
			// split the command line on the first one — registering a prefix that
			// names no file.
			name:    "a resolved path containing a space is quoted, not truncated",
			command: "./notify.sh",
			hookDir: spacedDir,
			want:    hookQuoteForTest(filepath.Join(spacedDir, "notify.sh")),
		},
		{
			name:    "a quoted resolved path keeps its arguments after the quote",
			command: "./notify.sh --flag",
			hookDir: spacedDir,
			want:    hookQuoteForTest(filepath.Join(spacedDir, "notify.sh")) + " --flag",
		},
		{
			// isAbsCommandPath, not filepath.IsAbs: on unix the latter calls a
			// drive-absolute path relative and joins it to the hook dir, turning a
			// KB's Windows command into a path under .claude/hooks.
			name:    "a drive-absolute command is absolute on every host",
			command: `C:\tools\notify.exe`,
			hookDir: posixDir,
			want:    `C:\tools\notify.exe`,
		},
		{
			name:    "a UNC command is absolute on every host",
			command: `\\host\share\notify.exe`,
			hookDir: posixDir,
			want:    `\\host\share\notify.exe`,
		},
		{
			// An absolute command whose own path contains a space must be quoted
			// in hook.json: unquoted, "C:\Program Files\x.exe --flag" is
			// indistinguishable from the command "C:\Program" with arguments, and
			// no amount of resolving can tell them apart. Quoted, it round-trips.
			name:    "an already-quoted absolute command round-trips",
			command: `"C:\Program Files\notify.exe" --flag`,
			hookDir: posixDir,
			want:    hookQuoteForTest(`C:\Program Files\notify.exe`) + " --flag",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := resolveHookCommand(c.command, c.hookDir)
			if got != c.want {
				t.Fatalf("resolveHookCommand(%q, %q) = %q, want %q", c.command, c.hookDir, got, c.want)
			}
			// registerHookSettings runs on every connect/sync, so the function is
			// applied to material it may have produced itself: quoting an
			// already-quoted command would corrupt it silently.
			if again := resolveHookCommand(got, c.hookDir); again != got {
				t.Errorf("not idempotent: second pass = %q, want %q", again, got)
			}
		})
	}
}

// The quoting must not break the ownership marker: it is the only thing that
// makes registration idempotent and pruning possible (D57). commandOwnedBy
// matches it as a substring of the command's slash form, and the quotes sit at
// the ends, so they cannot get in the way — but nothing said so before.
func TestQuotedCommandIsStillRecognisedAsOurs(t *testing.T) {
	command := resolveHookCommand("./notify.sh", hookDirWithASpace(t))
	if !strings.HasPrefix(command, hookQuoteForTest("")[:1]) {
		t.Fatalf("command %q is not quoted: the rest of this test asserts nothing", command)
	}
	if marker := hookOwnershipMarker("notify"); !commandOwnedBy(command, marker) {
		t.Errorf("commandOwnedBy(%q, %q) = false: registration would append a POSIX comment and prune would find nothing", command, marker)
	}
}

// stripHookEntries drives prune off the same marker, so a quoted command written
// by a previous sync must still be removable.
func TestStripHookEntriesRemovesAQuotedCommand(t *testing.T) {
	command := resolveHookCommand("./notify.sh", hookDirWithASpace(t))
	settings := map[string]interface{}{
		"hooks": map[string]interface{}{
			"PostToolUse": []interface{}{
				map[string]interface{}{"hooks": []interface{}{
					map[string]interface{}{"type": "command", "command": command},
				}},
			},
		},
	}
	if !stripHookEntries(settings, "notify") {
		t.Fatal("stripHookEntries reported no change: a quoted command is not recognised as ours")
	}
	if _, still := settings["hooks"]; still {
		t.Errorf("settings = %v, want the emptied hooks key dropped", settings)
	}
}

func TestSplitHookCommand(t *testing.T) {
	for _, c := range []struct {
		in, bin, rest string
		hasRest       bool
	}{
		{in: "jq", bin: "jq"},
		{in: "jq -r .x", bin: "jq", rest: "-r .x", hasRest: true},
		// Two spaces stay two spaces: the rest of the line is passed through
		// verbatim, as it was before quoting existed.
		{in: "jq  -r", bin: "jq", rest: " -r", hasRest: true},
		{in: `"/a b/x.sh"`, bin: `"/a b/x.sh"`},
		{in: `"/a b/x.sh" --flag`, bin: `"/a b/x.sh"`, rest: "--flag", hasRest: true},
		// An unbalanced quote is not something to guess at: fall back to the
		// space split rather than swallow the rest of the line.
		{in: `"/a b/x.sh --flag`, bin: `"/a`, rest: `b/x.sh --flag`, hasRest: true},
	} {
		bin, rest, hasRest := contract.SplitHookCommand(c.in)
		if bin != c.bin || rest != c.rest || hasRest != c.hasRest {
			t.Errorf("splitHookCommand(%q) = (%q, %q, %v), want (%q, %q, %v)", c.in, bin, rest, hasRest, c.bin, c.rest, c.hasRest)
		}
	}
}

// hookQuoteForTest is the host's quote of an executable holding a space:
// single quotes on a POSIX host, double on Windows.
func hookQuoteForTest(bin string) string {
	if hookHostWindows {
		return `"` + bin + `"`
	}
	return "'" + bin + "'"
}

// A hook entry is stripped only when its command lives under this projection's
// own hook directory: a user's script of the same name in another repository
// stays, for Claude's settings.json and Codex's hooks.json alike.
func TestStripHookEntriesIn_OnlyThisProjectionsDirectory(t *testing.T) {
	base := filepath.Join(t.TempDir(), "home")
	mk := func(marker string, cmds ...string) map[string]interface{} {
		var entries []interface{}
		for _, c := range cmds {
			entries = append(entries, map[string]interface{}{"type": "command", "command": c})
		}
		return map[string]interface{}{"hooks": map[string]interface{}{"PreToolUse": []interface{}{map[string]interface{}{"hooks": entries}}}}
	}
	count := func(settings map[string]interface{}) int {
		n := 0
		for _, g := range settings["hooks"].(map[string]interface{}) {
			for _, grp := range g.([]interface{}) {
				n += len(grp.(map[string]interface{})["hooks"].([]interface{}))
			}
		}
		return n
	}
	for _, marker := range []string{hookOwnershipMarker("lint"), codexHookOwnershipMarker("lint")} {
		ours := filepath.ToSlash(filepath.Join(base, marker, "run.sh"))
		theirs := "/work/repo/" + marker + "run.sh"
		relative := "./" + marker + "run.sh"
		inline := "jq . # cartographer-hook: " + marker
		// A project-scope projection: the user's $HOME/<marker> hook is another
		// directory than this baseDir's, and stays.
		home := "$HOME/" + marker + "run.sh"
		settings := mk(marker, ours, theirs, relative, inline, home)
		if !stripHookEntriesIn(settings, marker, base) {
			t.Fatalf("%s: nothing stripped", marker)
		}
		hooks := settings["hooks"].(map[string]interface{})["PreToolUse"].([]interface{})[0].(map[string]interface{})["hooks"].([]interface{})
		var left []string
		for _, h := range hooks {
			left = append(left, h.(map[string]interface{})["command"].(string))
		}
		if len(left) != 3 || left[0] != theirs || left[1] != relative || left[2] != home {
			t.Errorf("%s: left %v, want only the entries of other directories", marker, left)
		}
		// upsert replaces our entry and keeps theirs.
		settings = mk(marker, ours, theirs)
		upsertHookEntry(settings, marker, base, "PreToolUse", "", ours)
		if n := count(settings); n != 2 {
			t.Errorf("%s: after upsert %d entries, want theirs + ours", marker, n)
		}
	}
}

// A leading $HOME or ~ is this projection's only when it is its base directory.
func TestCommandOwnedIn_HomeVariableMustExpandToTheBase(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	m := hookOwnershipMarker("lint")
	for _, c := range []string{"$HOME/" + m + "x.sh", "${HOME}/" + m + "x.sh", "~/" + m + "x.sh", "'$HOME/" + m + "x.sh'"} {
		if !commandOwnedIn(c, m, home) {
			t.Errorf("%q is the global projection's own hook and was not recognised", c)
		}
		if commandOwnedIn(c, m, filepath.Join(home, "project")) {
			t.Errorf("%q belongs to the home directory, not to a project below it", c)
		}
	}
	if commandOwnedIn("$OTHER/"+m+"x.sh", m, home) {
		t.Error("an unknown variable counted as this projection's directory")
	}
}

// A base directory holding a blank or an apostrophe is still this projection's
// (#2905): the registrars must replace their own entry, not add one per sync.
func TestOwnHookUnderABaseWithBlanksOrQuotes(t *testing.T) {
	for _, c := range []struct {
		name, dir string
		windows   bool
	}{
		{name: "a space", dir: "First Last"},
		{name: "an apostrophe", dir: "O'Brien"},
		{name: "a space and an apostrophe", dir: "First O'Brien"},
		{name: "the Windows form with a space", dir: "First Last", windows: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			pretendWindows(t, c.windows)
			base := filepath.Join(t.TempDir(), c.dir)
			for _, marker := range []string{hookOwnershipMarker("lint"), codexHookOwnershipMarker("lint")} {
				script := filepath.ToSlash(base) + "/" + marker + "run.sh"
				if c.windows {
					script = strings.ReplaceAll(script, "/", `\`)
				}
				ours := quoteHookBin(script, c.windows)
				// The same last folders under another directory.
				theirs := quoteHookBin("/other"+filepath.ToSlash(base)+"/"+marker+"run.sh", c.windows)
				elsewhere := quoteHookBin("/work/my repo/"+marker+"run.sh", c.windows)

				// Windows paths compare without case.
				if upper := strings.ToUpper(filepath.ToSlash(base)) + "/" + marker + "run.sh"; c.windows &&
					!commandOwnedIn(quoteHookBin(upper, true), marker, base) {
					t.Fatalf("%s: %q was not recognised", marker, upper)
				}

				settings := map[string]interface{}{}
				for range 3 {
					upsertHookEntry(settings, marker, base, "PreToolUse", "", ours)
				}
				if got := hookCommandsForTest(settings); len(got) != 1 || got[0] != ours {
					t.Fatalf("%s: three upserts left %q, want one %q", marker, got, ours)
				}

				var groups []interface{}
				for _, cmd := range []string{ours, ours, theirs, ours, ours, elsewhere, ours} {
					groups = append(groups, map[string]interface{}{"hooks": []interface{}{
						map[string]interface{}{"type": "command", "command": cmd},
					}})
				}
				settings = map[string]interface{}{"hooks": map[string]interface{}{"PreToolUse": groups}}
				upsertHookEntry(settings, marker, base, "PreToolUse", "", ours)
				if got := hookCommandsForTest(settings); !slices.Equal(got, []string{theirs, elsewhere, ours}) {
					t.Fatalf("%s: upsert over five copies left %q", marker, got)
				}

				stripHookEntriesIn(settings, marker, base)
				if got := hookCommandsForTest(settings); !slices.Equal(got, []string{theirs, elsewhere}) {
					t.Fatalf("%s: removal left %q", marker, got)
				}
			}
		})
	}
}

// Every spelling of a home holding a space is the home's own.
func TestCommandOwnedIn_HomeWithASpace(t *testing.T) {
	home := filepath.Join(t.TempDir(), "First Last")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	m := hookOwnershipMarker("lint")
	slash := filepath.ToSlash(home)
	for _, c := range []string{
		slash + "/" + m + "x.sh",
		"bash \"" + slash + "/" + m + "x.sh\" --flag",
		"'$HOME/" + m + "x.sh'",
		"\"${HOME}/" + m + "x.sh\"",
		"~/" + m + "x.sh",
	} {
		if !commandOwnedIn(c, m, home) {
			t.Errorf("%q was not recognised as the home projection's", c)
		}
	}
	// Ends with the base, but the base does not begin a path token.
	if c := "'/other" + slash + "/" + m + "x.sh'"; commandOwnedIn(c, m, home) {
		t.Errorf("%q is another directory's hook", c)
	}
}

func hookCommandsForTest(settings map[string]interface{}) []string {
	var out []string
	hooks, _ := settings["hooks"].(map[string]interface{})
	groups, _ := hooks["PreToolUse"].([]interface{})
	for _, g := range groups {
		for _, e := range g.(map[string]interface{})["hooks"].([]interface{}) {
			out = append(out, e.(map[string]interface{})["command"].(string))
		}
	}
	return out
}
