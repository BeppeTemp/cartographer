package landertest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// jobsRun is the JSON `gh run view --json status,jobs,createdAt` prints, from "name|status|conclusion"
// strings (a leg's name holds a space).
func jobsRun(runStatus string, jobs ...string) string {
	var js []string
	for i, j := range jobs {
		f := strings.SplitN(j, "|", 3)
		js = append(js, fmt.Sprintf(`{"databaseId":%d,"name":%q,"status":%q,"conclusion":%q,"steps":[{"name":"x"}],"completedAt":"2026-01-01T10:10:00Z"}`, 200+i, f[0], f[1], f[2]))
	}
	return fmt.Sprintf(`{"status":%q,"createdAt":"2026-01-01T10:00:00Z","jobs":[%s]}`, runStatus, strings.Join(js, ","))
}

func verdictOf(t *testing.T, only, run string) string {
	t.Helper()
	cmd := exec.Command("bash", "-c", `src=$(sed -n '/^hosted_verdict() {/,/^}/p' "$1"); HOSTED_JOBS="$2"; only="$3"; eval "$src"; hosted_verdict`, "_",
		filepath.Join(repoRoot(t), "scripts", "signoff.sh"), strings.Join(hostedJobs, " "), only)
	cmd.Stdin = strings.NewReader(run)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// #2627: the `gate` aggregator is green once the legs it collects are, without waiting for the few
// seconds of its own job that queue behind the other legs; one leg still running, or none listed,
// keeps the wait.
func TestHostedVerdictCountsTheAggregatorGreenOnceItsLegsAre(t *testing.T) {
	rest := []string{"test-windows|completed|success", "web|completed|success", "demo-edge|completed|success", "docker|completed|success",
		"helm|completed|success", "test-macos|completed|success", "test-linux-nosystemd|completed|success"}
	run := func(gate string, legs ...string) string {
		return jobsRun("in_progress", append(append([]string{"gate|" + gate + "|"}, legs...), rest...)...)
	}
	if v := verdictOf(t, "", run("queued", "test (checks)|completed|success", "web (browser)|completed|success")); v != "green" {
		t.Errorf("gate queued behind green legs: %q, want green", v)
	}
	if v := verdictOf(t, "", run("queued", "test (checks)|completed|success", "web (browser)|in_progress|")); v != "" {
		t.Errorf("a leg still runs: %q, want no verdict", v)
	}
	if v := verdictOf(t, "", run("queued")); v != "" {
		t.Errorf("no leg listed yet: %q, want no verdict", v)
	}
	if v := verdictOf(t, "", run("queued", "test (checks)|completed|failure", "web (browser)|completed|success")); !strings.HasPrefix(v, "red ") {
		t.Errorf("a failed leg is red: %q", v)
	}
}

// #2627: with `only` the verdict waits for the named jobs and their legs, each successful, and reads
// no other job of the run.
func TestHostedVerdictWithOnlyReadsTheNamedJobsAlone(t *testing.T) {
	others := []string{"gate|completed|success", "docker|completed|skipped", "helm|completed|skipped"}
	run := func(legs ...string) string {
		return jobsRun("in_progress", append(append([]string{}, others...), legs...)...)
	}
	if v := verdictOf(t, "test-windows", run("test-windows (1/6)|completed|success", "test-windows (install.ps1)|completed|success", "test-windows|completed|success")); v != "green" {
		t.Errorf("the named job's legs are green: %q", v)
	}
	if v := verdictOf(t, "test-windows", run("test-windows (1/6)|completed|success", "test-windows (install.ps1)|in_progress|")); v != "" {
		t.Errorf("a leg runs: %q", v)
	}
	if v := verdictOf(t, "test-windows", run("test-windows (1/6)|completed|failure")); v != "red test-windows (1/6)" {
		t.Errorf("a red leg: %q", v)
	}
	if v := verdictOf(t, "test-windows", run("test-windows (1/6)|completed|skipped")); !strings.HasPrefix(v, "red ") {
		t.Errorf("a skipped leg tested nothing: %q", v)
	}
	if v := verdictOf(t, "test web", run("test (checks)|completed|success", "web (browser)|completed|success", "web|completed|success")); v != "green" {
		t.Errorf("two names: %q", v)
	}
	if v := verdictOf(t, "web", jobsRun("completed", others...)); v != "red web (missing)" {
		t.Errorf("the named job is absent from a finished run: %q", v)
	}
	// `test` does not match `test-windows`.
	if v := verdictOf(t, "test", run("test-windows (1/6)|completed|failure", "test (checks)|completed|success")); v != "green" {
		t.Errorf("a leg of another job is not read: %q", v)
	}
}

// #2627: a hosted dispatch sets full=false; SIGNOFF_ONLY adds only=<jobs> and its verdict is that of the
// named jobs; a red run writes the names of its failed jobs, from the API and without their legs, to
// SIGNOFF_RED_FILE; a SIGNOFF_ONLY outside [a-z0-9 -] is refused.
func TestSignoffDispatchesFullFalseAndTheOnlyJobs(t *testing.T) {
	t.Run("full", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, ok := e.signoff(e.work, "SIGNOFF_GATE=hosted", `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+hostedRun("completed", "completed success", nil))
		if !ok || !strings.Contains(e.log(e.ghLog), "workflow run ci.yml -R up/proj --ref feat/x -f full=false\n") {
			t.Errorf("the dispatch passes full=false and no only (ok=%v):\n%s\n%s", ok, out, e.log(e.ghLog))
		}
	})
	t.Run("only", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		run := jobsRun("completed", "test-windows (1/6)|completed|success", "test-windows|completed|success", "gate|completed|success")
		out, ok := e.signoff(e.work, "SIGNOFF_GATE=hosted", "SIGNOFF_ONLY=test-windows web", `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+run)
		if ok || !strings.Contains(e.log(e.ghLog), "-f full=false -f only=test-windows web\n") {
			t.Errorf("the dispatch passes only (web is absent, so the gate is red; ok=%v):\n%s\n%s", ok, out, e.log(e.ghLog))
		}
	})
	t.Run("red file", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		rf := filepath.Join(t.TempDir(), "red")
		run := jobsRun("completed", "test (checks)|completed|failure", "web (video)|completed|timed_out", "test (shard)|completed|failure", "docker|completed|success", "x_y|completed|failure", "Bad|completed|failure", "gate|completed|failure", "changes|completed|failure", "same-tree|completed|failure")
		out, ok := e.signoff(e.work, "SIGNOFF_GATE=hosted", "SIGNOFF_RED_FILE="+rf, `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+run)
		b, _ := os.ReadFile(rf)
		if ok || string(b) != "test\nweb\n" {
			t.Errorf("the red file holds the bases of the failed jobs, only the legs of ci.yml (never gate, changes, same-tree) (ok=%v): %q\n%s", ok, b, out)
		}
	})
	t.Run("refused unknown", func(t *testing.T) {
		for _, only := range []string{"changes", "same-tree", "gate", "none", "test changes"} {
			e := newSignoffEnv(t)
			e.branch(e.work, "feat/x", "x.txt")
			out, rc := e.signoffArgs(e.work, nil, "SIGNOFF_GATE=hosted", "SIGNOFF_ONLY="+only)
			if rc != 2 || strings.Contains(e.log(e.ghLog), "workflow run") {
				t.Errorf("only=%q names no leg of ci.yml: refused before anything runs (rc=%d):\n%s", only, rc, out)
			}
		}
	})
	t.Run("refused", func(t *testing.T) {
		e := newSignoffEnv(t)
		e.branch(e.work, "feat/x", "x.txt")
		out, rc := e.signoffArgs(e.work, nil, "SIGNOFF_GATE=hosted", "SIGNOFF_ONLY=web; rm")
		if rc != 2 || strings.Contains(e.log(e.ghLog), "workflow run") {
			t.Errorf("a name outside the charset is refused before anything runs (rc=%d):\n%s", rc, out)
		}
	})
}

// #2627: after a red hosted train gate, the prefix gates of the bisection run only the jobs that were
// red (the names come from the run's API data, through the signoff), and the prefix that lands gets one
// full gate, since a partial one proved only the legs it ran. Here the full gate is red in
// test-windows and a partial run is green: the last change is rejected and the prefix before it is
// gated whole before it could land.
func TestLanderBisectsAHostedTrainWithTheRedJobsOnly(t *testing.T) {
	e := newLandEnv(t)
	e.queue("a", "fix(kb): a\n", "2026-01-01T10:00:00Z", map[string]string{"qa.txt": "a\n"})
	e.queue("b", "fix(kb): b\n", "2026-01-01T10:01:00Z", map[string]string{"qb.txt": "b\n"})
	red := jobsRun("completed", "gate|completed|success", "test-windows (3/6)|completed|failure", "test-windows|completed|failure", "web|completed|success")
	green := jobsRun("completed", "test-windows (3/6)|completed|success", "test-windows (install.ps1)|completed|success", "test-windows|completed|success")
	out, _ := e.landArgs(nil, "FAKE_GH_JOBS="+red, "FAKE_GH_JOBS_ONLY="+green, "LAND_INFRA_TRIES=1")
	var runs []string
	for _, l := range strings.Split(e.log(), "\n") {
		if strings.HasPrefix(l, "workflow run ci.yml") {
			runs = append(runs, l)
		}
	}
	if len(runs) < 4 {
		t.Fatalf("want a gate, its re-run, a partial prefix gate and a full one, got %d dispatches:\n%s\n%s", len(runs), strings.Join(runs, "\n"), out)
	}
	for i, l := range runs[:2] {
		if strings.Contains(l, "only=") || !strings.HasSuffix(l, "-f full=false") {
			t.Errorf("dispatch %d is the whole gate, full=false: %q", i, l)
		}
	}
	if !strings.HasSuffix(runs[2], "-f full=false -f only=test-windows") {
		t.Errorf("the prefix gate runs the red job only: %q", runs[2])
	}
	if strings.Contains(runs[3], "only=") {
		t.Errorf("the prefix that would land gets a full gate: %q", runs[3])
	}
	if !strings.Contains(out, "bisecting with the red jobs only: test-windows") {
		t.Errorf("the lander says so:\n%s", out)
	}
	if r := e.upGit("log", "-1", "--format=%s", "failed/b"); !strings.Contains(r, "the train gate is red with it and green without it") {
		t.Errorf("b, the first red unit, is rejected: %q\n%s", r, out)
	}
}

// #2627: a partial gate is green for the legs it ran and no more: exit 0 for the lander's bisection,
// but no `signoff` status, which ci-gate.sh and the train's Gate line read as a verdict on the tree.
func TestPartialGatePostsNoSignoffStatus(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	run := jobsRun("completed", "test-windows (1/6)|completed|success", "test-windows|completed|success", "gate|completed|failure")
	out, ok := e.signoff(e.work, "SIGNOFF_GATE=hosted", "SIGNOFF_ONLY=test-windows", `FAKE_GH_DISPATCHED=[{"databaseId":7}]`, "FAKE_GH_JOBS="+run)
	if !ok || !strings.Contains(out, "partial gate green") {
		t.Errorf("a green partial gate exits 0 and says it is partial (ok=%v):\n%s", ok, out)
	}
	if l := e.log(e.ghLog); strings.Contains(l, "statuses/") || strings.Contains(l, "context=signoff") {
		t.Errorf("a partial gate posts no status:\n%s", l)
	}
}

// LEG_JOBS of signoff.sh is the set of jobs ci.yml's `only` clauses know, and HOSTED_JOBS minus the
// `gate` aggregator: one list, so a job added to ci.yml with an `only` clause must be named here too.
func TestSignoffLegJobsAreTheOnlyClausesOfCI(t *testing.T) {
	root := repoRoot(t)
	sh := readFile(t, root, "scripts/signoff.sh")
	m := regexp.MustCompile(`(?m)^LEG_JOBS="([^"]+)"$`).FindStringSubmatch(sh)
	if m == nil {
		t.Fatal("signoff.sh has no LEG_JOBS")
	}
	got := strings.Fields(m[1])
	var want []string
	for _, j := range hostedJobs {
		if j != "gate" {
			want = append(want, j)
		}
	}
	// `gate` collects `test` and the web legs: `test` is the leg name, `web` is both.
	want = append([]string{"test"}, want...)
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("LEG_JOBS = %v, want HOSTED_JOBS minus gate plus test: %v", got, want)
	}
	ci := readFile(t, root, ".github/workflows/ci.yml")
	seen := map[string]bool{}
	for _, c := range regexp.MustCompile(`contains\(format\(' \{0\} ', inputs\.only\), ' ([a-z0-9-]+) '\)`).FindAllStringSubmatch(ci, -1) {
		seen[c[1]] = true
	}
	for _, name := range got {
		if !seen[name] {
			t.Errorf("LEG_JOBS names %q, which no `only` clause of ci.yml skips on", name)
		}
	}
	for name := range seen {
		if !strings.Contains(" "+m[1]+" ", " "+name+" ") {
			t.Errorf("ci.yml has an `only` clause for %q, which LEG_JOBS lacks", name)
		}
	}
}

// #2627: a dispatch GitHub refuses for inputs the branch's ci.yml lacks (a lander older than the branch)
// says so, and posts nothing.
func TestSignoffDispatchRefusedForUnexpectedInputsSaysSo(t *testing.T) {
	e := newSignoffEnv(t)
	e.branch(e.work, "feat/x", "x.txt")
	out, rc := e.signoffArgs(e.work, nil, "SIGNOFF_GATE=hosted", "FAKE_GH_DISPATCH_RC=1", "FAKE_GH_DISPATCH_ERR=HTTP 422: Unexpected inputs provided: [\"full\"]")
	if rc != 1 || !strings.Contains(out, "has no full/only inputs") {
		t.Errorf("rc=%d, want 1 naming the inputs:\n%s", rc, out)
	}
}
