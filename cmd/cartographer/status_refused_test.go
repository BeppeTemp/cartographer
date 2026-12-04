package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// statusWithRefusedSkill runs `status` against a KB that ships one skill with
// a file path the client refuses. staleLock makes the lock's revision differ,
// which is drift of its own.
func statusWithRefusedSkill(t *testing.T, badPath string, staleLock bool, args ...string) (int, string) {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	if err := clientconfig.Save(home, &clientconfig.Config{ServerURL: "https://cartographer.example/mcp", Agents: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	files := []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("# bad")}, {Path: badPath, Content: []byte("aux")}}
	served := contract.Manifest{Revision: "rev1", Artifacts: []contract.Artifact{
		{Kind: "skill", Name: "bad", Source: "kb:one", ContentHash: provisioning.ContentHashFiles(files), Signed: true, Files: files},
	}}
	appliedRev := provisioning.FilterForProvider(served, configurator.ProviderClaudeCode).Revision
	if staleLock {
		appliedRev = "stale-" + appliedRev
	}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {Provider: "claude", AppliedRevision: appliedRev},
	}}); err != nil {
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
	var code int
	out := withStdout(t, func() { code = cmdStatus(args) })
	return code, out
}

// #2540: a skill the client refuses is named, not reported as drift, and
// changes neither the state nor the exit code.
func TestStatus_RefusedSkillIsNotDrift(t *testing.T) {
	code, out := statusWithRefusedSkill(t, "references/aux.md", false)
	if code != 0 {
		t.Errorf("exit = %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "[claude] in-sync") || strings.Contains(out, "drift") {
		t.Errorf("not in sync:\n%s", out)
	}
	if strings.Contains(out, "+ skill/bad") {
		t.Errorf("listed as pending:\n%s", out)
	}
	want := `refused skill/bad [kb:one]: invalid file path "references/aux.md"; delete that file in the KB with artifact_delete, or rename it with git in the KB's repository`
	if !strings.Contains(out, want) {
		t.Errorf("missing %q:\n%s", want, out)
	}
}

func TestStatus_RefusedSkillJSON(t *testing.T) {
	code, out := statusWithRefusedSkill(t, "references/aux.md", false, "--output", "json")
	if code != 0 {
		t.Errorf("exit = %d", code)
	}
	var got struct {
		State     string `json:"state"`
		Providers []struct {
			Name    string          `json:"name"`
			State   string          `json:"state"`
			Added   json.RawMessage `json:"added"`
			Refused []struct {
				Kind, Name, Source, Reason, Remedy string
			} `json:"refused"`
		} `json:"providers"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, p := range got.Providers {
		if p.Name != "claude" {
			continue
		}
		found = true
		if p.State != "in_sync" || p.Added != nil || len(p.Refused) != 1 {
			t.Fatalf("provider = %+v", p)
		}
		r := p.Refused[0]
		if r.Kind != "skill" || r.Name != "bad" || r.Source != "kb:one" || !strings.Contains(r.Reason, "references/aux.md") || !strings.Contains(r.Remedy, "artifact_delete") {
			t.Errorf("refused = %+v", r)
		}
	}
	if !found {
		t.Fatalf("no claude provider:\n%s", out)
	}
}

// No refused artifact: the key is absent.
func TestStatus_NoRefusedKeyWhenEmpty(t *testing.T) {
	_, out := statusWithRefusedSkill(t, "references/ok.md", false, "--output", "json")
	if strings.Contains(out, `"refused"`) {
		t.Errorf("refused key present:\n%s", out)
	}
}

// Something else that differs is still drift, and the refused line stays.
func TestStatus_RefusedSkillBesideRealDriftStillDrifts(t *testing.T) {
	code, out := statusWithRefusedSkill(t, "references/aux.md", true)
	if code != 1 {
		t.Errorf("exit = %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, "drift (manifest") || strings.Contains(out, "+ skill/bad") || !strings.Contains(out, "refused skill/bad [kb:one]") {
		t.Errorf("output:\n%s", out)
	}
}

// A control character in the path: the artifact tools refuse it, so the remedy
// is git in the KB's repository, in status and in the sync warning alike.
func TestRefusedFileReason_ControlCharacterRemedyIsGit(t *testing.T) {
	bad := "references/a\x01b.md"
	_, err := provisioning.RefusedFilePath([]contract.ArtifactFile{{Path: "SKILL.md"}, {Path: bad}})
	if err == nil {
		t.Fatal("a control character in a path is accepted")
	}
	reason, remedy := refusedFileReason(bad, err)
	if !strings.Contains(remedy, "with git in the KB's repository") || strings.Contains(remedy, "artifact_delete") {
		t.Errorf("remedy = %q", remedy)
	}
	if strings.ContainsRune(reason, 1) {
		t.Errorf("reason holds a raw control character: %q", reason)
	}
	_, plain := refusedFileReason("references/aux.md", err)
	if !strings.Contains(plain, "with artifact_delete, or rename it with git") {
		t.Errorf("remedy = %q", plain)
	}
}

func TestSync_RefusedControlCharacterPathWarningNamesGit(t *testing.T) {
	srv := syncPullServer(t, func(kb string) (string, bool) {
		if kb != "one" {
			return `{"revision":"r","artifacts":[]}`, false
		}
		return refusedPathPayload(t, "references/a\x01b.md"), false
	})
	defer srv.Close()
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	stderr := withStderr(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(stderr, "skill/bad not installed") || !strings.Contains(stderr, "with git in the KB's repository") || strings.Contains(stderr, "artifact_delete") {
		t.Errorf("warning:\n%s", stderr)
	}
}

// #2540: connect's first sync prints the pull's warning with its remedy once,
// not only the apply-time line without it.
func TestConnect_RefusedSkillPrintsTheRemedyOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "kbs": []map[string]any{{"name": "one"}}, "mount_mode": "routed", "routed_path": "/mcp/routed"})
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": refusedPathPayload(t, "references/aux.md")}}}})
	}))
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	var stderr string
	withStdout(t, func() {
		stderr = withStderr(t, func() {
			res, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"all"}})
			if err != nil {
				t.Fatal(err)
			}
			printConnectResult(dir, []string{"claude"}, connectOptions{}, res)
		})
	})
	if strings.Contains(stderr, "provisioning: invalid artifact file") {
		t.Errorf("the apply-time duplicate without the remedy is printed:\n%s", stderr)
	}
	if n := strings.Count(stderr, "delete that file in the KB with artifact_delete, or rename it with git"); n != 1 {
		t.Errorf("remedy printed %d times, want once:\n%s", n, stderr)
	}
}

// The pull issue behind a refused skill is not repeated as "not in the
// catalogue": the refused line carries it.
func TestStatus_RefusedSkillIsNotAlsoNotInTheCatalogue(t *testing.T) {
	got := withoutRefusedIssues(
		[]string{"skill/bad not installed: x; y", "kb-a: skill/bad not installed: x; y", "skill/other not installed: z"},
		[]providerStatus{{Refused: []statusRefused{{Kind: "skill", Name: "bad"}}}})
	if len(got) != 1 || got[0] != "skill/other not installed: z" {
		t.Errorf("got %v", got)
	}
}
