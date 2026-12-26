package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

func registryGit(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// registryRemote is a bare repository and a server config that allows it. With
// files, its main branch holds one commit of them.
func registryRemote(t *testing.T, files map[string]string) (string, *config.Config) {
	t.Helper()
	if !hasGitBinary() {
		t.Skip("git not in PATH")
	}
	root := t.TempDir()
	remote := filepath.Join(root, "kb-p1.git")
	registryGit(t, "init", "--bare", "-b", "main", remote)
	if len(files) > 0 {
		work := t.TempDir()
		registryGit(t, "init", "-b", "main", work)
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		registryGit(t, "-C", work, "add", "-f", ".")
		registryGit(t, "-C", work, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "-m", "Initial commit")
		registryGit(t, "-C", work, "push", remote, "main")
	}
	return remote, registryConfig(t, root)
}

func registryConfig(t *testing.T, allowed string) *config.Config {
	cfg := &config.Config{Data: t.TempDir()}
	cfg.Registry.KB = "kb-a"
	cfg.Registry.Remotes = []string{allowed}
	return cfg
}

func assertRegistryMark(t *testing.T, dest string) {
	t.Helper()
	if got := registryGit(t, "-C", dest, "config", "--local", "cartographer.registry"); got != "kb-a" {
		t.Errorf("mark = %q, want kb-a", got)
	}
}

// refusePushes makes the bare repository reject every push.
func refusePushes(t *testing.T, remote string) (allow func()) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	hook := filepath.Join(remote, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(hook); err != nil {
			t.Fatal(err)
		}
	}
}

// AC-kb-registry-15
// AC-kb-registry-41
func TestCloneRegistryKBEmptyRemote(t *testing.T) {
	remote, cfg := registryRemote(t, nil)
	dest, scaffolded, adopted, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", cfg)
	if err != nil || !scaffolded || len(adopted) != 0 || !isKBDir(dest) {
		t.Fatalf("dest %q scaffolded %v adopted %v err %v", dest, scaffolded, adopted, err)
	}
	assertRegistryMark(t, dest)
	_, email := kb.ServerIdentity()
	if got := registryGit(t, "-C", remote, "log", "--format=%ae", "main"); got != email {
		t.Errorf("author = %q, want the server identity %q", got, email)
	}

	// A second server, and a restart of the first, clone and do not scaffold.
	head := registryGit(t, "-C", remote, "rev-parse", "main")
	for _, c := range []*config.Config{registryConfig(t, filepath.Dir(remote)), cfg} {
		dest, scaffolded, _, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", c)
		if err != nil || scaffolded {
			t.Fatalf("scaffolded %v err %v", scaffolded, err)
		}
		assertRegistryMark(t, dest)
	}
	if got := registryGit(t, "-C", remote, "rev-parse", "main"); got != head {
		t.Errorf("remote moved to %s", got)
	}

	// The folder of one remote is not adopted for another.
	_, _, _, err = cloneRegistryKB(config.KBSpec{Remote: filepath.Join(filepath.Dir(remote), "other.git")}, "kb-p1", cfg)
	if err != errRemoteMismatch {
		t.Errorf("err = %v, want remote_mismatch", err)
	}
}

// AC-kb-registry-16
func TestCloneRegistryKBForgeInitialized(t *testing.T) {
	remote, cfg := registryRemote(t, map[string]string{"README.md": "# kb-p1\n", ".gitignore": "*.tmp\n"})
	cfg.GitIdentities = map[string]string{"kb-p1": "Bot <bot@example.com>"}
	dest, scaffolded, adopted, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", cfg)
	if err != nil || !scaffolded || len(adopted) != 2 {
		t.Fatalf("scaffolded %v adopted %v err %v", scaffolded, adopted, err)
	}
	assertRegistryMark(t, dest)
	if got := registryGit(t, "-C", remote, "show", "main:README.md"); !strings.Contains(got, "Cartographer knowledge base") {
		t.Errorf("README = %q, want the generated one", got)
	}
	if got := registryGit(t, "-C", remote, "show", "main:.gitignore"); got != "*.tmp" {
		t.Errorf(".gitignore = %q", got)
	}
	if got := registryGit(t, "-C", remote, "log", "-1", "--format=%ae", "main"); got != "bot@example.com" {
		t.Errorf("author = %q", got)
	}
}

// AC-kb-registry-17
func TestCloneRegistryKBRemoteWithContentRefused(t *testing.T) {
	remote, cfg := registryRemote(t, map[string]string{"main.go": "package main\n"})
	assertRefusedUntouched(t, remote, cfg, config.KBSpec{Remote: remote}, errRemoteNotKB.Error())
}

// AC-kb-registry-17: a forge's initial commit on the default branch does not
// make a repository with a second branch an empty one.
func TestCloneRegistryKBSecondBranchRefused(t *testing.T) {
	remote, cfg := registryRemote(t, map[string]string{"README.md": "# kb-p1\n"})
	registryGit(t, "-C", remote, "branch", "work", "main")
	assertRefusedUntouched(t, remote, cfg, config.KBSpec{Remote: remote}, errRemoteNotKB.Error())
}

// AC-kb-registry-17
func TestCloneRegistryKBLinkedDataRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	for name, link := range map[string][2]string{"data": {"data", "other"}, "index": {"data/index.md", "../other.md"}} {
		t.Run(name, func(t *testing.T) {
			remote, cfg := registryRemote(t, map[string]string{"main.go": "package main\n"})
			work := filepath.Join(t.TempDir(), "work")
			registryGit(t, "clone", remote, work)
			for _, dir := range []string{"data", "other"} {
				if name == "data" && dir == "data" {
					continue
				}
				if err := os.MkdirAll(filepath.Join(work, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range []string{"other/index.md", "other.md"} {
				if err := os.WriteFile(filepath.Join(work, f), []byte("# x\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(link[1], filepath.Join(work, link[0])); err != nil {
				t.Fatal(err)
			}
			registryGit(t, "-C", work, "add", ".")
			registryGit(t, "-C", work, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "-m", "links")
			registryGit(t, "-C", work, "push", "origin", "main")
			assertRefusedUntouched(t, remote, cfg, config.KBSpec{Remote: remote}, errRemoteNotKB.Error())
		})
	}
}

// AC-kb-registry-18: nothing stands at <data>/<name> before the push, so a
// server stopped there starts over, over what it left in the scratch folder.
func TestCloneRegistryKBStoppedBeforePush(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	remote, cfg := registryRemote(t, nil)
	dest := filepath.Join(cfg.Data, "kb-p1")
	hook := "#!/bin/sh\ntest ! -e '" + dest + "'\n"
	if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(registryScratch(cfg, "kb-p1"), "kb-p1")
	registryGit(t, "init", "-b", "main", left)
	if _, scaffolded, _, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", cfg); err != nil || !scaffolded {
		t.Fatalf("scaffolded %v err %v", scaffolded, err)
	}
	if entries, _ := os.ReadDir(cfg.Data); len(entries) != 1 {
		t.Errorf("data holds %v, want the KB only", entries)
	}
}

// AC-kb-registry-17
func TestCloneRegistryKBOrphanRefused(t *testing.T) {
	remote, cfg := registryRemote(t, map[string]string{"main.go": "package main\n"})
	assertRefusedUntouched(t, remote, cfg, config.KBSpec{Remote: remote, BranchOverride: "kb"}, noOrphanRefusal)
}

// AC-kb-registry-17: a folder under data without .git is left whole, also when
// the scaffold would fail before its push.
func TestCloneRegistryKBFolderWithoutGitKept(t *testing.T) {
	for name, failCommit := range map[string]bool{"empty remote": false, "failing commit": true} {
		t.Run(name, func(t *testing.T) {
			remote, cfg := registryRemote(t, nil)
			if failCommit {
				// git refuses every commit, so the scaffold fails before its push.
				t.Setenv("GIT_COMMITTER_DATE", "not a date")
			}
			kept := filepath.Join(cfg.Data, "kb-p1", "notes.md")
			if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(kept, []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, _, _, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", cfg)
			if err != errRemoteMismatch {
				t.Errorf("err = %v, want remote_mismatch", err)
			}
			if got, err := os.ReadFile(kept); err != nil || string(got) != "x\n" {
				t.Errorf("file = %q, %v: want it kept", got, err)
			}
			if got := registryGit(t, "-C", remote, "for-each-ref"); got != "" {
				t.Errorf("remote refs = %q, want none", got)
			}
		})
	}
}

func assertRefusedUntouched(t *testing.T, remote string, cfg *config.Config, spec config.KBSpec, reason string) {
	t.Helper()
	before := registryGit(t, "-C", remote, "show-ref")
	_, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg)
	if err == nil || err.Error() != reason {
		t.Errorf("err = %v, want %q", err, reason)
	}
	if got := registryGit(t, "-C", remote, "show-ref"); got != before {
		t.Errorf("remote refs = %q, want %q", got, before)
	}
	if left, _ := os.ReadDir(cfg.Data); len(left) != 0 {
		t.Errorf("data holds %v, want nothing", left)
	}
}

func TestCloneRegistryKBBranchEntry(t *testing.T) {
	remote, cfg := registryRemote(t, nil)
	dest, scaffolded, _, err := cloneRegistryKB(config.KBSpec{Remote: remote, BranchOverride: "kb"}, "kb-p1", cfg)
	if err != nil || !scaffolded {
		t.Fatalf("scaffolded %v err %v", scaffolded, err)
	}
	if got := registryGit(t, "-C", dest, "branch", "--show-current"); got != "kb" {
		t.Errorf("branch = %q", got)
	}
	if got := registryGit(t, "-C", remote, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "kb\nmain" {
		t.Errorf("remote branches = %q", got)
	}
}

func assertNothingKept(t *testing.T, cfg *config.Config) {
	t.Helper()
	if left, _ := os.ReadDir(cfg.Data); len(left) != 0 {
		t.Errorf("data holds %v, want nothing", left)
	}
}

// AC-kb-registry-18
// AC-kb-registry-41
func TestCloneRegistryKBPushRefusedKeepsNothing(t *testing.T) {
	for name, files := range map[string]map[string]string{"empty": nil, "forge": {"LICENSE": "x\n"}} {
		t.Run(name, func(t *testing.T) {
			remote, cfg := registryRemote(t, files)
			allow := refusePushes(t, remote)
			spec := config.KBSpec{Remote: remote, BranchOverride: "kb"}
			logged := captureLog(t)
			for range 2 {
				if _, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err == nil {
					t.Fatal("want a refused push")
				}
				assertNothingKept(t, cfg)
			}
			out := logged.String()
			for _, want := range []string{"pre-receive hook declined", "Hint: ", nothingKeptLine} {
				if !strings.Contains(out, want) {
					t.Errorf("log = %q, want %q", out, want)
				}
			}
			// No hint names the KB's folder, or a command to run in it.
			if strings.Contains(out, filepath.Join(cfg.Data, "kb-p1")) || strings.Contains(out, "git -C ") {
				t.Errorf("log = %q, want no folder in it", out)
			}
			allow()
			if _, scaffolded, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err != nil || !scaffolded {
				t.Fatalf("scaffolded %v err %v", scaffolded, err)
			}
			// One scaffold, on top of the forge's commit when there is one.
			if got, want := registryGit(t, "-C", remote, "rev-list", "--count", "main"), strconv.Itoa(1+len(files)); got != want {
				t.Errorf("commits = %s, want %s", got, want)
			}
		})
	}
}

// A refusal about the author points at the server's configuration: there is no
// commit to amend and no KB to reauthor.
func TestCloneRegistryKBAuthorRefusedHints(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	for name, reason := range map[string]string{
		"identity":     "GitLab: Author 'x' is not a member of team",
		"bare decline": "",
		"other rule":   "author not allowed",
	} {
		t.Run(name, func(t *testing.T) {
			remote, cfg := registryRemote(t, nil)
			// A bare decline reads as an identity refusal only over the server identity.
			if name == "other rule" {
				cfg.GitIdentities = map[string]string{"kb-p1": "Bot <bot@example.com>"}
			}
			hook := "#!/bin/sh\necho \"" + reason + "\" >&2\nexit 1\n"
			if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
			logged := captureLog(t)
			if _, _, _, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", cfg); err == nil {
				t.Fatal("want a refused push")
			}
			out := logged.String()
			// AC-registry-skip-reasons-5
			if !strings.Contains(out, "git.identities (") || !strings.Contains(out, "then restart the server") {
				t.Errorf("log = %q, want the server's setting and the restart", out)
			}
			for _, no := range []string{"--amend", "printed below", "kb reauthor"} {
				if strings.Contains(out, no) {
					t.Errorf("log = %q, want no %q", out, no)
				}
			}
		})
	}
}

// AC-registry-skip-reasons-3
func TestSkipReasonOfRefusedScaffoldPush(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	const identity = "set an identity the forge knows in git.identities (the KB's entry, or default) in the server's configuration, then restart the server"
	for name, c := range map[string]struct{ said, want string }{
		"author": {"GitLab: Author 'x' is not a member of team",
			"the remote refused the push because of who authored or committed its commits: " + identity},
		"protected branch": {"GH006: Protected branch update failed",
			"the remote refused the push: the branch is protected: push with an account allowed to, or ask for the protection to be lifted on this branch"},
		"other rule": {"zebra policy says no",
			"the remote refused the push by one of its own rules (a hook or a push rule): if the rule is about the author, " + identity + "; otherwise ask for the rule to be lifted on this branch"},
		"bare decline": {"",
			"the remote refused the push by one of its own rules (a hook or a push rule): if the rule is about the author, " + identity + "; otherwise ask for the rule to be lifted on this branch"},
	} {
		t.Run(name, func(t *testing.T) {
			remote, cfg := registryRemote(t, nil)
			cfg.GitIdentities = map[string]string{"kb-p1": "Zed Author <zed@example.com>"}
			hook := "#!/bin/sh\necho \"" + c.said + "\" >&2\nexit 1\n"
			if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
			captureLog(t)
			_, _, _, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", cfg)
			if err == nil {
				t.Fatal("want a refused push")
			}
			got := skipReason(err, remote, "kb-p1", cfg.CredentialsPath())
			if want := "the scaffold was not pushed: " + c.want + retryClause; got != want {
				t.Errorf("reason = %q, want %q", got, want)
			}
			for _, no := range []string{"zebra", "GH006", "GitLab", remote, cfg.Data, "Zed Author", "zed@example.com"} {
				if strings.Contains(got, no) {
					t.Errorf("reason = %q, want no %q", got, no)
				}
			}
		})
	}
}

// The scaffold made again has the author and the branch configured by then.
func TestCloneRegistryKBRetryUsesCorrectedConfig(t *testing.T) {
	remote, cfg := registryRemote(t, nil)
	allow := refusePushes(t, remote)
	if _, _, _, err := cloneRegistryKB(config.KBSpec{Remote: remote, BranchOverride: "old"}, "kb-p1", cfg); err == nil {
		t.Fatal("want a refused push")
	}
	allow()
	cfg.GitIdentities = map[string]string{"kb-p1": "Bot <bot@example.com>"}
	dest, scaffolded, _, err := cloneRegistryKB(config.KBSpec{Remote: remote, BranchOverride: "kb"}, "kb-p1", cfg)
	if err != nil || !scaffolded {
		t.Fatalf("scaffolded %v err %v", scaffolded, err)
	}
	if got := registryGit(t, "-C", remote, "log", "--format=%ae", "main"); got != "bot@example.com" {
		t.Errorf("authors = %q, want the corrected one", got)
	}
	if got := registryGit(t, "-C", remote, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "kb\nmain" {
		t.Errorf("remote branches = %q", got)
	}
	if got := registryGit(t, "-C", dest, "branch", "--show-current"); got != "kb" {
		t.Errorf("branch = %q", got)
	}
}

// The default branch pushed and the entry's refused: the next call finds a KB,
// clones it on the entry's branch and pushes nothing.
func TestCloneRegistryKBEntryBranchRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	remote, cfg := registryRemote(t, nil)
	hook := "#!/bin/sh\nwhile read -r old new ref; do [ \"$ref\" != refs/heads/kb ] || exit 1; done\n"
	if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := config.KBSpec{Remote: remote, BranchOverride: "kb"}
	logged := captureLog(t)
	_, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg)
	if err == nil {
		t.Fatal("want a refused push of the entry's branch")
	}
	// The next call succeeds with the hook in place: the reason says so.
	reason := skipReason(err, remote, "kb-p1", cfg.CredentialsPath())
	if !strings.HasPrefix(reason, "the scaffold is on the remote's default branch, but the KB's branch was not pushed: ") ||
		!strings.HasSuffix(reason, "; the next attempt clones the KB") || strings.Contains(reason, retryClause) {
		t.Errorf("reason = %q, want the published default branch and no retry clause", reason)
	}
	assertNothingKept(t, cfg)
	if out := logged.String(); !strings.Contains(out, "Hint: ") || !strings.Contains(out, fmt.Sprintf(nothingKeptPublishedLine, "main")) || strings.Contains(out, nothingKeptLine) || strings.Contains(out, "git -C ") {
		t.Errorf("log = %q, want the hints, the published branch and no command on a folder", out)
	}
	before := registryGit(t, "-C", remote, "show-ref")
	dest, scaffolded, _, err := cloneRegistryKB(spec, "kb-p1", cfg)
	if err != nil || scaffolded {
		t.Fatalf("scaffolded %v err %v", scaffolded, err)
	}
	if got := registryGit(t, "-C", dest, "branch", "--show-current"); got != "kb" {
		t.Errorf("branch = %q", got)
	}
	if got := registryGit(t, "-C", remote, "show-ref"); got != before {
		t.Errorf("remote refs = %q, want %q", got, before)
	}
}

// A forge chooses its file names: they cannot forge a log line.
func TestCloneRegistryKBAdoptedNamesEscaped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file names with control characters")
	}
	remote, cfg := registryRemote(t, map[string]string{"LICENSE.a\nforged\x1b[2J": "x\n"})
	logged := captureLog(t)
	if _, scaffolded, _, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", cfg); err != nil || !scaffolded {
		t.Fatalf("scaffolded %v err %v", scaffolded, err)
	}
	out := logged.String()
	if !strings.Contains(out, `LICENSE.a\nforged\x1b[2J`) || strings.Contains(out, "\x1b") || strings.Contains(out, "\nforged") {
		t.Errorf("log = %q, want the name escaped on one line", out)
	}
}

// AC-kb-registry-18
func TestCloneRegistryKBRace(t *testing.T) {
	remote, first := registryRemote(t, nil)
	second := registryConfig(t, filepath.Dir(remote))
	spec := config.KBSpec{Remote: remote}

	// The loser is refused, then the winner publishes: the loser's next call
	// clones it.
	allow := refusePushes(t, remote)
	if _, _, _, err := cloneRegistryKB(spec, "kb-p1", second); err == nil {
		t.Fatal("want a refused push")
	}
	allow()
	// Another author and message, so the two scaffolds are different commits.
	first.GitIdentities = map[string]string{"kb-p1": "Winner <winner@example.com>"}
	if _, _, _, err := cloneRegistryKB(spec, "kb-p1", first); err != nil {
		t.Fatal(err)
	}
	head := registryGit(t, "-C", remote, "rev-parse", "main")
	dest, scaffolded, _, err := cloneRegistryKB(spec, "kb-p1", second)
	if err != nil || scaffolded {
		t.Fatalf("scaffolded %v err %v", scaffolded, err)
	}
	if got := registryGit(t, "-C", dest, "rev-parse", "HEAD"); got != head {
		t.Errorf("loser HEAD = %s, want the winner's %s", got, head)
	}
	assertRegistryMark(t, dest)
}

// AC-kb-registry-18: the scaffold of another server, published between the
// clone and the push, is cloned.
func TestCloneRegistryKBPublishedInBetween(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	remote, cfg := registryRemote(t, nil)
	winner, other := registryRemote(t, nil)
	other.GitIdentities = map[string]string{"kb-p1": "Winner <winner@example.com>"}
	if _, _, _, err := cloneRegistryKB(config.KBSpec{Remote: winner}, "kb-p1", other); err != nil {
		t.Fatal(err)
	}
	head := registryGit(t, "-C", winner, "rev-parse", "main")
	// The hook publishes the winner's branch and refuses the push. The hook's
	// git environment names this repository's quarantine: it is cleared.
	hook := "#!/bin/sh\nunset GIT_QUARANTINE_PATH GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES\n" +
		"git fetch -q '" + filepath.ToSlash(winner) + "' main:main\nexit 1\n"
	if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	dest, scaffolded, _, err := cloneRegistryKB(config.KBSpec{Remote: remote}, "kb-p1", cfg)
	if err != nil || scaffolded {
		t.Fatalf("scaffolded %v err %v", scaffolded, err)
	}
	if got := registryGit(t, "-C", dest, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD = %s, want the winner's %s", got, head)
	}
	assertRegistryMark(t, dest)
}

// AC-kb-registry-41
func TestCloneRegistryKBRemoteNotAllowed(t *testing.T) {
	cfg := registryConfig(t, "https://git.example.com/projects")
	// With no git on PATH, any git process would fail with another error.
	t.Setenv("PATH", t.TempDir())
	_, _, _, err := cloneRegistryKB(config.KBSpec{Remote: "https://git.example.com/other/kb-p1"}, "kb-p1", cfg)
	if err != errRemoteNotAllowed {
		t.Errorf("err = %v", err)
	}
	if left, _ := os.ReadDir(cfg.Data); len(left) != 0 {
		t.Errorf("data holds %v", left)
	}
}
