package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/buildid"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/service"
)

func TestCmdStatus_VersionReport(t *testing.T) {
	cases := []struct {
		name             string
		serverURL        string
		clientVersion    string
		serverVersion    string
		serverBuild      string
		serviceInstalled bool
		drift            bool
		want             []string
		dontWant         []string
	}{
		{
			name:          "matching versions",
			serverURL:     "https://cartographer.example/mcp",
			clientVersion: "v1.2.3",
			serverVersion: "v1.2.3",
			want:          []string{"client v1.2.3 — server v1.2.3 (https://cartographer.example/mcp)", "[claude] in-sync"},
			dontWant:      []string{"version skew:", "old binary"},
		},
		{
			name:          "remote skew",
			serverURL:     "https://cartographer.example/mcp",
			clientVersion: "v1.2.3",
			serverVersion: "v1.2.2",
			want:          []string{"version skew: client v1.2.3 ≠ server v1.2.2"},
			dontWant:      []string{"old binary"},
		},
		{
			name:             "loopback installed service",
			serverURL:        "http://127.0.0.1:39273/mcp",
			clientVersion:    "v1.2.3",
			serverVersion:    "v1.2.2",
			serviceInstalled: true,
			want: []string{
				"version skew: client v1.2.3 ≠ server v1.2.2",
				"local service may still run the old binary — run: cartographer upgrade-repair",
			},
		},
		{
			name:             "same version, another build of the local service",
			serverURL:        "http://127.0.0.1:39273/mcp",
			clientVersion:    "v1.2.3",
			serverVersion:    "v1.2.3",
			serverBuild:      "vcs:rebuilt-elsewhere",
			serviceInstalled: true,
			want: []string{
				"build skew: the local service runs another build of v1.2.3 than this binary",
				"local service may still run the old binary — run: cartographer upgrade-repair",
			},
			dontWant: []string{"version skew:"},
		},
		{
			name:             "build skew shows in drift too",
			serverURL:        "http://127.0.0.1:39273/mcp",
			clientVersion:    "v1.2.3",
			serverVersion:    "v1.2.3",
			serverBuild:      "vcs:rebuilt-elsewhere",
			serviceInstalled: true,
			drift:            true,
			want:             []string{"build skew: the local service runs another build of v1.2.3 than this binary", "drift"},
		},
		{
			name:             "same version and build",
			serverURL:        "http://127.0.0.1:39273/mcp",
			clientVersion:    "v1.2.3",
			serverVersion:    "v1.2.3",
			serverBuild:      buildid.Self(),
			serviceInstalled: true,
			dontWant:         []string{"skew:"},
		},
		{
			name:             "a server without the build field",
			serverURL:        "http://127.0.0.1:39273/mcp",
			clientVersion:    "v1.2.3",
			serverVersion:    "v1.2.3",
			serviceInstalled: true,
			dontWant:         []string{"skew:"},
		},
		{
			name:          "a remote server is another binary by nature",
			serverURL:     "https://cartographer.example/mcp",
			clientVersion: "v1.2.3",
			serverVersion: "v1.2.3",
			serverBuild:   "vcs:remote",
			dontWant:      []string{"skew:"},
		},
		{
			name:          "dev is silent",
			serverURL:     "https://cartographer.example/mcp",
			clientVersion: "dev",
			serverVersion: "v1.2.2",
			want:          []string{"client dev — server v1.2.2"},
			dontWant:      []string{"version skew:", "old binary"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			setHome(t, home)
			if err := clientconfig.Save(home, &clientconfig.Config{ServerURL: tc.serverURL, Agents: []string{"claude"}}); err != nil {
				t.Fatalf("save config: %v", err)
			}
			// Since D170 the lock records the revision of the manifest a
			// provider actually receives, so the fixture derives it from the
			// same manifest it serves rather than hardcoding a matching pair.
			served := contract.Manifest{Revision: "rev1"}
			appliedRev := provisioning.FilterForProvider(served, configurator.ProviderClaudeCode).Revision
			if tc.drift {
				appliedRev = "stale-" + appliedRev
			}
			if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{
				"claude": {Provider: "claude", AppliedRevision: appliedRev},
			}}); err != nil {
				t.Fatalf("write lockfile: %v", err)
			}

			oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
			version = tc.clientVersion
			statusHealthFn = func(*clientconfig.Config) (*client.Health, error) {
				return &client.Health{Version: tc.serverVersion, Build: tc.serverBuild}, nil
			}
			statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
				return uniformManifests(served, projectionProviders(ps)), nil, nil
			}
			statusServiceFn = func() (service.Status, error) { return service.Status{Installed: tc.serviceInstalled}, nil }
			t.Cleanup(func() {
				version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
			})

			out := withStdout(t, func() {
				wantCode := 0
				if tc.drift {
					wantCode = 1
				}
				if code := cmdStatus(nil); code != wantCode {
					t.Errorf("cmdStatus = %d, want %d", code, wantCode)
				}
			})
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("output = %q, want %q", out, want)
				}
			}
			for _, dontWant := range tc.dontWant {
				if strings.Contains(out, dontWant) {
					t.Errorf("output = %q, must not contain %q", out, dontWant)
				}
			}
		})
	}
}

// D139: a managed artifact edited or deleted locally is drift, even when the
// manifest and the lockfile agree. status exits 1 where it used to exit 0.
func TestStatus_OnDiskDriftExitsOne(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	if err := clientconfig.Save(home, &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}); err != nil {
		t.Fatalf("save config: %v", err)
	}

	// A materialized skill, recorded in the lockfile with its materialized hash.
	skillDir := filepath.Join(home, ".claude", "skills", "runbooks")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("---\nname: runbooks\ndescription: d\n---\nBody.\n")
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	onDisk, err := provisioning.ContentHashDirOSForKind(skillDir, "skill")
	if err != nil {
		t.Fatalf("hash skill dir: %v", err)
	}
	served := contract.Manifest{Revision: "rev1", Artifacts: []contract.Artifact{
		{Kind: "skill", Name: "runbooks", Source: "kb:wiki", ContentHash: "source-hash", Signed: true, Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: runbooks\ndescription: d\n---\nBody.\n")}}},
	}}
	// D170: the lock carries the revision of the provider's own view.
	appliedRev := provisioning.FilterForProvider(served, configurator.ProviderClaudeCode).Revision
	lock := provisioning.Lock{Provider: "claude", AppliedRevision: appliedRev, Managed: []provisioning.ManagedFile{{
		Kind: "skill", Name: "runbooks", Path: ".claude/skills/runbooks/SKILL.md",
		ContentHash: "source-hash", MaterializedHash: onDisk,
	}}}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": lock}}); err != nil {
		t.Fatalf("write lockfile: %v", err)
	}

	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return uniformManifests(served, projectionProviders(ps)), nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	// Untouched: in-sync.
	out := withStdout(t, func() {
		if code := cmdStatus(nil); code != 0 {
			t.Errorf("cmdStatus on a clean tree = %d, want 0", code)
		}
	})
	if !strings.Contains(out, "in-sync") {
		t.Errorf("output = %q, want in-sync", out)
	}

	// Edited by hand: drift, exit 1, and the finding is named.
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), append(body, []byte("local edit\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	out = withStdout(t, func() {
		if code := cmdStatus(nil); code != 1 {
			t.Errorf("cmdStatus on a locally modified artifact = %d, want 1", code)
		}
	})
	if !strings.Contains(out, "diverged on disk (modified)") || !strings.Contains(out, "skill/runbooks") {
		t.Errorf("output = %q, want the divergence reported", out)
	}
}

// D189: a managed instructions block written into a file the provider does not
// read is not installed. `instructions n/n` must not count it, and status must
// say so — the previous behaviour printed `instructions 1/1` while the agent had
// never seen the directives.
func TestStatus_ShadowedInstructionsNotCountedAsInstalled(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	if err := clientconfig.Save(home, &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"codex"}}); err != nil {
		t.Fatalf("save config: %v", err)
	}

	rel := provisioning.InstructionsFile(configurator.ProviderCodex)
	path := filepath.Join(home, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	block := []byte("<!-- cartographer:instructions:begin -->\nx\n<!-- cartographer:instructions:end -->\n")
	if err := os.WriteFile(path, block, 0o644); err != nil {
		t.Fatal(err)
	}
	served := contract.Manifest{Revision: "rev1", Artifacts: []contract.Artifact{
		{Kind: "instructions", Name: "wiki", Source: "kb:wiki", ContentHash: "source-hash", Signed: true},
	}}
	appliedRev := provisioning.FilterForProvider(served, configurator.ProviderCodex).Revision
	lock := provisioning.Lock{Provider: "codex", AppliedRevision: appliedRev, Managed: []provisioning.ManagedFile{{
		Kind: "instructions", Name: "wiki", Path: rel, ContentHash: "source-hash",
	}}}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{"codex": lock}}); err != nil {
		t.Fatalf("write lockfile: %v", err)
	}

	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return uniformManifests(served, projectionProviders(ps)), nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	out := withStdout(t, func() { cmdStatus(nil) })
	if !strings.Contains(out, "instructions 1/1") {
		t.Fatalf("without an override the block is installed; output = %q", out)
	}
	if strings.Contains(out, "not active") {
		t.Errorf("nothing shadows it yet: %q", out)
	}

	// The user's own override appears. Codex reads it *instead of* AGENTS.md.
	if err := os.WriteFile(filepath.Join(home, ".codex", "AGENTS.override.md"), []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out = withStdout(t, func() { cmdStatus(nil) })
	if strings.Contains(out, "instructions 1/1") {
		t.Errorf("a shadowed block must not count as installed: %q", out)
	}
	if !strings.Contains(out, "instructions 0/1") {
		t.Errorf("expected instructions 0/1: %q", out)
	}
	if !strings.Contains(out, "not active") || !strings.Contains(out, "AGENTS.override.md") {
		t.Errorf("status must name the shadowing file: %q", out)
	}
}

// #1011: a provider in workspace scope (D193) is judged the way sync applies
// it: the global projection against the bundle only, each workspace against
// its own projection. The provider-wide manifest of every bound KB used to be
// compared with the bundle-only global lock, so a clean sync reported drift
// (exit 1) with every KB artifact listed as missing.
func TestStatus_WorkspaceScopedProviderInSyncAfterCleanSync(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	ws := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", ws, []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	canon := cfg.WorkspaceBindings("claude")[0].Path

	bundle := contract.Artifact{Kind: "skill", Name: "cartographer-ops", Source: "bundle", ContentHash: "bundle-hash", Signed: true}
	kbSkill := contract.Artifact{Kind: "skill", Name: "runbooks", Source: "kb:kb-a", ContentHash: "kb-hash", Signed: true, Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: runbooks\ndescription: d\n---\nBody.\n")}}}
	claude := configurator.ProviderClaudeCode
	globalM := contract.Manifest{Artifacts: []contract.Artifact{bundle}}
	wsM := contract.Manifest{Artifacts: []contract.Artifact{kbSkill}}
	globalM.Revision = provisioning.FilterForProviderScoped(globalM, claude, contract.ScopeGlobal).Revision
	wsM.Revision = provisioning.FilterForProviderScoped(wsM, claude, contract.ScopeProject).Revision

	var lf provisioning.LockFile
	lf.SetProjection(provisioning.Projection{Provider: "claude"}, provisioning.Lock{AppliedRevision: globalM.Revision, Managed: []provisioning.ManagedFile{
		{Kind: "skill", Name: "cartographer-ops", Path: ".claude/skills/cartographer-ops/SKILL.md", ContentHash: "bundle-hash"},
	}})
	lf.SetProjection(provisioning.Projection{Provider: "claude", Workspace: canon}, provisioning.Lock{AppliedRevision: wsM.Revision, Managed: []provisioning.ManagedFile{
		{Kind: "skill", Name: "runbooks", Path: ".claude/skills/runbooks/SKILL.md", ContentHash: "kb-hash"},
	}})
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatalf("write lockfile: %v", err)
	}

	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		out := map[string]contract.Manifest{}
		for _, p := range ps {
			if p.BundleOnly {
				out[projectionKey(p)] = globalM
			} else {
				out[projectionKey(p)] = wsM
			}
		}
		return out, nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	// The files the lock names are absent on disk: the on-disk check reports
	// them, so write them (content is irrelevant without a materialized hash).
	for _, f := range []string{
		filepath.Join(home, ".claude/skills/cartographer-ops/SKILL.md"),
		filepath.Join(canon, ".claude/skills/runbooks/SKILL.md"),
	} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out := withStdout(t, func() {
		if code := cmdStatus(nil); code != 0 {
			t.Errorf("cmdStatus after a clean sync = %d, want 0", code)
		}
	})
	if !strings.Contains(out, "in-sync") || strings.Contains(out, "+ skill/") {
		t.Errorf("output = %q, want in-sync with no KB artifact listed as missing", out)
	}

	// A workspace artifact the sync has not materialized yet is real drift.
	if err := os.RemoveAll(filepath.Join(canon, ".claude/skills/runbooks")); err != nil {
		t.Fatal(err)
	}
	lf.Workspaces[canon] = provisioning.WorkspaceLocks{Providers: map[string]provisioning.Lock{"claude": {BaseDir: canon, ProjectScope: true}}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out = withStdout(t, func() {
		if code := cmdStatus(nil); code != 1 {
			t.Errorf("cmdStatus with a missing workspace artifact = %d, want 1", code)
		}
	})
	if !strings.Contains(out, "+ skill/runbooks") {
		t.Errorf("output = %q, want the missing workspace artifact", out)
	}
}

// projectionProviders lists the providers a set of projections belongs to, for
// the stubs of statusManifestsFn that serve one manifest per provider.
func projectionProviders(ps []syncProjection) []string {
	var out []string
	for _, p := range ps {
		if p.Workspace == "" {
			out = append(out, p.Provider)
		}
	}
	return out
}

// #1011 review: sync builds every projection of the run in ONE call, because a
// bundle-only projection receives the bundle depending on what the whole run
// pulls (buildProjectionManifests). status must do the same, or a
// workspace-scoped provider with no KB bindings next to a default-bound one is
// judged against an empty bundle and reported as drift.
func TestStatus_BuildsAllProjectionsInOneCall(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude", "codex"}}
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	var calls [][]syncProjection
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		calls = append(calls, ps)
		out := map[string]contract.Manifest{}
		for _, p := range ps {
			out[projectionKey(p)] = contract.Manifest{}
		}
		return out, nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	withStdout(t, func() { cmdStatus(nil) })
	if len(calls) != 1 {
		t.Fatalf("manifests built in %d calls, want 1 (as sync does)", len(calls))
	}
	var bundleOnly, codexGlobal bool
	for _, p := range calls[0] {
		bundleOnly = bundleOnly || (p.Provider == "claude" && p.BundleOnly)
		codexGlobal = codexGlobal || (p.Provider == "codex" && p.Workspace == "" && !p.BundleOnly)
	}
	if !bundleOnly || !codexGlobal {
		t.Errorf("the single call must carry the bundle-only claude projection and the default codex one: %+v", calls[0])
	}
}

// #1011 review: when sync would refuse a provider before projecting it, the
// status card says why instead of a bare "drift".
func TestStatus_WorkspaceProblemNamesTheCause(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	ws := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", ws, []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}

	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return map[string]contract.Manifest{}, nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	out := withStdout(t, func() {
		if code := cmdStatus(nil); code != 1 {
			t.Errorf("cmdStatus with a gone workspace = %d, want 1", code)
		}
	})
	if !strings.Contains(out, "cannot sync:") || !strings.Contains(out, "is gone") {
		t.Errorf("output = %q, want the cause named", out)
	}
}

// #2135: a bound workspace the process may not list is named on the status card
// with the access hint, as sync reports it, not shown as drift with no cause.
func TestStatus_UnreadableWorkspaceNamesTheCause(t *testing.T) {
	skipUnlessModeEnforced(t)
	home := t.TempDir()
	setHome(t, home)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}
	if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspace("claude", ws, []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	unreadableDir(t, ws)

	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return map[string]contract.Manifest{}, nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	out := withStdout(t, func() {
		if code := cmdStatus(nil); code != 1 {
			t.Errorf("cmdStatus with an unreadable workspace = %d, want 1", code)
		}
	})
	if !strings.Contains(out, ws) || !strings.Contains(out, "bound directory cannot be read") || !strings.Contains(out, "grant the process access") {
		t.Errorf("output = %q, want the workspace, the cause and the hint", out)
	}
}

// #967: a placeholder that now resolves elsewhere than the lockfile recorded
// leaves the materialized artifact stale; status must say so, as sync rewrites it.
func TestStatus_PlaceholderResolutionDriftIsDrift(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	save := func(path string) {
		t.Helper()
		if err := clientconfig.Save(home, &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}, Paths: map[string]string{"tools": path}}); err != nil {
			t.Fatalf("save config: %v", err)
		}
	}
	skillDir := filepath.Join(home, ".claude", "skills", "runbooks")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: runbooks\ndescription: d\n---\nTools: /srv/old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	onDisk, err := provisioning.ContentHashDirOSForKind(skillDir, "skill")
	if err != nil {
		t.Fatal(err)
	}
	src := []byte("---\nname: runbooks\ndescription: d\n---\nTools: {{path:tools}}\n")
	served := contract.Manifest{Revision: "rev1", Artifacts: []contract.Artifact{{
		Kind: "skill", Name: "runbooks", Source: "kb:wiki", ContentHash: "source-hash", Signed: true,
		Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: src}},
	}}}
	lock := provisioning.Lock{
		Provider: "claude", AppliedRevision: provisioning.FilterForProvider(served, configurator.ProviderClaudeCode).Revision,
		Managed: []provisioning.ManagedFile{{
			Kind: "skill", Name: "runbooks", Path: ".claude/skills/runbooks/SKILL.md",
			ContentHash: "source-hash", MaterializedHash: onDisk,
		}},
		ResolvedPlaceholders: map[string]string{"path:tools": "/srv/old"},
	}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": lock}}); err != nil {
		t.Fatal(err)
	}
	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return uniformManifests(served, projectionProviders(ps)), nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	save("/srv/old")
	out := withStdout(t, func() {
		if code := cmdStatus(nil); code != 0 {
			t.Errorf("unchanged resolution: cmdStatus = %d, want 0", code)
		}
	})
	if !strings.Contains(out, "in-sync") {
		t.Errorf("output = %q, want in-sync", out)
	}

	save("/srv/new")
	out = withStdout(t, func() {
		if code := cmdStatus(nil); code != 1 {
			t.Errorf("changed resolution: cmdStatus = %d, want 1", code)
		}
	})
	if !strings.Contains(out, "runbooks") || strings.Contains(out, "in-sync") {
		t.Errorf("output = %q, want the stale skill reported as drift", out)
	}
}

// D1141: a hook installed before the approval contract and unchanged on the
// server is not in the diff, yet sync holds it pending: status says so too, and
// an approval makes it in sync again.
func TestStatus_HeldPreExistingHookIsPendingUntilApproved(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	served := contract.Manifest{Revision: "rev1", Artifacts: []contract.Artifact{{
		Kind: "hook", Name: "guard", Source: "kb:kb-a", ContentHash: "hook-hash",
		Files: []contract.ArtifactFile{{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}`)}},
	}}}
	appliedRev := provisioning.FilterForProvider(served, configurator.ProviderClaudeCode).Revision
	lock := provisioning.Lock{Provider: "claude", AppliedRevision: appliedRev, Managed: []provisioning.ManagedFile{{
		Kind: "hook", Name: "guard", Path: ".claude/hooks/guard/hook.json", ContentHash: "hook-hash",
	}}}
	hookDir := filepath.Join(home, ".claude", "hooks", "guard")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": lock}}); err != nil {
		t.Fatal(err)
	}
	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return uniformManifests(served, projectionProviders(ps)), nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	out := withStdout(t, func() {
		if code := cmdStatus(nil); code != 1 {
			t.Errorf("cmdStatus with a held hook = %d, want 1", code)
		}
	})
	if !strings.Contains(out, "hook/guard") || !strings.Contains(out, "needs_approval") {
		t.Errorf("output = %q, want the hook reported pending", out)
	}

	if err := cfg.ApproveMCP("kb-a", "hook/guard", "hook-hash", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	out = withStdout(t, func() {
		if code := cmdStatus(nil); code != 0 {
			t.Errorf("cmdStatus after approval = %d, want 0", code)
		}
	})
	if !strings.Contains(out, "in-sync") {
		t.Errorf("output = %q, want in-sync", out)
	}
}

// #1188: an instructions projection a derived workspace deliberately does not
// write (its file is tracked, D1019) is not pending: the `instructions not
// written` note says so, and the diff must not list it as missing.
func TestWorkspaceProviderDiff_DerivedTrackedInstructionsAreNotPending(t *testing.T) {
	ws := t.TempDir()
	instr := contract.Artifact{Kind: "instructions", Name: "kb-a", Source: "kb:kb-a", ContentHash: "h1", Signed: true}
	m := contract.Manifest{Artifacts: []contract.Artifact{instr}}
	sp := syncProjection{Provider: "codex", Workspace: ws, BaseDir: ws, Scope: contract.ScopeProject, Derived: true, InstructionsSkipped: "AGENTS.md"}
	manifests := map[string]contract.Manifest{projectionKey(sp): m}
	var lf provisioning.LockFile

	_, d, _, _ := workspaceProviderDiff(&clientconfig.Config{}, []syncProjection{sp}, manifests, nil, lf, t.TempDir())
	if len(d.Added) != 0 || len(d.Updated) != 0 || len(d.Removed) != 0 {
		t.Errorf("a deliberately unwritten projection is not drift: %+v", d)
	}

	// The same projection with the file untracked is written, so absent from
	// the lock it is pending: the filter is the skip, not the kind.
	sp.InstructionsSkipped = ""
	_, d, _, _ = workspaceProviderDiff(&clientconfig.Config{}, []syncProjection{sp}, manifests, nil, lf, t.TempDir())
	if len(d.Added) != 1 {
		t.Errorf("an instructions block that will be written is pending: %+v", d)
	}
}

// #1300: status names the file the sync registers a pending hook in with the
// resolution the sync uses: a derived Claude Code binding registers in
// .claude/settings.local.json, a bound or global one in .claude/settings.json.
func TestStatusNamesTheHookSettingsFileSyncUses(t *testing.T) {
	hook := contract.Artifact{Kind: "hook", Name: "guard", Source: "kb:kb-a", ContentHash: "h"}
	m := contract.Manifest{Artifacts: []contract.Artifact{hook}}
	derived := syncProjection{Provider: "claude", Workspace: "/ws", BaseDir: "/ws", Scope: contract.ScopeProject, Derived: true}
	derived.HookSettingsRel = derivedHookSettings("claude", derived.SkipKinds)
	plain := syncProjection{Provider: "claude", Workspace: "/ws2", BaseDir: "/ws2", Scope: contract.ScopeProject}

	for _, tc := range []struct {
		name string
		sp   syncProjection
		want string
	}{
		{"derived", derived, "in .claude/settings.local.json"},
		{"explicit", plain, "in .claude/settings.json"},
	} {
		arts := []statusArtifact{{Kind: "hook", Name: "guard", Source: "kb:kb-a"}}
		tagHookSettings(arts, []syncProjection{tc.sp}, map[string]contract.Manifest{projectionKey(tc.sp): m})
		out := withStdout(t, func() { printHookRegistrationHint("claude", arts[0], "new hook") })
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, out, tc.want)
		}
		// The line sync prints names the same file.
		synced, _ := hookRegistrationTargetScoped("claude", "guard", "", tc.sp.HookSettingsRel, contract.ScopeProject)
		// sync prints the OS path (backslashes on Windows), status the slash form.
		if !strings.Contains(out, filepath.ToSlash(synced)) {
			t.Errorf("%s: status %q and sync %q disagree", tc.name, out, synced)
		}
	}
}

// #1305: a server that answers /health but is still bootstrapping is
// reachable and not ready, with its own code: never "could not reach … check the URL".
func TestStatus_BootstrappingServerIsStartingNotUnreachable(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	if err := clientconfig.Save(home, &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}); err != nil {
		t.Fatalf("save config: %v", err)
	}
	oldVersion, oldHealth, oldService := version, statusHealthFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) {
		return nil, &client.RemoteError{State: client.RemoteUnavailable, Code: client.CodeStarting,
			Message: "server is bootstrapping its KBs, retry shortly"}
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() { version, statusHealthFn, statusServiceFn = oldVersion, oldHealth, oldService })

	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	s := snapshotForConfig(home, cfg, false)
	if !s.Reachable || s.Ready == nil || *s.Ready {
		t.Fatalf("reachable=%v ready=%v, want true/false", s.Reachable, s.Ready)
	}
	if s.Error == nil || s.Error.Code != "starting" || strings.Contains(s.Error.Message, "could not reach") {
		t.Fatalf("error = %+v", s.Error)
	}
	out := withStdout(t, func() {
		if code := cmdStatus(nil); code != 2 {
			t.Errorf("cmdStatus = %d, want 2", code)
		}
	})
	if !strings.Contains(out, "starting") || strings.Contains(out, "could not reach") {
		t.Errorf("table output = %q", out)
	}
}

// A bridge entry whose binary is gone is drift, though the manifest and the
// lockfile agree: the next client session would start without the MCP server.
func TestStatus_StaleBridgeEntryIsDrift(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	cfg := &clientconfig.Config{ServerName: "cartographer", ServerURL: "https://cartographer.example/mcp", ServerRoutedPath: "/mcp/routed", ServerMountMode: "routed", Agents: []string{"claude"}}
	if err := cfg.BindWorkspace("claude", t.TempDir(), []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	served := contract.Manifest{Revision: "rev1"}
	lock := provisioning.Lock{Provider: "claude", AppliedRevision: provisioning.FilterForProvider(served, configurator.ProviderClaudeCode).Revision}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": lock}}); err != nil {
		t.Fatalf("write lockfile: %v", err)
	}
	stubBridgeCommand(t)
	gone := filepath.Join(home, ".local", "bin", "cartographer")
	entry := `{"mcpServers":{"cartographer":{"type":"stdio","command":` + strconv.Quote(gone) + `,"args":["mcp","--provider","claude"]}}}`
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}

	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) {
		return &client.Health{Version: "v1.0.0", MountMode: "routed", RoutedPath: "/mcp/routed"}, nil
	}
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return uniformManifests(served, projectionProviders(ps)), nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	out := withStdout(t, func() {
		if code := cmdStatus(nil); code != 1 {
			t.Errorf("cmdStatus with a stale bridge entry = %d, want 1", code)
		}
	})
	for _, want := range []string{"diverged on disk (modified): mcp/cartographer", "does not exist", "/usr/local/bin/cartographer"} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want %q", out, want)
		}
	}

	current := strings.ReplaceAll(entry, strconv.Quote(gone), strconv.Quote("/usr/local/bin/cartographer"))
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(current), 0o600); err != nil {
		t.Fatal(err)
	}
	code := -1
	out = withStdout(t, func() { code = cmdStatus(nil) })
	if code != 0 {
		t.Errorf("cmdStatus with the current bridge command = %d, want 0: %s", code, out)
	}
}

// The MCP entry removed from the client's config is drift though the manifest
// and the lockfile agree (#2664): status names it, in text and JSON, and
// writes nothing.
func TestStatus_MissingMCPEntryIsDrift(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	cfg := &clientconfig.Config{ServerName: "cartographer", ServerURL: "https://cartographer.example/mcp", ServerRoutedPath: "/mcp/routed", ServerMountMode: "routed", Agents: []string{"claude"}}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	served := contract.Manifest{Revision: "rev1"}
	lock := provisioning.Lock{Provider: "claude", AppliedRevision: provisioning.FilterForProvider(served, configurator.ProviderClaudeCode).Revision}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": lock}}); err != nil {
		t.Fatalf("write lockfile: %v", err)
	}
	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) {
		return &client.Health{Version: "v1.0.0", MountMode: "routed", RoutedPath: "/mcp/routed"}, nil
	}
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return uniformManifests(served, projectionProviders(ps)), nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})

	path := filepath.Join(home, ".claude.json")
	present := `{"mcpServers":{"cartographer":{"type":"http","url":"https://cartographer.example/mcp/routed"}}}`
	if err := os.WriteFile(path, []byte(present), 0o600); err != nil {
		t.Fatal(err)
	}
	code := -1
	if out := withStdout(t, func() { code = cmdStatus(nil) }); code != 0 {
		t.Fatalf("cmdStatus with the entry present = %d, want 0: %s", code, out)
	}

	gone := `{"mcpServers":{"other":{"type":"http","url":"https://other.example/mcp"}}}`
	if err := os.WriteFile(path, []byte(gone), 0o600); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() { code = cmdStatus(nil) })
	if code != 1 {
		t.Errorf("cmdStatus with the entry missing = %d, want 1", code)
	}
	for _, want := range []string{"diverged on disk (missing): mcp/cartographer", "cartographer sync"} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want %q", out, want)
		}
	}
	js := withStdout(t, func() { code = cmdStatus([]string{"--output", "json"}) })
	if code != 1 || !strings.Contains(js, `"state":"drift"`) || !strings.Contains(js, `"kind":"mcp","name":"cartographer"`) || !strings.Contains(js, `"trust":"missing"`) {
		t.Errorf("json (code %d) = %s", code, js)
	}
	if got, _ := os.ReadFile(path); string(got) != gone {
		t.Errorf("status rewrote the client config: %s", got)
	}
}

// missingMCPStatus runs status for one provider with its client config file
// holding body (a nil body leaves the file absent) and returns the exit code,
// the text and the JSON. mutate edits the client config; routed is the
// server's routed path ("" is a per-KB server); kbs the mounted KBs.
func strPtr(s string) *string { return &s }

func missingMCPStatus(t *testing.T, provider, file string, body *string, routed string, kbs []string, mutate func(*clientconfig.Config, string)) (int, string, string) {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	cfg := &clientconfig.Config{ServerName: "cartographer", ServerURL: "https://cartographer.example/mcp", ServerRoutedPath: routed, Agents: []string{provider}}
	if routed != "" {
		cfg.ServerMountMode = "routed"
	}
	if mutate != nil {
		mutate(cfg, home)
	}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	served := contract.Manifest{Revision: "rev1"}
	lock := provisioning.Lock{Provider: provider, AppliedRevision: provisioning.FilterForProvider(served, configurator.Provider(provider)).Revision}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{provider: lock}}); err != nil {
		t.Fatalf("write lockfile: %v", err)
	}
	stubBridgeCommand(t)
	if body != nil {
		path := filepath.Join(home, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(*body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
	version = "v1.0.0"
	statusHealthFn = func(*clientconfig.Config) (*client.Health, error) {
		h := &client.Health{Version: "v1.0.0"}
		if routed != "" {
			h.MountMode, h.RoutedPath = "routed", routed
		}
		if kbs != nil {
			list := []client.HealthKB{}
			for _, k := range kbs {
				list = append(list, client.HealthKB{Name: k})
			}
			h.KBs = &list
		}
		return h, nil
	}
	statusManifestsFn = func(_ *clientconfig.Config, ps []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
		return uniformManifests(served, projectionProviders(ps)), nil, nil
	}
	statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
	t.Cleanup(func() {
		version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
	})
	var code int
	text := withStdout(t, func() { code = cmdStatus(nil) })
	js := withStdout(t, func() { cmdStatus([]string{"--output", "json"}) })
	return code, text, js
}

// Each exemption of snapshotMissingMCP leaves the client in sync (#2664), and
// the Codex TOML entry is judged like the JSON one.
func TestStatus_MissingMCPEntryExemptions(t *testing.T) {
	const noEntry = `{"mcpServers":{"other":{"type":"http","url":"https://other.example/mcp"}}}`
	const bridgeEntry = `{"mcpServers":{"cartographer":{"type":"stdio","command":"/usr/local/bin/cartographer","args":["mcp","--provider","claude"]}}}`
	jsonc := "// a comment\n" + noEntry
	tomlWith := "[mcp_servers.cartographer]\nurl = \"https://cartographer.example/mcp/routed\"\n"
	tomlWithout := "[mcp_servers.other]\nurl = \"https://other.example/mcp\"\n"
	cases := []struct {
		name, provider, file string
		body                 *string
		routed               string
		kbs                  []string
		mutate               func(*clientconfig.Config, string)
		missing              bool
	}{
		{"routed entry absent", "claude", ".claude.json", strPtr(noEntry), "/mcp/routed", nil, nil, true},
		{"config file absent", "claude", ".claude.json", nil, "/mcp/routed", nil, nil, true},
		{"per-KB server", "claude", ".claude.json", strPtr(noEntry), "", []string{"kb-a", "kb-b"}, nil, false},
		{"bound to no mounted KB", "claude", ".claude.json", strPtr(noEntry), "/mcp/routed", []string{"kb-a"}, func(c *clientconfig.Config, _ string) { _ = c.Bind("claude", "gone-kb") }, false},
		{"bound to a mounted KB", "claude", ".claude.json", strPtr(noEntry), "/mcp/routed", []string{"kb-a"}, func(c *clientconfig.Config, _ string) { _ = c.Bind("claude", "kb-a") }, true},
		{"bridge provider keeps its entry", "claude", ".claude.json", strPtr(noEntry), "/mcp/routed", []string{"kb-a"}, func(c *clientconfig.Config, _ string) { _ = c.BindWorkspace("claude", t.TempDir(), []string{"kb-a"}) }, true},
		{"bridge entry present", "claude", ".claude.json", strPtr(bridgeEntry), "/mcp/routed", []string{"kb-a"}, func(c *clientconfig.Config, _ string) { _ = c.BindWorkspace("claude", t.TempDir(), []string{"kb-a"}) }, false},
		{"unparsable file", "claude", ".claude.json", strPtr("{not json"), "/mcp/routed", nil, nil, false},
		{"JSONC file", "claude", ".claude.json", strPtr(jsonc), "/mcp/routed", nil, nil, false},
		{"codex table present", "codex", ".codex/config.toml", strPtr(tomlWith), "/mcp/routed", nil, nil, false},
		{"codex table absent", "codex", ".codex/config.toml", strPtr(tomlWithout), "/mcp/routed", nil, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, text, js := missingMCPStatus(t, tc.provider, tc.file, tc.body, tc.routed, tc.kbs, tc.mutate)
			if got := strings.Contains(text, "(missing): mcp/cartographer") && strings.Contains(js, `"trust":"missing"`); got != tc.missing {
				t.Errorf("missing = %v, want %v\n%s\n%s", got, tc.missing, text, js)
			}
		})
	}
}

func TestStatus_MissingMCPEntrySymlinkedFileIsSkipped(t *testing.T) {
	body := `{"mcpServers":{}}`
	_, text, _ := missingMCPStatus(t, "claude", "target.json", &body, "/mcp/routed", nil, func(_ *clientconfig.Config, home string) {
		// the link is made before the file exists, then the target is written by the helper
		if err := os.Symlink(filepath.Join(home, "target.json"), filepath.Join(home, ".claude.json")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	})
	if strings.Contains(text, "(missing)") {
		t.Errorf("a symlinked config was judged: %s", text)
	}
}

func TestStatus_MissingMCPEntryAbsentFileSaysSo(t *testing.T) {
	_, text, _ := missingMCPStatus(t, "claude", ".claude.json", nil, "/mcp/routed", nil, nil)
	if !strings.Contains(text, "the file does not exist") {
		t.Errorf("output = %s", text)
	}
}

// /health answers but the manifest pull then fails: the table said nothing at
// all and the JSON called it "could not reach". Each cause now has its own
// code, the message names the failure and the exit code stays 2.
func TestStatus_ManifestFailureAfterHealthyServer(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
	}{
		{"signature", fmt.Errorf("provisioning: verify skill/x: bad: %w", provisioning.ErrSignature), "signature_failed"},
		{"unauthorized", client.ErrUnauthorized, "unauthorized"},
		{"forbidden", &client.RemoteError{State: client.RemoteUnavailable, Code: client.CodeHTTPFailed, HTTPStatus: 403, Message: "x returned HTTP 403"}, "unauthorized"},
		{"server error", &client.RemoteError{State: client.RemoteUnavailable, Code: client.CodeHTTPFailed, HTTPStatus: 500, Message: "x returned HTTP 500", Cause: errors.New("boom")}, "pull_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			setHome(t, home)
			if err := clientconfig.Save(home, &clientconfig.Config{ServerURL: "http://127.0.0.1:39273/mcp", Agents: []string{"claude"}}); err != nil {
				t.Fatal(err)
			}
			oldVersion, oldHealth, oldManifest, oldService := version, statusHealthFn, statusManifestsFn, statusServiceFn
			version = "v1.0.0"
			statusHealthFn = func(*clientconfig.Config) (*client.Health, error) { return &client.Health{Version: "v1.0.0"}, nil }
			statusManifestsFn = func(*clientconfig.Config, []syncProjection) (map[string]contract.Manifest, map[string]contract.Relations, error) {
				return nil, nil, tc.err
			}
			statusServiceFn = func() (service.Status, error) { return service.Status{}, nil }
			t.Cleanup(func() {
				version, statusHealthFn, statusManifestsFn, statusServiceFn = oldVersion, oldHealth, oldManifest, oldService
			})

			var code int
			stderr := withStderr(t, func() { withStdout(t, func() { code = cmdStatus(nil) }) })
			if code != 2 {
				t.Errorf("exit = %d, want 2", code)
			}
			if !strings.Contains(stderr, "the server answered") {
				t.Errorf("table output says nothing about the failure; stderr = %q", stderr)
			}
			js := withStdout(t, func() { cmdStatus([]string{"--output", "json"}) })
			if !strings.Contains(js, `"code":"`+tc.wantCode+`"`) {
				t.Errorf("JSON error code: want %s in %s", tc.wantCode, js)
			}
		})
	}
}

// #1827: the hint of a pending OpenCode hook names the plugin path of the scope
// the sync writes it in.
func TestPrintHookRegistrationHint_OpenCodePluginScope(t *testing.T) {
	for _, tc := range []struct {
		project bool
		want    string
	}{
		{false, ".config/opencode/plugins/cartographer-guard.js"},
		{true, ".opencode/plugins/cartographer-guard.js"},
	} {
		a := statusArtifact{Kind: "hook", Name: "guard", ProjectScope: tc.project}
		out := withStdout(t, func() { printHookRegistrationHint("opencode", a, "new hook") })
		if !strings.Contains(out, tc.want) {
			t.Errorf("project=%v: %q, want %q", tc.project, out, tc.want)
		}
	}
}

// #1827: a hook a derived workspace projection receives is tagged project-scope;
// one only the global projection receives is not.
func TestTagProjectScope_DerivedProjection(t *testing.T) {
	m := contract.Manifest{Artifacts: []contract.Artifact{{Kind: "hook", Name: "guard"}}}
	derived := syncProjection{Provider: "opencode", Workspace: "/ws", BaseDir: "/ws", Scope: contract.ScopeProject, Derived: true}
	global := syncProjection{Provider: "opencode", BaseDir: "/home", Scope: contract.ScopeGlobal}
	arts := []statusArtifact{{Kind: "hook", Name: "guard"}}
	tagProjectScope(arts, []syncProjection{derived}, map[string]contract.Manifest{projectionKey(derived): m})
	if !arts[0].ProjectScope {
		t.Error("a derived projection's hook is not tagged project-scope")
	}
	arts = []statusArtifact{{Kind: "hook", Name: "guard"}}
	tagProjectScope(arts, []syncProjection{global}, map[string]contract.Manifest{projectionKey(global): m})
	if arts[0].ProjectScope {
		t.Error("a global projection's hook is tagged project-scope")
	}
}

func TestPrintHookRegistrationHint_AntigravityProjectScope(t *testing.T) {
	for _, tc := range []struct {
		project     bool
		managedPath string
		want        string
	}{
		{false, ".gemini/config/hooks/guard/hook.json", ".gemini/config/hooks.json"},
		{true, ".agents/hooks/guard/hook.json", ".agents/hooks.json"},
	} {
		a := statusArtifact{Kind: "hook", Name: "guard", ProjectScope: tc.project}
		out := withStdout(t, func() { printHookRegistrationHint("antigravity", a, "new hook") })
		if !strings.Contains(out, tc.want) {
			t.Errorf("project=%v: %q, want %q", tc.project, out, tc.want)
		}
		scope := contract.ScopeGlobal
		if tc.project {
			scope = contract.ScopeProject
		}
		synced, _ := hookRegistrationTargetScoped("antigravity", "guard", tc.managedPath, "", scope)
		if filepath.ToSlash(synced) != tc.want {
			t.Errorf("project=%v: hookRegistrationTarget(%q) = %q, want %q", tc.project, tc.managedPath, synced, tc.want)
		}
	}
}
