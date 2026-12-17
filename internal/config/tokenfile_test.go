package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeTokenFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// AC-token-files-1
func TestLoadRefusesAMalformedTokenFileEntry(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "tok")
	cases := map[string]struct{ yaml, want string }{
		"both token and token_file": {
			"auth:\n  tokens:\n    - {token: sekret-value, id: ci, token_file: '" + abs + "'}\n", "exclusive"},
		"no id": {
			"auth:\n  tokens:\n    - {token_file: '" + abs + "'}\n", "needs an id"},
		"relative path": {
			"auth:\n  tokens:\n    - {id: ci, token_file: secrets/tok}\n", "absolute"},
		"same path twice": {
			"auth:\n  tokens:\n    - {id: a, token_file: '" + abs + "'}\n    - {id: b, token_file: '" + abs + "'}\n", "same token_file"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadAuthYAML(t, tc.yaml)
			if err == nil {
				t.Fatal("want a load error")
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "auth.tokens[") {
				t.Errorf("error = %v, want the entry and %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "sekret-value") {
				t.Errorf("a token value reached the error: %v", err)
			}
		})
	}
}

func TestTokenFileKeyIsKnownAndTypoedKeysAreNot(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "tok")
	if _, err := loadAuthYAML(t, "auth:\n  tokens:\n    - {id: ci, token_file: '"+abs+"'}\n"); err != nil {
		t.Fatalf("token_file refused: %v", err)
	}
	for _, key := range []string{"token_files", "tokenfile"} {
		_, err := loadAuthYAML(t, "auth:\n  tokens:\n    - {id: ci, "+key+": '"+abs+"'}\n")
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: err = %v, want an unknown-key error naming it", key, err)
		}
	}
}

func TestReadTokenFileFormat(t *testing.T) {
	cases := map[string]struct{ content, want, class string }{
		"trailing newline": {"tok-abc\n", "tok-abc", ""},
		"CRLF":             {"  tok-abc\r\n", "tok-abc", ""},
		"empty":            {"", "", TokenFileEmpty},
		"only whitespace":  {" \n\t\n", "", TokenFileEmpty},
		"inner space":      {"tok abc\n", "", TokenFileBadFormat},
		"inner newline":    {"tok\nabc\n", "", TokenFileBadFormat},
		"control char":     {"tok\x00abc", "", TokenFileBadFormat},
		"not utf8":         {"tok\xff\xfeabc", "", TokenFileBadFormat},
		"at the cap":       {strings.Repeat("a", TokenFileMaxBytes), strings.Repeat("a", TokenFileMaxBytes), ""},
		"over the cap":     {strings.Repeat("a", TokenFileMaxBytes+1), "", "too_long"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, class := ReadTokenFile(writeTokenFile(t, tc.content))
			if got != tc.want || class != tc.class {
				t.Errorf("ReadTokenFile = (%q, %q), want (%q, %q)", got, class, tc.want, tc.class)
			}
		})
	}
}

func TestReadTokenFileMissingAndDirectory(t *testing.T) {
	dir := t.TempDir()
	if _, class := ReadTokenFile(filepath.Join(dir, "absent")); class != "unreadable" {
		t.Errorf("missing: class = %q", class)
	}
	// AC-token-files-15: a directory is never opened.
	if _, class := ReadTokenFile(dir); class != "not_regular" {
		t.Errorf("directory: class = %q", class)
	}
}

func TestReadTokenFileFollowsASymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	target := writeTokenFile(t, "tok-linked\n")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if got, class := ReadTokenFile(link); got != "tok-linked" || class != "" {
		t.Errorf("= (%q, %q)", got, class)
	}
}

// AC-token-files-4
func TestResolveTokenFilesKeepsThePreviousValueOfABadFile(t *testing.T) {
	p := writeTokenFile(t, "tok-one\n")
	specs := []TokenSpec{{ID: "ci", TokenFile: p}, {ID: "inline", Token: "tok-inline"}}
	state := NewTokenFileState()
	out, res, err := ResolveTokenFiles(specs, state, true)
	if err != nil || out[0].Token != "tok-one" || len(res) != 1 || res[0].Kept {
		t.Fatalf("strict = %+v %+v %v", out, res, err)
	}
	if specs[0].Token != "" {
		t.Error("the input was modified")
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, res, err = ResolveTokenFiles(specs, state, false)
	if err != nil || out[0].Token != "tok-one" || !res[0].Kept || res[0].Class != TokenFileEmpty {
		t.Fatalf("keep = %+v %+v %v", out, res, err)
	}
	if out[1].Token != "tok-inline" {
		t.Error("an inline entry changed")
	}
	if err := os.WriteFile(p, []byte("tok-two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, res, _ = ResolveTokenFiles(specs, state, false)
	if out[0].Token != "tok-two" || res[0].Kept {
		t.Fatalf("recovery = %+v %+v", out, res)
	}
}

// AC-token-files-4: a path with no previous value refuses the reload, and a
// path that left the configuration drops its state.
func TestResolveTokenFilesNewBadPathRefusesAndStateFollowsTheConfig(t *testing.T) {
	good := writeTokenFile(t, "tok-one")
	bad := filepath.Join(t.TempDir(), "absent")
	state := NewTokenFileState()
	if _, _, err := ResolveTokenFiles([]TokenSpec{{ID: "a", TokenFile: good}}, state, true); err != nil {
		t.Fatal(err)
	}
	_, _, err := ResolveTokenFiles([]TokenSpec{{ID: "a", TokenFile: good}, {ID: "b", TokenFile: bad}}, state, false)
	if err == nil || !strings.Contains(err.Error(), `"b"`) || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("err = %v, want the entry and the class", err)
	}
	if _, _, err := ResolveTokenFiles([]TokenSpec{{ID: "c", Token: "inline"}}, state, false); err != nil {
		t.Fatal(err)
	}
	if len(state.last) != 0 {
		t.Errorf("state kept a path that left the configuration: %v", state.last)
	}
	// The path comes back: with no previous value now, a bad file refuses.
	if err := os.Remove(good); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveTokenFiles([]TokenSpec{{ID: "a", TokenFile: good}}, state, false); err == nil {
		t.Error("a dropped path must not resurrect its old value")
	}
}

// AC-token-files-2: the error names the entry, the file, the class and the rule
// it breaks, never the value.
func TestResolveTokenFilesStrictErrorsCarryNoContent(t *testing.T) {
	p := writeTokenFile(t, "sekret value with spaces")
	_, _, err := ResolveTokenFiles([]TokenSpec{{ID: "ci", TokenFile: p}}, nil, true)
	if err == nil || !strings.Contains(err.Error(), "bad_format") || !strings.Contains(err.Error(), `"ci"`) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), p) || !strings.Contains(err.Error(), "no whitespace") || strings.Contains(err.Error(), "sekret") {
		t.Errorf("want the path and the rule, never the content: %v", err)
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("not one line: %q", err)
	}
}

// AC-token-files-17
func TestValidateTokenFileNames(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	in := func(name string) []TokenSpec { return []TokenSpec{{ID: "ci", TokenFile: filepath.Join(dir, name)}} }
	if err := ValidateTokenFileNames(in("ci.auth-token"), dir); err != nil {
		t.Errorf("ci.auth-token refused: %v", err)
	}
	for _, name := range []string{"default.token", "kb-a.ssh", "known_hosts", "audit.key"} {
		if err := ValidateTokenFileNames(in(name), dir); err == nil || !strings.Contains(err.Error(), `"ci"`) {
			t.Errorf("%s: err = %v, want a refusal naming the entry", name, err)
		}
	}
	if err := ValidateTokenFileNames([]TokenSpec{{ID: "ci", TokenFile: filepath.Join(out, "default.token")}}, dir); err != nil {
		t.Errorf("a file outside the directory has no naming rule: %v", err)
	}
	if err := ValidateTokenFileNames(in("default.token"), ""); err != nil {
		t.Errorf("no credentials directory: %v", err)
	}
}

// A candidate resolution changes nothing until its commit runs: a refused
// reload leaves the last values and the paths as they were.
func TestResolveTokenFilesCandidateLeavesTheStateUntilCommit(t *testing.T) {
	a := writeTokenFile(t, "tok-one")
	b := writeTokenFile(t, "tok-b")
	state := NewTokenFileState()
	if _, _, err := ResolveTokenFiles([]TokenSpec{{ID: "a", TokenFile: a}}, state, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, []byte("tok-two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, commit, err := ResolveTokenFilesCandidate([]TokenSpec{{ID: "b", TokenFile: b}, {ID: "a", TokenFile: a}}, state, false)
	if err != nil || out[1].Token != "tok-two" {
		t.Fatalf("candidate = %+v %v", out, err)
	}
	if got := state.Paths(); len(got) != 1 || got[0] != a || state.last[a] != "tok-one" {
		t.Fatalf("state changed before the commit: %v %v", got, state.last)
	}
	commit()
	if len(state.Paths()) != 2 || state.last[a] != "tok-two" {
		t.Fatalf("state after the commit: %v", state.last)
	}
}
