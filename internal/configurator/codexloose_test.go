package configurator

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

const looseURL = "https://a.example.com/mcp"

// looseConfig applies our entry and then edits the file.
func looseConfig(t *testing.T, edit func(string) string) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, ".codex", "config.toml")
	applyOwnEntry(t, dir, ProviderCodex, looseURL, nil)
	writeText(t, path, edit(readText(t, path)))
	return dir, path
}

// syncTwice applies the entry twice and checks the second changes nothing.
func syncTwice(t *testing.T, dir, path string) string {
	t.Helper()
	applyOwnEntry(t, dir, ProviderCodex, looseURL, nil)
	got := readText(t, path)
	applyOwnEntry(t, dir, ProviderCodex, looseURL, nil)
	if again := readText(t, path); again != got {
		t.Errorf("a second apply changed the file:\n%s\nwas:\n%s", again, got)
	}
	if err := CheckTOMLSyntax(got); err != nil {
		t.Error(err)
	}
	if err := checkCodexDuplicateKeys(got); err != nil {
		t.Errorf("%v:\n%s", err, got)
	}
	return got
}

func inBlock(t *testing.T, got, want string) {
	t.Helper()
	before, _, _ := strings.Cut(got, codexMCPBlockEnd)
	if strings.Count(got, want) != 1 || !strings.Contains(before, want) {
		t.Errorf("want %q once, in the block:\n%s", want, got)
	}
}

// AC-codex-key-once-1
func TestCodexLooseKey_IsKeptOnce(t *testing.T) {
	dir, path := looseConfig(t, func(s string) string { return s + "my_key = \"x\"\n" })
	inBlock(t, syncTwice(t, dir, path), "my_key = \"x\"")
}

// AC-codex-key-once-2
func TestCodexLooseKey_MultiLineValuesAndComments(t *testing.T) {
	const multi = "enabled_tools = [\n  \"search\", # one\n\n] # all"
	const note = "note = \"\"\"\nfirst\n\"\"\""
	for name, below := range map[string]string{
		"main table": "\n# mine\n" + multi + "\n" + note + "\nurl = \"https://other.example.com\"\n\n[tui]\nx = 1\n",
		"sub-table":  "\n# mine\n" + multi + "\n" + note + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir, path := looseConfig(t, func(s string) string {
				if name == "sub-table" {
					s = strings.Replace(s, codexMCPBlockEnd, "[mcp_servers.cartographer.tools.search]\n"+codexMCPBlockEnd, 1)
				}
				return s + below
			})
			got := syncTwice(t, dir, path)
			inBlock(t, got, multi)
			inBlock(t, got, note)
			if strings.Count(got, "# mine") != 1 || strings.Contains(got, "other.example.com") {
				t.Errorf("the comment or our url:\n%s", got)
			}
		})
	}
}

// AC-codex-key-once-3
func TestCodexLooseKey_RepairsTheBrokenFile(t *testing.T) {
	for name, value := range map[string]string{"same value": "x", "different value": "y"} {
		t.Run(name, func(t *testing.T) {
			dir, path := looseConfig(t, func(s string) string {
				s = strings.Replace(s, "url = ", "my_key = \"x\"\nurl = ", 1)
				return s + "my_key = \"" + value + "\"\n"
			})
			got := syncTwice(t, dir, path)
			inBlock(t, got, "my_key = \""+value+"\"")
			if strings.Count(got, "my_key") != 1 {
				t.Errorf("want one my_key:\n%s", got)
			}
		})
	}
}

// AC-codex-key-once-4
func TestCodexLooseKey_BelowAKBsBlock(t *testing.T) {
	const begin, end = "# cartographer:mcp:kbsrv:begin", "# cartographer:mcp:kbsrv:end"
	const body = "[mcp_servers.kbsrv]\nurl = \"https://k.example.com/mcp\"\n"
	kb := begin + "\n" + body + end + "\n"
	for name, before := range map[string]func(string) string{
		"alone":            func(string) string { return kb },
		"two in a row":     func(ours string) string { return ours + kb },
		"a broken KB file": func(ours string) string { return ours + strings.Replace(kb, "url", "my_key = 1\nurl", 1) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, path := looseConfig(t, func(s string) string { return before(s) + "my_key = 1\n" })
			// Our block's write leaves the KB server's keys to it.
			if name != "alone" {
				syncTwice(t, dir, path)
			}
			write := func() bool {
				res, err := WriteCodexBlock(dir, path, CodexBlockWrite{Begin: begin, End: end, Body: body, CheckSyntax: true})
				if err != nil {
					t.Fatal(err)
				}
				return res.Changed
			}
			write()
			got := readText(t, path)
			above, below, _ := strings.Cut(got, end)
			if strings.Count(got, "my_key = 1") != 1 || !strings.Contains(above, "my_key = 1") || strings.Contains(below, "my_key") {
				t.Errorf("want the key in the KB block:\n%s", got)
			}
			if write() {
				t.Errorf("a second write changed the file:\n%s", readText(t, path))
			}
		})
	}
}

// AC-codex-key-once-5
func TestCodexLooseKey_ADuplicateIsNotWritten(t *testing.T) {
	dir, path := looseConfig(t, func(s string) string { return s + "my_key = 1\nmy_key = 2\n" })
	before := readText(t, path)
	r, err := EmitServer("cartographer", ServerSpec{Type: "http", URL: looseURL}, ProviderCodex)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Apply([]*EmitResult{r}, dir, false)
	if !errors.Is(err, ErrUnusableConfig) || !strings.Contains(err.Error(), `"my_key"`) || !strings.Contains(err.Error(), "[mcp_servers.cartographer]") {
		t.Errorf("err = %v", err)
	}
	if got := readText(t, path); got != before {
		t.Errorf("the file changed:\n%s", got)
	}
}

func TestCheckCodexDuplicateKeys_ArraysOfTablesRepeat(t *testing.T) {
	const ok = "[[a]]\nk = 1\n[a.b]\nk = 1\n[[a]]\nk = 2\n[a.b]\nk = 2\n"
	if err := checkCodexDuplicateKeys(ok); err != nil {
		t.Error(err)
	}
	if checkCodexDuplicateKeys("a.b = 1\n\"a\".b = 2\n") == nil {
		t.Error("a dotted key declared twice passed")
	}
}

func TestCodexLooseKey_MovesWithAnEvictedTable(t *testing.T) {
	for name, table := range map[string]string{"tui": "[tui]\n", "a server": "[mcp_servers.mine]\n"} {
		t.Run(name, func(t *testing.T) {
			dir, path := looseConfig(t, func(s string) string {
				return strings.Replace(s, codexMCPBlockEnd, table+"a = 1\n"+codexMCPBlockEnd, 1) + "# note\nmy_key = [\n  2,\n]\n"
			})
			got := syncTwice(t, dir, path)
			above, below, _ := strings.Cut(got, "# cartographer:")
			if !strings.Contains(above, table+"a = 1\nmy_key = [\n  2,\n]\n") || strings.Contains(below, "my_key") || !strings.Contains(below, "# note") {
				t.Errorf("want the key with its table:\n%s", got)
			}
		})
	}
}

func TestCodexLooseKey_BelowAnEnvTable(t *testing.T) {
	const begin, end = "# cartographer:mcp:s:begin", "# cartographer:mcp:s:end"
	const main = "[mcp_servers.s]\ncommand = \"s\"\n"
	const body = main + "[mcp_servers.s.env]\n\"A\" = \"1\"\n"
	setup := func(t *testing.T, below string) (string, string, func(string) error) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		write := func(body string) error {
			_, err := WriteCodexBlock(dir, path, CodexBlockWrite{Begin: begin, End: end, Body: body, CheckSyntax: true})
			return err
		}
		if err := write(body); err != nil {
			t.Fatal(err)
		}
		writeText(t, path, readText(t, path)+below)
		return dir, path, write
	}

	_, path, write := setup(t, "FOO = \"x\"\nenabled = false\nA = \"2\"\n")
	for range 2 {
		if err := write(body); err != nil {
			t.Fatal(err)
		}
		if got := readText(t, path); !strings.HasSuffix(got, end+"\nFOO = \"x\"\nenabled = false\n") {
			t.Errorf("want our A only, and the other lines in place:\n%s", got)
		}
	}

	_, path, write = setup(t, "FOO = \"x\"\n")
	before := readText(t, path)
	if err := write(main); !errors.Is(err, ErrUnusableConfig) || !strings.Contains(err.Error(), `"FOO"`) {
		t.Errorf("err = %v", err)
	}
	if got := readText(t, path); got != before {
		t.Errorf("the file changed:\n%s", got)
	}
}

// AC-codex-key-once-6
func TestCodexLooseKey_RemovalTakesThem(t *testing.T) {
	const loose = "# mine\nmy_key = [\n  1,\n]\n"
	edit := func(s string) string { return "[tui]\nx = 1\n\n" + s + loose }
	for name, remove := range map[string]func(dir, path string) (bool, error){
		"disconnect": func(dir, _ string) (bool, error) {
			return Remove(&ServerConfig{Name: "cartographer", URL: looseURL}, ProviderCodex, dir, false)
		},
		"one server": func(dir, _ string) (bool, error) { return RemoveCodexServer("cartographer", dir, false) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, path := looseConfig(t, edit)
			if removed, err := remove(dir, path); err != nil || !removed {
				t.Fatalf("removed = %v, err = %v", removed, err)
			}
			got := readText(t, path)
			if strings.Contains(got, "my_key") || strings.Contains(got, "  1,") || !strings.Contains(got, "# mine") || !strings.Contains(got, "[tui]\nx = 1\n") {
				t.Errorf("after the removal:\n%s", got)
			}
			if err := CheckTOMLSyntax(got); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestCodexLooseKey_ATableTwiceIsNotWritten(t *testing.T) {
	const other = "# cartographer:mcp:cartographer:begin\n[mcp_servers.cartographer]\ncommand = \"c\"\n# cartographer:mcp:cartographer:end\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	writeText(t, path, other)
	_, err := WriteCodexBlock(dir, path, CodexBlockWrite{Begin: codexMCPBlockBegin, End: codexMCPBlockEnd,
		Body: "[mcp_servers.cartographer]\nurl = \"" + looseURL + "\"\n", CheckSyntax: true})
	if !errors.Is(err, ErrUnusableConfig) || !strings.Contains(err.Error(), "[mcp_servers.cartographer]") {
		t.Errorf("err = %v", err)
	}
	if got := readText(t, path); got != other {
		t.Errorf("the file changed:\n%s", got)
	}
}

func TestCodexLooseKey_GoesToTheLastElementOfAnArray(t *testing.T) {
	const rule = "[[mcp_servers.cartographer.rules]]\n"
	dir, path := looseConfig(t, func(s string) string {
		return strings.Replace(s, codexMCPBlockEnd, rule+"k = 1\n"+rule+"b = 2\n"+codexMCPBlockEnd, 1) + "k = 3\n"
	})
	got := syncTwice(t, dir, path)
	if !strings.Contains(got, rule+"k = 1\n"+rule+"b = 2\nk = 3\n") {
		t.Errorf("want k = 3 in the last element:\n%s", got)
	}
}

func TestCodexLooseKey_RepairsAnotherBlocksEnv(t *testing.T) {
	const kb = "# cartographer:mcp:s:begin\n[mcp_servers.s]\ncommand = \"s\"\n[mcp_servers.s.env]\nA = \"1\"\n# cartographer:mcp:s:end\n"
	dir := t.TempDir()
	path := filepath.Join(dir, ".codex", "config.toml")
	applyOwnEntry(t, dir, ProviderCodex, "https://old.example.com/mcp", nil)
	writeText(t, path, readText(t, path)+kb+"A = \"2\"\n")
	got := syncTwice(t, dir, path)
	if strings.Contains(got, "A = \"1\"") || !strings.Contains(got, "A = \"2\"") {
		t.Errorf("want the line below only:\n%s", got)
	}
}

// A key of the person that we do not write in env, both in the block and below
// it, is never lost: it stays below, in env, or the write is refused.
func TestCodexLooseKey_EnvKeyInTheBlockAndBelowIsNotLost(t *testing.T) {
	const main = "[mcp_servers.s]\ncommand = \"s\"\n"
	const env = "[mcp_servers.s.env]\n"
	for _, tc := range []struct {
		name, begin, end, body string
		refused                bool
	}{
		{"env kept", codexMCPBlockBegin, codexMCPBlockEnd, main + env + "B = \"b\"\n", false},
		{"env dropped", codexMCPBlockBegin, codexMCPBlockEnd, main, true},
		{"another block", "# cartographer:other:begin", "# cartographer:other:end", "[mcp_servers.o]\ncommand = \"o\"\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			block := codexMCPBlockBegin + "\n" + main + env + "A = \"1\"\n" + codexMCPBlockEnd + "\nA = \"2\"\n"
			if tc.name == "another block" { // ours comes first, so that theirs stays last
				block = tc.begin + "\n" + tc.body + tc.end + "\n" + block
			}
			writeText(t, path, block)
			_, err := WriteCodexBlock(dir, path, CodexBlockWrite{Begin: tc.begin, End: tc.end, Body: tc.body, CheckSyntax: true})
			got := readText(t, path)
			if tc.refused {
				if !errors.Is(err, ErrUnusableConfig) || !strings.Contains(err.Error(), `"A"`) || got != block {
					t.Errorf("err = %v, file:\n%s", err, got)
				}
				return
			}
			if err != nil || !strings.HasSuffix(got, "A = \"2\"\n") || strings.Count(got, "A = ") != 1 {
				t.Errorf("err = %v, file:\n%s", err, got)
			}
		})
	}
}

// A table in the block that is not the removed server's moves out with the keys
// below the block that belong to it, instead of going with the block or making
// the removal refuse (AC-no-lost-data-3).
func TestRemoveCodexBlock_MovesATableThatIsNotOursOut(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".codex", "config.toml")
	before := "[tui]\ntheme = \"dark\"\n" + codexMCPBlockBegin + "\n[profiles.p]\nmodel = \"m\"\n" + codexMCPBlockEnd + "\nmy_key = \"x\"\n"
	writeText(t, path, before)
	none := func(string) bool { return false }
	for _, dryRun := range []bool{true, false} {
		removed, err := RemoveCodexBlock(dir, path, codexMCPBlockBegin, codexMCPBlockEnd, none, dryRun)
		if err != nil || !removed {
			t.Fatalf("removed = %v, err = %v, want the block removed", removed, err)
		}
		if dryRun {
			if got := readText(t, path); got != before {
				t.Errorf("a dry run wrote:\n%s", got)
			}
			continue
		}
		if got, want := readText(t, path), "[tui]\ntheme = \"dark\"\n[profiles.p]\nmodel = \"m\"\nmy_key = \"x\"\n"; got != want {
			t.Errorf("the file is\n%q\nwant\n%q", got, want)
		}
	}
}

// A dotted key cannot extend the inline http_headers we write.
func TestCodexLooseKey_ADottedKeyOnOurInlineTableIsNotWritten(t *testing.T) {
	dir, path := looseConfig(t, func(s string) string { return s + "http_headers.X = \"1\"\n" })
	before := readText(t, path)
	r, err := EmitServer("cartographer", ServerSpec{Type: "http", URL: looseURL, Headers: map[string]string{"X-A": "a"}}, ProviderCodex)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Apply([]*EmitResult{r}, dir, false)
	if !errors.Is(err, ErrUnusableConfig) || !strings.Contains(err.Error(), `"http_headers.X"`) {
		t.Errorf("err = %v", err)
	}
	if got := readText(t, path); got != before {
		t.Errorf("the file changed:\n%s", got)
	}
}

func TestCheckCodexDuplicateKeys_ExtendingAValue(t *testing.T) {
	for _, bad := range []string{
		"[s]\nh = { A = \"1\" }\nh.B = \"2\"\n",
		"[s]\nh.B = \"2\"\nh = { A = \"1\" }\n",
		"[s]\nh = { A = \"1\" }\n[s.h]\nB = \"2\"\n",
		"[s]\nh = { A = \"1\" }\n[s.h.sub]\nB = \"2\"\n",
	} {
		if checkCodexDuplicateKeys(bad) == nil {
			t.Errorf("passed:\n%s", bad)
		}
	}
	const ok = "[s]\nh.A = 1\nh.B = 2\n[s.h.sub]\nB = 1\n[[a]]\nh.x = 1\n[[a]]\nh = 1\n"
	if err := checkCodexDuplicateKeys(ok); err != nil {
		t.Error(err)
	}
}
