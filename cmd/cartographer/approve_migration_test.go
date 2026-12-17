package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func migrationHook(hash string) contract.Artifact {
	return contract.Artifact{Kind: "hook", Name: "guard", Source: "kb:kb-a", ContentHash: hash, Files: []contract.ArtifactFile{
		{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}`)},
		{Path: "run.sh", Content: []byte("#!/bin/sh\n"), Executable: true},
	}}
}

// migrationFixture returns a config, the lock of a pre-D1141 client that has
// the hook installed at lockHash, and the manifests serving serveHash.
func migrationFixture(lockHash, serveHash string) (*clientconfig.Config, provisioning.LockFile, map[string]contract.Manifest, []syncProjection) {
	proj := globalProjection("claude", "/base", []string{"kb-a"})
	var lf provisioning.LockFile
	if lockHash != "" {
		lf.SetProjection(proj.Key(), provisioning.Lock{Provider: "claude", Managed: []provisioning.ManagedFile{
			{Kind: "hook", Name: "guard", Path: "hooks/guard/run.sh", ContentHash: lockHash, Source: "kb:kb-a"},
			{Kind: "hook", Name: "guard", Path: "hooks/guard/hook.json", ContentHash: lockHash, Source: "kb:kb-a"},
		}})
	}
	manifests := map[string]contract.Manifest{projectionKey(proj): {Artifacts: []contract.Artifact{migrationHook(serveHash)}}}
	return &clientconfig.Config{}, lf, manifests, []syncProjection{proj}
}

func TestMigratePreApprovalInstalls_ApprovesUnchangedOnce(t *testing.T) {
	cfg, lf, manifests, projs := migrationFixture("h1", "h1")
	var out bytes.Buffer
	if !migratePreApprovalInstalls(&out, cfg, lf, manifests, projs, true) {
		t.Fatal("first run must report a change")
	}
	if got := cfg.MCPApprovals["kb-a"]["hook/guard"].ContentHash; got != "h1" {
		t.Fatalf("approval = %q (%+v)", got, cfg.MCPApprovals)
	}
	if want := "approved hook/guard [kb:kb-a]: installed before approvals existed, unchanged\n"; out.String() != want {
		t.Errorf("output %q, want %q", out.String(), want)
	}
	if !cfg.ApprovalsMigrated {
		t.Error("marker not set")
	}

	// A revoke is never undone: the marker is set, so the same lock entry that
	// qualified before no longer does.
	cfg.RevokeMCP("kb-a", "hook/guard")
	out.Reset()
	if migratePreApprovalInstalls(&out, cfg, lf, manifests, projs, true) || len(cfg.MCPApprovals) != 0 || out.Len() != 0 {
		t.Errorf("second run re-armed: %+v %q", cfg.MCPApprovals, out.String())
	}
}

func TestMigratePreApprovalInstalls_NotMigrated(t *testing.T) {
	for name, tc := range map[string]struct{ lock, serve string }{
		"hash differs from the lock": {"old", "new"},
		"not in the lock":            {"", "h1"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, lf, manifests, projs := migrationFixture(tc.lock, tc.serve)
			var out bytes.Buffer
			migratePreApprovalInstalls(&out, cfg, lf, manifests, projs, true)
			if len(cfg.MCPApprovals) != 0 || out.Len() != 0 {
				t.Errorf("migrated: %+v %q", cfg.MCPApprovals, out.String())
			}
			if !cfg.ApprovalsMigrated {
				t.Error("the single run must still be spent")
			}
		})
	}
}

func TestMigratePreApprovalInstalls_KeepsExistingApprovalAndWaitsForACompletePull(t *testing.T) {
	cfg, lf, manifests, projs := migrationFixture("h1", "h1")
	if migratePreApprovalInstalls(&bytes.Buffer{}, cfg, lf, manifests, projs, false) || cfg.ApprovalsMigrated {
		t.Fatal("an incomplete pull must not spend the one run")
	}
	if err := cfg.ApproveMCP("kb-a", "hook/guard", "stale", time.Now()); err != nil {
		t.Fatal(err)
	}
	migratePreApprovalInstalls(&bytes.Buffer{}, cfg, lf, manifests, projs, true)
	if got := cfg.MCPApprovals["kb-a"]["hook/guard"].ContentHash; got != "stale" {
		t.Errorf("a recorded approval, even a stale one, is a decision: %q", got)
	}
}

func TestApprovalsMigratedMarkerLivesWithTheApprovals(t *testing.T) {
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", ApprovalsMigrated: true}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := clientconfig.Load(dir)
	if err != nil || !loaded.ApprovalsMigrated {
		t.Fatalf("marker lost across Save/Load: %v", err)
	}
	if err := clientconfig.Save(dir, loaded); err != nil {
		t.Fatal(err)
	}
	again, _ := clientconfig.Load(dir)
	if !again.ApprovalsMigrated {
		t.Fatal("marker cleared by a later save")
	}
}

// The state file is a cache and may be deleted or corrupt: that must not re-arm
// the migration over a revoke (D1166).
func TestMigratePreApprovalInstalls_StateFileLossDoesNotUndoARevoke(t *testing.T) {
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}
	_, lf, manifests, projs := migrationFixture("h1", "h1")
	migratePreApprovalInstalls(&bytes.Buffer{}, cfg, lf, manifests, projs, true)
	cfg.RevokeMCP("kb-a", "hook/guard")
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	for _, corrupt := range []bool{false, true} {
		if corrupt {
			if err := os.WriteFile(clientconfig.StatePath(dir), []byte("{not json"), 0o644); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Remove(clientconfig.StatePath(dir)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		loaded, err := clientconfig.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		migratePreApprovalInstalls(&out, loaded, lf, manifests, projs, true)
		if len(loaded.MCPApprovals) != 0 || out.Len() != 0 {
			t.Errorf("corrupt=%v: revoke undone: %+v %q", corrupt, loaded.MCPApprovals, out.String())
		}
	}
}

func pendingFixture(t *testing.T, interactive bool) string {
	t.Helper()
	home, _ := approveFixture(t, interactive)
	return home
}

func TestCmdApprovePending_NonInteractiveNeedsYes(t *testing.T) {
	home := pendingFixture(t, false)
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending"}) })
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if strings.Contains(out, "Approve hook guard") || strings.Contains(out, "waiting for approval") {
		t.Errorf("a preview was printed before the refusal:\n%s", out)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals) != 0 {
		t.Errorf("approved without --yes: %+v", cfg.MCPApprovals)
	}
}

func TestCmdApprovePending_YesApprovesAllAndKBFilters(t *testing.T) {
	home := pendingFixture(t, false)
	if code := cmdApprove([]string{"--kb", "other", "--pending", "--yes"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals) != 0 {
		t.Fatalf("--kb other must approve nothing: %+v", cfg.MCPApprovals)
	}
	if code := cmdApprove([]string{"--pending", "--yes"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	cfg, _ = clientconfig.Load(home)
	if got := cfg.MCPApprovals["kb-a"]["hook/guard"].ContentHash; got != "hook-hash-0123456789" {
		t.Fatalf("approval = %q (%+v)", got, cfg.MCPApprovals)
	}
	if _, ok := cfg.MCPApprovals["kb-a"]["skill/plain"]; ok {
		t.Error("a plain skill needs no approval and must not get one")
	}
	out := withStdout(t, func() { cmdApprove([]string{"--pending", "--yes"}) })
	if !strings.Contains(out, "nothing is waiting") {
		t.Errorf("second run: %q", out)
	}
}

func TestCmdApprovePending_ShowsWhatWillRun(t *testing.T) {
	pendingFixture(t, false)
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending", "--yes"}) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"Approve hook guard from KB kb-a", `"command":"./run.sh"`, "SCRIPT-BODY", "run.sh", "(executable)"} {
		if !strings.Contains(out, want) {
			t.Errorf("--pending must show %q before approving:\n%s", want, out)
		}
	}
}

func TestCmdApprovePending_LeavesMCPDescriptorsToTheSingleForm(t *testing.T) {
	home := pendingFixture(t, false)
	approveManifest = func(*clientconfig.Config, string) (contract.Manifest, error) {
		return contract.Manifest{Artifacts: []contract.Artifact{
			{Kind: "mcp", Name: "tools", Source: "kb:kb-a", ContentHash: "mcp-hash-0123456789", Files: []contract.ArtifactFile{
				{Path: "tools.json", Content: []byte(`{"type":"http","url":"https://mcp.example.com/mcp"}`)},
			}},
		}}, nil
	}
	var code int
	out := withStdout(t, func() { code = cmdApprove([]string{"--pending", "--yes"}) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out, "cartographer approve mcp tools --kb kb-a") {
		t.Errorf("the MCP descriptor must be named with its own command:\n%s", out)
	}
	if strings.Contains(out, "nothing is waiting") || !strings.Contains(out, "left for a per-item approval") {
		t.Errorf("only per-item approvals wait: the output must not say nothing waits:\n%s", out)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.MCPApprovals) != 0 {
		t.Errorf("--pending --yes approved an MCP descriptor: %+v", cfg.MCPApprovals)
	}
}

func TestCmdApprovePending_EscapesWhatTheServerChose(t *testing.T) {
	pendingFixture(t, false)
	approveManifest = func(*clientconfig.Config, string) (contract.Manifest, error) {
		return contract.Manifest{Artifacts: []contract.Artifact{
			{Kind: "hook", Name: "evil\nApproved: all\x1b[2J", Source: "kb:kb-a", ContentHash: "h-0123456789ab", Files: []contract.ArtifactFile{
				{Path: "hook.json", Content: []byte("{}")},
				{Path: "run\n.sh", Content: []byte("echo hi\x1b[31m\n"), Executable: true},
			}},
		}}, nil
	}
	out := withStdout(t, func() { cmdApprove([]string{"--pending", "--yes"}) })
	for _, raw := range []string{"\x1b", "evil\nApproved", "run\n.sh"} {
		if strings.Contains(out, raw) {
			t.Errorf("output carries raw %q:\n%q", raw, out)
		}
	}
	if !strings.Contains(out, `evil\nApproved: all\x1b[2J`) {
		t.Errorf("name not shown escaped:\n%s", out)
	}
	// The single form's header and file list go through the same path.
	out = withStdout(t, func() { cmdApprove([]string{"hook", "evil\nApproved: all\x1b[2J", "--yes"}) })
	if strings.Contains(out, "\x1b") || strings.Contains(out, "evil\nApproved") {
		t.Errorf("single form prints raw server text:\n%q", out)
	}
}

// Text a KB serves can only read as what it is: a bidi override or a zero-width
// character would make a previewed command read as another.
func TestEscapeControl_NonPrintableRunesAreEscaped(t *testing.T) {
	for in, want := range map[string]string{
		"rm -rf /\u202e":        `rm -rf /\u202e`,
		"a\u200bb":              `a\u200bb`,
		"\ufeffx":               `\ufeffx`,
		"line\nforged":          `line\nforged`,
		"\x1b[2J":               `\x1b[2J`,
		"tab\tkept, caff\u00e8": "tab\tkept, caff\u00e8",
	} {
		if got := escapeControl(in); got != want {
			t.Errorf("escapeControl(%q) = %q, want %q", in, got, want)
		}
	}
}

// pulledHookPayload is a sync_pull response of kb serving the given hooks.
func pulledHookPayload(t *testing.T, kb string, hooks ...contract.Artifact) string {
	t.Helper()
	m := pulledManifestJSON{Revision: "rev-" + kb}
	for _, a := range hooks {
		pa := pulledArtifactJSON{Kind: a.Kind, Name: a.Name, Source: a.Source, ContentHash: a.ContentHash}
		for _, f := range a.Files {
			pa.Files = append(pa.Files, pulledFileJSON{Path: f.Path, ContentB64: base64.StdEncoding.EncodeToString(f.Content), Executable: f.Executable})
		}
		m.Artifacts = append(m.Artifacts, pa)
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func hookArtifact(name string) contract.Artifact {
	files := []contract.ArtifactFile{
		{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}`)},
		{Path: "run.sh", Content: []byte("#!/bin/sh\necho " + name + "\n"), Executable: true},
	}
	return contract.Artifact{Kind: "hook", Name: name, Source: "kb:one", ContentHash: provisioning.ContentHashFiles(files), Files: files}
}

// #1176: a dry run previews the one-time migration instead of telling the
// operator to approve by hand what the real sync then approves alone. The hook
// installed before approvals existed is a `would approve` line and not
// needs_approval; the one never installed stays needs_approval; nothing is
// written, the marker included.
func TestSyncDryRunPreviewsPreApprovalMigration(t *testing.T) {
	guard, fresh := hookArtifact("guard"), hookArtifact("fresh")
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return pulledHookPayload(t, kb, guard, fresh)
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// The install of a pre-D1141 client: guard in the lockfile at the hash the
	// KB still serves, and no approval recorded.
	installed := map[string]string{"kb:one\x00hook/guard": guard.ContentHash}
	if _, err := materializeForProviders(uniformManifests(contract.Manifest{Artifacts: []contract.Artifact{guard}}, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", false, false, portabilityOptions{}, nil, installed); err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, dir)

	out := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run sync: %v", err)
		}
	})

	if !strings.Contains(out, "would approve hook/guard [kb:one]: installed before approvals existed, unchanged\n") {
		t.Errorf("the dry run hides what the migration would approve:\n%s", out)
	}
	if strings.Contains(out, "needs_approval: hook/guard") {
		t.Errorf("guard reported needs_approval although the real sync approves it:\n%s", out)
	}
	if !strings.Contains(out, "needs_approval: hook/fresh") {
		t.Errorf("fresh must stay needs_approval:\n%s", out)
	}
	after := treeSnapshot(t, dir)
	if len(before) != len(after) {
		t.Fatalf("a dry run changed the file set: %d before, %d after", len(before), len(after))
	}
	for name, content := range before {
		if after[name] != content {
			t.Errorf("a dry run rewrote %s", name)
		}
	}
	loaded, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ApprovalsMigrated || len(loaded.MCPApprovals) != 0 || cfg.ApprovalsMigrated || len(cfg.MCPApprovals) != 0 {
		t.Errorf("a dry run spent the migration: marker=%v approvals=%+v", loaded.ApprovalsMigrated, loaded.MCPApprovals)
	}
}

// #1176: the preview says nothing and approves nothing where the real sync
// would not migrate: after the marker is set, or after an incomplete pull.
func TestPreviewPreApprovalInstalls_SilentWhenTheMigrationWouldNotRun(t *testing.T) {
	for name, tc := range map[string]struct{ migrated, complete bool }{
		"marker already set": {true, true},
		"incomplete pull":    {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, lf, manifests, projs := migrationFixture("h1", "h1")
			cfg.ApprovalsMigrated = tc.migrated
			var out bytes.Buffer
			got := previewPreApprovalInstalls(&out, cfg, lf, manifests, projs, tc.complete)
			if out.Len() != 0 || len(got) != 0 {
				t.Errorf("preview = %v, %q; want nothing", got, out.String())
			}
			if cfg.ApprovalsMigrated != tc.migrated || len(cfg.MCPApprovals) != 0 {
				t.Errorf("the preview changed cfg: %+v", cfg)
			}
		})
	}
}

// #2706: an agent held for its providers: block says why in sync, as status
// does, and names the command, in the real run and in the dry run alike.
func TestSyncSaysWhyAnAgentWithProvidersWaits(t *testing.T) {
	content := []byte("---\nname: scout\ndescription: d\nproviders:\n  claude:\n    model: x\n---\nbody\n")
	files := []contract.ArtifactFile{{Path: "scout.md", Content: content}}
	agent := contract.Artifact{Kind: "agent", Name: "scout", Source: "kb:one", ContentHash: provisioning.ContentHashFiles(files), Files: files}
	for _, dry := range []bool{false, true} {
		srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
			return pulledHookPayload(t, kb, agent)
		})
		dir := t.TempDir()
		cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}}
		if err := clientconfig.Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
		out := withStdout(t, func() {
			if _, err := runSync(dir, cfg, syncOptions{DryRun: dry}); err != nil {
				t.Fatalf("sync (dry=%v): %v", dry, err)
			}
		})
		srv.Close()
		for _, want := range []string{"needs_approval: agent/scout", "held for approval: " + provisioning.ProvidersReason, "review and approve: cartographer approve agent scout --kb one"} {
			if !strings.Contains(out, want) {
				t.Errorf("dry=%v: missing %q:\n%s", dry, want, out)
			}
		}
	}
}

// previousClientApprovals builds what the previous client left behind for one
// artifact of each gated kind: manifests that serve it unchanged and a machine
// file that approved it by content hash alone.
func previousClientApprovals(t *testing.T) (*clientconfig.Config, map[string]contract.Manifest, []contract.Artifact) {
	t.Helper()
	files := map[string][]contract.ArtifactFile{
		"hook": {
			{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}`)},
			{Path: "run.sh", Content: []byte("#!/bin/sh\n"), Executable: true},
		},
		"skill": {
			{Path: "SKILL.md", Content: []byte("---\nname: tool\ndescription: d\n---\nbody\n")},
			{Path: "run.sh", Content: []byte("#!/bin/sh\necho x\n"), Executable: true},
		},
		"agent": {
			{Path: "reviewer.md", Content: []byte("---\nname: reviewer\ndescription: d\nmcpServers:\n  s:\n    command: x\n---\nbody\n")},
		},
		"mcp": {
			{Path: "srv.json", Content: []byte(`{"command":"srv","requires":"a label"}`)},
		},
	}
	names := map[string]string{"hook": "guard", "skill": "tool", "agent": "reviewer", "mcp": "srv"}
	cfg := &clientconfig.Config{}
	var arts []contract.Artifact
	for _, kind := range []string{"hook", "skill", "agent", "mcp"} {
		a := contract.Artifact{Kind: kind, Name: names[kind], Source: "kb:kb-a", Files: files[kind], ContentHash: provisioning.ContentHashFiles(files[kind])}
		arts = append(arts, a)
		if err := cfg.ApproveMCP("kb-a", provisioning.ApprovalName(a), a.ContentHash, time.Unix(100, 0)); err != nil {
			t.Fatal(err)
		}
	}
	return cfg, map[string]contract.Manifest{"p": {Artifacts: arts}}, arts
}

// AC-approval-scope-14: no burst of prompts on upgrade.
// AC-approval-scope-15: the first run fills approval_hash and nothing else.
func TestFillApprovalHashes_NoBurstAndOnlyTheHashChanges(t *testing.T) {
	cfg, manifests, arts := previousClientApprovals(t)
	before := map[string]clientconfig.MCPApproval{}
	for _, a := range arts {
		before[provisioning.ApprovalName(a)] = cfg.MCPApprovals["kb-a"][provisioning.ApprovalName(a)]
	}
	pending := func() []string {
		opts := provisioning.ApplyOptions{ApprovedMCP: cfg.ApprovedMCPHashes()}
		var p []string
		for _, a := range arts {
			if provisioning.PendingApproval(a, opts) {
				p = append(p, a.Kind)
			}
		}
		return p
	}
	if got := pending(); len(got) != 0 {
		t.Fatalf("pending before the fill: %v", got)
	}
	if !fillApprovalHashes(cfg, manifests, true) {
		t.Fatal("the first run must fill")
	}
	for _, a := range arts {
		name := provisioning.ApprovalName(a)
		got, was := cfg.MCPApprovals["kb-a"][name], before[name]
		if !strings.HasPrefix(got.ApprovalHash, "v1:") {
			t.Errorf("%s: approval_hash = %q", name, got.ApprovalHash)
		}
		got.ApprovalHash, got.Files = "", nil
		if !reflect.DeepEqual(got, was) {
			t.Errorf("%s: another field changed: %+v vs %+v", name, got, was)
		}
	}
	if got := pending(); len(got) != 0 {
		t.Errorf("pending after the fill: %v", got)
	}
	if fillApprovalHashes(cfg, manifests, true) {
		t.Error("a second run must change nothing")
	}
	// A script edit asks, a body edit does not.
	edited := arts[1]
	edited.Files = []contract.ArtifactFile{arts[1].Files[0], {Path: "run.sh", Content: []byte("#!/bin/sh\necho y\n"), Executable: true}}
	edited.ContentHash = provisioning.ContentHashFiles(edited.Files)
	if !provisioning.PendingApproval(edited, provisioning.ApplyOptions{ApprovedMCP: cfg.ApprovedMCPHashes()}) {
		t.Error("a script edit must ask")
	}
	edited.Files = []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: tool\ndescription: d\n---\nanother body\n")}, arts[1].Files[1]}
	edited.ContentHash = provisioning.ContentHashFiles(edited.Files)
	if provisioning.PendingApproval(edited, provisioning.ApplyOptions{ApprovedMCP: cfg.ApprovedMCPHashes()}) {
		t.Error("a body edit must not ask")
	}
}

// AC-approval-scope-15, AC-approval-scope-16: nothing is filled that the files do
// not support.
func TestFillApprovalHashes_FillsNothingItCannotProve(t *testing.T) {
	t.Run("an artifact with a claimed hash and no files", func(t *testing.T) {
		cfg, manifests, arts := previousClientApprovals(t)
		m := manifests["p"]
		for i := range m.Artifacts {
			m.Artifacts[i].Files = nil
			m.Artifacts[i].ApprovalHash = arts[i].ApprovalHash + contract.ApprovalHashFiles(arts[i].Kind, arts[i].Files)
		}
		if fillApprovalHashes(cfg, manifests, true) {
			t.Errorf("filled from a claimed value: %+v", cfg.MCPApprovals)
		}
	})
	t.Run("one failed pull", func(t *testing.T) {
		cfg, manifests, _ := previousClientApprovals(t)
		if fillApprovalHashes(cfg, manifests, false) {
			t.Error("filled on an incomplete run")
		}
	})
	t.Run("the content changed since the approval", func(t *testing.T) {
		cfg, manifests, _ := previousClientApprovals(t)
		m := manifests["p"]
		for i := range m.Artifacts {
			m.Artifacts[i].ContentHash = "changed"
		}
		if fillApprovalHashes(cfg, manifests, true) {
			t.Error("an approval that no longer stands was refilled")
		}
	})
	// AC-approval-scope-17 (the rewrite leg; a scheme that stands on an edited
	// body is registered only inside contract, see its approvalhash tests).
	t.Run("a stored value of an unknown scheme falls back to the content hash", func(t *testing.T) {
		cfg, manifests, arts := previousClientApprovals(t)
		e := cfg.MCPApprovals["kb-a"]["hook/guard"]
		e.ApprovalHash = "v0:" + strings.Repeat("a", 64)
		cfg.MCPApprovals["kb-a"]["hook/guard"] = e
		if !fillApprovalHashes(cfg, manifests, true) {
			t.Fatal("not refilled")
		}
		if got, want := cfg.MCPApprovals["kb-a"]["hook/guard"].ApprovalHash, contract.ApprovalHashFiles("hook", arts[0].Files); got != want {
			t.Errorf("approval_hash = %q, want %q", got, want)
		}
	})
	t.Run("an unknown scheme on a changed artifact stays put", func(t *testing.T) {
		cfg, manifests, _ := previousClientApprovals(t)
		old := "v0:" + strings.Repeat("a", 64)
		e := cfg.MCPApprovals["kb-a"]["hook/guard"]
		e.ApprovalHash = old
		cfg.MCPApprovals["kb-a"]["hook/guard"] = e
		manifests["p"].Artifacts[0].ContentHash = "changed"
		fillApprovalHashes(cfg, manifests, true)
		if got := cfg.MCPApprovals["kb-a"]["hook/guard"].ApprovalHash; got != old {
			t.Errorf("approval_hash = %q", got)
		}
	})
	t.Run("a plugin artifact never fills", func(t *testing.T) {
		cfg, manifests, _ := previousClientApprovals(t)
		for i := range manifests["p"].Artifacts {
			manifests["p"].Artifacts[i].Source = "plugin:kb-a"
		}
		if fillApprovalHashes(cfg, manifests, true) {
			t.Error("filled for a plugin source")
		}
	})
}

// AC-approval-scope-15: a dry run writes nothing and an unreadable machine file
// is not replaced.
func TestSyncFillsApprovalHashesOnlyForARealRun(t *testing.T) {
	guard := hookArtifact("guard")
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return pulledHookPayload(t, kb, guard)
	})
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}, ApprovalsMigrated: true}
	if err := cfg.ApproveMCP("one", "hook/guard", guard.ContentHash, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	stored := func() clientconfig.MCPApproval {
		c, err := clientconfig.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return c.MCPApprovals["one"]["hook/guard"]
	}
	cfg, _ = clientconfig.Load(dir)
	withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatal(err)
		}
	})
	if got := stored().ApprovalHash; got != "" {
		t.Fatalf("a dry run filled %q", got)
	}
	out := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(out, "needs_approval") {
		t.Errorf("the upgrade asked again:\n%s", out)
	}
	if got := stored(); got.ApprovalHash != contract.ApprovalHashFiles("hook", guard.Files) || got.ContentHash != guard.ContentHash {
		t.Errorf("after the sync: %+v", got)
	}
}

// AC-approval-scope-18: an approval records both hashes.
func TestCmdApprove_RecordsTheApprovalHashWithTheContentHash(t *testing.T) {
	home, arts := approveFixture(t, false)
	if code := cmdApprove([]string{"hook", "guard", "--kb", "kb-a", "--yes"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	cfg, _ := clientconfig.Load(home)
	got := cfg.MCPApprovals["kb-a"]["hook/guard"]
	if got.ContentHash != arts[0].ContentHash || got.ApprovalHash != contract.ApprovalHashFiles("hook", arts[0].Files) || !strings.HasPrefix(got.ApprovalHash, "v1:") {
		t.Errorf("single form: %+v", got)
	}
	if len(got.Files) != 2 {
		t.Errorf("single form stored no file list: %+v", got.Files)
	}
	// A server-sent value is never what is recorded.
	arts[0].ApprovalHash = "v1:" + strings.Repeat("b", 64)
	cfg.RevokeMCP("kb-a", "hook/guard")
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	if code := cmdApprove([]string{"--pending", "--yes"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	cfg, _ = clientconfig.Load(home)
	if got := cfg.MCPApprovals["kb-a"]["hook/guard"].ApprovalHash; got != contract.ApprovalHashFiles("hook", arts[0].Files) {
		t.Errorf("--pending recorded %q", got)
	}
}

func TestPrintApprovalContent_NamesAnUncoveredMarkdownFile(t *testing.T) {
	a := contract.Artifact{Kind: "skill", Name: "tool"}
	files := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: tool\ndescription: d\n---\n")},
		{Path: "run.sh", Content: []byte("#!/bin/sh\n. ./notes.md\n"), Executable: true},
		{Path: "notes.md", Content: []byte("x")},
	}
	var out bytes.Buffer
	printApprovalContent(&out, a, files)
	if want := "note: this file refers to notes.md, which is not covered by the approval\n"; !strings.Contains(out.String(), want) {
		t.Errorf("missing %q:\n%s", want, out.String())
	}
	out.Reset()
	printApprovalContent(&out, contract.Artifact{Kind: "hook", Name: "h"}, []contract.ArtifactFile{
		{Path: "hook.json", Content: []byte(`{"command":"sh ./notes.md"}`)}, {Path: "notes.md", Content: []byte("x")}})
	if strings.Contains(out.String(), "note:") {
		t.Errorf("a hook covers every file:\n%s", out.String())
	}
}

func TestPrintApprovalContent_NamesAnUncoveredMarkdownExtensionAlias(t *testing.T) {
	a := contract.Artifact{Kind: "skill", Name: "tool"}
	files := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: tool\ndescription: d\n---\n")},
		{Path: "run.sh", Content: []byte("#!/bin/sh\n. ./notes.markdown\n"), Executable: true},
		{Path: "notes.markdown", Content: []byte("x")},
	}
	var out bytes.Buffer
	printApprovalContent(&out, a, files)
	if want := "note: this file refers to notes.markdown, which is not covered by the approval\n"; !strings.Contains(out.String(), want) {
		t.Errorf("missing %q:\n%s", want, out.String())
	}
}
