package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// D-new-bootstrap-sync-scope: `sync --if-older-than` is the session-start
// script's freshness gate. These tests drive cmdSync as the script does.

func syncStampHome(t *testing.T, serverURL string) string {
	t.Helper()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: serverURL, ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"claude"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A fresh stamp ends the run before the client lock and any network call: the
// lock is held by someone else and the server does not exist.
func TestSyncIfOlderThan_FreshStampTakesNoLockNoNetwork(t *testing.T) {
	dir := syncStampHome(t, "http://127.0.0.1:1/mcp")
	stamp := syncStampPath(dir, []string{"claude"})
	touchSyncStamp(dir, stamp, version)
	release, err := provisioning.LockClientState(dir, provisioning.DefaultClientLockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	done := make(chan int, 1)
	go func() { done <- cmdSync([]string{"--client", "claude", "--if-older-than", "10m"}) }()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("fresh stamp: exit %d, want 0", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a fresh stamp still waited for the client lock")
	}
}

// A stale stamp runs the sync; a failed sync leaves the stamp as it was, a
// successful one moves it.
func TestSyncIfOlderThan_StaleRunsAndOnlySuccessStamps(t *testing.T) {
	dir := syncStampHome(t, "http://127.0.0.1:1/mcp")
	stamp := syncStampPath(dir, []string{"claude"})
	touchSyncStamp(dir, stamp, version)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatal(err)
	}
	if code := cmdSync([]string{"--client", "claude", "--if-older-than", "10m"}); code == 0 {
		t.Fatal("sync against a dead server succeeded")
	}
	if info, err := os.Stat(stamp); err != nil || time.Since(info.ModTime()) < 30*time.Minute {
		t.Fatalf("a failed sync moved the stamp (%v, %v)", info, err)
	}

	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = srv.URL + "/mcp"
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if code := cmdSync([]string{"--client", "claude", "--if-older-than", "10m"}); code != 0 {
		t.Fatalf("sync = %d", code)
	}
	if !syncStampFresh(stamp, 10*time.Minute, version) {
		t.Error("a successful sync did not stamp")
	}
}

// AC-client-rc-fixes-1: a lockfile entry out of its place gives one warning on
// sync and on sync --dry-run, although the sync rewrites the lockfile.
func TestSync_DroppedLockEntryWarnsOnce(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	for _, args := range [][]string{{"--dry-run"}, nil} {
		dir := syncStampHome(t, srv.URL+"/mcp")
		lock := `{"providers":{"claude":{"provider":"claude","managed":[{"kind":"skill","name":"x","path":"notes/todo.txt"}]}}}`
		if err := os.WriteFile(lockFilePath(dir), []byte(lock), 0o644); err != nil {
			t.Fatal(err)
		}
		var code int
		stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync(args) }) })
		if code != 0 || strings.Count(stderr, "warning: lockfile entry skill/x of claude ignored") != 1 {
			t.Errorf("sync %v = %d:\n%s", args, code, stderr)
		}
	}
}

// AC-second-round-fixes-1: a dry run writes nothing, and its warning about the
// single-server form names the file once.
func TestSync_DryRunNamesTheSingleServerFileOnce(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	old := "server:\n  url: " + srv.URL + "/mcp\n  name: wiki\n  token: ${TOKEN}\nagents: [claude]\n"
	if err := os.WriteFile(clientconfig.Path(dir), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	var code int
	stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync([]string{"--dry-run"}) }) })
	want := "warning: " + clientconfig.Path(dir) + ": " + clientconfig.SingleServerFormWarning + "\n"
	if code != 0 || strings.Count(stderr, want) != 1 {
		t.Fatalf("dry run = %d:\n%s", code, stderr)
	}
}

// AC-client-rc-fixes-2: a client file in a folder with no write permission does
// not stop the sync, which warns once.
func TestSync_UnwritableClientFileWarnsOnce(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the test cannot write")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir, locked := t.TempDir(), t.TempDir()
	setHome(t, dir)
	old := "server:\n  url: " + srv.URL + "/mcp\n  name: wiki\n  token: ${TOKEN}\nagents: [claude]\n"
	target := filepath.Join(locked, "client.yaml")
	if err := os.WriteFile(target, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, clientconfig.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	var code int
	stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	if code != 0 || strings.Count(stderr, "cannot be rewritten") != 1 || strings.Contains(stderr, "Error:") {
		t.Fatalf("sync = %d:\n%s", code, stderr)
	}
	// AC-second-round-fixes-1: the warning with the cause is the only one.
	if strings.Contains(stderr, "single-server form") {
		t.Errorf("a rewrite is promised beside the failure:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude.json")); err != nil {
		t.Errorf("nothing was installed: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != old {
		t.Errorf("the file changed: %q %v", data, err)
	}
	if left, err := os.ReadDir(locked); err != nil || len(left) != 1 {
		t.Errorf("a backup or temporary file was left: %v %v", left, err)
	}

	// A command that has a new setting to keep fails and names the cause.
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = "https://other.example.com/mcp"
	if err := saveKeepingForm(io.Discard, dir, cfg, nil); err == nil {
		t.Error("a change that was not written was reported as done")
	}
}

// A client baked into the script that is not connected here must not turn the
// sync into a silent error: it falls back to every connected provider.
func TestSyncIfOlderThan_NotConnectedClientFallsBackToPlainSync(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := syncStampHome(t, srv.URL+"/mcp")
	if code := cmdSync([]string{"--client", "codex"}); code != 2 {
		t.Fatalf("without the gate a not-connected client stays an error, got %d", code)
	}
	if code := cmdSync([]string{"--client", "codex", "--if-older-than", "10m"}); code != 0 {
		t.Fatalf("gated sync of a not-connected client = %d, want 0", code)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude.json")); err != nil {
		t.Errorf("the connected provider was not synced: %v", err)
	}
}

func TestSyncStampPath_RejectsOddNames(t *testing.T) {
	if p := syncStampPath("/d", []string{"../x"}); p != "" {
		t.Errorf("odd name gave %q", p)
	}
	if a, b := syncStampPath("/d", []string{"b", "a"}), syncStampPath("/d", []string{"a", "b"}); a != b || a == "" {
		t.Errorf("order matters: %q %q", a, b)
	}
}

// A stamp of another binary version is stale, so a brew upgrade's repair runs.
func TestSyncStamp_OtherVersionIsStale(t *testing.T) {
	dir := t.TempDir()
	stamp := syncStampPath(dir, []string{"claude"})
	touchSyncStamp(dir, stamp, "1.0.0")
	if !syncStampFresh(stamp, time.Minute, "1.0.0") || syncStampFresh(stamp, time.Minute, "1.0.1") {
		t.Error("the stamp must be fresh for its own version only")
	}
}

// A run that syncs nothing does not stamp.
func TestSyncIfOlderThan_NoAgentConnectedWritesNoStamp(t *testing.T) {
	dir := t.TempDir()
	setHome(t, dir)
	if err := clientconfig.Save(dir, &clientconfig.Config{ServerURL: "http://127.0.0.1:1/mcp", ServerName: "wiki"}); err != nil {
		t.Fatal(err)
	}
	if code := cmdSync([]string{"--if-older-than", "10m"}); code != 0 {
		t.Fatalf("sync = %d", code)
	}
	if _, err := os.Stat(syncStampPath(dir, nil)); err == nil {
		t.Error("a run that synced nothing wrote the stamp")
	}
}

// Sessions started together all pass the check before the lock: the one that
// syncs stamps before releasing it, the others find it fresh and do not sync.
func TestSyncIfOlderThan_ConcurrentRunsSyncOnce(t *testing.T) {
	var pulls atomic.Int32
	inner := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer inner.Close()
	counter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/health") {
			pulls.Add(1)
		}
		http.Redirect(w, r, inner.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer counter.Close()
	dir := syncStampHome(t, inner.URL+"/mcp")
	cfg, _ := clientconfig.Load(dir)
	cfg.ServerURL = counter.URL + "/mcp"
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// One full sync's probes are the baseline.
	if code := cmdSync([]string{"--client", "claude"}); code != 0 {
		t.Fatalf("baseline sync = %d", code)
	}
	perSync := pulls.Swap(0)
	if perSync == 0 {
		t.Fatal("the counting server saw no probe")
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmdSync([]string{"--client", "claude", "--if-older-than", "10m"})
		}()
	}
	wg.Wait()
	if got := pulls.Load(); got != perSync {
		t.Errorf("health probes = %d, want %d (one full sync)", got, perSync)
	}
}

// A run limited by --client keeps the KBs it did not reconcile for the other
// providers: their later syncs remove stale entries by known_kbs.
func TestSyncClientRun_KeepsPreviousKnownKBs(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"claude", "codex"}, KnownKBs: []string{"alpha", "beta"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if code := cmdSync([]string{"--client", "claude"}); code != 0 {
		t.Fatalf("scoped sync = %d", code)
	}
	got, err := clientconfig.Load(dir)
	if err != nil || strings.Join(got.KnownKBs, ",") != "alpha,beta" {
		t.Fatalf("scoped sync known_kbs = %v, err=%v; want alpha,beta", got.KnownKBs, err)
	}
	if code := cmdSync(nil); code != 0 {
		t.Fatalf("full sync = %d", code)
	}
	got, _ = clientconfig.Load(dir)
	if strings.Join(got.KnownKBs, ",") != "alpha" {
		t.Errorf("a full sync must reconcile known_kbs, got %v", got.KnownKBs)
	}
}

// runSync releases the client lock early, before its reports: the stamp must be
// written by then, or a session queued on the lock would run a second sync. The
// usage scan runs right after that release.
func TestSyncIfOlderThan_StampIsWrittenBeforeTheLockIsReleased(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := syncStampHome(t, srv.URL+"/mcp")
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.UsageScan = true
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	stamp := syncStampPath(dir, []string{"claude"})
	scans, stampedAtRelease, lockFree := 0, false, false
	orig := scanUsage
	scanUsage = func(lf provisioning.LockFile, base string, w time.Duration, all bool) (map[string]provisioning.ArtifactUsage, error) {
		scans++
		stampedAtRelease = syncStampFresh(stamp, 10*time.Minute, version)
		if release, err := provisioning.LockClientState(dir, 200*time.Millisecond); err == nil {
			lockFree = true
			_ = release()
		}
		return nil, nil
	}
	t.Cleanup(func() { scanUsage = orig })
	if code := cmdSync([]string{"--client", "claude", "--if-older-than", "10m"}); code != 0 {
		t.Fatalf("sync = %d", code)
	}
	if scans != 1 || !lockFree || !stampedAtRelease {
		t.Errorf("scans=%d lockFree=%v stampedAtRelease=%v: the stamp must exist once the lock is released", scans, lockFree, stampedAtRelease)
	}
}

// An approval is kept in the machine file: a client file that cannot be
// rewritten in the new form does not fail the command.
func TestWithClientConfig_UnwritableOldForm(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the test cannot write")
	}
	dir, locked := t.TempDir(), t.TempDir()
	setHome(t, dir)
	target := filepath.Join(locked, "client.yaml")
	old := "server:\n  url: https://wiki.example.com/mcp\n  name: wiki\nagents: [claude]\n"
	if err := os.WriteFile(target, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, clientconfig.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	var err error
	withStderr(t, func() {
		err = withClientConfig(dir, func(c *clientconfig.Config) error { return nil })
	})
	if err != nil {
		t.Errorf("a change of form only failed: %v", err)
	}

	// A literal token in an open symlinked file is refused, not warned about.
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(strings.Replace(old, "name: wiki\n", "name: wiki\n  token: literal-value\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var unwritable *clientconfig.UnwritableError
	if err := clientconfig.Save(dir, cfg); err == nil || errors.As(err, &unwritable) {
		t.Errorf("an open literal token must be refused, got %v", err)
	}
}

// A sync that drops a binding cannot go on as if the client file were written.
func TestSync_UnwritableClientFileWithAChangeFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the test cannot write")
	}
	_, _, dir, run := syncedFleet(t)
	providerKBs(t, dir, "s1/kb-a")
	dropServer(t, dir, "s1")
	locked := t.TempDir()
	target := filepath.Join(locked, "client.yaml")
	if err := os.Rename(clientconfig.Path(dir), target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, clientconfig.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	out, err := run()
	var unwritable *clientconfig.UnwritableError
	if !errors.As(err, &unwritable) {
		t.Fatalf("sync = %v, want the file that cannot be written:\n%s", err, out)
	}
}

// Connect saves more than once and warns once about a client file it cannot
// rewrite, with one server or with several.
func TestConnect_UnwritableClientFileWarnsOnce(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the test cannot write")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	one := "server:\n  url: " + srv.URL + "/mcp\n  name: wiki\n"
	second := multiKBServer(t, `{"status":"ok","kbs":[{"name":"beta"}]}`)
	defer second.Close()
	for name, list := range map[string]string{
		"one server":      one,
		"several servers": "servers:\n  - {name: wiki, url: \"" + srv.URL + "/mcp\"}\n  - {name: other, url: \"" + second.URL + "/mcp\"}\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir, locked := t.TempDir(), t.TempDir()
			setHome(t, dir)
			connect := func(agent string) (code int, out string) {
				var stdout string
				stderr := withStderr(t, func() {
					stdout = withStdout(t, func() {
						code = cmdConnect([]string{"--agents", agent, "--server-url", srv.URL + "/mcp", "--server-name", "wiki"})
					})
				})
				return code, stdout + stderr
			}
			if err := os.WriteFile(clientconfig.Path(dir), []byte(list), 0o644); err != nil {
				t.Fatal(err)
			}
			if code, out := connect("claude,codex"); code != 0 {
				t.Fatalf("first connect = %d:\n%s", code, out)
			}
			// The same settings without the comments: a change of form only.
			data, err := os.ReadFile(clientconfig.Path(dir))
			if err != nil {
				t.Fatal(err)
			}
			var bare []string
			for _, l := range strings.Split(string(data), "\n") {
				if !strings.HasPrefix(strings.TrimSpace(l), "#") {
					bare = append(bare, l)
				}
			}
			target := filepath.Join(locked, "client.yaml")
			if err := os.WriteFile(target, []byte(strings.Join(bare, "\n")), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(clientconfig.Path(dir)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, clientconfig.Path(dir)); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(locked, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
			if code, out := connect("codex"); code != 0 || strings.Count(out, "cannot be rewritten") != 1 {
				t.Errorf("connect = %d:\n%s", code, out)
			}
			var code int
			var stdout string
			stderr := withStderr(t, func() {
				stdout = withStdout(t, func() { code = cmdReconnect([]string{"--agents", "codex"}) })
			})
			if out := stdout + stderr; code != 0 || strings.Count(out, "cannot be rewritten") != 1 {
				t.Errorf("reconnect = %d:\n%s", code, out)
			}
		})
	}
}

// A sync with no connected agent and a reconnect rewrite the lockfile too: the
// ignored entry is reported before that (#3037).
func TestDroppedLockEntryReportedBeforeOtherRewrites(t *testing.T) {
	const want = "warning: lockfile entry skill/x of claude ignored"
	const entry = `{"kind":"skill","name":"x","path":"notes/todo.txt"}`
	write := func(dir, lock string) {
		t.Helper()
		if err := os.WriteFile(lockFilePath(dir), []byte(lock), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dir := t.TempDir()
	setHome(t, dir)
	if err := os.WriteFile(clientconfig.Path(dir), []byte("agents: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The unknown provider's section makes the sync rewrite the lockfile.
	write(dir, `{"providers":{"claude":{"provider":"claude","managed":[`+entry+`]},"gone":{"provider":"gone"}}}`)
	stderr := withStderr(t, func() { withStdout(t, func() { cmdSync(nil) }) })
	if strings.Count(stderr, want) != 1 {
		t.Errorf("sync with no agent:\n%s", stderr)
	}

	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	for _, dry := range []bool{true, false} {
		dir := syncStampHome(t, srv.URL+"/mcp")
		write(dir, `{"providers":{"claude":{"provider":"claude","managed":[`+entry+`]}}}`)
		var err error
		stderr := withStderr(t, func() {
			withStdout(t, func() {
				_, err = doReconnect(reconnectOptions{AgentsCSV: "claude", Dir: dir, DryRun: dry})
			})
		})
		// A dry run reports through the connect half, on its own output.
		if err != nil || (!dry && strings.Count(stderr, want) != 1) || strings.Count(stderr, want) > 1 {
			t.Errorf("reconnect dry=%v: %v\n%s", dry, err, stderr)
		}
	}
}

// A plain disconnect saves the client file twice and warns once (#3038).
func TestDisconnect_UnwritableClientFileWarnsOnce(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the test cannot write")
	}
	dir, locked := t.TempDir(), t.TempDir()
	setHome(t, dir)
	target := filepath.Join(locked, "client.yaml")
	// Two saves: the one that drops the unknown client and the final one.
	old := "server:\n  url: https://example.com/mcp\n  name: wiki\n  token: ${TOKEN}\nagents: [claude, gone]\n"
	if err := os.WriteFile(target, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, clientconfig.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	var err error
	stderr := withStderr(t, func() {
		withStdout(t, func() {
			_, err = doDisconnectLocked(disconnectOptions{Providers: []string{"claude"}, Dir: dir, KeepToken: true, KeepTray: true})
		})
	})
	if n := strings.Count(stderr, "cannot be rewritten"); err != nil || n != 1 {
		t.Errorf("warnings = %d, %v:\n%s", n, err, stderr)
	}
}

// #3065: the warning on a literal token others can read names the file first,
// and the path is otherwise only in the command.
func TestSync_LiteralTokenWarningNamesTheFileOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX permissions")
	}
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	body := "servers:\n  - url: " + srv.URL + "/mcp\n    name: wiki\n    token: literal-token\n"
	if err := os.WriteFile(clientconfig.Path(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(clientconfig.Path(dir), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr := withStderr(t, func() { withStdout(t, func() { cmdSync([]string{"--dry-run"}) }) })
	path := clientconfig.Path(dir)
	want := "warning: " + path + ": holds a literal token and is readable by other users: run `chmod 600 " + path + "`\n"
	if !strings.Contains(stderr, want) {
		t.Errorf("want %q in:\n%s", want, stderr)
	}
}
