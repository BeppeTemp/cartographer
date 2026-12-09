package core

import (
	"strings"
	"testing"
)

// The server scripts family is built but not offered yet (ServerScriptsFamily):
// these tests switch it on for this package.
func init() { RegisterFamily(ServerScriptsFamily) }

// AC-plugin-services-3: the server side asks for kb, net, env, net_private and
// operator_hosts only when it declares the scripts family, and never for files;
// operator_hosts belongs to no other side.
func TestServerScriptsPermissions(t *testing.T) {
	scripts := "components:\n  server:\n    sdk: {scripts: 1}\n    permissions: "
	ok := v2With(scripts + "{kb: write, net: [\"*.example.com\"], env: [SVC_TOKEN], net_private: [svc.example.com], operator_hosts: true}\n")
	m, probs := ParseManifest([]byte(ok), v2Opts)
	if len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	if p := m.Components[SideServer].Permissions; p == nil || !p.OperatorHostsOn() || p.KB != "write" {
		t.Errorf("server permissions not read: %+v", p)
	}

	cases := []struct{ name, in, want string }{
		{"files with scripts", v2With(scripts + "{files: {read: [\"{home}/.x\"]}}\n"), "components.server.permissions.files: not allowed on the server side"},
		{"kb without scripts", v2With("components:\n  server:\n    sdk: {roles: 1}\n    permissions: {kb: read}\n"), "components.server.permissions.kb: not allowed on the server side without the scripts family"},
		{"operator_hosts without scripts", v2With("components:\n  server:\n    permissions: {operator_hosts: true}\n"), "components.server.permissions.operator_hosts: only a server side that declares the scripts family"},
		{"operator_hosts on the client", v2With("components:\n  client:\n    permissions: {operator_hosts: true}\n"), "components.client.permissions.operator_hosts:"},
		{"operator_hosts on the surveyor", v2With("components:\n  surveyor:\n    permissions: {operator_hosts: true}\n"), "components.surveyor.permissions.operator_hosts:"},
		{"operator_hosts in schema 1", validManifest + "permissions:\n  operator_hosts: true\n", "permissions.operator_hosts:"},
		{"net_private outside net", v2With(scripts + "{net: [a.example.com], net_private: [b.example.com]}\n"), "components.server.permissions.net_private[0]: \"b.example.com\" is not matched by any pattern of net"},
		{"bad env", v2With(scripts + "{env: [PATH]}\n"), "components.server.permissions.env[0]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opts := v2Opts
			if strings.HasPrefix(c.in, "schema: 1") {
				opts = testOpts
			}
			_, probs := ParseManifest([]byte(c.in), opts)
			if !strings.Contains(strings.Join(probs, "\n"), c.want) {
				t.Errorf("want a problem containing %q, got %v", c.want, probs)
			}
		})
	}
}

// server.star belongs to the server scripts family: a tree that carries it
// without declaring the family is refused (AC-plugin-services-2), and one that
// declares it hands server.star alone to the server side's script check.
func TestServerStarIsCheckedOnTheServerSide(t *testing.T) {
	manifest := func(sdk string) TreeFile {
		return TreeFile{Path: ManifestFile, Content: []byte(v2With("components:\n  server:\n    sdk: {" + sdk + "}\n"))}
	}
	star := TreeFile{Path: ServerScript, Content: []byte("x = 1\n")}

	_, probs := ReadTree([]TreeFile{manifest("roles: 1"), star}, v2Opts)
	if !strings.Contains(strings.Join(probs, "\n"), ServerScript) {
		t.Errorf("undeclared family: %v", probs)
	}

	var got []string
	var side Side
	opts := v2Opts
	opts.CheckScripts = func(s Side, files []TreeFile) []string {
		side = s
		for _, f := range files {
			got = append(got, f.Path)
		}
		return []string{"server.star:1:1: refused by the check"}
	}
	p, probs := ReadTree([]TreeFile{manifest("scripts: 1"), star}, opts)
	if side != SideServer || len(got) != 1 || got[0] != ServerScript {
		t.Errorf("check called with %s %v", side, got)
	}
	if len(probs) != 1 || probs[0] != "server.star:1:1: refused by the check" {
		t.Errorf("problems: %v", probs)
	}
	if len(p.Files) != 2 {
		t.Errorf("stored: %v", p.Files)
	}

	opts.Side = SideClient // the client never loads the server side's script
	got = nil
	if _, probs := ReadTree([]TreeFile{manifest("scripts: 1"), star}, opts); len(probs) != 0 || got != nil {
		t.Errorf("client read: %v, check saw %v", probs, got)
	}
}

// A build without the server scripts family refuses operator_hosts with any
// value, false included, with the text of any unknown key (#2670); the same
// key with the family on says false is fine.
func TestOperatorHostsIsUnknownWithoutTheFamily(t *testing.T) {
	cases := map[string]string{
		"server true":  v2With("components:\n  server:\n    permissions: {operator_hosts: true}\n"),
		"server false": v2With("components:\n  server:\n    permissions: {operator_hosts: false}\n"),
		"client false": v2With("components:\n  client:\n    permissions: {operator_hosts: false}\n"),
		"schema 1":     validManifest + "permissions:\n  operator_hosts: false\n",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			opts := v2Opts
			if strings.HasPrefix(in, "schema: 1") {
				opts = testOpts
			}
			WithoutFamily(t, SideServer, "scripts")
			_, probs := ParseManifest([]byte(in), opts)
			if !strings.Contains(strings.Join(probs, "\n"), `operator_hosts: unknown key "operator_hosts"`) {
				t.Errorf("want the unknown-key refusal, got %v", probs)
			}
		})
	}
	// With the family on, a false on a script server is accepted.
	ok := v2With("components:\n  server:\n    sdk: {scripts: 1}\n    permissions: {operator_hosts: false}\n")
	if _, probs := ParseManifest([]byte(ok), v2Opts); len(probs) != 0 {
		t.Errorf("family on, operator_hosts: false: %v", probs)
	}
}
