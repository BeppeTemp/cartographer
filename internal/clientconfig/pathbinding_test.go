package clientconfig

import (
	"testing"
	"time"
)

func TestApprovedMCPHashes_CarriesPlaceholderBinding(t *testing.T) {
	c := &Config{}
	targets := map[string]string{"path:tools": "/p1"}
	if err := c.ApproveBound("kb-a", "hook/greet", "h1", "", "", "", "binding-1", targets, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.ApproveMCP("kb-a", "hook/old", "h2", time.Now()); err != nil {
		t.Fatal(err)
	}
	c.Plugins = map[string]PluginEntry{"p": {Approved: "d", PathBinding: "binding-2", PathTargets: targets}}
	got := c.ApprovedMCPHashes()
	key := "kb:kb-a\x00hook/greet"
	if got[key] != "h1" || got[key+PathBindingKeySuffix] != "binding-1" || got[key+PathTargetsKeySuffix] != `{"path:tools":"/p1"}` {
		t.Errorf("binding not carried: %q", got)
	}
	if _, ok := got["kb:kb-a\x00hook/old"+PathBindingKeySuffix]; ok {
		t.Error("an approval without binding must carry none")
	}
	if got["plugin:p\x00plugin"+PathBindingKeySuffix] != "binding-2" {
		t.Errorf("plugin binding not carried: %q", got)
	}
}

func TestApprovedMCPHashesCarriesTheApprovalHash(t *testing.T) {
	c := Default()
	if err := c.ApproveBound("kb-a", "skill/x", "h1", "v1:abc", "", "", "", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.ApproveBound("kb-a", "skill/y", "h2", "", "", "", "", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := c.ApprovedMCPHashes()
	if got["kb:kb-a\x00skill/x"+ApprovalHashKeySuffix] != "v1:abc" {
		t.Fatalf("approval hash key missing: %v", got)
	}
	if _, ok := got["kb:kb-a\x00skill/y"+ApprovalHashKeySuffix]; ok {
		t.Fatal("an empty approval hash must not emit a key")
	}
}
