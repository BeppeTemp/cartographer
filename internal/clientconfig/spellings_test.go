package clientconfig

import "testing"

func TestPerKBEntriesFollowTheQualifiedName(t *testing.T) {
	cfg := &Config{Servers: []Server{{Name: "work"}, {Name: "home"}},
		Identities:  map[string]string{IdentityDefault: "Me <me@example.com>", "notes": "Work <user@example.com>"},
		SigningKeys: map[string][]string{"notes": {"pin"}}}
	cfg.KnownKBs = []string{"work/notes", "home/notes"}
	if got, _, _ := cfg.Identity("work/notes"); got != "Work <user@example.com>" {
		t.Errorf("identity of work/notes = %q", got)
	}
	if got := cfg.PinsFor()["work/notes"]; len(got) != 1 {
		t.Errorf("pins of work/notes = %v", got)
	}
}

// Unpinning one name of a KB leaves no pin under another.
func TestRemoveSigningKeys_EveryNameOfTheKB(t *testing.T) {
	for _, typed := range []string{"kb-a", "s1/kb-a"} {
		cfg := &Config{ServerName: "s1", SigningKeys: map[string][]string{"kb-a": {"k1"}, "s1/kb-a": {"k2"}, "kb-b": {"k3"}}}
		cfg.Servers = []Server{{Name: "s1", URL: "https://a.example.com/mcp"}}
		if !cfg.RemoveSigningKeys(typed) || len(cfg.SigningKeys) != 1 {
			t.Errorf("--unpin-key %s left %v", typed, cfg.SigningKeys)
		}
	}
}

// A rename follows into the consent to a workspace, written only with the save.
func TestApplyRenames_Consent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := &Config{ServerName: "work", ServerURL: "https://a.example.com/mcp"}
	cfg.Departed = []DepartedServer{{Name: "s1", RenamedTo: "work", KBs: []string{"kb-a"}, First: true}}
	cfg.consent = []DerivedConsent{{KB: "s1/kb-a", Path: home, Remote: "https://git.example.com/r"}}
	cfg.derived.Bindings = map[string][]DerivedBinding{"claude": {{Path: home, Remote: "https://git.example.com/r", KBs: []string{"s1/kb-a"}}}}
	cfg.ApplyRenames()
	if got := LoadConsent(home); len(got) != 0 {
		t.Fatalf("written before the save: %v", got)
	}
	if err := Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	if got := LoadConsent(home); len(got) != 1 || got[0].KB != "work/kb-a" {
		t.Errorf("consent = %v", got)
	}
}
