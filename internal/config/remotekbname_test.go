package config

import (
	"strings"
	"testing"
)

// A KB's name is logged, listed and joined to the data folder, so it never holds
// what is a credential of the remote it comes from.
func TestRemoteKBNameNeverHoldsACredential(t *testing.T) {
	for remote, want := range map[string]string{
		"https://forge.example/team/kb.git?private_token=FAKE":   "kb",
		"https://forge.example/team/kb.git?private_token=a/FAKE": "kb",
		"https://forge.example/team/kb.git#FAKE":                 "kb",
		"https://bot:FAKE@forge.example":                         "forge.example",
		"https://t?FAKE@forge.example/team/kb.git":               "",
		"https://bot:FAKE@forge.example/team/kb.git":             "kb",
		// Unchanged.
		"https://bot@forge.example/team/my kb.git":   "my kb",
		"https://bot@forge.example/team/my%20kb.git": "my%20kb",
		"git@forge.example:team/kb.git":              "kb",
		"/srv/kb#1":                                  "kb#1",
		`C:\repos\kb.git`:                            "kb",
	} {
		got := RemoteKBName(remote)
		if got != want {
			t.Errorf("%s: %q, want %q", remote, got, want)
		}
		if strings.Contains(got, "FAKE") {
			t.Errorf("%s: the name holds the credential: %q", remote, got)
		}
	}
}

func TestValidateKBNameDoesNotRepeatAURL(t *testing.T) {
	for _, name := range []string{"https://bot:FAKE@forge.example/kb", "bot:FAKE@forge.example", "bot:FAKE", "FAKE/kb", `FAKE\kb`, "kb?token=FAKE", "kb#FAKE"} {
		err := ValidateKBName(name)
		if err == nil {
			t.Errorf("%q accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "FAKE") {
			t.Errorf("the error repeats the value: %v", err)
		}
	}
	// The text of the other refusals is kept.
	if err := ValidateKBName("bad name"); err == nil || !strings.Contains(err.Error(), `invalid KB name "bad name"`) {
		t.Errorf("bad name: %v", err)
	}
}

// A server file whose kbs[].name holds a character a name never has does not
// load: the entry is named by its index, its value is never shown.
func TestLoadRefusesAKBNameThatIsAURL(t *testing.T) {
	for _, name := range []string{"https://bot:FAKE@forge.example/kb", "a/b", `a\b`, "a:b", "bot@host", "kb?token=FAKE", "kb#FAKE"} {
		_, err := Load(writeCfg(t, "kbs:\n  - remote: https://forge.example/team/kb.git\n    name: \""+strings.ReplaceAll(name, `\`, `\\`)+"\"\n"))
		if err == nil {
			t.Errorf("name %q loaded", name)
			continue
		}
		if !strings.Contains(err.Error(), "kbs[0].name") || strings.Contains(err.Error(), "FAKE") || strings.Contains(err.Error(), name) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if _, err := Load(writeCfg(t, "kbs:\n  - remote: https://forge.example/team/kb.git\n    name: ok-name_1\n")); err != nil {
		t.Errorf("a plain name: %v", err)
	}
}

func TestLoadRegistryKBThatIsAURLIsNotRepeated(t *testing.T) {
	_, err := loadRegistry(t, "registry:\n  kb: \"https://bot:FAKE@forge.example/kb\"\n  remotes: [\"https://git.example.com/projects\"]\n")
	if err == nil || !strings.Contains(err.Error(), "registry.kb") || strings.Contains(err.Error(), "FAKE") {
		t.Errorf("err = %v", err)
	}
}
