package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/sops"
)

// Fake, non-secret markers: one per stored secret.
const (
	bindTeamValue  = "fake-team-marker"
	bindOtherValue = "fake-other-marker"
)

// bindDeps is mcpexec.Deps over the in-process server, as the person who
// approved the descriptor.
type bindDeps struct {
	s        *Server
	p        auth.Principal
	approved string
	binding  string
}

func (d bindDeps) Call(_ context.Context, tool string, args map[string]any) (string, error) {
	raw, _ := json.Marshal(args)
	res := d.s.callTool(auth.ContextWithPrincipal(context.Background(), d.p), tool, raw)
	if res.IsError {
		return "", errors.New(resultText(res))
	}
	return resultText(res), nil
}
func (d bindDeps) Approved(string, string) (string, bool) { return d.approved, d.approved != "" }
func (d bindDeps) ApprovedBinding(string, string) string  { return d.binding }
func (d bindDeps) Environ() []string                      { return []string{"HOME=/h"} }

const bindConceptFile = "---\ntype: Service\ntitle: GH\nsecret_refs:\n  - API_TOKEN=secrets/team.sops.yaml#/token\n---\n# GH\nbody\n"

// bindWorld is a KB with two stored secrets, a service concept citing one of
// them and a descriptor citing the concept.
func bindWorld(t *testing.T, desc string) (*kb.KB, bindDeps) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake sops")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nf=\nwhile [ $# -gt 0 ]; do [ \"$1\" = --filename-override ] && f=\"$2\"; shift; done\n" +
		"case \"$f\" in\n" +
		"  secrets/team.sops.yaml) printf 'token: " + bindTeamValue + "\\n' ;;\n" +
		"  secrets/other.sops.yaml) printf 'root: " + bindOtherValue + "\\n' ;;\n" +
		"  *) exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "sops"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := setupServiceTestKB(t, "/age/key")
	k.AuthName = "kb-a"
	for f, key := range map[string]string{"team.sops.yaml": "token", "other.sops.yaml": "root"} {
		if err := os.WriteFile(filepath.Join(k.Root, "secrets", f), []byte(key+": ENC[AES256_GCM,data:x,type:str]\nsops: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(k.DataRoot(), "ops"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "ops", "svc-gh.md"), []byte(bindConceptFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "ops", "svc-other.md"),
		[]byte("---\ntype: Service\ntitle: Other\nsecret_refs:\n  - API_TOKEN=secrets/other.sops.yaml#/root\n---\n# Other\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	forwardLinks(t, k, "ops/svc-gh", "ops/svc-other")
	if err := os.MkdirAll(filepath.Join(k.Root, "mcp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.Root, "mcp", "gh.json"), []byte(desc), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	s.SetKBName("kb-a")
	owner := auth.Principal{ID: "alice", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true}}}}
	d := bindDeps{s: s, p: owner, approved: contract.HashArtifactFiles([]contract.ArtifactFile{{Path: "gh.json", Content: []byte(desc)}})}
	spec, err := contract.ParseMCPServerSpec("gh", []byte(desc))
	if err != nil {
		t.Fatal(err)
	}
	// What `cartographer approve mcp` does: ask the targets, bind them.
	targets, err := mcpexec.Targets(context.Background(), d, "kb-a", spec.SecretRefList())
	if err != nil {
		t.Fatal(err)
	}
	d.binding = contract.SecretBinding(targets)
	return k, d
}

func (d bindDeps) call(p auth.Principal, tool string, args map[string]any) ToolResult {
	raw, _ := json.Marshal(args)
	return d.s.callTool(auth.ContextWithPrincipal(context.Background(), p), tool, raw)
}

func (d bindDeps) patchRefs(t *testing.T, p auth.Principal, id string, refs []string) ToolResult {
	t.Helper()
	rd := d.call(p, "concept_read", map[string]any{"id": id})
	if rd.IsError {
		t.Fatalf("concept_read: %s", resultText(rd))
	}
	var meta struct {
		ContentHash string `json:"content_hash"`
	}
	_ = json.Unmarshal([]byte(resultText(rd)), &meta)
	return d.call(p, "concept_patch", map[string]any{"id": id, "if_match": meta.ContentHash, "frontmatter": map[string]any{"secret_refs": refs}})
}

func bindEnv(l *mcpexec.Launch, k string) string {
	for i := len(l.Env) - 1; i >= 0; i-- {
		if kk, v, ok := strings.Cut(l.Env[i], "="); ok && kk == k {
			return v
		}
	}
	return ""
}

const bindEnvDesc = `{"type":"stdio","command":"gh-mcp","env":{"GITHUB_TOKEN":"${secret:ops/svc-gh#API_TOKEN}"}}`
const bindHeaderDesc = `{"type":"http","url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer ${secret:ops/svc-gh#API_TOKEN}"}}`

// secret_resolve with targets names where each reference points, with the value
// only on reveal; a name served by the legacy secrets_source is a target too.
func TestSecretResolveReportsTargets(t *testing.T) {
	k, d := bindWorld(t, bindEnvDesc)
	res := d.call(d.p, "secret_resolve", map[string]any{"concept_id": "ops/svc-gh", "targets": true})
	var m map[string]struct{ Target, Value string }
	if err := json.Unmarshal([]byte(resultText(res)), &m); err != nil || m["API_TOKEN"].Target != "secrets/team.sops.yaml#/token" || m["API_TOKEN"].Value != "" {
		t.Fatalf("not revealed: %v %s", err, resultText(res))
	}
	res = d.call(d.p, "secret_resolve", map[string]any{"concept_id": "ops/svc-gh", "targets": true, "reveal": true})
	m = nil
	if err := json.Unmarshal([]byte(resultText(res)), &m); err != nil || m["API_TOKEN"].Value != bindTeamValue {
		t.Fatalf("revealed: %v %s", err, resultText(res))
	}
	legacy := "---\ntype: Service\ntitle: Legacy\nsecrets_source: secrets/team.sops.yaml\n---\n# L\nbody\n"
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "ops", "svc-legacy.md"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	res = d.call(d.p, "secret_resolve", map[string]any{"concept_id": "ops/svc-legacy", "targets": true, "reveal": true})
	m = nil
	if err := json.Unmarshal([]byte(resultText(res)), &m); err != nil || m["token"].Target != "secrets/team.sops.yaml#token" || m["token"].Value != bindTeamValue {
		t.Fatalf("legacy secrets_source: %v %s", err, resultText(res))
	}
	// Without targets the answer keeps its NAME=value lines.
	res = d.call(d.p, "secret_resolve", map[string]any{"concept_id": "ops/svc-gh", "reveal": true})
	if resultText(res) != "API_TOKEN="+bindTeamValue {
		t.Fatalf("plain answer changed: %q", resultText(res))
	}
}

func TestDeclaredTargetsNameSopsAndHookTargets(t *testing.T) {
	got := declaredTargets(
		[]sops.SecretRef{{Name: "A", SOPSFile: "secrets/x.sops.yaml", SOPSKey: "/k"}},
		[]hooks.SecretRef{{Name: "B", Hook: "vault/main", Key: "kv/prod"}})
	if got["A"] != "secrets/x.sops.yaml#/k" || got["B"] != "hook:vault/main#kv/prod" {
		t.Fatalf("targets = %v", got)
	}
}

// An approved descriptor keeps launching while its names point where they did
// (and with a rotated value), and stops when a writer with secrets authority
// repoints a name or moves another concept onto the cited id, for env and
// header placements alike.
func TestApprovedLaunchFollowsTheBoundTargets(t *testing.T) {
	for name, desc := range map[string]string{"env": bindEnvDesc, "header": bindHeaderDesc} {
		t.Run(name, func(t *testing.T) {
			_, d := bindWorld(t, desc)
			l, err := mcpexec.Resolve(context.Background(), d, "kb-a/gh")
			if err != nil {
				t.Fatalf("approved launch: %v", err)
			}
			_ = l
			// Repointed to another stored secret, same name and descriptor.
			if res := d.patchRefs(t, d.p, "ops/svc-gh", []string{"API_TOKEN=secrets/other.sops.yaml#/root"}); res.IsError {
				t.Fatalf("owner repoint: %s", resultText(res))
			}
			if _, err := mcpexec.Resolve(context.Background(), d, "kb-a/gh"); err == nil || !strings.Contains(err.Error(), "secret references changed; approve again") {
				t.Fatalf("repointed: %v", err)
			}
			// Pointing it back restores the approved targets.
			if res := d.patchRefs(t, d.p, "ops/svc-gh", []string{"API_TOKEN=secrets/team.sops.yaml#/token"}); res.IsError {
				t.Fatalf("owner restore: %s", resultText(res))
			}
			if _, err := mcpexec.Resolve(context.Background(), d, "kb-a/gh"); err != nil {
				t.Fatalf("restored: %v", err)
			}
			// Another concept moved onto the cited id.
			if res := d.call(d.p, "concept_move", map[string]any{"source_id": "ops/svc-gh", "target_id": "ops/svc-gh-old"}); res.IsError {
				t.Fatalf("move away: %s", resultText(res))
			}
			if res := d.call(d.p, "concept_move", map[string]any{"source_id": "ops/svc-other", "target_id": "ops/svc-gh"}); res.IsError {
				t.Fatalf("move: %s", resultText(res))
			}
			if _, err := mcpexec.Resolve(context.Background(), d, "kb-a/gh"); err == nil || !strings.Contains(err.Error(), "secret references changed") {
				t.Fatalf("moved concept: %v", err)
			}
		})
	}
}

// A token with write rules scoped to maps, journals or types, or with secrets:
// none, cannot change where a name points; it still edits the rest.
func TestScopedWriterCannotWriteSecretRefs(t *testing.T) {
	_, d := bindWorld(t, bindEnvDesc)
	for name, perm := range map[string]auth.Permission{
		"map-scoped":  {KB: "kb-a", Write: true, Maps: []string{"ops"}},
		"type-scoped": {KB: "kb-a", Write: true, Types: []string{"Service"}},
		"none":        {KB: "kb-a", Write: true, NoSecrets: true},
	} {
		p := auth.Principal{ID: "mallory", Policy: auth.Policy{Permissions: []auth.Permission{perm}}}
		res := d.patchRefs(t, p, "ops/svc-gh", []string{"API_TOKEN=secrets/other.sops.yaml#/root"})
		if !res.IsError || !strings.Contains(resultText(res), "secrets_restricted") {
			t.Errorf("%s: secret_refs write: %q", name, resultText(res))
		}
		res = d.call(p, "concept_patch", map[string]any{"id": "ops/svc-gh", "frontmatter": map[string]any{"secrets_source": "secrets/other.sops.yaml"}})
		if !res.IsError || !strings.Contains(resultText(res), "secrets_restricted") {
			t.Errorf("%s: secrets_source write: %q", name, resultText(res))
		}
	}
	if _, err := mcpexec.Resolve(context.Background(), d, "kb-a/gh"); err != nil {
		t.Fatalf("refused writes changed the approved launch: %v", err)
	}
}

// A token with no secrets authority may not move, archive or supersede a
// concept that holds secret_refs or secrets_source, though the call never names
// the field; a concept without them is unaffected.
func TestSecretCarryingToolsAreGatedOnTheStoredFrontmatter(t *testing.T) {
	k, _ := bindWorld(t, bindEnvDesc)
	scoped := auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true, Maps: []string{"ops", "manutenzione"}}}}
	none := auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true, NoSecrets: true}}}
	legacy := "---\ntype: Service\ntitle: Legacy\nsecrets_source: secrets/team.sops.yaml\n---\n# L\nbody\n"
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "ops", "svc-legacy.md"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		policy auth.Policy
		tool   string
		args   string
	}{
		{scoped, "concept_move", `{"source_id":"ops/svc-gh","target_id":"ops/svc-moved","rewrite_links":false}`},
		{scoped, "concept_move", `{"moves":[{"source_id":"ops/svc-legacy","target_id":"ops/svc-moved"}],"rewrite_links":false}`},
		{none, "concept_move", `{"source_id":"ops/svc-gh","target_id":"ops/svc-moved"}`},
		{none, "concept_archive", `{"id":"ops/svc-gh"}`},
		{scoped, "supersede", `{"source_id":"ops/svc-gh","target_id":"ops/svc-other"}`},
	}
	for _, c := range cases {
		if err := authorizeTool(c.policy, k, "kb-a", c.tool, []byte(c.args)); err == nil || !strings.Contains(err.Error(), "secrets_restricted") {
			t.Errorf("%s %s: %v, want secrets_restricted", c.tool, c.args, err)
		}
	}
	for _, c := range []struct{ tool, args string }{
		{"concept_move", `{"source_id":"manutenzione/test-runbook","target_id":"manutenzione/moved","rewrite_links":false}`},
		{"supersede", `{"source_id":"manutenzione/test-runbook","target_id":"ops/svc-other"}`},
	} {
		if err := authorizeTool(scoped, k, "kb-a", c.tool, []byte(c.args)); err != nil && strings.Contains(err.Error(), "secrets_restricted") {
			t.Errorf("%s of a concept with no secret field: %v", c.tool, err)
		}
	}
	// A whole-KB writer with secrets authority is not restricted.
	owner := auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true}}}
	if err := authorizeTool(owner, k, "kb-a", "concept_move", []byte(cases[0].args)); err != nil && strings.Contains(err.Error(), "secrets_restricted") {
		t.Errorf("owner: %v", err)
	}
}
