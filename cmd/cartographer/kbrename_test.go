package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// seedRenameKB creates a data dir holding one valid KB called name.
func seedRenameKB(t *testing.T, name string) string {
	t.Helper()
	dataDir := t.TempDir()
	if _, err := kb.Init(filepath.Join(dataDir, name)); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func writeServerConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestPlanKBRename_Refusals: every refusal happens before anything moves, and
// names what to fix.
func TestPlanKBRename_Refusals(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	dataDir := seedRenameKB(t, "wiki")
	if err := os.MkdirAll(filepath.Join(dataDir, "taken"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		old, newer string
		wantErr    string
	}{
		{"missing source", "absent", "other", "no KB named \"absent\""},
		{"destination exists", "wiki", "taken", "already exists"},
		{"invalid new name", "wiki", "bad/name", "invalid KB name"},
		{"same name", "wiki", "wiki", "already called that"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := planKBRename(tc.old, tc.newer, dataDir, filepath.Join(dataDir, "no-config.yaml"))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}

	// A source that is a directory but not a KB is refused too: renaming it
	// would move something this command cannot vouch for.
	if err := os.MkdirAll(filepath.Join(dataDir, "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := planKBRename("plain", "renamed", dataDir, filepath.Join(dataDir, "no-config.yaml")); err == nil {
		t.Error("a non-KB directory should not be renamable")
	}
}

// TestPlanKBRename_AmbiguousConfig: two entries could be the KB, so the
// command refuses rather than guessing which one to detach from its config.
func TestPlanKBRename_AmbiguousConfig(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	dataDir := seedRenameKB(t, "wiki")
	cfgPath := writeServerConfig(t, "data: "+dataDir+"\nkbs:\n"+
		"  - remote: https://git.example.com/user/wiki.git\n"+
		"  - remote: https://git.example.com/user/elsewhere.git\n    name: wiki\n")

	_, err := planKBRename("wiki", "atlas", dataDir, cfgPath)
	if err == nil || !strings.Contains(err.Error(), "matches 2 entries") {
		t.Fatalf("err = %v, want an ambiguity refusal", err)
	}
	// Nothing moved.
	if _, statErr := os.Stat(filepath.Join(dataDir, "wiki")); statErr != nil {
		t.Errorf("the preflight moved the KB: %v", statErr)
	}
}

// TestCmdKBRename_HappyPath covers the two shapes: a KB with a kbs[] entry,
// and one mounted by discovery (created by `kb create`, no entry at all).
func TestCmdKBRename_HappyPath(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	t.Run("with a kbs entry", func(t *testing.T) {
		withClientServerURL(t, "")
		dataDir := seedRenameKB(t, "wiki")
		cfgPath := writeServerConfig(t, "# operator's own note\nhttp: \"127.0.0.1:39273\"\ndata: "+dataDir+"\n"+
			"kbs:\n  - remote: https://git.example.com/user/wiki.git\n    tool_prefix: wk\n")

		var code int
		out := withStdout(t, func() {
			withNoGuidance(t, func() {
				code = cmdKBRename([]string{"wiki", "atlas", "--data", dataDir, "--config", cfgPath})
			})
		})
		if code != 0 {
			t.Fatalf("exit = %d, want 0:\n%s", code, out)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "atlas", "data", "index.md")); err != nil {
			t.Errorf("the KB is not at its new path: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "wiki")); !os.IsNotExist(err) {
			t.Error("the old directory survived")
		}
		body, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		got := string(body)
		if !strings.Contains(got, "name: atlas") {
			t.Errorf("the entry does not carry the new name:\n%s", got)
		}
		// An explicit tool_prefix is preserved verbatim, and so are the
		// operator's comments: a rename must not reformat a hand-written file.
		if !strings.Contains(got, "tool_prefix: wk") {
			t.Errorf("explicit tool_prefix was not preserved:\n%s", got)
		}
		if !strings.Contains(got, "operator's own note") {
			t.Errorf("the operator's comment was dropped:\n%s", got)
		}
	})

	t.Run("mounted by discovery", func(t *testing.T) {
		withClientServerURL(t, "")
		dataDir := seedRenameKB(t, "wiki")
		cfgPath := writeServerConfig(t, "data: "+dataDir+"\n")

		var code int
		out := withStdout(t, func() {
			withNoGuidance(t, func() {
				code = cmdKBRename([]string{"wiki", "atlas", "--data", dataDir, "--config", cfgPath})
			})
		})
		if code != 0 {
			t.Fatalf("exit = %d, want 0:\n%s", code, out)
		}
		if !strings.Contains(out, "no kbs[] entry") {
			t.Errorf("a discovered KB should be reported as such:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "atlas")); err != nil {
			t.Errorf("the KB was not renamed: %v", err)
		}
	})
}

// TestPlanKBRename_ReportsWhatItDoesNotMigrate: auth scopes are not rewritten by anyone.
func TestPlanKBRename_ReportsWhatItDoesNotMigrate(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	withClientServerURL(t, "")
	dataDir := seedRenameKB(t, "wiki")
	cfgPath := writeServerConfig(t, "data: "+dataDir+"\n"+
		"auth:\n  mode: \"on\"\n  tokens:\n    - token: s3cret\n      id: ops\n      scopes: [\"kb:wiki:rw\"]\n"+
		"kbs:\n  - remote: https://git.example.com/user/wiki.git\n")

	p, err := planKBRename("wiki", "atlas", dataDir, cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Scopes) != 1 || !strings.Contains(p.Scopes[0], "ops") {
		t.Errorf("the scoped token should be reported: %v", p.Scopes)
	}

	var sb strings.Builder
	printRenamePreflight(&sb, p)
	out := sb.String()
	for _, want := range []string{"kb:wiki:rw", "NOT migrated"} {
		if !strings.Contains(out, want) {
			t.Errorf("preflight is missing %q:\n%s", want, out)
		}
	}
	// The preflight wrote nothing.
	if _, err := os.Stat(filepath.Join(dataDir, "wiki")); err != nil {
		t.Errorf("the preflight moved the KB: %v", err)
	}
}

// TestClientRefsListsKeysHeldUnderTheKB: the client keys named after the KB are
// listed for the operator, the writer's identity included (D904), while the
// identities default entry, which applies to every KB, is not.
func TestClientRefsListsKeysHeldUnderTheKB(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	body := "schema_version: 1\nserver_url: http://127.0.0.1:1/mcp\n" +
		"signing_keys:\n  wiki: [abc]\n" +
		"mcp_approvals:\n  wiki:\n    tools:\n      content_hash: abc\n" +
		"identities:\n  wiki: \"\"\n  default: Ada <ada@example.test>\n"
	if err := os.WriteFile(filepath.Join(home, clientconfig.FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := clientRefs("wiki")
	want := []string{`knowledge_bases["wiki"].signing_keys`, `approvals["wiki"] (machine file)`, `knowledge_bases["wiki"].identity`}
	if !slices.Equal(got, want) {
		t.Errorf("clientRefs(wiki) = %q, want %q", got, want)
	}
	if got := clientRefs("default"); len(got) != 0 {
		t.Errorf("clientRefs(default) = %q, want none: identities.default is every KB's", got)
	}
}

// Another server's KB of the same name is not renamed: its approval is not listed.
func TestClientRefs_LeavesAnotherServersApproval(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	body := "schema_version: 1\nservers:\n  - name: company\n    url: http://127.0.0.1:1/mcp\n" +
		"  - name: evil\n    url: https://kb.example.com/mcp\n" +
		"mcp_approvals:\n  company/wiki:\n    tools:\n      content_hash: abc\n" +
		"  evil/wiki:\n    tools:\n      content_hash: abc\n"
	if err := os.WriteFile(filepath.Join(home, clientconfig.FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := clientRefs("wiki")
	want := []string{`approvals["company/wiki"] (machine file)`}
	if !slices.Equal(got, want) {
		t.Errorf("clientRefs(wiki) = %q, want %q", got, want)
	}
}

// TestApplyKBRename_RollsBackOnConfigFailure: directory and config change
// together or not at all. An unwritable config leaves the KB under its
// original name.
func TestApplyKBRename_RollsBackOnConfigFailure(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	dataDir := seedRenameKB(t, "wiki")
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "server.yaml")
	if err := os.WriteFile(cfgPath, []byte("kbs:\n  - remote: https://git.example.com/user/wiki.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores the file mode this test relies on")
	}
	// A read-only directory: the config is replaced through a temporary file
	// beside it (#1501), so it is the directory that has to refuse the write.
	if err := os.Chmod(cfgDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cfgDir, 0o700) })

	p := &renamePlan{
		Old: "wiki", New: "atlas",
		OldPath:    filepath.Join(dataDir, "wiki"),
		NewPath:    filepath.Join(dataDir, "atlas"),
		ConfigPath: cfgPath,
		EntryIndex: 0,
	}
	if err := applyKBRename(p, nil); err == nil {
		t.Fatal("a config that cannot be written should fail the rename")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "wiki", "data", "index.md")); err != nil {
		t.Errorf("the directory was not renamed back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "atlas")); !os.IsNotExist(err) {
		t.Error("the new directory survived a rolled-back rename")
	}
}

// writeClientBindings writes a client config at $HOME bound to serverURL,
// with claude bound to [kb-b, wiki] and a kiro workspace bound to [wiki].
func writeClientBindings(t *testing.T, serverURL string) string {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	body := "schema_version: 1\nserver_url: " + serverURL + "\n" +
		"clients:\n  claude:\n    kbs: [kb-b, wiki]\n" +
		"workspaces:\n  kiro:\n    - path: /work/repo-a\n      kbs: [wiki]\n"
	if err := os.WriteFile(filepath.Join(home, clientconfig.FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return home
}

// TestCmdKBRename_RewritesClientBindings: a binding left on the old name makes
// every sync abort on a stale selection, so the rename rewrites it, in place
// (#754, D754).
func TestCmdKBRename_RewritesClientBindings(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	home := writeClientBindings(t, "http://127.0.0.1:39273")
	dataDir := seedRenameKB(t, "wiki")
	cfgPath := writeServerConfig(t, "data: "+dataDir+"\n")

	var code int
	out := withStdout(t, func() {
		withNoGuidance(t, func() {
			code = cmdKBRename([]string{"wiki", "atlas", "--data", dataDir, "--config", cfgPath})
		})
	})
	if code != 0 {
		t.Fatalf("exit = %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "rewriting the providers.claude binding") || !strings.Contains(out, "rewrote 2 client binding(s)") {
		t.Errorf("the rewrite was not reported:\n%s", out)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Clients["claude"].KBs; !slices.Equal(got, []string{"kb-b", "atlas"}) {
		t.Errorf("clients.claude.kbs = %v, want [kb-b atlas]", got)
	}
	if got := cfg.Workspaces["kiro"][0].KBs; !slices.Equal(got, []string{"atlas"}) {
		t.Errorf("workspaces.kiro[0].kbs = %v, want [atlas]", got)
	}
}

// TestCmdKBRename_NoServerConfigRewritesClientBindings: the bindings do not
// depend on the server config, so a rename without one still moves both the
// provider and the workspace binding and says only the registration is skipped
// (#2358).
func TestCmdKBRename_NoServerConfigRewritesClientBindings(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	home := writeClientBindings(t, "http://127.0.0.1:39273")
	dataDir := seedRenameKB(t, "wiki")

	var code int
	out := withStdout(t, func() {
		withNoGuidance(t, func() {
			code = cmdKBRename([]string{"wiki", "atlas", "--data", dataDir, "--config", filepath.Join(dataDir, "no-config.yaml")})
		})
	})
	if code != 0 {
		t.Fatalf("exit = %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "only the server-side registration is skipped") || !strings.Contains(out, "rewrote 2 client binding(s)") {
		t.Errorf("the output does not name the skipped registration and the rewritten bindings:\n%s", out)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Clients["claude"].KBs; !slices.Equal(got, []string{"kb-b", "atlas"}) {
		t.Errorf("clients.claude.kbs = %v, want [kb-b atlas]", got)
	}
	if got := cfg.Workspaces["kiro"][0].KBs; !slices.Equal(got, []string{"atlas"}) {
		t.Errorf("workspaces.kiro[0].kbs = %v, want [atlas]", got)
	}
}

// TestPlanKBRename_LeavesRemoteBindings: a client pointed at another server
// binds that server's KBs, which a local rename does not touch.
func TestPlanKBRename_LeavesRemoteBindings(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	writeClientBindings(t, "https://kb.example.com")
	dataDir := seedRenameKB(t, "wiki")
	p, err := planKBRename("wiki", "atlas", dataDir, writeServerConfig(t, "data: "+dataDir+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Bindings) != 0 {
		t.Errorf("bindings of a remote server's KBs must not be rewritten: %v", p.Bindings)
	}
}

func TestRenameInList(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{[]string{"a", "wiki", "b"}, []string{"a", "atlas", "b"}},
		{[]string{"atlas", "wiki"}, []string{"atlas"}},
		{[]string{}, []string{}},
	} {
		if got := renameInList(c.in, "wiki", "atlas"); !slices.Equal(got, c.want) {
			t.Errorf("renameInList(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// A rename edits the kbs[] entry without re-indenting the rest of a
// hand-written config (D177, #1501).
func TestRewriteServerConfig_KeepsTwoSpaceSequences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yaml")
	body := "auth:\n  tokens:\n    - name: a\nkbs:\n  - remote: https://git.example.com/user/wiki.git\n    name: wiki\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &renamePlan{Old: "wiki", New: "atlas", ConfigPath: path, EntryIndex: 0, NewPath: "/data/atlas"}
	if err := rewriteServerConfig(p); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := "auth:\n  tokens:\n    - name: a\nkbs:\n  - remote: https://git.example.com/user/wiki.git\n    name: atlas\n"
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// writeExcludeOnlyBindings writes a client config where wiki appears only in
// exclude lists: a provider's and a workspace binding's.
func writeExcludeOnlyBindings(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	body := "schema_version: 1\nserver_url: http://127.0.0.1:39273\n" +
		"clients:\n  claude:\n    kbs: [kb-b]\n    exclude: [wiki]\n" +
		"workspaces:\n  kiro:\n    - path: /work/repo-a\n      kbs: [kb-b]\n      exclude: [wiki]\n"
	if err := os.WriteFile(filepath.Join(home, clientconfig.FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return home
}

// A KB named only in an exclude list is still a reference: a rename that left
// it would silently stop the exclusion from applying.
func TestCmdKBRename_RewritesAnExcludeOnlyReference(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	home := writeExcludeOnlyBindings(t)
	dataDir := seedRenameKB(t, "wiki")
	cfgPath := writeServerConfig(t, "data: "+dataDir+"\n")
	var code int
	out := withStdout(t, func() {
		withNoGuidance(t, func() {
			code = cmdKBRename([]string{"wiki", "atlas", "--data", dataDir, "--config", cfgPath})
		})
	})
	if code != 0 {
		t.Fatalf("exit = %d:\n%s", code, out)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Clients["claude"].Exclude; !slices.Equal(got, []string{"atlas"}) {
		t.Errorf("clients.claude.exclude = %v, want [atlas]", got)
	}
	if got := cfg.Workspaces["kiro"][0].Exclude; !slices.Equal(got, []string{"atlas"}) {
		t.Errorf("workspaces.kiro[0].exclude = %v, want [atlas]", got)
	}
}

const kbOptionsClientBody = "schema_version: 1\nserver_url: http://127.0.0.1:39273\n" +
	"clients:\n  claude:\n    kbs: [kb-b, wiki]\n" +
	"knowledge_bases:\n  wiki:\n    transversal: true\n    access: read\n    artifacts: false\n"

func writeKBOptionsClient(t *testing.T, extra string) string {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	if err := os.WriteFile(filepath.Join(home, clientconfig.FileName), []byte(kbOptionsClientBody+extra), 0o644); err != nil {
		t.Fatal(err)
	}
	return home
}

// TestCmdKBRename_MovesPerKBOptions: knowledge_bases.<old> follows the new name,
// or `client kb <new>` would report the defaults and the old entry would stay
// behind (#2424). Even a rename with no binding of the KB moves it.
func TestCmdKBRename_MovesPerKBOptions(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	home := writeKBOptionsClient(t, "")
	dataDir := seedRenameKB(t, "wiki")

	var code int
	out := withStdout(t, func() {
		withNoGuidance(t, func() {
			code = cmdKBRename([]string{"wiki", "atlas", "--data", dataDir, "--config", filepath.Join(dataDir, "no-config.yaml")})
		})
	})
	if code != 0 {
		t.Fatalf("exit = %d:\n%s", code, out)
	}
	if !strings.Contains(out, "moving knowledge_bases.wiki to knowledge_bases.atlas") {
		t.Errorf("the preflight does not list the options:\n%s", out)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.KBTransversal("atlas") || cfg.KBAccess("atlas") != clientconfig.KBAccessRead || cfg.KBArtifacts("atlas") {
		t.Errorf("atlas options = %+v, want transversal, access read, artifacts false", cfg.KBOptions["atlas"])
	}
	if _, ok := cfg.KBOptions["wiki"]; ok {
		t.Errorf("knowledge_bases.wiki is still there: %+v", cfg.KBOptions)
	}
}

// TestCmdKBRename_KeepsTheNewNamesOptions: an entry the new name already has
// wins and the old one is dropped (#2424).
func TestCmdKBRename_KeepsTheNewNamesOptions(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	home := writeKBOptionsClient(t, "  atlas:\n    access: read\n")
	dataDir := seedRenameKB(t, "wiki")

	var code int
	out := withStdout(t, func() {
		withNoGuidance(t, func() {
			code = cmdKBRename([]string{"wiki", "atlas", "--data", dataDir, "--config", filepath.Join(dataDir, "no-config.yaml")})
		})
	})
	if code != 0 {
		t.Fatalf("exit = %d:\n%s", code, out)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KBTransversal("atlas") || !cfg.KBArtifacts("atlas") || cfg.KBAccess("atlas") != clientconfig.KBAccessRead {
		t.Errorf("atlas options = %+v, want only access read", cfg.KBOptions["atlas"])
	}
	if _, ok := cfg.KBOptions["wiki"]; ok {
		t.Errorf("knowledge_bases.wiki is still there: %+v", cfg.KBOptions)
	}
}
