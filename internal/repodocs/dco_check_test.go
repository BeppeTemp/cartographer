package repodocs

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// dcoRepo is a fresh repository with one base commit; commit adds an empty commit
// by the given author with the given message and returns nothing: the test reads
// the range base..HEAD.
type dcoRepo struct {
	t   *testing.T
	dir string
}

func newDCORepo(t *testing.T) *dcoRepo {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on POSIX shells; bash on Windows may be WSL")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	r := &dcoRepo{t: t, dir: t.TempDir()}
	r.git("init", "-q")
	r.commit("Base Author", "base@example.com", "chore: base")
	r.git("tag", "base")
	return r
}

func (r *dcoRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_COMMITTER_NAME=ci", "GIT_COMMITTER_EMAIL=ci@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *dcoRepo) commit(name, email, msg string) {
	r.t.Helper()
	r.git("-c", "user.name="+name, "-c", "user.email="+email, "commit", "-q", "--allow-empty", "--author", name+" <"+email+">", "-m", msg)
}

func (r *dcoRepo) check(flags ...string) (string, bool) {
	r.t.Helper()
	return r.run(nil, flags...)
}

// run executes the script on base..HEAD with the extra environment and flags.
func (r *dcoRepo) run(env []string, flags ...string) (string, bool) {
	r.t.Helper()
	args := append([]string{filepath.Join(repoRoot(r.t), "scripts", "dco-check.sh")}, flags...)
	cmd := exec.Command("bash", append(args, "base", "HEAD")...)
	cmd.Dir = r.dir
	cmd.Env = append(append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "DCO_WARN="), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// Each commit of a pull request is signed off by its own author, anywhere in the
// message; a bot and a merge are skipped; a stranger's line or a missing one fails,
// naming the commit and the fix.
func TestDCOCheck(t *testing.T) {
	r := newDCORepo(t)
	r.commit("Ada Lovelace", "ada@example.com", "feat: one\n\nWhy.\n\nSigned-off-by: Ada Lovelace <ADA@example.com>")
	// Beside `Closes #n` git parses no trailer block: the line still counts.
	r.commit("Ada Lovelace", "ada@example.com", "fix: two\n\nSigned-off-by: Ada Lovelace <ada@example.com>\nCloses #12")
	r.commit("dependabot[bot]", "49699333+dependabot[bot]@users.noreply.github.com", "build(deps): bump")
	if out, ok := r.check(); !ok || !strings.Contains(out, "2 commit(s) checked") {
		t.Fatalf("signed-off commits pass and a bot is not counted:\n%s", out)
	}

	r.commit("Ada Lovelace", "ada@example.com", "docs: three\n\nSigned-off-by: Someone Else <else@example.com>")
	r.commit("Ada Lovelace", "ada@example.com", "docs: four")
	r.commit("Ada Lovelace", "ada@example.com", "docs: five\n\n  Signed-off-by: Ada Lovelace <ada@example.com>")
	out, ok := r.check()
	if ok {
		t.Fatalf("commits without their author's sign-off passed:\n%s", out)
	}
	for _, want := range []string{"docs: three", "docs: four", "docs: five", "git rebase --signoff"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not name %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "fix: two") {
		t.Errorf("a signed-off commit is reported:\n%s", out)
	}

	// Report only: the same commits pass, named in one ::warning:: annotation with the fix.
	for _, warn := range []struct {
		name  string
		env   []string
		flags []string
	}{{"--warn", nil, []string{"--warn"}}, {"DCO_WARN=1", []string{"DCO_WARN=1"}, nil}} {
		out, ok := r.run(warn.env, warn.flags...)
		if !ok {
			t.Fatalf("%s: a missing sign-off must only warn (exit 0):\n%s", warn.name, out)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 1 || !strings.HasPrefix(lines[0], "::warning title=DCO sign-off missing::") {
			t.Fatalf("%s: the report is not one ::warning:: annotation:\n%s", warn.name, out)
		}
		for _, want := range []string{"3 of 5 commit(s) not signed off", "docs: three", "docs: four", "docs: five", "git commit --amend --no-edit -s", "git rebase --signoff", "%0A"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: the warning does not name %q:\n%s", warn.name, want, out)
			}
		}
	}

	// A subject cannot end the annotation or start a workflow command of its own.
	r.commit("Ada Lovelace", "ada@example.com", "docs: six 100% %0A\r::error::planted")
	out, ok = r.check("--warn")
	if !ok || strings.Count(out, "\n") != 1 || strings.Contains(out, "\n::error::") || !strings.Contains(out, "100%25 %250A") {
		t.Errorf("a subject escaped the annotation:\n%q", out)
	}
	// Every commit signed off: no warning, the usual line.
	s := newDCORepo(t)
	s.commit("Ada Lovelace", "ada@example.com", "feat: one\n\nSigned-off-by: Ada Lovelace <ada@example.com>")
	if out, ok := s.check("--warn"); !ok || strings.Contains(out, "::warning") || !strings.Contains(out, "1 commit(s) checked") {
		t.Errorf("a signed-off range warns:\n%s", out)
	}

	// A merge commit adds no change of its own.
	m := newDCORepo(t)
	m.git("checkout", "-q", "-b", "side")
	m.commit("Ada Lovelace", "ada@example.com", "feat: side\n\nSigned-off-by: Ada Lovelace <ada@example.com>")
	m.git("checkout", "-q", "-")
	m.commit("Ada Lovelace", "ada@example.com", "feat: main\n\nSigned-off-by: Ada Lovelace <ada@example.com>")
	m.git("-c", "user.name=x", "-c", "user.email=x@example.com", "merge", "-q", "--no-ff", "-m", "merge side", "side")
	if out, ok := m.check(); !ok || !strings.Contains(out, "2 commit(s) checked") {
		t.Fatalf("a merge commit is not skipped:\n%s", out)
	}
}

// The workflow runs the script on the PR's own range in report-only mode (the check
// warns and the job stays green, D-new-dco-sign-off), the shas passed through the
// environment and never interpolated into the shell.
func TestDCOWorkflowRunsTheScript(t *testing.T) {
	wf := readFile(t, repoRoot(t), ".github/workflows/dco.yml")
	for _, want := range []string{
		"BASE_SHA: ${{ github.event.pull_request.base.sha }}",
		"HEAD_SHA: ${{ github.event.pull_request.head.sha }}",
		`run: scripts/dco-check.sh --warn "$BASE_SHA" "$HEAD_SHA"`,
		"fetch-depth: 0",
		"persist-credentials: false",
		"permissions:\n  contents: read",
	} {
		if !strings.Contains(wf, want) {
			t.Errorf(".github/workflows/dco.yml lacks %q", want)
		}
	}
	if !strings.Contains(readFile(t, repoRoot(t), "CONTRIBUTING.md"), "## Developer Certificate of Origin") {
		t.Error("CONTRIBUTING.md has no §Developer Certificate of Origin, which the script and the workflow cite")
	}
}
