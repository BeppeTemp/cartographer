package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func reachSyncProjection(provider, ws string, kbs []string, candidates ...string) syncProjection {
	return syncProjection{Provider: provider, Workspace: ws, BaseDir: ws, KBs: kbs, Scope: contract.ScopeProject, ReachCandidates: candidates}
}

// AC-compact-reach-11 (decision half): reachKBs is the one decision of sync and
// status: never a hand-bound or a lineage KB, empty with no bound KB, for the
// user-level projection and for an isolated folder.
func TestReachKBs_Decision(t *testing.T) {
	ws := t.TempDir()
	p := reachSyncProjection("codex", ws, []string{"kb-a", "kb-l"}, "kb-z", "kb-a", "kb-l", "kb-y", "kb-z")
	p.LineageHints = map[string]string{"kb-l": "hint"}
	if got, want := p.reachKBs(), []string{"kb-y", "kb-z"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reachKBs = %v, want %v (sorted, deduplicated, no bound or lineage KB)", got, want)
	}
	if got := reachSyncProjection("codex", ws, nil, "kb-z").reachKBs(); got != nil {
		t.Errorf("no bound KB, no anchor: %v", got)
	}
	global := reachSyncProjection("codex", "", []string{"kb-a"}, "kb-z")
	global.Scope = contract.ScopeGlobal
	if got := global.reachKBs(); got != nil {
		t.Errorf("the user-level block carries no reach line: %v", got)
	}
	iso := reachSyncProjection("codex", ws, []string{"kb-a"}, "kb-z")
	iso.Isolated = true
	if got := iso.reachKBs(); got != nil {
		t.Errorf("an isolated folder reaches nothing: %v", got)
	}
}

// AC-compact-reach-10: for a projection whose instructions file git tracks the
// block has no reach line and status reports no drift; with an untracked file it
// has the line and status reports none either.
func TestReachLine_TrackedAndUntrackedFile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tracked bool
	}{{"tracked", true}, {"untracked", false}} {
		t.Run(tc.name, func(t *testing.T) {
			var repo string
			if tc.tracked {
				repo = cloneOf(t, "example.com/owner/worked-on", "AGENTS.md")
			} else {
				repo = cloneOf(t, "example.com/owner/worked-on")
			}
			dir := t.TempDir()
			m := contract.MergeArtifacts([]contract.Artifact{kbOrderInstructions("kb-a")})
			sp := reachSyncProjection("codex", repo, []string{"kb-a"}, "kb-r1", "kb-r2")
			manifests := map[string]contract.Manifest{projectionKey(sp): m}
			var stderr bytes.Buffer
			run := func() {
				t.Helper()
				if _, err := materializeForProviders(manifests, []syncProjection{sp}, dir, "", false, false, portabilityOptions{Streams: syncStreams{Err: &stderr}}, nil); err != nil {
					t.Fatal(err)
				}
			}
			run()
			b, _ := os.ReadFile(filepath.Join(repo, "AGENTS.md"))
			if has := strings.Contains(string(b), "2 KBs are readable here, read-only"); has == tc.tracked {
				t.Errorf("tracked=%v but the line is present=%v:\n%s", tc.tracked, has, b)
			}
			if !strings.Contains(string(b), "kb-a section.") || strings.Contains(string(b), "cartographer:kb:kb-r1") {
				t.Errorf("the block carries kb-a and no region for a reach KB:\n%s", b)
			}
			lock, err := provisioning.ReadLockFile(lockFilePath(dir))
			if err != nil {
				t.Fatal(err)
			}
			_, d, _, reasons := workspaceProviderDiff(&clientconfig.Config{}, []syncProjection{sp}, manifests, nil, lock, dir)
			if !d.InSync || len(reasons) > 0 {
				t.Errorf("status disagrees with sync: %+v %v", d, reasons)
			}
			run()
			if again, _ := os.ReadFile(filepath.Join(repo, "AGENTS.md")); !bytes.Equal(again, b) {
				t.Errorf("a second sync rewrote the file:\n%s", again)
			}
		})
	}
}

// AC-compact-reach-11 (file half): two providers writing one file produce one
// text with the union of their reach names; a KB one of them binds is not in it.
func TestReachLine_SharedFileUnionsTheSharers(t *testing.T) {
	ws, dir := t.TempDir(), t.TempDir()
	codex := reachSyncProjection("codex", ws, []string{"kb-a"}, "kb-r1", "kb-b")
	opencode := reachSyncProjection("opencode", ws, []string{"kb-a", "kb-b"}, "kb-r2")
	manifests := map[string]contract.Manifest{
		projectionKey(codex):    contract.MergeArtifacts([]contract.Artifact{kbOrderInstructions("kb-a")}),
		projectionKey(opencode): contract.MergeArtifacts([]contract.Artifact{kbOrderInstructions("kb-a"), kbOrderInstructions("kb-b")}),
	}
	ps := []syncProjection{codex, opencode}
	var stderr bytes.Buffer
	if _, err := materializeForProviders(manifests, ps, dir, "", false, false, portabilityOptions{Streams: syncStreams{Err: &stderr}}, nil); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
	want := strings.TrimRight(contract.ReachSentence([]string{"kb-r1", "kb-r2"}, 2), "\n")
	if strings.Count(string(b), want) != 1 || strings.Contains(string(b), `"kb-b"`) {
		t.Errorf("one merged line of the union, without the KB a sharer binds:\n%s", b)
	}
	lock, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	_, d, _, reasons := workspaceProviderDiff(&clientconfig.Config{}, ps, manifests, nil, lock, dir)
	if !d.InSync || len(reasons) > 0 {
		t.Errorf("status disagrees with sync on a shared file: %+v %v", d, reasons)
	}
}
