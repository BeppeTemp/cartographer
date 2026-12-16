package repodocs

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type freezeCase struct {
	name      string
	releases  string // "<tag>:<draft> ..."
	open      bool
	candidate string // oldest candidate of the pending version, when open
}

// scripts/freeze-open.sh is the one place that says whether the freeze is open: a
// release candidate newer than the latest stable release exists (D1384); the
// Dependabot workflows ask it (D1180). TRAP pinned here: the stable release is read
// from the releases listing, never `releases/latest` (a 0.x pre-release flag hides
// it), and a draft is not released yet.
func TestFreezeOpenFromTheCandidate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on ubuntu only; bash on Windows may be WSL")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	cases := []freezeCase{
		{"no candidate", "v0.8.0:false", false, ""},
		{"candidate newer than stable", "v0.9.0-rc.20260101:true v0.8.0:false", true, "v0.9.0-rc.20260101"},
		{"stable published, candidate still there", "v0.9.0-rc.20260101:false v0.9.0:false v0.8.0:false", false, ""},
		{"stable still a draft", "v0.9.0-rc.20260101:false v0.9.0:true v0.8.0:false", true, "v0.9.0-rc.20260101"},
		{"numeric, not lexical", "v0.10.0-rc.20260101:false v0.9.0:false", true, "v0.10.0-rc.20260101"},
		{"two candidates of one version", "v0.9.0-rc.20260103:false v0.9.0-rc.20260101:false v0.8.0:false", true, "v0.9.0-rc.20260101"},
		// AC-P4-2: the oldest candidate across both shapes, the counter numeric.
		{"two candidates of one day", "v0.9.0-rc.20260101.2:false v0.9.0-rc.20260101.1:false v0.8.0:false", true, "v0.9.0-rc.20260101.1"},
		{"old shape before .1 of its day", "v0.9.0-rc.20260101.1:false v0.9.0-rc.20260101:false v0.8.0:false", true, "v0.9.0-rc.20260101"},
		{"an older day first, whatever the counter", "v0.9.0-rc.20260102.1:false v0.9.0-rc.20260101.7:false v0.8.0:false", true, "v0.9.0-rc.20260101.7"},
		{"nine before ten", "v0.9.0-rc.20260101.10:false v0.9.0-rc.20260101.9:false v0.8.0:false", true, "v0.9.0-rc.20260101.9"},
		{"candidate of a lower version", "v0.8.0-rc.20260101:false v0.9.0:false", false, ""},
	}
	bashVersion := "unknown"
	if v, err := exec.Command(bash, "--version").Output(); err == nil {
		bashVersion, _, _ = strings.Cut(string(v), "\n")
	}
	// run runs the script and returns stdout, stderr and the exit code (-1 when it did not run).
	run := func(c freezeCase, mode string) (string, string, int, error) {
		cmd := exec.Command(bash, "scripts/freeze-open.sh", mode)
		cmd.Dir = repoRoot(t)
		cmd.Env = append(cmd.Environ(), "GH_REPO=example/repo", "FREEZE_RELEASES="+c.releases)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code, err = ee.ExitCode(), nil
		} else if err != nil {
			code = -1
		}
		return stdout.String(), stderr.String(), code, err
	}
	for _, c := range cases {
		out, errout, code, err := run(c, "--candidate")
		detail := fmt.Sprintf("exit %d, stdout %q, stderr %q, %s", code, out, errout, bashVersion)
		switch {
		case err != nil:
			t.Errorf("%s: freeze-open.sh did not run: %v (%s)", c.name, err, detail)
		case code == 0:
			if !c.open {
				t.Errorf("%s: freeze reported open, want closed (%s)", c.name, detail)
			}
			if got := strings.TrimSpace(out); got != c.candidate {
				t.Errorf("%s: candidate %q, want %q (%s)", c.name, got, c.candidate, detail)
			}
		case code == 1:
			if c.open {
				t.Errorf("%s: freeze reported closed, want open (%s)", c.name, detail)
			}
		default:
			t.Errorf("%s: freeze-open.sh --candidate failed (%s)", c.name, detail)
		}
		// The lander's mode says the same in a word, with the same exit code.
		got, errOut, code, err := run(c, "--state")
		want, wantCode := "closed\n", 1
		if c.open {
			want, wantCode = "open\n", 0
		}
		if err != nil || got != want || code != wantCode {
			t.Errorf("%s: --state printed %q exit %d (err %v), want %q exit %d (stderr %q, %s)", c.name, got, code, err, want, wantCode, errOut, bashVersion)
		}
	}
}

// An unreadable listing is open for the gate (exit 0, nothing to wait on) but is
// never "no candidate" for a caller that deletes candidates: --candidate(s) exit 3
// with the message on stderr and nothing on stdout (release-train `discard` fails on it).
// For the lander (--state) it is `unknown`, exit 3: neither open nor closed.
func TestFreezeOpenUnreadableListing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on ubuntu only; bash on Windows may be WSL")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args   []string
		code   int
		stdout string
	}{{nil, 0, ""}, {[]string{"--candidate"}, 3, ""}, {[]string{"--candidates"}, 3, ""}, {[]string{"--state"}, 3, "unknown\n"}} {
		cmd := exec.Command(bash, append([]string{"scripts/freeze-open.sh"}, c.args...)...)
		cmd.Dir = repoRoot(t)
		cmd.Env = append(cmd.Environ(), "GH_REPO=example/repo", "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		code := 0
		var ee *exec.ExitError
		if err := cmd.Run(); errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != c.code || stdout.String() != c.stdout || !strings.Contains(stderr.String(), "cannot list the releases") {
			t.Errorf("freeze-open.sh %v: exit %d stdout %q stderr %q, want exit %d, stdout %q, the message", c.args, code, stdout.String(), stderr.String(), c.code, c.stdout)
		}
	}
}

// A listing that fails must fail the job, not read as "no PR": `for n in $(gh ...)`
// and `< <(gh ...)` hide the exit status from bash -e. The step is run for real with
// a gh that always fails, in both freeze states.
func TestDependabotArmFailsOnUnreadableListing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on ubuntu only; bash on Windows may be WSL")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	root := repoRoot(t)
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readFile(t, root, ".github/workflows/dependabot-arm.yml")), &wf); err != nil {
		t.Fatal(err)
	}
	var run string
	for _, st := range wf.Jobs["reconcile"].Steps {
		if st.Run != "" {
			run = st.Run
		}
	}
	if run == "" {
		t.Fatal("dependabot-arm.yml: no run step in reconcile")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, releases := range map[string]string{"freeze open": "v0.9.0-rc.20260101:false v0.8.0:false", "freeze closed": "v0.8.0:false"} {
		cmd := exec.Command(bash, "-e", "-o", "pipefail", "-c", run)
		cmd.Dir = root
		cmd.Env = append(cmd.Environ(), "GH_REPO=example/repo", "FREEZE_RELEASES="+releases,
			"GITHUB_STEP_SUMMARY=/dev/null", "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if err := cmd.Run(); err == nil {
			t.Errorf("dependabot-arm.yml, %s: the step succeeded with a failing gh listing", name)
		}
	}
}

// No workflow loops (`for ... in $(gh`, `done < <(gh`) over a gh listing: the exit status of the listing is lost.
func TestWorkflowsDoNotLoopOverUncheckedListings(t *testing.T) {
	root := repoRoot(t)
	files, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	re := regexp.MustCompile(`for [a-z_]+ in \$\(\s*gh\b|done\s*<\s*<\(\s*gh\b`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := re.Find(b); m != nil {
			t.Errorf("%s: %q hides the exit status of gh from bash -e: assign the listing first", filepath.Base(f), m)
		}
	}
}

// The rule a bot follows to arm auto-merge, shared by both workflows (D329, D1020).
func TestDependabotEligible(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on ubuntu only; bash on Windows may be WSL")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	cases := []struct {
		args []string
		ok   bool
	}{
		{[]string{"go_modules", "version-update:semver-minor"}, true},
		{[]string{"github_actions", "version-update:semver-patch", "version-update:semver-minor"}, true},
		{[]string{"go_modules", "version-update:semver-minor", "version-update:semver-major"}, false},
		{[]string{"docker", "version-update:semver-patch"}, false},
	}
	for _, c := range cases {
		cmd := exec.Command(bash, append([]string{"scripts/dependabot-eligible.sh"}, c.args...)...)
		cmd.Dir = repoRoot(t)
		if got := cmd.Run() == nil; got != c.ok {
			t.Errorf("dependabot-eligible.sh %v: eligible=%v, want %v", c.args, got, c.ok)
		}
	}
}

// A Dependabot bump that arms itself in the freeze moves main off the release
// candidate and the release gate skips (D1180): the arming step asks the script,
// what was armed before the candidate is disarmed, and the re-arm after the release
// fails loudly and applies the same eligibility rule.
func TestDependabotWorkflowsHonourTheFreeze(t *testing.T) {
	root := repoRoot(t)
	auto := readFile(t, root, ".github/workflows/dependabot-automerge.yml")
	for _, want := range []string{"scripts/freeze-open.sh", "steps.freeze.outputs.open != 'true'", "scripts/dependabot-eligible.sh", "ref: main"} {
		if !strings.Contains(auto, want) {
			t.Errorf("dependabot-automerge.yml: missing %q (checkout main, never the PR, before running a script with a write token)", want)
		}
	}
	arm := readFile(t, root, ".github/workflows/dependabot-arm.yml")
	for _, want := range []string{
		"workflow_run", "workflows: [release, preview, release-train]", "workflow_dispatch",
		"scripts/freeze-open.sh", "scripts/dependabot-eligible.sh", "gh pr merge --auto --squash", "gh pr merge --disable-auto",
		"cancel-in-progress: false", "GITHUB_STEP_SUMMARY", "exit \"$failed\"", "ref: main",
	} {
		if !strings.Contains(arm, want) {
			t.Errorf("dependabot-arm.yml: missing %q", want)
		}
	}
	// freeze-open.sh lists the releases: without `contents: read` and a token the
	// call fails and the freeze counts as open, so nothing is ever armed.
	for name, raw := range map[string]string{"dependabot-automerge.yml": auto, "dependabot-arm.yml": arm} {
		var wf struct {
			Permissions map[string]string `yaml:"permissions"`
			Jobs        map[string]struct {
				Permissions map[string]string `yaml:"permissions"`
				Steps       []struct {
					Run string            `yaml:"run"`
					Env map[string]string `yaml:"env"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal([]byte(raw), &wf); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		calls := 0
		for jobName, job := range wf.Jobs {
			for _, st := range job.Steps {
				if strings.Contains(st.Run, "scripts/freeze-open.sh") {
					calls++
					// Workflow level or job level: zizmor wants write scopes on the job.
					ok := func(m map[string]string) bool { return m["contents"] == "read" || m["contents"] == "write" }
					if !ok(wf.Permissions) && !ok(job.Permissions) {
						t.Errorf("%s: job %s runs freeze-open.sh without `contents: read`", name, jobName)
					}
					if st.Env["GH_TOKEN"] == "" || st.Env["GH_REPO"] == "" {
						t.Errorf("%s: a step runs freeze-open.sh without GH_TOKEN and GH_REPO in its env", name)
					}
				}
			}
		}
		if calls == 0 {
			t.Errorf("%s: no step runs freeze-open.sh", name)
		}
	}
	if strings.Contains(arm, "schedule") || strings.Contains(arm, "Europe/Rome") {
		t.Error("dependabot-arm.yml: no schedule and no time zone: the freeze state decides (D1384)")
	}
	if strings.Contains(arm, "|| echo") {
		t.Error("dependabot-arm.yml: a failed arm must fail the job, not be swallowed")
	}
}

// awkProgram is the single-quoted program of an awk call, which may span lines.
var awkProgram = regexp.MustCompile(`\bawk\b[^'\n]*'([^']*)'`)

// awkRegexInterval is a regex literal /.../ holding an interval expression {n} or {n,m}.
var awkRegexInterval = regexp.MustCompile(`/(?:[^/\\\n]|\\.)*\{[0-9]+(?:,[0-9]*)?\}(?:[^/\\\n]|\\.)*/`)

// awkIntervals returns the regex literals of the awk programs in text that use an
// interval expression.
func awkIntervals(text string) []string {
	var found []string
	for _, m := range awkProgram.FindAllStringSubmatch(text, -1) {
		found = append(found, awkRegexInterval.FindAllString(m[1], -1)...)
	}
	return found
}

// TRAP pinned here (#2470): mawk 1.3.4, the awk of some Debian and Ubuntu hosts,
// aborts on an interval expression in a regex ({8}, {2,4}: "REcompile() - panic",
// exit 100), so an awk program in scripts/ or the workflows spells the repetition out.
func TestAwkRegexHasNoIntervalExpression(t *testing.T) {
	root := repoRoot(t)
	var files []string
	for _, g := range []string{"scripts/*.sh", ".github/workflows/*.yml"} {
		m, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(g)))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) == 0 {
		t.Fatal("no script or workflow found")
	}
	for _, f := range files {
		for _, re := range awkIntervals(readFileAbs(t, f)) {
			rel, _ := filepath.Rel(root, f)
			t.Errorf("%s: awk regex %s uses an interval expression, which mawk rejects: spell the repetition out", filepath.ToSlash(rel), re)
		}
	}
}

func TestAwkIntervalsCatchesTheShape(t *testing.T) {
	for _, c := range []struct {
		text string
		bad  bool
	}{
		{`x=$(awk '$1 ~ /^v[0-9]+-rc\.[0-9]{8}$/ {print $1}' <<<"$r")`, true},
		{"awk -v a=1 '\n  $0 ~ /^[a-z]{2,4}$/ { n++ }'", true},
		{`awk '$1 ~ /^v[0-9][0-9]$/ {print $1}'`, false},
		{`awk 'NR > 1 { print $2 }'`, false},
		{`grep -E '[0-9]{8}' file`, false},
	} {
		if got := len(awkIntervals(c.text)) > 0; got != c.bad {
			t.Errorf("awkIntervals(%q) found=%v, want %v", c.text, got, c.bad)
		}
	}
}

// TRAP pinned here: `echo "$pending" | head -1` under pipefail failed with 141
// (SIGPIPE) now and then when head left before echo finished writing (#2778). The
// pick of the oldest of several candidates runs many times: every run must exit 0.
func TestFreezeOpenCandidateNeverSigpipes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on ubuntu only; bash on Windows may be WSL")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	// The failure needs more than a pipe buffer (64 KB) to write: long counters keep the
	// list short, so the script's own loop over the tags stays fast.
	pad := strings.Repeat("0", 600)
	var rels []string
	for i := 1; i <= 150; i++ {
		rels = append(rels, fmt.Sprintf("v0.9.0-rc.20260101.%s%d:false", pad, i))
	}
	rels = append(rels, "v0.8.0:false")
	want := "v0.9.0-rc.20260101." + pad + "1"
	for i := 0; i < 5; i++ {
		cmd := exec.Command(bash, "scripts/freeze-open.sh", "--candidate")
		cmd.Dir = repoRoot(t)
		cmd.Env = append(cmd.Environ(), "GH_REPO=example/repo", "FREEZE_RELEASES="+strings.Join(rels, " "))
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("run %d: err %v, out %.60q", i, err, out)
		}
	}
}
