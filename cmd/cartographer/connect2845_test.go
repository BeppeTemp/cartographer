package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// #2845: connect and reconnect project from the full client configuration, so a
// workspace-scoped provider receives its KBs' artifacts in the workspace and
// nothing of them under the home directory.

func skillsUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	matches, err := filepath.Glob(filepath.Join(root, ".claude", "skills", "skill-*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range matches {
		out = append(out, filepath.Base(m))
	}
	return out
}

func assertWorkspaceOnly(t *testing.T, home, ws string) {
	t.Helper()
	if got := skillsUnder(t, ws); !reflect.DeepEqual(got, []string{"skill-kb-a"}) {
		t.Errorf("workspace skills = %v, want [skill-kb-a]", got)
	}
	if got := skillsUnder(t, home); len(got) != 0 {
		t.Errorf("KB skills under the home directory: %v", got)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	if _, err := runSync(home, cfg, syncOptions{DryRun: true, Streams: syncStreams{Out: &out, Err: &errw}}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	for _, line := range strings.Split(out.String()+errw.String(), "\n") {
		if strings.Contains(line, "skill-kb") && (strings.Contains(line, "wrote") || strings.Contains(line, "pruned") || strings.Contains(line, "added")) {
			t.Errorf("a sync still changes the projection: %q", line)
		}
	}
}

func TestDoConnect_WorkspaceScopedProviderProjectsIntoTheWorkspaceOnly(t *testing.T) {
	srv := newLineageServer(t, "kb-a", "kb-b")
	home := t.TempDir()
	setHome(t, home)
	ws := t.TempDir()
	opts := connectOptions{Providers: []string{"claude"}, Dir: home, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"kb-a"}, Workspace: ws}
	if _, err := doConnect(opts); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	assertWorkspaceOnly(t, home, ws)
	// A second connect reads the scope and the binding back from the file.
	if _, err := doConnect(opts); err != nil {
		t.Fatalf("second doConnect: %v", err)
	}
	assertWorkspaceOnly(t, home, ws)
}

// AC-client-respects-project-26
func TestDoConnect_WorkspaceKeepsTheInstructionsMode(t *testing.T) {
	srv := newLineageServer(t, "kb-a")
	for _, mode := range []string{"new", "", "local", "tracked", "none"} {
		home, ws := t.TempDir(), t.TempDir()
		setHome(t, home)
		opts := connectOptions{Providers: []string{"claude"}, Dir: home, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"kb-a"}, Workspace: ws}
		want := clientconfig.InstructionsLocal
		if mode != "new" {
			want = mode
			if _, err := doConnect(opts); err != nil {
				t.Fatal(err)
			}
			cfg := mustLoad(t, home)
			if err := cfg.BindWorkspaceWith("claude", ws, []string{"kb-a"}, clientconfig.BindOptions{Instructions: mode}); err != nil {
				t.Fatal(err)
			}
			if err := clientconfig.Save(home, cfg); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := doConnect(opts); err != nil {
			t.Fatal(err)
		}
		if got, ok := mustLoad(t, home).StoredWorkspace("claude", ws); !ok || got.Instructions != want {
			t.Errorf("%q: stored %q (found %v), want %q", mode, got.Instructions, ok, want)
		}
	}
}

func TestDoReconnect_WorkspaceScopedProviderProjectsIntoTheWorkspaceOnly(t *testing.T) {
	srv := newLineageServer(t, "kb-a", "kb-b")
	home := t.TempDir()
	setHome(t, home)
	ws := t.TempDir()
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: home, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"kb-a", "kb-b"}}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspaceWith("claude", ws, []string{"kb-a"}, clientconfig.BindOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := runSync(home, mustLoad(t, home), syncOptions{Streams: syncStreams{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if _, err := doReconnect(reconnectOptions{Target: "all", Dir: home}); err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	assertWorkspaceOnly(t, home, ws)
}

func mustLoad(t *testing.T, dir string) *clientconfig.Config {
	t.Helper()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// The connect half must project as sync does: every projection computed from
// its configuration equals the one computed from the full file, so a field
// added to the configuration cannot drop out of it silently.
func TestConnectPullConfig_ProjectsAsTheFullConfigDoes(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	ws := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", ServerName: "cartographer", Agents: []string{"claude", "codex"},
		KnownKBs: []string{"kb-a", "kb-b"}, Clients: map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"kb-a", "kb-b"}, KBsSet: true}, "codex": {KBs: []string{"kb-b"}, KBsSet: true}}}
	if err := cfg.BindWorkspaceWith("claude", ws, []string{"kb-a"}, clientconfig.BindOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	full := mustLoad(t, home)
	providers := []string{"claude", "codex"}
	want, err := allProjections(full, providers, home)
	if err != nil {
		t.Fatal(err)
	}
	got, err := allProjections(connectPullConfig(full, connectOptions{ServerURL: full.ServerURL, Name: full.ServerName}, full.KnownKBs), providers, home)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("connect-half projections differ from sync's:\n got %+v\nwant %+v", got, want)
	}
	if len(want) < 3 {
		t.Fatalf("the guard is vacuous: %+v", want)
	}
}

// A connect after a sync leaves a derived repository that is held for consent
// as sync does: its files stay, nothing is pruned or updated (#2845).
func TestDoConnect_KeepsTheFilesOfAHeldDerivedRepository(t *testing.T) {
	e, repo := workspaceLineageEnv(t)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if !repoSkill(repo, "client-kb") {
		t.Fatal("the accepted repository received nothing")
	}
	if err := clientconfig.SaveConsent(e.dir, nil); err != nil {
		t.Fatal(err)
	}
	// The consent went: the next sync records the repository as pending.
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: e.dir, ServerURL: e.srv.URL + "/mcp", Name: "cartographer", KBs: []string{"client-kb"}}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if !repoSkill(repo, "client-kb") || !repoSkill(repo, "core-kb") {
		t.Error("connect pruned the files of a held derived repository")
	}
}

// An explicit workspace that is gone costs only its provider, as in sync.
func TestDoConnect_AGoneWorkspaceDoesNotFailTheOtherProviders(t *testing.T) {
	srv := newLineageServer(t, "kb-a")
	home := t.TempDir()
	setHome(t, home)
	ws := filepath.Join(t.TempDir(), "gone")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	base := connectOptions{Dir: home, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"kb-a"}}
	first := base
	first.Providers, first.Workspace = []string{"codex"}, ws
	if _, err := doConnect(first); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}
	second := base
	second.Providers = []string{"claude", "codex"}
	res, err := doConnect(second)
	if err != nil {
		t.Fatalf("a gone workspace failed the whole connect: %v", err)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "codex") {
		t.Errorf("no warning names the provider: %v", res.Warnings)
	}
}

// #2858: the machine-wide note is printed only when a provider the command
// touches projects machine-wide.
func TestDoConnect_MachineWideNoteOnlyForMachineWideProviders(t *testing.T) {
	srv := newLineageServer(t, "kb-a", "kb-b")
	home := t.TempDir()
	setHome(t, home)
	const note = "readable from every directory on this machine"
	run := func(providers []string) string {
		var out bytes.Buffer
		opts := connectOptions{Providers: providers, Dir: home, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"kb-a", "kb-b"}, Out: &out}
		if _, err := doConnect(opts); err != nil {
			t.Fatalf("doConnect: %v", err)
		}
		return out.String()
	}
	if got := run([]string{"claude"}); !strings.Contains(got, note) {
		t.Errorf("machine-wide connect lacks the note:\n%s", got)
	}
	cfg := mustLoad(t, home)
	if err := cfg.BindWorkspaceWith("claude", t.TempDir(), []string{"kb-a"}, clientconfig.BindOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	if got := run([]string{"claude"}); strings.Contains(got, note) {
		t.Errorf("workspace-scoped connect prints the note:\n%s", got)
	}
}
