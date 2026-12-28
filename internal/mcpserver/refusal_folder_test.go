package mcpserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// AC-refusals-name-their-cause-3: the two-KB moves quote the clone's folder to
// a token on the whole KB, and never "git -C ." to anyone.
func TestTwoKBMove_ARefusedSyncNamesTheCloneFolder(t *testing.T) {
	t.Parallel()
	calls := map[string]string{
		"concept_transfer": `{"target_kb":"kb-b","reason":"r","moves":[{"source_id":"notes/p","target_id":"notes/p2"}]}`,
		"artifact_move":    `{"target_kb":"kb-b","paths":["templates/job.md"],"reason":"r"}`,
	}
	for state, command := range map[string]string{"rebase left open": "rebase --abort", "diverged branch": "checkout main"} {
		for tool, args := range calls {
			t.Run(tool+"/"+state, func(t *testing.T) {
				t.Parallel()
				f := newTransferFixture(t)
				xferWrite(t, f.a, "notes/p.md", pageText("p"))
				amWriteBytes(t, f.a, "templates/job.md", []byte("---\ntype: Note\n---\nx\n"), 0o644)
				xferCommit(t, f.a)
				bare := filepath.Join(t.TempDir(), "remote.git")
				d := divergedPages{k: f.a}
				d.git(t, f.a.Root, "init", "-q", "--bare", bare)
				d.git(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
				d.git(t, f.a.Root, "branch", "-M", "main")
				d.git(t, f.a.Root, "remote", "add", "origin", bare)
				if err := f.a.SyncOut(); err != nil {
					t.Fatal(err)
				}
				f.a.SyncInWindow = 0
				if state == "diverged branch" {
					if out, err := exec.Command("git", "-C", f.a.Root, "checkout", "-q", "-b", "side").CombinedOutput(); err != nil {
						t.Fatalf("checkout: %v\n%s", err, out)
					}
					// A commit that only side holds, so the clone is not switched
					// back by itself; the server file's branch gets the command.
					d.git(t, f.a.Root, "commit", "-q", "--allow-empty", "-m", "side only")
					f.a.SetBranchOverride("main")
				} else {
					open := filepath.Join(f.a.Root, ".git", "rebase-merge")
					if err := os.MkdirAll(open, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(open, "head-name"), []byte("refs/heads/main\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				answer := func(p auth.Principal) string {
					return xferText(f.srvA.callTool(ptCtx(p), tool, json.RawMessage(args)))
				}
				rules := func(maps []string) auth.Principal {
					return auth.Principal{ID: "n", Policy: auth.Policy{Permissions: []auth.Permission{
						{KB: "kb-a", Write: true, Maps: maps}, {KB: "kb-b", Write: true, Maps: maps},
					}}}
				}

				want := "git -C " + gitx.ShellQuote(f.a.Root) + " " + command
				if got := answer(rules(nil)); !strings.Contains(got, want) {
					t.Errorf("a whole-KB token lacks %q: %s", want, got)
				}
				if got := answer(rules([]string{"notes"})); strings.Contains(got, f.a.Root) || strings.Contains(got, "git -C") {
					t.Errorf("a map-limited token: %s", got)
				}
			})
		}
	}
}

// A walk that fails in the check of a move's target names the path from the
// KB's root, to a token on the whole KB too.
func TestConceptMove_AnUnreadableFolderIsNamedFromTheKB(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that cannot be read")
	}
	f := newTransferFixture(t)
	xferWrite(t, f.a, "notes/big/index.md", pageText("big"))
	xferWrite(t, f.a, "notes/big/files/a.txt", "x")
	xferCommit(t, f.a)
	locked := filepath.Join(f.a.DataRoot(), "notes", "big", "files")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	res, errRes := applyConceptMoves(f.a, []conceptMoveEntry{{SourceID: "notes/big", TargetID: "notes/big2"}}, true, moveOptions{View: newCallerView(ptCtx(readerOf("kb-a")), f.a), CheckOnly: true})
	if errRes == nil {
		t.Fatalf("the move passed: %v", res)
	}
	got := xferText(*errRes)
	if !strings.Contains(got, "check target") || !strings.Contains(got, "notes/big/files") || strings.Contains(got, f.a.Root) {
		t.Errorf("answer: %s", got)
	}
}
