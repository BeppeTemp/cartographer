package provisioning

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// `requires: env:NAME` and `os:<name>`: judged on the client's Machine, unmet
// where none is given.

func machine(goos string, env map[string]string) *contract.Machine {
	return &contract.Machine{GOOS: goos, Env: func(n string) (string, bool) { v, ok := env[n]; return v, ok }}
}

func resolveWith(m *contract.Machine, arts ...contract.Artifact) contract.ProjectionResult {
	in := contract.ProjectionInput{Key: "p", Provider: configurator.ProviderClaudeCode, Scope: contract.ScopeGlobal, Manifest: manifestOf(arts...)}
	return contract.ResolveProjections([]contract.ProjectionInput{in}, contract.ProjectOptions{Machine: m})["p"]
}

// AC-secrets-run-20: an unmet env: or os: leaves the artifact out, with a note.
func TestResolveMachineRequirements(t *testing.T) {
	m := machine("linux", map[string]string{"HAS": "v", "EMPTY": ""})
	r := resolveWith(m,
		reqSkill("met", "env:HAS", "os:linux"),
		reqSkill("no-env", "env:MISSING"),
		reqSkill("empty-env", "env:EMPTY"),
		reqSkill("no-os", "os:darwin"),
		skillArt("plain", "---\nname: plain\ndescription: d\n---\nb\n"),
	)
	if got := strings.Join(projectedNames(r.Manifest), ","); got != "skill/met,skill/plain" {
		t.Fatalf("projected %q", got)
	}
	for id, want := range map[string]string{
		"skill/no-env":    "requires env:MISSING (it is not set on this machine)",
		"skill/empty-env": "requires env:EMPTY (it is not set on this machine)",
		"skill/no-os":     "requires os:darwin (this machine is linux)",
	} {
		if got := noteFor(r, id); got != want {
			t.Errorf("%s: note %q, want %q", id, got, want)
		}
	}
}

// AC-secrets-run-22: the chain through an unmet env:.
func TestResolveMachineRequirementSkipsDependents(t *testing.T) {
	r := resolveWith(machine("linux", nil), reqSkill("x", "env:NOPE"), reqSkill("dep", "skill:x"))
	if len(r.Manifest.Artifacts) != 0 {
		t.Fatalf("projected %v", projectedNames(r.Manifest))
	}
	want := "requires skill/x (skipped: requires env:NOPE (it is not set on this machine))"
	if got := noteFor(r, "skill/dep"); got != want {
		t.Errorf("chain %q, want %q", got, want)
	}
}

// AC-secrets-run-21: an empty ProjectOptions never reads as met.
func TestResolveWithoutMachineIsUnmet(t *testing.T) {
	r := resolveWith(nil, reqSkill("e", "env:HOME"), reqSkill("o", "os:linux"))
	if len(r.Manifest.Artifacts) != 0 {
		t.Fatalf("projected %v", projectedNames(r.Manifest))
	}
	if got := noteFor(r, "skill/e"); got != "requires env:HOME ("+contract.MachineUnknownCause+")" {
		t.Errorf("env note %q", got)
	}
	if got := noteFor(r, "skill/o"); got != "requires os:linux ("+contract.MachineUnknownCause+")" {
		t.Errorf("os note %q", got)
	}
}

// AC-secrets-run-21: the server's view reports unverified.
func TestClientModesMachineRequirementIsUnverified(t *testing.T) {
	arts := []contract.Artifact{reqSkill("e", "env:HOME"), reqSkill("dep", "skill:e"), reqSkill("o", "os:linux")}
	modes := contract.ClientModes(arts, contract.ProjectOptions{})
	for _, id := range []string{"skill/e", "skill/dep", "skill/o"} {
		m := modeOf(modes, id, configurator.ProviderClaudeCode)
		if m.Mode != contract.ModeUnverified || m.Reason != "depends on the client's machine" {
			t.Errorf("%s = %+v", id, m)
		}
	}
}

func machineWithBins(bins ...string) *contract.Machine {
	m := machine("linux", nil)
	m.HasBin = func(n string) bool { return slices.Contains(bins, n) }
	return m
}

// AC-requires-bin-2: an unmet bin: skips the artifact and its dependents.
func TestResolveBinRequirements(t *testing.T) {
	arts := []contract.Artifact{reqSkill("needs", "bin:python3"), reqSkill("dep", "skill:needs")}
	r := resolveWith(machineWithBins(), arts...)
	if len(r.Manifest.Artifacts) != 0 {
		t.Fatalf("projected %v", projectedNames(r.Manifest))
	}
	const note = "requires bin:python3 (it is not on this machine's PATH)"
	if got := noteFor(r, "skill/needs"); got != note {
		t.Errorf("note %q, want %q", got, note)
	}
	if got, want := noteFor(r, "skill/dep"), "requires skill/needs (skipped: "+note+")"; got != want {
		t.Errorf("chain %q, want %q", got, want)
	}
	r = resolveWith(machineWithBins("python3"), arts...)
	if got := strings.Join(projectedNames(r.Manifest), ","); got != "skill/needs,skill/dep" {
		t.Errorf("met: projected %q", got)
	}
}

// AC-requires-bin-3: without a Machine, or without HasBin, bin: is never met.
func TestResolveBinWithoutHasBinIsUnverified(t *testing.T) {
	art := reqSkill("b", "bin:sh")
	for _, m := range []*contract.Machine{nil, machine("linux", nil)} {
		r := resolveWith(m, art)
		if got, want := noteFor(r, "skill/b"), "requires bin:sh ("+contract.MachineUnknownCause+")"; got != want {
			t.Errorf("note %q, want %q", got, want)
		}
	}
	modes := contract.ClientModes([]contract.Artifact{art}, contract.ProjectOptions{})
	got := modeOf(modes, "skill/b", configurator.ProviderClaudeCode)
	if got.Mode != contract.ModeUnverified || got.Reason != "depends on the client's machine" {
		t.Errorf("mode = %+v", got)
	}
}

// AC-requires-bin-4: the lookup on this process's PATH. Nothing is executed.
func TestLocalMachineHasBin(t *testing.T) {
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
		t.Setenv("PATHEXT", ".EXE")
	}
	write := func(path string, mode os.FileMode) {
		if err := os.WriteFile(path, []byte("x"), mode); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	write(filepath.Join(dir, "tool"+ext), 0o755)
	write(filepath.Join(dir, "plain"), 0o644)
	if err := os.Mkdir(filepath.Join(dir, "folder"+ext), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	has := LocalMachine().HasBin
	if !has("tool") {
		t.Error("tool on PATH not found")
	}
	for _, n := range []string{"plain", "folder", "absent", filepath.Join(dir, "tool"+ext)} {
		if has(n) {
			t.Errorf("%q found", n)
		}
	}

	cwd := t.TempDir()
	write(filepath.Join(cwd, "here"+ext), 0o755)
	t.Chdir(cwd)
	for _, path := range []string{".", string(os.PathListSeparator) + dir} {
		t.Setenv("PATH", path)
		if has("here") {
			t.Errorf("PATH %q: a program of the working directory was found", path)
		}
	}
}

// LocalMachine reads this process (the sync and status call sites are covered
// in cmd/cartographer, AC-secrets-run-20).
func TestLocalMachineMatchesProcess(t *testing.T) {
	t.Setenv("CARTO_TEST_REQ_VAR", "1")
	lm := LocalMachine()
	if v, ok := lm.Env("CARTO_TEST_REQ_VAR"); !ok || v != "1" {
		t.Errorf("Env = %q, %v", v, ok)
	}
	if _, ok := lm.Env("CARTO_TEST_REQ_UNSET_VAR"); ok {
		t.Error("an unset variable reads as set")
	}
	a := resolveWith(lm, reqSkill("s", "env:CARTO_TEST_REQ_VAR", "os:"+lm.GOOS))
	b := resolveWith(lm, reqSkill("s", "env:CARTO_TEST_REQ_VAR", "os:"+lm.GOOS))
	if len(a.Manifest.Artifacts) != 1 || a.Manifest.Revision != b.Manifest.Revision {
		t.Errorf("projected %v", projectedNames(a.Manifest))
	}
}
