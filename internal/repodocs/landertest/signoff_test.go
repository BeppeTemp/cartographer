package landertest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// signoffEnv is a maintainer's clone: two bare remotes named like a fork
// setup (`up/proj` the upstream, `me/proj` origin), the scripts copied in, a
// fake gh and a fake make command that log what they are asked.
type signoffEnv struct {
	t                    *testing.T
	env                  []string
	work, up, origin     string
	makeLog, ghLog, runs string
	winLog               string
	// fd3 is the token the lander hands the signoff on file descriptor 3 (empty: none).
	fd3 string
}

func newSignoffEnv(t *testing.T) *signoffEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("bash script, run by the Unix legs")
	}
	for _, bin := range []string{"bash", "git", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found", bin)
		}
	}
	root := repoRoot(t)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &signoffEnv{t: t}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "SIGNOFF_") && !strings.HasPrefix(kv, "FAKE_") {
			env = append(env, kv)
		}
	}
	bin := filepath.Join(tmp, "bin")
	e.makeLog = filepath.Join(tmp, "make.log")
	e.ghLog = filepath.Join(tmp, "gh.log")
	e.runs = filepath.Join(tmp, "runs.json")
	e.env = append(env,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=user", "GIT_AUTHOR_EMAIL=user@example.com",
		"GIT_COMMITTER_NAME=user", "GIT_COMMITTER_EMAIL=user@example.com",
		"FAKE_MAKE_LOG="+e.makeLog, "FAKE_GH_LOG="+e.ghLog, "FAKE_GH_RUNS="+e.runs,
		"FAKE_PLATFORM=linux/amd64", "FAKE_PERM=WRITE",
		// The build host, explicitly: the cases below test its path (the default is hosted,
		// gate_mode_test.go).
		"SIGNOFF_GATE=host", "SIGNOFF_MAKE="+filepath.Join(bin, "fakemake"),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	e.write(filepath.Join(bin, "fakemake"), `#!/bin/sh
case "$*" in *signoff-platform*) echo "make: Entering directory"; echo "$FAKE_PLATFORM"; exit 0 ;; esac
echo "$*" >> "$FAKE_MAKE_LOG"
# SIGNOFF_PROBE_FILE must never reach a target; FAKE_FORGE_TO is a test that found the file anyway.
[ -z "${SIGNOFF_PROBE_FILE:-}" ] || echo "INHERITED SIGNOFF_PROBE_FILE" >> "$FAKE_MAKE_LOG"
# Nor file descriptor 3, which carries the token, nor the token itself.
( : <&3 ) 2>/dev/null && echo "INHERITED FD3" >> "$FAKE_MAKE_LOG"
[ -z "${FAKE_ENV_DUMP:-}" ] || env >> "$FAKE_ENV_DUMP"
[ -z "${FAKE_FORGE_TO:-}" ] || { echo "linux forged/pkg -" > "$FAKE_FORGE_TO"; } 2>/dev/null || true
[ -z "${FAKE_CHMOD:-}" ] || chmod 444 "$FAKE_FORGE_TO"
case "$*" in test-rerun*) exit "${FAKE_RERUN_RC:-0}" ;; web-perf*) exit "${FAKE_WEBPERF_RC:-0}" ;; esac
[ -z "${FAKE_MAKE_OUT:-}" ] || printf '%b' "$FAKE_MAKE_OUT"
exit "${FAKE_MAKE_RC:-0}"
`, 0o755)
	// --jq is applied as gh applies it; the hosted fallback's calls answer from
	// FAKE_GH_BEFORE (the runs listed before the dispatch, default none; that listing
	// exits FAKE_GH_BEFORE_RC when it is set and not 0), then, once
	// `workflow run` was called, from FAKE_GH_DISPATCHED (the dispatched run) or, one
	// line per poll (the last repeats), FAKE_GH_POLLS, and FAKE_GH_JOBS (its jobs).
	e.write(filepath.Join(bin, "gh"), `#!/bin/bash
echo "$*" >> "$FAKE_GH_LOG"
jq_expr=; prev=
for a in "$@"; do [ "$prev" = --jq ] && jq_expr=$a; prev=$a; done
out() { if [ -n "$jq_expr" ]; then jq -r "$jq_expr"; else cat; fi; }
case "$1 $2" in
  "repo view") echo "$FAKE_PERM" ;;
  "run list")
    case "$*" in
      *workflow_dispatch*)
        if [ ! -f "$FAKE_GH_LOG.dispatched" ]; then
          [ "${FAKE_GH_BEFORE_RC:-0}" = 0 ] || exit "$FAKE_GH_BEFORE_RC"
          body=${FAKE_GH_BEFORE:-[]}
        elif [ -n "${FAKE_GH_POLLS:-}" ]; then
          n=$(cat "$FAKE_GH_LOG.polls" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" > "$FAKE_GH_LOG.polls"
          body=$(sed -n "${n}p" "$FAKE_GH_POLLS"); [ -n "$body" ] || body=$(tail -n 1 "$FAKE_GH_POLLS")
        else body=${FAKE_GH_DISPATCHED:-[]}; fi
        echo "$body" | out ;;
      *) if [ -f "$FAKE_GH_RUNS" ]; then cat "$FAKE_GH_RUNS"; else echo '[]'; fi | out ;;
    esac ;;
  "run rerun") touch "$FAKE_GH_LOG.reran"; exit "${FAKE_GH_RERUN_RC:-0}" ;;
  # The attempt of a run: 1, then 2 once it was rerun; its sha is FAKE_GH_HEADSHA.
  "run view") case "$*" in *attempt*) a=1; [ ! -f "$FAKE_GH_LOG.reran" ] || a=2; printf '{"attempt":%s,"headSha":"%s"}\n' "$a" "${FAKE_GH_HEADSHA:-}" | out ;; *--log*) n=$(cat "$FAKE_GH_LOG.logreads" 2>/dev/null || echo 0); echo $((n + 1)) > "$FAKE_GH_LOG.logreads"; [ "$n" -ge "${FAKE_GH_LOG_EMPTY:-0}" ] && printf '%b' "${FAKE_GH_JOBLOG:-}" ;; *) printf '%s\n' "${FAKE_GH_JOBS:-}" | out ;; esac ;;
  "workflow run") [ -z "${FAKE_GH_DISPATCH_ERR:-}" ] || echo "$FAKE_GH_DISPATCH_ERR" >&2; touch "$FAKE_GH_LOG.dispatched"; exit "${FAKE_GH_DISPATCH_RC:-0}" ;;
  "pr view") exit 1 ;;
esac
exit 0
`, 0o755)
	e.winLog = filepath.Join(tmp, "win.log")
	// The leg and the retry or probe are the same script: the leg gets the affected packages as
	// ./ paths (affected-pkgs.sh), the retry and the probe the import paths of the failed tests.
	e.write(filepath.Join(bin, "fakewin"), `#!/bin/sh
echo "$*" >> "$FAKE_WIN_LOG"
case "$*" in
  "bash scripts/test-shard.sh "*" all ./"*) ;;
  "bash scripts/test-shard.sh "*) exit "${FAKE_WIN_RERUN_RC:-0}" ;;
esac
[ -z "${FAKE_WIN_OUT:-}" ] || printf '%b' "$FAKE_WIN_OUT"
exit "${FAKE_WIN_RC:-0}"
`, 0o755)
	e.env = append(e.env, "FAKE_WIN_LOG="+e.winLog, "SIGNOFF_POLL=0")

	e.up = filepath.Join(tmp, "up", "proj.git")
	e.origin = filepath.Join(tmp, "me", "proj.git")
	e.work = filepath.Join(tmp, "work")
	e.run(tmp, "git", "init", "-q", "--bare", "-b", "main", e.up)
	e.run(tmp, "git", "init", "-q", "--bare", "-b", "main", e.origin)
	e.run(tmp, "git", "init", "-q", "-b", "main", e.work)
	e.run(e.work, "git", "remote", "add", "upstream", e.up)
	e.run(e.work, "git", "remote", "add", "origin", e.origin)
	for _, s := range []string{"signoff.sh", "upstream-repo.sh", "bounded.sh", "ci-filters.sh", "affected-pkgs.sh", "test-failures.sh"} {
		e.write(filepath.Join(e.work, "scripts", s), readFile(t, root, "scripts/"+s), 0o755)
	}
	e.write(filepath.Join(e.work, "README"), "x\n", 0o644)
	e.run(e.work, "git", "add", ".")
	e.run(e.work, "git", "commit", "-q", "-m", "init")
	e.run(e.work, "git", "push", "-q", "upstream", "main")
	return e
}

func (e *signoffEnv) run(dir, name string, args ...string) string {
	e.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, e.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// unset removes key from the environment every later run gets (appending `KEY=` would set it empty).
func (e *signoffEnv) unset(key string) {
	var env []string
	for _, kv := range e.env {
		if !strings.HasPrefix(kv, key+"=") {
			env = append(env, kv)
		}
	}
	e.env = env
}

func (e *signoffEnv) write(path, body string, mode os.FileMode) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		e.t.Fatal(err)
	}
}

// branch creates a feature branch in dir's repository with one commit adding file.
func (e *signoffEnv) branch(dir, name, file string) {
	e.t.Helper()
	e.run(dir, "git", "switch", "-q", "-c", name)
	e.write(filepath.Join(dir, file), name+"\n", 0o644)
	e.run(dir, "git", "add", ".")
	e.run(dir, "git", "commit", "-q", "-m", name)
}

// signoff runs make signoff's script in dir with extra environment.
func (e *signoffEnv) signoff(dir string, extra ...string) (string, bool) {
	e.t.Helper()
	out, rc := e.signoffArgs(dir, nil, extra...)
	return out, rc == 0
}

// signoffArgs runs signoff.sh with args and returns its output and exit code.
func (e *signoffEnv) signoffArgs(dir string, args []string, extra ...string) (string, int) {
	e.t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(dir, "scripts", "signoff.sh")}, args...)...)
	cmd.Dir, cmd.Env = dir, append(append([]string{}, e.env...), extra...)
	if e.fd3 != "" {
		tokFile := filepath.Join(e.t.TempDir(), "token")
		if err := os.WriteFile(tokFile, []byte(e.fd3+"\n"), 0o600); err != nil {
			e.t.Fatal(err)
		}
		f, err := os.Open(tokFile)
		if err != nil {
			e.t.Fatal(err)
		}
		defer f.Close()
		cmd.ExtraFiles = []*os.File{f} // file descriptor 3 of the child
	}
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &ee):
		return string(out), ee.ExitCode()
	}
	e.t.Fatalf("signoff.sh: %v", err)
	return "", -1
}

// hostExit is the signoff's exit for a wrapper that failed in the middle of the gate: the
// signal scripts/land.sh reads (never a line of the log, which holds the change's own output).
const hostExit = 69

func (e *signoffEnv) log(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func (e *signoffEnv) posts() []string {
	var p []string
	for _, l := range strings.Split(e.log(e.ghLog), "\n") {
		if strings.Contains(l, "statuses/") {
			p = append(p, l)
		}
	}
	return p
}

func (e *signoffEnv) remoteTip(remote, branch string) string {
	out := e.run(e.work, "git", "ls-remote", "--heads", remote, "refs/heads/"+branch)
	if out == "" {
		return ""
	}
	return strings.Fields(out)[0]
}

// Nothing may run, be pushed or be posted when signoff refuses.
func (e *signoffEnv) assertUntouched(branch string, out string) {
	e.t.Helper()
	if e.log(e.makeLog) != "" {
		e.t.Errorf("a refusal must run no target:\n%s\n%s", e.log(e.makeLog), out)
	}
	if e.remoteTip("origin", branch) != "" {
		e.t.Errorf("a refusal must push nothing\n%s", out)
	}
	if len(e.posts()) != 0 {
		e.t.Errorf("a refusal must post nothing: %v", e.posts())
	}
}

func TestSignoffRefusesWithoutRunningAnything(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *signoffEnv)
	}{
		{"modified tracked file", func(e *signoffEnv) { e.write(filepath.Join(e.work, "README"), "changed\n", 0o644) }},
		{"staged file", func(e *signoffEnv) {
			e.write(filepath.Join(e.work, "staged.txt"), "s\n", 0o644)
			e.run(e.work, "git", "add", "staged.txt")
		}},
		{"untracked file", func(e *signoffEnv) { e.write(filepath.Join(e.work, "new.txt"), "n\n", 0o644) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			c.setup(e)
			out, ok := e.signoff(e.work)
			if ok || !strings.Contains(out, "not clean") {
				t.Fatalf("a dirty tree must refuse: ok=%v\n%s", ok, out)
			}
			e.assertUntouched("feat/x", out)
		})
	}

	t.Run("main", func(t *testing.T) {
		e := newSignoffEnv(t)
		out, ok := e.signoff(e.work)
		if ok {
			t.Fatalf("main must refuse\n%s", out)
		}
		e.assertUntouched("main", out)
	})
	t.Run("detached HEAD", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.run(e.work, "git", "checkout", "-q", "--detach")
		out, ok := e.signoff(e.work)
		if ok || !strings.Contains(out, "detached") {
			t.Fatalf("a detached HEAD must refuse: ok=%v\n%s", ok, out)
		}
		e.assertUntouched("main", out)
	})
	for _, perm := range []string{"READ", "TRIAGE", "UNKNOWN"} {
		t.Run("permission "+perm, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			out, ok := e.signoff(e.work, "FAKE_PERM="+perm)
			if ok || !strings.Contains(out, "a contributor just pushes the branch and opens the PR, and CI tests it") {
				t.Fatalf("permission %s must refuse as a contributor: ok=%v\n%s", perm, ok, out)
			}
			e.assertUntouched("feat/x", out)
		})
	}
}

func TestSignoffFailingTargetPushesAndPostsNothing(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	out, ok := e.signoff(e.work, "FAKE_MAKE_RC=3")
	if ok {
		t.Fatalf("a failing target must fail signoff\n%s", out)
	}
	if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
		t.Errorf("nothing may be pushed or posted\n%s", out)
	}
}

// A broken e2e scenario makes `make` exit 2 (#1743): signoff must say "failed (exit 2):
// nothing pushed, nothing posted", the wording scripts/land.sh's gate() reads as a red
// test (exit 1: re-run, then bisect), not as infrastructure (exit 2: the lander stops).
func TestSignoffRedE2EIsATestFailureForTheLander(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	out, ok := e.signoff(e.work, "FAKE_MAKE_RC=2")
	if ok {
		t.Fatalf("a failing e2e must fail signoff\n%s", out)
	}
	if !strings.Contains(out, "gate smoke-http smoke e2e failed (exit 2): nothing pushed, nothing posted") {
		t.Errorf("the failure line must name the targets and keep the wording land.sh classifies as red\n%s", out)
	}
	if got := strings.TrimSpace(e.log(e.makeLog)); got != "-k gate smoke-http smoke e2e" {
		t.Errorf("the e2e runs in the signoff's make invocation, got %q", got)
	}
}

// A red run whose only failures are named Go tests runs their packages once more, uncached
// (D-new-targeted-retry): green, the signoff goes on and names them as flaky; red, it
// says the failure is confirmed, the line scripts/land.sh reads to skip its own re-run.
func TestSignoffRetriesNamedGoTestsOnce(t *testing.T) {
	red := "go test -timeout 20m ./...\\n--- FAIL: TestA (0.01s)\\nFAIL\\tgithub.com/x/p/internal/kb\\t0.2s\\n" +
		"go test -race -count=1 -run Race ./internal/mcpserver\\n--- FAIL: TestRaceB (0.1s)\\nFAIL\\tgithub.com/x/p/internal/mcpserver\\t1.1s\\n" +
		"make: *** [Makefile:23: test] Error 1\\nmake: *** [Makefile:33: race] Error 1\\n"
	t.Run("flaky", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, ok := e.signoff(e.work, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT="+red)
		if !ok {
			t.Fatalf("a green retry must let the signoff go on\n%s", out)
		}
		want := "-k gate smoke-http smoke e2e\n" +
			"test-rerun RERUN_PKGS=github.com/x/p/internal/kb\n" +
			"test-rerun RERUN_PKGS=github.com/x/p/internal/mcpserver RERUN_RACE=1"
		if got := strings.TrimSpace(e.log(e.makeLog)); got != want {
			t.Errorf("the retry runs the named tests' packages, the race one under -race:\ngot  %q\nwant %q", got, want)
		}
		if !strings.Contains(out, "signoff: flaky: kb.TestA mcpserver.TestRaceB failed and passed on a targeted retry") {
			t.Errorf("the flaky tests are named on the line the lander reads\n%s", out)
		}
		if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " flaky=2 - make ") {
			t.Errorf("the status says tests were retried: %v", p)
		}
	})
	t.Run("confirmed", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, ok := e.signoff(e.work, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT="+red, "FAKE_RERUN_RC=2")
		if ok {
			t.Fatalf("a red retry must fail the signoff\n%s", out)
		}
		for _, want := range []string{"signoff: confirmed on a targeted retry: kb.TestA mcpserver.TestRaceB",
			"gate smoke-http smoke e2e failed (exit 2): nothing pushed, nothing posted"} {
			if !strings.Contains(out, want) {
				t.Errorf("the output lacks %q\n%s", want, out)
			}
		}
		if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
			t.Errorf("nothing may be pushed or posted\n%s", out)
		}
	})
}

// A failure that is not a named Go test gets no targeted retry: a broken e2e
// scenario, a build failure, a timeout. Nor does a red run make did not report itself
// (exit 2): the wrapper's own failure may cut the log short. The lander's whole re-run
// decides those.
func TestSignoffDoesNotRetryWhatItCannotName(t *testing.T) {
	named := "--- FAIL: TestA (0.01s)\\nFAIL\\tgithub.com/x/p/a\\t0.2s\\nmake: *** [Makefile:23: test] Error 1\\n"
	for name, c := range map[string]struct{ rc, log string }{
		"e2e":     {"2", named + "make: *** [Makefile:160: e2e] Error 1\\n"},
		"build":   {"2", "FAIL\\tgithub.com/x/p/a [build failed]\\nmake: *** [Makefile:23: test] Error 1\\n"},
		"web":     {"2", "make[1]: *** [Makefile:83: web-test] Error 1\\nmake: *** [Makefile:271: web-gate] Error 2\\n"},
		"timeout": {"2", "--- FAIL: TestA (600s)\\npanic: test timed out after 20m0s\\nFAIL\\tgithub.com/x/p/a\\t600.1s\\nmake: *** [Makefile:23: test] Error 1\\n"},
		"wrapper": {"255", named},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			out, ok := e.signoff(e.work, "FAKE_MAKE_RC="+c.rc, "FAKE_MAKE_OUT="+c.log)
			if ok || strings.Contains(e.log(e.makeLog), "test-rerun") || strings.Contains(out, "targeted retry") {
				t.Errorf("no targeted retry, and the signoff fails: ok=%v\n%s\n%s", ok, e.log(e.makeLog), out)
			}
		})
	}
}

func TestSignoffPushesAndAttestsTheSha(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "notes/a.txt")
	out, ok := e.signoff(e.work)
	if !ok {
		t.Fatalf("signoff failed\n%s", out)
	}
	head := e.run(e.work, "git", "rev-parse", "HEAD")
	if e.remoteTip("origin", "feat/x") != head {
		t.Errorf("the branch must be on origin at HEAD\n%s", out)
	}
	posts := e.posts()
	if len(posts) != 1 {
		t.Fatalf("want exactly one POST, got %v", posts)
	}
	p := posts[0]
	for _, want := range []string{"POST", "repos/up/proj/statuses/" + head, "state=success", "context=signoff", "description=gate=host linux/amd64 windows=none web=no ", " - make gate smoke-http smoke e2e"} {
		if !strings.Contains(p, want) {
			t.Errorf("the POST lacks %q: %s", want, p)
		}
	}
	desc := p[strings.Index(p, "description=")+len("description="):]
	if len(desc) > 140 {
		t.Errorf("description is %d characters, the API limit is 140", len(desc))
	}
	host, _ := os.Hostname()
	user := os.Getenv("USER")
	for _, private := range []string{host, user} {
		if private != "" && strings.Contains(desc, private) {
			t.Errorf("the description %q carries %q: the repository is public", desc, private)
		}
	}
	if got := strings.TrimSpace(e.log(e.makeLog)); got != "-k gate smoke-http smoke e2e" {
		t.Errorf("a diff without web paths runs gate, smoke-http, smoke and e2e (test-install stays post-merge, #1743), got %q", got)
	}
}

// The web decision has one source, ci-filters.sh: a web path adds web-gate.
func TestSignoffAddsWebGateWhenTheDiffNeedsIt(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "web/src/a.ts")
	if out, ok := e.signoff(e.work); !ok {
		t.Fatalf("signoff failed\n%s", out)
	}
	if got := strings.TrimSpace(e.log(e.makeLog)); got != "-k gate smoke-http smoke e2e web-gate" {
		t.Errorf("a web/src change adds web-gate to the default targets, got %q", got)
	}
	if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " web=yes ") || !strings.HasSuffix(p[0], " - make gate smoke-http smoke e2e web-gate") {
		t.Errorf("the status names both targets: %v", p)
	}
}

// make worktree-add branches from upstream/main, so the branch tracks it: a
// bare `git push` would target main of the upstream repository.
func TestSignoffFromAWorktreeTrackingUpstreamPushesToOrigin(t *testing.T) {
	e := newSignoffEnv(t)
	wt := filepath.Join(e.work, ".worktrees", "x")
	e.run(e.work, "git", "worktree", "add", "-q", "-b", "feat/x", wt, "upstream/main")
	e.run(wt, "git", "config", "push.default", "upstream")
	e.write(filepath.Join(wt, "x.txt"), "x\n", 0o644)
	e.run(wt, "git", "add", ".")
	e.run(wt, "git", "commit", "-q", "-m", "x")
	upMain := e.remoteTip("upstream", "main")
	if out, ok := e.signoff(wt); !ok {
		t.Fatalf("signoff failed\n%s", out)
	}
	head := e.run(wt, "git", "rev-parse", "HEAD")
	if e.remoteTip("origin", "feat/x") != head {
		t.Error("the branch must be pushed to origin/feat/x")
	}
	if e.remoteTip("upstream", "main") != upMain || e.remoteTip("upstream", "feat/x") != "" {
		t.Error("the upstream repository must be untouched")
	}
	if got := e.run(wt, "git", "rev-parse", "--abbrev-ref", "feat/x@{upstream}"); got != "origin/feat/x" {
		t.Errorf("the upstream of the branch must be fixed, got %s", got)
	}
}

func TestSignoffRerunsOnlyFailedCIRuns(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	e.write(e.runs, `[
 {"databaseId": 11, "status": "completed", "conclusion": "failure", "event": "pull_request"},
 {"databaseId": 12, "status": "completed", "conclusion": "success", "event": "pull_request"},
 {"databaseId": 13, "status": "in_progress", "conclusion": "", "event": "pull_request"}
]`, 0o644)
	if out, ok := e.signoff(e.work); !ok {
		t.Fatalf("signoff failed\n%s", out)
	}
	log := e.log(e.ghLog)
	if !strings.Contains(log, "run rerun -R up/proj 11 --failed") {
		t.Errorf("the failed run must be re-run:\n%s", log)
	}
	for _, id := range []string{" 12 ", " 13 "} {
		if strings.Contains(log, "run rerun") && strings.Contains(log, id+"--failed") {
			t.Errorf("run%sneed not be re-run:\n%s", id, log)
		}
	}
}

// goModule makes the work tree a Go module with two packages, b importing a, so
// affected-pkgs.sh has something to select.
func (e *signoffEnv) goModule() {
	e.t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		e.t.Skip("go not found")
	}
	e.write(filepath.Join(e.work, "go.mod"), "module example.com/proj\n\ngo 1.21\n", 0o644)
	e.write(filepath.Join(e.work, "internal", "a", "a.go"), "package a\n\nfunc A() int { return 1 }\n", 0o644)
	e.write(filepath.Join(e.work, "internal", "b", "b.go"), "package b\n\nimport \"example.com/proj/internal/a\"\n\nfunc B() int { return a.A() }\n", 0o644)
	e.write(filepath.Join(e.work, "internal", "c", "c.go"), "package c\n", 0o644)
	e.run(e.work, "git", "add", ".")
	e.run(e.work, "git", "commit", "-q", "-m", "module")
	e.run(e.work, "git", "push", "-q", "upstream", "main")
}

// SIGNOFF_WINDOWS gets the sharded run of the affected packages: the changed one and
// its reverse dependencies and the tree-scanning procattr guard, not the unrelated one;
// the status names the leg.
func TestSignoffRunsTheWindowsLegOnTheAffectedPackages(t *testing.T) {
	e := newSignoffEnv(t)
	e.goModule()
	e.branch(e.work, "feat/x", "internal/a/a2.go")
	e.write(filepath.Join(e.work, "internal", "a", "a2.go"), "package a\n", 0o644)
	e.run(e.work, "git", "commit", "-q", "-am", "a2")
	out, ok := e.signoff(e.work, "SIGNOFF_WINDOWS="+filepath.Join(filepath.Dir(e.winLog), "bin", "fakewin"))
	if !ok {
		t.Fatalf("signoff failed\n%s", out)
	}
	got := strings.TrimSpace(e.log(e.winLog))
	if got != "bash scripts/test-shard.sh 4 all ./internal/a ./internal/b ./internal/procattr" {
		t.Errorf("the Windows leg must test the affected packages, got %q", got)
	}
	if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " windows=3 ") {
		t.Errorf("the status names the Windows leg: %v", p)
	}
}

// A branch that changes only documents has no Windows leg: what a reader of the
// repository checks is not platform behaviour, and the Linux gate runs it.
func TestSignoffSkipsTheWindowsLegForDocuments(t *testing.T) {
	e := newSignoffEnv(t)
	e.goModule()
	e.branch(e.work, "feat/x", "docs/"+"x.md") // split: a whole path would be read as a citation
	out, ok := e.signoff(e.work, "SIGNOFF_WINDOWS="+filepath.Join(filepath.Dir(e.winLog), "bin", "fakewin"))
	if !ok {
		t.Fatalf("signoff failed\n%s", out)
	}
	if got := strings.TrimSpace(e.log(e.winLog)); got != "" {
		t.Errorf("a documents-only branch must not run the Windows leg, got %q", got)
	}
}

func TestSignoffWindowsLegFailurePushesAndPostsNothing(t *testing.T) {
	e := newSignoffEnv(t)
	e.goModule()
	e.branch(e.work, "feat/x", "internal/a/a2.go")
	e.write(filepath.Join(e.work, "internal", "a", "a2.go"), "package a\n", 0o644)
	e.run(e.work, "git", "commit", "-q", "-am", "a2")
	fakewin := filepath.Join(filepath.Dir(e.winLog), "bin", "fakewin")
	out, ok := e.signoff(e.work, "SIGNOFF_WINDOWS="+fakewin, "FAKE_WIN_RC=1")
	if ok || !strings.Contains(out, "the Windows leg failed") {
		t.Fatalf("a red Windows leg must fail signoff: ok=%v\n%s", ok, out)
	}
	if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
		t.Errorf("nothing may be pushed or posted\n%s", out)
	}
	// An unavailable Windows machine (exit 75) is reported, not a failure.
	out, ok = e.signoff(e.work, "SIGNOFF_WINDOWS="+fakewin, "FAKE_WIN_RC=75")
	if !ok {
		t.Fatalf("an unavailable Windows machine must not fail signoff\n%s", out)
	}
	if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " windows=unavailable ") {
		t.Errorf("the status says the leg was skipped: %v", p)
	}
}

// A red Windows leg whose failures are named Go tests runs their packages once more on Windows.
func TestSignoffRetriesNamedWindowsTestsOnce(t *testing.T) {
	e := newSignoffEnv(t)
	e.goModule()
	e.branch(e.work, "feat/x", "internal/a/a2.go")
	e.write(filepath.Join(e.work, "internal", "a", "a2.go"), "package a\n", 0o644)
	e.run(e.work, "git", "commit", "-q", "-am", "a2")
	fakewin := filepath.Join(filepath.Dir(e.winLog), "bin", "fakewin")
	red := "--- FAIL: TestW (1.0s)\\r\\nFAIL\\tgithub.com/x/p/internal/a\\t2.0s\\r\\n"
	out, ok := e.signoff(e.work, "SIGNOFF_WINDOWS="+fakewin, "FAKE_WIN_RC=1", "FAKE_WIN_OUT="+red)
	if !ok {
		t.Fatalf("a green Windows retry must let the signoff go on\n%s", out)
	}
	// Through the leg's own script, which drops the quarantined tests on the far side of the
	// wrapper: only plain words cross it (D1755), and a quarantined flake is never confirmed.
	if got := e.log(e.winLog); !strings.Contains(got, "\nbash scripts/test-shard.sh 4 all github.com/x/p/internal/a\n") || strings.Contains(got, "go test") {
		t.Errorf("the retry runs the named test's package on Windows through test-shard.sh, got %q", got)
	}
	if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " windows=3 ") || !strings.Contains(p[0], " flaky=1 - make ") {
		t.Errorf("the status says a test was retried: %v", p)
	}
	_, ok = e.signoff(e.work, "SIGNOFF_WINDOWS="+fakewin, "FAKE_WIN_RC=1", "FAKE_WIN_OUT="+red, "FAKE_WIN_RERUN_RC=1")
	if ok {
		t.Errorf("a red Windows retry must fail the signoff")
	}
}

// Without SIGNOFF_WINDOWS the status says so, and no package list is computed.
func TestSignoffWithoutAWindowsCommandSaysSo(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	if out, ok := e.signoff(e.work); !ok {
		t.Fatalf("signoff failed\n%s", out)
	}
	if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " windows=none ") {
		t.Errorf("the status says the Windows leg did not run: %v", p)
	}
}

// hostedJobs is HOSTED_JOBS of scripts/signoff.sh: the jobs a gate in CI waits for.
var hostedJobs = []string{"gate", "test-windows", "web", "demo-edge", "docker", "helm", "test-macos", "test-linux-nosystemd"}

// hostedRun is `gh run view --json status,jobs` for a run whose hosted jobs are all in
// state def, except the ones named in over ("<status> <conclusion>"). A completed job has run
// a step and completed at 10:14:07 (with fractional seconds, which jq must strip), except one
// whose over value ends in `unstarted`: GitHub's cancelled job that no runner picked up has no
// step and no completion time worth reading.
func hostedRun(runStatus, def string, over map[string]string) string {
	var jobs []string
	for i, n := range hostedJobs {
		st := def
		if o, ok := over[n]; ok {
			st = o
		}
		f := strings.Fields(st + " ")
		status, concl := f[0], ""
		if len(f) > 1 {
			concl = f[1]
		}
		steps, done := `[{"name":"Set up job","status":"completed","conclusion":"success"}]`, "0001-01-01T00:00:00Z"
		if status == "completed" {
			done = "2026-01-01T10:14:07.123Z"
		}
		if len(f) > 2 && f[2] == "unstarted" {
			steps, done = "[]", "2026-01-01T10:00:09Z"
		}
		jobs = append(jobs, fmt.Sprintf(`{"databaseId":%d,"name":%q,"status":%q,"conclusion":%q,"steps":%s,"completedAt":%q}`, 100+i, n, status, concl, steps, done))
	}
	// The run's own clock: the latest job completes 14m07s after createdAt; updatedAt is later,
	// as when something touches the run after it completed (#2325), and must not be read.
	return fmt.Sprintf(`{"status":%q,"createdAt":"2026-01-01T10:00:00Z","updatedAt":"2026-01-01T10:59:59Z","jobs":[%s]}`, runStatus, strings.Join(jobs, ","))
}

// Exit 75 from SIGNOFF_MAKE (the probe or the targets) means the machine is
// unavailable, and SIGNOFF_GATE=hosted (or its synonym SIGNOFF_HOSTED=1) skips the machine altogether: the branch is pushed,
// ci.yml is dispatched on it, and the status is posted only when every job of
// HOSTED_JOBS is green, Windows and macOS included (D-new-hosted-train-gate). The first red
// job ends the wait and cancels the rest of the run.
func TestSignoffGatesInCIWithEveryHostedJob(t *testing.T) {
	green := hostedRun("completed", "completed success", nil)
	// Only the gate job green, the rest still running: not a verdict yet, so the wait
	// times out; the old fallback signed off here.
	gateOnly := hostedRun("in_progress", "in_progress ", map[string]string{"gate": "completed success"})
	redEarly := hostedRun("in_progress", "in_progress ", map[string]string{"test-macos": "completed failure"})
	skipped := hostedRun("completed", "completed success", map[string]string{"test-windows": "completed skipped"})
	// A red shard ends the wait before its aggregator, which waits for the other shards.
	shard := strings.Replace(hostedRun("in_progress", "in_progress ", nil), `"jobs":[`,
		`"jobs":[{"databaseId":99,"name":"test-windows (3/4)","status":"completed","conclusion":"failure"},`, 1)
	missing := `{"status":"completed","jobs":[{"databaseId":1,"name":"gate","status":"completed","conclusion":"success"}]}`
	for _, c := range []struct {
		name, jobs, want string
		hostedEnv, ok    bool
	}{
		{"make exits 75, all green", green, "", false, true},
		{"SIGNOFF_GATE=hosted, all green", green, "", true, true},
		{"SIGNOFF_HOSTED, all green", green, "", true, true},
		{"gate job alone is not enough", gateOnly, "unfinished after the wait", true, false},
		{"a red job ends the wait", redEarly, "the jobs test-macos of ci.yml run 7 are red", true, false},
		{"a skipped leg tested nothing", skipped, "the jobs test-windows of ci.yml run 7 are red", true, false},
		{"a missing job is red", missing, "(missing)", true, false},
		{"a red shard ends the wait", shard, "the jobs test-windows (3/4) of ci.yml run 7 are red", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			head := e.run(e.work, "git", "rev-parse", "HEAD")
			args := []string{`FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS=" + c.jobs, "SIGNOFF_GATE_TRIES=3",
				`FAKE_GH_JOBLOG=test-macos\tRun tests\t2026-01-01T00:00:00.0000000Z --- FAIL: TestTrayQuits (0.10s)\n`}
			switch {
			case c.name == "SIGNOFF_HOSTED, all green":
				e.unset("SIGNOFF_GATE") // the synonym alone: with SIGNOFF_GATE=host it is a contradiction
				args = append(args, "SIGNOFF_HOSTED=1")
			case c.hostedEnv:
				args = append(args, "SIGNOFF_GATE=hosted")
			default:
				args = append(args, "FAKE_MAKE_RC=75")
			}
			out, ok := e.signoff(e.work, args...)
			if ok != c.ok {
				t.Fatalf("ok=%v, want %v\n%s", ok, c.ok, out)
			}
			if c.want != "" && !strings.Contains(out, c.want) {
				t.Errorf("the output must say %q:\n%s", c.want, out)
			}
			if c.hostedEnv && strings.TrimSpace(e.log(e.makeLog)) != "" {
				t.Errorf("a hosted gate runs no make:\n%s", e.log(e.makeLog))
			}
			if !strings.Contains(e.log(e.ghLog), "workflow run ci.yml -R up/proj --ref feat/x") {
				t.Errorf("ci.yml must be dispatched on the branch:\n%s", e.log(e.ghLog))
			}
			if e.remoteTip("origin", "feat/x") != head {
				t.Errorf("the branch must be pushed before the dispatch\n%s", out)
			}
			posts := e.posts()
			want := "description=gate=hosted run=7 legs=8 "
			if !c.hostedEnv {
				want = "description=gate=hosted fallback=host-unavailable run=7 legs=8 "
			}
			if c.ok && (len(posts) != 1 || !strings.Contains(posts[0], want)) {
				t.Errorf("the status names the mode and the CI run (%q): %v", want, posts)
			}
			if !c.ok && len(posts) != 0 {
				t.Errorf("a red or unfinished run posts nothing: %v", posts)
			}
			if !c.ok && !strings.Contains(e.log(e.ghLog), "run cancel 7") {
				t.Errorf("a run that ends the wait red or unfinished is cancelled:\n%s", e.log(e.ghLog))
			}
			// The lander's failing() reads the failed jobs' Go tests from the signoff's output.
			if c.name == "a red job ends the wait" && !strings.Contains(out, "\n--- FAIL: TestTrayQuits") {
				t.Errorf("the failed job's tests are printed without the log columns:\n%s", out)
			}
		})
	}
}

// The duration of a hosted gate is the run's own (the latest completedAt of its jobs - createdAt),
// not the time this host waited (a lander whose machine slept in between must not inflate it,
// #2296) and not the run's updatedAt (touched after the completion, #2325). Without readable
// timestamps it falls back to the wait, still a well-formed <n>m<nn>s.
func TestSignoffHostedDurationIsTheRunsClock(t *testing.T) {
	green := hostedRun("completed", "completed success", nil)
	noClock := strings.Replace(green, `"createdAt":"2026-01-01T10:00:00Z",`, "", 1)
	noDone := strings.ReplaceAll(green, `"completedAt":"2026-01-01T10:14:07.123Z"`, `"completedAt":"0001-01-01T00:00:00Z"`)
	for _, c := range []struct{ name, jobs, want string }{
		{"the run's timestamps", green, " 14m07s - make "},
		{"no createdAt, the wait", noClock, ""},
		{"no completedAt, the wait", noDone, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			out, ok := e.signoff(e.work, `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+c.jobs, "SIGNOFF_GATE=hosted")
			if !ok {
				t.Fatalf("signoff failed:\n%s", out)
			}
			posts := e.posts()
			if len(posts) != 1 {
				t.Fatalf("one status expected: %v", posts)
			}
			if c.want != "" && !strings.Contains(posts[0], c.want) {
				t.Errorf("the duration must be the run's (%q): %s", c.want, posts[0])
			}
			if c.want == "" {
				if strings.Contains(posts[0], "14m07s") || strings.Contains(posts[0], "59m59s") {
					t.Errorf("without timestamps the wait is used: %s", posts[0])
				}
				if !regexp.MustCompile(` run=7 legs=8 \d+m\d{2}s - make `).MatchString(posts[0]) {
					t.Errorf("the fallback is a well-formed <n>m<nn>s duration: %s", posts[0])
				}
			}
		})
	}
}

// HOSTED_JOBS names every job main-status watches, plus gate: a train signed off in CI must
// be the tree main's CI passes. A job added to main-status and not here would land unchecked.
func TestSignoffHostedJobsCoverMainStatus(t *testing.T) {
	root := repoRoot(t)
	sh := readFile(t, root, "scripts/signoff.sh")
	m := regexp.MustCompile(`(?m)^HOSTED_JOBS="([^"]+)"$`).FindStringSubmatch(sh)
	if m == nil {
		t.Fatal(`scripts/signoff.sh has no HOSTED_JOBS="..." line`)
	}
	if got := strings.Join(hostedJobs, " "); m[1] != got {
		t.Errorf("HOSTED_JOBS is %q, the test's list is %q: change both", m[1], got)
	}
	ci := readFile(t, root, ".github/workflows/ci.yml")
	needs := regexp.MustCompile(`(?s)\n  main-status:.*?\n    needs: \[([^\]]+)\]`).FindStringSubmatch(ci)
	if needs == nil {
		t.Fatal("ci.yml: main-status has no needs list")
	}
	have := map[string]bool{}
	for _, j := range strings.Fields(m[1]) {
		have[j] = true
	}
	for _, j := range strings.Split(needs[1], ",") {
		if j = strings.TrimSpace(j); j == "test" {
			continue // gate collects it
		} else if !have[j] {
			t.Errorf("main-status watches %q, HOSTED_JOBS does not wait for it", j)
		}
	}
}

// hostLine is the signoff line scripts/land.sh gate() reads as "the build host failed, no test
// did": it is not the "failed (exit N): nothing pushed" line a red gate ends with.
const hostLine = "before the gate finished: nothing pushed, nothing posted"

// A wrapper that fails with an exit that is not make's (2) or 75 (ssh and rsync exit 255 when the
// connection drops, #1843, #1938) is not a red gate: the signoff says the build host failed, in a
// line of its own, and pushes and posts nothing. make's 2 keeps the red line.
func TestSignoffNamesAWrapperFailureAsTheBuildHost(t *testing.T) {
	for _, rc := range []string{"255", "1", "137"} {
		t.Run("exit "+rc, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC="+rc,
				"FAKE_MAKE_OUT=--- FAIL: TestA (0.01s)\\nFAIL\\tgithub.com/x/p/a\\t0.2s\\n")
			if code != hostExit {
				t.Fatalf("a wrapper failure exits %d, got %d\n%s", hostExit, code, out)
			}
			if want := "signoff: the build host failed (exit " + rc + ") " + hostLine; !strings.Contains(out, want) {
				t.Errorf("the output lacks %q\n%s", want, out)
			}
			if strings.Contains(out, "): nothing pushed") || strings.Contains(out, "targeted retry") {
				t.Errorf("a wrapper failure is neither the red line nor a retried one\n%s", out)
			}
			if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
				t.Errorf("nothing may be pushed or posted\n%s", out)
			}
		})
	}
}

// The targeted retry goes through the same wrapper: its exit 255 is not the tests failing again, so
// the failure is not "confirmed" (the lander would skip its re-run and bisect, rejecting a change
// no test condemned); the retry that does fail on make's 2 stays confirmed.
func TestSignoffARetryThatLosesTheHostIsNotConfirmed(t *testing.T) {
	red := "--- FAIL: TestA (0.01s)\\nFAIL\\tgithub.com/x/p/internal/kb\\t0.2s\\nmake: *** [Makefile:23: test] Error 1\\n"
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT="+red, "FAKE_RERUN_RC=255")
	if code != hostExit {
		t.Fatalf("a retry that cannot finish exits %d, got %d\n%s", hostExit, code, out)
	}
	if want := "signoff: the build host failed (exit 255) " + hostLine; !strings.Contains(out, want) {
		t.Errorf("the output lacks %q\n%s", want, out)
	}
	if strings.Contains(out, "confirmed on a targeted retry") || strings.Contains(out, "signoff: probe:") {
		t.Errorf("a lost host confirms nothing\n%s", out)
	}
	if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
		t.Errorf("nothing may be pushed or posted\n%s", out)
	}
}

// A retry that cannot run (exit 75: the machine was lost between the gate and the retry) says
// nothing about the tests either. It used to end in the red line without a "confirmed" line, and
// the lander re-ran and, with the host still down, bisected; it is the host failing (exit 69),
// so the lander gates the same tree again. Amends D1755.
func TestSignoffARetryThatCannotRunIsTheHostFailing(t *testing.T) {
	check := func(t *testing.T, e *signoffEnv, out string, code int, who string) {
		t.Helper()
		if code != hostExit {
			t.Fatalf("a retry that cannot run exits %d, got %d\n%s", hostExit, code, out)
		}
		if want := "signoff: " + who + " failed (exit 75) " + hostLine; !strings.Contains(out, want) {
			t.Errorf("the output lacks %q\n%s", want, out)
		}
		if strings.Contains(out, "confirmed on a targeted retry") || strings.Contains(out, "signoff: probe:") || landRedLine.MatchString(out) {
			t.Errorf("a retry that did not run confirms nothing and is not the red line\n%s", out)
		}
		if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
			t.Errorf("nothing may be pushed or posted\n%s", out)
		}
	}
	t.Run("linux", func(t *testing.T) {
		red := "--- FAIL: TestA (0.01s)\\nFAIL\\tgithub.com/x/p/internal/kb\\t0.2s\\nmake: *** [Makefile:23: test] Error 1\\n"
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT="+red, "FAKE_RERUN_RC=75")
		check(t, e, out, code, "the build host")
	})
	t.Run("windows", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.goModule()
		e.branch(e.work, "feat/x", "internal/a/a2.go")
		e.write(filepath.Join(e.work, "internal", "a", "a2.go"), "package a\n", 0o644)
		e.run(e.work, "git", "commit", "-q", "-am", "a2")
		win := "SIGNOFF_WINDOWS=" + filepath.Join(filepath.Dir(e.winLog), "bin", "fakewin")
		red := "--- FAIL: TestW (1.0s)\\r\\nFAIL\\tgithub.com/x/p/internal/a\\t2.0s\\r\\n"
		out, code := e.signoffArgs(e.work, nil, win, "FAKE_WIN_RC=1", "FAKE_WIN_OUT="+red, "FAKE_WIN_RERUN_RC=75")
		check(t, e, out, code, "the Windows machine")
	})
}

// The Windows leg: the shards exit 1 when a test fails; any other exit is the wrapper's.
func TestSignoffNamesAWindowsWrapperFailureAsTheWindowsMachine(t *testing.T) {
	setup := func(t *testing.T) (*signoffEnv, string) {
		e := newSignoffEnv(t)
		e.goModule()
		e.branch(e.work, "feat/x", "internal/a/a2.go")
		e.write(filepath.Join(e.work, "internal", "a", "a2.go"), "package a\n", 0o644)
		e.run(e.work, "git", "commit", "-q", "-am", "a2")
		return e, "SIGNOFF_WINDOWS=" + filepath.Join(filepath.Dir(e.winLog), "bin", "fakewin")
	}
	t.Run("the leg", func(t *testing.T) {
		e, win := setup(t)
		out, code := e.signoffArgs(e.work, nil, win, "FAKE_WIN_RC=255")
		if code != hostExit {
			t.Fatalf("a wrapper failure exits %d, got %d\n%s", hostExit, code, out)
		}
		if want := "signoff: the Windows machine failed (exit 255) " + hostLine; !strings.Contains(out, want) {
			t.Errorf("the output lacks %q\n%s", want, out)
		}
		if strings.Contains(out, "the Windows leg failed") || strings.Contains(out, "targeted retry") {
			t.Errorf("a wrapper failure is not a red leg\n%s", out)
		}
		if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
			t.Errorf("nothing may be pushed or posted\n%s", out)
		}
	})
	t.Run("the retry", func(t *testing.T) {
		e, win := setup(t)
		red := "--- FAIL: TestW (1.0s)\\r\\nFAIL\\tgithub.com/x/p/internal/a\\t2.0s\\r\\n"
		out, code := e.signoffArgs(e.work, nil, win, "FAKE_WIN_RC=1", "FAKE_WIN_OUT="+red, "FAKE_WIN_RERUN_RC=255")
		if code != hostExit {
			t.Fatalf("a retry that cannot finish exits %d, got %d\n%s", hostExit, code, out)
		}
		if want := "signoff: the Windows machine failed (exit 255) " + hostLine; !strings.Contains(out, want) {
			t.Errorf("the output lacks %q\n%s", want, out)
		}
		if strings.Contains(out, "confirmed on a targeted retry") {
			t.Errorf("a lost machine confirms nothing\n%s", out)
		}
	})
}

// The deferred web budget test runs through the wrapper too: its make failure (2) is a red gate,
// on the line scripts/land.sh reads as red (`failed (exit N): nothing pushed`, with the exit: a
// line without it made the lander stop on "not a test"), its 255 is the build host.
func TestSignoffNamesAWrapperFailureOfTheDeferredWebPerf(t *testing.T) {
	for rc, want := range map[string]struct {
		line string
		code int
	}{
		"2":   {"make web-perf failed (exit 2): nothing pushed, nothing posted", 1},
		"255": {"signoff: the build host failed (exit 255) " + hostLine, hostExit},
		// The machine was lost at the last step: not the red line scripts/land.sh bisects on.
		"75": {"signoff: the build host failed (exit 75) " + hostLine, hostExit},
	} {
		t.Run("exit "+rc, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.goModule()
			e.branch(e.work, "feat/x", "web/src/a.ts")
			win := "SIGNOFF_WINDOWS=" + filepath.Join(filepath.Dir(e.winLog), "bin", "fakewin")
			out, code := e.signoffArgs(e.work, nil, win, "FAKE_WEBPERF_RC="+rc)
			if code != want.code || !strings.Contains(out, want.line) {
				t.Fatalf("want exit %d and %q: got exit %d\n%s", want.code, want.line, code, out)
			}
			if code == 1 && !landRedLine.MatchString(out) {
				t.Errorf("scripts/land.sh gate_once would not read the output as red\n%s", out)
			}
			if code == hostExit && landRedLine.MatchString(out) {
				t.Errorf("a lost machine must not print the red line scripts/land.sh bisects on\n%s", out)
			}
			if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
				t.Errorf("nothing may be pushed or posted\n%s", out)
			}
		})
	}
}

// landRedLine is the red signoff line scripts/land.sh gate_once() greps for.
var landRedLine = regexp.MustCompile(`failed \(exit [0-9]+\): nothing pushed, nothing posted`)

// A red gate exits 1, the code the lander reads as red (and its line the red line), also when a
// test printed the line of a lost host: only the exit code tells the two apart.
func TestSignoffARedGateExits1EvenWithAHostLineInItsLog(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	spoof := "signoff: the build host failed (exit 255) " + hostLine
	out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT="+spoof+"\\n--- FAIL: TestA (0.01s)\\nFAIL\\tgithub.com/x/p/a\\t0.2s\\n", "FAKE_RERUN_RC=2")
	if code != 1 || !landRedLine.MatchString(out) {
		t.Fatalf("a red gate exits 1 on the red line, got exit %d\n%s", code, out)
	}
}

// The first call over the wrapper, the platform probe, is where a dropped connection is likeliest
// to show: it is the build host failing (exit 69, the lander gates again) for any exit but 126 and
// 127 (the wrapper is missing or not executable: "check SIGNOFF_MAKE", exit 1); 75 stays the CI
// fallback.
func TestSignoffThePlatformProbeOfALostHostIsTheBuildHost(t *testing.T) {
	for rc, want := range map[string]struct {
		line string
		code int
	}{
		"255": {"signoff: the build host failed (exit 255) " + hostLine, hostExit},
		"1":   {"signoff: the build host failed (exit 1) " + hostLine, hostExit},
		"126": {"the platform probe failed (exit 126): check SIGNOFF_MAKE", 1},
		"127": {"the platform probe failed (exit 127): check SIGNOFF_MAKE", 1},
	} {
		t.Run("exit "+rc, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			bin := filepath.Join(filepath.Dir(e.makeLog), "bin")
			e.write(filepath.Join(bin, "probemake"), "#!/bin/sh\ncase \"$*\" in *signoff-platform*) exit "+rc+" ;; esac\nexit 0\n", 0o755)
			out, code := e.signoffArgs(e.work, nil, "SIGNOFF_MAKE="+filepath.Join(bin, "probemake"))
			if code != want.code || !strings.Contains(out, want.line) {
				t.Fatalf("want exit %d and %q: got exit %d\n%s", want.code, want.line, code, out)
			}
			if e.remoteTip("origin", "feat/x") != "" || len(e.posts()) != 0 {
				t.Errorf("nothing may be pushed or posted\n%s", out)
			}
		})
	}
}

// signoff.sh --probe is the lander's bisection step: 0 green, the platform's own failure code
// (make's 2, the shards' 1 on windows) red, 75 the machine is unavailable; any other exit is the
// wrapper's (ssh's 255, a signal, a missing command) and is reported as 75, so the lander bisects
// with full gates instead of reading it as red and rejecting a change no test condemned.
func TestSignoffProbeMapsAWrapperFailureTo75(t *testing.T) {
	cases := []struct {
		plat, rc string
		want     int
	}{
		{"linux", "0", 0}, {"linux", "2", 2}, {"linux", "75", 75},
		{"linux", "255", 75}, {"linux", "137", 75}, {"linux", "127", 75}, {"linux", "1", 75},
		{"windows", "0", 0}, {"windows", "1", 1}, {"windows", "75", 75},
		{"windows", "255", 75}, {"windows", "2", 75}, {"windows", "127", 75},
	}
	for _, c := range cases {
		t.Run(c.plat+" exit "+c.rc, func(t *testing.T) {
			e := newSignoffEnv(t)
			win := "SIGNOFF_WINDOWS=" + filepath.Join(filepath.Dir(e.winLog), "bin", "fakewin")
			out, code := e.signoffArgs(e.work, []string{"--probe", c.plat, "github.com/x/p/a", "-"},
				win, "FAKE_RERUN_RC="+c.rc, "FAKE_WIN_RERUN_RC="+c.rc)
			if code != c.want {
				t.Fatalf("--probe %s with a wrapper exit %d: want %d, got %d\n%s", c.plat, mustAtoi(t, c.rc), c.want, code, out)
			}
			// The Windows probe is the retry's call: the quarantined tests stay out of the bisection.
			if got := strings.TrimSpace(e.log(e.winLog)); c.plat == "windows" && got != "bash scripts/test-shard.sh 4 all github.com/x/p/a" {
				t.Errorf("the Windows probe runs %q, want the leg's script over the import path", got)
			}
			if len(e.posts()) != 0 || e.remoteTip("origin", "main") != "" {
				t.Errorf("a probe pushes and posts nothing\n%s", out)
			}
		})
	}
	// The race run of the linux probe goes through the same rule.
	t.Run("linux race packages", func(t *testing.T) {
		e := newSignoffEnv(t)
		_, code := e.signoffArgs(e.work, []string{"--probe", "linux", "-", "github.com/x/p/a"}, "FAKE_RERUN_RC=255")
		if code != 75 {
			t.Fatalf("want 75, got %d", code)
		}
	})
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A retried signoff finds the finished ci.yml run of the same branch and sha its earlier
// attempt left: the fallback follows only a run newer than the newest listed before the
// dispatch, never that one, even while the new run is not listed yet (#1916).
func TestSignoffHostedNeverPicksARunThatExistedBeforeTheDispatch(t *testing.T) {
	green := hostedRun("completed", "completed success", nil)
	old := `[{"databaseId":5}]`
	tmp := t.TempDir()
	polls := filepath.Join(tmp, "polls.txt")
	t.Run("the new run appears on a later poll", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		e.write(polls, old+"\n"+old+"\n"+`[{"databaseId":9},{"databaseId":5}]`+"\n", 0o644)
		out, ok := e.signoff(e.work, "FAKE_MAKE_RC=75", "FAKE_GH_BEFORE="+old, "FAKE_GH_POLLS="+polls, "FAKE_GH_JOBS="+green)
		if !ok {
			t.Fatalf("signoff failed\n%s", out)
		}
		log := e.log(e.ghLog)
		if strings.Contains(log, "run view 5") || !strings.Contains(log, "run view 9") {
			t.Errorf("the gate of run 9 is followed, never the earlier run 5:\n%s", log)
		}
		if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " run=9 ") {
			t.Errorf("the status names the dispatched run: %v", p)
		}
	})
	t.Run("the new run never appears", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, ok := e.signoff(e.work, "FAKE_MAKE_RC=75", "FAKE_GH_BEFORE="+old, "FAKE_GH_DISPATCHED="+old,
			"FAKE_GH_JOBS="+green, "SIGNOFF_DISPATCH_TRIES=3")
		if ok || !strings.Contains(out, "did not appear") {
			t.Fatalf("an earlier run is not the dispatched one (ok=%v)\n%s", ok, out)
		}
		if strings.Contains(e.log(e.ghLog), "run view") || len(e.posts()) != 0 {
			t.Errorf("nothing is followed or posted:\n%s", e.log(e.ghLog))
		}
	})
	t.Run("the dispatch fails on transport", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC=75", "FAKE_GH_DISPATCH_RC=1",
			`FAKE_GH_DISPATCH_ERR=Post "https://api.github.com/x": net/http: TLS handshake timeout`)
		if code != hostExit || !strings.Contains(out, "nothing pushed, nothing posted") {
			t.Fatalf("a transport error on the dispatch is a wrapper failure, exit 69 (got %d)\n%s", code, out)
		}
		if len(e.posts()) != 0 || strings.Count(e.log(e.ghLog), "workflow run") != 1 {
			t.Errorf("nothing is posted and the dispatch is not retried here:\n%s", e.log(e.ghLog))
		}
	})
	t.Run("the dispatch is cut by the gh timeout", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC=75", "FAKE_GH_DISPATCH_RC=124")
		if code != hostExit || !strings.Contains(out, "the dispatch of ci.yml on feat/x failed (exit 124) before the gate finished") {
			t.Fatalf("a dispatch killed by bounded (124, no stderr) is a wrapper failure (got %d)\n%s", code, out)
		}
	})
	t.Run("the listing is cut by the gh timeout", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC=75", "FAKE_GH_BEFORE_RC=124")
		if code != hostExit || !strings.Contains(out, "the listing of the ci.yml runs of feat/x failed (exit 124)") {
			t.Fatalf("a listing killed by bounded is a wrapper failure (got %d)\n%s", code, out)
		}
	})
	t.Run("a dispatch that failed but created its run is adopted on the retry", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		bf := filepath.Join(t.TempDir(), "dispatch-before")
		common := []string{"FAKE_MAKE_RC=75", "FAKE_GH_BEFORE=" + old, "FAKE_GH_JOBS=" + green, "SIGNOFF_BEFORE_FILE=" + bf,
			`FAKE_GH_DISPATCHED=[{"databaseId":9},{"databaseId":5}]`}
		out, code := e.signoffArgs(e.work, nil, append(common, "FAKE_GH_DISPATCH_RC=1",
			`FAKE_GH_DISPATCH_ERR=Post "https://api.github.com/x": net/http: TLS handshake timeout`)...)
		if code != hostExit {
			t.Fatalf("the first dispatch fails on transport (got %d)\n%s", code, out)
		}
		if b, err := os.ReadFile(bf); err != nil || !strings.HasSuffix(strings.TrimSpace(string(b)), " 5") {
			t.Fatalf("a dispatch lost on transport leaves the id seen before it: %q %v", b, err)
		}
		out, ok := e.signoff(e.work, common...)
		if !ok {
			t.Fatalf("the retry adopts run 9 and signs off\n%s", out)
		}
		log := e.log(e.ghLog)
		if n := strings.Count(log, "workflow run"); n != 1 || !strings.Contains(log, "run view 9") {
			t.Errorf("one dispatch in all, run 9 followed (%d):\n%s", n, log)
		}
		if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " run=9 ") {
			t.Errorf("the status names the adopted run: %v", p)
		}
		if _, err := os.Stat(bf); err == nil {
			t.Errorf("an adopted run removes the file: a later gate of this sha must not adopt an old run")
		}
	})
	t.Run("runners not acquired: the retry dispatches a fresh run", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		bf := filepath.Join(t.TempDir(), "dispatch-before")
		unacquired := hostedRun("completed", "completed success", map[string]string{"test-macos": "completed cancelled unstarted"})
		out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC=75", "FAKE_GH_BEFORE="+old, "FAKE_GH_JOBS="+unacquired,
			"SIGNOFF_BEFORE_FILE="+bf, "SIGNOFF_GATE_TRIES=3", `FAKE_GH_DISPATCHED=[{"databaseId":9},{"databaseId":5}]`)
		if code != hostExit {
			t.Fatalf("runners not acquired are infrastructure, exit 69 (got %d)\n%s", code, out)
		}
		if _, err := os.Stat(bf); err == nil {
			t.Fatalf("a dispatch that was seen leaves no file for the retry")
		}
		// The retry: the first run is listed before, the new dispatch creates run 10.
		_ = os.Remove(e.ghLog + ".dispatched")
		out, ok := e.signoff(e.work, "FAKE_MAKE_RC=75", "FAKE_GH_BEFORE=[{\"databaseId\":9},{\"databaseId\":5}]", "FAKE_GH_JOBS="+green,
			"SIGNOFF_BEFORE_FILE="+bf, `FAKE_GH_DISPATCHED=[{"databaseId":10},{"databaseId":9}]`)
		if !ok {
			t.Fatalf("the retry signs off\n%s", out)
		}
		if n := strings.Count(e.log(e.ghLog), "workflow run"); n != 2 {
			t.Errorf("two dispatches in all, not an adoption of the cancelled run (%d)", n)
		}
		if p := e.posts(); len(p) != 1 || !strings.Contains(p[0], " run=10 ") {
			t.Errorf("the status names the fresh run: %v", p)
		}
	})
	t.Run("the dispatch is refused", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, code := e.signoffArgs(e.work, nil, "FAKE_MAKE_RC=75", "FAKE_GH_DISPATCH_RC=1", "FAKE_GH_DISPATCH_ERR=HTTP 422: Workflow does not have workflow_dispatch")
		if code != 1 || !strings.Contains(out, "cannot dispatch ci.yml on feat/x: nothing posted") {
			t.Fatalf("an answer from GitHub stays a refusal, exit 1 (got %d)\n%s", code, out)
		}
	})
	t.Run("the listing before the dispatch fails", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, ok := e.signoff(e.work, "FAKE_MAKE_RC=75", "FAKE_GH_BEFORE_RC=1", `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+green)
		if ok || !strings.Contains(out, "cannot list the ci.yml runs of feat/x: nothing posted") {
			t.Fatalf("a failed list must stop the signoff, not read as no run yet (ok=%v)\n%s", ok, out)
		}
		log := e.log(e.ghLog)
		if strings.Contains(log, "workflow run") || strings.Contains(log, "run view") || len(e.posts()) != 0 {
			t.Errorf("nothing is dispatched, followed or posted:\n%s", log)
		}
	})
}

// The probe goes to the lander out of band (SIGNOFF_PROBE_FILE and a token on file descriptor 3):
// the file holds `<token> <words>` when a retry confirmed a failure, and an empty line otherwise,
// whatever a test wrote there while the targets ran; no target inherits the variable or the
// descriptor (a test could not find the file, `make`, which runs the tests, never sees the path
// and no token reaches any environment, argv or log). Without a token nothing is written, so a
// file a test forged, or made unwritable for the trap, is never taken for the signoff's.
func TestSignoffHandsTheProbeToTheLanderOutOfBand(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	red := "--- FAIL: TestA (0.01s)\\nFAIL\\tgithub.com/x/p/internal/kb\\t0.2s\\nmake: *** [Makefile:23: test] Error 1\\n"
	run := func(t *testing.T, tok string, args []string, extra ...string) (e *signoffEnv, out, file, envDump string) {
		t.Helper()
		e = newSignoffEnv(t)
		e.fd3 = tok
		e.branch(e.work, "feat/x", "x.txt")
		dir := t.TempDir()
		file, envDump = filepath.Join(dir, "probefile"), filepath.Join(dir, "env")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		out, _ = e.signoffArgs(e.work, args, append(extra, "SIGNOFF_PROBE_FILE="+file, "FAKE_FORGE_TO="+file, "FAKE_ENV_DUMP="+envDump)...)
		return e, out, file, envDump
	}
	noLeak := func(t *testing.T, e *signoffEnv, out, envDump, tok string) {
		t.Helper()
		if strings.Contains(e.log(e.makeLog), "INHERITED") {
			t.Errorf("a target inherited SIGNOFF_PROBE_FILE or file descriptor 3\n%s", e.log(e.makeLog))
		}
		dump := e.log(envDump)
		if !strings.Contains(dump, "FAKE_ENV_DUMP=") {
			t.Fatalf("the fake make dumped no environment: %q", dump)
		}
		if tok != "" && (strings.Contains(dump, tok) || strings.Contains(out, tok) || strings.Contains(e.log(e.makeLog), tok)) {
			t.Errorf("the token reached a target's environment or the log\n%s\n%s", dump, out)
		}
		if strings.Contains(dump, "SIGNOFF_PROBE_FILE") {
			t.Errorf("a target's environment holds SIGNOFF_PROBE_FILE\n%s", dump)
		}
	}
	t.Run("a confirmed failure writes its token and words, not the forged ones", func(t *testing.T) {
		e, out, file, envDump := run(t, token, nil, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT="+red, "FAKE_RERUN_RC=2")
		if got, want := strings.TrimSpace(e.log(file)), token+" linux github.com/x/p/internal/kb -"; got != want {
			t.Errorf("probe file = %q, want %q\n%s", got, want, out)
		}
		if !strings.Contains(out, "signoff: probe: linux github.com/x/p/internal/kb -\n") {
			t.Errorf("the line is still printed, for humans\n%s", out)
		}
		noLeak(t, e, out, envDump, token)
	})
	t.Run("a red run nothing confirmed leaves the file empty", func(t *testing.T) {
		e, out, file, envDump := run(t, token, nil, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT=panic: boom\\nFAIL\\tgithub.com/x/p/internal/kb\\t0.2s\\n")
		if got := strings.TrimSpace(e.log(file)); got != "" {
			t.Errorf("probe file = %q, want empty (a test wrote it)\n%s", got, out)
		}
		noLeak(t, e, out, envDump, token)
	})
	t.Run("a green run leaves it empty too", func(t *testing.T) {
		e, out, file, _ := run(t, token, nil)
		if got := strings.TrimSpace(e.log(file)); got != "" {
			t.Errorf("probe file = %q, want empty\n%s", got, out)
		}
	})
	t.Run("without a token nothing is written: a forged file stays what the test made it", func(t *testing.T) {
		e, out, file, envDump := run(t, "", nil, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT="+red, "FAKE_RERUN_RC=2")
		if got, want := strings.TrimSpace(e.log(file)), "linux forged/pkg -"; got != want {
			t.Errorf("probe file = %q, want the test's own %q\n%s", got, want, out)
		}
		noLeak(t, e, out, envDump, "")
	})
	t.Run("a file the test made read-only is left as it is, silently", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes through a read-only file")
		}
		e, out, file, _ := run(t, token, nil, "FAKE_MAKE_RC=2", "FAKE_MAKE_OUT="+red, "FAKE_RERUN_RC=2", "FAKE_CHMOD=1")
		if got, want := strings.TrimSpace(e.log(file)), "linux forged/pkg -"; got != want {
			t.Errorf("probe file = %q, want the test's own %q (no token: the lander ignores it)\n%s", got, want, out)
		}
		if strings.Contains(out, "Permission denied") {
			t.Errorf("the failed write must be silent\n%s", out)
		}
	})
	t.Run("--probe does not inherit them either", func(t *testing.T) {
		e, out, _, envDump := run(t, token, []string{"--probe", "linux", "github.com/x/p/internal/kb", "-"})
		noLeak(t, e, out, envDump, token)
	})
}

// AC-P3-15: the log of a failed hosted job is not served for a moment: the signoff reads it
// again while it is empty, so the lander names the failing test and confirms it instead of
// gating a second time. A log with lines and no failure is final (no further read), and a log
// that never comes stops at SIGNOFF_LOG_TRIES.
func TestSignoffHostedWaitsForTheLogOfAFailedJob(t *testing.T) {
	red := hostedRun("in_progress", "in_progress ", map[string]string{"test-macos": "completed failure"})
	for _, c := range []struct {
		name, empty, log, reads string
		named                   bool
	}{
		{"two empty reads then the log", "2", `test-macos\tRun tests\t2026-01-01T00:00:00.0000000Z --- FAIL: TestTrayQuits (0.10s)\n`, "3", true},
		{"a log without a failure is final", "0", `test-macos\tRun tests\t2026-01-01T00:00:00.0000000Z build failed\n`, "1", false},
		{"a log that never comes stops at the tries", "9", `x`, "3", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			out, ok := e.signoff(e.work, `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+red, "SIGNOFF_GATE_TRIES=3",
				"SIGNOFF_GATE=hosted", "SIGNOFF_LOG_TRIES=3", "FAKE_GH_LOG_EMPTY="+c.empty, "FAKE_GH_JOBLOG="+c.log)
			if ok {
				t.Fatalf("a red run is not green:\n%s", out)
			}
			if got := strings.Contains(out, "\n--- FAIL: TestTrayQuits"); got != c.named {
				t.Errorf("test named = %v, want %v:\n%s", got, c.named, out)
			}
			if got := strings.TrimSpace(e.log(e.ghLog + ".logreads")); got != c.reads {
				t.Errorf("log reads = %q, want %q", got, c.reads)
			}
		})
	}
}

// A hung leg (#2701): the wait runs out with a job still in progress or queued. The run stays red
// (a hang is not infrastructure) but the gate log names each unfinished job, which the lander's
// failing_jobs turns into the flaky issue's names; a completed green job is not named.
func TestSignoffUnfinishedJobsAreNamed(t *testing.T) {
	hung := hostedRun("in_progress", "in_progress ", map[string]string{"gate": "completed success", "test-macos": "queued", "docker": "completed success"})
	hung = strings.Replace(hung, `"jobs":[`, `"jobs":[{"databaseId":300,"name":"forge","status":"in_progress","conclusion":""},`, 1)
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	out, rc := e.signoffArgs(e.work, nil, `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+hung, "SIGNOFF_GATE_TRIES=3", "SIGNOFF_GATE=hosted")
	if rc != 1 || !strings.Contains(out, "are unfinished after the wait") {
		t.Fatalf("a hung run is red (rc=%d):\n%s", rc, out)
	}
	for _, l := range []string{"signoff: job test-macos: unfinished\n", "signoff: job web: unfinished\n"} {
		if !strings.Contains(out, l) {
			t.Errorf("the log lacks %q:\n%s", l, out)
		}
	}
	for _, not := range []string{"job gate:", "job docker:", "job forge:"} {
		if strings.Contains(out, not) {
			t.Errorf("a finished job is named (%q):\n%s", not, out)
		}
	}
}

// A hosted run whose only non-green jobs were cancelled before any runner took them is the
// runners' capacity, not a red gate (#2313): the signoff cancels the rest, names the jobs and
// exits 69 with the infrastructure line the lander matches, posting nothing. A failed job, or a
// cancelled one that had started, keeps the run red; the red run names its non-green jobs.
func TestSignoffHostedRunnerCapacityIsInfrastructure(t *testing.T) {
	const infra = "signoff: the hosted runners failed (exit 0) before the gate finished: nothing pushed, nothing posted"
	unacquired := hostedRun("completed", "completed success", map[string]string{"test-macos": "completed cancelled unstarted"})
	failedAndCancelled := hostedRun("in_progress", "in_progress ", map[string]string{"test-macos": "completed cancelled unstarted", "web": "completed failure"})
	startedCancelled := hostedRun("in_progress", "in_progress ", map[string]string{"test-macos": "completed cancelled"})
	timedOut := hostedRun("in_progress", "in_progress ", map[string]string{"test-macos": "completed cancelled unstarted", "docker": "completed timed_out"})
	for _, c := range []struct {
		name, jobs string
		code       int // the exit code: 69 infrastructure, 1 red
		lines      []string
	}{
		{"never started, nothing else", unacquired, 69, []string{"signoff: job test-macos: not acquired"}},
		{"a failed job plus a capacity cancel", failedAndCancelled, 1, []string{"signoff: job test-macos: not acquired", "signoff: job web: failure"}},
		{"cancelled after it started", startedCancelled, 1, []string{"signoff: job test-macos: cancelled"}},
		{"a timed out job plus a capacity cancel", timedOut, 1, []string{"signoff: job docker: timed_out", "signoff: job test-macos: not acquired"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			out, rc := e.signoffArgs(e.work, nil, `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+c.jobs, "SIGNOFF_GATE_TRIES=3", "SIGNOFF_GATE=hosted")
			for _, l := range c.lines {
				if !strings.Contains(out, l+"\n") {
					t.Errorf("the log names the job (%q):\n%s", l, out)
				}
			}
			isInfra := strings.HasSuffix(strings.TrimSpace(out), infra)
			if isInfra != (c.code == 69) {
				t.Errorf("infrastructure line last = %v, want %v:\n%s", isInfra, c.code == 69, out)
			}
			if c.code == 1 && !strings.Contains(out, "are red: nothing posted") && !strings.Contains(out, "is red: nothing posted") {
				t.Errorf("a red run says so:\n%s", out)
			}
			if rc != c.code {
				t.Errorf("exit code %d, want %d:\n%s", rc, c.code, out)
			}
			if len(e.posts()) != 0 {
				t.Errorf("nothing is posted: %v", e.posts())
			}
			if !strings.Contains(e.log(e.ghLog), "run cancel 7") {
				t.Errorf("the rest of the run is cancelled:\n%s", e.log(e.ghLog))
			}
		})
	}
}

// hosted_verdict of a capacity cancel waits for the other jobs (#2333): beside a job still
// running there is no verdict (the signoff keeps polling, then reports the run unfinished), and
// once that job fails the run is red, not infrastructure.
func TestHostedVerdictInfraWaitsForRunningJobs(t *testing.T) {
	verdict := func(run string) string {
		cmd := exec.Command("bash", "-c", `src=$(sed -n '/^hosted_verdict() {/,/^}/p' "$1"); HOSTED_JOBS="$2"; eval "$src"; hosted_verdict`, "_", filepath.Join(repoRoot(t), "scripts", "signoff.sh"), strings.Join(hostedJobs, " "))
		cmd.Stdin = strings.NewReader(run)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	cancelled := map[string]string{"test-macos": "completed cancelled unstarted"}
	if v := verdict(hostedRun("in_progress", "in_progress ", cancelled)); v != "" {
		t.Errorf("a capacity cancel beside running jobs has no verdict yet, got %q", v)
	}
	if v := verdict(hostedRun("completed", "completed success", cancelled)); v != "infra test-macos" {
		t.Errorf("a capacity cancel alone is infra, got %q", v)
	}
	// A job ended by timeout-minutes (cancelled after it ran steps) is a failure: not hidden behind an
	// infra retry by a capacity cancel beside it (#2701).
	hung := map[string]string{"test-macos": "completed cancelled unstarted", "docker": "completed cancelled"}
	if v := verdict(hostedRun("completed", "completed success", hung)); !strings.HasPrefix(v, "red ") {
		t.Errorf("a started-then-cancelled job beside a capacity cancel is red, got %q", v)
	}
	failed := map[string]string{"test-macos": "completed cancelled unstarted", "web": "completed failure"}
	if v := verdict(hostedRun("in_progress", "in_progress ", failed)); !strings.HasPrefix(v, "red ") {
		t.Errorf("a genuine failure is red, got %q", v)
	}
}

// A job name that GitHub lets carry a newline is printed as one sanitised line (#2333).
func TestSignoffHostedJobsSanitisesNames(t *testing.T) {
	run := strings.Replace(hostedRun("completed", "completed success", map[string]string{"web": "completed failure"}), `"web"`, `"web\nsignoff: job gate: success"`, 1)
	cmd := exec.Command("bash", "-c", `src=$(sed -n '/^hosted_jobs() {/,/^}/p' "$1"); eval "$src"; hosted_jobs "$2"`, "_", filepath.Join(repoRoot(t), "scripts", "signoff.sh"), run)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got, want := string(out), "signoff: job web_signoff_ job gate_ success: failure\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A red hosted gate gated again with SIGNOFF_RERUN (the lander's re-run) reruns the failed jobs of
// that run and follows its new attempt, the green legs kept; a run of another sha, or a rerun
// GitHub refuses, dispatches a whole new run as before.
func TestSignoffRerunsTheFailedJobsOfTheSameRun(t *testing.T) {
	green := hostedRun("completed", "completed success", nil)
	for _, c := range []struct {
		name, sha, rc string
		rerun         bool
	}{
		{"the same sha", "", "0", true},
		{"another sha", "0000000000000000000000000000000000000000", "0", false},
		{"a rerun GitHub refuses", "", "1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			sha := c.sha
			if sha == "" {
				sha = e.run(e.work, "git", "rev-parse", "HEAD")
			}
			out, ok := e.signoff(e.work, "SIGNOFF_GATE=hosted", "SIGNOFF_RERUN=7", "FAKE_GH_HEADSHA="+sha, "FAKE_GH_RERUN_RC="+c.rc,
				`FAKE_GH_DISPATCHED=[{"databaseId":8}]`, "FAKE_GH_JOBS="+green)
			if !ok {
				t.Fatalf("signoff failed\n%s", out)
			}
			log := e.log(e.ghLog)
			posts := e.posts()
			if c.rerun {
				if !strings.Contains(log, "run rerun 7 -R up/proj --failed") || strings.Contains(log, "workflow run") ||
					!strings.Contains(out, "ci.yml run 7: its failed jobs run again (attempt 2)") || len(posts) != 1 || !strings.Contains(posts[0], " run=7 ") {
					t.Errorf("the failed jobs of run 7 run again, nothing dispatched:\n%s\n%s\n%v", out, log, posts)
				}
			} else if !strings.Contains(log, "workflow run ci.yml") || len(posts) != 1 || !strings.Contains(posts[0], " run=8 ") {
				t.Errorf("a whole new run is dispatched:\n%s\n%s\n%v", out, log, posts)
			}
		})
	}
}

// The push of a signoff is tried three times when the network, not GitHub's answer, fails (#2616): a TLS
// timeout is retried with a pause, a refusal or a stale lease fails at once, and the third failure fails.
func TestSignoffRetriesThePushOnATransportError(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not found")
	}
	cases := []struct {
		name, msg string
		failures  int
		ok        bool
		pushes    int
		landed    bool // the first push reached the remote before the network error
	}{
		{"one timeout is retried", "fatal: unable to access 'https://example.com/x.git/': TLS connection timed out", 1, true, 2, false},
		{"two are retried", "fatal: unable to access 'https://example.com/x.git/': TLS connection timed out", 2, true, 3, false},
		{"the third failure fails", "fatal: unable to access 'https://example.com/x.git/': TLS connection timed out", 3, false, 3, false},
		{"a refusal is not retried", "remote: Permission to up/proj.git denied to user.\nfatal: unable to access", 1, false, 1, false},
		{"a stale lease after a retry, the remote holding the sha, is a success", "! [rejected] feat/x -> feat/x (stale info)", 2, true, 2, true},
		{"a stale lease is not retried", "! [rejected] feat/x -> feat/x (stale info)", 1, false, 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "notes/a.txt")
			var bin string
			for _, kv := range e.env {
				if v, ok := strings.CutPrefix(kv, "PATH="); ok {
					bin = filepath.SplitList(v)[0]
				}
			}
			count := filepath.Join(bin, "pushes")
			e.write(filepath.Join(bin, "git"), `#!/bin/sh
if [ "$1" = push ]; then
  n=$(cat "`+count+`" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" > "`+count+`"
  if [ "$n" -le "$FAKE_PUSH_FAILS" ]; then
    # FAKE_PUSH_LANDED: the first push reached the remote and the connection broke after; the next says stale.
    if [ -n "$FAKE_PUSH_LANDED" ] && [ "$n" = 1 ]; then "`+git+`" "$@" >/dev/null 2>&1; printf '%s\n' "TLS connection timed out" >&2; exit 128; fi
    printf '%s\n' "$FAKE_PUSH_MSG" >&2; exit 128
  fi
fi
exec "`+git+`" "$@"
`, 0o755)
			out, ok := e.signoff(e.work, "SIGNOFF_PUSH_WAIT=0", "FAKE_PUSH_FAILS="+strconv.Itoa(c.failures), "FAKE_PUSH_MSG="+c.msg, "FAKE_PUSH_LANDED="+map[bool]string{true: "1"}[c.landed])
			if ok != c.ok {
				t.Fatalf("ok = %v, want %v\n%s", ok, c.ok, out)
			}
			if got := strings.TrimSpace(e.log(count)); got != strconv.Itoa(c.pushes) {
				t.Errorf("%s push attempts, want %d\n%s", got, c.pushes, out)
			}
			if !c.ok && len(e.posts()) != 0 {
				t.Errorf("a failed push posts nothing: %v", e.posts())
			}
		})
	}
}
