package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const overrideLineKBT = "Not available in this folder: kb-t. Ignore any instructions about them from other instruction files."

// AC-kb-reach-31, AC-kb-reach-32: a folder that excludes a trade KB carries one
// line naming exactly it (not the lineage name excluded beside it, not a name
// that matches nothing), and the line goes with the exclude.
func TestFolderOverrideLineNamesExcludedTradeKB(t *testing.T) {
	e, repo := tradeEnv(t)
	bindTradeEnvFolder(t, e, repo, "kb-t", "core-kb", "unmatched-kb")
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	file := readFileT(t, filepath.Join(repo, "CLAUDE.md"))
	if file == "" {
		file = readFileT(t, filepath.Join(repo, ".claude", "CLAUDE.md"))
	}
	if strings.Count(file, overrideLineKBT) != 1 {
		t.Fatalf("the folder's block lacks the exact line:\n%s", file)
	}
	if strings.Contains(file, "Not available in this folder: kb-t, ") || strings.Contains(file, "core-kb, ") || strings.Contains(file, "unmatched-kb") {
		t.Errorf("the line names a KB it must not:\n%s", file)
	}
	if i, j := strings.Index(file, overrideLineKBT), strings.Index(file, "cartographer:kb:"); j >= 0 && i > j {
		t.Errorf("the line is not before the first KB region:\n%s", file)
	}
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if again := readFileT(t, filepath.Join(repo, "CLAUDE.md")) + readFileT(t, filepath.Join(repo, ".claude", "CLAUDE.md")); again != file {
		t.Errorf("a second sync rewrote the block:\n%s", again)
	}
	bindTradeEnvFolder(t, e, repo)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if gone := readFileT(t, filepath.Join(repo, "CLAUDE.md")) + readFileT(t, filepath.Join(repo, ".claude", "CLAUDE.md")); strings.Contains(gone, "Not available in this folder") {
		t.Errorf("the line outlived the exclude:\n%s", gone)
	}
}

// AC-kb-reach-33: a file git tracks never gets the line (it names a KB that is
// not the folder's own), sync says so, and status agrees with sync.
func TestFolderOverrideLineOmittedInTrackedFile(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on", "AGENTS.md")
	dir := t.TempDir()
	m := contract.MergeArtifacts([]contract.Artifact{kbOrderInstructions("kb-a")})
	sp := syncProjection{Provider: "codex", Workspace: repo, BaseDir: repo, KBs: []string{"kb-a"}, Scope: contract.ScopeProject, OverrideKBs: []string{"kb-t"}}
	manifests := map[string]contract.Manifest{projectionKey(sp): m}
	var stderr bytes.Buffer
	if _, err := materializeForProviders(manifests, []syncProjection{sp}, dir, "", false, false, portabilityOptions{Streams: syncStreams{Err: &stderr}}, nil); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(repo, "AGENTS.md"))
	if strings.Contains(string(b), "Not available in this folder") || !strings.Contains(string(b), "kb-a section.") {
		t.Errorf("the tracked file must carry the KB region and no line:\n%s", b)
	}
	if !strings.Contains(stderr.String(), "tracked by git") {
		t.Errorf("sync says nothing about the omitted line: %q", stderr.String())
	}
	lock, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	_, d, _, reasons := workspaceProviderDiff(&clientconfig.Config{}, []syncProjection{sp}, manifests, nil, lock, dir)
	if !d.InSync || len(reasons) > 0 {
		t.Errorf("status disagrees with sync on a tracked file: %+v %v", d, reasons)
	}
}

// AC-kb-reach-41: two providers writing one folder file carry the line only when
// both have the same one; otherwise it is left out and sync warns.
func TestFolderOverrideLineSharedFile(t *testing.T) {
	for _, tc := range []struct {
		name           string
		codex, openc   []string
		wantLine, warn bool
	}{
		{"equal", []string{"kb-t"}, []string{"kb-t"}, true, false},
		{"different", []string{"kb-t"}, []string{"kb-u"}, false, true},
		{"one without", []string{"kb-t"}, nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, dir := t.TempDir(), t.TempDir()
			m := contract.MergeArtifacts([]contract.Artifact{kbOrderInstructions("kb-a")})
			mk := func(p string, over []string) syncProjection {
				return syncProjection{Provider: p, Workspace: ws, BaseDir: ws, KBs: []string{"kb-a"}, Scope: contract.ScopeProject, OverrideKBs: over}
			}
			ps := []syncProjection{mk("codex", tc.codex), mk("opencode", tc.openc)}
			manifests := map[string]contract.Manifest{}
			for _, p := range ps {
				manifests[projectionKey(p)] = m
			}
			var stderr bytes.Buffer
			if _, err := materializeForProviders(manifests, ps, dir, "", false, false, portabilityOptions{Streams: syncStreams{Err: &stderr}}, nil); err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
			if got := strings.Contains(string(b), "Not available in this folder: kb-t."); got != tc.wantLine {
				t.Errorf("line present = %v, want %v:\n%s", got, tc.wantLine, b)
			}
			w := stderr.String()
			if tc.warn != (strings.Contains(w, "AGENTS.md") && strings.Contains(w, "different exclude settings (codex, opencode)")) {
				t.Errorf("warning = %q, want warning %v", w, tc.warn)
			}
		})
	}
}

// AC-kb-reach-32 (status half): a folder whose KBs bring a skill and no
// instructions, with no override line, is in sync after a sync, and the next
// sync leaves the user's own file alone.
func TestFolderWithoutBlockStaysInSync(t *testing.T) {
	ws, dir := t.TempDir(), t.TempDir()
	body := "---\nname: only\ndescription: Use when testing.\n---\nBody.\n"
	skill := contract.Artifact{
		Kind: "skill", Name: "only", Source: "kb:kb-a", Signed: true,
		ContentHash: fmt.Sprintf("%x", sha256.Sum256([]byte(body))),
		Files:       []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte(body)}},
	}
	user := filepath.Join(ws, "AGENTS.md")
	if err := os.WriteFile(user, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sp := syncProjection{Provider: "codex", Workspace: ws, BaseDir: ws, KBs: []string{"kb-a"}, Scope: contract.ScopeProject}
	manifests := map[string]contract.Manifest{projectionKey(sp): contract.MergeArtifacts([]contract.Artifact{skill})}
	for i := 0; i < 2; i++ {
		if _, err := materializeForProviders(manifests, []syncProjection{sp}, dir, "", false, false, portabilityOptions{}, nil); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(user); string(b) != "# mine\n" {
			t.Fatalf("sync %d touched the user's file: %q", i+1, b)
		}
		lock, err := provisioning.ReadLockFile(lockFilePath(dir))
		if err != nil {
			t.Fatal(err)
		}
		_, d, _, reasons := workspaceProviderDiff(&clientconfig.Config{}, []syncProjection{sp}, manifests, nil, lock, dir)
		if !d.InSync || len(reasons) > 0 {
			t.Errorf("sync %d: status reports drift: %+v %v", i+1, d, reasons)
		}
	}
}
