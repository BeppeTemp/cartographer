package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scaffoldRemoteWithHistory is a bare repository whose main branch holds a
// source file, and its refs.
func scaffoldRemoteWithHistory(t *testing.T) (remote, refs string) {
	t.Helper()
	remote, work := filepath.Join(t.TempDir(), "remote.git"), t.TempDir()
	run := func(args ...string) string {
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "--bare", "-b", "main", remote)
	run("init", "-b", "main", work)
	if err := os.WriteFile(filepath.Join(work, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("-C", work, "add", ".")
	run("-C", work, "-c", "user.name=User", "-c", "user.email=user@example.com", "commit", "-m", "code")
	run("-C", work, "push", remote, "main")
	return remote, run("-C", remote, "show-ref")
}

func testScaffoldAuthor(string) (string, string, bool) { return "User", "user@example.com", false }

func TestScaffoldKBOnRemote_NoOrphan(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not in PATH")
	}
	// "main" exists on the remote, "kb" does not: both are refused alike.
	for _, branch := range []string{"kb", "main"} {
		remote, before := scaffoldRemoteWithHistory(t)
		data := t.TempDir()
		var w bytes.Buffer
		_, err := scaffoldKBOnRemote(scaffoldOptions{
			dataDir: data, name: "kb-a", remote: remote, branch: branch, noOrphan: true,
			author: testScaffoldAuthor, w: &w,
		})
		if err == nil || err.Error() != noOrphanRefusal || !strings.Contains(w.String(), noOrphanRefusal) {
			t.Errorf("branch %s: err = %v, diagnostics %q, want the refusal", branch, err, w.String())
		}
		out, gerr := exec.Command("git", "-C", remote, "show-ref").Output()
		if gerr != nil || string(out) != before {
			t.Errorf("branch %s: remote refs = %q (%v), want %q", branch, out, gerr, before)
		}
		if _, serr := os.Stat(filepath.Join(data, "kb-a")); !os.IsNotExist(serr) {
			t.Errorf("branch %s: the KB folder was left behind (%v)", branch, serr)
		}
	}
}

// AC-kb-registry-14: `kb create` is pinned by the unchanged tests of
// kbcmd_test.go; here, what the extraction added: the writer and the environment.
func TestScaffoldKBOnRemote_WriterAndEnv(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not in PATH")
	}
	remote, _ := scaffoldRemoteWithHistory(t)
	// The remote resolves only through the given environment.
	env := []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=url." + remote + ".insteadOf",
		"GIT_CONFIG_VALUE_0=https://git.example.com/org/kb-a.git",
	}
	var w bytes.Buffer
	var err error
	stderr := withStderr(t, func() {
		_, err = scaffoldKBOnRemote(scaffoldOptions{
			dataDir: t.TempDir(), name: "kb-a", remote: "https://git.example.com/org/kb-a.git", env: env,
			author: testScaffoldAuthor, w: &w,
		})
	})
	if err == nil || !strings.Contains(w.String(), "already has commits") {
		t.Errorf("err = %v, diagnostics %q, want the history refusal read through env", err, w.String())
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want the diagnostics on the writer only", stderr)
	}

	// An empty remote with a wanted branch: both pushes go through env.
	empty := filepath.Join(t.TempDir(), "empty.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", empty).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	env[1] = "GIT_CONFIG_KEY_0=url." + empty + ".insteadOf"
	w.Reset()
	res, err := scaffoldKBOnRemote(scaffoldOptions{
		dataDir: t.TempDir(), name: "kb-a", remote: "https://git.example.com/org/kb-a.git", branch: "kb", env: env,
		author: testScaffoldAuthor, w: &w,
	})
	if err != nil || res.originBranch != "main" || res.branch != "kb" {
		t.Fatalf("result = %+v, err = %v, diagnostics %q", res, err, w.String())
	}
	out, err := exec.Command("git", "-C", empty, "for-each-ref", "--format=%(refname:short)", "refs/heads").Output()
	if err != nil || string(out) != "kb\nmain\n" {
		t.Errorf("remote branches = %q (%v), want kb and main", out, err)
	}
}
