package mcpexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// kcValue is built at run time so the file holds no secret-shaped literal (D1202).
var kcValue = "kc" + "-" + strings.Repeat("Q7", 6)

const kcStdioDesc = `{"type":"stdio","command":"srv","env":{"API_KEY":"${keychain:svc-a/acct.1}"}}`
const kcHTTPDesc = `{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${keychain:svc-a/acct.1}"}}`

type kcCall struct {
	path string
	argv []string
	env  []string
}

// fakeKeychain swaps the seams: the platform, the tool lookup and the runner.
func fakeKeychain(t *testing.T, goos string, stdout string, status int, runErr error) *[]kcCall {
	t.Helper()
	var calls []kcCall
	oldGOOS, oldRun, oldStat, oldDirs := keychainGOOS, keychainRun, keychainStat, keychainToolDirs
	t.Cleanup(func() { keychainGOOS, keychainRun, keychainStat, keychainToolDirs = oldGOOS, oldRun, oldStat, oldDirs })
	dir := t.TempDir()
	tool := filepath.Join(dir, "secret-tool")
	if err := os.WriteFile(tool, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	keychainToolDirs = []string{dir}
	keychainGOOS = goos
	keychainStat = func(p string) (os.FileInfo, error) {
		if p == "/usr/bin/security" {
			p = tool
		}
		return os.Stat(p)
	}
	keychainRun = func(_ context.Context, path string, argv, env []string) ([]byte, int, error) {
		calls = append(calls, kcCall{path, argv, env})
		return []byte(stdout), status, runErr
	}
	return &calls
}

// AC-secrets-run-14
func TestKeychainReadArgvAndEnv(t *testing.T) {
	t.Setenv("CARTOGRAPHER_TOKEN", kcValue+"-token")
	t.Setenv("UNRELATED_VAR", "x")
	t.Setenv("HOME", "/home/user")
	for _, goos := range []string{"darwin", "linux"} {
		calls := fakeKeychain(t, goos, kcValue+"\n", 0, nil)
		got, err := osKeychain{}.Read(context.Background(), "svc-a", "acct.1")
		if err != nil || got != kcValue {
			t.Fatalf("%s: %q %v", goos, got, err)
		}
		c := (*calls)[0]
		want := map[string][]string{
			"darwin": {"find-generic-password", "-s", "svc-a", "-a", "acct.1", "-w"},
			"linux":  {"lookup", "service", "svc-a", "account", "acct.1"},
		}[goos]
		if strings.Join(c.argv, " ") != strings.Join(want, " ") {
			t.Fatalf("%s argv = %v", goos, c.argv)
		}
		if !filepath.IsAbs(c.path) && !strings.HasPrefix(c.path, "/") {
			t.Fatalf("%s tool path not absolute: %s", goos, c.path)
		}
		for _, a := range c.argv {
			if strings.Contains(a, kcValue) {
				t.Fatalf("value in argv")
			}
		}
		for _, e := range c.env {
			k, _, _ := strings.Cut(e, "=")
			switch k {
			case "HOME", "USER", "LOGNAME", "LANG", "DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR":
			default:
				t.Fatalf("%s: reader inherited %s", goos, k)
			}
			if strings.Contains(e, "token") {
				t.Fatalf("token variable reached the reader")
			}
		}
	}
}

func TestKeychainReadTrimsOneNewline(t *testing.T) {
	fakeKeychain(t, "linux", kcValue+"\n\n", 0, nil)
	got, err := osKeychain{}.Read(context.Background(), "s", "a")
	if err != nil || got != kcValue+"\n" {
		t.Fatalf("%q %v", got, err)
	}
}

// AC-secrets-run-15
func TestKeychainReadFailures(t *testing.T) {
	const sentinel = "STDERR-SENTINEL"
	cases := []struct {
		name   string
		goos   string
		out    string
		status int
		runErr error
		tools  bool
		want   string
	}{
		{"nonzero darwin", "darwin", "", 44, nil, true, "no such item"},
		{"nonzero linux", "linux", "", 1, nil, true, "no such item"},
		{"other status", "linux", "", 7, nil, true, "exit 7"},
		{"empty", "linux", "\n", 0, nil, true, "empty"},
		{"cannot run", "linux", "", 0, errors.New(sentinel), true, "could not be run"},
		{"missing tool", "linux", "", 0, nil, false, "secret-tool was not found"},
		{"windows", "windows", "", 0, nil, true, "not supported on windows"},
		{"plan9", "plan9", "", 0, nil, true, "not supported on plan9"},
	}
	for _, c := range cases {
		calls := fakeKeychain(t, c.goos, c.out, c.status, c.runErr)
		if !c.tools {
			keychainToolDirs = []string{t.TempDir()}
		}
		_, err := osKeychain{}.Read(context.Background(), "svc-a", "acct.1")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if strings.Contains(err.Error(), sentinel) {
			t.Fatalf("%s: the reader's text reached the error", c.name)
		}
		if c.want != "not supported on windows" && c.want != "not supported on plan9" && c.want != "secret-tool was not found" {
			if !strings.Contains(err.Error(), "svc-a/acct.1") {
				t.Fatalf("%s: error does not name service/account: %v", c.name, err)
			}
		} else if len(*calls) != 0 {
			t.Fatalf("%s: the reader ran", c.name)
		}
	}
}

// AC-secrets-run-15: a timeout kills the reader.
func TestKeychainTimeoutKillsReader(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no sleep tool")
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err = runKeychainTool(ctx, sleep, []string{"30"}, nil)
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("the reader was not stopped: %v after %s", err, time.Since(start))
	}
	// And through Read: a deadline reads as a timeout, naming the item.
	fakeKeychain(t, "linux", "", 0, nil)
	keychainRun = func(ctx context.Context, _ string, _, _ []string) ([]byte, int, error) {
		<-ctx.Done()
		return nil, 0, ctx.Err()
	}
	old := keychainTimeoutForTest(50 * time.Millisecond)
	defer old()
	_, err = osKeychain{}.Read(context.Background(), "svc-a", "acct.1")
	if err == nil || !strings.Contains(err.Error(), "svc-a/acct.1") || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("timeout error: %v", err)
	}
}

// AC-secrets-run-16
func TestKeychainValueInLaunchNotInReports(t *testing.T) {
	for _, desc := range []string{kcStdioDesc, kcHTTPDesc} {
		fakeKeychain(t, "linux", kcValue+"\n", 0, nil)
		d := newDeps(desc)
		d.tokenEnv = "CARTOGRAPHER_TOKEN"
		l, err := Resolve(context.Background(), d, "kb-a/svc")
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := envOf(l, "API_KEY"); v != kcValue && l.Headers["Authorization"] != "Bearer "+kcValue {
			t.Fatalf("value absent from Env and Headers")
		}
		for _, out := range []string{l.String(), fmt.Sprintf("%#v", *l), fmt.Sprintf("%+v", l.Redacted())} {
			if strings.Contains(out, kcValue) {
				t.Fatalf("a value leaked: %s", out)
			}
		}
		found := false
		for _, p := range l.Pieces() {
			found = found || p == kcValue
		}
		if !found {
			t.Fatalf("the value is not among the pieces to scrub")
		}
		if d.secretHit != 0 {
			t.Fatalf("a keychain reference made a server secret call")
		}
	}
}

// A failing read is an error without the value, before the server starts, and
// an error of a later call scrubs a value read earlier.
func TestKeychainLaunchErrors(t *testing.T) {
	fakeKeychain(t, "linux", "", 1, nil)
	_, err := Resolve(context.Background(), newDeps(kcStdioDesc), "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), "svc-a/acct.1") {
		t.Fatalf("%v", err)
	}
	// Unsupported OS: before any secret is read.
	fakeKeychain(t, "windows", "", 0, nil)
	d := newDeps(`{"type":"stdio","command":"srv","env":{"A":"${secret:services/svc#TOKEN}","B":"${keychain:svc-a/acct.1}"}}`)
	_, err = Resolve(context.Background(), d, "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), "not supported on windows") || d.secretHit != 0 {
		t.Fatalf("%v hits=%d", err, d.secretHit)
	}
}

type fakeReaderDeps struct {
	*fakeDeps
	got []string
}

func (f *fakeReaderDeps) Read(_ context.Context, service, account string) (string, error) {
	f.got = append(f.got, service+"/"+account)
	return kcValue, nil
}

// A Deps that is its own KeychainReader is used instead of the OS tool.
func TestKeychainDepsReaderWins(t *testing.T) {
	fakeKeychain(t, "windows", "", 0, nil)
	d := &fakeReaderDeps{fakeDeps: newDeps(kcStdioDesc)}
	l, err := Resolve(context.Background(), d, "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := envOf(l, "API_KEY"); v != kcValue || len(d.got) != 1 || d.got[0] != "svc-a/acct.1" {
		t.Fatalf("%q %v", v, d.got)
	}
}

// keychainTimeoutForTest shortens the read timeout; the returned func restores it.
func keychainTimeoutForTest(d time.Duration) func() {
	old := keychainTimeout
	keychainTimeout = d
	return func() { keychainTimeout = old }
}

// The reader's stdout is capped: a runaway reader is stopped and the error holds no value.
func TestKeychainOutputCap(t *testing.T) {
	fakeKeychain(t, "linux", "", 0, errKeychainTooLong)
	_, err := osKeychain{}.Read(context.Background(), "svc-a", "acct.1")
	if err == nil || !strings.Contains(err.Error(), "64 KiB") || !strings.Contains(err.Error(), "svc-a/acct.1") {
		t.Fatalf("%v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	yes, lerr := exec.LookPath("yes")
	if lerr != nil {
		t.Skip("no yes")
	}
	_, _, err = runKeychainTool(context.Background(), yes, []string{kcValue}, nil)
	if !errors.Is(err, errKeychainTooLong) {
		t.Fatalf("a runaway reader was not capped: %v", err)
	}
}
