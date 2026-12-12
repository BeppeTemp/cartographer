package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func TestStatusJSONSchemaAndStates(t *testing.T) {
	ready := true
	cases := []statusSnapshot{
		{Schema: statusSchema, State: "in_sync", Reachable: true, Ready: &ready, Providers: []providerStatus{{Name: "claude", Connected: true, State: "in_sync"}}},
		{Schema: statusSchema, State: "not_configured", Providers: []providerStatus{}},
		{Schema: statusSchema, State: "unavailable", Error: &statusError{Code: "unreachable", Cause: "dial"}, Providers: []providerStatus{{Name: "codex", Connected: true, State: "unknown"}}},
		{Schema: statusSchema, State: "drift", Providers: []providerStatus{{Name: "claude", Connected: true, State: "drift", Added: []statusArtifact{{Kind: "hook", Name: "x"}}}}},
		{Schema: statusSchema, State: "version_skew", Server: "v1", Client: "v2"},
		{Schema: statusSchema, State: "stopped", Service: &serviceSnapshot{Installed: true}},
	}
	for _, s := range cases {
		out := withStdout(t, func() { renderStatus("json", s, 0) })
		var got statusSnapshot
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("JSON contaminated: %v: %q", err, out)
		}
		if got.Schema != statusSchema {
			t.Fatalf("schema=%q", got.Schema)
		}
	}
}

func TestClassifyNetworkErrorAndOutputValidation(t *testing.T) {
	if got := classifyNetworkError("http://127.0.0.1:39273/mcp", errors.New("boom")); !strings.Contains(got.Message, "service status") {
		t.Fatalf("loopback hint: %+v", got)
	}
	if got := classifyNetworkError("https://x/mcp", client.ErrUnauthorized); got.Code != "unauthorized" {
		t.Fatalf("auth code: %+v", got)
	}
	for _, args := range [][]string{{"--output", "yaml"}, {"--output=yaml"}} {
		if _, _, err := outputFlag(args); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	if code := cmdAgents([]string{"--output", "yaml"}); code != 2 {
		t.Fatalf("agents exit=%d", code)
	}
	if code := cmdServiceStatus([]string{"--output", "yaml"}); code != 2 {
		t.Fatalf("service exit=%d", code)
	}
}

func TestStatusTableRetainsDriftDetails(t *testing.T) {
	s := statusSnapshot{Schema: statusSchema, Reachable: true, Client: "v1", Server: "v1", ServerURL: "http://x/mcp", State: "drift", Providers: []providerStatus{{Name: "claude", Connected: true, State: "drift", Revision: "new", LockRevision: "old", Kinds: "skill 0/1", Added: []statusArtifact{{Kind: "hook", Name: "h", Source: "kb:x", Signed: false}}, Updated: []statusArtifact{{Kind: "skill", Name: "s", Source: "kb:x", Signed: true}}, Removed: []statusArtifact{{Kind: "agent", Name: "a", Path: "a.json"}}}}}
	out := withStdout(t, func() { renderStatus("table", s, 1) })
	for _, want := range []string{"drift (manifest new, lock old)", "skill 0/1", "pending approval hook/h [kb:x] (providers: claude): not approved yet", "approve: cartographer approve hook h --kb x", "1 approval(s) pending, see above", "~ skill/s [kb:x] trust=verified", "- agent/a (a.json)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
}

// The drift header says what the state is when the revisions say nothing: an
// unreadable workspace has none, and a pending approval leaves both equal (#2199).
func TestStatusDriftHeaderSaysWhatTheStateIs(t *testing.T) {
	cases := []struct {
		name string
		p    providerStatus
		want string
	}{
		{"unreadable workspace", providerStatus{Problem: "workspace /w: unreadable"}, "drift (sync cannot project this provider)"},
		{"approval pending", providerStatus{Revision: "r1", LockRevision: "r1", Added: []statusArtifact{{Kind: "agent", Name: "a", Source: "kb:x"}}}, "drift (revision r1 unchanged: approval pending)"},
		{"diverged", providerStatus{Revision: "r1", LockRevision: "r1", Diverged: []statusArtifact{{Kind: "skill", Name: "s"}}}, "drift (revision r1 unchanged: diverged on disk)"},
	}
	for _, c := range cases {
		c.p.Name, c.p.Connected, c.p.State = "claude", true, "drift"
		s := statusSnapshot{Schema: statusSchema, Reachable: true, Client: "v1", Server: "v1", ServerURL: "http://x/mcp", State: "drift", Providers: []providerStatus{c.p}}
		out := withStdout(t, func() { renderStatus("table", s, 1) })
		if !strings.Contains(out, c.want) || strings.Contains(out, "manifest , lock") {
			t.Errorf("%s: output %q lacks %q", c.name, out, c.want)
		}
	}
}

func TestSnapshotArtifactsMCPApprovalStates(t *testing.T) {
	cfg := clientconfig.Default()
	if err := cfg.ApproveMCP("kb", "approved", "same", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := cfg.ApproveMCP("kb", "stale", "old", time.Now()); err != nil {
		t.Fatal(err)
	}
	arts := snapshotArtifacts([]contract.Artifact{{Kind: "mcp", Name: "approved", Source: "kb:kb", ContentHash: "same"}, {Kind: "mcp", Name: "stale", Source: "kb:kb", ContentHash: "new"}, {Kind: "mcp", Name: "pending", Source: "kb:kb", ContentHash: "x"}, {Kind: "mcp", Name: "signed", Source: "kb:kb", ContentHash: "x", Signed: true}}, cfg)
	// A signed descriptor still needs approval (D906): a signature is not consent.
	want := []string{"approved", "approval_stale", "needs_approval", "needs_approval"}
	for i := range want {
		if arts[i].Trust != want[i] {
			t.Errorf("%s trust=%q want %q", arts[i].Name, arts[i].Trust, want[i])
		}
	}
}

func TestSnapshotArtifactsBuiltIn(t *testing.T) {
	cfg := clientconfig.Default()
	arts := snapshotArtifacts([]contract.Artifact{{Kind: "hook", Name: "bootstrap", Source: "kb:kb", BuiltIn: true}}, cfg)
	if got := arts[0].Trust; got != "built_in" {
		t.Errorf("trust=%q want built_in", got)
	}
}

// D267: a hook whose registered command cannot run says why, in the table and
// in the JSON, because "unrunnable" alone leaves the operator guessing.
func TestStatusReportsAnUnrunnableHookCommand(t *testing.T) {
	diverged := snapshotDiverged([]provisioning.DriftFinding{{
		Kind: "hook", Name: "cartographer-bootstrap", Path: ".claude/hooks/cartographer-bootstrap",
		Reason: provisioning.DriftUnrunnable, Detail: "command C:\\x\\bootstrap.cmd has backslashes, which the shell running it removes",
	}})
	if len(diverged) != 1 || diverged[0].Detail == "" {
		t.Fatalf("diverged = %+v, want the finding with its detail", diverged)
	}
	s := statusSnapshot{Schema: statusSchema, Reachable: true, State: "drift", Providers: []providerStatus{{Name: "claude", Connected: true, State: "drift", Diverged: diverged}}}
	out := withStdout(t, func() { renderStatus("table", s, 1) })
	for _, want := range []string{"diverged on disk (unrunnable): hook/cartographer-bootstrap", "has backslashes"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
}

// The registration hint is the provider's own (#1012): never another client's
// file, and never an instruction to register by hand.
func TestStatusHookHintIsPerProvider(t *testing.T) {
	for _, tc := range []struct {
		provider, want string
	}{
		{"claude", ".claude/settings.json"},
		{"codex", ".codex/hooks.json"},
		{"opencode", "plugins/cartographer-h.js"},
		{"kiro", ".kiro/hooks/cartographer.json"},
		{"copilot", "cartographer-h.json"},
	} {
		s := statusSnapshot{Schema: statusSchema, Reachable: true, Client: "v1", Server: "v1", ServerURL: "http://x/mcp", State: "drift", Providers: []providerStatus{{Name: tc.provider, Connected: true, State: "drift", Revision: "n", LockRevision: "o", Added: []statusArtifact{{Kind: "hook", Name: "h", Source: "kb:x", Trust: "approved"}}, Updated: []statusArtifact{{Kind: "hook", Name: "h", Source: "kb:x", Trust: "approved"}}}}}
		out := withStdout(t, func() { renderStatus("table", s, 1) })
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: missing %q in %s", tc.provider, tc.want, out)
		}
		if strings.Contains(out, "manually") || (tc.provider != "claude" && strings.Contains(out, "settings.json")) {
			t.Errorf("%s: hint is Claude-specific or manual: %s", tc.provider, out)
		}
	}
}

// A skill derived from a gated agent is approved as the agent, against the
// agent's hash: Apply installs it on that approval, so status must not call it
// stale.
func TestSnapshotArtifactsDerivedSkillUsesAgentApproval(t *testing.T) {
	agent := contract.Artifact{Kind: "agent", Name: "gated", Source: "kb:kb", ContentHash: "agent-hash",
		Files: []contract.ArtifactFile{{Path: "gated.md", Content: []byte("---\nname: gated\ndescription: d\nhooks:\n  Stop: []\n---\nb\n")}}}
	pm, _ := provisioning.ProjectManifest(contract.Manifest{Artifacts: []contract.Artifact{agent}}, configurator.ProviderCrush, contract.ScopeGlobal, contract.ProjectOptions{})
	if len(pm.Artifacts) != 1 || pm.Artifacts[0].Kind != "skill" {
		t.Fatalf("setup: %v", pm.Artifacts)
	}
	cfg := &clientconfig.Config{}
	if err := cfg.ApproveMCP("kb", "agent/gated", "agent-hash", time.Now()); err != nil {
		t.Fatal(err)
	}
	got := snapshotArtifacts(pm.Artifacts, cfg)
	if got[0].Trust != "approved" || got[0].Kind != "skill" {
		t.Errorf("derived skill: trust %q kind %q, want approved skill", got[0].Trust, got[0].Kind)
	}
}

func TestFormatKindStatus(t *testing.T) {
	m := contract.Manifest{
		Revision: "rev1",
		Artifacts: []contract.Artifact{
			{Kind: "skill", Name: "s1", ContentHash: "h1"},
			{Kind: "skill", Name: "s2", ContentHash: "h2"},
			{Kind: "agent", Name: "a1", ContentHash: "h3"},
			{Kind: "agent", Name: "a2", ContentHash: "h4"},
			{Kind: "hook", Name: "hk1", ContentHash: "h5"},
		},
	}
	lock := provisioning.Lock{
		Managed: []provisioning.ManagedFile{
			{Kind: "skill", Name: "s1", Path: "x", ContentHash: "h1"},
			{Kind: "agent", Name: "a1", Path: "y", ContentHash: "h3"},
			{Kind: "agent", Name: "a2", Path: "z", ContentHash: "h4"},
		},
	}

	got := formatKindStatus(m, lock, false, "")
	want := "skill 1/2 · agent 2/2 · hook 0/1"
	if got != want {
		t.Errorf("formatKindStatus: got %q, want %q", got, want)
	}
}

// A hook installed for a client that fires it only in some sessions is not
// reported as a bare count (D189): the figure names where it fires (D300).
func TestFormatKindStatus_HookLimitQualifiesInstalledHooks(t *testing.T) {
	m := contract.Manifest{Artifacts: []contract.Artifact{{Kind: "hook", Name: "hk1", ContentHash: "h1"}}}
	lock := provisioning.Lock{Managed: []provisioning.ManagedFile{{Kind: "hook", Name: "hk1", Path: "x", ContentHash: "h1"}}}
	limit := provisioning.SessionHookLimit(configurator.ProviderKiro)
	if limit == "" {
		t.Fatal("kiro declares no session hook limit")
	}
	want := "hook 1/1 (fires in " + limit + " only)"
	if got := formatKindStatus(m, lock, false, limit); got != want {
		t.Errorf("formatKindStatus = %q, want %q", got, want)
	}
	if got := formatKindStatus(m, provisioning.Lock{}, false, limit); got != "hook 0/1" {
		t.Errorf("nothing installed must stay a bare count, got %q", got)
	}
}

func TestFormatKindStatus_Empty(t *testing.T) {
	if got := formatKindStatus(contract.Manifest{}, provisioning.Lock{}, false, ""); got != "" {
		t.Errorf("formatKindStatus on empty manifest: got %q, want \"\"", got)
	}
}

func TestFormatKindStatus_UnknownKindAppendedAlphabetically(t *testing.T) {
	m := contract.Manifest{
		Artifacts: []contract.Artifact{
			{Kind: "skill", Name: "s1", ContentHash: "h1"},
			{Kind: "zzz-future-kind", Name: "f1", ContentHash: "h2"},
		},
	}
	got := formatKindStatus(m, provisioning.Lock{}, false, "")
	want := "skill 0/1 · zzz-future-kind 0/1"
	if got != want {
		t.Errorf("formatKindStatus: got %q, want %q", got, want)
	}
}

func TestSetupHint(t *testing.T) {
	no, yes := false, true
	local := "http://127.0.0.1:39273/mcp"
	tests := []struct {
		name string
		s    statusSnapshot
		want bool
	}{
		{"fresh machine: nothing answers, no service", statusSnapshot{ServerURL: local}, true},
		{"service installed but down is a service problem, not a setup one", statusSnapshot{ServerURL: local, Service: &serviceSnapshot{Installed: true}}, false},
		{"server up with no KB", statusSnapshot{ServerURL: local, Reachable: true, Ready: &no}, true},
		{"set up", statusSnapshot{ServerURL: local, Reachable: true, Ready: &yes, KBs: []string{"a"}}, false},
		{"a remote server is not this machine's to set up", statusSnapshot{ServerURL: "https://kb.example.com/mcp"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := setupHint(&tc.s) != ""; got != tc.want {
				t.Errorf("setupHint = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSnapshotArtifacts_NeedsNetwork(t *testing.T) {
	mk := func(name, host string) contract.Artifact {
		return contract.Artifact{Kind: "mcp", Name: name, Source: "kb:kb", ContentHash: "h", Files: []contract.ArtifactFile{{Path: name + ".json",
			Content: []byte(`{"type":"http","url":"https://` + host + `/mcp","headers":{"A":"${X}"},"requires":"vpn"}`)}}}
	}
	cfg := &clientconfig.Config{}
	for _, n := range []string{"up", "down"} {
		if err := cfg.ApproveMCP("kb", n, "h", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	old := statusDial
	t.Cleanup(func() { statusDial = old })
	calls := 0
	statusDial = func(_ context.Context, u string, _ time.Duration) error {
		calls++
		if strings.Contains(u, "down.") {
			return context.DeadlineExceeded
		}
		return nil
	}
	got := snapshotArtifacts([]contract.Artifact{mk("up", "up.example.com"), mk("down", "down.example.com"), {Kind: "mcp", Name: "pending", Source: "kb:kb", ContentHash: "x", Files: mk("up", "p.example.com").Files}}, cfg)
	if got[0].Reach != "" || got[1].Reach != "needs_network" || got[1].Needs != "vpn" || got[2].Reach != "" {
		t.Errorf("got %+v", got)
	}
	if calls != 2 {
		t.Errorf("dials = %d, want 2 (only approved descriptors that declare a network)", calls)
	}
}

// A hook approved for one resolution of its placeholder, whose path then
// moves, is held by sync: status shows it as held too, with the changed
// placeholder and the approve command, in the table and in the JSON (#2560).
func TestStatusShowsArtifactHeldForChangedPlaceholderPath(t *testing.T) {
	p1, p2 := t.TempDir(), t.TempDir()
	hook := contract.Artifact{Kind: "hook", Name: "greet", Source: "kb:kb-a", ContentHash: "h1",
		Files: []contract.ArtifactFile{
			{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}` + "\n")},
			{Path: "run.sh", Content: []byte("#!/bin/sh\nexec {{path:tool}}/run\n"), Executable: true},
		}}
	m := contract.Manifest{Artifacts: []contract.Artifact{hook}}
	cfg := &clientconfig.Config{Paths: map[string]string{"tool": p1}}
	opts := statusResolveOptions(cfg, string(configurator.ProviderClaudeCode), m)
	entries, gated := provisioning.ApprovalBindingEntries(hook, opts)
	if !gated {
		t.Fatal("setup: the hook is not gated")
	}
	if err := cfg.ApproveBound("kb-a", provisioning.ApprovalName(hook), "h1", "", "", "", contract.PlaceholderBinding(entries), entries, time.Now()); err != nil {
		t.Fatal(err)
	}

	bind := approvalCheckOptions(cfg, configurator.ProviderClaudeCode, m, m)
	if got := snapshotArtifactsBound(m.Artifacts, cfg, bind); got[0].Trust != "approved" || got[0].ResolutionChanges != nil {
		t.Fatalf("unchanged path: %+v, want approved and not held", got[0])
	}

	cfg.Paths["tool"] = p2
	bind = approvalCheckOptions(cfg, configurator.ProviderClaudeCode, m, m)
	got := snapshotArtifactsBound(m.Artifacts, cfg, bind)
	if got[0].Trust != "approval_stale" || len(got[0].ResolutionChanges) != 1 ||
		!strings.Contains(got[0].ResolutionChanges[0], "path:tool") || !strings.Contains(got[0].ResolutionChanges[0], p1+" -> "+p2) {
		t.Fatalf("moved path: %+v, want approval_stale with the path:tool change", got[0])
	}
	if got[0].Approve != "cartographer approve hook greet --kb kb-a" {
		t.Errorf("approve command %q", got[0].Approve)
	}

	s := statusSnapshot{Schema: statusSchema, State: "drift", Providers: []providerStatus{{Name: "claude", Connected: true, State: "drift", Revision: "r", LockRevision: "r", Updated: got}}}
	table := withStdout(t, func() { renderStatus("table", s, 0) })
	for _, want := range []string{"a placeholder it cites resolves differently", "path:tool", p1 + " -> " + p2, "approve: cartographer approve hook greet --kb kb-a", "approval pending"} {
		if !strings.Contains(table, want) {
			t.Errorf("table lacks %q:\n%s", want, table)
		}
	}
	if strings.Contains(table, "the sync registers it itself") {
		t.Errorf("a held hook is said to be registered by the sync:\n%s", table)
	}
	js := withStdout(t, func() { renderStatus("json", s, 0) })
	if !strings.Contains(js, `"resolution_changes"`) || !strings.Contains(js, `"approve":"cartographer approve hook greet --kb kb-a"`) {
		t.Errorf("json lacks the held fields: %s", js)
	}
}

// An approved MCP descriptor whose placeholder path moved is held by sync
// though the diff calls it in sync: status lists it held too (#2560).
func TestStatusShowsMCPHeldForChangedPlaceholderPath(t *testing.T) {
	p1, p2 := t.TempDir(), t.TempDir()
	body := []byte(`{"type":"stdio","command":"true","args":["--directory","{{path:data}}"]}`)
	files := []contract.ArtifactFile{{Path: "local-tools.json", Content: body}}
	mcp := contract.Artifact{Kind: "mcp", Name: "local-tools", Source: "kb:kb-a", Files: files, ContentHash: contract.HashArtifactFiles(files)}
	m := contract.Manifest{Artifacts: []contract.Artifact{mcp}}
	cfg := &clientconfig.Config{Paths: map[string]string{"data": p1}}
	opts := statusResolveOptions(cfg, string(configurator.ProviderClaudeCode), m)
	entries, gated := provisioning.ApprovalBindingEntries(mcp, opts)
	if !gated {
		t.Fatal("setup: the descriptor is not gated")
	}
	if err := cfg.ApproveBound("kb-a", provisioning.ApprovalName(mcp), mcp.ContentHash, "", "", "", contract.PlaceholderBinding(entries), entries, time.Now()); err != nil {
		t.Fatal(err)
	}
	if h := heldArtifacts(m, m, provisioning.Diff{InSync: true}, cfg, configurator.ProviderClaudeCode); len(h) != 0 {
		t.Fatalf("unchanged path: %+v, want nothing held", h)
	}

	cfg.Paths["data"] = p2
	h := heldArtifacts(m, m, provisioning.Diff{InSync: true}, cfg, configurator.ProviderClaudeCode)
	if len(h) != 1 {
		t.Fatalf("moved path: held %+v, want the descriptor", h)
	}
	got := snapshotArtifactsBound(h, cfg, approvalCheckOptions(cfg, configurator.ProviderClaudeCode, m, m))
	if got[0].Trust != "approval_stale" || len(got[0].ResolutionChanges) != 1 || !strings.Contains(got[0].ResolutionChanges[0], p1+" -> "+p2) ||
		got[0].Approve != "cartographer approve mcp local-tools --kb kb-a" {
		t.Errorf("held descriptor: %+v", got[0])
	}
}

// A placeholder a KB declares itself (a paths.yaml default, no operator
// mapping) resolves in status as it does in sync: the projected manifest the
// artifacts are judged on does not carry the registries, the provider's own
// does (#2560).
func TestStatusResolvesKBDeclaredPathDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, d := range []string{"d1", "d2"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d1, d2 := filepath.Join(home, "d1"), filepath.Join(home, "d2")
	hook := contract.Artifact{Kind: "hook", Name: "h1", Source: "kb:kb-a", ContentHash: "h1",
		Files: []contract.ArtifactFile{
			{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}` + "\n")},
			{Path: "run.sh", Content: []byte("#!/bin/sh\nexec {{path:tool}}/run\n"), Executable: true},
		}}
	reg := func(dir string) map[string]contract.PathRegistry {
		return map[string]contract.PathRegistry{"kb-a": {Paths: map[string]contract.PathDecl{"tool": {Description: "t", Default: "$HOME/" + filepath.Base(dir)}}}}
	}
	src := contract.Manifest{Artifacts: []contract.Artifact{hook}, PathRegistries: reg(d1)}
	cfg := &clientconfig.Config{}
	opts := statusResolveOptions(cfg, string(configurator.ProviderClaudeCode), src)
	entries, gated := provisioning.ApprovalBindingEntries(hook, opts)
	if !gated || entries["path:tool"] != d1 {
		t.Fatalf("setup: gated=%v entries=%v, want path:tool=%s", gated, entries, d1)
	}
	if err := cfg.ApproveBound("kb-a", provisioning.ApprovalName(hook), "h1", "", "", "", contract.PlaceholderBinding(entries), entries, time.Now()); err != nil {
		t.Fatal(err)
	}
	pm, _ := provisioning.ProjectManifest(src, configurator.ProviderClaudeCode, contract.ScopeGlobal, contract.ProjectOptions{})
	if len(pm.PathRegistries) != 0 {
		t.Skip("the projection now carries the registries")
	}

	held := heldArtifacts(pm, src, provisioning.Diff{InSync: true}, cfg, configurator.ProviderClaudeCode)
	if len(held) != 0 {
		t.Fatalf("unchanged default: %+v held, want none", held)
	}
	src.PathRegistries = reg(d2)
	held = heldArtifacts(pm, src, provisioning.Diff{InSync: true}, cfg, configurator.ProviderClaudeCode)
	got := snapshotArtifactsBound(held, cfg, approvalCheckOptions(cfg, configurator.ProviderClaudeCode, src, pm))
	if len(got) != 1 || len(got[0].ResolutionChanges) != 1 || !strings.Contains(got[0].ResolutionChanges[0], d1+" -> "+d2) {
		t.Fatalf("moved default: %+v, want path:tool %s -> %s", got, d1, d2)
	}
}

// pendingCommands is the approve text of each pending approval of p, in order.
func pendingCommands(p providerStatus) []string {
	var out []string
	for _, a := range pendingApprovals([]providerStatus{p}) {
		out = append(out, a.approveText())
	}
	return out
}

// The approval line names the real command of each artifact waiting for one,
// not the template with its three placeholders.
func TestApproveCommands_NameTheRealCommand(t *testing.T) {
	p := providerStatus{
		Added: []statusArtifact{
			{Kind: "hook", Name: "greet", Source: "kb:kb-a"},
			{Kind: "skill", Name: "ok", Source: "kb:kb-a", Signed: true},
			{Kind: "mcp", Name: "tools", Source: "kb:kb-b"},
		},
		Updated: []statusArtifact{
			{Kind: "hook", Name: "greet", Source: "kb:kb-a"},
			{Kind: "agent", Name: "x", Source: "plugin:demo"},
			{Kind: "hook", Name: "held", Source: "kb:kb-c", Trust: "approval_stale", Approve: "cartographer approve hook held --kb kb-c"},
		},
	}
	want := []string{
		"cartographer approve hook greet --kb kb-a",
		"cartographer approve mcp tools --kb kb-b",
		"cartographer approve hook held --kb kb-c",
		"cartographer plugin approve demo",
	}
	if got := pendingCommands(p); !slices.Equal(got, want) {
		t.Errorf("pending commands = %q, want %q", got, want)
	}
}

// A name comes from a KB: one a shell would read is never put in a command to
// paste. The artifact is described instead.
func TestApproveCommands_AShellNameGetsNoCommand(t *testing.T) {
	p := providerStatus{Added: []statusArtifact{
		{Kind: "hook", Name: "x; touch pwned", Source: "kb:kb-a"},
		{Kind: "hook", Name: "$(id)", Source: "kb:kb-a"},
		{Kind: "hook", Name: "ok", Source: "kb:kb-a;x"},
		{Kind: "hook", Name: "a b", Source: "kb:kb-a", Approve: "cartographer approve hook a b --kb kb-a"},
		{Kind: "agent", Name: "p", Source: "plugin:de mo"},
	}}
	got := pendingCommands(p)
	if len(got) != 5 {
		t.Fatalf("pending commands = %q, want one description each", got)
	}
	for _, line := range got {
		if strings.HasPrefix(line, "cartographer ") || !strings.Contains(line, "no command is printed") {
			t.Errorf("line %q must describe the artifact, not give a command", line)
		}
	}
}

// A held artifact whose name a shell would read gets no approve command, in
// the JSON field and in the table line: the artifact is described instead.
func TestHeldArtifactWithAShellNameGetsNoApproveCommand(t *testing.T) {
	p1, p2 := t.TempDir(), t.TempDir()
	hook := contract.Artifact{Kind: "hook", Name: "x;touch pwned", Source: "kb:kb-a", ContentHash: "h1",
		Files: []contract.ArtifactFile{
			{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"./run.sh"}` + "\n")},
			{Path: "run.sh", Content: []byte("#!/bin/sh\nexec {{path:tool}}/run\n"), Executable: true},
		}}
	m := contract.Manifest{Artifacts: []contract.Artifact{hook}}
	cfg := &clientconfig.Config{Paths: map[string]string{"tool": p1}}
	opts := statusResolveOptions(cfg, string(configurator.ProviderClaudeCode), m)
	entries, gated := provisioning.ApprovalBindingEntries(hook, opts)
	if !gated {
		t.Fatal("setup: the hook is not gated")
	}
	if err := cfg.ApproveBound("kb-a", provisioning.ApprovalName(hook), "h1", "", "", "", contract.PlaceholderBinding(entries), entries, time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg.Paths["tool"] = p2
	got := snapshotArtifactsBound(m.Artifacts, cfg, approvalCheckOptions(cfg, configurator.ProviderClaudeCode, m, m))
	if got[0].Trust != "approval_stale" {
		t.Fatalf("setup: %+v, want approval_stale", got[0])
	}
	if got[0].Approve != "" {
		t.Errorf("approve = %q, want none for a name a shell would read", got[0].Approve)
	}
	s := statusSnapshot{Schema: statusSchema, State: "drift", Providers: []providerStatus{{Name: "claude", Connected: true, State: "drift", Revision: "r", LockRevision: "r", Updated: got}}}
	table := withStdout(t, func() { renderStatus("table", s, 0) })
	if strings.Contains(table, "cartographer approve hook") || !strings.Contains(table, "no command is printed") {
		t.Errorf("table must describe the artifact, not give a command:\n%s", table)
	}
}

func TestApproveHintRefusesWhatAShellReads(t *testing.T) {
	if got := approveHint("hook", "greet", "kb-a"); got != "cartographer approve hook greet --kb kb-a" {
		t.Errorf("plain words: %q", got)
	}
	for _, c := range [][3]string{{"hook", "x;id", "kb"}, {"hook", "a b", "kb"}, {"hook", "$(id)", "kb"}, {"hook", "n", "k`id`"}, {"ho|ok", "n", "k"}, {"hook", "", "k"}, {"-x", "n", "k"}, {"hook", "--kb", "k"}, {"hook", "n", "-k"}} {
		if got := approveHint(c[0], c[1], c[2]); got != "" {
			t.Errorf("approveHint(%q) = %q, want none", c, got)
		}
	}
	if pluginApproveHint("de;mo") != "" || pluginApproveHint("demo") != "cartographer plugin approve demo" {
		t.Error("pluginApproveHint")
	}
}

func TestPrintArrivalApprovalsPrintsOnlyPlainWords(t *testing.T) {
	results := map[string]provisioning.AppliedResult{"claude": {NeedsApproval: []contract.Artifact{
		{Kind: "hook", Name: "greet", Source: "kb:kb-a"},
		{Kind: "hook", Name: "x;id", Source: "kb:kb-a"},
		{Kind: "hook", Name: "n", Source: "kb:k$(id)"},
	}}}
	var w bytes.Buffer
	printArrivalApprovals(&w, results, []string{"kb-a"})
	printArrivalApprovals(&w, results, []string{"k$(id)"})
	out := w.String()
	if !strings.Contains(out, "cartographer approve hook greet --kb kb-a") || !strings.Contains(out, "no command is printed") {
		t.Errorf("plain word and description:\n%s", out)
	}
	for _, bad := range []string{"approve hook x;id", "--kb k$(id)"} {
		if strings.Contains(out, bad) {
			t.Errorf("printed %q:\n%s", bad, out)
		}
	}
}

func TestPendingMCPLinePrintsOnlyPlainWords(t *testing.T) {
	if got := pendingMCPLine(contract.Artifact{Name: "svc", Source: "kb:kb-a"}); !strings.Contains(got, "`cartographer approve mcp svc --kb kb-a`") {
		t.Errorf("plain: %q", got)
	}
	got := pendingMCPLine(contract.Artifact{Name: "x;id", Source: "kb:kb-a"})
	if strings.Contains(got, "approve mcp x;id") || !strings.Contains(got, "no command is printed") {
		t.Errorf("unsafe name: %q", got)
	}
}
