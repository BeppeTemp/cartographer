package landertest

import (
	"bufio"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startWait runs `land.sh --wait <slug>` in the background and returns once it has said it follows
// the queued change (so the test then moves the queue), with a function that returns its output and
// exit code once it exits.
func (e *landEnv) startWait(slug string) func() (string, int) {
	e.t.Helper()
	cmd := exec.Command("bash", filepath.Join(e.work, "scripts", "land.sh"), "--wait", slug)
	cmd.Dir, cmd.Env = e.work, append(append([]string{}, e.env...), "LAND_POLL=1")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		e.t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	sc := bufio.NewScanner(pipe)
	var out []string
	started := false
	for sc.Scan() {
		out = append(out, sc.Text())
		if strings.Contains(sc.Text(), "waiting for "+slug) {
			started = true
			break
		}
	}
	if !started {
		_ = cmd.Wait()
		e.t.Fatalf("--wait did not start following %s:\n%s", slug, strings.Join(out, "\n"))
	}
	return func() (string, int) {
		for sc.Scan() {
			out = append(out, sc.Text())
		}
		err := cmd.Wait()
		rc := 0
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else if err != nil {
			e.t.Fatal(err)
		}
		return strings.Join(out, "\n") + "\n", rc
	}
}

// #2629: `land.sh --wait <slug>` exits 0 when the change landed and 1 with the reason of
// failed/<slug> when it was rejected, so a coordinator that runs it in the background learns of a
// rejection at once instead of when it reappears in a train.
func TestLanderWaitReportsTheEndOfAQueuedChange(t *testing.T) {
	t.Run("landed", func(t *testing.T) {
		e := newLandEnv(t)
		e.queue("x", "fix(kb): x\n\nLander-Tip: 1111111111111111111111111111111111111111\n", nowDate(), map[string]string{"x.txt": "x\n"})
		wait := e.startWait("x")
		if out, ok := e.land(); !ok {
			t.Fatalf("land failed\n%s", out)
		}
		if out, rc := wait(); rc != 0 || !strings.Contains(out, "x landed") {
			t.Errorf("--wait exits %d, want 0 and `x landed`:\n%s", rc, out)
		}
	})
	t.Run("rejected", func(t *testing.T) {
		e := newLandEnv(t)
		e.queue("x", "fix(kb): x\n", nowDate(), map[string]string{"x.txt": "x\n"})
		wait := e.startWait("x")
		x := e.upGit("rev-parse", "ready/x")
		rej := e.upGit("commit-tree", x+"^{tree}", "-p", x, "-m", "lander: it conflicts with main in x.txt")
		e.upGit("update-ref", "refs/heads/failed/x", rej)
		e.upGit("update-ref", "-d", "refs/heads/ready/x")
		out, rc := wait()
		if rc != 1 || !strings.Contains(out, "x rejected: it conflicts with main in x.txt") {
			t.Errorf("--wait exits %d, want 1 with the reason:\n%s", rc, out)
		}
	})
	t.Run("a stale failed ref is ignored while the slug is queued again", func(t *testing.T) {
		e := newLandEnv(t)
		e.queue("x", "fix(kb): x\n\nLander-Tip: 2222222222222222222222222222222222222222\n", nowDate(), map[string]string{"x.txt": "x\n"})
		x := e.upGit("rev-parse", "ready/x")
		e.upGit("update-ref", "refs/heads/failed/x", e.upGit("commit-tree", x+"^{tree}", "-p", x, "-m", "lander: old reason"))
		wait := e.startWait("x")
		if out, ok := e.land(); !ok {
			t.Fatalf("land failed\n%s", out)
		}
		if out, rc := wait(); rc != 0 || strings.Contains(out, "old reason") {
			t.Errorf("--wait exits %d, want 0 and no stale reason:\n%s", rc, out)
		}
	})
	// #2689: the lander merges main, deletes ready/<slug>, and only then, in another push, the
	// failed/<slug> of an earlier rejection: a poll between reads a stale rejection unless main
	// is checked first.
	t.Run("a stale failed ref does not hide a change already on main", func(t *testing.T) {
		e := newLandEnv(t)
		const tip = "3333333333333333333333333333333333333333"
		e.queue("x", "fix(kb): x\n\nLander-Tip: "+tip+"\n", nowDate(), map[string]string{"x.txt": "x\n"})
		wait := e.startWait("x")
		x := e.upGit("rev-parse", "ready/x")
		stale := e.upGit("commit-tree", x+"^{tree}", "-p", x, "-m", "lander: old reason")
		main := e.upGit("rev-parse", "main")
		landed := e.upGit("commit-tree", main+"^{tree}", "-p", main, "-m", "fix(kb): x\n\nLander-Slug: x\nLander-Tip: "+tip)
		// One transaction, so a poll sees either the queue as it was or the state in between.
		cmd := exec.Command("git", "--git-dir="+e.up, "update-ref", "--stdin")
		cmd.Dir, cmd.Env = e.tmp, e.env
		cmd.Stdin = strings.NewReader("start\nupdate refs/heads/failed/x " + stale + "\nupdate refs/heads/main " + landed + "\ndelete refs/heads/ready/x\nprepare\ncommit\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("update-ref: %v\n%s", err, out)
		}
		if out, rc := wait(); rc != 0 || strings.Contains(out, "old reason") || !strings.Contains(out, "x landed") {
			t.Errorf("--wait exits %d, want 0, `x landed` and no stale reason:\n%s", rc, out)
		}
	})
	// #2697: a wait that starts after the merge never sees ready/<slug>: the slug on main decides.
	t.Run("a change that landed before the wait started", func(t *testing.T) {
		e := newLandEnv(t)
		main := e.upGit("rev-parse", "main")
		landed := e.upGit("commit-tree", main+"^{tree}", "-p", main, "-m", "fix(kb): x\n\nLander-Slug: x\nLander-Tip: "+strings.Repeat("4", 40))
		e.upGit("update-ref", "refs/heads/main", landed)
		if out, rc := e.landArgs([]string{"--wait", "x"}); rc != 0 || !strings.Contains(out, "x landed") {
			t.Errorf("--wait exits %d, want 0 and `x landed`:\n%s", rc, out)
		}
	})
	// #2697: v1 landed, v2 was rejected before the wait began: the rejection is the answer.
	t.Run("a rejected new version of a slug that landed before", func(t *testing.T) {
		e := newLandEnv(t)
		main := e.upGit("rev-parse", "main")
		landed := e.upGit("commit-tree", main+"^{tree}", "-p", main, "-m", "fix(kb): x\n\nLander-Slug: x\nLander-Tip: "+strings.Repeat("4", 40))
		e.upGit("update-ref", "refs/heads/main", landed)
		v2 := e.upGit("commit-tree", landed+"^{tree}", "-p", landed, "-m", "fix(kb): x again\n\nLander-Tip: "+strings.Repeat("5", 40))
		e.upGit("update-ref", "refs/heads/failed/x", e.upGit("commit-tree", v2+"^{tree}", "-p", v2, "-m", "lander: v2 is rejected"))
		if out, rc := e.landArgs([]string{"--wait", "x"}); rc != 1 || !strings.Contains(out, "x rejected: v2 is rejected") {
			t.Errorf("--wait exits %d, want 1 and the rejection:\n%s", rc, out)
		}
	})
	// The same version rejected, then landed by hand: failed/ is stale.
	t.Run("a stale failed ref of a version already on main, wait started late", func(t *testing.T) {
		e := newLandEnv(t)
		const tip = "6666666666666666666666666666666666666666"
		main := e.upGit("rev-parse", "main")
		v := e.upGit("commit-tree", main+"^{tree}", "-p", main, "-m", "fix(kb): x\n\nLander-Tip: "+tip)
		e.upGit("update-ref", "refs/heads/failed/x", e.upGit("commit-tree", v+"^{tree}", "-p", v, "-m", "lander: old reason"))
		landed := e.upGit("commit-tree", main+"^{tree}", "-p", main, "-m", "fix(kb): x\n\nLander-Slug: x\nLander-Tip: "+tip)
		e.upGit("update-ref", "refs/heads/main", landed)
		if out, rc := e.landArgs([]string{"--wait", "x"}); rc != 0 || strings.Contains(out, "old reason") || !strings.Contains(out, "x landed") {
			t.Errorf("--wait exits %d, want 0 and `x landed`:\n%s", rc, out)
		}
	})
	t.Run("the entry vanishes", func(t *testing.T) {
		e := newLandEnv(t)
		e.queue("x", "fix(kb): x\n", nowDate(), map[string]string{"x.txt": "x\n"})
		wait := e.startWait("x")
		e.upGit("update-ref", "-d", "refs/heads/ready/x")
		if out, rc := wait(); rc != 1 || !strings.Contains(out, "neither queued, nor rejected, nor on main") {
			t.Errorf("--wait exits %d, want 1 and the vanished entry named:\n%s", rc, out)
		}
	})
	t.Run("usage", func(t *testing.T) {
		e := newLandEnv(t)
		for _, args := range [][]string{{"--wait"}, {"--wait", "Bad_Slug"}, {"--wait", "x", "--gate", "host"}, {"--wait", "x", "--status"}} {
			if out, rc := e.landArgs(args); rc != 2 || !strings.Contains(out, "usage:") {
				t.Errorf("%v exits %d, want usage and 2:\n%s", args, rc, out)
			}
		}
	})
}

// #2629: a lone landable unit is gated alone whatever its pre-check says, so it no longer waits for a
// green one: a running or a red pre-check closes the window at once, a check in flight still keeps it.
func TestLanderComposesALoneUnitWithoutAGreenPrecheck(t *testing.T) {
	for _, env := range []string{"FAKE_PRECHECK_RUNNING=", "FAKE_PRECHECK_RED="} {
		t.Run(strings.TrimSuffix(env, "="), func(t *testing.T) {
			e := newLandEnv(t)
			e.queue("x", "fix(kb): x\n", nowDate(), map[string]string{"x.txt": "x\n"})
			start := time.Now()
			out, ok := e.land("LAND_WINDOW=600", "LAND_POLL=1", env+e.upGit("rev-parse", "ready/x"))
			if !ok || strings.Contains(out, "collecting:") || strings.Join(e.mainSubjects(), "|") != "fix(kb): x" {
				t.Errorf("composed at once (ok=%v):\n%s", ok, out)
			}
			if d := time.Since(start); d > 60*time.Second {
				t.Errorf("waited %v", d)
			}
		})
	}
}
