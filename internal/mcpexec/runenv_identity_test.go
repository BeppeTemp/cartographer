package mcpexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every test of this package sees the same account, a different one from the
// caller's HOME and USER in runEnvDeps: the point of the finding is that the
// caller's values never reach the script.
func init() {
	runIdentity = func() (string, string, error) { return "/acct", "acct", nil }
}

func withIdentity(t *testing.T, f func() (string, string, error)) {
	t.Helper()
	old := runIdentity
	runIdentity = f
	t.Cleanup(func() { runIdentity = old })
}

// HOME, USER and LOGNAME come from the user database, never from the caller.
func TestResolveEnvTakesHomeAndUserFromTheAccountNotTheCaller(t *testing.T) {
	d := runEnvDeps()
	d.env = append(d.env, "LOGNAME=agent", "HOME=/agent/h")
	l, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "MODE", Value: "fast"}})
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(l.Env)
	if got["HOME"] != "/acct" || got["USER"] != "acct" || got["LOGNAME"] != "acct" {
		t.Fatalf("identity = %v", l.Env)
	}
	if got["LC_ALL"] != "C" {
		t.Fatalf("the other allow-listed variables are still the caller's: %v", l.Env)
	}
	for _, e := range l.Env {
		if strings.Contains(e, "/agent/h") || strings.Contains(e, "=agent") || e == "HOME=/h" {
			t.Fatalf("the caller's identity reached the script: %q", e)
		}
	}
}

// A failed lookup refuses, naming the reason, and never falls back to the
// caller's HOME.
func TestResolveEnvRefusesWhenTheAccountCannotBeLooked(t *testing.T) {
	for name, f := range map[string]func() (string, string, error){
		"error":      func() (string, string, error) { return "", "", errors.New("no such user") },
		"empty home": func() (string, string, error) { return "", "acct", nil },
		"empty name": func() (string, string, error) { return "/acct", "", nil },
	} {
		t.Run(name, func(t *testing.T) {
			withIdentity(t, f)
			d := runEnvDeps()
			_, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", nil)
			if err == nil || !strings.Contains(err.Error(), "user database") || strings.Contains(err.Error(), "/h") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// The minimum applies to the form the writer masks too: the value without its
// trailing CR and LF.
func TestResolveEnvRefusesAValueThatIsShortOnceTrimmed(t *testing.T) {
	for _, v := range []string{"abcde\n", "ab\n\n\n\n", "abcde\r\n"} {
		d := runEnvDeps()
		d.secrets["services/svc#TOKEN"] = v
		_, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "API_TOKEN", Value: tokenRefEntry}})
		if err == nil || !strings.Contains(err.Error(), "shorter than") || strings.Contains(err.Error(), "abcde") {
			t.Fatalf("%q: err = %v", v, err)
		}
	}
	d := runEnvDeps()
	d.secrets["services/svc#TOKEN"] = "abcdef\n"
	if _, err := ResolveEnv(context.Background(), d, "kb-a", "skill/tool", []EnvEntry{{Name: "API_TOKEN", Value: tokenRefEntry}}); err != nil {
		t.Fatalf("a 6 byte value with a newline is fine: %v", err)
	}
}

// The private directory is made under the account's home from the user
// database, not under the caller's $HOME.
func TestPrepareRunMakesTheDirectoryUnderTheAccountHomeNotTheCallers(t *testing.T) {
	f := newRunFixture(t)
	f.deps.ClientDir = ""
	account, caller := t.TempDir(), t.TempDir()
	t.Setenv("HOME", caller)
	t.Setenv("USERPROFILE", caller)
	withIdentity(t, func() (string, string, error) { return account, "acct", nil })
	p, err := PrepareRun(context.Background(), f.deps, "kb-a/deploy/scripts/go.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Cleanup()
	if want := filepath.Join(account, ".cartographer", "run"); filepath.Dir(p.Dir) != want {
		t.Fatalf("directory %q is not under %q", p.Dir, want)
	}
	if _, err := os.Stat(filepath.Join(caller, ".cartographer")); !os.IsNotExist(err) {
		t.Fatalf("something was made under the caller's HOME: %v", err)
	}

	// No account, no run, and no fallback to the caller's HOME.
	withIdentity(t, func() (string, string, error) { return "", "", errors.New("no such user") })
	if _, err := PrepareRun(context.Background(), f.deps, "kb-a/deploy/scripts/go.sh"); err == nil || !strings.Contains(err.Error(), "user database") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(caller, ".cartographer")); !os.IsNotExist(err) {
		t.Fatalf("the caller's HOME was used as a fallback: %v", err)
	}
}
