package provisioning

import (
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
