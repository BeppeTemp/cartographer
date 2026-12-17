package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func newPositionalFlagSet() (*flag.FlagSet, *string, *bool) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	kb := fs.String("kb", "", "")
	dry := fs.Bool("dry-run", false, "")
	return fs, kb, dry
}

// #1266: the positional is honoured wherever it stands among the flags.
func TestParseFlagsAnywhere_Shapes(t *testing.T) {
	for name, tc := range map[string]struct {
		args    []string
		pos     []string
		kb      string
		dry     bool
		bindOne string
		code    int
	}{
		"leading":       {args: []string{"claude", "--kb", "all", "--dry-run"}, pos: []string{"claude"}, kb: "all", dry: true, bindOne: "claude"},
		"trailing":      {args: []string{"--kb", "all", "--dry-run", "claude"}, pos: []string{"claude"}, kb: "all", dry: true, bindOne: "claude"},
		"between":       {args: []string{"--kb", "all", "claude", "--dry-run"}, pos: []string{"claude"}, kb: "all", dry: true, bindOne: "claude"},
		"none":          {args: []string{"--kb", "x"}, kb: "x"},
		"two":           {args: []string{"claude", "--kb", "all", "codex"}, pos: []string{"claude", "codex"}, kb: "all", bindOne: "claude", code: 2},
		"word after --": {args: []string{"--", "claude", "--kb", "x"}, pos: []string{"claude", "--kb", "x"}, bindOne: "claude", code: 2},
		"after --":      {args: []string{"--kb", "all", "--", "claude"}, pos: []string{"claude"}, kb: "all", bindOne: "claude"},
	} {
		t.Run(name, func(t *testing.T) {
			fs, kb, dry := newPositionalFlagSet()
			pos := parseFlagsAnywhere(fs, tc.args)
			if !reflect.DeepEqual(pos, tc.pos) {
				t.Fatalf("positionals = %v, want %v", pos, tc.pos)
			}
			if *kb != tc.kb || *dry != tc.dry {
				t.Errorf("flags kb=%q dry=%v, want kb=%q dry=%v", *kb, *dry, tc.kb, tc.dry)
			}
			var target string
			code := bindPositionals("t", pos, &target)
			if code != tc.code || target != tc.bindOne {
				t.Errorf("bind = (%d, %q), want (%d, %q)", code, target, tc.code, tc.bindOne)
			}
		})
	}
}

// #1266: two positionals are a usage error for the subcommands that took one.
func TestSubcommands_ExtraPositionalIsUsageError(t *testing.T) {
	setHome(t, t.TempDir())
	for name, run := range map[string]func() int{
		"connect":    func() int { return cmdConnect([]string{"claude", "--no-input", "--dry-run", "codex"}) },
		"disconnect": func() int { return cmdDisconnect([]string{"--dry-run", "claude", "codex"}) },
		"reconnect":  func() int { return cmdReconnect([]string{"claude", "--dry-run", "codex"}) },
		"kb repair":  func() int { return cmdKBRepair([]string{"kb-a", "--apply", "kb-b"}) },
		"service":    func() int { return cmdServiceStart([]string{"extra"}) },
	} {
		if code := run(); code != 2 {
			t.Errorf("%s with an extra positional exited %d, want 2", name, code)
		}
	}
}

// #1502: `sync claude --dry-run` used to ignore everything from `claude` on and
// run a real sync of every provider; a positional is now a usage error naming
// it, in the three commands that take flags only.
func TestSync_PositionalIsUsageErrorNamingIt(t *testing.T) {
	setHome(t, t.TempDir())
	for name, run := range map[string]func() int{
		"sync":           func() int { return cmdSync([]string{"claude", "--dry-run"}) },
		"sync no-heal":   func() int { return cmdSync([]string{"claude", "--no-heal"}) },
		"upgrade-repair": func() int { return cmdUpgradeRepair([]string{"claude"}) },
		"import":         func() int { return cmdImport([]string{"claude", "--source", "x", "--kb", "y"}) },
	} {
		var code int
		stderr := withStderr(t, func() { code = run() })
		if code != 2 || !strings.Contains(stderr, `"claude"`) {
			t.Errorf("%s: exit %d, stderr %q; want 2 naming claude", name, code, stderr)
		}
	}
}

// #1267: a codex block that lacks a name's table is not announced as removing it.
func TestRemoveMCPEntries_CodexListsOnlyEntriesPresent(t *testing.T) {
	dir := t.TempDir()
	scfg := &configurator.ServerConfig{Name: "wiki", URL: "http://localhost:8080/mcp"}
	r, err := configurator.Emit(scfg, configurator.ProviderCodex)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, ".codex", "config.toml")
	before, _ := os.ReadFile(cfgPath)

	names, removed, err := removeMCPEntries("wiki", []string{"kb-a", "kb-b"}, []string{"codex"}, dir, nil, false, "", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := names["codex"]; !reflect.DeepEqual(got, []string{"wiki"}) {
		t.Errorf("dry run listed %v, want only the entry that exists: [wiki]", got)
	}
	if !removed["codex"] {
		t.Error("the block exists, so the provider still counts as having something removed")
	}
	if after, _ := os.ReadFile(cfgPath); string(after) != string(before) {
		t.Error("a dry run changed the codex config")
	}

	// Nothing of ours at all: no removal line, whatever KBs are known.
	empty := t.TempDir()
	names, _, err = removeMCPEntries("wiki", []string{"kb-a"}, []string{"codex"}, empty, nil, false, "", true, nil)
	if err != nil || len(names["codex"]) != 0 {
		t.Errorf("empty home: names=%v err=%v", names, err)
	}
}

// #1267 and #1268: connect codex, sync, then a dry run lists neither a removal
// of an entry that is not there nor a rewrite that would change nothing; the
// first dry run after a fresh connect lists the files the real run writes.
func TestSyncDryRun_IsTheCompletePlanAndNamesNoPhantomRemoval(t *testing.T) {
	setHome(t, t.TempDir())
	srv := prefixAwareMCPServer(t, map[string]string{"one": "", "two": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"codex"}, KnownKBs: []string{"one", "two"},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	derived, _ := clientconfig.DerivedPath()

	fresh := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run: %v", err)
		}
	})
	if !strings.Contains(fresh, "would write "+derived) {
		t.Errorf("a fresh dry run must name the derived file %s:\n%s", derived, fresh)
	}
	if _, err := os.Stat(derived); !os.IsNotExist(err) {
		t.Error("the dry run wrote the derived file")
	}

	withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatalf("sync: %v", err)
		}
	})
	if _, err := os.Stat(derived); err != nil {
		t.Fatalf("the real sync did not write the derived file: %v", err)
	}

	again := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run after sync: %v", err)
		}
	})
	for _, bad := range []string{"would remove MCP entry", "would rewrite", "would write " + derived} {
		if strings.Contains(again, bad) {
			t.Errorf("a dry run after a real sync must not say %q:\n%s", bad, again)
		}
	}
}

// #1268: the .cartographer.yaml rewrite is named when its bytes would change.
func TestSyncDryRun_NamesTheConfigRewrite(t *testing.T) {
	setHome(t, t.TempDir())
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv.Close()
	dir := t.TempDir()
	// A hand-written file the schema comments would reformat.
	if err := os.WriteFile(clientconfig.Path(dir), []byte("server_url: "+srv.URL+"/mcp\nserver_name: cartographer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents = []string{"claude"}
	out := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run: %v", err)
		}
	})
	if !strings.Contains(out, "would rewrite "+clientconfig.Path(dir)) {
		t.Errorf("dry run must name the .cartographer.yaml rewrite:\n%s", out)
	}
}

// #1502: an explicit workspace that was deleted costs only its own provider:
// claude is synced, the error names codex, and the sync ends with a partial
// failure (exit 2) instead of "(no configuration was modified)" for everyone.
func TestSync_GoneWorkspaceCostsOnlyItsProvider(t *testing.T) {
	setHome(t, t.TempDir())
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude", "codex"}, KnownKBs: []string{"one"},
	}
	ws := t.TempDir()
	if err := cfg.BindWorkspace("codex", ws, []string{"one"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetWorkspaceScope("codex", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}

	var err error
	withStdout(t, func() { _, err = runSync(dir, cfg, syncOptions{}) })
	var partial partialSyncError
	if !errors.As(err, &partial) || len(partial.Providers) != 1 || partial.Providers[0].Provider != "codex" {
		t.Fatalf("err = %v, want a partial failure naming codex", err)
	}
	if !strings.Contains(err.Error(), "codex") || !strings.Contains(err.Error(), "is gone") {
		t.Errorf("the error must name codex and the gone workspace: %v", err)
	}
	lf, rerr := provisioning.ReadLockFile(lockFilePath(dir))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(lf.ForProvider("claude").Managed) == 0 {
		t.Error("claude was not synced")
	}
}

// A bound workspace whose directory now holds another repository (its git
// remote differs from the recorded one) is refused like a missing one: nothing
// is projected into it, the other providers are synced, and the error names the
// provider. A workspace whose remote is unchanged still receives its artifacts.
func TestSync_WorkspaceWithChangedRemoteIsNotWrittenInto(t *testing.T) {
	setHome(t, t.TempDir())
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv.Close()

	gitIn := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	repo := func(remote string) string {
		d := t.TempDir()
		gitIn(d, "init", "-q")
		gitIn(d, "remote", "add", "origin", remote)
		return d
	}
	moved, kept := repo("https://example.com/org/repo-a.git"), repo("https://example.com/org/repo-b.git")

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude", "codex"}, KnownKBs: []string{"one"},
	}
	if err := cfg.SetWorkspaceScope("codex", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("codex", moved, []string{"one"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("codex", kept, []string{"one"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// The directory is replaced by a checkout of another repository.
	gitIn(moved, "remote", "set-url", "origin", "https://example.com/org/other.git")

	var err error
	withStdout(t, func() { _, err = runSync(dir, cfg, syncOptions{}) })
	var partial partialSyncError
	if !errors.As(err, &partial) || len(partial.Providers) != 1 || partial.Providers[0].Provider != "codex" {
		t.Fatalf("err = %v, want a partial failure naming codex", err)
	}
	if !strings.Contains(err.Error(), "git remote changed") {
		t.Errorf("the error must say the remote changed: %v", err)
	}
	for _, rel := range []string{".agents", "AGENTS.md", ".codex"} {
		if _, serr := os.Lstat(filepath.Join(moved, rel)); serr == nil {
			t.Errorf("%s was written into the workspace whose remote changed", rel)
		}
	}
	lf, rerr := provisioning.ReadLockFile(lockFilePath(dir))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(lf.ForProvider("claude").Managed) == 0 {
		t.Error("claude was not synced")
	}
}

// skipUnlessModeEnforced skips where chmod 000 does not stop a listing: Windows
// ignores the mode and root passes through it.
func skipUnlessModeEnforced(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the directory mode is not enforced for this user")
	}
}

// unreadableDir makes dir a directory the process may not list, restored at the end.
func unreadableDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("the directory mode is not enforced for this user")
	}
}

// unreadableWorkspaceSetup binds codex to a readable workspace, a plain
// unreadable one (#2135: git fails in it with exit 128) and an unreadable
// repository with a recorded remote (the guard of #2105), next to claude.
func unreadableWorkspaceSetup(t *testing.T) (home, good, plain, remote string) {
	t.Helper()
	home = t.TempDir()
	setHome(t, home)
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	t.Cleanup(srv.Close)
	canon := func(d string) string { // the bound path is canonical (macOS /var -> /private/var)
		c, err := filepath.EvalSymlinks(d)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	good, plain, remote = canon(t.TempDir()), canon(t.TempDir()), canon(t.TempDir())
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://example.com/org/repo.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", remote}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude", "codex"}, KnownKBs: []string{"one"},
	}
	if err := cfg.SetWorkspaceScope("codex", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{good, plain, remote} {
		if err := cfg.BindWorkspace("codex", w, []string{"one"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	unreadableDir(t, plain)
	unreadableDir(t, remote)
	return home, good, plain, remote
}

// #2135: a bound workspace the process may not list is skipped with a warning
// that names it and carries the access hint; the readable workspace and the
// other provider still sync, and the exit code is 3 (partial, as D2118).
func TestSync_UnreadableWorkspaceIsSkippedAndExits3(t *testing.T) {
	skipUnlessModeEnforced(t)
	home, good, plain, remote := unreadableWorkspaceSetup(t)

	var code int
	stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	if code != 3 {
		t.Fatalf("exit = %d, want 3; stderr:\n%s", code, stderr)
	}
	for _, w := range []string{plain, remote} {
		if !strings.Contains(stderr, "workspace "+w+": codex projection skipped") {
			t.Errorf("no warning naming %s:\n%s", w, stderr)
		}
	}
	if !strings.Contains(stderr, clientconfig.GrantAccessHint) || !strings.Contains(stderr, "sync skipped unreadable workspaces") {
		t.Errorf("hint or exit line missing:\n%s", stderr)
	}
	lf, err := provisioning.ReadLockFile(lockFilePath(home))
	if err != nil {
		t.Fatal(err)
	}
	if len(lf.ForProvider("claude").Managed) == 0 {
		t.Error("claude was not synced")
	}
	if len(lf.ForProjection(provisioning.Projection{Provider: "codex", Workspace: good}).Managed) == 0 {
		t.Error("the readable workspace was not synced")
	}
}

// A skipped workspace keeps what it had: it is declared, so the orphan prune
// leaves its lock entry alone.
func TestSync_UnreadableWorkspaceKeepsItsLockEntry(t *testing.T) {
	skipUnlessModeEnforced(t)
	home, _, plain, _ := unreadableWorkspaceSetup(t)
	key := provisioning.Projection{Provider: "codex", Workspace: plain}
	lf, err := provisioning.ReadLockFile(lockFilePath(home))
	if err != nil {
		t.Fatal(err)
	}
	lf.SetProjection(key, provisioning.Lock{Managed: []provisioning.ManagedFile{{Path: "AGENTS.md", Kind: "instructions"}}, BaseDir: plain})
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	withStderr(t, func() { withStdout(t, func() { cmdSync(nil) }) })
	lf, err = provisioning.ReadLockFile(lockFilePath(home))
	if err != nil {
		t.Fatal(err)
	}
	if len(lf.ForProjection(key).Managed) != 1 {
		t.Errorf("the skipped workspace lost its lock entry: %+v", lf.ForProjection(key))
	}
}

// A dry run warns and exits 0, as for a refused write (D2118).
func TestSync_UnreadableWorkspaceDryRunExits0(t *testing.T) {
	skipUnlessModeEnforced(t)
	unreadableWorkspaceSetup(t)
	var code int
	stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync([]string{"--dry-run"}) }) })
	if code != 0 || !strings.Contains(stderr, "projection skipped") {
		t.Errorf("dry run = %d, stderr:\n%s", code, stderr)
	}
}

// When the sync ends partial (exit 2), the skipped workspaces are still named.
func TestSync_UnreadableWorkspaceNamedWhenTheRunFails(t *testing.T) {
	skipUnlessModeEnforced(t)
	home, _, plain, _ := unreadableWorkspaceSetup(t)
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	// claude is bound to a workspace that is gone: its provider fails, the run is partial.
	gone := t.TempDir()
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", gone, []string{"one"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	var code int
	stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	if code != 2 {
		t.Fatalf("exit = %d, want 2; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "sync skipped unreadable workspaces: ") || !strings.Contains(stderr, plain) {
		t.Errorf("stderr does not name the skipped workspace:\n%s", stderr)
	}
}

// #2216: `status` says an unreadable workspace has no access, never "moved",
// and carries the typed field the tray reads.
func TestStatus_UnreadableWorkspaceIsNoAccessNotMoved(t *testing.T) {
	skipUnlessModeEnforced(t)
	home, _, plain, remote := unreadableWorkspaceSetup(t)
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, w := range workspaceStatuses(cfg, "codex", home) {
		if w.Path == plain || w.Path == remote {
			seen[w.Path] = true
			if w.State != "no access" || !strings.Contains(w.Detail, clientconfig.GrantAccessHint) {
				t.Errorf("%s: state %q detail %q, want no access with the hint", w.Path, w.State, w.Detail)
			}
		}
	}
	if len(seen) != 2 {
		t.Fatalf("both unreadable workspaces must be reported, got %v", seen)
	}
	stubBareStatus(t, &client.Health{Version: "v1.0.0"}, nil, contract.Manifest{Revision: "rev1"})
	snap := snapshotForConfig(home, cfg, true)
	for _, p := range snap.Providers {
		if p.Name == "codex" && (p.State != "drift" || len(p.NoAccess) != 2) {
			t.Errorf("codex: state %q no_access %v, want drift with both workspaces", p.State, p.NoAccess)
		}
		if p.Name == "claude" && len(p.NoAccess) != 0 {
			t.Errorf("claude has no_access %v", p.NoAccess)
		}
	}
	var b strings.Builder
	old := os.Stdout
	r, wp, _ := os.Pipe()
	os.Stdout = wp
	printWorkspaceLines(workspaceStatuses(cfg, "codex", home))
	wp.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	b.Write(out)
	if strings.Contains(b.String(), "[moved]") || !strings.Contains(b.String(), "[no access]") {
		t.Errorf("status lines:\n%s", b.String())
	}
}

// #2873: a workspace the probe reported unreadable is skipped by every later
// step of the run. The instructions-size measurement read its managed file
// with no time bound, so a read that never answers held sync, and the client
// lock, for good. The measurement here stands for that read: it blocks on a
// path under the skipped directory, and sync must return without calling it.
func TestSync_UnreadableWorkspaceIsNotReadAfterTheProbe(t *testing.T) {
	skipUnlessModeEnforced(t)
	home, _, plain, _ := unreadableWorkspaceSetup(t)
	key := provisioning.Projection{Provider: "codex", Workspace: plain}
	lf, err := provisioning.ReadLockFile(lockFilePath(home))
	if err != nil {
		t.Fatal(err)
	}
	lf.SetProjection(key, provisioning.Lock{Managed: []provisioning.ManagedFile{{Path: "AGENTS.md", Kind: "instructions"}}, BaseDir: plain})
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	var mu sync.Mutex
	var read []string
	prev := measureInstructionsFn
	measureInstructionsFn = func(path string) provisioning.InstructionsBlockSize {
		mu.Lock()
		read = append(read, path)
		mu.Unlock()
		if strings.HasPrefix(path, plain) {
			<-hang
		}
		return prev(path)
	}
	t.Cleanup(func() { measureInstructionsFn = prev })

	done := make(chan int, 1)
	go func() {
		withStderr(t, func() { withStdout(t, func() { done <- cmdSync(nil) }) })
	}()
	select {
	case code := <-done:
		if code != 3 {
			t.Errorf("exit = %d, want 3", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("sync did not return: it read under the skipped workspace")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range read {
		if strings.HasPrefix(p, plain) {
			t.Errorf("read %s under the skipped workspace", p)
		}
	}
	// The client lock is free again.
	unlock, err := lockClient(home)
	if err != nil {
		t.Fatalf("the client lock is still held: %v", err)
	}
	unlock()
}

// snapshotInstructionsBlocks leaves out the projections whose workspace is a
// skipped directory or under it, and nothing else: a linked worktree is a
// sibling directory with its own projection, still measured.
func TestInstructionsBlocks_SkipsUnreadableWorkspaces(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	ws, wt := filepath.Join(root, "ws"), filepath.Join(root, "ws-wt")
	lf := provisioning.LockFile{}
	for _, w := range []string{ws, filepath.Join(ws, "sub"), wt} {
		lf.SetProjection(provisioning.Projection{Provider: "codex", Workspace: w}, provisioning.Lock{BaseDir: w, Managed: []provisioning.ManagedFile{{Path: "AGENTS.md", Kind: "instructions"}}})
	}
	var read []string
	prev := measureInstructionsFn
	measureInstructionsFn = func(path string) provisioning.InstructionsBlockSize {
		read = append(read, path)
		return provisioning.InstructionsBlockSize{}
	}
	t.Cleanup(func() { measureInstructionsFn = prev })
	snapshotInstructionsBlocks(lf, "codex", home, map[string]bool{ws: true})
	if want := []string{filepath.Join(wt, "AGENTS.md")}; !slices.Equal(read, want) {
		t.Errorf("read %v, want %v", read, want)
	}
}
