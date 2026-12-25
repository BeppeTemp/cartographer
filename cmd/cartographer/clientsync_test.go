package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/artifactsig"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/execbit"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func TestPulledFileJSON_ExecutableBackwardCompatibility(t *testing.T) {
	var current pulledFileJSON
	if err := json.Unmarshal([]byte(`{"path":"run.sh","content_b64":"eA==","executable":true}`), &current); err != nil {
		t.Fatal(err)
	}
	if !current.Executable {
		t.Fatal("current transport payload lost executable")
	}
	var old pulledFileJSON
	if err := json.Unmarshal([]byte(`{"path":"run.sh","content_b64":"eA=="}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Executable {
		t.Fatal("old payload must default executable to false")
	}
}

func TestFetchMergedManifest_PreservesBinaryExecutableFilesThroughApply(t *testing.T) {
	binary := []byte{0x00, 0xff, 0x80, 0x01}
	first, err := base64.StdEncoding.DecodeString("LS0tXG5uYW1lOiB3aXJlXG5kZXNjcmlwdGlvbjogdGVzdFxuLS0tXG4=")
	if err != nil {
		t.Fatal(err)
	}
	artifactHash := provisioning.ContentHashFiles([]contract.ArtifactFile{
		{Path: "SKILL.md", Content: first}, {Path: "run.bin", Content: binary, Executable: true},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "version": "test"})
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		payload := `{"revision":"wire-rev","artifacts":[{"kind":"skill","name":"wire","source":"kb:kb-a","content_hash":"` + artifactHash + `","files":[{"path":"SKILL.md","content_b64":"LS0tXG5uYW1lOiB3aXJlXG5kZXNjcmlwdGlvbjogdGVzdFxuLS0tXG4=","executable":false},{"path":"run.bin","content_b64":"AP+AAQ==","executable":true}]}]}`
		if err := json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"content": []map[string]string{{"type": "text", "text": payload}}},
		}); err != nil {
			t.Fatal(err)
		}
	}))
	defer srv.Close()

	m, err := fetchMergedManifest(&clientconfig.Config{ServerURL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("fetchMergedManifest: %v", err)
	}
	if m.Revision == "" || len(m.Artifacts) != 1 {
		t.Fatalf("manifest = %+v", m)
	}
	a := m.Artifacts[0]
	if a.ContentHash != artifactHash || len(a.Files) != 2 || !a.Files[1].Executable || !bytes.Equal(a.Files[1].Content, binary) {
		t.Fatalf("wire DTO mapping lost artifact data: %+v", a)
	}

	for provider, rel := range map[string]string{
		"claude":   ".claude/skills/wire/run.bin",
		"codex":    ".codex/skills/wire/run.bin",
		"kiro":     ".kiro/skills/wire/run.bin",
		"opencode": ".config/opencode/skills/wire/run.bin",
	} {
		base := t.TempDir()
		res, err := provisioning.Apply(m, provisioning.ApplyOptions{
			Provider: configurator.Provider(provider),
			BaseDir:  base,
			Lock:     provisioning.Lock{},
			// An executable file waits for the local approval of this exact hash (D1141).
			ApprovedMCP: map[string]string{"kb:kb-a\x00skill/wire": artifactHash},
		})
		if err != nil {
			t.Fatalf("Apply(%s): %v", provider, err)
		}
		if len(res.Written) < 2 || res.Written[0].ContentHash != artifactHash || res.Written[1].ContentHash != artifactHash {
			t.Fatalf("Apply(%s) changed artifact hash: %+v", provider, res.Written)
		}
		data, err := os.ReadFile(filepath.Join(base, rel))
		if err != nil || !bytes.Equal(data, binary) {
			t.Fatalf("Apply(%s) binary = %x, err=%v", provider, data, err)
		}
		info, err := os.Stat(filepath.Join(base, rel))
		if err != nil || (execbit.Supported && info.Mode()&0o111 == 0) {
			t.Fatalf("Apply(%s) mode = %v, err=%v", provider, info.Mode(), err)
		}
	}
}

func TestFetchMergedManifestVerifiesPinnedSignatureAndRejectsTampering(t *testing.T) {
	key, err := artifactsig.ParseSeed(strings.Repeat("03", ed25519.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	files := []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("skill")}}
	hash := provisioning.ContentHashFiles(files)
	identity := artifactsig.Identity{Source: "kb:homelab", Kind: "skill", Name: "signed", ContentHash: hash}
	sig, err := artifactsig.Sign(key, identity)
	if err != nil {
		t.Fatal(err)
	}

	serve := func(content string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": content}}}})
		}))
	}
	payloadFor := func(mutate func(map[string]any)) string {
		copySig := *sig
		artifact := map[string]any{
			"kind": "skill", "name": "signed", "source": "kb:homelab", "content_hash": hash, "signature": &copySig,
			"files": []map[string]any{{"path": "SKILL.md", "content_b64": base64.StdEncoding.EncodeToString(files[0].Content), "executable": false}},
		}
		if mutate != nil {
			mutate(artifact)
		}
		payload, marshalErr := json.Marshal(map[string]any{"revision": "r", "artifacts": []map[string]any{artifact}})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return string(payload)
	}
	payload := payloadFor(nil)
	srv := serve(string(payload))
	cfg := &clientconfig.Config{ServerURL: srv.URL, SigningKeys: map[string][]string{"homelab": {artifactsig.PublicKeyHex(key.Public().(ed25519.PublicKey))}}}
	m, err := fetchMergedManifest(cfg)
	srv.Close()
	if err != nil || len(m.Artifacts) != 1 || !m.Artifacts[0].Signed {
		t.Fatalf("verified manifest = %+v, err=%v", m, err)
	}

	target := t.TempDir()
	if _, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, target), target, "", false, false, portabilityOptions{}, nil); err != nil {
		t.Fatalf("materialize valid manifest: %v", err)
	}
	lockPath := filepath.Join(target, provisioning.LockFileName)
	providerPath := filepath.Join(target, ".claude", "skills", "signed", "SKILL.md")
	beforeState, err := os.ReadFile(providerPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeLock, _ := os.ReadFile(lockPath)
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"file bytes", func(a map[string]any) {
			a["files"] = []map[string]any{{"path": "SKILL.md", "content_b64": base64.StdEncoding.EncodeToString([]byte("evil")), "executable": false}}
		}},
		{"executable mode", func(a map[string]any) {
			a["files"] = []map[string]any{{"path": "SKILL.md", "content_b64": base64.StdEncoding.EncodeToString(files[0].Content), "executable": true}}
		}},
		{"path", func(a map[string]any) {
			a["files"] = []map[string]any{{"path": "renamed.md", "content_b64": base64.StdEncoding.EncodeToString(files[0].Content), "executable": false}}
		}},
		{"source", func(a map[string]any) { a["source"] = "bundle" }},
		{"kind", func(a map[string]any) { a["kind"] = "hook" }},
		{"signature", func(a map[string]any) {
			a["signature"].(*artifactsig.Signature).Value = base64.RawStdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
		}},
		{"unknown key", func(a map[string]any) { a["signature"].(*artifactsig.Signature).KeyID = strings.Repeat("0", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := serve(payloadFor(tc.mutate))
			cfg.ServerURL = srv.URL
			fetched, fetchErr := fetchMergedManifest(cfg)
			srv.Close()
			if fetchErr == nil {
				_, fetchErr = materializeForProviders(uniformManifests(fetched, []string{"claude"}), globalProjections([]string{"claude"}, target), target, "", false, false, portabilityOptions{}, nil)
			}
			if fetchErr == nil {
				t.Fatal("tampered sync unexpectedly succeeded")
			}
			afterState, stateErr := os.ReadFile(providerPath)
			afterLock, lockErr := os.ReadFile(lockPath)
			if stateErr != nil || lockErr != nil || !bytes.Equal(beforeState, afterState) || !bytes.Equal(beforeLock, afterLock) {
				t.Fatalf("tampering changed local state: state=%q/%v lock=%q/%v", afterState, stateErr, afterLock, lockErr)
			}
		})
	}
}

func TestFetchMergedManifestRejectsMalformedConfiguredPin(t *testing.T) {
	cfg := &clientconfig.Config{SigningKeys: map[string][]string{"homelab": {"not-a-public-key"}}}
	if _, err := pinnedPublicKeys(cfg); err == nil || !strings.Contains(err.Error(), "invalid signing key pin") {
		t.Fatalf("pinnedPublicKeys error = %v", err)
	}
}

func TestResolveTargetProviders_AgentSubsets(t *testing.T) {
	tests := []struct {
		name    string
		target  string
		csv     string
		want    []string
		wantErr string
	}{
		{"csv subset", "", "claude,codex", []string{"claude", "codex"}, ""},
		{"csv trims and deduplicates", "", "claude, codex,claude", []string{"claude", "codex"}, ""},
		{"invalid csv name", "", "claude,unknown", nil, "unknown provider"},
		{"empty csv item", "", "claude,,codex", nil, "invalid --agents"},
		{"csv plus positional", "claude", "codex", nil, "cannot be used with positional"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveTargetProviders(tc.target, tc.csv)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveTargetProviders: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("providers = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResolveDisconnectProviders_AgentSubsets(t *testing.T) {
	got, err := resolveDisconnectProviders("", "claude,kiro", []string{"claude", "codex", "kiro"})
	if err != nil {
		t.Fatalf("resolveDisconnectProviders: %v", err)
	}
	if want := []string{"claude", "kiro"}; !reflect.DeepEqual(got, want) {
		t.Errorf("providers = %v, want %v", got, want)
	}
	if _, err := resolveDisconnectProviders("all", "codex", nil); err == nil || !strings.Contains(err.Error(), "cannot be used with positional") {
		t.Errorf("csv+positional error = %v, want conflict", err)
	}
}

// kbSkillManifest builds a single-artifact manifest with one unsigned,
// kb:-sourced skill — the shape sync_pull returns before any trust decision
// is applied.
func kbSkillManifest() contract.Manifest {
	return contract.Manifest{
		Revision: "rev1",
		Artifacts: []contract.Artifact{
			{
				Kind:        "skill",
				Name:        "example",
				Source:      "kb:homelab",
				ContentHash: "hash1",
				Signed:      false,
				Files:       []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("# example")}},
			},
		},
	}
}

func TestAuthorizationDoesNotSetSigned(t *testing.T) {
	m := kbSkillManifest()
	if m.Artifacts[0].Signed {
		t.Fatal("test fixture must be unsigned")
	}
	if _, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, t.TempDir()), t.TempDir(), "", true, false, portabilityOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if m.Artifacts[0].Signed {
		t.Error("authorization must not mutate verification state")
	}
}

func TestMaterializeForProviders_UnsignedKBSkillIsInstalled(t *testing.T) {
	dir := t.TempDir()
	m := kbSkillManifest()

	results, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", true /* dryRun */, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatalf("materializeForProviders: %v", err)
	}
	r := results["claude"]
	if len(r.NeedsApproval) != 0 {
		t.Errorf("expected 0 needs-approval (D906: no trust switch), got %d: %+v", len(r.NeedsApproval), r.NeedsApproval)
	}
	if len(r.Written) != 1 {
		t.Errorf("expected 1 written artifact (D906: no trust switch), got %d", len(r.Written))
	}
}

// D906 keeps the client's MCP approval: the same unattended pass that installs
// an unsigned skill leaves a KB's MCP descriptor alone, signed or not, until a
// hash-bound approval exists.
func TestMaterializeForProviders_MCPDescriptorStillNeedsApproval(t *testing.T) {
	content := []byte(`{"type":"http","url":"https://tools.example.com/mcp"}`)
	hash := "mcp-hash-1"
	for _, signed := range []bool{false, true} {
		dir := t.TempDir()
		m := contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{{
			Kind: "mcp", Name: "tools", Source: "kb:kb-a", Signed: signed, ContentHash: hash,
			Files: []contract.ArtifactFile{{Path: "tools.json", Content: content}},
		}}}
		results, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", false, false, portabilityOptions{}, nil)
		if err != nil {
			t.Fatalf("signed=%v: %v", signed, err)
		}
		r := results["claude"]
		if len(r.NeedsApproval) != 1 || r.NeedsApproval[0].Kind != "mcp" {
			t.Errorf("signed=%v: want the descriptor in NeedsApproval, got %+v", signed, r.NeedsApproval)
		}
		for _, w := range r.Written {
			if w.Kind == "mcp" {
				t.Errorf("signed=%v: an unapproved descriptor was written: %+v", signed, w)
			}
		}

		// With the approval for this exact hash, it installs.
		approved := map[string]string{"kb:kb-a\x00tools": hash}
		results, err = materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", false, false, portabilityOptions{}, nil, approved)
		if err != nil {
			t.Fatalf("signed=%v approved: %v", signed, err)
		}
		if n := len(results["claude"].NeedsApproval); n != 0 {
			t.Errorf("signed=%v: an approved descriptor still needs approval: %+v", signed, results["claude"].NeedsApproval)
		}
	}
}

// instructionsManifest builds a single-artifact manifest with one signed,
// kb:-sourced "instructions" artifact (D56) — the shape sync_pull returns for the
// imprinting artifact once decoded client-side (Files populated from base64).
func instructionsManifest(kbName, content string) contract.Manifest {
	return contract.Manifest{
		Revision: "rev-instr",
		Artifacts: []contract.Artifact{
			{
				Kind:        "instructions",
				Name:        kbName,
				Source:      "kb:" + kbName,
				ContentHash: "hash-instr",
				Signed:      true,
				Files:       []contract.ArtifactFile{{Path: "instructions.md", Content: []byte(content)}},
			},
		},
	}
}

// TestMaterializeForProviders_Instructions_ClaudeEKiro is the e2e path for the
// "instructions" kind (D56) through the real client entry point used by
// `cartographer connect`/`sync`: it must materialize the managed block into both
// claude's shared CLAUDE.md and kiro's dedicated steering file, and record one
// ManagedFile per provider in the multi-provider lockfile.
func TestMaterializeForProviders_Instructions_ClaudeEKiro(t *testing.T) {
	dir := t.TempDir()
	m := instructionsManifest("homelab", "Contenuto di imprinting per homelab.\n")

	results, err := materializeForProviders(uniformManifests(m, []string{"claude", "kiro"}), globalProjections([]string{"claude", "kiro"}, dir), dir, "", false /* dryRun */, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatalf("materializeForProviders: %v", err)
	}

	claudePath := filepath.Join(dir, ".claude", "CLAUDE.md")
	kiroPath := filepath.Join(dir, ".kiro", "steering", "cartographer.md")

	for provider, path := range map[string]string{"claude": claudePath, "kiro": kiroPath} {
		r := results[provider]
		if len(r.Written) != 1 || r.Written[0].Kind != "instructions" {
			t.Errorf("%s: Written inatteso: %+v", provider, r.Written)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: file non materializzato in %s: %v", provider, path, err)
		}
		content := string(data)
		if !strings.Contains(content, "cartographer:instructions:begin") {
			t.Errorf("%s: marker del blocco assente: %s", provider, content)
		}
		if !strings.Contains(content, "Contenuto di imprinting per homelab.") {
			t.Errorf("%s: contenuto instructions assente: %s", provider, content)
		}
	}

	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatalf("ReadLockFile: %v", err)
	}
	for _, provider := range []string{"claude", "kiro"} {
		lock := lf.ForProvider(provider)
		if len(lock.Managed) != 1 || lock.Managed[0].Kind != "instructions" {
			t.Errorf("%s: lockfile Managed inatteso: %+v", provider, lock.Managed)
		}
	}
}

// D906: an unsigned KB skill is installed, so a diff holding one reports no
// pending approval and the artifact keeps its (absent) signature.
func TestDiffUnsignedKBSkillNeedsNoApproval(t *testing.T) {
	m := kbSkillManifest()
	pm := provisioning.FilterForProvider(m, configurator.ProviderClaudeCode)
	d := provisioning.ComputeDiff(pm, provisioning.Lock{})

	if len(d.Added) != 1 {
		t.Fatalf("expected 1 added artifact, got %d", len(d.Added))
	}
	if d.Added[0].Signed {
		t.Error("the absence of a trust switch must not change the verification state")
	}
	p := providerStatus{State: "drift", Added: snapshotArtifacts(d.Added, &clientconfig.Config{})}
	if got := p.Added[0].Trust; got == "needs_approval" || got == "approval_stale" {
		t.Errorf("trust = %q: an unsigned KB skill waits for no approval", got)
	}
}

// An MCP descriptor is the one artifact that still waits for an approval.
func TestDiffMCPDescriptorNeedsApproval(t *testing.T) {
	d := provisioning.Diff{Added: []contract.Artifact{{Kind: "mcp", Name: "tools", Source: "kb:x", Signed: true}}}
	p := providerStatus{State: "drift", Added: snapshotArtifacts(d.Added, &clientconfig.Config{})}
	if got := p.Added[0].Trust; got != "needs_approval" {
		t.Errorf("trust = %q, want needs_approval", got)
	}
}

// TestDoConnect_PersistsToken exercises doConnect against an unreachable
// server (so skill materialization is deferred, not fatal — see doConnect's
// doc comment) and checks that the token spec ends up in .cartographer.yaml as
// `token`, with no trust key (step 3 of doConnect persists it unconditionally).
func TestDoConnect_PersistsToken(t *testing.T) {
	dir := t.TempDir()

	opts := connectOptions{
		Providers: []string{"claude"},
		Dir:       dir,
		ServerURL: "http://127.0.0.1:1/mcp", // nobody listens here: connection refused
		Name:      "cartographer",
		Token:     "${CARTOGRAPHER_TOKENS}",
	}

	res, err := doConnect(opts)
	if err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if !res.Deferred {
		t.Fatal("expected sync to be deferred (unreachable server)")
	}

	raw, err := os.ReadFile(clientconfig.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "token: ${CARTOGRAPHER_TOKENS}") || strings.Contains(string(raw), "trust") || strings.Contains(string(raw), "token_env") {
		t.Errorf("unexpected client file:\n%s", raw)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || !cfg.HasAgent("claude") {
		t.Fatalf("agents must be readable from the state file: %+v, %v", cfg, err)
	}
	if st, err := os.ReadFile(clientconfig.StatePath(dir)); err != nil || !strings.Contains(string(st), "claude") {
		t.Errorf("the state file must hold the agents: %q, %v", st, err)
	}
}

// TestMaterializeForProviders_StdioPreflightIsAtomic verifies the atomic
// multi-provider preflight added ahead of the per-provider Apply loop: a
// missing local command fails before any provider file or the lockfile is
// touched, and the error names the provider it protected.
func TestMaterializeForProviders_StdioPreflightIsAtomic(t *testing.T) {
	dir := t.TempDir()
	content := []byte(`{"type":"stdio","command":"cartographer-definitely-missing-command"}`)
	file := contract.ArtifactFile{Path: "missing.json", Content: content}
	hash := provisioning.ContentHashFiles([]contract.ArtifactFile{file})
	m := contract.Manifest{Artifacts: []contract.Artifact{{
		Kind: "mcp", Name: "missing", Source: "kb:kb", Signed: true,
		ContentHash: hash, Files: []contract.ArtifactFile{file},
	}}}
	approved := map[string]string{"kb:kb\x00missing": hash}
	_, err := materializeForProviders(uniformManifests(m, []string{"claude", "codex"}), globalProjections([]string{"claude", "codex"}, dir), dir, "", false, false, portabilityOptions{}, nil, approved)
	if err == nil || !strings.Contains(err.Error(), "not found on PATH") || !strings.Contains(err.Error(), "for claude") {
		t.Fatalf("preflight error = %v", err)
	}
	for _, path := range []string{filepath.Join(dir, ".claude.json"), filepath.Join(dir, ".codex", "config.toml"), lockFilePath(dir)} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("%s changed after failed multi-provider preflight: %v", path, statErr)
		}
	}
}

// A dry run must not describe its plan in the past tense: Apply fills
// AppliedResult with what it would write, and printing that as "wrote" reports
// a pass that never happened (D147).
func TestPrintApplySummary_DryRunSpeaksInTheConditional(t *testing.T) {
	results := map[string]provisioning.AppliedResult{
		"claude": {
			Written: []provisioning.ManagedFile{{Kind: "skill", Name: "runbooks", Path: ".claude/skills/runbooks/SKILL.md"}},
			Pruned:  []provisioning.ManagedFile{{Kind: "skill", Name: "old", Path: ".claude/skills/old/SKILL.md"}},
			Healed:  []provisioning.ManagedFile{{Kind: "agent", Name: "reviewer", Path: ".claude/agents/reviewer.md"}},
		},
	}

	dry := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, true, nil) })
	for _, want := range []string{"would write", "would prune", "would restore"} {
		if !strings.Contains(dry, want) {
			t.Errorf("dry run output = %q, want it to contain %q", dry, want)
		}
	}
	for _, unwanted := range []string{"] wrote ", "] pruned ", "] restored "} {
		if strings.Contains(dry, unwanted) {
			t.Errorf("dry run output = %q, must not claim %q", dry, unwanted)
		}
	}

	real := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, false, nil) })
	for _, want := range []string{"] wrote ", "] pruned ", "] restored "} {
		if !strings.Contains(real, want) {
			t.Errorf("real run output = %q, want it to contain %q", real, want)
		}
	}
	if strings.Contains(real, "would ") {
		t.Errorf("real run output = %q, must not be conditional", real)
	}
}

// A hook whose registration was gone is re-registered: the line says so and
// never claims a local change was discarded (#2134); a real heal still does.
func TestPrintApplySummary_ReregisteredIsNotADiscard(t *testing.T) {
	results := map[string]provisioning.AppliedResult{"claude": {
		Written:      []provisioning.ManagedFile{{Kind: "hook", Name: "notify", Path: ".claude/hooks/notify/run.sh"}},
		Reregistered: []provisioning.ManagedFile{{Kind: "hook", Name: "notify", Path: ".claude/hooks/notify/run.sh"}},
	}}
	out := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, false, nil) })
	if !strings.Contains(out, "re-registered hook/notify") || strings.Contains(out, "discarded") {
		t.Errorf("output = %q", out)
	}
	dry := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, true, nil) })
	if !strings.Contains(dry, "would re-register hook/notify") {
		t.Errorf("dry run output = %q", dry)
	}
}

// A section that left the instructions block is "pruned" in the lock's terms, but
// the file is rewritten in the same pass: the summary must not say it went away
// right after saying it was written (#2199). A pruned path nothing rewrote stays.
func TestPrintApplySummary_RewrittenInstructionsFileIsNotPruned(t *testing.T) {
	results := map[string]provisioning.AppliedResult{"claude": {
		Written: []provisioning.ManagedFile{{Kind: "instructions", Name: "kb-a", Path: ".claude/CLAUDE.md"}},
		Pruned: []provisioning.ManagedFile{
			{Kind: "instructions", Name: "kb-b", Path: ".claude/CLAUDE.md"},
			{Kind: "skill", Name: "old", Path: ".claude/skills/old/SKILL.md"},
		},
	}}
	out := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, false, nil) })
	if !strings.Contains(out, "wrote .claude/CLAUDE.md") || strings.Contains(out, "pruned .claude/CLAUDE.md") {
		t.Errorf("output = %q", out)
	}
	if !strings.Contains(out, "pruned .claude/skills/old/SKILL.md") {
		t.Errorf("a pruned skill is no longer reported: %q", out)
	}
}

// --- D171: cross-KB collisions ---

// syncPullPayload renders the sync_pull response for one KB exposing a single
// skill of the given name, with the content hash the client recomputes and
// verifies (fetchCandidates).
func syncPullPayload(t *testing.T, kb, skillName string) string {
	t.Helper()
	files := []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("# " + skillName + " from " + kb)}}
	body, err := json.Marshal(map[string]any{
		"revision": "rev-" + kb,
		"artifacts": []map[string]any{{
			"kind": "skill", "name": skillName, "source": "kb:" + kb,
			"content_hash": provisioning.ContentHashFiles(files),
			"files": []map[string]any{{
				"path":        "SKILL.md",
				"content_b64": base64.StdEncoding.EncodeToString(files[0].Content),
			}},
		}},
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return string(body)
}

// TestFetchMergedManifestRefusesCrossKBCollision: two KBs claiming one skill
// must stop the sync, not be resolved by alphabetical source.
func TestFetchMergedManifestRefusesCrossKBCollision(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": "", "two": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "shared")
	})
	defer srv.Close()

	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", KnownKBs: []string{"one", "two"}}
	_, err := fetchMergedManifest(cfg)
	if err == nil {
		t.Fatal("fetchMergedManifest accepted a cross-KB collision")
	}
	var ce *provisioning.CollisionError
	if !errors.As(err, &ce) {
		t.Fatalf("error = %T (%v), want *provisioning.CollisionError", err, err)
	}
	for _, want := range []string{"skill/shared", "kb:one", "kb:two"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("report missing %q:\n%s", want, err)
		}
	}
}

// TestFetchMergedManifestAcceptsDistinctNames guards the negative: the strict
// merge must not reject an ordinary two-KB deployment.
func TestFetchMergedManifestAcceptsDistinctNames(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": "", "two": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv.Close()

	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", KnownKBs: []string{"one", "two"}}
	m, err := fetchMergedManifest(cfg)
	if err != nil {
		t.Fatalf("fetchMergedManifest: %v", err)
	}
	if len(m.Artifacts) != 2 {
		t.Errorf("artifacts = %d, want 2", len(m.Artifacts))
	}
}

// syncPullServer is a two-KB server ("one", "two", unprefixed) whose
// sync_pull answers with respond(kb): the text, and whether it is a tool
// error. respond runs on the server's handler goroutines, concurrently.
func syncPullServer(t *testing.T, respond func(kb string) (string, bool)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "kbs": []map[string]any{{"name": "one"}, {"name": "two"}}})
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		text, isErr := respond(r.URL.Query().Get("kb"))
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": text}},
			"isError": isErr,
		}})
	}))
}

// TestFetchCandidatesPullsConcurrently (#362): each KB's sync_pull holds its
// answer until the other KB's call has arrived too. In series the first call
// would wait out the deadline alone; concurrently both meet at the barrier.
func TestFetchCandidatesPullsConcurrently(t *testing.T) {
	var arrived sync.WaitGroup
	arrived.Add(2)
	met := make(chan struct{})
	go func() { arrived.Wait(); close(met) }()
	srv := syncPullServer(t, func(kb string) (string, bool) {
		arrived.Done()
		select {
		case <-met:
			return syncPullPayload(t, kb, "skill-"+kb), false
		case <-time.After(gitxtest.Deadline(5 * time.Second)):
			return "the other KB's pull never started while this one was in flight", true
		}
	})
	defer srv.Close()

	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp"}
	cs, err := fetchCandidates(cfg, []string{"one", "two"})
	if err != nil {
		t.Fatalf("fetchCandidates: %v", err)
	}
	for _, kb := range []string{"one", "two"} {
		if got := cs.Named[kb]; len(got) != 1 || got[0].Name != "skill-"+kb {
			t.Errorf("Named[%s] = %+v, want the one skill that KB served", kb, got)
		}
	}
}

// TestFetchCandidatesReportsFirstFailureInTargetOrder (#362): with every KB
// failing, the error names the first KB in target order — the one the
// sequential loop reported — even when a later KB fails first in time.
func TestFetchCandidatesReportsFirstFailureInTargetOrder(t *testing.T) {
	twoDone := make(chan struct{})
	srv := syncPullServer(t, func(kb string) (string, bool) {
		if kb == "two" {
			defer close(twoDone)
			return "two is down", true
		}
		select {
		case <-twoDone:
		case <-time.After(gitxtest.Deadline(5 * time.Second)):
		}
		return "not json", false // a decode error, not a call error
	})
	defer srv.Close()

	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp"}
	_, err := fetchCandidates(cfg, []string{"one", "two"})
	if err == nil {
		t.Fatal("fetchCandidates succeeded with both KBs failing")
	}
	if !strings.Contains(err.Error(), "decode response") || strings.Contains(err.Error(), "two is down") {
		t.Errorf("error = %q, want kb one's decode error, not kb two's earlier failure", err)
	}
}

// TestSyncFailsBeforeMaterializing: after a refused merge, nothing on disk
// changed. The lockfile is the load-bearing assertion — a partially applied
// provider is exactly what the refusal exists to prevent.
func TestSyncFailsBeforeMaterializing(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": "", "two": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "shared")
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude"}, KnownKBs: []string{"one", "two"},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	if _, err := runSync(dir, cfg, syncOptions{}); err == nil {
		t.Fatal("runSync succeeded despite a cross-KB collision")
	}

	// What D171 guarantees: no artifact is materialized and no lockfile is
	// written, so no provider ends up holding one KB's copy of a name two KBs
	// claim.
	if _, err := os.Stat(lockFilePath(dir)); !os.IsNotExist(err) {
		t.Errorf("a lockfile was written despite the refused merge (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "skills", "shared")); !os.IsNotExist(err) {
		t.Error("the colliding skill was materialized despite the refused merge")
	}

	// D172 reordered runSync: nothing is written before the manifest is
	// fetched and verified, so a refused merge no longer leaves the
	// providers' MCP entries rewritten either. This assertion is the
	// inversion of the limitation D171 pinned here deliberately.
	if _, err := os.Stat(filepath.Join(dir, ".claude.json")); !os.IsNotExist(err) {
		t.Errorf("MCP entries were written despite the refused merge (err=%v)", err)
	}
}

func TestCollisionsForProvider(t *testing.T) {
	candidates := []contract.Artifact{
		{Kind: "skill", Name: "shared", Source: "kb:one"},
		{Kind: "skill", Name: "shared", Source: "kb:two"},
		{Kind: "skill", Name: "solo", Source: "kb:three"},
	}

	cases := []struct {
		name  string
		bound []string
		want  int
	}{
		{"both colliding KBs bound", []string{"one", "two"}, 1},
		{"only one of them bound", []string{"one", "three"}, 0},
		{"neither bound", []string{"three"}, 0},
		{"no KB bound", nil, 0},
		{"a superset still reports it once", []string{"one", "two", "three"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := collisionsForProvider(candidates, tc.bound, nil)
			if len(got) != tc.want {
				t.Errorf("collisionsForProvider(%v) = %+v, want %d", tc.bound, got, tc.want)
			}
		})
	}
}

// --- D170: per-provider projection ---

// TestManifestsForProvidersIsolatesBoundKBs is the acceptance test of the whole
// feature: two providers bound to different KBs receive different artifacts and
// different revisions, and neither sees the other's KB.
func TestManifestsForProvidersIsolatesBoundKBs(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": "", "two": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv.Close()

	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", KnownKBs: []string{"one", "two"},
		Agents: []string{"claude", "codex"},
		Clients: map[string]clientconfig.ClientBinding{
			"claude": {KBs: []string{"one"}},
			"codex":  {KBs: []string{"two"}},
		},
	}
	manifests, err := manifestsForAgents(cfg)
	if err != nil {
		t.Fatalf("manifestsForAgents: %v", err)
	}

	names := func(p string) []string {
		var out []string
		for _, a := range manifests[p].Artifacts {
			out = append(out, a.Name+"@"+a.Source)
		}
		sort.Strings(out)
		return out
	}
	if got := strings.Join(names("claude"), ","); got != "skill-one@kb:one" {
		t.Errorf("claude received %q, want only skill-one@kb:one", got)
	}
	if got := strings.Join(names("codex"), ","); got != "skill-two@kb:two" {
		t.Errorf("codex received %q, want only skill-two@kb:two", got)
	}
	if manifests["claude"].Revision == manifests["codex"].Revision {
		t.Error("providers with different bindings share a revision")
	}
}

// TestManifestsForProvidersDefaultIsEveryKnownKB: a provider with no binding
// keeps today's behaviour, so an upgrade strips nothing.
func TestManifestsForProvidersDefaultIsEveryKnownKB(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": "", "two": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv.Close()

	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", KnownKBs: []string{"one", "two"}, Agents: []string{"claude"},
	}
	manifests, err := manifestsForAgents(cfg)
	if err != nil {
		t.Fatalf("manifestsForAgents: %v", err)
	}
	if len(manifests["claude"].Artifacts) != 2 {
		t.Errorf("claude received %d artifacts, want both KBs", len(manifests["claude"].Artifacts))
	}
}

// TestManifestsForProvidersEmptyBindingPullsNothing: an explicit empty binding
// is a configured state, and it must not even reach the server.
func TestManifestsForProvidersEmptyBindingPullsNothing(t *testing.T) {
	cfg := &clientconfig.Config{
		ServerURL: "http://127.0.0.1:1/mcp", // would fail if contacted
		KnownKBs:  []string{"one"}, Agents: []string{"claude"},
		Clients: map[string]clientconfig.ClientBinding{"claude": {KBsSet: true}},
	}
	manifests, err := manifestsForAgents(cfg)
	if err != nil {
		t.Fatalf("manifestsForAgents: %v", err)
	}
	if len(manifests["claude"].Artifacts) != 0 {
		t.Errorf("claude received %d artifacts, want none", len(manifests["claude"].Artifacts))
	}
}

// TestManifestsForProvidersNamesTheStaleBinding: the error must say which
// client holds the binding, not only which KB disappeared.
func TestManifestsForProvidersNamesTheStaleBinding(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-one")
	})
	defer srv.Close()

	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", KnownKBs: []string{"one"}, Agents: []string{"claude"},
		Clients: map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"gone"}}},
	}
	_, err := manifestsForAgents(cfg)
	if err == nil {
		t.Fatal("a binding to an unadvertised KB was accepted")
	}
	for _, want := range []string{`"gone"`, "claude"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q: %v", want, err)
		}
	}
}

// TestUnbindingRemovesItsArtifacts: the prune does the work, provided the
// manifest shrank. This is the "dissociate and the files go" acceptance case.
func TestUnbindingRemovesItsArtifacts(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": "", "two": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", KnownKBs: []string{"one", "two"},
		Agents: []string{"claude"},
	}

	both, err := manifestsForAgents(cfg)
	if err != nil {
		t.Fatalf("manifestsForAgents: %v", err)
	}
	if _, err := materializeForProviders(both, globalProjections(cfg.Agents, dir), dir, "", false, false, portabilityOptions{}, nil); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	twoPath := filepath.Join(dir, ".claude", "skills", "skill-two", "SKILL.md")
	if _, err := os.Stat(twoPath); err != nil {
		t.Fatalf("skill-two was not materialized: %v", err)
	}

	// Bind claude to kb "one" only, then sync again.
	if err := cfg.Bind("claude", "one"); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	narrowed, err := manifestsForAgents(cfg)
	if err != nil {
		t.Fatalf("manifestsForAgents (narrowed): %v", err)
	}
	if _, err := materializeForProviders(narrowed, globalProjections(cfg.Agents, dir), dir, "", false, false, portabilityOptions{}, nil); err != nil {
		t.Fatalf("materialize (narrowed): %v", err)
	}
	if _, err := os.Stat(twoPath); !os.IsNotExist(err) {
		t.Errorf("skill-two survived the unbind (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "skills", "skill-one", "SKILL.md")); err != nil {
		t.Errorf("skill-one was removed too: %v", err)
	}
}

func TestSelectProviders(t *testing.T) {
	agents := []string{"claude", "codex", "kiro"}
	if got, err := selectProviders(agents, nil); err != nil || strings.Join(got, ",") != "claude,codex,kiro" {
		t.Errorf("empty selection = %v (%v), want every agent", got, err)
	}
	// Order follows cfg.Agents, not the flag order, so output is stable.
	if got, err := selectProviders(agents, []string{"kiro", "claude"}); err != nil || strings.Join(got, ",") != "claude,kiro" {
		t.Errorf("selection = %v (%v), want claude,kiro", got, err)
	}
	if _, err := selectProviders(agents, []string{"opencode"}); err == nil {
		t.Error("an unconnected provider was accepted")
	}
}

func TestCommonRevision(t *testing.T) {
	same := map[string]provisioning.AppliedResult{
		"a": {NewLock: provisioning.Lock{AppliedRevision: "r"}},
		"b": {NewLock: provisioning.Lock{AppliedRevision: "r"}},
	}
	if got := commonRevision(same, []string{"a", "b"}); got != "r" {
		t.Errorf("commonRevision = %q, want r", got)
	}
	diff := map[string]provisioning.AppliedResult{
		"a": {NewLock: provisioning.Lock{AppliedRevision: "r1"}},
		"b": {NewLock: provisioning.Lock{AppliedRevision: "r2"}},
	}
	if got := commonRevision(diff, []string{"a", "b"}); got != "" {
		t.Errorf("commonRevision = %q, want empty when providers diverge", got)
	}
}

// skillAndAgentManifest builds a two-artifact manifest: a "skill" (every
// provider in these tests supports it) and an "agent" (crush does not —
// D55/D141). Its raw Revision covers both artifacts, so it differs from
// what FilterForProvider computes for crush once the agent is dropped.
func skillAndAgentManifest() contract.Manifest {
	m := contract.Manifest{
		Artifacts: []contract.Artifact{
			{
				Kind: "skill", Name: "example", Source: "bundle", BuiltIn: true,
				ContentHash: "hash-skill",
				Files:       []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("# example\n")}},
			},
			{
				Kind: "agent", Name: "reviewer", Source: "bundle", BuiltIn: true,
				ContentHash: "hash-agent",
				Files:       []contract.ArtifactFile{{Path: "reviewer.md", Content: []byte("# reviewer\n")}},
			},
		},
	}
	m.Revision = provisioning.FilterForProvider(m, configurator.ProviderClaudeCode).Revision
	return m
}

// TestPrintSyncRevisions_UnsupportedKindReportsRecordedRevision is the
// assertion the issue names (#235/D184): a provider with unsupported kinds
// must print the revision it actually recorded — the post-FilterForProvider
// one `status` also reports for it — not the pre-projection manifest
// revision, which no other command will ever echo back.
func TestPrintSyncRevisions_UnsupportedKindReportsRecordedRevision(t *testing.T) {
	m := skillAndAgentManifest()
	filtered := provisioning.FilterForProvider(m, configurator.ProviderCrush)
	if filtered.Revision == m.Revision {
		t.Fatal("test fixture is broken: filtering the agent out must change the revision")
	}

	results, err := materializeForProviders(uniformManifests(m, []string{"crush"}), globalProjections([]string{"crush"}, t.TempDir()), t.TempDir(), "", false, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatalf("materializeForProviders: %v", err)
	}
	if got := results["crush"].NewLock.AppliedRevision; got != filtered.Revision {
		t.Fatalf("recorded revision = %q, want the post-filter revision %q", got, filtered.Revision)
	}

	out := withStdout(t, func() { printSyncRevisions(os.Stdout, results, []string{"crush"}, false) })
	want := "synced to revision " + filtered.Revision + "\n"
	if out != want {
		t.Errorf("printSyncRevisions output = %q, want %q", out, want)
	}
	if strings.Contains(out, m.Revision) {
		t.Errorf("output echoes the pre-projection revision: %q", out)
	}
}

// TestPrintSyncRevisions_DryRunMatchesReal pins the D147/D184 invariant that
// a dry run must name the same revision a real sync would record: Apply
// fills AppliedResult.NewLock.AppliedRevision from the post-filter manifest
// even under DryRun, so "would sync to" and "synced to" must agree.
func TestPrintSyncRevisions_DryRunMatchesReal(t *testing.T) {
	m := skillAndAgentManifest()
	filtered := provisioning.FilterForProvider(m, configurator.ProviderCrush)

	results, err := materializeForProviders(uniformManifests(m, []string{"crush"}), globalProjections([]string{"crush"}, t.TempDir()), t.TempDir(), "", true /* dryRun */, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatalf("materializeForProviders (dry-run): %v", err)
	}

	out := withStdout(t, func() { printSyncRevisions(os.Stdout, results, []string{"crush"}, true) })
	want := "would sync to revision " + filtered.Revision + "\n"
	if out != want {
		t.Errorf("printSyncRevisions (dry-run) output = %q, want %q", out, want)
	}
}

// TestPrintSyncRevisions_MultiProviderDivergence exercises the per-provider
// branch: claude materializes both kinds while crush drops the agent
// (D55/D141), so even from the SAME raw manifest their recorded revisions
// genuinely diverge and printSyncRevisions must report one line each.
func TestPrintSyncRevisions_MultiProviderDivergence(t *testing.T) {
	m := skillAndAgentManifest()
	claudeRev := provisioning.FilterForProvider(m, configurator.ProviderClaudeCode).Revision
	crushRev := provisioning.FilterForProvider(m, configurator.ProviderCrush).Revision
	if claudeRev == crushRev {
		t.Fatal("test fixture is broken: claude and crush must diverge")
	}

	results, err := materializeForProviders(uniformManifests(m, []string{"claude", "crush"}), globalProjections([]string{"claude", "crush"}, t.TempDir()), t.TempDir(), "", false, false, portabilityOptions{}, nil)
	if err != nil {
		t.Fatalf("materializeForProviders: %v", err)
	}
	if got := commonRevision(results, []string{"claude", "crush"}); got != "" {
		t.Errorf("commonRevision = %q, want empty: claude and crush diverge", got)
	}

	out := withStdout(t, func() { printSyncRevisions(os.Stdout, results, []string{"claude", "crush"}, false) })
	wantClaude := "[claude] synced to revision " + claudeRev + "\n"
	wantCrush := "[crush] synced to revision " + crushRev + "\n"
	if !strings.Contains(out, wantClaude) || !strings.Contains(out, wantCrush) {
		t.Errorf("printSyncRevisions output = %q, want lines %q and %q", out, wantClaude, wantCrush)
	}
}

// TestSyncRevisions_CoverWorkspaceProjections: results are keyed by
// projectionKey (provider + workspace), so a lookup by provider name alone
// missed every workspace-scoped projection (#1233).
func TestSyncRevisions_CoverWorkspaceProjections(t *testing.T) {
	ws := "/work/repo"
	wsKey := projectionKey(syncProjection{Provider: "claude", Workspace: ws})
	result := func(rev string) provisioning.AppliedResult {
		return provisioning.AppliedResult{NewLock: provisioning.Lock{AppliedRevision: rev}}
	}

	only := map[string]provisioning.AppliedResult{wsKey: result("r1")}
	if got := commonRevision(only, []string{"claude"}); got != "r1" {
		t.Errorf("commonRevision with only a workspace projection = %q, want r1", got)
	}
	if out := withStdout(t, func() { printSyncRevisions(os.Stdout, only, []string{"claude"}, false) }); out != "synced to revision r1\n" {
		t.Errorf("printSyncRevisions = %q, want the workspace revision", out)
	}

	diverge := map[string]provisioning.AppliedResult{"claude": result("r1"), wsKey: result("r2")}
	if got := commonRevision(diverge, []string{"claude"}); got != "" {
		t.Errorf("commonRevision = %q, want empty: the global and the workspace projection diverge", got)
	}
	out := withStdout(t, func() { printSyncRevisions(os.Stdout, diverge, []string{"claude"}, false) })
	want := "[claude] synced to revision r1\n[claude " + ws + "] synced to revision r2\n"
	if out != want {
		t.Errorf("printSyncRevisions = %q, want %q", out, want)
	}
	if strings.Contains(out, "\x00") {
		t.Errorf("output carries the projection key's NUL: %q", out)
	}
}

// healthOnlyServer answers /health with the given KBs and fails every tool
// call: the shape of a reachable server whose sync_pull does not work.
func healthOnlyServer(t *testing.T, kbs ...string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			entries := make([]map[string]any, 0, len(kbs))
			for _, name := range kbs {
				entries = append(entries, map[string]any{"name": name})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "kbs": entries})
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": "sync_pull is unavailable"}},
			"isError": true,
		}})
	}))
}

// TestSyncWritesNothingWhenPullFails is WP1's assertion: /health answers, so
// the old runSync had already rewritten the providers' MCP entries and
// .cartographer.yaml by the time sync_pull failed. Nothing may change now,
// and the error must say so (D172).
func TestSyncWritesNothingWhenPullFails(t *testing.T) {
	srv := healthOnlyServer(t, "one", "two")
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude"}, KnownKBs: []string{"gone"},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, dir)

	_, err := runSync(dir, cfg, syncOptions{})
	if err == nil {
		t.Fatal("runSync succeeded despite a failing sync_pull")
	}
	if !strings.Contains(err.Error(), "no configuration was modified") {
		t.Errorf("the error must state that nothing changed: %v", err)
	}

	after := treeSnapshot(t, dir)
	if len(before) != len(after) {
		t.Fatalf("file set changed: %d before, %d after", len(before), len(after))
	}
	for name, content := range before {
		if after[name] != content {
			t.Errorf("%s changed despite the failed sync:\n--- before\n%s\n--- after\n%s", name, content, after[name])
		}
	}
	// The persisted KB list in particular: it is what the next run
	// reconciles MCP entries against.
	reloaded, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(reloaded.KnownKBs, ",") != "gone" {
		t.Errorf("known_kbs = %v, want the pre-sync value", reloaded.KnownKBs)
	}
}

// TestMaterializeCheckpointsPerProvider is WP2's assertion: a failure on the
// second provider leaves the first one RECORDED. With a single trailing
// lockfile write, its files were on disk with no lock entry — unmanaged,
// never pruned, invisible to doctor (D172).
func TestMaterializeCheckpointsPerProvider(t *testing.T) {
	manifest := contract.Manifest{
		Revision: "rev-1",
		Artifacts: []contract.Artifact{{
			Kind: "skill", Name: "alpha", ContentHash: "hash-alpha", Source: "bundle", BuiltIn: true,
			Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("# alpha\n")}},
		}},
	}
	// opencode materializes agents, not skills (D55): give it a kind it
	// actually supports, or nothing is applied and nothing can fail.
	agentManifest := contract.Manifest{
		Revision: "rev-1",
		Artifacts: []contract.Artifact{{
			Kind: "agent", Name: "beta", ContentHash: "hash-beta", Source: "bundle", BuiltIn: true,
			Files: []contract.ArtifactFile{{Path: "beta.md", Content: []byte("# beta\n")}},
		}},
	}
	manifests := map[string]contract.Manifest{"claude": manifest, "opencode": agentManifest}
	providers := []string{"claude", "opencode"}

	// Learn where opencode materializes, by letting it succeed once in a
	// throwaway directory, then sabotage that exact path in the real one.
	probe := t.TempDir()
	if _, err := materializeForProviders(map[string]contract.Manifest{"opencode": agentManifest}, globalProjections([]string{"opencode"}, probe), probe, "", false, false, portabilityOptions{}, nil); err != nil {
		t.Fatalf("probe run: %v", err)
	}
	probeLock, err := provisioning.ReadLockFile(lockFilePath(probe))
	if err != nil {
		t.Fatal(err)
	}
	managed := probeLock.ForProvider("opencode").Managed
	if len(managed) == 0 {
		t.Fatal("the probe run recorded no managed file")
	}

	dir := t.TempDir()
	sabotage := filepath.Join(provisioning.LockBaseDir(probeLock.ForProvider("opencode"), dir), managed[0].Path)
	if err := os.MkdirAll(sabotage, 0o755); err != nil {
		t.Fatal(err)
	}

	_, err = materializeForProviders(manifests, globalProjections(providers, dir), dir, "", false, false, portabilityOptions{}, nil)
	if err == nil {
		t.Fatal("materialize should fail: opencode's destination file is a directory")
	}
	if !strings.Contains(err.Error(), "already applied and recorded") || !strings.Contains(err.Error(), "claude") {
		t.Errorf("the error must name what was already recorded: %v", err)
	}

	lockFile, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatalf("read lockfile after the failure: %v", err)
	}
	if got := lockFile.ForProvider("claude").Managed; len(got) == 0 {
		t.Error("the completed provider was not recorded: its files are unmanaged")
	}
	if got := lockFile.ForProvider("opencode").Managed; len(got) != 0 {
		t.Errorf("the failed provider should not be recorded: %v", got)
	}
}

// TestDryRunPlanCoversRemovalsAndKnownKBs is WP4: the preview must cover
// everything the sync would write. It used to show artifacts and the MCP
// entries it would add, but neither the entries it would REMOVE nor the
// rewrite of known_kbs — so a KB that disappeared server-side produced a plan
// that hid the only destructive part of the run (D172).
func TestDryRunPlanCoversRemovalsAndKnownKBs(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "solo")
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude"}, KnownKBs: []string{"one", "gone"},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// An MCP entry for the KB that disappeared, so there is something real to
	// report as removed.
	if _, _, err := removeMCPEntries(cfg.ServerName, cfg.KnownKBs, []string{"claude"}, dir, nil, false, "", false, nil); err != nil {
		t.Fatal(err)
	}
	entries, err := entriesByProviderForKBs(cfg, []string{"claude"}, cfg.ServerName, cfg.ServerURL, []string{"one", "gone"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := applyMCPEntries(entries, []string{"claude"}, dir, nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, dir)

	out := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run sync: %v", err)
		}
	})

	if !strings.Contains(out, "would remove MCP entry") {
		t.Errorf("the plan hides the entries it would remove:\n%s", out)
	}
	if !strings.Contains(out, "would update known_kbs") {
		t.Errorf("the plan hides the known_kbs rewrite:\n%s", out)
	}

	after := treeSnapshot(t, dir)
	if len(before) != len(after) {
		t.Fatalf("a dry run changed the file set: %d before, %d after", len(before), len(after))
	}
	for name, content := range before {
		if after[name] != content {
			t.Errorf("a dry run modified %s", name)
		}
	}
}

// globalProjections is the test helper for the shape every caller had before
// D193: one global projection per provider, materializing into baseDir.
func globalProjections(providers []string, baseDir string) []syncProjection {
	out := make([]syncProjection, 0, len(providers))
	for _, p := range providers {
		out = append(out, globalProjection(p, baseDir, nil))
	}
	return out
}

// manifestsForAgents is the manifest of every global projection of cfg.Agents,
// built the way sync, connect and status build it.
func manifestsForAgents(cfg *clientconfig.Config) (map[string]contract.Manifest, error) {
	ps, err := allProjections(cfg, cfg.Agents, "")
	if err != nil {
		return nil, err
	}
	return manifestsForProjections(cfg, ps)
}

// uniformManifests gives every provider the same manifest, for tests that do
// not exercise bindings.
func uniformManifests(m contract.Manifest, providers []string) map[string]contract.Manifest {
	out := make(map[string]contract.Manifest, len(providers))
	for _, p := range providers {
		out[p] = m
	}
	return out
}

// --- #350: a KB that cannot be pulled costs only the providers bound to it ---

// TestSyncContinuesPastAKBThatCannotBePulled: kb "two" fails; claude, bound
// to "one" only, is applied, while codex, bound to "two", keeps its previous
// state — no artifact, no lockfile entry, no MCP entry written. The run still
// fails, naming the KB and the provider it skipped.
func TestSyncContinuesPastAKBThatCannotBePulled(t *testing.T) {
	srv := syncPullServer(t, func(kb string) (string, bool) {
		if kb == "two" {
			return "fetch timed out", true
		}
		return syncPullPayload(t, kb, "skill-"+kb), false
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude", "codex"}, KnownKBs: []string{"one", "two"},
		Clients: map[string]clientconfig.ClientBinding{
			"claude": {KBs: []string{"one"}},
			"codex":  {KBs: []string{"two"}},
		},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	_, err := runSync(dir, cfg, syncOptions{})
	var partial partialSyncError
	if !errors.As(err, &partial) {
		t.Fatalf("err = %v (%T), want a partialSyncError", err, err)
	}
	for _, want := range []string{"1 KB could not be pulled", "two: sync_pull (kb=two)", "fetch timed out", "kept their previous state: codex"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("report missing %q:\n%s", want, err)
		}
	}
	if strings.Contains(err.Error(), "no configuration was modified") {
		t.Errorf("claude was applied, so the report must not say nothing changed:\n%s", err)
	}

	if _, err := os.Stat(filepath.Join(dir, ".claude", "skills", "skill-one", "SKILL.md")); err != nil {
		t.Errorf("claude, bound to the KB that answered, was not applied: %v", err)
	}
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatalf("ReadLockFile: %v", err)
	}
	if len(lf.ForProvider("claude").Managed) == 0 {
		t.Error("claude has no lockfile entry")
	}
	if got := lf.ForProvider("codex"); len(got.Managed) != 0 || got.AppliedRevision != "" {
		t.Errorf("codex, bound to the failed KB, got lockfile entries: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".codex")); !os.IsNotExist(err) {
		t.Errorf("codex's configuration was touched (err=%v)", err)
	}
}

// TestSyncStaleSelectionCostsOnlyTheProvidersNamingIt (#2199): codex names a KB
// the server no longer mounts; claude, bound to a mounted one, is applied, and
// the report names the stale KB, the provider kept, and the command that fixes it.
func TestSyncStaleSelectionCostsOnlyTheProvidersNamingIt(t *testing.T) {
	srv := syncPullServer(t, func(kb string) (string, bool) {
		return syncPullPayload(t, kb, "skill-"+kb), false
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude", "codex"}, KnownKBs: []string{"one", "two"},
		Clients: map[string]clientconfig.ClientBinding{
			"claude": {KBs: []string{"one"}},
			"codex":  {KBs: []string{"gone"}},
		},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	_, err := runSync(dir, cfg, syncOptions{})
	var partial partialSyncError
	if !errors.As(err, &partial) {
		t.Fatalf("err = %v (%T), want a partialSyncError", err, err)
	}
	for _, want := range []string{`"gone"`, "stale selection", "client unbind <provider> gone", "kept their previous state: codex"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("report missing %q:\n%s", want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "skills", "skill-one", "SKILL.md")); err != nil {
		t.Errorf("claude, bound to a mounted KB, was not applied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".codex")); !os.IsNotExist(err) {
		t.Errorf("codex's configuration was touched (err=%v)", err)
	}
}

// TestSyncWritesNothingWhenEveryProviderNeedsAFailedKB: one KB answers, but
// the only provider is bound to both, so there is nothing to apply and the
// run must leave the tree exactly as it was, as a fully failed pull does.
func TestSyncWritesNothingWhenEveryProviderNeedsAFailedKB(t *testing.T) {
	srv := syncPullServer(t, func(kb string) (string, bool) {
		if kb == "two" {
			return "fetch timed out", true
		}
		return syncPullPayload(t, kb, "skill-"+kb), false
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude"}, KnownKBs: []string{"one", "two"},
		Clients: map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"one", "two"}}},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, dir)

	_, err := runSync(dir, cfg, syncOptions{})
	if err == nil || !strings.Contains(err.Error(), "no configuration was modified") || !strings.Contains(err.Error(), "claude") {
		t.Fatalf("err = %v, want a report naming claude and saying nothing changed", err)
	}
	after := treeSnapshot(t, dir)
	if len(before) != len(after) {
		t.Fatalf("file set changed: %d before, %d after", len(before), len(after))
	}
	for name, content := range before {
		if after[name] != content {
			t.Errorf("%s changed although no provider could be applied", name)
		}
	}
}

// #2711: a client config saved with a UTF-8 BOM (some Windows editors) is
// merged with its BOM kept, so an idle sync reports no MCP entry write and
// leaves the bytes alone.
func TestSync_BOMConfigIdleSyncIsQuiet(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "solo")
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude"}, KnownKBs: []string{"one"},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, ".claude.json")
	bom := []byte("\xef\xbb\xbf")
	if err := os.WriteFile(cfgPath, append(bom, []byte("{\"other\": 1}\n")...), 0o644); err != nil {
		t.Fatal(err)
	}

	// The first sync adds the entry.
	withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatalf("first sync: %v", err)
		}
	})
	first, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(first, bom) {
		t.Fatalf("BOM lost after the first sync: %q", first[:min(8, len(first))])
	}
	for i := 0; i < 2; i++ {
		out := withStdout(t, func() {
			if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
				t.Fatalf("idle sync %d: %v", i, err)
			}
		})
		if strings.Contains(out, "wrote MCP entry") {
			t.Errorf("idle sync %d reports an MCP entry write:\n%s", i, out)
		}
		got, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, first) {
			t.Errorf("idle sync %d changed the config bytes", i)
		}
	}
	out := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run sync: %v", err)
		}
	})
	if strings.Contains(out, "would write MCP entry") {
		t.Errorf("idle dry-run reports an MCP entry write:\n%s", out)
	}
}

// #2711: a Codex config.toml saved with a UTF-8 BOM (some Windows editors) is
// merged with its BOM kept, so an idle sync reports no MCP entry write and
// leaves the bytes alone.
func TestSync_BOMCodexTOMLIdleSyncIsQuiet(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "solo")
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"codex"}, KnownKBs: []string{"one"},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	bom := []byte("\xef\xbb\xbf")
	if err := os.WriteFile(cfgPath, append(bom, []byte("model = \"x\"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}

	// The first sync adds the entry.
	withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatalf("first sync: %v", err)
		}
	})
	first, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(first, bom) {
		t.Fatalf("BOM lost after the first sync: %q", first[:min(8, len(first))])
	}
	for i := 0; i < 2; i++ {
		out := withStdout(t, func() {
			if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
				t.Fatalf("idle sync %d: %v", i, err)
			}
		})
		if strings.Contains(out, "wrote MCP entry") {
			t.Errorf("idle sync %d reports an MCP entry write:\n%s", i, out)
		}
		got, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, first) {
			t.Errorf("idle sync %d changed the config bytes", i)
		}
	}
	out := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run sync: %v", err)
		}
	})
	if strings.Contains(out, "would write MCP entry") {
		t.Errorf("idle dry-run reports an MCP entry write:\n%s", out)
	}
}

// #1169: sync reports "wrote MCP entry" only when the entry is actually written
// or modified, never when the configuration file is byte-identical.
func TestSync_UnchangedFileDoesNotReportMCPEntryWrite(t *testing.T) {
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "solo")
	})
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{
		ServerURL: srv.URL + "/mcp", ServerName: "cartographer",
		Agents: []string{"claude", "codex", "opencode"}, KnownKBs: []string{"one"},
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	// First sync: files do not exist yet, so entries are written.
	out1 := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatalf("first sync: %v", err)
		}
	})
	if !strings.Contains(out1, "wrote MCP entry cartographer") {
		t.Errorf("first sync should announce written MCP entry:\n%s", out1)
	}

	// Second sync: byte-identical files, so no MCP write line must be printed.
	out2 := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatalf("second sync: %v", err)
		}
	})
	if strings.Contains(out2, "wrote MCP entry") {
		t.Errorf("second sync reports MCP entry write although file is byte-identical:\n%s", out2)
	}

	// Dry-run on unchanged state: must also be quiet about MCP entry writes.
	out3 := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run sync: %v", err)
		}
	})
	if strings.Contains(out3, "would write MCP entry") {
		t.Errorf("dry-run sync reports would write MCP entry on unchanged state:\n%s", out3)
	}

	// Modified configuration (e.g. server mounts an additional KB, so entry changes): must report MCP entry write.
	srv2 := prefixAwareMCPServer(t, map[string]string{"one": "", "two": ""}, "sync_pull", func(kb string) string {
		return syncPullPayload(t, kb, "skill-"+kb)
	})
	defer srv2.Close()

	cfg.ServerURL = srv2.URL + "/mcp"
	cfg.KnownKBs = []string{"one", "two"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	out4 := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{DryRun: true}); err != nil {
			t.Fatalf("dry-run sync on modified state: %v", err)
		}
	})
	if !strings.Contains(out4, "would write MCP entry") {
		t.Errorf("dry-run sync should report would write MCP entry when entry changed:\n%s", out4)
	}

	out5 := withStdout(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatalf("sync on modified state: %v", err)
		}
	})
	if !strings.Contains(out5, "wrote MCP entry") {
		t.Errorf("sync should report wrote MCP entry when entry changed:\n%s", out5)
	}
}

// TestFetchMergedManifestRefusesUntrustedNamesAndPaths: the client does not
// trust an artifact name or a file path from the server; a non-canonical path,
// a duplicate after cleaning or a name that is not one segment is refused.
//
// A refused name stops the pull; a refused file path costs that artifact only
// (#2531): the manifest keeps it, with a warning, so that Apply refuses it.
func TestFetchMergedManifestRefusesUntrustedNamesAndPaths(t *testing.T) {
	cases := map[string]struct {
		name  string
		paths []string
		// artifactOnly: the path is refused per artifact, not for the pull.
		artifactOnly bool
	}{
		"dot-slash":  {"s", []string{"./SKILL.md"}, true},
		"dotdot":     {"s", []string{"a/../SKILL.md"}, true},
		"duplicates": {"s", []string{"SKILL.md", "./SKILL.md"}, true},
		"name-dot":   {".", []string{"SKILL.md"}, false},
		"name-sep":   {"a/b", []string{"SKILL.md"}, false},
	}
	for label, c := range cases {
		t.Run(label, func(t *testing.T) {
			var files []map[string]any
			var pf []contract.ArtifactFile
			for _, p := range c.paths {
				content := []byte("x")
				pf = append(pf, contract.ArtifactFile{Path: p, Content: content})
				files = append(files, map[string]any{"path": p, "content_b64": base64.StdEncoding.EncodeToString(content)})
			}
			body, _ := json.Marshal(map[string]any{"revision": "r", "artifacts": []map[string]any{{
				"kind": "skill", "name": c.name, "source": "kb:one",
				"content_hash": provisioning.ContentHashFiles(pf), "files": files,
			}}})
			srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(string) string { return string(body) })
			defer srv.Close()
			cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", KnownKBs: []string{"one"}}
			m, err := fetchMergedManifest(cfg)
			if c.artifactOnly {
				if err != nil || len(m.Artifacts) != 1 {
					t.Fatalf("err = %v, artifacts = %v, want the artifact kept for Apply to refuse", err, m.Artifacts)
				}
				return
			}
			if err == nil {
				t.Fatalf("accepted: %+v", m.Artifacts)
			}
		})
	}
}

// resolveProjectionSet is the one resolver sync and status share (D1656): a
// derived projection's SkipKinds leave an artifact out BEFORE requirements are
// judged, so a skill requiring a skipped hook is itself skipped.
func TestResolveProjectionSetDerivedSkipKinds(t *testing.T) {
	skill := contract.Artifact{Kind: "skill", Name: "s", Source: "kb:kb-a", Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: s\ndescription: d\nrequires: [hook:h]\n---\nb\n")}}}
	hook := contract.Artifact{Kind: "hook", Name: "h", Source: "kb:kb-a", Files: []contract.ArtifactFile{{Path: "hook.json", Content: []byte(`{"event":"Stop","command":"x"}`)}}}
	ps := []syncProjection{{Provider: "claude", Workspace: "/ws/r", Scope: contract.ScopeProject, Derived: true, SkipKinds: []string{"hook"}}}
	manifests := map[string]contract.Manifest{projectionKey(ps[0]): {Artifacts: []contract.Artifact{skill, hook}}}
	got := resolveProjectionSet(ps, manifests, contract.ProjectOptions{})[projectionKey(ps[0])]
	if len(got.Manifest.Artifacts) != 0 {
		t.Errorf("projected %v, want nothing", got.Manifest.Artifacts)
	}
	ps[0].SkipKinds = nil
	got = resolveProjectionSet(ps, manifests, contract.ProjectOptions{})[projectionKey(ps[0])]
	if len(got.Manifest.Artifacts) != 2 {
		t.Errorf("projected %d artifacts, want 2", len(got.Manifest.Artifacts))
	}
}

// Sync resolves every projection, the one it declines to apply included, as
// status does: a transient failure of one workspace must not flip the
// requirements of the others (D1656).
func TestResolveProjectionSetCountsEveryProjection(t *testing.T) {
	base := contract.Artifact{Kind: "skill", Name: "base", Source: "kb:kb-a", Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: base\ndescription: d\n---\nb\n")}}}
	need := contract.Artifact{Kind: "skill", Name: "need", Source: "kb:kb-a", Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: need\ndescription: d\nrequires: [skill:base]\n---\nb\n")}}}
	ps := []syncProjection{
		{Provider: "opencode", Workspace: "/ws", Scope: contract.ScopeProject, Derived: true},
		{Provider: "opencode", Workspace: "/ws/repo", Scope: contract.ScopeProject},
	}
	manifests := map[string]contract.Manifest{
		projectionKey(ps[0]): {Artifacts: []contract.Artifact{base}},
		projectionKey(ps[1]): {Artifacts: []contract.Artifact{need}},
	}
	got := resolveProjectionSet(ps, manifests, contract.ProjectOptions{})
	if n := len(got[projectionKey(ps[1])].Manifest.Artifacts); n != 1 {
		t.Errorf("the repo projection kept %d artifacts, want 1 (its requirement is met by the ancestor)", n)
	}
}

// The resolver's decisions are reported per provider (D1656): the lines keep the
// `[provider]` prefix, a dry run speaks in the conditional, and a client with
// nothing to report prints none of them.
func TestPrintApplySummary_DegradedSkippedUnverified(t *testing.T) {
	results := map[string]provisioning.AppliedResult{
		"crush": {
			Degraded:   []provisioning.DegradedNote{{Artifact: "agent/x", As: "skill/x"}},
			Skipped:    []provisioning.SkippedNote{{Artifact: "skill/y", Reason: "requires agent/x (skipped: strict_tools)"}},
			Unverified: []contract.Capability{"agent.delegate", "hook.Stop"},
		},
		"claude": {Written: []provisioning.ManagedFile{{Kind: "skill", Name: "a", Path: ".claude/skills/a/SKILL.md"}}},
	}
	real := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, false, nil) })
	for _, want := range []string{
		"[crush] degraded: agent/x -> skill/x\n",
		"[crush] skipped: skill/y requires agent/x (skipped: strict_tools)\n",
		"[crush] unverified: 2 capabilities (agent.delegate, hook.Stop)\n",
	} {
		if !strings.Contains(real, want) {
			t.Errorf("output = %q, want it to contain %q", real, want)
		}
	}
	if strings.Contains(real, "[claude] degraded") || strings.Contains(real, "[claude] skipped") || strings.Contains(real, "[claude] unverified") {
		t.Errorf("a client with nothing to report prints no such line: %q", real)
	}
	dry := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, true, nil) })
	for _, want := range []string{"[crush] would degrade: agent/x -> skill/x", "[crush] would skip: skill/y requires"} {
		if !strings.Contains(dry, want) {
			t.Errorf("dry run output = %q, want %q", dry, want)
		}
	}
}

// KB-derived names and cause chains reach a terminal: control runes are escaped
// and one field is capped.
func TestPrintApplySummary_ReportLinesAreSanitised(t *testing.T) {
	long := strings.Repeat("é", 10000)
	results := map[string]provisioning.AppliedResult{
		"crush": {
			Degraded: []provisioning.DegradedNote{{Artifact: "agent/a\x1b[2Jb", As: "skill/a\x1b]0;pwn\x07"}},
			Skipped:  []provisioning.SkippedNote{{Artifact: "skill/y", Reason: "requires unreadable: " + long}},
		},
	}
	out := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, false, nil) })
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("control runes reached the output: %q", out)
	}
	for _, want := range []string{`agent/a\x1b[2Jb`, `skill/a\x1b]0;pwn\x07`} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want escaped %q", out, want)
		}
	}
	if len(out) > 1000 || !strings.Contains(out, "...") {
		t.Errorf("a 10k-rune reason must be capped, got %d bytes", len(out))
	}
}

// A sync with no connected provider still enumerates the server's KBs: the
// plugin retirement returns early only when it removed the last provider.
func TestSyncWithoutProvidersStillEnumeratesKBs(t *testing.T) {
	var health atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			health.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "kbs": []map[string]any{{"name": "one"}}})
			return
		}
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	_, _ = runSync(dir, cfg, syncOptions{})
	if health.Load() == 0 {
		t.Error("a sync with no providers returned before it enumerated the KBs")
	}
}

// A warning built on several lines keeps its lines on the terminal, and what a
// reason carries is still escaped (#1786).
func TestPrintApplySummary_UnresolvedPlaceholderWarningKeepsItsLines(t *testing.T) {
	results := map[string]provisioning.AppliedResult{
		"claude": {
			NewLock: provisioning.Lock{UnresolvedPlaceholders: map[string]string{
				"repo:x": "no clone \x1b[31mfound",
			}},
		},
	}
	out := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, false, nil) })
	if strings.Contains(out, `\n`) {
		t.Errorf("output = %q, want no literal \\n", out)
	}
	if n := strings.Count(out, "\n"); n < 4 {
		t.Errorf("output = %q, want the warnings on separate lines (got %d)", out, n)
	}
	if strings.Contains(out, "\x1b") || !strings.Contains(out, `\x1b`) {
		t.Errorf("output = %q, want the ESC escaped", out)
	}
	if !strings.Contains(out, "\n      run: cartographer paths set repo:x \"<folder>\"\n") {
		t.Errorf("output = %q, want the fix line on its own line", out)
	}
}

// A descriptor skipped for an unresolved placeholder is reported by name with
// its keys, never as unsupported, and the generic warning does not say its key
// is left verbatim (#2561).
func TestPrintApplySummary_MCPSkippedForUnresolvedPlaceholder(t *testing.T) {
	results := map[string]provisioning.AppliedResult{
		"claude": {
			MCPSkipped: []provisioning.MCPSkip{{
				Artifact: contract.Artifact{Kind: "mcp", Name: "srv", Source: "kb:kb-a"},
				Keys:     []string{"repo:srv"},
			}},
			MCPOnlyUnresolved: []string{"repo:srv"},
			NewLock:           provisioning.Lock{UnresolvedPlaceholders: map[string]string{"repo:srv": "no clone found"}},
		},
	}
	out := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, false, nil) })
	if !strings.Contains(out, "mcp/srv") || !strings.Contains(out, "repo:srv") || !strings.Contains(out, "skipped until they resolve") {
		t.Errorf("the skipped descriptor is not named with its key: %q", out)
	}
	// AC-missing-local-path-5
	if !strings.Contains(out, "(cartographer paths list); run cartographer paths set repo:srv \"<folder>\", then cartographer sync") {
		t.Errorf("the skipped line must carry the command: %q", out)
	}
	if strings.Contains(out, "unsupported") || strings.Contains(out, "left verbatim") {
		t.Errorf("output = %q, want no unsupported line and no left verbatim", out)
	}
}

// Past three keys the skipped line carries no command, only `paths list`.
func TestPrintApplySummary_MCPSkippedWithFourKeys(t *testing.T) {
	keys := []string{"path:a", "path:b", "path:c", "path:d"}
	results := map[string]provisioning.AppliedResult{"claude": {
		MCPSkipped: []provisioning.MCPSkip{{
			Artifact: contract.Artifact{Kind: "mcp", Name: "srv", Source: "kb:kb-a"},
			Keys:     keys,
		}},
		MCPOnlyUnresolved: keys,
	}}
	out := withStdout(t, func() { printApplySummary(os.Stdout, t.TempDir(), results, false, nil) })
	// AC-missing-local-path-5
	if !strings.Contains(out, "path:d; the entry is skipped until they resolve (cartographer paths list)\n") || strings.Contains(out, "paths set") {
		t.Errorf("four keys: the line must name `paths list` and no command: %q", out)
	}
}

// A key unresolved at the previous sync changes neither the exit code nor the
// lock of the next one.
func TestCmdSync_StillUnresolvedKeyKeepsExitCodeAndLock(t *testing.T) {
	content := []byte("---\nname: cites\ndescription: test\n---\nRead {{path:x}}.\n")
	payload, err := json.Marshal(map[string]any{"revision": "r", "artifacts": []map[string]any{{
		"kind": "skill", "name": "cites", "source": "kb:alpha",
		"content_hash": provisioning.ContentHashFiles([]contract.ArtifactFile{{Path: "SKILL.md", Content: content}}),
		"files":        []map[string]any{{"path": "SKILL.md", "content_b64": base64.StdEncoding.EncodeToString(content)}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","version":"9","kbs":[{"name":"alpha"}]}`))
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": string(payload)}},
		}})
	}))
	defer srv.Close()
	home := t.TempDir()
	setHome(t, home)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	sync := func() (code int, out, lock string) {
		out = withStdout(t, func() { withStderr(t, func() { code = cmdSync(nil) }) })
		data, err := os.ReadFile(lockFilePath(home))
		if err != nil {
			t.Fatal(err)
		}
		return code, out, string(data)
	}
	firstCode, first, firstLock := sync()
	secondCode, second, secondLock := sync()
	if !strings.Contains(first, "cartographer paths set path:x \"<folder>\"") || strings.Contains(second, "paths set") || !strings.Contains(second, "1 placeholder(s) not resolved") {
		t.Fatalf("want the detail once, then the summary line:\n%s\n%s", first, second)
	}
	// AC-missing-local-path-4
	if firstCode != 0 || secondCode != firstCode {
		t.Errorf("exit codes = %d, %d, want 0 both", firstCode, secondCode)
	}
	if secondLock != firstLock {
		t.Errorf("the lock changed:\n%s\n%s", firstLock, secondLock)
	}
}

// A key outside the grammar gets no `paths set`, which would refuse it.
func TestSkippedKeysAdvice_InvalidKeyAsksToRename(t *testing.T) {
	got := skippedKeysAdvice([]string{"path:a|b"})
	if strings.Contains(got, "paths set") || !strings.Contains(got, `rename the key "path:a|b" in the KB`) {
		t.Errorf("advice = %q", got)
	}
}

// The real sync path: the server lists repo:srv among the manifest's
// placeholders because the descriptor itself cites it, and an approved
// descriptor skipped for it must still not make the summary say the key is left
// verbatim (#2561).
func TestMaterializeForProviders_MCPOnlyUnresolvedKeyIsNotLeftVerbatim(t *testing.T) {
	dir := t.TempDir()
	content := []byte(`{"type":"stdio","command":"srv-bin","args":["{{repo:srv}}"]}`)
	a := contract.Artifact{
		Kind: "mcp", Name: "srv", Source: "kb:kb-a", ContentHash: "h1",
		Files: []contract.ArtifactFile{{Path: "srv.json", Content: content}},
	}
	m := contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{a}, Placeholders: map[string][]string{"repo:srv": {"kb-a"}}}
	entries, _ := provisioning.ApprovalBindingEntries(a, provisioning.ApplyOptions{ExpandPlaceholders: true})
	key := "kb:kb-a\x00srv"
	approved := map[string]string{key: "h1"}
	if b := contract.PlaceholderBinding(entries); b != "" {
		approved[key+provisioning.PathBindingKeySuffix] = b
		approved[key+provisioning.PathTargetsKeySuffix] = provisioning.EncodeBindingTargets(entries)
	}
	results, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", true, false, portabilityOptions{}, nil, approved)
	if err != nil {
		t.Fatalf("materializeForProviders: %v", err)
	}
	out := withStdout(t, func() { printApplySummary(os.Stdout, dir, results, true, nil) })
	if !strings.Contains(out, "mcp/srv") || !strings.Contains(out, "repo:srv") {
		t.Fatalf("the skipped descriptor is not named: %q", out)
	}
	if strings.Contains(out, "left verbatim") || strings.Contains(out, "unsupported") {
		t.Errorf("output = %q, want no left verbatim and no unsupported", out)
	}
}

// A lockfile entry whose path leaves the client directory is ignored on read
// and sync says so on stderr, naming the provider and the path (#1824).
func TestMaterializeForProviders_ReportsDroppedLockEntry(t *testing.T) {
	dir := t.TempDir()
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": {
		Provider: "claude",
		Managed:  []provisioning.ManagedFile{{Kind: "skill", Name: "planted", Path: "../planted.txt"}},
	}}}
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	opts := portabilityOptions{Streams: syncStreams{Err: &stderr}}
	if _, err := materializeForProviders(uniformManifests(kbSkillManifest(), []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", true, false, opts, nil); err != nil {
		t.Fatalf("materializeForProviders: %v", err)
	}
	out := stderr.String()
	if !strings.Contains(out, "claude") || !strings.Contains(out, "../planted.txt") || !strings.Contains(out, "ignored") {
		t.Errorf("stderr does not report the dropped entry: %q", out)
	}
}

// The feedback mode of sync_pull: absent is github, a mode decodes, and across
// KBs off wins over custom wins over github.
func TestPulledManifestFeedbackMode(t *testing.T) {
	var none, off pulledManifestJSON
	if err := json.Unmarshal([]byte(`{"revision":"r","artifacts":[]}`), &none); err != nil || none.Feedback != nil {
		t.Fatalf("an older server sends no feedback field: %+v %v", none, err)
	}
	if err := json.Unmarshal([]byte(`{"revision":"r","artifacts":[],"feedback":{"destination":"off"}}`), &off); err != nil || off.Feedback == nil || off.Feedback.Destination != "off" {
		t.Fatalf("feedback.destination did not decode: %+v %v", off, err)
	}
	for _, tc := range []struct{ a, b, want string }{
		{"", "", ""}, {"", "custom", "custom"}, {"custom", "", "custom"}, {"custom", "off", "off"}, {"off", "custom", "off"}, {"off", "", "off"},
	} {
		if got := mergeFeedbackMode(tc.a, tc.b); got != tc.want {
			t.Errorf("mergeFeedbackMode(%q,%q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
}

// The feedback mode is selected per projection from the KBs it reads: a KB
// whose pull failed (absent from the map) never downgrades the block of a
// projection bound to the others.
func TestFeedbackForProjection_PartialFailureDoesNotDowngrade(t *testing.T) {
	cs := candidateSet{FeedbackModes: map[string]string{"kb-a": "off"}} // kb-b's pull failed: no entry
	cfg := &clientconfig.Config{KnownKBs: []string{"kb-a", "kb-b"}, Clients: map[string]clientconfig.ClientBinding{
		"codex": {KBs: []string{"kb-b"}}, "claude": {KBs: []string{"kb-a"}},
	}}
	if got := cs.feedbackForProjection(cfg, syncProjection{Provider: "claude"}); got != "off" {
		t.Errorf("a projection bound to the KB that said off = %q, want off", got)
	}
	if got := cs.feedbackForProjection(cfg, syncProjection{Provider: "codex"}); got != "" {
		t.Errorf("a projection bound only to the failed KB reads nothing from it: %q", got)
	}
	both := &clientconfig.Config{KnownKBs: []string{"kb-a", "kb-b"}}
	cs.FeedbackModes["kb-b"] = "custom"
	if got := cs.feedbackForProjection(both, syncProjection{Provider: "claude"}); got != "off" {
		t.Errorf("off wins over custom, got %q", got)
	}
	if got := cs.feedbackForProjection(both, syncProjection{Provider: "claude", BundleOnly: true}); got != "" {
		t.Errorf("bundle-only = %q", got)
	}
}

func approvalWirePulled(t *testing.T, kind, source, approval string) pulledArtifactJSON {
	t.Helper()
	files := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: x\ndescription: d\n---\nBody.\n")},
		{Path: "run.sh", Content: []byte("echo hi\n"), Executable: true},
	}
	pf := make([]pulledFileJSON, len(files))
	for i, f := range files {
		pf[i] = pulledFileJSON{Path: f.Path, ContentB64: base64.StdEncoding.EncodeToString(f.Content), Executable: f.Executable}
	}
	return pulledArtifactJSON{Kind: kind, Name: "x", Source: source, ContentHash: provisioning.ContentHashFiles(files), ApprovalHash: approval, Files: pf}
}

// AC-approval-scope-7: the client recomputes the approval hash and never trusts the field.
func TestDecodePulledArtifactRecomputesApprovalHash(t *testing.T) {
	var issues []string
	good := approvalWirePulled(t, "skill", "kb:kb-a", "")
	want := contract.ApprovalHashFiles("skill", []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: x\ndescription: d\n---\nBody.\n")},
		{Path: "run.sh", Content: []byte("echo hi\n"), Executable: true},
	})
	if want == "" {
		t.Fatal("no approval hash for a skill")
	}
	for name, sent := range map[string]string{
		"empty":        "",
		"other scheme": "v0:" + strings.Repeat("f", 64),
		"correct":      want,
	} {
		pa := good
		pa.ApprovalHash = sent
		art, err := decodePulledArtifact(pa, &issues)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if art.ApprovalHash != want {
			t.Errorf("%s: approval hash %q, want the recomputed %q", name, art.ApprovalHash, want)
		}
	}
	pa := good
	pa.ApprovalHash = "v1:" + strings.Repeat("0", 64)
	if _, err := decodePulledArtifact(pa, &issues); err == nil || !strings.Contains(err.Error(), "approval hash mismatch") {
		t.Fatalf("a wrong value of the client's scheme must be refused, got %v", err)
	}
}

// AC-approval-scope-9: a field sent for a bundle or instructions artifact is ignored.
func TestDecodePulledArtifactIgnoresApprovalHashWhereThereIsNone(t *testing.T) {
	var issues []string
	bogus := "v1:" + strings.Repeat("0", 64)
	bundle := approvalWirePulled(t, "skill", "bundle", bogus)
	art, err := decodePulledArtifact(bundle, &issues)
	if err != nil || art.ApprovalHash != "" {
		t.Errorf("bundle: %q, %v", art.ApprovalHash, err)
	}
	instr := approvalWirePulled(t, "instructions", "kb:kb-a", bogus)
	art, err = decodePulledArtifact(instr, &issues)
	if err != nil || art.ApprovalHash != "" {
		t.Errorf("instructions: %q, %v", art.ApprovalHash, err)
	}
}

// The declaration the lock holds for an unresolved key reaches the question of
// the sync warning.
func TestUnresolvedAcross_DeclarationReachesTheQuestion(t *testing.T) {
	results := map[string]provisioning.AppliedResult{"claude": {NewLock: provisioning.Lock{
		UnresolvedPlaceholders: map[string]string{"path:x": "no entry"},
		PlaceholderDecls:       map[string]contract.PathDecl{"path:x": {Description: "Shared contracts"}},
	}}}
	unresolved, fresh, decls := unresolvedAcross(results, nil)
	if decls["path:x"].Description != "Shared contracts" {
		t.Errorf("decls = %v", decls)
	}
	w := provisioning.UnresolvedPlaceholdersWarningMCP(unresolved, fresh, nil, decls)
	if !strings.Contains(w, `"Shared contracts"`) {
		t.Errorf("warning lacks the description:\n%s", w)
	}
}
