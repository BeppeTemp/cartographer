package landertest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// #2630: a hosted gate's rejection names the run and its red jobs, since the gate log is on the
// lander's machine only, and the lander logs which train it composes.
func TestLanderRejectionNamesTheRunAndTheRedJobs(t *testing.T) {
	e := newLandEnv(t)
	e.queue("bad", "fix(kb): bad\n", "2026-01-01T10:00:00Z", map[string]string{"b.txt": "x\n"})
	out, _ := e.landArgs(nil, "LAND_INFRA_TRIES=1",
		"FAKE_GH_JOBS="+hostedRun("completed", "completed success", map[string]string{"web": "completed failure"}))
	why := e.upGit("log", "-1", "--format=%s", "failed/bad")
	if !regexp.MustCompile(`\(tests: none named; run [0-9]+; red jobs: job\.web\)`).MatchString(why) {
		t.Errorf("the reason names the run and the red job: %q\n%s", why, out)
	}
	if !regexp.MustCompile(`composing train/\d{8}-\d{6}\n`).MatchString(out) {
		t.Errorf("the composition is logged:\n%s", out)
	}
}

// #2630: each build of the Atlas bundle logs how long it took.
func TestLanderLogsTheBundleBuildDuration(t *testing.T) {
	e := newLandEnv(t)
	e.queue("w", "fix(kb): w\n", "2026-01-01T10:00:00Z", map[string]string{"web/x.txt": "x\n"})
	out, ok := e.land("LAND_BUNDLE_BUILD=true")
	if !ok || !regexp.MustCompile(`w: Atlas bundle built in \d+m\d{2}s`).MatchString(out) {
		t.Errorf("the build's duration is logged (ok=%v):\n%s", ok, out)
	}
}

// #2630: the hint gh prints for every PR it opens is not in the log; a failed creation shows gh's stderr.
func TestLanderPrintsTheStderrOfPRCreateOnFailureOnly(t *testing.T) {
	e := newLandEnv(t)
	e.queue("x", "fix(kb): x\n", "2026-01-01T10:00:00Z", map[string]string{"x.txt": "x\n"})
	out, ok := e.land("FAKE_PR_HINT=Warning: 7 uncommitted changes")
	if !ok || strings.Contains(out, "Warning: 7 uncommitted changes") {
		t.Errorf("the hint of a PR that opened stays out of the log (ok=%v):\n%s", ok, out)
	}
	e = newLandEnv(t)
	e.queue("x", "fix(kb): x\n", "2026-01-01T10:00:00Z", map[string]string{"x.txt": "x\n"})
	out, ok = e.land("FAKE_PR_CREATE_FAILS=1")
	if ok || !strings.Contains(out, "error connecting to api.github.com") {
		t.Errorf("a failed creation prints gh's stderr (ok=%v):\n%s", ok, out)
	}
}

// #2630: a composition that is dropped leaves no local train/* branch behind.
func TestLanderDropsTheLocalBranchOfAnAbandonedComposition(t *testing.T) {
	e := newLandEnv(t)
	e.queue("stale", "fix(kb): stale\n", "2026-01-01T10:00:00Z", map[string]string{"a.txt": "mine\n"})
	e.moveMain("a.txt")
	out, ok := e.land()
	if !ok || !strings.HasPrefix(e.upGit("log", "-1", "--format=%s", "failed/stale"), "lander: conflict") {
		t.Fatalf("stale is rejected (ok=%v):\n%s", ok, out)
	}
	if got := strings.TrimSpace(e.git("branch", "--list", "train/*")); got != "" {
		t.Errorf("a local train branch is left: %q\n%s", got, out)
	}
}

// #2630: --daemon deletes the gate logs and PR bodies of the state dir older than LAND_STATE_KEEP_DAYS
// (14) and keeps the newer ones and the other files.
func TestLanderDaemonPrunesTheStateDir(t *testing.T) {
	e := newLandEnv(t)
	state := filepath.Join(e.tmp, "lander")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-20 * 24 * time.Hour)
	for _, n := range []string{"gate-20260101-000000.log", "gate-20260101-000000.log.2", "body-20260101-000000.md"} {
		p := filepath.Join(state, n)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"gate-new.log", "body-new.md"} {
		if err := os.WriteFile(filepath.Join(state, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(state, "freeze"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(state, "freeze"), old, old); err != nil {
		t.Fatal(err)
	}
	if out, rc := e.landArgs([]string{"--daemon"}); rc != 0 {
		t.Fatalf("--daemon exits %d:\n%s", rc, out)
	}
	// The detached lander finds an empty queue and exits: wait for it before the directory goes.
	deadline := time.Now().Add(time.Minute)
	for !strings.Contains(readTmpOrEmpty(state, "log"), "the queue is empty") && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	for _, n := range []string{"gate-20260101-000000.log", "gate-20260101-000000.log.2", "body-20260101-000000.md"} {
		if _, err := os.Stat(filepath.Join(state, n)); err == nil {
			t.Errorf("%s is older than 14 days and stays", n)
		}
	}
	for _, n := range []string{"gate-new.log", "body-new.md", "freeze"} {
		if _, err := os.Stat(filepath.Join(state, n)); err != nil {
			t.Errorf("%s must stay: %v", n, err)
		}
	}
}
