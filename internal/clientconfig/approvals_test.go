package clientconfig

import (
	"testing"
	"time"
)

// Another server's <server>/<kb> is another KB: its approval neither counts nor
// is replaced, and a revoke of one server's leaves the other's.
func TestApproval_NeverAnotherServers(t *testing.T) {
	cfg := &Config{ServerName: "s1", Servers: []Server{{Name: "s1"}, {Name: "s2"}}}
	cfg.MergeServers(nil, []string{"notes"}, map[string][]string{"s1": {"notes"}})
	for _, source := range []string{"s2/notes", "notes", "s1/notes"} {
		if err := cfg.ApproveMCP(source, "tools", "hash", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if len(cfg.MCPApprovals) != 2 || cfg.MCPApprovals["notes"] != nil {
		t.Fatalf("approvals = %+v, want s1/notes replacing notes and s2/notes apart", cfg.MCPApprovals)
	}
	if stored, _, ok := cfg.ApprovalFor("notes", "tools"); !ok || stored != "s1/notes" {
		t.Errorf("ApprovalFor(notes) = %q, %v", stored, ok)
	}
	cfg.RevokeMCP("s1/notes", "tools")
	if _, _, ok := cfg.ApprovalFor("notes", "tools"); ok {
		t.Error("notes still approved after the revoke of s1/notes")
	}
	if _, _, ok := cfg.ApprovalFor("s2/notes", "tools"); !ok {
		t.Error("the revoke of s1/notes took s2/notes")
	}
}

// Revoking <server>/<kb> takes the bare approval unless every server is known
// and another one alone has the name.
func TestApproval_RevokeQualifiedAndTheBareName(t *testing.T) {
	for _, c := range []struct {
		name   string
		serves map[string][]string
		revoke string
		gone   bool
	}{
		{"its own", map[string][]string{"s1": {"notes"}}, "s1/notes", true},
		{"another server's alone", map[string][]string{"s1": {"notes"}, "s2": {}}, "s2/notes", false},
		{"the server never heard from", map[string][]string{"s1": {"notes"}}, "s2/notes", true},
		{"both", map[string][]string{"s1": {"notes"}, "s2": {"notes"}}, "s2/notes", true},
		{"nothing known", nil, "s2/notes", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := &Config{ServerName: "s1", Servers: []Server{{Name: "s1"}, {Name: "s2"}}}
			cfg.MergeServers(nil, nil, c.serves)
			cfg.MCPApprovals = map[string]map[string]MCPApproval{"notes": {"tools": {ContentHash: "hash"}}}
			if got := len(cfg.RevocableApprovals(c.revoke, "tools")) > 0; got != c.gone {
				t.Errorf("RevocableApprovals(%s) found one = %v, want %v", c.revoke, got, c.gone)
			}
			cfg.RevokeMCP(c.revoke, "tools")
			if got := len(cfg.MCPApprovals) == 0; got != c.gone {
				t.Errorf("revoked = %v, want %v", got, c.gone)
			}
		})
	}
}
