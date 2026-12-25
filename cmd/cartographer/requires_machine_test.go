package main

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// AC-secrets-run-20: sync (clientsync.go) and status (status_snapshot.go) both
// resolve through resolveProjectionSet with provisioning.LocalMachine, so one
// resolver gives them one answer; the source audit in internal/provisioning
// fails on a call site that drops the Machine. snapshotForConfig itself needs a
// server and a lockfile, so the shared step is exercised here.
func TestResolveProjectionSetJudgesRequiresOnTheLocalMachine(t *testing.T) {
	t.Setenv("CARTO_TEST_REQ_SET", "1")
	mk := func(name, reqs string) contract.Artifact {
		return contract.Artifact{Kind: "skill", Name: name, Source: "kb:kb-a", Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: " + name + "\ndescription: d\nrequires: [" + reqs + "]\n---\nb\n")}}}
	}
	ps := []syncProjection{{Provider: "claude", Scope: contract.ScopeGlobal}}
	manifests := map[string]contract.Manifest{projectionKey(ps[0]): {Artifacts: []contract.Artifact{
		mk("met", "env:CARTO_TEST_REQ_SET"),
		mk("unmet", "env:CARTO_TEST_REQ_UNSET"),
	}}}
	opts := contract.ProjectOptions{Machine: provisioning.LocalMachine()}
	a := resolveProjectionSet(ps, manifests, opts)[projectionKey(ps[0])]
	b := resolveProjectionSet(ps, manifests, opts)[projectionKey(ps[0])]
	if len(a.Manifest.Artifacts) != 1 || a.Manifest.Artifacts[0].Name != "met" {
		t.Fatalf("projected %+v", a.Manifest.Artifacts)
	}
	want := "requires env:CARTO_TEST_REQ_UNSET (it is not set on this machine)"
	for _, r := range []contract.ProjectionResult{a, b} {
		if len(r.Notes) != 1 || r.Notes[0].Kind != contract.NoteSkipped || r.Notes[0].Artifact != "skill/unmet" || r.Notes[0].Reason != want {
			t.Errorf("notes %+v, want skipped %q", r.Notes, want)
		}
	}
}

// AC-requires-bin-5: an unmet bin: reads the same from status and from sync's
// printer, through resolveProjectionSet and LocalMachine.
func TestStatusPrintsTheSkippedBinNoteSyncPrints(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	m := contract.Manifest{Artifacts: []contract.Artifact{{Kind: "skill", Name: "needs-bin", Source: "kb:kb-a", ContentHash: "h", Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: needs-bin\ndescription: d\nrequires: [bin:carto-test-absent]\n---\nb\n")}}}}}
	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		out := map[string]contract.Manifest{}
		for _, p := range ps {
			out[projectionKey(p)] = m
		}
		return out, nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})
	t.Setenv("PATH", t.TempDir())

	line := "[claude] skipped: skill/needs-bin requires bin:carto-test-absent (it is not on this machine's PATH)"
	out := withStdout(t, func() { cmdStatus(nil) })
	if !strings.Contains(out, line+"\n") {
		t.Fatalf("status output lacks %q:\n%s", line, out)
	}
	ps := []syncProjection{{Provider: "claude", Scope: contract.ScopeGlobal}}
	res := resolveProjectionSet(ps, map[string]contract.Manifest{"claude": m}, contract.ProjectOptions{Machine: provisioning.LocalMachine()})["claude"]
	_, skipped := provisioning.ReportNotes(res.Notes)
	var b strings.Builder
	printResolverNotes(&b, "claude", nil, skipped, "degraded", "skipped")
	if b.String() != line+"\n" {
		t.Errorf("sync printer = %q, want %q", b.String(), line)
	}
}

// AC-secrets-run-20: `status` prints the skipped note of an unmet env:
// requirement as the line sync prints, and nothing when the variable is set.
func TestStatusPrintsTheSkippedNoteSyncPrints(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	m := contract.Manifest{Artifacts: []contract.Artifact{{Kind: "skill", Name: "needs-var", Source: "kb:kb-a", ContentHash: "h", Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: needs-var\ndescription: d\nrequires: [env:CARTO_TEST_STATUS_REQ]\n---\nb\n")}}}}}
	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		out := map[string]contract.Manifest{}
		for _, p := range ps {
			out[projectionKey(p)] = m
		}
		return out, nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	line := "[claude] skipped: skill/needs-var requires env:CARTO_TEST_STATUS_REQ (it is not set on this machine)"
	t.Setenv("CARTO_TEST_STATUS_REQ", "")
	out := withStdout(t, func() { cmdStatus(nil) })
	if !strings.Contains(out, line+"\n") {
		t.Fatalf("status output lacks %q:\n%s", line, out)
	}
	// The same notes through sync's printer give the same line.
	ps := []syncProjection{{Provider: "claude", Scope: contract.ScopeGlobal}}
	res := resolveProjectionSet(ps, map[string]contract.Manifest{"claude": m}, contract.ProjectOptions{Machine: provisioning.LocalMachine()})["claude"]
	_, skipped := provisioning.ReportNotes(res.Notes)
	var b strings.Builder
	printResolverNotes(&b, "claude", nil, skipped, "degraded", "skipped")
	if b.String() != line+"\n" {
		t.Errorf("sync printer = %q, want %q", b.String(), line)
	}

	t.Setenv("CARTO_TEST_STATUS_REQ", "1")
	out = withStdout(t, func() { cmdStatus(nil) })
	if strings.Contains(out, "skipped:") {
		t.Errorf("a met requirement prints no skipped line:\n%s", out)
	}
}
