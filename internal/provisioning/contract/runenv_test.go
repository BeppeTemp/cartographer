package contract

import (
	"strings"
	"testing"
)

func skillWithRunEnv(lines ...string) []byte {
	return []byte("---\nname: demo\ndescription: Use when testing.\nrun_env:\n" + strings.Join(lines, "\n") + "\n---\nBody\n")
}

// AC-secrets-run-25
func TestValidateSkillFile_RunEnv(t *testing.T) {
	var many []string
	for i := 0; i <= MaxRunEnv; i++ {
		many = append(many, `  - "V`+strings.Repeat("X", i)+`=1"`)
	}
	awsLike := "AKIA" + strings.Repeat("AB23", 4)
	cases := []struct {
		name    string
		lines   []string
		wantErr string // "" = accepted
	}{
		{"secret, var and literal", []string{
			`  - "API_TOKEN=${secret:kb-a-service/api#TOKEN}"`,
			`  - "WORKDIR=${HOME}/work"`,
			`  - "PATH=/usr/local/bin:/usr/bin"`,
			`  - "PERSONAL=${keychain:my-service/me@example.com}"`,
			`  - "MODE=fast"`,
		}, ""},
		{"empty literal", []string{`  - "EMPTY="`}, ""},
		{"duplicate name", []string{`  - "A=1"`, `  - "A=2"`}, "twice"},
		{"bad name", []string{`  - "1A=1"`}, "portable variable name"},
		{"no equals", []string{`  - "JUSTANAME"`}, "NAME=value"},
		{"malformed reference", []string{`  - "A=${secret:no-name}"`}, "malformed secret reference"},
		{"unterminated reference", []string{`  - "A=${HOME"`}, "not closed"},
		{"malformed keychain reference", []string{`  - "A=${keychain:no-account}"`}, "malformed keychain reference"},
		{"keychain part with a leading dash", []string{`  - "A=${keychain:-s/a}"`}, "malformed keychain reference"},
		{"unterminated keychain reference", []string{`  - "A=${keychain:s/a"`}, "not closed"},
		{"unknown reference form", []string{`  - "A=${HOME:-x}"`}, "neither"},
		{"literal that looks like a secret", []string{`  - "A=` + awsLike + `"`}, "looks like a secret"},
		{"BASH_ENV", []string{`  - "BASH_ENV=/tmp/x"`}, "loads code"},
		{"ENV template", []string{`  - "ENV=${HOME}/x"`}, "loads code"},
		{"LD_PRELOAD", []string{`  - "LD_PRELOAD=/tmp/x.so"`}, "loads code"},
		{"DYLD", []string{`  - "DYLD_INSERT_LIBRARIES=/tmp/x"`}, "loads code"},
		{"token variable", []string{`  - "CARTOGRAPHER_TOKENS=${HOME}"`}, "carries the Cartographer token"},
		{"over the cap", many, "the cap is"},
	}
	for _, c := range cases {
		err := ValidateSkillFile("demo", skillWithRunEnv(c.lines...))
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
		}
		// A refusal never repeats a value a person typed.
		if err != nil && (strings.Contains(err.Error(), awsLike) || strings.Contains(err.Error(), "/tmp/x")) {
			t.Errorf("%s: the error echoes a value: %v", c.name, err)
		}
	}
}

func TestValidateSkillFile_RunEnvNestedMapRefused(t *testing.T) {
	in := "---\nname: demo\ndescription: Use when testing.\nrun_env:\n  A: b\n---\nBody\n"
	if err := ValidateSkillFile("demo", []byte(in)); err == nil || !strings.Contains(err.Error(), "run_env") {
		t.Errorf("a nested map is accepted: %v", err)
	}
	scalar := "---\nname: demo\ndescription: Use when testing.\nrun_env: A=b\n---\nBody\n"
	if err := ValidateSkillFile("demo", []byte(scalar)); err == nil || !strings.Contains(err.Error(), "run_env") {
		t.Errorf("a scalar is accepted: %v", err)
	}
}

func TestRunEnvOfFilesAndRefs(t *testing.T) {
	files := []ArtifactFile{{Path: "SKILL.md", Content: skillWithRunEnv(
		`  - "B=${secret:kb-a/x#Z}-${secret:kb-a/x#Y}"`,
		`  - "A=${secret:kb-a/x#Y}"`,
		`  - "C=${HOME}"`,
		`  - "D=lit"`,
		`  - "E=${keychain:svc-b/acct}${keychain:svc-a/acct}"`,
		`  - "F=${keychain:svc-a/acct}"`,
	)}}
	entries, err := RunEnvOfFiles(files)
	if err != nil || len(entries) != 6 {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	var kinds []string
	for _, e := range entries {
		kinds = append(kinds, e.Kind())
	}
	if got := strings.Join(kinds, ","); got != "secret,secret,env,literal,keychain,keychain" {
		t.Errorf("kinds = %s", got)
	}
	var keys []string
	for _, r := range RunEnvSecretRefs(entries) {
		keys = append(keys, r.Key())
	}
	if got := strings.Join(keys, ","); got != "kb-a/x#Y,kb-a/x#Z" {
		t.Errorf("refs = %s, want the distinct set sorted", got)
	}
	var kc []string
	for _, r := range RunEnvKeychainRefs(entries) {
		kc = append(kc, r.Key())
	}
	if got := strings.Join(kc, ","); got != "svc-a/acct,svc-b/acct" {
		t.Errorf("keychain refs = %s, want the distinct set sorted", got)
	}
	if e, err := RunEnvOfFiles([]ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: demo\ndescription: d\n---\n")}}); e != nil || err != nil {
		t.Errorf("no key: %v %v", e, err)
	}
}

func TestRunEnvLoadsCode_IsAnExplicitList(t *testing.T) {
	for _, n := range []string{"PATH", "SHELLOPTS", "BASHOPTS", "PS4", "NODE_OPTIONS", "PYTHONSTARTUP", "PYTHONPATH", "PERL5OPT", "RUBYOPT", "JAVA_TOOL_OPTIONS", "GIT_SSH_COMMAND"} {
		if !RunEnvLoadsCode(n) {
			t.Errorf("%s is not marked", n)
		}
	}
	for _, n := range []string{"PATH2", "NODE_ENV", "PYTHONUNBUFFERED", "HOME", "MODE"} {
		if RunEnvLoadsCode(n) {
			t.Errorf("%s is marked: the list is not a pattern", n)
		}
	}
	// Marked names stay allowed: the plan lets a skill set PATH.
	if err := ValidateRunEnv([]string{"PATH=/usr/local/bin:/usr/bin", "NODE_OPTIONS=--no-warnings"}); err != nil {
		t.Errorf("a marked name is refused: %v", err)
	}
}

func TestParseRunEnv_ScansTheLiteralTextAroundAReference(t *testing.T) {
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	for _, v := range []string{"X=" + tok + "${HOME}", "X=${HOME}" + tok, "X=${HOME}/" + tok + "/${USER}", "X=" + tok} {
		err := ValidateRunEnv([]string{v})
		if err == nil || !strings.Contains(err.Error(), "run_env[X]") || strings.Contains(err.Error(), tok) {
			t.Errorf("%q: err = %v, want a refusal naming X and never the value", v[:6], err)
		}
	}
	if err := ValidateRunEnv([]string{"X=a${HOME}b${USER}c"}); err != nil {
		t.Errorf("plain text around references is refused: %v", err)
	}
}
