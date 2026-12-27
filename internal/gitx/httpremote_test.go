package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// A forge's HTTPS endpoint is the transport the token helper exists for, and
// nothing met one: TestCloneEnv checks env strings. These tests run the real
// git-http-backend behind basic auth (D996).

const httpTestToken = "s3cret-token"

func writeToken(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "default.token")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func runIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.test",
		"GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// seededHTTPRemote is an authenticated remote already holding one commit on main.
func seededHTTPRemote(t *testing.T) (url, bare string) {
	t.Helper()
	url, bare = gitxtest.HTTPRemote(t, "token", httpTestToken)
	seed := filepath.Join(t.TempDir(), "seed")
	runIn(t, filepath.Dir(seed), "init", "-b", "main", seed)
	if err := os.WriteFile(filepath.Join(seed, "a.md"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIn(t, seed, "add", "a.md")
	runIn(t, seed, "commit", "-m", "seed")
	runIn(t, seed, "push", bare, "main")
	return url, bare
}

func TestHTTPRemote_CloneFetchPushWithTheRightToken(t *testing.T) {
	t.Parallel()
	url, bare := seededHTTPRemote(t)
	env := append(gitxtest.IsolatedEnv(), gitxtest.TokenEnv(writeToken(t, httpTestToken+"\n"))...)
	dest := filepath.Join(t.TempDir(), "clone")
	if err := Clone(context.Background(), url, dest, env...); err != nil {
		t.Fatalf("Clone with the right token: %v", err)
	}
	// A second commit lands on the remote through another path; Fetch sees it.
	other := filepath.Join(t.TempDir(), "other")
	runIn(t, filepath.Dir(other), "clone", bare, other)
	runIn(t, other, "commit", "--allow-empty", "-m", "second")
	runIn(t, other, "push", "origin", "main")
	if err := Fetch(dest, "origin", env...); err != nil {
		t.Fatalf("Fetch with the right token: %v", err)
	}
	if got := runIn(t, dest, "rev-list", "--count", "origin/main"); got != "2" {
		t.Errorf("origin/main has %s commits after the fetch, want 2", got)
	}
	runIn(t, dest, "merge", "--ff-only", "origin/main")
	runIn(t, dest, "commit", "--allow-empty", "-m", "third")
	if err := Push(dest, "origin", "main", env...); err != nil {
		t.Fatalf("Push with the right token: %v", err)
	}
	if got := runIn(t, bare, "rev-list", "--count", "main"); got != "3" {
		t.Errorf("the remote has %s commits after the push, want 3", got)
	}
}

func TestHTTPRemote_WrongTokenSaysTheCredentialsWereRejected(t *testing.T) {
	t.Parallel()
	url, _ := seededHTTPRemote(t)
	env := append(gitxtest.IsolatedEnv(), gitxtest.TokenEnv(writeToken(t, "not-the-token"))...)
	err := Clone(context.Background(), url, filepath.Join(t.TempDir(), "clone"), env...)
	if err == nil || !strings.Contains(err.Error(), "the credentials were rejected") {
		t.Fatalf("Clone with a wrong token: %v, want the credentials-were-rejected remedy", err)
	}
}

func TestHTTPRemote_NoTokenNeverPromptsAndSaysSo(t *testing.T) {
	t.Parallel()
	url, _ := seededHTTPRemote(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := Clone(ctx, url, filepath.Join(t.TempDir(), "clone"), gitxtest.IsolatedEnv()...)
	if err == nil || !strings.Contains(err.Error(), "git needed credentials and could not ask") {
		t.Fatalf("Clone with no token: %v, want the terminal-prompts-disabled remedy", err)
	}
	if ctx.Err() != nil {
		t.Fatal("the clone waited for a credential prompt")
	}
	good := append(gitxtest.IsolatedEnv(), gitxtest.TokenEnv(writeToken(t, httpTestToken))...)
	dest := filepath.Join(t.TempDir(), "clone")
	if err := Clone(context.Background(), url, dest, good...); err != nil {
		t.Fatal(err)
	}
	if err := Fetch(dest, "origin", gitxtest.IsolatedEnv()...); err == nil || !strings.Contains(err.Error(), "terminal prompts disabled") {
		t.Errorf("Fetch with no token: %v, want terminal prompts disabled", err)
	}
	runIn(t, dest, "commit", "--allow-empty", "-m", "x")
	if err := Push(dest, "origin", "main", gitxtest.IsolatedEnv()...); err == nil || !strings.Contains(err.Error(), "terminal prompts disabled") {
		t.Errorf("Push with no token: %v, want terminal prompts disabled", err)
	}
}

// AC-plugin-newer-finish-5: the question of `setup` may use the user's password
// program, the background one (RemoteTips) starts none.
func TestHTTPRemote_RemoteTipsStartsNoAskpass(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script is no program on Windows")
	}
	url, _ := seededHTTPRemote(t)
	dir := t.TempDir()
	calls, script := filepath.Join(dir, "calls"), filepath.Join(dir, "askpass.sh")
	body := "#!/bin/sh\necho called >>'" + calls + "'\ncase \"$1\" in Username*) echo token;; *) echo " + httpTestToken + ";; esac\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	// No git configuration of the machine.
	config := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	refused := func(how string) {
		t.Helper()
		_, err := RemoteTips(ctx, url)
		if err == nil {
			t.Fatalf("%s: RemoteTips got in", how)
		}
		if got := RemoteReason(err); !strings.HasPrefix(got, "git needed credentials and could not ask: ") {
			t.Errorf("%s: reason %q", how, got)
		}
		if _, err := os.Stat(calls); !os.IsNotExist(err) {
			t.Errorf("%s: the password program was called: %v", how, err)
		}
	}

	t.Setenv("GIT_ASKPASS", script)
	if _, err := lsRemoteProbe(ctx, url); err != nil {
		t.Fatalf("lsRemoteProbe through the password program: %v", err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatalf("the password program was not used: %v", err)
	}
	refused("GIT_ASKPASS")

	if err := os.Unsetenv("GIT_ASKPASS"); err != nil {
		t.Fatal(err)
	}
	runIn(t, dir, "config", "--file", config, "core.askPass", script)
	refused("core.askPass")
}

// Fetch and Push set GIT_TERMINAL_PROMPT=0 themselves: a process env that
// allows prompts (a server started from a terminal) must not make a 401 wait
// on /dev/tty (#1004).
func TestHTTPRemote_PushAndFetchNeverPromptOn401(t *testing.T) {
	url, _ := seededHTTPRemote(t)
	good := append(gitxtest.IsolatedEnv(), gitxtest.TokenEnv(writeToken(t, httpTestToken))...)
	dest := filepath.Join(t.TempDir(), "clone")
	if err := Clone(context.Background(), url, dest, good...); err != nil {
		t.Fatal(err)
	}
	runIn(t, dest, "commit", "--allow-empty", "-m", "x")
	t.Setenv("GIT_TERMINAL_PROMPT", "1")
	t.Setenv("GIT_ASKPASS", "")
	t.Setenv("SSH_ASKPASS", "")
	// the machine's git configuration stays out; the token is wrong
	bad := []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=!f() { echo username=token; echo password=wrong; }; f"}
	defer func(d time.Duration) { PushTimeout = d }(PushTimeout)
	PushTimeout = 30 * time.Second
	start := time.Now()
	err := Push(dest, "origin", "main", bad...)
	if err == nil || !strings.Contains(err.Error(), "the credentials were rejected") {
		t.Fatalf("Push with a rejected token: %v, want the credentials-were-rejected remedy", err)
	}
	if time.Since(start) >= PushTimeout {
		t.Fatal("the push waited for a credential prompt")
	}
	if err := Fetch(dest, "origin", bad...); err == nil {
		t.Error("Fetch with a rejected token succeeded")
	}
}
