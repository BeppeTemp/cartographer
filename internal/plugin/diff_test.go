package plugin

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

func TestDiffReportsPermissionsFilesAndRanges(t *testing.T) {
	old, probs := core.ReadTree(goodTree(), testOpts)
	if len(probs) != 0 {
		t.Fatal(probs)
	}
	next := old
	next.Manifest.Cartographer = ">=0.30.0"
	next.Manifest.Permissions = &core.Permissions{Net: []string{"evil.example.com"}}
	next.Manifest.Depends = map[string]string{"other-plugin": ">=1.0.0"}
	next.Files = append([]core.TreeFile{}, old.Files...)
	next.Files[0].Content = append([]byte("x"), next.Files[0].Content...)
	next.Files = append(next.Files, core.TreeFile{Path: "skills/new/SKILL.md", Content: []byte("abc")})
	d := Diff(old, next, core.ProviderEnv{GOOS: "linux", Home: "/home/user", Getenv: func(string) string { return "" }})
	var buf bytes.Buffer
	DiffPrint(&buf, "p\x1b", d)
	out := buf.String()
	for _, want := range []string{"!! PERMISSION ADDED: net: evil.example.com", "needs Cartographer:", "depends added: other-plugin >=1.0.0", "file added: skills/new/SKILL.md (3 bytes)", "file changed: " + next.Files[0].Path} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("raw control character in the diff:\n%q", out)
	}
	if !Diff(old, old, core.ProviderEnv{}).Empty() {
		t.Error("identical trees must give an empty delta")
	}
}

func TestDiffPrintShowsDigestsWhenVersionsEqual(t *testing.T) {
	old, probs := core.ReadTree(goodTree(), testOpts)
	if len(probs) != 0 {
		t.Fatal(probs)
	}
	next := old
	next.Digest = strings.Repeat("a", 64)
	next.Files = append([]core.TreeFile{}, old.Files...)
	next.Files[0].Content = append([]byte("x"), next.Files[0].Content...)
	d := Diff(old, next, core.ProviderEnv{})
	if d.OldDigest != old.Digest || d.NewDigest != next.Digest {
		t.Fatalf("digests not carried: %+v", d)
	}
	var buf bytes.Buffer
	DiffPrint(&buf, "p", d)
	want := "approved " + old.Manifest.Version + " (" + old.Digest[:12] + ") -> new " + next.Manifest.Version + " (" + strings.Repeat("a", 12) + "):"
	if !strings.Contains(buf.String(), want) {
		t.Errorf("want %q in:\n%s", want, buf.String())
	}

	next.Manifest.Version = "9.9.9"
	buf.Reset()
	DiffPrint(&buf, "p", Diff(old, next, core.ProviderEnv{}))
	if !strings.Contains(buf.String(), "approved "+old.Manifest.Version+" -> new 9.9.9:") {
		t.Errorf("different versions must print versions only:\n%s", buf.String())
	}
}

// AC-PSS-30: `plugin update` flags operator_hosts turning on and a server side
// gaining kb, net, env or the scripts family, as it flags a client permission.
func TestDiffFlagsServerSidePermissions(t *testing.T) {
	head := "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n"
	parse := func(server string) core.Plugin {
		m, probs := core.ParseManifest([]byte(head+server), v2Opts)
		if len(probs) != 0 {
			t.Fatal(probs)
		}
		return core.Plugin{Manifest: m}
	}
	data := parse("    sdk: {roles: 1}\n")
	script := parse("    sdk: {roles: 1, scripts: 1}\n    permissions: {kb: read}\n")
	wide := parse("    sdk: {roles: 1, scripts: 1}\n    permissions: {kb: write, net: [api.example.org], env: [ACME_REGION], operator_hosts: true}\n")
	print := func(old, next core.Plugin) string {
		var buf bytes.Buffer
		DiffPrint(&buf, "acme-svc", Diff(old, next, core.ProviderEnv{}))
		return buf.String()
	}
	out := print(data, script)
	for _, want := range []string{"!! PERMISSION ADDED: server scripts", "!! PERMISSION ADDED: server kb: read"} {
		if !strings.Contains(out, want) {
			t.Errorf("a server side gaining the family and kb:\n%s", out)
		}
	}
	out = print(script, wide)
	for _, want := range []string{"server kb: write", "server net: api.example.org", "server env: ACME_REGION", "server operator_hosts"} {
		if !strings.Contains(out, "!! PERMISSION ADDED: "+want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if !Diff(wide, wide, core.ProviderEnv{}).Empty() {
		t.Error("identical server sides give an empty delta")
	}
}

// The server lines of the diff are exactly these, once each: the family, kb,
// net, env, net_private and operator_hosts, a repeated host counting once.
func TestDiffServerPermissionLinesAreExactAndUnique(t *testing.T) {
	head := "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n"
	m, probs := core.ParseManifest([]byte(head+"    sdk: {scripts: 1}\n    permissions:\n      kb: write\n      net: [api.example.org, api.example.org]\n      env: [ACME_REGION]\n      net_private: [api.example.org, api.example.org]\n      operator_hosts: true\n"), v2Opts)
	if len(probs) != 0 {
		t.Fatal(probs)
	}
	empty, _ := core.ParseManifest([]byte(head+"    sdk: {roles: 1}\n"), v2Opts)
	d := Diff(core.Plugin{Manifest: empty}, core.Plugin{Manifest: m}, core.ProviderEnv{})
	want := []string{
		"server env: ACME_REGION",
		"server kb: write",
		"server net: api.example.org",
		"server net_private: api.example.org",
		"server operator_hosts: the hosts the operator lists",
		"server scripts: server.star, run by Meridian",
	}
	got := append([]string(nil), d.PermissionsAdded...)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("added lines\n got %q\nwant %q", got, want)
	}
}

// AC-manifest-hooks-12
func TestDiffFlagsAHookPointAddedOrDropped(t *testing.T) {
	head := "schema: 2\nname: acme-svc\nversion: 0.1.0\ndisplay_name: Svc\ndescription: A service.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n"
	parse := func(points string) core.Plugin {
		m, probs := core.ParseManifest([]byte(head+"    hooks: "+points+"\n"), v2Opts)
		if len(probs) != 0 {
			t.Fatal(probs)
		}
		return core.Plugin{Manifest: m}
	}
	d := Diff(parse("[audit_sink, identity]"), parse("[audit_sink, write_veto]"), core.ProviderEnv{})
	if !slices.Equal(d.PermissionsAdded, []string{"server hook point: write_veto"}) || !slices.Equal(d.PermissionsRemoved, []string{"server hook point: identity"}) {
		t.Errorf("added %q removed %q", d.PermissionsAdded, d.PermissionsRemoved)
	}
}

// AC-PSS-49: the preview and the update diff show server_depends.
func TestServerDependsShowInThePreviewAndTheDiff(t *testing.T) {
	old, probs := core.ReadTree(goodTree(), testOpts)
	if len(probs) != 0 {
		t.Fatal(probs)
	}
	next := old
	next.Manifest.ServerDepends = map[string]string{"acme-svc": ">=1.0.0"}
	var buf bytes.Buffer
	DiffPrint(&buf, "p", Diff(old, next, core.ProviderEnv{}))
	if !strings.Contains(buf.String(), "depends added: server plugin acme-svc >=1.0.0") {
		t.Errorf("diff:\n%s", buf.String())
	}
	buf.Reset()
	DiffPrint(&buf, "p", Diff(next, old, core.ProviderEnv{}))
	if !strings.Contains(buf.String(), "depends removed: server plugin acme-svc >=1.0.0") {
		t.Errorf("diff:\n%s", buf.String())
	}
	buf.Reset()
	Preview(&buf, next, PreviewInfo{Have: func(string) (string, bool) { return "", false }}, testOpts)
	if !strings.Contains(buf.String(), "needs server plugin acme-svc >=1.0.0") {
		t.Errorf("preview:\n%s", buf.String())
	}
}

// AC-plugin-page-calls-12: a version that gains the atlas page family is an added permission.
func TestDiffFlagsAGainedAtlasPage(t *testing.T) {
	head := "schema: 2\nname: acme-page\nversion: 0.1.0\ndisplay_name: Page\ndescription: A page.\ncartographer: \">=0.29.0\"\ncomponents:\n  atlas:\n"
	parse := func(sdk string) core.Plugin {
		m, probs := core.ParseManifest([]byte(head+sdk), v2Opts)
		if len(probs) != 0 {
			t.Fatal(probs)
		}
		return core.Plugin{Manifest: m}
	}
	without, with := parse("    sdk: {views: 1}\n"), parse("    sdk: {views: 1, page: 1}\n")
	var buf bytes.Buffer
	DiffPrint(&buf, "acme-page", Diff(without, with, core.ProviderEnv{}))
	if !strings.Contains(buf.String(), "!! PERMISSION ADDED: atlas page: page/, code that runs in the Atlas, sandboxed") {
		t.Errorf("gaining the page:\n%s", buf.String())
	}
	buf.Reset()
	DiffPrint(&buf, "acme-page", Diff(with, with, core.ProviderEnv{}))
	if strings.Contains(buf.String(), "PERMISSION") || !Diff(with, with, core.ProviderEnv{}).Empty() {
		t.Errorf("an unchanged page:\n%s", buf.String())
	}
}
