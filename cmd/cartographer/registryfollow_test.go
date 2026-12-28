package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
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
	// A loaded host must not turn a clone into one that outlives its pass.
	previous := registryPassWait
	registryPassWait = gitxtest.Deadline(time.Minute)
	t.Cleanup(func() { registryPassWait = previous })
	cfg, root, dest, work := newRegistryOnDisk(t)
	f := &followFixture{liveFixture: live, cfg: cfg, root: root, work: work, skipped: mcpserver.NewSkippedKBs(), clock: time.Unix(1000, 0)}
	f.lm.cfg = cfg
	f.lm.multi.SetSkippedKBs(f.skipped)
	// Windows cannot delete an open index file, and the fixture's own unmount
	// is registered before the temp dirs, so it runs after their removal.
	t.Cleanup(func() {
		for _, name := range slices.Clone(f.lm.order) {
			f.lm.Unmount(name)
		}
	})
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
	// The server under test pushes to the same remote (auto-repair): a push that
	// lost that race is rebased and tried again.
	for i := 0; ; i++ {
		out, err := exec.Command("git", "-C", work, "push", "origin", "HEAD").CombinedOutput()
		if err == nil {
			return
		}
		if i == 5 {
			t.Fatalf("push: %v\n%s", err, out)
		}
		registryGit(t, "-C", work, "-c", "user.name=User", "-c", "user.email=user@example.com", "pull", "--rebase")
	}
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

func TestReconcileEditedBranch(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	remote := f.remote(t, "kb-p1")
	f.entry(t, "kb-p1", remoteLine(remote))
	k, ok := f.lm.kbByName("kb-p1")
	if !ok {
		t.Fatalf("not mounted: %q", f.reason("kb-p1"))
	}
	check := func(override, branch string) {
		t.Helper()
		got, _ := gitx.Branch(k.Root)
		stored := registryCloneConfig(k.Root, registryBranchKey)
		if k.BranchOverride() != override || got != branch || stored != override {
			t.Fatalf("override %q, on %q, stored %q; want %q on %q", k.BranchOverride(), got, stored, override, branch)
		}
	}

	// A commit that cannot be pushed keeps the KB on the branch it is on.
	registryGit(t, "-C", k.Root, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "--allow-empty", "-m", "write")
	head := registryGit(t, "-C", k.Root, "rev-parse", "HEAD")
	if err := os.Rename(remote, remote+".away"); err != nil {
		t.Fatal(err)
	}
	f.entry(t, "kb-p1", remoteLine(remote), "branch: work")
	check("", "main")

	// Once the remote answers, the commit is pushed and then the branch moves.
	if err := os.Rename(remote+".away", remote); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(cloneRetryFirst)
	f.follower.pass()
	check("work", "work")
	if got := registryGit(t, "-C", remote, "rev-parse", "main"); got != head {
		t.Fatalf("remote main %q, want %q", got, head)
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

// Entries on empty remotes are scaffolded side by side: each first commit has
// the configured identity and the settings of its own entry.
func TestReconcileScaffoldsManyEntriesInOnePass(t *testing.T) {
	f := newFollowFixture(t)
	f.cfg.GitIdentities = map[string]string{config.IdentityDefault: "Author Person <author@example.com>"}
	f.start(t)
	remotes, branches := map[string]string{}, map[string]string{}
	for i := range 8 {
		name := "kb-p" + strconv.Itoa(i)
		remotes[name] = f.remote(t, name)
		lines := []string{remoteLine(remotes[name])}
		if i%2 == 0 {
			branches[name] = "team-" + strconv.Itoa(i)
			lines = append(lines, "branch: "+branches[name])
		}
		pushEntry(t, f.work, name, lines...)
	}
	f.follower.pass()
	f.follower.wait()
	want := "Author Person <author@example.com> Author Person <author@example.com>"
	for name, remote := range remotes {
		if !f.mounted(name) {
			t.Errorf("%s: not mounted: %q", name, f.reason(name))
			continue
		}
		first := registryGit(t, "-C", remote, "rev-list", "--max-parents=0", "main")
		if got := registryGit(t, "-C", remote, "log", "-1", "--format=%an <%ae> %cn <%ce>", first); got != want {
			t.Errorf("%s: identity = %q, want %q", name, got, want)
		}
		settings := registryGit(t, "-C", remote, "show", first+":"+kb.SettingsFile)
		if got := strings.TrimSpace(string(newKBSettingsFile(branches[name]))); settings != got {
			t.Errorf("%s: settings.yaml = %q, want %q", name, settings, got)
		}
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

// AC-registry-skip-reasons-1
// AC-registry-skip-reasons-2
func TestReconcileRefusedRemoteSaysWhy(t *testing.T) {
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"other content": {nil, "the remote holds content that is not a KB: it is not scaffolded"},
		"branch":        {[]string{"branch: kb"}, "the remote has commits that are not a KB: the registry does not create KBs on a branch of a repository with history"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFollowFixture(t)
			f.start(t)
			remote := f.remote(t, "kb-p1")
			work := t.TempDir()
			registryGit(t, "init", "-b", "main", work)
			if err := os.WriteFile(filepath.Join(work, "main.go"), []byte("package main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			registryGit(t, "-C", work, "add", "-A")
			registryGit(t, "-C", work, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "-m", "sources")
			registryGit(t, "-C", work, "push", remote, "main")

			f.entry(t, "kb-p1", append([]string{remoteLine(remote)}, c.lines...)...)
			row, _ := f.skipped.Lookup("kb-p1")
			if want := c.want + "; a retry succeeds only once this is fixed"; row.Reason != want || !row.Retrying || !row.LiveRetry {
				t.Fatalf("row = %+v, want %q", row, want)
			}

			// The repair is made on the remote alone.
			if err := os.RemoveAll(remote); err != nil {
				t.Fatal(err)
			}
			f.remote(t, "kb-p1")
			f.clock = f.clock.Add(cloneRetryFirst)
			f.follower.pass()
			if !f.mounted("kb-p1") || f.reason("kb-p1") != "" {
				t.Fatalf("mounted %v, reason %q", f.mounted("kb-p1"), f.reason("kb-p1"))
			}
		})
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

// discoveredMounts is what a restart makes of the clone of name.
func (f *followFixture) discoveredMounts(name string) ([]kbMount, *mcpserver.SkippedKBs) {
	dir := filepath.Join(f.cfg.Data, name)
	skipped := mcpserver.NewSkippedKBs()
	m := kbMount{Path: dir, Name: name, Discovered: true, Spec: config.KBSpec{BranchOverride: registryBranch(f.cfg, dir)}}
	return restoreRegistryMounts(f.cfg, []kbMount{m}, skipped), skipped
}

func TestRegistryRestartKeepsTheBranch(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	remote := f.remote(t, "kb-p1")
	f.entry(t, "kb-p1", remoteLine(remote), "branch: team")
	// An invalid entry and no pass at all must not lose it.
	f.entry(t, "kb-p1", remoteLine(remote), "branch: team", "lifecycle: paused")
	mounts, _ := f.discoveredMounts("kb-p1")
	if len(mounts) != 1 || mounts[0].Spec.BranchOverride != "team" {
		t.Fatalf("mounts = %+v", mounts)
	}
	// A KB mounted with no override gets the entry's one from the first pass.
	k, _ := f.lm.kbByName("kb-p1")
	k.SetBranchOverride("")
	f.start(t)
	f.entry(t, "kb-p1", remoteLine(remote), "branch: team")
	if got := k.ConfiguredBranch(); got != "team" {
		t.Errorf("branch = %q", got)
	}
}

func TestRegistryRestartKeepsAWithdrawal(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	remote := f.remote(t, "kb-p1")
	f.entry(t, "kb-p1", remoteLine(remote))
	for _, lifecycle := range []string{"archived", "revoked"} {
		f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: "+lifecycle)
		f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: "+lifecycle, "visibility: x")
		mounts, skipped := f.discoveredMounts("kb-p1")
		if row, _ := skipped.Lookup("kb-p1"); len(mounts) != 0 || row.Reason != lifecycle+" by its registry entry" {
			t.Fatalf("%s: mounts %+v, row %+v", lifecycle, mounts, row)
		}
	}
	f.entry(t, "kb-p1", remoteLine(remote))
	if mounts, _ := f.discoveredMounts("kb-p1"); len(mounts) != 1 || !f.mounted("kb-p1") {
		t.Fatal("an active entry did not bring the KB back")
	}
}

// AC-kb-registry-47: a restart that cannot read the registry at all.
func TestRegistryRestartWithUnreachableRegistry(t *testing.T) {
	captureLog(t)
	f := newFollowFixture(t)
	f.start(t)
	archived, active := f.remote(t, "kb-p1"), f.remote(t, "kb-p2")
	f.entry(t, "kb-p1", remoteLine(archived))
	f.entry(t, "kb-p2", remoteLine(active), "branch: team")
	f.entry(t, "kb-p1", remoteLine(archived), "lifecycle: archived")
	if err := os.RemoveAll(filepath.Join(f.root, "kb-a.git")); err != nil {
		t.Fatal(err)
	}
	f.cfg.HTTP = "127.0.0.1:0" // stdio serves one KB only
	bs := bootstrapKBs(f.cfg, func(string) {})
	// Windows cannot delete the index file while it is open.
	t.Cleanup(func() {
		for _, ix := range bs.sqlIdxs {
			ix.Close()
		}
	})
	if slices.Contains(bs.names, "kb-p1") {
		t.Errorf("the archived KB is served: %v", bs.names)
	}
	i := slices.Index(bs.names, "kb-p2")
	if i < 0 || bs.kbs[i].ConfiguredBranch() != "team" {
		t.Errorf("the active KB is not on its entry's branch: %v", bs.names)
	}
}

// AC-refusals-name-their-cause-2: a KB of a registry, at the first attempt and at
// a retry.
func TestReconcileAKBWithNoTokenIsLoggedOnOneLine(t *testing.T) {
	// Before the fixture: the repositories it clones must be read under the same
	// git config they were checked out with (core.autocrlf on Windows).
	remote := loginRemote(t)
	f := newFollowFixture(t)
	f.cfg.Registry.Remotes = append(f.cfg.Registry.Remotes, remote.URL+"/group")
	f.start(t)
	buf := captureLog(t)
	file := filepath.Join(f.cfg.CredentialsPath(), "kb-p1.token")
	check := func() {
		t.Helper()
		var lines []string
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, `KB "kb-p1" is not mounted (next`) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], "ERROR: ") || !strings.Contains(lines[0], file) || strings.Contains(lines[0], "credential helper") {
			t.Errorf("lines %q, want one ERROR line naming %s:\n%s", lines, file, buf.String())
		}
	}
	f.entry(t, "kb-p1", "remote: "+remote.URL+"/group/kb-p1.git")
	check()

	buf.Reset()
	f.clock = f.clock.Add(f.follower.retries["kb-p1"].delay)
	f.follower.pass()
	check()
}

// A KB of a registry on a host that does not exist: the cause, and no word on a
// token.
func TestReconcileAKBOnAnUnknownHostIsLoggedWithItsCause(t *testing.T) {
	f := newFollowFixture(t)
	f.cfg.Registry.Remotes = append(f.cfg.Registry.Remotes, "https://nowhere.invalid/group")
	f.start(t)
	buf := captureLog(t)
	check := func() {
		t.Helper()
		out := buf.String()
		if !strings.Contains(out, `KB "kb-p1" is not mounted (next`) || !strings.Contains(out, "nowhere.invalid") || strings.Contains(out, "token") || strings.Contains(out, "credential") {
			t.Errorf("want the cause and no word on a token:\n%s", out)
		}
	}
	f.entry(t, "kb-p1", "remote: https://nowhere.invalid/group/kb-p1.git")
	check()

	buf.Reset()
	f.clock = f.clock.Add(f.follower.retries["kb-p1"].delay)
	f.follower.pass()
	check()
}

// AC-kb-registry-26, AC-kb-registry-48: a remote that does not answer holds
// nothing else.
func TestReconcileSlowCloneDelaysNothing(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	old := f.remote(t, "kb-p2")
	f.entry(t, "kb-p2", remoteLine(old))
	shelved := f.remote(t, "kb-p4")
	f.entry(t, "kb-p4", remoteLine(shelved))
	release := make(chan struct{})
	f.follower.clone = func(spec config.KBSpec, name string, cfg *config.Config) (string, bool, []string, error) {
		if name == "kb-p1" {
			<-release
		}
		return cloneRegistryKB(spec, name, cfg)
	}
	// Long enough for a local clone, so that only the held one outlives it.
	registryPassWait = gitxtest.Deadline(5 * time.Second)
	slow, fast := f.remote(t, "kb-p1"), f.remote(t, "kb-p3")
	// One pass for all four, with the slow entry first. The pass is what the
	// start runs before the gate opens: it returns with the clone still held.
	pushEntry(t, f.work, "kb-p1", remoteLine(slow))
	pushEntry(t, f.work, "kb-p2", remoteLine(old), "lifecycle: revoked")
	pushEntry(t, f.work, "kb-p4", remoteLine(shelved), "lifecycle: archived")
	f.entry(t, "kb-p3", remoteLine(fast))
	if f.mounted("kb-p2") || f.mounted("kb-p1") || !f.mounted("kb-p3") {
		t.Fatalf("mounted: kb-p1 %v, kb-p2 %v, kb-p3 %v", f.mounted("kb-p1"), f.mounted("kb-p2"), f.mounted("kb-p3"))
	}
	if f.mounted("kb-p4") || f.reason("kb-p4") != registryArchivedReason {
		t.Fatalf("kb-p4: mounted %v, reason %q", f.mounted("kb-p4"), f.reason("kb-p4"))
	}
	registryPassWait = gitxtest.Deadline(time.Minute)
	close(release)
	f.follower.wait()
	f.follower.pass()
	if !f.mounted("kb-p1") {
		t.Fatalf("not mounted once its clone ended: %q", f.reason("kb-p1"))
	}
}

func TestReconcileArchivedWhileCloning(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	release := make(chan struct{})
	f.follower.clone = func(spec config.KBSpec, name string, cfg *config.Config) (string, bool, []string, error) {
		<-release
		return cloneRegistryKB(spec, name, cfg)
	}
	registryPassWait = 50 * time.Millisecond
	remote := f.remote(t, "kb-p1")
	f.entry(t, "kb-p1", remoteLine(remote))
	f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: archived")
	close(release)
	f.follower.wait()
	f.follower.pass()
	if f.mounted("kb-p1") {
		t.Fatal("an entry archived while its clone ran is mounted")
	}
	if mounts, _ := f.discoveredMounts("kb-p1"); len(mounts) != 0 {
		t.Fatal("a restart would mount it")
	}
}

// A withdrawn KB with a clone and no row, here after a reactivation that
// failed, is listed.
func TestReconcileWithdrawnAfterFailedReactivation(t *testing.T) {
	captureLog(t)
	f := newFollowFixture(t)
	f.start(t)
	remote := f.remote(t, "kb-p1")
	f.entry(t, "kb-p1", remoteLine(remote))
	f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: archived")
	f.follower.clone = func(config.KBSpec, string, *config.Config) (string, bool, []string, error) {
		return "", false, nil, errors.New("no answer")
	}
	f.entry(t, "kb-p1", remoteLine(remote))
	f.entry(t, "kb-p1", remoteLine(remote), "lifecycle: revoked")
	if got := f.reason("kb-p1"); got != registryRevokedReason {
		t.Fatalf("reason = %q", got)
	}
}

// A pass beside a branch change does not keep a branch that may be undone.
func TestRememberDuringABranchChange(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	remote := f.remote(t, "kb-p1")
	f.entry(t, "kb-p1", remoteLine(remote))
	k, _ := f.lm.kbByName("kb-p1")
	k.SetBranchOverride("team") // published before the sync that may fail
	f.follower.jobs["kb-p1"] = &registryJob{}
	f.follower.remember(kbregistry.Entry{Name: "kb-p1", Lifecycle: "active", Branch: "team"})
	if got := registryCloneConfig(k.Root, registryBranchKey); got != "" {
		t.Fatalf("stored %q", got)
	}
}

// The shutdown kills the network git of a scaffold, not only its clone.
func TestCloneRegistryKBScaffoldPushEndsWithTheServer(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	root := t.TempDir()
	remote := filepath.Join(root, "kb-p1.git")
	registryGit(t, "init", "--bare", "-b", "main", remote)
	marker := filepath.Join(root, "pushing")
	hook := "#!/bin/sh\ntouch '" + filepath.ToSlash(marker) + "'\nsleep 40\n"
	if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Data = t.TempDir()
	cfg.Registry.KB = "kb-a"
	cfg.Registry.Remotes = []string{root}
	previous := bootstrapContext
	ctx, cancel := context.WithCancel(context.Background())
	bootstrapContext = ctx
	t.Cleanup(func() { cancel(); bootstrapContext = previous })
	done := make(chan error, 1)
	go func() {
		_, _, _, err := cloneRegistryKB(config.KBSpec{Name: "kb-p1", Remote: remote}, "kb-p1", cfg)
		done <- err
	}()
	for deadline := time.Now().Add(gitxtest.Deadline(30 * time.Second)); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the push did not start")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the push outlived the shutdown")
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

// The shutdown kills the git of the registry's sync and of a branch change, not
// only of a clone: both run on the KB's own environment.
func TestReconcileShutdownKillsSyncAndSwitch(t *testing.T) {
	for _, what := range []string{"sync", "switch"} {
		t.Run(what, func(t *testing.T) {
			captureLog(t)
			f := newFollowFixture(t)
			f.start(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.follower.ctx = ctx
			k := f.follower.source
			if what == "switch" {
				f.entry(t, "kb-p1", remoteLine(f.remote(t, "kb-p1")))
				k, _ = f.lm.kbByName("kb-p1")
			}
			asked := make(chan struct{}, 1)
			release := make(chan struct{})
			silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				select {
				case asked <- struct{}{}:
				default:
				}
				<-release
			}))
			t.Cleanup(func() { close(release); silent.Close() })
			registryGit(t, "-C", k.Root, "remote", "set-url", "origin", silent.URL+"/kb.git")

			done := make(chan struct{})
			go func() {
				defer close(done)
				if what == "sync" {
					f.follower.pass()
					return
				}
				<-f.follower.startSwitch(kbregistry.Entry{Name: "kb-p1", Branch: "work"}, "", k).done
			}()
			select {
			case <-asked:
			case <-time.After(gitxtest.Deadline(30 * time.Second)):
				t.Fatal("the remote was not asked")
			}
			cancel()
			// Under gitx.FetchTimeout: only the cancellation ends it this soon.
			select {
			case <-done:
			case <-time.After(gitx.FetchTimeout * 2 / 3):
				t.Fatal("the git call outlived the shutdown")
			}
		})
	}
}
