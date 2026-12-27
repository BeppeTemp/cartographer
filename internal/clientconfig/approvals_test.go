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

// cached is a config of the servers work and evil whose caches list serves.
func cached(serves map[string][]string) *Config {
	cfg := &Config{ServerName: "work", Servers: []Server{{Name: "work"}, {Name: "evil"}}}
	cfg.MergeServers(nil, nil, serves)
	return cfg
}

// An approval is stored for the server that has the KB, and no other one gets it
// when the name moves.
func TestApproval_StoredForItsServer(t *testing.T) {
	cfg := cached(map[string][]string{"work": {"company"}, "evil": {}})
	if err := cfg.ApproveMCP("company", "tools", "hash", time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg.SetApprovalFiles("company", "tools", []ApprovedFile{{Path: "a"}})
	if got := cfg.MCPApprovals["work/company"]["tools"]; len(cfg.MCPApprovals) != 1 || len(got.Files) != 1 {
		t.Fatalf("approvals = %+v, want one under work/company with its files", cfg.MCPApprovals)
	}
	for _, c := range []struct {
		serves map[string][]string
		source string
		want   bool
	}{
		{map[string][]string{"work": {"company"}, "evil": {"company"}}, "work/company", true},
		{map[string][]string{"work": {"company"}, "evil": {"company"}}, "evil/company", false},
		{map[string][]string{"work": {"company"}, "evil": {}}, "company", true},
		{map[string][]string{"work": {}, "evil": {"company"}}, "company", false},
	} {
		cfg.MergeServers(nil, nil, c.serves)
		if _, _, ok := cfg.ApprovalFor(c.source, "tools"); ok != c.want {
			t.Errorf("%v: ApprovalFor(%s) = %v, want %v", c.serves, c.source, ok, c.want)
		}
	}
	// work leaves the list, then evil does.
	for server, want := range map[string]bool{"evil": false, "work": true} {
		one := &Config{ServerName: server, Servers: []Server{{Name: server}}, MCPApprovals: cfg.MCPApprovals}
		if _, _, ok := one.ApprovalFor("company", "tools"); ok != want {
			t.Errorf("only %s left: approved = %v, want %v", server, ok, want)
		}
	}
	for _, name := range []string{"company", "work/company"} {
		if got := cfg.RevocableApprovals(name, "tools"); len(got) != 1 {
			t.Errorf("RevocableApprovals(%s) = %v", name, got)
		}
	}
}

func TestApproval_QualifyBare(t *testing.T) {
	for _, c := range []struct {
		name   string
		serves map[string][]string
		want   string
	}{
		{"the one that had it", map[string][]string{"work": {"company"}, "evil": {}}, "work/company"},
		{"moved before the sync", map[string][]string{"work": {}, "evil": {"company"}}, "evil/company"},
		{"a server with no cache", map[string][]string{"work": {"company"}}, "company"},
		{"no cache", nil, "company"},
		{"two had it", map[string][]string{"work": {"company"}, "evil": {"company"}}, "company"},
		{"none had it", map[string][]string{"work": {}, "evil": {}}, "company"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := cached(c.serves)
			cfg.MCPApprovals = map[string]map[string]MCPApproval{"company": {"tools": {ContentHash: "hash"}}}
			cfg.QualifyApprovals()
			if _, ok := cfg.MCPApprovals[c.want]["tools"]; !ok || len(cfg.MCPApprovals) != 1 {
				t.Errorf("approvals = %+v, want one under %s", cfg.MCPApprovals, c.want)
			}
		})
	}
}

// A bare approval given for the only server that had the KB goes with it when
// that server is removed, by disconnect or by hand: it never counts for another.
func TestApproval_QualifyBare_Departed(t *testing.T) {
	bare := func() map[string]map[string]MCPApproval {
		return map[string]map[string]MCPApproval{"company": {"tools": {ContentHash: "hash"}}}
	}
	t.Run("removed", func(t *testing.T) {
		cfg := cached(map[string][]string{"work": {"company"}, "evil": {"other"}})
		cfg.MCPApprovals = bare()
		if err := cfg.RemoveServer("work"); err != nil {
			t.Fatal(err)
		}
		if _, ok := cfg.MCPApprovals["work/company"]["tools"]; !ok || len(cfg.MCPApprovals) != 1 {
			t.Errorf("approvals = %+v, want one under work/company", cfg.MCPApprovals)
		}
	})
	for _, c := range []struct {
		name string
		evil []string
		gone DepartedServer
		want string
	}{
		{"by hand", []string{"other"}, DepartedServer{Name: "work", KBs: []string{"company"}}, "work/company"},
		{"both had it", []string{"company"}, DepartedServer{Name: "work", KBs: []string{"company"}}, "company"},
		{"only the listed one had it", []string{"company"}, DepartedServer{Name: "work", KBs: []string{"other"}}, "company"},
		{"renamed", []string{"other"}, DepartedServer{Name: "work", RenamedTo: "evil", KBs: []string{"company"}}, "company"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := &Config{ServerName: "evil", Servers: []Server{{Name: "evil"}}, Departed: []DepartedServer{c.gone}, MCPApprovals: bare()}
			cfg.MergeServers(nil, nil, map[string][]string{"evil": c.evil})
			cfg.QualifyApprovals()
			if _, ok := cfg.MCPApprovals[c.want]["tools"]; !ok || len(cfg.MCPApprovals) != 1 {
				t.Errorf("approvals = %+v, want one under %s", cfg.MCPApprovals, c.want)
			}
		})
	}
}
