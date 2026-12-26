package kb

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// isolateGitIdentity leaves git with no identity to find (see the gitx test
// of the same name) and returns the empty home, where a test may write a
// global config. user.useConfigOnly stops git from guessing user@host, which
// succeeds on a host with a resolvable domain.
func isolateGitIdentity(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL",
		"GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	writeGlobalGitConfig(t, home, "[user]\n\tuseConfigOnly = true\n")
	return home
}

func writeGlobalGitConfig(t *testing.T, home, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestInitWithIdentity_NoGitIdentity reproduces #410: on a machine with no
// git identity the initial commit used to fail silently, leaving an unborn
// branch for `kb create` to push.
func TestInitWithIdentity_NoGitIdentity(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	isolateGitIdentity(t)
	root := filepath.Join(t.TempDir(), "kb-a")
	if _, err := InitWithIdentity(root, "Author Person", "author@example.com"); err != nil {
		t.Fatalf("InitWithIdentity: %v", err)
	}
	out, err := exec.Command("git", "-C", root, "log", "-1", "--format=%an <%ae> %cn <%ce>").CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v: %s", err, out)
	}
	// The init author is its committer too (D950): a forge with a membership
	// rule checks both.
	want := "Author Person <author@example.com> Author Person <author@example.com>"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("identity = %q, want %q", got, want)
	}
}

// Init with no identity supplied commits as the server, on a machine with no
// git identity at all (D904).
func TestInit_ServerIdentity(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	isolateGitIdentity(t)
	root := filepath.Join(t.TempDir(), "kb-a")
	if _, err := Init(root); err != nil {
		t.Fatalf("Init: %v", err)
	}
	out, err := exec.Command("git", "-C", root, "log", "-1", "--format=%an <%ae> %cn <%ce>").CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v: %s", err, out)
	}
	name, email := ServerIdentity()
	server := name + " <" + email + ">"
	if got := strings.TrimSpace(string(out)); got != server+" "+server {
		t.Fatalf("identity = %q, want the server for both", got)
	}
}

// KBs scaffolded at the same time each keep their own author and settings. The
// plain Init calls beside half of them commit as the server.
func TestInit_ConcurrentCallsKeepTheirOwnValues(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	isolateGitIdentity(t)
	serverName, serverEmail := ServerIdentity()
	type scaffold struct {
		root, name, email string
		settings          []byte // nil: a plain Init
		err               error
	}
	base := t.TempDir()
	var all []*scaffold
	for i := range 20 {
		n := strconv.Itoa(i)
		all = append(all, &scaffold{
			root: filepath.Join(base, "kb-"+n), name: "Author " + n,
			email: "author" + n + "@example.com", settings: []byte("# settings " + n + "\n"),
		})
		if i%2 == 0 {
			all = append(all, &scaffold{root: filepath.Join(base, "plain-"+n), name: serverName, email: serverEmail})
		}
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, s := range all {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if s.settings == nil {
				_, s.err = Init(s.root)
				return
			}
			_, s.err = InitWithSettings(s.root, s.name, s.email, s.settings)
		}()
	}
	close(start)
	wg.Wait()

	for _, s := range all {
		dir := filepath.Base(s.root)
		if s.err != nil {
			t.Errorf("%s: %v", dir, s.err)
			continue
		}
		out, err := exec.Command("git", "-C", s.root, "log", "-1", "--format=%an <%ae> %cn <%ce>").CombinedOutput()
		if err != nil {
			t.Fatalf("%s: git log: %v: %s", dir, err, out)
		}
		who := s.name + " <" + s.email + ">"
		if got := strings.TrimSpace(string(out)); got != who+" "+who {
			t.Errorf("%s: identity = %q, want %q for both", dir, got, who)
		}
		got, err := os.ReadFile(filepath.Join(s.root, SettingsFile))
		switch {
		case s.settings == nil:
			if !os.IsNotExist(err) {
				t.Errorf("%s: settings.yaml = %q, %v, want none", dir, got, err)
			}
		case err != nil || string(got) != string(s.settings):
			t.Errorf("%s: settings.yaml = %q, %v, want %q", dir, got, err, s.settings)
		}
	}
}

// TestInit_InitialCommitErrorPropagates verifies a failed initial commit is
// reported instead of swallowed. An invalid commit.cleanup makes git commit fail
// portably, without hooks or the execute bit. (Not signing nor a hook: the
// server's commits ignore the user's gpgsign and core.hooksPath.)
func TestInit_InitialCommitErrorPropagates(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	home := isolateGitIdentity(t)
	writeGlobalGitConfig(t, home, "[user]\n\tuseConfigOnly = true\n"+
		"[commit]\n\tcleanup = cartographer-invalid\n")
	root := filepath.Join(t.TempDir(), "kb-a")
	_, err := InitWithIdentity(root, "Author Person", "author@example.com")
	if err == nil {
		t.Fatal("InitWithIdentity succeeded although the initial commit cannot be made")
	}
	if !strings.Contains(err.Error(), "initial commit") {
		t.Fatalf("error = %v, want it to name the initial commit", err)
	}
}
