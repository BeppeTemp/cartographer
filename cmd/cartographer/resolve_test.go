package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// writeClientConfig writes a minimal .cartographer.yaml into home so
// clientconfig.Load(home) succeeds — home must already be $HOME for the
// test (see setHome(t, home) in each test below), since cmdResolve
// resolves the config dir via clientconfig.TargetDir() (os.UserHomeDir()).
func writeClientConfig(t *testing.T, home, extra string) {
	t.Helper()
	content := "server_url: https://existing.example.test/mcp\nserver_name: cartographer\n" + extra
	if err := os.WriteFile(filepath.Join(home, ".cartographer.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCmdResolve_UsageErrors(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)

	cases := [][]string{
		{},
		{"bogus"},
		{"repo:"},
		{"weird:key"},
		{"path:a|b"},
		{"path:a\nb"},
		{"a", "b"},
	}
	for _, args := range cases {
		if code := cmdResolve(args); code != 2 {
			t.Errorf("cmdResolve(%v) = %d, want 2", args, code)
		}
	}
}

// #2497: -h printed only "Usage of resolve:"; the help names the argument's
// syntax and the exit codes, on stdout with exit 0, wherever -h stands.
func TestCmdResolve_HelpNamesSyntaxAndExitCodes(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	for _, args := range [][]string{{"-h"}, {"--help"}, {"repo", "-h"}, {"path:x", "--help"}} {
		var code int
		out := withStdout(t, func() { code = cmdResolve(args) })
		if code != 0 {
			t.Errorf("cmdResolve(%v) = %d, want 0", args, code)
		}
		for _, want := range []string{"Usage: cartographer resolve repo:<key>|path:<name>", "Exit codes:", "cartographer paths set"} {
			if !strings.Contains(out, want) {
				t.Errorf("cmdResolve(%v) stdout lacks %q:\n%s", args, want, out)
			}
		}
	}
	// An unknown flag stays a usage error, its usage on stderr.
	var code int
	errOut := withStderr(t, func() { code = cmdResolve([]string{"--bogus"}) })
	if code != 2 || !strings.Contains(errOut, "repo:<key>|path:<name>") {
		t.Errorf("cmdResolve(--bogus) = %d, stderr %q; want 2 and the usage", code, errOut)
	}
}

func TestCmdResolve_PathResolved(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "paths:\n  design: /mnt/design\n")

	out := withStdout(t, func() {
		if code := cmdResolve([]string{"path:design"}); code != 0 {
			t.Errorf("cmdResolve = %d, want 0", code)
		}
	})
	if strings.TrimSpace(out) != "/mnt/design" {
		t.Errorf("output = %q, want /mnt/design", out)
	}
}

func TestCmdResolve_PathNotFound(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")

	assertNotFoundHint(t, "path:missing")
}

func TestCmdResolve_RepoViaManualPathsOverride(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "paths:\n  cartographer: /home/x/repos/cartographer\n")

	out := withStdout(t, func() {
		if code := cmdResolve([]string{"repo:cartographer"}); code != 0 {
			t.Errorf("cmdResolve = %d, want 0", code)
		}
	})
	if strings.TrimSpace(out) != "/home/x/repos/cartographer" {
		t.Errorf("output = %q, want /home/x/repos/cartographer", out)
	}
}

func TestCmdResolve_RepoNotFound(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	// search_roots defaults to ~/Documents, which doesn't exist in this temp
	// home: Scan finds nothing, Resolve must report a clean not-found error.
	writeClientConfig(t, home, "")

	assertNotFoundHint(t, "repo:nonexistent")
}

// assertNotFoundHint checks the not-found contract: exit 1, empty stdout, and
// a stderr hint naming both fixing commands with the kind and key filled in.
func assertNotFoundHint(t *testing.T, arg string) {
	t.Helper()
	var code int
	var stderr string
	stdout := withStdout(t, func() {
		stderr = withStderr(t, func() { code = cmdResolve([]string{arg}) })
	})
	if code != 1 {
		t.Errorf("cmdResolve = %d, want 1", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	for _, want := range []string{"cartographer paths set " + arg + " <path>", "cartographer paths suggest"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
}

func TestCmdResolve_MalformedArgumentHasNoHint(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")

	for _, arg := range []string{"foo:bar", "repo:"} {
		var code int
		stderr := withStderr(t, func() { code = cmdResolve([]string{arg}) })
		if code != 2 {
			t.Errorf("cmdResolve(%q) = %d, want 2", arg, code)
		}
		if strings.Contains(stderr, "paths set") || !strings.Contains(stderr, "expected repo:<key> or path:<name>") {
			t.Errorf("stderr for %q = %q", arg, stderr)
		}
	}
}

func TestCmdResolve_NoConfigFileStillWorks(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	// No .cartographer.yaml at all: cmdResolve must fall back to
	// clientconfig.Default() rather than requiring `connect` first.
	if code := cmdResolve([]string{"path:missing"}); code != 1 {
		t.Errorf("cmdResolve = %d, want 1 (clean not-found, not a config error)", code)
	}
}

func TestCmdResolve_PathExpandsHome(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "paths:\n  mine: \"~/design\"\n")

	out := withStdout(t, func() {
		if code := cmdResolve([]string{"path:mine"}); code != 0 {
			t.Errorf("cmdResolve = %d, want 0", code)
		}
	})
	want := filepath.Join(home, "design")
	if strings.TrimSpace(out) != want {
		t.Errorf("output = %q, want %q", strings.TrimSpace(out), want)
	}
}

func TestRunDispatchesResolve(t *testing.T) {
	old := resolveFn
	defer func() { resolveFn = old }()

	called := false
	resolveFn = func(args []string) int {
		called = true
		return 0
	}
	if code := run([]string{"resolve", "path:x"}); code != 0 {
		t.Errorf("run(resolve) = %d, want 0", code)
	}
	if !called {
		t.Error("resolveFn was not invoked by run()")
	}
}

// #2484: resolve answers what sync answers for a key only the KB's declared
// default resolves, reading the declaration from the lockfile (no server).
func TestCmdResolve_DeclaredDefault(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")
	if err := os.MkdirAll(filepath.Join(home, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(home, "src", "tool")
	if err := os.MkdirAll(filepath.Join(clone, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": {PlaceholderDecls: map[string]contract.PathDecl{
		"path:shared_drive": {Description: "d", Default: "~/shared"},
		"path:absent":       {Description: "d", Default: "~/nowhere"},
		"repo:tool":         {Description: "d", Default: "~/src/tool"},
	}}}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}

	for arg, want := range map[string]string{
		"path:shared_drive": filepath.Join(home, "shared"),
		"repo:tool":         clone,
	} {
		out := withStdout(t, func() {
			if code := cmdResolve([]string{arg}); code != 0 {
				t.Errorf("cmdResolve(%s) = %d, want 0", arg, code)
			}
		})
		if strings.TrimSpace(out) != want {
			t.Errorf("%s = %q, want %q", arg, out, want)
		}
	}
	// A repo key found in the index by the remote its KB declares.
	remoteClone := filepath.Join(home, "Documents", "other-name")
	if err := os.MkdirAll(filepath.Join(remoteClone, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitCfg := "[remote \"origin\"]\n\turl = https://example.com/team/remote-tool.git\n"
	if err := os.WriteFile(filepath.Join(remoteClone, ".git", "config"), []byte(gitCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	lf.Providers["claude"].PlaceholderDecls["repo:remote-tool"] = contract.PathDecl{Description: "d", Remote: "example.com/team/remote-tool"}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() {
		if code := cmdResolve([]string{"repo:remote-tool"}); code != 0 {
			t.Errorf("cmdResolve(repo:remote-tool) = %d, want 0", code)
		}
	})
	if strings.TrimSpace(out) != remoteClone {
		t.Errorf("repo:remote-tool = %q, want %q", out, remoteClone)
	}
	// A default that does not exist here is not a path; an explicit paths:
	// entry wins over a default.
	assertNotFoundHint(t, "path:absent")
	writeClientConfig(t, home, "paths:\n  shared_drive: /mnt/other\n")
	out = withStdout(t, func() { cmdResolve([]string{"path:shared_drive"}) })
	if strings.TrimSpace(out) != "/mnt/other" {
		t.Errorf("explicit entry lost to the default: %q", out)
	}
}

func TestCmdResolve_InvalidKeyHintsARename(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	var code int
	stderr := withStderr(t, func() { code = cmdResolve([]string{"path:a|b"}) })
	if code != 2 || !strings.Contains(stderr, "not a valid key") || !strings.Contains(stderr, "rename the key in the KB") || strings.Contains(stderr, "paths set <") {
		t.Errorf("code %d, stderr %q", code, stderr)
	}
}
