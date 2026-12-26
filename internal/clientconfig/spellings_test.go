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
