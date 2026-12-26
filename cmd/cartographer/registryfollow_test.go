package main

import (
	"context"
	"crypto/ed25519"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

type followFixture struct {
	*liveFixture
	cfg      *config.Config
	root     string // the allowed prefix: the bare remotes
	work     string // another clone of the registry KB
	regKB    *kb.KB
	skipped  *mcpserver.SkippedKBs
	follower *registryFollower
	clock    time.Time
}

// newRegistryOnDisk publishes the registry KB kb-a on a bare remote, clones it
// under data and returns a second clone to push entries from.
func newRegistryOnDisk(t *testing.T) (cfg *config.Config, root, dest, work string) {
	t.Helper()
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	root = t.TempDir()
	remote := filepath.Join(root, "kb-a.git")
	registryGit(t, "init", "--bare", "-b", "main", remote)
	cfg = config.Default()
	cfg.Data = t.TempDir()
	cfg.Registry.KB = "kb-a"
	cfg.Registry.Remotes = []string{root}
	cfg.Registry.Interval = 20 * time.Millisecond
	dest, _, _, err := cloneRegistryKB(config.KBSpec{Name: "kb-a", Remote: remote}, "kb-a", cfg)
	if err != nil {
		t.Fatal(err)
	}
	work = filepath.Join(t.TempDir(), "work")
	registryGit(t, "clone", remote, work)
	return cfg, root, dest, work
}

func newFollowFixture(t *testing.T) *followFixture {
	t.Helper()
	live := newLiveFixture(t)
	cfg, root, dest, work := newRegistryOnDisk(t)
	f := &followFixture{liveFixture: live, cfg: cfg, root: root, work: work, skipped: mcpserver.NewSkippedKBs(), clock: time.Unix(1000, 0)}
	f.lm.cfg = cfg
	f.lm.multi.SetSkippedKBs(f.skipped)
	f.regKB = f.startMount(t, "kb-a", dest, true)
	return f
}

// start builds the follower as serveHTTP does, with a clock the test moves.
func (f *followFixture) start(t *testing.T) {
	t.Helper()
	got, err := newRegistryFollower(context.Background(), f.cfg, f.lm, f.skipped)
	if err != nil {
		t.Fatal(err)
	}
	got.now = func() time.Time { return f.clock }
	f.follower = got
}

// remote makes an empty bare repository under the allowed prefix.
func (f *followFixture) remote(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(f.root, name+".git")
	registryGit(t, "init", "--bare", "-b", "main", dir)
	return dir
}

// push commits the entry of name from the other clone; no lines deletes it.
func pushEntry(t *testing.T, work, name string, lines ...string) {
	t.Helper()
	registryGit(t, "-C", work, "-c", "user.name=User", "-c", "user.email=user@example.com", "pull", "--rebase")
	page := filepath.Join(work, "data", "kbs", name+".md")
	if len(lines) == 0 {
		if err := os.Remove(page); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
			t.Fatal(err)
		}
		text := "---\ntype: kb-entry\ntitle: " + name + "\n" + strings.Join(lines, "\n") + "\n---\n\n# " + name + "\n"
		if err := os.WriteFile(page, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	registryGit(t, "-C", work, "add", "-A")
	registryGit(t, "-C", work, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "-m", "entry")
	registryGit(t, "-C", work, "push", "origin", "HEAD")
}

func (f *followFixture) entry(t *testing.T, name string, lines ...string) {
	t.Helper()
	pushEntry(t, f.work, name, lines...)
	f.follower.pass()
}

func (f *followFixture) mounted(name string) bool {
	_, ok := f.lm.kbByName(name)
	return ok
}

func (f *followFixture) reason(name string) string {
	row, _ := f.skipped.Lookup(name)
	return row.Reason
}

func (f *followFixture) codes(name string) []string {
	var out []string
	for _, fd := range f.follower.findings[name] {
		out = append(out, fd.Code)
	}
	return out
}

func remoteLine(remote string) string { return "remote: " + filepath.ToSlash(remote) }

// discovered puts a clone of a new KB under data, as discovery would mount it,
// with no registry mark.
func (f *followFixture) discovered(t *testing.T, name string) (remote, dir string) {
	t.Helper()
	remote = f.remote(t, name)
	dir, _, _, err := cloneRegistryKB(config.KBSpec{Name: name, Remote: remote}, name, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	registryGit(t, "-C", dir, "config", "--unset", registryMarkKey)
	return remote, dir
}

func (f *followFixture) mountAt(t *testing.T, name, dir string) {
	t.Helper()
	if err := f.lm.Mount(kbMount{Path: dir, Name: name}); err != nil {
		t.Fatal(err)
	}
}

// AC-kb-registry-19, AC-kb-registry-20, AC-kb-registry-21
func TestReconcileMountsActiveEntry(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	remote := f.remote(t, "kb-p1")
	f.entry(t, "kb-p1", remoteLine(remote))
	if !f.mounted("kb-p1") {
		t.Fatalf("not mounted: %q", f.reason("kb-p1"))
	}
	assertRegistryMark(t, filepath.Join(f.cfg.Data, "kb-p1"))
	head := registryGit(t, "-C", remote, "rev-parse", "main")

	for _, lifecycle := range []string{"archived", "revoked"} { // AC-kb-registry-20
		f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: "+lifecycle)
		if f.mounted("kb-p1") || f.reason("kb-p1") != lifecycle+" by its registry entry" {
			t.Fatalf("%s: mounted %v, reason %q", lifecycle, f.mounted("kb-p1"), f.reason("kb-p1"))
		}
		if !isKBDir(filepath.Join(f.cfg.Data, "kb-p1")) {
			t.Fatal("the clone is gone")
		}
	}
	// AC-kb-registry-21
	f.entry(t, "kb-p1", remoteLine(remote))
	if !f.mounted("kb-p1") || f.reason("kb-p1") != "" {
		t.Fatalf("not mounted again: %q", f.reason("kb-p1"))
	}
	if got := registryGit(t, "-C", remote, "rev-parse", "main"); got != head {
		t.Errorf("a second scaffold was pushed")
	}
}

// AC-kb-registry-22, AC-kb-registry-23
func TestReconcileDeletedAndInvalidEntry(t *testing.T) {
	f := newFollowFixture(t)
	logs := captureLog(t)
	f.start(t)
	remote := f.remote(t, "kb-p1")
	f.entry(t, "kb-p1", remoteLine(remote))
	// AC-kb-registry-23
	f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: paused")
	if !f.mounted("kb-p1") || !slices.Equal(f.codes("kb-p1"), []string{"bad_lifecycle"}) {
		t.Fatalf("invalid entry: mounted %v, findings %v", f.mounted("kb-p1"), f.codes("kb-p1"))
	}
	f.entry(t, "kb-p2", "lifecycle: active")
	if f.mounted("kb-p2") {
		t.Fatal("an invalid new entry was mounted")
	}
	if n := strings.Count(logs.String(), `entry "kb-p1" ignored: bad_lifecycle`); n != 1 {
		t.Errorf("the finding was logged %d times, want once", n)
	}
	// AC-kb-registry-22
	f.entry(t, "kb-p1")
	if !f.mounted("kb-p1") || !strings.Contains(logs.String(), `entry "kb-p1": entry_removed`) {
		t.Fatalf("deleted entry: mounted %v\n%s", f.mounted("kb-p1"), logs)
	}
}

// AC-kb-registry-24
func TestReconcileShadowedByConfig(t *testing.T) {
	f := newFollowFixture(t)
	_, dir := f.discovered(t, "kb-p1")
	f.mountAt(t, "kb-p1", dir)
	f.cfg.KBs = []config.KBSpec{{Name: "kb-p1", Path: dir}}
	f.start(t)
	f.entry(t, "kb-p1", "lifecycle: revoked")
	if !f.mounted("kb-p1") || !slices.Equal(f.codes("kb-p1"), []string{"shadowed_by_config"}) || registryMark(dir) != "" {
		t.Fatalf("mounted %v, findings %v", f.mounted("kb-p1"), f.codes("kb-p1"))
	}
}

// AC-kb-registry-25, and a remote outside registry.remotes.
func TestReconcileRemoteMismatchAndNotAllowed(t *testing.T) {
	f := newFollowFixture(t)
	_, dir := f.discovered(t, "kb-p1")
	other := f.remote(t, "other")
	f.start(t)
	f.entry(t, "kb-p1", remoteLine(other))
	if f.mounted("kb-p1") || !slices.Equal(f.codes("kb-p1"), []string{"remote_mismatch"}) {
		t.Fatalf("mounted %v, findings %v", f.mounted("kb-p1"), f.codes("kb-p1"))
	}
	if origin := registryGit(t, "-C", dir, "remote", "get-url", "origin"); origin == other {
		t.Error("the entry's remote was cloned over the folder")
	}
	f.entry(t, "kb-p2", "remote: https://other.example.com/kb-p2")
	if f.mounted("kb-p2") || !slices.Equal(f.codes("kb-p2"), []string{"remote_not_allowed"}) {
		t.Fatalf("findings %v", f.codes("kb-p2"))
	}
}

// AC-kb-registry-43
func TestReconcileAdoptsMatchingFolder(t *testing.T) {
	f := newFollowFixture(t)
	logs := captureLog(t)
	remote, dir := f.discovered(t, "kb-p1")
	f.start(t)
	f.entry(t, "kb-p1", remoteLine(remote))
	if !f.mounted("kb-p1") {
		t.Fatalf("not mounted: %q", f.reason("kb-p1"))
	}
	assertRegistryMark(t, dir)
	f.start(t) // a restart
	f.follower.pass()
	if n := strings.Count(logs.String(), `adopted KB "kb-p1"`); n != 1 {
		t.Errorf("adopted %d times, want once", n)
	}

	// Outside registry.remotes: not adopted.
	_, outside := f.discovered(t, "kb-p2")
	origin := registryGit(t, "-C", outside, "remote", "get-url", "origin")
	f.cfg.Registry.Remotes = []string{filepath.Join(f.root, "group")}
	f.start(t)
	f.entry(t, "kb-p2", remoteLine(origin))
	if registryMark(outside) != "" || f.mounted("kb-p2") {
		t.Error("a folder outside registry.remotes was adopted")
	}
}

// AC-kb-registry-42
func TestReconcileLeavesAKBItDoesNotOwn(t *testing.T) {
	f := newFollowFixture(t)
	remote, dir := f.discovered(t, "kb-p1")
	f.mountAt(t, "kb-p1", dir)
	f.start(t)
	for _, lifecycle := range []string{"archived", "revoked"} {
		f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: "+lifecycle, `grants: ["app:rw"]`)
		if !f.mounted("kb-p1") || !slices.Contains(f.codes("kb-p1"), "not_registry_kb") || registryMark(dir) != "" {
			t.Fatalf("%s: mounted %v, findings %v", lifecycle, f.mounted("kb-p1"), f.codes("kb-p1"))
		}
	}
	// The same entry on a KB the registry created unmounts it, after a restart too.
	r2 := f.remote(t, "kb-p2")
	f.entry(t, "kb-p2", remoteLine(r2))
	f.lm.Unmount("kb-p2")
	f.mountAt(t, "kb-p2", filepath.Join(f.cfg.Data, "kb-p2")) // as discovery does
	f.start(t)
	f.entry(t, "kb-p2", remoteLine(r2), "lifecycle: archived")
	if f.mounted("kb-p2") {
		t.Fatal("the registry's own KB stayed mounted")
	}
}

// AC-kb-registry-26
func TestReconcileFailedCloneRetriesWithBackoff(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	missing := filepath.Join(f.root, "kb-p1.git")
	f.entry(t, "kb-p1", remoteLine(missing))
	row, _ := f.skipped.Lookup("kb-p1")
	if !row.Retrying || !row.LiveRetry || !strings.HasPrefix(row.Reason, "the clone failed: ") {
		t.Fatalf("row = %+v", row)
	}
	// The other entries are not delayed.
	f.entry(t, "kb-p2", remoteLine(f.remote(t, "kb-p2")))
	if !f.mounted("kb-p2") {
		t.Fatal("another entry was delayed")
	}
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i, delay := range want {
		if got := f.follower.retries["kb-p1"].delay; got != delay {
			t.Fatalf("attempt %d: delay %s, want %s", i, got, delay)
		}
		if i < len(want)-1 {
			f.clock = f.clock.Add(delay)
			f.follower.pass()
		}
	}
	f.remote(t, "kb-p1") // the remote appears
	f.clock = f.clock.Add(time.Minute)
	f.follower.pass()
	if f.mounted("kb-p1") {
		t.Fatal("retried before it was due")
	}
	f.clock = f.clock.Add(15 * time.Minute)
	f.follower.pass()
	if !f.mounted("kb-p1") || f.reason("kb-p1") != "" {
		t.Fatalf("not mounted on retry: %q", f.reason("kb-p1"))
	}

	// Archiving a KB whose clone fails ends its retries.
	gone := remoteLine(filepath.Join(f.root, "kb-p3.git"))
	f.entry(t, "kb-p3", gone)
	f.entry(t, "kb-p3", gone, "lifecycle: paused")
	if f.reason("kb-p3") == "" || f.follower.retryDue() {
		t.Error("an invalid edit changed the state of a failed entry")
	}
	f.entry(t, "kb-p3", gone, "lifecycle: archived")
	if _, ok := f.skipped.Lookup("kb-p3"); ok || len(f.follower.retries) != 0 {
		t.Errorf("an archived entry is still retried: %v", f.follower.retries)
	}
}

// AC-kb-registry-28
func TestReconcileFollowsOwnCommit(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	f.follower.pass()
	remote := f.remote(t, "kb-p1")
	res := f.call(t, "kb-a", "concept_write", map[string]any{
		"id": "kbs/kb-p1", "frontmatter": map[string]any{"type": "kb-entry", "title": "kb-p1", "remote": filepath.ToSlash(remote)}, "body": "# kb-p1\n",
	})
	if res.IsError {
		t.Fatalf("concept_write: %+v", res.Content)
	}
	f.follower.pass()
	if !f.mounted("kb-p1") {
		t.Fatalf("not mounted: %q, %v", f.reason("kb-p1"), f.codes("kb-p1"))
	}
}

// AC-kb-registry-29
func TestRegistryKBNotServed(t *testing.T) {
	f := newFollowFixture(t)
	f.cfg.Registry.KB = "missing"
	_, err := newRegistryFollower(context.Background(), f.cfg, f.lm, f.skipped)
	if err == nil || err.Error() != `registry: KB "missing" is not one of the KBs this server serves` {
		t.Fatalf("err = %v", err)
	}
	f.skipped.Set(mcpserver.SkippedKB{Name: "missing", Retrying: true})
	if got, err := newRegistryFollower(context.Background(), f.cfg, f.lm, f.skipped); got != nil || err != nil {
		t.Fatalf("skipped and retrying: %v, %v", got, err)
	}
}

// AC-kb-registry-27, AC-kb-registry-28: serveHTTP runs a pass before the gate
// opens, then follows a push within an interval.
func TestReconcileInitialPassBeforeGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shuts the server down with SIGTERM")
	}
	captureLog(t)
	cfg, root, regDir, work := newRegistryOnDisk(t)
	cfg.Registry.Interval = 50 * time.Millisecond
	remote := filepath.Join(root, "kb-p1.git")
	registryGit(t, "init", "--bare", "-b", "main", remote)
	dir, _, _, err := cloneRegistryKB(config.KBSpec{Name: "kb-p1", Remote: remote}, "kb-p1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	pushEntry(t, work, "kb-p1", remoteLine(remote), "lifecycle: archived")
	if _, err := gitx.HeadSHA(dir); err != nil {
		t.Fatal(err)
	}
	previous := bootstrapContext
	t.Cleanup(func() { bootstrapContext = previous })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	boot := func(func(string)) kbBootstrap {
		bs := kbBootstrap{sqlIdxs: map[string]*sqlindex.Index{}, skipped: mcpserver.NewSkippedKBs()}
		for name, path := range map[string]string{"kb-a": regDir, "kb-p1": dir} {
			k, err := openMountedKB(path)
			if err != nil {
				t.Error(err)
				return bs
			}
			bs.kbs, bs.names = append(bs.kbs, k), append(bs.names, name)
			bs.artifactSigners = append(bs.artifactSigners, ed25519.PrivateKey(nil))
		}
		return bs
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveHTTP(addr, boot, config.AuthConfig{Mode: "off"}, nil, false, nil, nil, cfg, config.TLSConfig{})
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		waitServeDone(t, done, false)
	})

	// served reports whether /health lists kb-p1 as mounted; false until ready.
	served := func() (ready, mounted bool) {
		resp, err := http.Get("http://" + addr + "/ready")
		if err != nil {
			return false, false
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false, false
		}
		_, health := getJSON(t, "http://"+addr+"/health")
		kbs, _ := health["kbs"].([]interface{})
		for _, k := range kbs {
			if m, _ := k.(map[string]interface{}); m["name"] == "kb-p1" {
				return true, true
			}
		}
		return true, false
	}
	waitFor := func(want bool) {
		t.Helper()
		for deadline := time.Now().Add(gitxtest.Deadline(20 * time.Second)); ; time.Sleep(20 * time.Millisecond) {
			ready, mounted := served()
			if ready && mounted == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("ready %v, kb-p1 mounted %v, want %v", ready, mounted, want)
			}
		}
	}
	for deadline := time.Now().Add(gitxtest.Deadline(20 * time.Second)); ; time.Sleep(5 * time.Millisecond) {
		ready, mounted := served()
		if ready {
			if mounted {
				t.Fatal("an archived KB was served when the gate opened")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never ready")
		}
	}
	pushEntry(t, work, "kb-p1", remoteLine(remote))
	waitFor(true)
}
