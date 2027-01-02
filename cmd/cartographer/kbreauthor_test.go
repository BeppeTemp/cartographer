package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

const reauthorAda = "Ada Example <ada@example.test>"

func reauthorGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitInKB(t *testing.T, root, file, name, email string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "data", file), []byte(file+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reauthorGit(t, root, "add", "-A")
	cmd := exec.Command("git", "-C", root, "commit", "-q", "-m", "write "+file+"\n\nCartographer-Token: tok-1")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
}

type reauthorEnv struct {
	data, config, root, bare string
}

// newReauthorEnv is a data dir with one KB clone "kb-a" whose first commit is
// pushed to a bare remote guarded by a membership rule that only lets ada in,
// and a server file carrying git.identities.default (withIdentity).
func newReauthorEnv(t *testing.T, withIdentity bool) reauthorEnv {
	t.Helper()
	base := t.TempDir()
	e := reauthorEnv{data: filepath.Join(base, "data"), config: filepath.Join(base, "config.yaml"), bare: filepath.Join(base, "remote.git")}
	e.root = filepath.Join(e.data, "kb-a")
	if _, err := kb.Init(e.root); err != nil {
		t.Fatal(err)
	}
	reauthorGit(t, base, "init", "-q", "--bare", e.bare)
	reauthorGit(t, e.root, "remote", "add", "origin", e.bare)
	branch := reauthorGit(t, e.root, "branch", "--show-current")
	reauthorGit(t, e.root, "push", "-q", "-u", "origin", branch)
	hook, err := os.ReadFile(filepath.Join("..", "..", "test", "forge", "pre-receive.sh"))
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(e.bare, "hooks"), 0o755))
	must(os.WriteFile(filepath.Join(e.bare, "hooks", "pre-receive"), hook, 0o755))
	must(os.WriteFile(filepath.Join(e.bare, "hooks", "allowed-identities"), []byte("ada@example.test\n"), 0o644))
	yaml := "http: \"127.0.0.1:0\"\n"
	if withIdentity {
		yaml += "git:\n  identities:\n    default: \"" + reauthorAda + "\"\n"
	}
	must(os.WriteFile(e.config, []byte(yaml), 0o644))
	return e
}

func (e reauthorEnv) run(t *testing.T, apply, asJSON bool) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = runKBReauthor("kb-a", e.data, e.config, apply, asJSON, &out, &errOut)
	return out.String(), errOut.String(), code
}

func (e reauthorEnv) remoteHead(t *testing.T) string {
	t.Helper()
	return reauthorGit(t, e.bare, "log", "-1", "--format=%an <%ae> | %cn <%ce>", reauthorGit(t, e.root, "branch", "--show-current"))
}

// The preview lists the commits and changes nothing; --json is the same data.
func TestKBReauthorPreview(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	commitInKB(t, e.root, "b.md", "Ada Example", "ada@example.test")
	head := reauthorGit(t, e.root, "rev-parse", "HEAD")

	out, errOut, code := e.run(t, false, false)
	if code != 0 {
		t.Fatalf("code = %d, stderr %s", code, errOut)
	}
	if !strings.Contains(out, "tok-1 <cartographer@host.example.test>") || !strings.Contains(out, "would be re-authored") {
		t.Errorf("preview = %q", out)
	}
	if reauthorGit(t, e.root, "rev-parse", "HEAD") != head {
		t.Error("the preview moved HEAD")
	}

	out, _, code = e.run(t, false, true)
	var rep reauthorReport
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil {
		t.Fatalf("json code=%d out=%s", code, out)
	}
	if rep.KB != "kb-a" || rep.Identity != reauthorAda || len(rep.Commits) != 2 || !rep.Commits[0].Rewrite || !rep.Commits[1].Rewrite == false || rep.Applied {
		t.Errorf("report = %+v", rep)
	}
}

// --apply rewrites, pushes, and the remote head is by the identity; the trailers stay.
func TestKBReauthorApplyPublishes(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	_, errOut, code := e.run(t, true, false)
	if code != 0 {
		t.Fatalf("code = %d, stderr %s", code, errOut)
	}
	if got := e.remoteHead(t); got != reauthorAda+" | "+reauthorAda {
		t.Errorf("remote head = %s", got)
	}
	branch := reauthorGit(t, e.root, "branch", "--show-current")
	if msg := reauthorGit(t, e.bare, "log", "-1", "--format=%B", branch); !strings.Contains(msg, "Cartographer-Token: tok-1") {
		t.Errorf("the trailer was lost: %q", msg)
	}
	if reauthorGit(t, e.root, "status", "--porcelain") != "" {
		t.Error("the working tree changed")
	}
	if out, _, code := e.run(t, true, false); code != 0 || !strings.Contains(out, "nothing to re-author") {
		t.Errorf("second run: code=%d out=%s", code, out)
	}
}

// An unknown name is refused in the wording of kb secrets init and kb unmount,
// listing the mounted KBs, even when no identity is configured (#2846).
func TestKBReauthorUnknownKBNamesTheMountedOnes(t *testing.T) {
	for _, withIdentity := range []bool{true, false} {
		e := newReauthorEnv(t, withIdentity)
		var out, errOut bytes.Buffer
		code := runKBReauthor("nope", e.data, e.config, true, false, &out, &errOut)
		want := `no KB named "nope" in ` + e.data + `; mounted: kb-a`
		if code != 2 || !strings.Contains(errOut.String(), want) || strings.Contains(errOut.String(), "not an OKF KB") || strings.Contains(errOut.String(), "git.identities") {
			t.Errorf("identity=%v code=%d stderr=%q, want exit 2 saying %q", withIdentity, code, errOut.String(), want)
		}
	}
}

func TestKBReauthorRefusals(t *testing.T) {
	refused := func(t *testing.T, e reauthorEnv, want string) {
		t.Helper()
		before := reauthorGit(t, e.root, "rev-parse", "HEAD")
		out, errOut, code := e.run(t, true, false)
		if code != 2 || !strings.Contains(errOut, want) {
			t.Errorf("code=%d stderr=%q stdout=%q, want exit 2 saying %q", code, errOut, out, want)
		}
		if reauthorGit(t, e.root, "rev-parse", "HEAD") != before {
			t.Error("a refused run moved HEAD")
		}
	}
	t.Run("no identity", func(t *testing.T) {
		e := newReauthorEnv(t, false)
		commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
		refused(t, e, "git.identities.default")
	})
	// A branch never pushed whose commits exist on another remote ref is
	// published history, not a first push (#2863).
	t.Run("never pushed but on another remote ref", func(t *testing.T) {
		e := newReauthorEnv(t, true)
		reauthorGit(t, e.root, "checkout", "-q", "-b", "other")
		commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
		refused(t, e, "published history")
	})
	t.Run("detached", func(t *testing.T) {
		e := newReauthorEnv(t, true)
		reauthorGit(t, e.root, "checkout", "-q", "--detach")
		refused(t, e, "detached")
	})
	t.Run("merge in range", func(t *testing.T) {
		e := newReauthorEnv(t, true)
		branch := reauthorGit(t, e.root, "branch", "--show-current")
		reauthorGit(t, e.root, "checkout", "-q", "-b", "side")
		commitInKB(t, e.root, "s.md", "tok-1", "cartographer@host.example.test")
		reauthorGit(t, e.root, "checkout", "-q", branch)
		commitInKB(t, e.root, "m.md", "tok-1", "cartographer@host.example.test")
		reauthorGit(t, e.root, "merge", "-q", "--no-ff", "-m", "merge", "side")
		refused(t, e, "merge or a root")
	})
	t.Run("already on another remote ref", func(t *testing.T) {
		e := newReauthorEnv(t, true)
		commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
		reauthorGit(t, e.root, "update-ref", "refs/remotes/other/x", "HEAD")
		refused(t, e, "published history")
	})
	t.Run("rebase in progress", func(t *testing.T) {
		e := newReauthorEnv(t, true)
		commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
		if err := os.MkdirAll(filepath.Join(e.root, ".git", "rebase-merge"), 0o755); err != nil {
			t.Fatal(err)
		}
		refused(t, e, "in progress")
	})
	t.Run("lock held", func(t *testing.T) {
		e := newReauthorEnv(t, true)
		commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
		k, err := kb.Open(e.root)
		if err != nil {
			t.Fatal(err)
		}
		release, err := k.AcquireProcessLock(0, "test holder")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		// The same process holds it through another handle: flock is per open
		// file, so the command's attempt is refused as a held lock.
		saved := reauthorLockTimeout
		reauthorLockTimeout = 0
		defer func() { reauthorLockTimeout = saved }()
		refused(t, e, "locked")
	})
}

// The refusals that follow the fetch (no upstream, diverged, merge in range,
// published history) are only reachable when the fetch finishes inside
// gitx.FetchTimeout; one that outlives it refuses with "git fetch origin
// failed" instead (#1870, #1867). That is why this package's TestMain scales
// the git deadlines with gitxtest.Deadline.
func TestKBReauthorRefusesWhenTheFetchOutlivesItsDeadline(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	defer func(d time.Duration) { gitx.FetchTimeout = d }(gitx.FetchTimeout)
	gitx.FetchTimeout = time.Nanosecond // already expired when the fetch starts
	before := reauthorGit(t, e.root, "rev-parse", "HEAD")
	out, errOut, code := e.run(t, true, false)
	if code != 2 || !strings.Contains(errOut, "git fetch origin failed") {
		t.Errorf("code=%d stderr=%q stdout=%q, want exit 2 saying the fetch failed", code, errOut, out)
	}
	if reauthorGit(t, e.root, "rev-parse", "HEAD") != before {
		t.Error("a refused run moved HEAD")
	}
}

// Commits that already carry the identity are not rewritten, but --apply still
// pushes them; the preview says so instead of "nothing to re-author".
func TestKBReauthorPushesCommitsThatAlreadyCarryTheIdentity(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "Ada Example", "ada@example.test")
	out, _, code := e.run(t, false, false)
	if code != 0 || strings.Contains(out, "nothing to re-author") || !strings.Contains(out, "already carry the configured identity") {
		t.Errorf("preview code=%d out=%q", code, out)
	}
	if _, errOut, code := e.run(t, true, false); code != 0 {
		t.Fatalf("apply code=%d stderr=%s", code, errOut)
	}
	if got := e.remoteHead(t); got != reauthorAda+" | "+reauthorAda {
		t.Errorf("remote head = %s", got)
	}
}

// --apply --json with a push that fails still reports the rewrite on stdout,
// with pushed false and the error.
func TestKBReauthorJSONReportsRewriteWhenPushFails(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	// A rule that refuses ada too: the rewrite works, the push cannot.
	if err := os.WriteFile(filepath.Join(e.bare, "hooks", "allowed-identities"), []byte("nobody@example.test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, code := e.run(t, true, true)
	var rep map[string]any
	if code != 2 || json.Unmarshal([]byte(out), &rep) != nil {
		t.Fatalf("code=%d out=%s", code, out)
	}
	if rep["rewritten"] != float64(1) || rep["pushed"] != false || rep["error"] == "" || rep["error"] == nil {
		t.Errorf("report = %v", rep)
	}
}

// remoteMoves pushes one commit to the bare remote from another clone, writing
// body into data/<file> (the same file with another body makes a conflict).
func (e reauthorEnv) remoteMoves(t *testing.T, file, body string) {
	t.Helper()
	branch := reauthorGit(t, e.root, "branch", "--show-current")
	other := filepath.Join(t.TempDir(), "other")
	reauthorGit(t, filepath.Dir(other), "clone", "-q", "-b", branch, e.bare, other)
	if err := os.WriteFile(filepath.Join(other, "data", file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	reauthorGit(t, other, "add", "-A")
	cmd := exec.Command("git", "-C", other, "commit", "-q", "-m", "remote "+file)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Ada Example", "GIT_AUTHOR_EMAIL=ada@example.test", "GIT_COMMITTER_NAME=Ada Example", "GIT_COMMITTER_EMAIL=ada@example.test")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	reauthorGit(t, other, "push", "-q", "origin", branch)
}

// #2841: a branch that is only behind is rebased onto the upstream by --apply,
// then re-authored and pushed; the remote keeps the colleague's commit.
func TestKBReauthorRebasesABehindBranch(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	commitInKB(t, e.root, "b.md", "tok-1", "cartographer@host.example.test")
	e.remoteMoves(t, "x.md", "x\n")
	branch := reauthorGit(t, e.root, "branch", "--show-current")

	out, errOut, code := e.run(t, false, false)
	if code != 0 || !strings.Contains(out, "1 commit behind") {
		t.Fatalf("preview code=%d out=%q err=%q", code, out, errOut)
	}
	_, errOut, code = e.run(t, true, false)
	if code != 0 {
		t.Fatalf("apply code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(errOut, "rebased 2 commits") {
		t.Errorf("stderr = %q", errOut)
	}
	if got := reauthorGit(t, e.bare, "log", "--format=%an <%ae>", branch); strings.Count(got, reauthorAda) != 3 || strings.Contains(got, "tok-1") { // two re-authored + the colleague's
		t.Errorf("remote authors:\n%s", got)
	}
	if got := reauthorGit(t, e.bare, "ls-tree", "-r", "--name-only", branch); !strings.Contains(got, "data/x.md") || !strings.Contains(got, "data/a.md") || !strings.Contains(got, "data/b.md") {
		t.Errorf("remote tree lost a file:\n%s", got)
	}
	if reauthorGit(t, e.root, "rev-parse", "HEAD") != reauthorGit(t, e.bare, "rev-parse", branch) {
		t.Error("the clone and the remote differ after the push")
	}
}

// AC-rewritten-remote-13: a rewritten remote is refused, previewed or applied,
// with a commit waiting or not, and nothing moves.
func TestKBReauthorRefusesARewrittenRemote(t *testing.T) {
	for _, waiting := range []bool{true, false} {
		e := newReauthorEnv(t, true)
		branch := reauthorGit(t, e.root, "branch", "--show-current")
		before := reauthorGit(t, e.bare, "rev-parse", branch)
		e.remoteMoves(t, "person.md", "CANARY\n")
		reauthorGit(t, e.root, "pull", "-q", "origin", branch)
		// The first run records what is published.
		if _, errOut, code := e.run(t, false, false); code != 0 {
			t.Fatalf("code=%d stderr=%s", code, errOut)
		}
		if waiting {
			commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
		}
		reauthorGit(t, e.bare, "update-ref", "refs/heads/"+branch, before)
		head := reauthorGit(t, e.root, "rev-parse", "HEAD")
		for _, apply := range []bool{false, true} {
			_, errOut, code := e.run(t, apply, false)
			if code != 2 || !strings.Contains(errOut, "history was rewritten") || strings.Contains(errOut, "reset --hard") != waiting {
				t.Errorf("waiting=%v apply=%v: code=%d stderr=%q", waiting, apply, code, errOut)
			}
		}
		if reauthorGit(t, e.root, "rev-parse", "HEAD") != head || reauthorGit(t, e.bare, "rev-parse", branch) != before {
			t.Errorf("waiting=%v: something moved", waiting)
		}
	}
}

// A conflict with the remote's new commits refuses with the next command and
// leaves the branch and the tree as they were.
func TestKBReauthorBehindWithConflictRefuses(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	e.remoteMoves(t, "a.md", "other body\n")
	before := reauthorGit(t, e.root, "rev-parse", "HEAD")
	out, errOut, code := e.run(t, true, false)
	if code != 2 || !strings.Contains(errOut, "nothing was changed") || !strings.Contains(errOut, "git_conflict_resolve") ||
		!strings.Contains(errOut, "cartographer kb reauthor kb-a --apply") || strings.Contains(errOut, "let the server sync first") {
		t.Errorf("code=%d stderr=%q stdout=%q", code, errOut, out)
	}
	if got := reauthorGit(t, e.root, "rev-parse", "HEAD"); got != before {
		t.Errorf("a refused run moved HEAD: %s -> %s", before, got)
	}
	// Only the line endings may differ: git rewrites a file on a Windows checkout
	// (autocrlf) when the aborted rebase restores it.
	if got := reauthorGit(t, e.root, "diff", "--ignore-cr-at-eol"); got != "" {
		t.Errorf("a refused run changed the tree:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(e.root, ".git", "rebase-merge")); err == nil {
		t.Error("the rebase was left in progress")
	}
}

// A commit ahead that another remote ref already holds is published history:
// refused even when the branch is also behind.
func TestKBReauthorBehindWithPublishedCommitRefuses(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	reauthorGit(t, e.root, "update-ref", "refs/remotes/other/x", "HEAD")
	e.remoteMoves(t, "x.md", "x\n")
	before := reauthorGit(t, e.root, "rev-parse", "HEAD")
	_, errOut, code := e.run(t, true, false)
	if code != 2 || !strings.Contains(errOut, "published history") || reauthorGit(t, e.root, "rev-parse", "HEAD") != before {
		t.Errorf("code=%d stderr=%q", code, errOut)
	}
}

// A conflict only in a reserved file (the server's pullRebase settles it with a
// merge commit) is refused here: a merge cannot be re-authored.
func TestKBReauthorBehindWithReservedConflictRefuses(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "index.md", "tok-1", "cartographer@host.example.test")
	e.remoteMoves(t, "index.md", "remote index\n")
	before := reauthorGit(t, e.root, "rev-parse", "HEAD")
	_, errOut, code := e.run(t, true, false)
	if code != 2 || !strings.Contains(errOut, "data/index.md") || !strings.Contains(errOut, "nothing was changed") ||
		reauthorGit(t, e.root, "rev-parse", "HEAD") != before {
		t.Errorf("code=%d stderr=%q", code, errOut)
	}
}

// After a rebase and a rewrite the report lists the pushed commits (their new
// SHAs), not the ones read before: a commit the rebase dropped as already
// upstream is gone from it.
func TestKBReauthorReportIsRecomputedAfterTheRebase(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	commitInKB(t, e.root, "b.md", "tok-1", "cartographer@host.example.test")
	// The remote already holds a.md's exact change (same tree, other commit): the
	// rebase drops the local a.md commit as already applied.
	e.remoteMoves(t, "a.md", "a.md\n")
	preview, _, _ := e.run(t, false, true)
	var pre reauthorReport
	if err := json.Unmarshal([]byte(preview), &pre); err != nil || len(pre.Commits) != 2 || pre.Behind != 1 {
		t.Fatalf("preview %v %+v", err, pre)
	}
	out, errOut, code := e.run(t, true, true)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	var rep reauthorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	branch := reauthorGit(t, e.root, "branch", "--show-current")
	pushed := reauthorGit(t, e.bare, "rev-parse", "--short=10", branch)
	if len(rep.Commits) != 1 || rep.Commits[0].SHA != pushed || rep.Commits[0].SHA == pre.Commits[1].SHA || !rep.Pushed {
		t.Errorf("report = %+v, pushed head %s, preview %+v", rep.Commits, pushed, pre.Commits)
	}
}

// After --apply the report describes what was done: rebased instead of behind,
// and the rewritten commits marked as rewritten.
func TestKBReauthorAppliedReportDescribesTheRun(t *testing.T) {
	e := newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	e.remoteMoves(t, "x.md", "x\n")
	out, errOut, code := e.run(t, true, false)
	if code != 0 || strings.Contains(out, "behind: --apply") || !strings.Contains(out, "rebased onto origin/") {
		t.Errorf("text code=%d out=%q err=%q", code, out, errOut)
	}
	e = newReauthorEnv(t, true)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	e.remoteMoves(t, "x.md", "x\n")
	out, _, code = e.run(t, true, true)
	var rep reauthorReport
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil {
		t.Fatalf("json code=%d out=%s", code, out)
	}
	if rep.Behind != 0 || rep.Rebased != 1 || len(rep.Commits) != 1 || !rep.Commits[0].Rewrite || rep.Rewritten != 1 || !rep.Pushed {
		t.Errorf("report = %+v", rep)
	}
}

// newNeverPushedEnv is a KB clone whose branch was never pushed: the remote is
// an empty bare repository guarded by the membership rule, so the scaffold's
// first push is what it refuses (#2863).
func newNeverPushedEnv(t *testing.T) reauthorEnv {
	t.Helper()
	base := t.TempDir()
	e := reauthorEnv{data: filepath.Join(base, "data"), config: filepath.Join(base, "config.yaml"), bare: filepath.Join(base, "remote.git")}
	e.root = filepath.Join(e.data, "kb-a")
	if _, err := kb.Init(e.root); err != nil {
		t.Fatal(err)
	}
	reauthorGit(t, base, "init", "-q", "--bare", e.bare)
	reauthorGit(t, e.root, "remote", "add", "origin", e.bare)
	hook, err := os.ReadFile(filepath.Join("..", "..", "test", "forge", "pre-receive.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string][]byte{
		filepath.Join(e.bare, "hooks", "pre-receive"):        hook,
		filepath.Join(e.bare, "hooks", "allowed-identities"): []byte("ada@example.test\n"),
		e.config: []byte("http: \"127.0.0.1:0\"\ngit:\n  identities:\n    default: \"" + reauthorAda + "\"\n"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(path, "pre-receive") {
			mode = 0o755
		}
		if err := os.WriteFile(path, body, mode); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// A branch never pushed: the preview lists every commit from the root and says
// there is no upstream yet; --apply re-authors them all, keeps dates, messages
// and trailers, and the push creates origin/<branch> (#2863).
func TestKBReauthorNeverPushedBranch(t *testing.T) {
	e := newNeverPushedEnv(t)
	commitInKB(t, e.root, "a.md", "tok-1", "cartographer@host.example.test")
	branch := reauthorGit(t, e.root, "branch", "--show-current")
	total := reauthorGit(t, e.root, "rev-list", "--count", "HEAD")
	datesBefore := reauthorGit(t, e.root, "log", "--reverse", "--format=%ad|%cd", "--date=raw")
	msgsBefore := reauthorGit(t, e.root, "log", "--reverse", "--format=%B")
	head := reauthorGit(t, e.root, "rev-parse", "HEAD")

	out, errOut, code := e.run(t, false, false)
	if code != 0 || !strings.Contains(out, "no upstream yet") || !strings.Contains(out, "would be re-authored") {
		t.Fatalf("preview code=%d out=%q err=%q", code, out, errOut)
	}
	out, _, code = e.run(t, false, true)
	var rep reauthorReport
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil {
		t.Fatalf("json code=%d out=%s", code, out)
	}
	if !rep.NoUpstream || rep.Upstream != "" || strings.TrimSpace(total) != itoa(len(rep.Commits)) || !rep.Commits[0].Rewrite {
		t.Errorf("report = %+v, total %s", rep, total)
	}
	if reauthorGit(t, e.root, "rev-parse", "HEAD") != head {
		t.Fatal("the preview moved HEAD")
	}

	if _, errOut, code = e.run(t, true, false); code != 0 {
		t.Fatalf("apply code=%d stderr=%s", code, errOut)
	}
	if got := reauthorGit(t, e.bare, "rev-parse", "--verify", branch); got == "" {
		t.Fatal("the branch was not created on the remote")
	}
	if !gitx.RemoteBranchExists(e.root, "origin", branch) {
		t.Error("origin/" + branch + " does not exist after the push")
	}
	if got := reauthorGit(t, e.bare, "log", branch, "--format=%an <%ae> | %cn <%ce>"); strings.Contains(got, "T <") || strings.Count(got, reauthorAda+" | "+reauthorAda) != len(rep.Commits) {
		t.Errorf("remote identities = %q", got)
	}
	if reauthorGit(t, e.bare, "log", "--reverse", "--format=%ad|%cd", "--date=raw", branch) != datesBefore {
		t.Error("a date changed")
	}
	if reauthorGit(t, e.bare, "log", "--reverse", "--format=%B", branch) != msgsBefore {
		t.Error("a message or trailer changed")
	}
	if out, _, code := e.run(t, true, false); code != 0 || !strings.Contains(out, "nothing to re-author") {
		t.Errorf("second run: code=%d out=%s", code, out)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
