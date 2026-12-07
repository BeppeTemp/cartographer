package landertest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The branch-mode triage refuses a message commit-lint refuses: a scope pr-title does not list,
// a title that is not a conventional commit; a valid one prints no such BLOCK.
func TestPRTriageBlocksAMessageCommitLintRefuses(t *testing.T) {
	e := newLandEnv(t)
	e.git("checkout", "-q", "-B", "feat/lint", "main")
	e.commitFiles("wip", map[string]string{"internal/kb/x.go": "package kb\n"})
	for _, tc := range []struct {
		name, body string
		block      bool
	}{
		{"a valid title", "feat(kb): x\n\nWhy.\n", false},
		{"no scope", "feat: x\n\nWhy.\n", false},
		{"an unlisted scope", "feat(nonesuch-scope): x\n\nWhy.\n", true},
		{"not conventional", "Add the thing\n\nWhy.\n", true},
	} {
		out, errb, code := e.acScript("pr-triage.sh", []string{"TRIAGE_BODY=" + tc.body})
		if code != 0 {
			t.Fatalf("%s: pr-triage.sh exit %d\n%s%s", tc.name, code, out, errb)
		}
		if got := strings.Contains(out, "BLOCK: the message fails commit-lint"); got != tc.block {
			t.Errorf("%s: BLOCK for commit-lint is %v, want %v\n%s", tc.name, got, tc.block, out)
		}
	}
}

// guards.sh runs go vet over the packages, the guard tests of the rows whose package is among
// them, and the provenance check only when GUARD_WEB is set; a failing test fails it.
func TestGuardsRunsTheRowsOfTheAffectedPackages(t *testing.T) {
	e := newLandEnv(t)
	log := filepath.Join(e.tmp, "go.log")
	e.write(filepath.Join(e.bin, "go"), `#!/bin/sh
echo "$*" >> "$GO_LOG"
case "$*" in *TestSourceSitesAreClassified*) [ -z "${GO_RED:-}" ] || exit 1 ;; esac
exit 0
`)
	e.write(filepath.Join(e.work, "test", "quarantine.tsv"), "# none\n")
	e.write(filepath.Join(e.work, "scripts", "guards.tsv"), "# rows\n./a\tTestOne,TestTwo\n./b\tTestThree\n")
	run := func(env []string, args ...string) (string, int) {
		t.Helper()
		_ = os.Remove(log)
		out, errb, code := e.acScript("guards.sh", append([]string{"GO_LOG=" + log}, env...), args...)
		got, _ := os.ReadFile(log)
		_ = out
		_ = errb
		return string(got), code
	}
	got, code := run(nil, "./a")
	if code != 0 || !strings.Contains(got, "vet ./a") || !strings.Contains(got, "-run ^(TestOne|TestTwo)$ ./a") || strings.Contains(got, "TestThree") || strings.Contains(got, "webui") {
		t.Errorf("one affected package runs its row and vet only (exit %d)\n%s", code, got)
	}
	got, _ = run([]string{"GUARD_WEB=1"}, "--no-packages")
	if strings.Contains(got, "vet") || strings.Contains(got, "TestOne") || !strings.Contains(got, "run ./internal/webui/gen --check web internal/webui/dist") {
		t.Errorf("--no-packages with web/ changed runs the provenance check alone\n%s", got)
	}
	got, _ = run(nil, "./...")
	if !strings.Contains(got, "vet ./...") || !strings.Contains(got, "TestOne") || !strings.Contains(got, "TestThree") {
		t.Errorf("./... runs every row\n%s", got)
	}
	e.write(filepath.Join(e.work, "scripts", "guards.tsv"), "./b\tTestSourceSitesAreClassified\n")
	if _, code := run([]string{"GO_RED=1"}, "./b"); code == 0 {
		t.Error("a failing guard test fails guards.sh")
	}
}

// Red twice on disjoint sets of tests: the same tree gates a third time, lands on it, and a bug names
// the flaky tests and the train's changes; no bisection and nothing rejected.
func TestLanderGatesATreeThirdTimeWhenTwoRedsAreDisjoint(t *testing.T) {
	e := newLandEnv(t)
	e.queue("s", "fix(kb): s\n", "2026-01-01T10:00:00Z", map[string]string{"FLAKYDIFF": "x\n"})
	out, ok := e.land("FAKE_ISSUES=[]")
	if !ok {
		t.Fatalf("land failed\n%s", out)
	}
	if n := strings.Count(e.makeLog(), "-k gate"); n != 3 {
		t.Errorf("three gates of the same tree: %d\n%s", n, out)
	}
	if got := strings.Join(e.mainSubjects(), "|"); got != "fix(kb): s" || e.refs("failed/") != "" {
		t.Errorf("s lands, nothing is rejected: main %q failed %q\n%s", got, e.refs("failed/"), out)
	}
	log := e.log()
	if !strings.Contains(log, "issue create") || !strings.Contains(log, "failed twice on different tests and passed on a third run") ||
		!strings.Contains(log, "TestFirst") || !strings.Contains(log, "TestSecond") || !strings.Contains(log, "changes of the train: s") {
		t.Errorf("a bug names both tests and the train's changes:\n%s", log)
	}
}

// A test red in both runs is not disjoint: no third gate, the bisection runs as before.
func TestLanderBisectsWhenTheTwoRedsShareATest(t *testing.T) {
	e := newLandEnv(t)
	e.queue("s", "fix(kb): s\n", "2026-01-01T10:00:00Z", map[string]string{"FLAKYSHARE": "x\n"})
	out, _ := e.land("FAKE_ISSUES=[]")
	if strings.Contains(out, "gating the same tree once more") || strings.Contains(e.log(), "failed twice on different tests") {
		t.Errorf("an overlap is no flake of two tests:\n%s", out)
	}
	if e.refs("failed/") != "s" {
		t.Errorf("s is rejected by the bisection (failed=%q)\n%s", e.refs("failed/"), out)
	}
}

// Two reds of more than ten named tests each may be cut by the ten-name limit of the report: no third gate.
func TestLanderDoesNotGateAThirdTimeOnCutTestSets(t *testing.T) {
	e := newLandEnv(t)
	e.queue("s", "fix(kb): s\n", "2026-01-01T10:00:00Z", map[string]string{"FLAKYMANY": "x\n"})
	out, _ := e.land("FAKE_ISSUES=[]")
	if strings.Contains(out, "gating the same tree once more") || strings.Contains(e.log(), "on a third run") {
		t.Errorf("a cut set is no proof of disjoint sets:\n%s", out)
	}
	if n := strings.Count(e.makeLog(), "-k gate"); n != 2 {
		t.Errorf("two gates, then the bisection's verdict: %d\n%s", n, out)
	}
}

// A train whose slugs all fail the filter of the flaky issue's body still lands, and the issue is filed.
func TestLanderLandsAThirdGateTrainWhoseSlugsFailTheFilter(t *testing.T) {
	e := newLandEnv(t)
	e.queue("Odd_Slug", "fix(kb): s\n", "2026-01-01T10:00:00Z", map[string]string{"FLAKYDIFF": "x\n"})
	out, ok := e.land("FAKE_ISSUES=[]")
	if !ok || strings.Join(e.mainSubjects(), "|") != "fix(kb): s" || !strings.Contains(e.log(), "issue create") {
		t.Fatalf("the train lands and the issue is filed (ok=%v)\n%s", ok, out)
	}
}
