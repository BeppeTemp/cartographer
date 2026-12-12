package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const bindingDescriptor = `{"type":"http","url":"https://svc.example.com/mcp","headers":{"A":"${secret:svc#TOKEN}"}}`

// secretBindingFixture is a config with one approved descriptor bound to
// targets, and a manifest serving it; fetched counts the manifest fetches.
func secretBindingFixture(t *testing.T, bound map[string]string, fetched *int) (*clientconfig.Config, func(*clientconfig.Config) (contract.Manifest, error)) {
	t.Helper()
	a := mcpVarsArtifact("svc", "h1", bindingDescriptor)
	cfg := &clientconfig.Config{}
	if err := cfg.ApproveBound("kb-a", "svc", "h1", "", bindingDescriptor, contract.SecretBinding(bound), "", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	// An approval with no binding, and a fake skill approval carrying one: only
	// the descriptor in the manifest is checked.
	if err := cfg.ApproveBound("kb-a", "skill/run", "h2", "", "", contract.SecretBinding(bound), "", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	return cfg, func(*clientconfig.Config) (contract.Manifest, error) {
		*fetched++
		return contract.Manifest{Artifacts: []contract.Artifact{a}}, nil
	}
}

func withTargets(t *testing.T, f func(kb string, refs []contract.SecretRef) (map[string]string, error)) {
	t.Helper()
	old := doctorSecretTargets
	doctorSecretTargets = f
	t.Cleanup(func() { doctorSecretTargets = old })
}

// AC-approval-scope-29: a moved target warns with the fix; the same targets
// (a rotated value) stay silent.
func TestCheckMCPSecretBindings_MovedTargetWarns(t *testing.T) {
	var fetched int
	cfg, fetch := secretBindingFixture(t, map[string]string{"svc#TOKEN": "secrets.env#a"}, &fetched)
	withTargets(t, func(string, []contract.SecretRef) (map[string]string, error) {
		return map[string]string{"svc#TOKEN": "secrets.env#b"}, nil
	})
	f := checkMCPSecretBindings(cfg, fetch)
	if len(f) != 1 || f[0].Severity != doctorWarning || f[0].Check != "mcp-secret-binding" {
		t.Fatalf("findings = %+v, want one warning", f)
	}
	if !strings.Contains(f[0].Message, "kb-a/svc") || !strings.Contains(f[0].Message, "svc#TOKEN -> secrets.env#b") || f[0].Fix != "cartographer approve mcp svc --kb kb-a" {
		t.Errorf("finding = %+v", f[0])
	}

	withTargets(t, func(string, []contract.SecretRef) (map[string]string, error) {
		return map[string]string{"svc#TOKEN": "secrets.env#a"}, nil // value rotated, target the same
	})
	if f := checkMCPSecretBindings(cfg, fetch); len(f) != 0 {
		t.Errorf("unchanged targets: %+v", f)
	}
}

// AC-approval-scope-30: no binding, no fetch and no call.
func TestCheckMCPSecretBindings_NoBindingMakesNoCall(t *testing.T) {
	cfg := &clientconfig.Config{}
	if err := cfg.ApproveMCP("kb-a", "svc", "h1", time.Now()); err != nil { // an approval made before the binding existed
		t.Fatal(err)
	}
	called := false
	withTargets(t, func(string, []contract.SecretRef) (map[string]string, error) { called = true; return nil, nil })
	fetched := false
	f := checkMCPSecretBindings(cfg, func(*clientconfig.Config) (contract.Manifest, error) { fetched = true; return contract.Manifest{}, nil })
	if len(f) != 0 || called || fetched {
		t.Errorf("findings %+v, called %v, fetched %v: want nothing", f, called, fetched)
	}
}

// AC-approval-scope-30: status never asks for targets.
func TestStatusMakesNoSecretResolveCall(t *testing.T) {
	called := false
	withTargets(t, func(string, []contract.SecretRef) (map[string]string, error) { called = true; return nil, nil })
	s := statusSnapshot{Schema: statusSchema, State: "drift", Providers: []providerStatus{{Name: "claude", Connected: true, State: "drift", Revision: "a", LockRevision: "b",
		Added: []statusArtifact{{Kind: "mcp", Name: "svc", Source: "kb:kb-a"}}}}}
	withStdout(t, func() { renderStatus("table", s, 1) })
	if called {
		t.Error("status asked the server for secret targets")
	}
}

// AC-approval-scope-31: a server that cannot answer is one info finding.
func TestCheckMCPSecretBindings_ErrorIsOneInfo(t *testing.T) {
	var fetched int
	cfg, fetch := secretBindingFixture(t, map[string]string{"svc#TOKEN": "x"}, &fetched)
	withTargets(t, func(string, []contract.SecretRef) (map[string]string, error) {
		return nil, errors.New("unknown argument targets")
	})
	f := checkMCPSecretBindings(cfg, fetch)
	if len(f) != 1 || f[0].Severity != doctorInfo {
		t.Fatalf("findings = %+v, want one info", f)
	}
}

// AC-approval-scope-31: a manifest that cannot be fetched is one info finding too.
func TestCheckMCPSecretBindings_ManifestErrorIsOneInfo(t *testing.T) {
	var fetched int
	cfg, _ := secretBindingFixture(t, map[string]string{"svc#TOKEN": "x"}, &fetched)
	f := checkMCPSecretBindings(cfg, func(*clientconfig.Config) (contract.Manifest, error) {
		return contract.Manifest{}, errors.New("server down")
	})
	if len(f) != 1 || f[0].Severity != doctorInfo || f[0].Check != "mcp-secret-binding" {
		t.Fatalf("findings = %+v, want one info", f)
	}
}
