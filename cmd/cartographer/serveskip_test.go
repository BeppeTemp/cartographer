package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// #1963: a KB declared in kbs[] whose path is missing, or whose remote cannot be
// cloned, is skipped and reported; the healthy KB next to it still mounts.
func TestBootstrapSkipsAKBThatCannotBeMountedOrCloned(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	buf := captureLog(t)
	data := t.TempDir()
	if _, err := kb.Init(filepath.Join(data, "kb-ok")); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Data = data
	cfg.HTTP = "127.0.0.1:0"
	cfg.KBs = []config.KBSpec{
		{Name: "kb-moved", Path: filepath.Join(t.TempDir(), "gone")},
		{Name: "kb-remote", Remote: fileURL(filepath.Join(t.TempDir(), "nowhere.git"))},
	}
	t.Setenv("K_SERVICE", "")

	bs := bootstrapKBs(cfg, func(string) {})
	t.Cleanup(func() {
		for _, ix := range bs.sqlIdxs {
			ix.Close()
		}
	})
	if len(bs.names) != 1 || bs.names[0] != "kb-ok" {
		t.Fatalf("mounted %v, want only kb-ok", bs.names)
	}
	moved, ok := bs.skipped.Lookup("kb-moved")
	if !ok || !strings.Contains(moved.Reason, "path missing: moved? update kbs[].path") || moved.Retrying {
		t.Errorf("kb-moved = %+v", moved)
	}
	if strings.Contains(moved.Reason, "gone") {
		t.Errorf("the reason shown to clients names a server path: %q", moved.Reason)
	}
	remote, ok := bs.skipped.Lookup("kb-remote")
	if !ok || !remote.Retrying || !strings.Contains(remote.Reason, "clone failed") || strings.Contains(remote.Reason, data) || strings.Contains(remote.Reason, "nowhere") {
		t.Errorf("kb-remote = %+v", remote)
	}
	if len(bs.retries) != 1 || bs.retries[0].name != "kb-remote" {
		t.Errorf("retries = %+v, want kb-remote", bs.retries)
	}
	for _, want := range []string{`ERROR: KB "kb-moved"`, `ERROR: KB "kb-remote"`, "is skipped"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, buf.String())
		}
	}
}

// loginRemote is an HTTP remote that asks for a login nobody on the machine
// gives: no credential helper or askpass program answers.
func loginRemote(t *testing.T) *httptest.Server {
	t.Helper()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(remote.Close)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ASKPASS", "")
	t.Setenv("SSH_ASKPASS", "")
	return remote
}

// AC-refusals-name-their-cause-2
func TestAKBWithNoTokenIsLoggedOnOneLine(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	remote := loginRemote(t)
	t.Setenv("K_SERVICE", "")
	oldFirst, oldMax := cloneRetryFirst, cloneRetryMax
	cloneRetryFirst, cloneRetryMax = 5*time.Millisecond, time.Hour
	t.Cleanup(func() { cloneRetryFirst, cloneRetryMax = oldFirst, oldMax })
	buf := captureLog(t)
	cfg := config.Default()
	cfg.Data = t.TempDir()
	cfg.HTTP = "127.0.0.1:0"
	if _, err := kb.Init(filepath.Join(cfg.Data, "kb-ok")); err != nil {
		t.Fatal(err)
	}
	cfg.KBs = []config.KBSpec{{Name: "kb-a", Remote: remote.URL + "/kb-a.git"}}

	bs := bootstrapKBs(cfg, func(string) {})
	t.Cleanup(func() {
		for _, ix := range bs.sqlIdxs {
			ix.Close()
		}
	})
	file := filepath.Join(cfg.CredentialsPath(), "kb-a.token")
	check := func(phrase string) {
		t.Helper()
		var lines []string
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, phrase) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], "ERROR: ") || !strings.Contains(lines[0], file) || strings.Contains(lines[0], "credential helper") {
			t.Errorf("%s: lines %q, want one ERROR line naming %s:\n%s", phrase, lines, file, buf.String())
		}
	}
	check("is skipped, the clone failed")

	// One retry, then the loop waits for an hour and is stopped.
	buf.Reset()
	ctx, cancel := context.WithCancel(t.Context())
	cloneRetryFirst = time.Second
	time.AfterFunc(1500*time.Millisecond, cancel)
	retryClones(ctx, cfg, bs.retries, bs.skipped, func(string) {})
	check("is still skipped")
}

// A clone that fails for another reason than a login, here a host that does not
// exist, is logged with its cause and no word on a token, at start and at a retry.
func TestAKBOnAnUnknownHostIsLoggedWithItsCause(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	t.Setenv("K_SERVICE", "")
	oldFirst, oldMax := cloneRetryFirst, cloneRetryMax
	cloneRetryFirst, cloneRetryMax = time.Second, time.Hour
	t.Cleanup(func() { cloneRetryFirst, cloneRetryMax = oldFirst, oldMax })
	buf := captureLog(t)
	cfg := config.Default()
	cfg.Data = t.TempDir()
	cfg.HTTP = "127.0.0.1:0"
	cfg.KBs = []config.KBSpec{{Name: "kb-a", Remote: "https://nowhere.invalid/kb-a.git"}}

	bs := bootstrapKBs(cfg, func(string) {})
	check := func(phrase string) {
		t.Helper()
		out := buf.String()
		if !strings.Contains(out, phrase) || !strings.Contains(out, "nowhere.invalid") || strings.Contains(out, "token") || strings.Contains(out, "credential") {
			t.Errorf("%s: want the cause and no word on a token:\n%s", phrase, out)
		}
	}
	check("is skipped, the clone failed")

	buf.Reset()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(1500*time.Millisecond, cancel)
	retryClones(ctx, cfg, bs.retries, bs.skipped, func(string) {})
	check("is still skipped")
}

// An ssh remote refused for want of a key names the key file first on the ERROR
// line; a name that does not resolve or a timeout gives no word on keys.
func TestAKBOnSSHIsToldAboutKeysOnlyWhenRefused(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	t.Setenv("K_SERVICE", "")
	t.Setenv("GIT_SSH_VARIANT", "ssh")
	for name, c := range map[string]struct {
		says string
		key  bool
	}{
		"refused":    {"git@example.com: Permission denied (publickey).", true},
		"passphrase": {"Enter passphrase for key: no tty present", true},
		"no name":    {"ssh: Could not resolve hostname example.com: Name or service not known", false},
		"timeout":    {"ssh: connect to host example.com port 22: Connection timed out", false},
	} {
		t.Run(name, func(t *testing.T) {
			// A shell function in place of ssh: git runs the value through sh.
			t.Setenv("GIT_SSH_COMMAND", "f() { echo '"+c.says+"' >&2; exit 255; }; f")
			buf := captureLog(t)
			cfg := config.Default()
			cfg.Data = t.TempDir()
			cfg.HTTP = "127.0.0.1:0"
			cfg.KBs = []config.KBSpec{{Name: "kb-a", Remote: "ssh://git@example.com/user/kb-a.git"}}
			bootstrapKBs(cfg, func(string) {})

			var line string
			for _, l := range strings.Split(buf.String(), "\n") {
				if strings.Contains(l, "is skipped, the clone failed: ") {
					line = l
				}
			}
			_, said, _ := strings.Cut(line, "the clone failed: ")
			file := filepath.Join(cfg.CredentialsPath(), "kb-a.ssh")
			fallback := filepath.Join(cfg.CredentialsPath(), "default.ssh")
			if c.key {
				if !strings.HasPrefix(said, "no ssh credential found") || !strings.Contains(said, file) || !strings.Contains(said, fallback) {
					t.Errorf("want the key files first:\n%s", buf.String())
				}
			} else if said == "" || strings.Contains(said, "credential") || strings.Contains(said, "kb-a.ssh") || strings.Contains(said, "default.ssh") {
				t.Errorf("want the cause and no word on keys:\n%s", buf.String())
			}
		})
	}
}

// AC-registry-skip-reasons-4
func TestSkipReason(t *testing.T) {
	const generic = "the clone failed: the remote did not answer or is not a KB (the server log has the cause)"
	const https = "https://example.com/kb-a.git"
	noPrompt := errors.New("fatal: could not read Username for 'https://example.com': terminal prompts disabled")
	empty, withDefault := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(withDefault, "default.token"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := skipReason(noPrompt, https, "kb-a", empty)
	if !strings.Contains(got, "create kb-a.token or default.token in the server's credentials directory") ||
		strings.Contains(got, empty) || strings.Contains(got, "credential helper") || strings.Contains(got, retryClause) {
		t.Errorf("reason = %q", got)
	}
	pushed := skipReason(scaffoldPushError{err: noPrompt}, https, "kb-a", empty)
	if want := "the scaffold was not pushed: " + missingCredential("kb-a"); pushed != want {
		t.Errorf("scaffold push: reason = %q, want %q", pushed, want)
	}
	today := func(err error) string { return "the clone failed: " + gitx.RemoteRemedy(err.Error()) }
	rejected := errors.New("fatal: Authentication failed for 'https://example.com/kb-a.git'")
	for name, c := range map[string]struct {
		err             error
		remote, credDir string
	}{
		"default.token": {noPrompt, https, withDefault},
		"ssh":           {noPrompt, "git@example.com:kb-a.git", empty},
		"rejected":      {rejected, https, empty},
	} {
		if got, want := skipReason(c.err, c.remote, "kb-a", c.credDir), today(c.err); got != want {
			t.Errorf("%s: reason = %q, want %q", name, got, want)
		}
	}
	for name, err := range map[string]error{
		"wrapped": fmt.Errorf("%w\n%s", errRemoteNotKB, "a hint"),
		"joined":  errors.Join(errRemoteNotKB, errors.New("the clone failed too")),
	} {
		if got, want := skipReason(err, https, "kb-a", empty), errRemoteNotKB.Error()+retryClause; got != want {
			t.Errorf("%s: reason = %q, want %q", name, got, want)
		}
	}
	if got := skipReason(errors.New("secret /srv text"), https, "kb-a", empty); got != generic {
		t.Errorf("plain error: reason = %q", got)
	}
}

// A clone that failed is attempted again with back-off, the reason follows the
// last failure, and once it succeeds the server is asked to restart to mount it.
func TestRetryClonesRestartsOnceTheCloneWorks(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	oldFirst, oldMax := cloneRetryFirst, cloneRetryMax
	cloneRetryFirst, cloneRetryMax = 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { cloneRetryFirst, cloneRetryMax = oldFirst, oldMax })

	tmp := t.TempDir()
	data := filepath.Join(tmp, "data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(tmp, "kb-remote.git")
	kbSourceWithBare(t, filepath.Join(tmp, "src"), bare)
	if err := os.Rename(bare, bare+".later"); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Data = data
	spec := config.KBSpec{Name: "kb-remote", Remote: fileURL(bare)}
	skipped := mcpserver.NewSkippedKBs()
	skipped.Set(mcpserver.SkippedKB{Name: "kb-remote", Reason: "first", Retrying: true})
	restarted := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		retryClones(t.Context(), cfg, []cloneRetry{{spec: spec, name: "kb-remote"}}, skipped, func(string) { restarted <- struct{}{} })
		close(done)
	}()

	// The remote is still away: the retry fails and updates the reason.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if row, _ := skipped.Lookup("kb-remote"); row.Reason != "first" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the retry never ran")
		}
		time.Sleep(2 * time.Millisecond)
	}
	select {
	case <-restarted:
		t.Fatal("restart requested while the clone still fails")
	default:
	}

	// The network is back: the next attempt clones and asks for the restart.
	if err := os.Rename(bare+".later", bare); err != nil {
		t.Fatal(err)
	}
	select {
	case <-restarted:
	case <-time.After(10 * time.Second):
		t.Fatal("no restart after the clone succeeded")
	}
	<-done
	if _, err := os.Stat(filepath.Join(data, "kb-remote", ".git")); err != nil {
		t.Errorf("the KB was not cloned: %v", err)
	}
}

func kbSourceWithBare(t *testing.T, srcDir, bareDir string) {
	t.Helper()
	if _, err := kb.Init(srcDir); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, "", "init", "--bare", bareDir)
	mustRunGit(t, srcDir, "remote", "add", "origin", bareDir)
	mustRunGit(t, srcDir, "push", "origin", "HEAD")
	mustRunGit(t, bareDir, "symbolic-ref", "HEAD", strings.TrimSpace(gitOut(t, srcDir, "symbolic-ref", "HEAD")))
}

func TestStatusAndDoctorReportASkippedKB(t *testing.T) {
	s := statusSnapshot{Schema: statusSchema, Reachable: true, Server: "v1", Client: "v1", ServerURL: "http://127.0.0.1:1/mcp",
		SkippedKBs: []client.SkippedKB{{Name: "kb-moved", Reason: "path missing: moved? update kbs[].path"}}}
	out := withStdout(t, func() { printServerLines(os.Stdout, os.Stderr, s) })
	if !strings.Contains(out, "KB not mounted: kb-moved — path missing: moved? update kbs[].path") {
		t.Errorf("status lacks the skipped KB:\n%s", out)
	}

	facts := serverFacts{health: &client.Health{SkippedKBs: s.SkippedKBs}}
	got := checkSkippedKBs(t.TempDir(), facts, nil)
	if len(got) != 1 || got[0].Severity != doctorWarning || !strings.Contains(got[0].Message, "kb-moved") {
		t.Errorf("doctor findings = %+v", got)
	}
	for reason, want := range map[string]string{
		"path missing: moved? update kbs[].path": "kbs[] entry",
		kb.SettingsFile + ": git_profile":        "fix the KB's " + kb.SettingsFile,
		reservedNameReason:                       "rename the KB",
	} {
		f := serverFacts{health: &client.Health{SkippedKBs: []client.SkippedKB{{Name: "kb-a", Reason: reason}}}}
		if got := checkSkippedKBs(t.TempDir(), f, nil); len(got) != 1 || !strings.Contains(got[0].Fix, want) {
			t.Errorf("reason %q: findings = %+v, want a fix with %q", reason, got, want)
		}
	}
	if got := checkSkippedKBs(t.TempDir(), facts, os.ErrNotExist); len(got) != 0 {
		t.Errorf("unreachable server: findings = %+v, want none", got)
	}
}

// A server run by hand is not restarted by anyone: it says a restart is needed
// and keeps serving; a supervised one asks for the restart.
func TestRestartToMountOnlyUnderASupervisor(t *testing.T) {
	buf := captureLog(t)
	ch := make(chan struct{}, 1)
	requestRestartToMount("kb-remote", false, ch)
	if len(ch) != 0 || !strings.Contains(buf.String(), "restart the server to mount it") {
		t.Errorf("by hand: restart requested=%d, log:\n%s", len(ch), buf.String())
	}
	requestRestartToMount("kb-remote", true, ch)
	if len(ch) != 1 || !strings.Contains(buf.String(), "the server restarts to mount it") {
		t.Errorf("supervised: restart requested=%d, log:\n%s", len(ch), buf.String())
	}

	none := func(string) string { return "" }
	env := func(k, v string) func(string) string {
		return func(g string) string {
			if g == k {
				return v
			}
			return ""
		}
	}
	for name, tc := range map[string]struct {
		getenv func(string) string
		want   bool
	}{
		"terminal":          {none, false},
		"macOS tty":         {env("XPC_SERVICE_NAME", "0"), false},
		"launchd (old)":     {env("XPC_SERVICE_NAME", "io.example.cartographer"), true},
		"systemd (old)":     {env("INVOCATION_ID", "abc"), true},
		"kubernetes":        {env("KUBERNETES_SERVICE_HOST", "10.0.0.1"), true},
		"marker":            {env(supervisedEnv, "1"), true},
		"marker off":        {env(supervisedEnv, "0"), false},
		"marker beats heur": {func(k string) string { return map[string]string{supervisedEnv: "0", "INVOCATION_ID": "x"}[k] }, false},
	} {
		if got := supervisedProcess(tc.getenv); got != tc.want {
			t.Errorf("%s: supervised = %v, want %v", name, got, tc.want)
		}
	}
}

// With `data` configured over HTTP, a sole KB that cannot be mounted leaves the
// server up with no KB (a fresh empty data directory is the same state), where
// without `data` it stops. docs/deployment.md says exactly this.
func TestBootstrapSoleSkippedKBWithDataLeavesTheServerUp(t *testing.T) {
	captureLog(t)
	cfg := config.Default()
	cfg.Data = t.TempDir()
	cfg.HTTP = "127.0.0.1:0"
	cfg.KBs = []config.KBSpec{{Name: "kb-moved", Path: filepath.Join(t.TempDir(), "gone")}}
	t.Setenv("K_SERVICE", "")

	bs := bootstrapKBs(cfg, func(string) {})
	if len(bs.names) != 0 {
		t.Fatalf("mounted %v, want none", bs.names)
	}
	if _, ok := bs.skipped.Lookup("kb-moved"); !ok {
		t.Errorf("the sole KB is not reported as skipped")
	}
}

// The marker the Windows service records in its env file makes `serve`
// supervised without any flag on the task's command line (#2094), and an
// existing marker of the process wins over it.
func TestServeReadsTheSupervisionMarkerFromTheEnvFileBesideTheConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "server.yaml")
	if got := serviceEnvFile("", cfg); got != "" {
		t.Fatalf("no env file beside the config, got %q", got)
	}
	if got := serviceEnvFile("", ""); got != "" {
		t.Fatalf("no config, got %q", got)
	}
	envPath := filepath.Join(dir, "service.env")
	if err := os.WriteFile(envPath, []byte("CARTOGRAPHER_SUPERVISED=1\nHTTPS_PROXY=http://proxy.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serviceEnvFile("", cfg); got != envPath {
		t.Fatalf("derived env file = %q, want %q", got, envPath)
	}
	if got := serviceEnvFile("/explicit.env", cfg); got != "/explicit.env" {
		t.Fatalf("--env-file must win, got %q", got)
	}

	t.Setenv(supervisedEnv, "")
	t.Setenv("HTTPS_PROXY", "")
	applyEnvFile(envPath, false)
	if !supervisedProcess(os.Getenv) {
		t.Error("the marker in the env file must make the process supervised")
	}
	if os.Getenv("HTTPS_PROXY") != "http://proxy.example.com" {
		t.Error("the proxy variable must still be applied")
	}

	t.Setenv(supervisedEnv, "0")
	applyEnvFile(envPath, false)
	if supervisedProcess(os.Getenv) {
		t.Error("a marker the process was started with must win over the file")
	}
}

// The implicit read of the env file beside the config keeps the variables the
// process already has; an explicit --env-file replaces them.
func TestImplicitEnvFileKeepsTheProcessEnvironment(t *testing.T) {
	envPath := filepath.Join(t.TempDir(), "service.env")
	if err := os.WriteFile(envPath, []byte("HTTPS_PROXY=http://file.example.com\nNO_PROXY=file.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTPS_PROXY", "http://shell.example.com")
	t.Setenv("NO_PROXY", "")
	applyEnvFile(envPath, true)
	if got := os.Getenv("HTTPS_PROXY"); got != "http://shell.example.com" {
		t.Errorf("implicit read replaced the shell's HTTPS_PROXY: %q", got)
	}
	if got := os.Getenv("NO_PROXY"); got != "file.example.com" {
		t.Errorf("implicit read must fill an unset variable, got %q", got)
	}
	applyEnvFile(envPath, false)
	if got := os.Getenv("HTTPS_PROXY"); got != "http://file.example.com" {
		t.Errorf("explicit --env-file must replace, got %q", got)
	}
}
