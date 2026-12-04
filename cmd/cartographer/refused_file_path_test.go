package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// refusedPathPayload is a KB with two skills: "good", and "bad" which carries a
// file path the client refuses (#2531).
func refusedPathPayload(t *testing.T, badPath string) string {
	t.Helper()
	mk := func(name string, files []contract.ArtifactFile) map[string]any {
		var fs []map[string]any
		for _, f := range files {
			fs = append(fs, map[string]any{"path": f.Path, "content_b64": base64.StdEncoding.EncodeToString(f.Content)})
		}
		return map[string]any{"kind": "skill", "name": name, "source": "kb:one", "content_hash": provisioning.ContentHashFiles(files), "files": fs}
	}
	body, err := json.Marshal(map[string]any{
		"revision": "rev-one",
		"artifacts": []map[string]any{
			mk("good", []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("# good")}}),
			mk("bad", []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("# bad")}, {Path: badPath, Content: []byte("aux")}}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// #2531: a file path the client refuses costs that artifact only: the KB's
// other artifacts install, the warning names the KB, the artifact, the path and
// the fix, and a second sync changes nothing.
func TestSync_RefusedFilePathSkipsOnlyThatArtifact(t *testing.T) {
	srv := syncPullServer(t, func(kb string) (string, bool) {
		if kb != "one" {
			return `{"revision":"r","artifacts":[]}`, false
		}
		return refusedPathPayload(t, "references/aux.md"), false
	})
	defer srv.Close()
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	for round := 1; round <= 2; round++ {
		var runErr error
		stderr := withStderr(t, func() { _, runErr = runSync(dir, cfg, syncOptions{}) })
		if runErr != nil {
			t.Fatalf("round %d: %v\n%s", round, runErr, stderr)
		}
		if strings.Contains(stderr, "could not be pulled") {
			t.Fatalf("round %d: the KB was dropped:\n%s", round, stderr)
		}
		for _, want := range []string{"skill/bad not installed", "references/aux.md", "with artifact_delete, or rename it with git"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("round %d: warning missing %q:\n%s", round, want, stderr)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, ".claude", "skills", "good", "SKILL.md")); err != nil {
			t.Errorf("round %d: the good skill is not installed: %v", round, err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".claude", "skills", "bad")); !os.IsNotExist(err) {
			t.Errorf("round %d: the refused skill left something on disk: %v", round, err)
		}
	}
}

// An installed copy of the refused artifact is neither pruned nor rewritten:
// the refusal keeps its lock entry, like any per-artifact refusal in Apply.
func TestSync_RefusedFilePathKeepsAnInstalledCopy(t *testing.T) {
	bad := "references/ok.md"
	srv := syncPullServer(t, func(kb string) (string, bool) {
		if kb != "one" {
			return `{"revision":"r","artifacts":[]}`, false
		}
		return refusedPathPayload(t, bad), false
	})
	defer srv.Close()
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	aux := filepath.Join(dir, ".claude", "skills", "bad", "references", "ok.md")
	if _, err := os.Stat(aux); err != nil {
		t.Fatalf("the skill was not installed first: %v", err)
	}
	bad = "references/aux.md"
	if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(aux); err != nil {
		t.Errorf("the installed copy was pruned: %v", err)
	}
}

// Only a skill and a hook are refused per artifact: an agent takes its bytes
// without looking at a path, so a refused path still stops the pull.
func TestFetchMergedManifest_RefusedFilePathOfAnAgentStopsThePull(t *testing.T) {
	files := []contract.ArtifactFile{{Path: "./a.md", Content: []byte("x")}}
	body, _ := json.Marshal(map[string]any{"revision": "r", "artifacts": []map[string]any{{
		"kind": "agent", "name": "a", "source": "kb:one", "content_hash": provisioning.ContentHashFiles(files),
		"files": []map[string]any{{"path": "./a.md", "content_b64": base64.StdEncoding.EncodeToString(files[0].Content)}},
	}}})
	srv := prefixAwareMCPServer(t, map[string]string{"one": ""}, "sync_pull", func(string) string { return string(body) })
	defer srv.Close()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", KnownKBs: []string{"one"}}
	if m, err := fetchMergedManifest(cfg); err == nil {
		t.Fatalf("accepted: %+v", m.Artifacts)
	}
}

// With several KBs read, the run-level prefix names the KB once.
func TestSync_RefusedFilePathWarningIsPrefixedByTheKB(t *testing.T) {
	srv := syncPullServer(t, func(kb string) (string, bool) {
		if kb != "one" {
			return `{"revision":"r","artifacts":[]}`, false
		}
		return refusedPathPayload(t, "references/aux.md"), false
	})
	defer srv.Close()
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one", "two"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	stderr := withStderr(t, func() {
		if _, err := runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	if n := strings.Count(stderr, "warning: one: skill/bad not installed: "); n != 1 {
		t.Errorf("the prefixed warning appears %d times, want once:\n%s", n, stderr)
	}
}

// A refused file path is no symlink: the sync exit line and the connect status
// line name the KB's artifact as the cause and give no allow_symlinks hint.
func TestSyncRefusedExit_RefusedFilePathIsNoSymlink(t *testing.T) {
	srv := syncPullServer(t, func(kb string) (string, bool) {
		if kb != "one" {
			return `{"revision":"r","artifacts":[]}`, false
		}
		return refusedPathPayload(t, "references/aux.md"), false
	})
	defer srv.Close()
	dir := t.TempDir()
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "cartographer", Agents: []string{"claude"}, KnownKBs: []string{"one"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	var res syncResult
	withStderr(t, func() {
		var err error
		if res, err = runSync(dir, cfg, syncOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	var out strings.Builder
	if code := syncRefusedExit(&out, res); code != exitPartiallyConnected {
		t.Fatalf("exit = %d, want %d", code, exitPartiallyConnected)
	}
	line := out.String()
	if !strings.Contains(line, "sync refused to write: claude (skills skipped) (the KB holds an artifact this client refuses: the warning above names it and the fix)") {
		t.Errorf("exit line:\n%s", line)
	}
	if strings.Contains(line, "link") || strings.Contains(line, "symlink") {
		t.Errorf("a refused path is no link:\n%s", line)
	}
	status, ok := providerStatusLine("claude", res.Refused["claude"], invalidKinds(res.Applied)["claude"])
	if ok || !strings.HasPrefix(status, "partially connected: claude (skipped: skills: refused artifact") || strings.Contains(status, "symlink") {
		t.Errorf("status = %q (%v)", status, ok)
	}
}

// A kind refused both for its content and for a link keeps the link hint.
func TestProviderStatusLine_MixedCausesKeepTheLinkHint(t *testing.T) {
	line, _ := providerStatusLine("claude", []string{"hooks", "skills"}, []string{"skills"})
	if !strings.Contains(line, "hooks: destination is a symlink") || !strings.Contains(line, "allow_symlinks") || !strings.Contains(line, "skills: refused artifact") {
		t.Errorf("status = %q", line)
	}
}

// (a) A kind with one artifact refused for a link and one for its content is a
// link refusal: it is not in the invalid set, so the hint stays.
func TestInvalidKinds_AKindWithALinkRefusalIsNotInvalid(t *testing.T) {
	link := contract.Artifact{Kind: "skill", Name: "linked", Source: "kb:one"}
	bad := contract.Artifact{Kind: "skill", Name: "bad", Source: "kb:one"}
	hook := contract.Artifact{Kind: "hook", Name: "h", Source: "kb:one"}
	got := invalidKinds(map[string]provisioning.AppliedResult{"claude": {
		Refused:        []contract.Artifact{link, bad, hook},
		RefusedInvalid: []contract.Artifact{bad, hook},
	}})
	if want := []string{"hooks"}; !slices.Equal(got["claude"], want) {
		t.Errorf("invalid kinds = %v, want %v", got["claude"], want)
	}
}
