package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// AC-kb-registry-18
// AC-kb-registry-41
func TestCloneRegistryKBPushRefusedKeepsScaffold(t *testing.T) {
	for name, files := range map[string]map[string]string{"empty": nil, "forge": {"LICENSE": "x\n"}} {
		t.Run(name, func(t *testing.T) {
			remote, cfg := registryRemote(t, files)
			allow := refusePushes(t, remote)
			spec := config.KBSpec{Remote: remote, BranchOverride: "kb"}
			dest := filepath.Join(cfg.Data, "kb-p1")
			var head string
			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			for range 2 {
				if _, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err == nil || !isKBDir(dest) {
					t.Fatalf("err = %v, want a refused push and the scaffold kept", err)
				}
				assertRegistryMark(t, dest)
				got := registryGit(t, "-C", dest, "rev-parse", "HEAD")
				if head != "" && got != head {
					t.Errorf("scaffolded twice: %s then %s", head, got)
				}
				head = got
			}
			// The hints name the folder the scaffold is kept in.
			if out := logged.String(); !strings.Contains(out, "The KB at "+dest) || strings.Contains(out, "git -C "+registryScratch(cfg, "kb-p1")) {
				t.Errorf("log = %q, want the hints to name %s", out, dest)
			}
			allow()
			if _, scaffolded, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err != nil || !scaffolded {
				t.Fatalf("scaffolded %v err %v", scaffolded, err)
			}
			for _, b := range []string{"main", "kb"} {
				if got := registryGit(t, "-C", remote, "rev-parse", b); got != head {
					t.Errorf("remote %s = %s, want %s", b, got, head)
				}
			}
		})
	}
}

// A retry whose push of the entry's branch is refused logs the hints too.
func TestCloneRegistryKBEntryBranchRefusedOnRetryHints(t *testing.T) {
	remote, cfg := registryRemote(t, nil)
	refusePushes(t, remote)
	spec := config.KBSpec{Remote: remote, BranchOverride: "kb"}
	if _, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err == nil {
		t.Fatal("want a refused push")
	}
	hook := "#!/bin/sh\nwhile read -r old new ref; do [ \"$ref\" != refs/heads/kb ] || exit 1; done\n"
	if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if _, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err == nil {
		t.Fatal("want a refused push of the entry's branch")
	}
	if out := logged.String(); !strings.Contains(out, "Hint: ") {
		t.Errorf("log = %q, want the push refusal hints", out)
	}
}

// AC-kb-registry-18
func TestCloneRegistryKBRace(t *testing.T) {
	remote, first := registryRemote(t, nil)
	second := registryConfig(t, filepath.Dir(remote))
	spec := config.KBSpec{Remote: remote}

	// The loser keeps a scaffold while the forge refuses it, then the winner
	// publishes: the loser drops its own and clones.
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

// A corrected git.identities entry reaches the forge: the kept scaffold, which
// has the refused author, is made again.
func TestCloneRegistryKBRetryUsesCorrectedAuthor(t *testing.T) {
	remote, cfg := registryRemote(t, nil)
	allow := refusePushes(t, remote)
	spec := config.KBSpec{Remote: remote}
	if _, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err == nil {
		t.Fatal("want a refused push")
	}
	allow()
	cfg.GitIdentities = map[string]string{"kb-p1": "Bot <bot@example.com>"}
	if _, scaffolded, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err != nil || !scaffolded {
		t.Fatalf("scaffolded %v err %v", scaffolded, err)
	}
	if got := registryGit(t, "-C", remote, "log", "--format=%ae", "main"); got != "bot@example.com" {
		t.Errorf("authors = %q, want the corrected one", got)
	}
}

// AC-kb-registry-18: a kept folder that was written to is never removed, also
// when another server published first.
func TestCloneRegistryKBChangedScaffoldKept(t *testing.T) {
	for _, committed := range []bool{false, true} {
		remote, cfg := registryRemote(t, nil)
		allow := refusePushes(t, remote)
		spec := config.KBSpec{Remote: remote}
		if _, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err == nil {
			t.Fatal("want a refused push")
		}
		dest := filepath.Join(cfg.Data, "kb-p1")
		kept := filepath.Join(dest, "data", "note.md")
		if err := os.WriteFile(kept, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if committed {
			registryGit(t, "-C", dest, "add", ".")
			registryGit(t, "-C", dest, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "-m", "note")
		}
		allow()
		winner := registryConfig(t, filepath.Dir(remote))
		winner.GitIdentities = map[string]string{"kb-p1": "Winner <winner@example.com>"}
		if _, _, _, err := cloneRegistryKB(spec, "kb-p1", winner); err != nil {
			t.Fatal(err)
		}
		// A changed identity does not drop the folder either.
		cfg.GitIdentities = map[string]string{"kb-p1": "Bot <bot@example.com>"}
		if _, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg); !errors.Is(err, errScaffoldChanged) {
			t.Errorf("committed %v: err = %v, want the folder kept", committed, err)
		}
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("committed %v: %v", committed, err)
		}
	}
}

// A scaffold pushed by hand, with commits of others on top, is not dropped,
// also when it was re-authored first, as the guidance of the refused push says.
func TestCloneRegistryKBScaffoldPushedByHand(t *testing.T) {
	for _, amended := range []bool{false, true} {
		remote, cfg := registryRemote(t, nil)
		allow := refusePushes(t, remote)
		spec := config.KBSpec{Remote: remote}
		if _, _, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err == nil {
			t.Fatal("want a refused push")
		}
		allow()
		dest := filepath.Join(cfg.Data, "kb-p1")
		if amended {
			registryGit(t, "-C", dest, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "--amend", "--reset-author", "--no-edit")
		}
		head := registryGit(t, "-C", dest, "rev-parse", "HEAD")
		registryGit(t, "-C", dest, "push", "origin", "main")
		other := filepath.Join(t.TempDir(), "other")
		registryGit(t, "clone", remote, other)
		registryGit(t, "-C", other, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "--allow-empty", "-m", "more")
		registryGit(t, "-C", other, "push", "origin", "main")
		if _, scaffolded, _, err := cloneRegistryKB(spec, "kb-p1", cfg); err != nil || scaffolded {
			t.Fatalf("scaffolded %v err %v", scaffolded, err)
		}
		if got := registryGit(t, "-C", dest, "rev-parse", "HEAD"); got != head {
			t.Errorf("HEAD = %s, want the folder untouched at %s", got, head)
		}
		assertRegistryMark(t, dest)
	}
}
