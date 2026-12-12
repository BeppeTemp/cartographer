package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/hooks"
)

// fileFixture starts a reloader whose only token lives in a file.
func fileFixture(t *testing.T, extra string) (r *authReloader, store *auth.TokenStore, cfgPath, tokPath string) {
	t.Helper()
	tokPath = filepath.Join(t.TempDir(), "ci-token")
	if err := os.WriteFile(tokPath, []byte("tok-one-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "http: \"127.0.0.1:9090\"\nauth:\n  mode: on\n  tokens:\n    - {id: ci, token_file: '" + tokPath + "', scopes: [kb:kb-a:rw]}\n" + extra
	r, store, cfgPath = reloadFixture(t, body)
	return r, store, cfgPath, tokPath
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func accepted(store *auth.TokenStore, tok string) bool { _, ok := store.Validate(tok); return ok }

// AC-token-files-8
func TestPollPicksUpARotatedTokenFileWithNoConfigEdit(t *testing.T) {
	r, store, _, tok := fileFixture(t, "")
	buf := reloadLog(t)
	if !accepted(store, "tok-one-0123456789") {
		t.Fatal("the started token is refused")
	}
	writeFile(t, tok, "tok-two-0123456789\n")
	r.poll()
	if accepted(store, "tok-one-0123456789") || !accepted(store, "tok-two-0123456789") {
		t.Fatal("the rotation was not applied")
	}
	if out := buf.String(); !strings.Contains(out, "1 changed") || strings.Contains(out, "tok-two") || strings.Contains(out, tok) {
		t.Errorf("log = %q", out)
	}
	r.poll() // nothing changed: silent
	if strings.Count(buf.String(), "auth reloaded") != 1 {
		t.Errorf("a second tick logged again:\n%s", buf)
	}
}

// AC-token-files-9: the projected-volume swap, a directory symlink flipped.
func TestPollSeesADirectorySymlinkFlip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	base := t.TempDir()
	for d, v := range map[string]string{"v1": "tok-one-0123456789", "v2": "tok-two-0123456789"} {
		if err := os.Mkdir(filepath.Join(base, d), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(base, d, "token"), v+"\n")
	}
	data := filepath.Join(base, "..data")
	if err := os.Symlink("v1", data); err != nil {
		t.Fatal(err)
	}
	tokPath := filepath.Join(base, "token")
	if err := os.Symlink(filepath.Join("..data", "token"), tokPath); err != nil {
		t.Fatal(err)
	}
	body := "http: \"127.0.0.1:9090\"\nauth:\n  mode: on\n  tokens:\n    - {id: ci, token_file: '" + tokPath + "', scopes: [kb:kb-a:rw]}\n"
	r, store, _ := reloadFixture(t, body)
	reloadLog(t)
	tmp := filepath.Join(base, "..data_tmp")
	if err := os.Symlink("v2", tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, data); err != nil {
		t.Fatal(err)
	}
	r.poll()
	if !accepted(store, "tok-two-0123456789") || accepted(store, "tok-one-0123456789") {
		t.Fatal("the symlink flip was not seen")
	}
}

// AC-token-files-10 and AC-token-files-11 (the reloader half).
func TestBadTokenFileKeepsThePreviousTokenLogsOnceAndReports(t *testing.T) {
	r, store, _, tok := fileFixture(t, "")
	buf := reloadLog(t)
	health := &authReloadHealth{}
	r.health = health
	for name, bad := range map[string]string{"empty": "\n", "bad_format": "tok two", "too_long": strings.Repeat("a", 5000)} {
		buf.Reset()
		writeFile(t, tok, bad)
		for i := 0; i < 3; i++ {
			r.poll()
		}
		if !accepted(store, "tok-one-0123456789") || store.TokenCount() != 1 {
			t.Fatalf("%s: the previous token was lost", name)
		}
		if got := strings.Count(buf.String(), "kept the previous token: "+name); got != 1 {
			t.Errorf("%s: logged %d times over three ticks:\n%s", name, got, buf)
		}
		if h := health.get(); len(h.TokenFiles) != 1 || h.TokenFiles[0] != "ci" {
			t.Errorf("%s: health = %+v", name, h)
		}
		if strings.Contains(buf.String(), tok) || strings.Contains(buf.String(), "tok two") {
			t.Errorf("%s: path or content in the log:\n%s", name, buf)
		}
		writeFile(t, tok, "tok-one-0123456789\n") // back to the started value: valid again
		r.poll()
		if h := health.get(); len(h.TokenFiles) != 0 {
			t.Errorf("%s: health not cleared: %+v", name, h)
		}
		if !strings.Contains(buf.String(), "is valid again") {
			t.Errorf("%s: recovery not logged:\n%s", name, buf)
		}
	}
	// A missing file is a class too, and deleting it revokes nothing.
	buf.Reset()
	if err := os.Remove(tok); err != nil {
		t.Fatal(err)
	}
	r.poll()
	if !accepted(store, "tok-one-0123456789") || !strings.Contains(buf.String(), "unreadable") {
		t.Errorf("deleted file: accepted=%v log=%s", accepted(store, "tok-one-0123456789"), buf)
	}
}

// A reload with an unrelated config edit and a broken file applies the rest and
// keeps the file's token.
func TestUnrelatedEditAndABrokenFileApplyTheRest(t *testing.T) {
	r, store, cfgPath, tok := fileFixture(t, "")
	reloadLog(t)
	writeFile(t, tok, "")
	body, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, cfgPath, string(body)+"    - {id: extra, token: tok-extra-0123456789, scopes: [kb:kb-a:r]}\n")
	r.poll()
	if !accepted(store, "tok-one-0123456789") || !accepted(store, "tok-extra-0123456789") {
		t.Fatal("the rest of the reload was not applied with the file kept")
	}
}

// AC-token-files-19: a config file that cannot be loaded does not block the
// pickup of a rotated token file.
func TestUnreadableConfigDoesNotBlockATokenFileRotation(t *testing.T) {
	r, store, cfgPath, tok := fileFixture(t, "")
	buf := reloadLog(t)
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	r.poll()
	writeFile(t, tok, "tok-two-0123456789\n")
	r.poll()
	if !accepted(store, "tok-two-0123456789") || accepted(store, "tok-one-0123456789") {
		t.Fatalf("the rotation was blocked by the unreadable config:\n%s", buf)
	}
	if strings.Count(buf.String(), "unreadable") != 1 {
		t.Errorf("the unreadable config is logged more than once:\n%s", buf)
	}
}

func hookFixture(t *testing.T) (reg *hooks.Registry, dir string, seen *atomic.Value) {
	t.Helper()
	seen = &atomic.Value{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"version":1}`))
	}))
	t.Cleanup(s.Close)
	dir = t.TempDir()
	writeFile(t, filepath.Join(dir, "acme.token"), "hook-one\n")
	h := hooks.Hook{Name: "acme/review", Point: hooks.PointWriteVeto, Plugin: "acme", URL: s.URL, Credential: "acme.token", FailurePolicy: hooks.FailClosed}
	reg, err := hooks.NewRegistry([]hooks.Hook{h}, hooks.Options{CredentialsDir: dir, Approved: func(string, string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	return reg, dir, seen
}

// AC-token-files-12: the poll and SIGHUP carry a rotated hook credential, and a
// bad file keeps the previous one and reports.
func TestHookCredentialRotationOnThePollAndOnSIGHUP(t *testing.T) {
	r, _, _, _ := fileFixture(t, "")
	buf := reloadLog(t)
	reg, dir, seen := hookFixture(t)
	r.hooks = reg
	health := &authReloadHealth{}
	r.health = health
	r.rebase()
	call := func() string {
		reg.Decide(context.Background(), "acme/review", hooks.Request{})
		s, _ := seen.Load().(string)
		return s
	}
	cred := filepath.Join(dir, "acme.token")
	writeFile(t, cred, "hook-two\n")
	r.poll()
	if got := call(); got != "Bearer hook-two" {
		t.Fatalf("poll: Authorization = %q", got)
	}
	writeFile(t, cred, "hook-three\n")
	r.Reload("SIGHUP")
	if got := call(); got != "Bearer hook-three" {
		t.Fatalf("SIGHUP: Authorization = %q", got)
	}
	buf.Reset()
	writeFile(t, cred, "")
	for i := 0; i < 3; i++ {
		r.poll()
	}
	if got := call(); got != "Bearer hook-three" {
		t.Fatalf("a bad file must keep the previous credential, got %q", got)
	}
	if h := health.get(); len(h.HookCredentials) != 1 || h.HookCredentials[0] != "acme/review" {
		t.Errorf("health = %+v", h)
	}
	if strings.Count(buf.String(), "hook credentials kept the previous value") != 1 || strings.Contains(buf.String(), "hook-three") {
		t.Errorf("log = %q", buf)
	}
	writeFile(t, cred, "hook-four\n")
	r.poll()
	if h := health.get(); len(h.HookCredentials) != 0 || call() != "Bearer hook-four" {
		t.Errorf("recovery: %+v", h)
	}
}

// AC-token-files-13: reload_interval 0 starts no poll, SIGHUP (Reload) still
// rereads token files and hook credentials; with a poll on the file is seen.
func TestReloadIntervalZeroStopsThePollButNotReload(t *testing.T) {
	old := tokenFilePoll
	tokenFilePoll = 10 * time.Millisecond
	t.Cleanup(func() { tokenFilePoll = old })
	reloadLog(t)
	for _, interval := range []time.Duration{0, time.Hour} {
		r, store, cfgPath, tok := fileFixture(t, "")
		reg, dir, seen := hookFixture(t)
		saved := serverHooks
		serverHooks = reg
		t.Cleanup(func() { serverHooks = saved })
		r.hooks = reg
		a := &authReload{Path: cfgPath, Files: r.files, Load: r.load}
		stop := a.start(store, nil, nil, "on", interval)
		writeFile(t, tok, "tok-two-0123456789\n")
		writeFile(t, filepath.Join(dir, "acme.token"), "hook-two\n")
		polled := false
		for i := 0; i < 100 && !polled; i++ {
			time.Sleep(10 * time.Millisecond)
			polled = accepted(store, "tok-two-0123456789")
		}
		if want := interval > 0; polled != want {
			t.Errorf("interval %s: polled = %v, want %v", interval, polled, want)
		}
		if interval == 0 {
			// The SIGHUP path of the same reloader rereads both.
			r.Reload("SIGHUP")
			if !accepted(store, "tok-two-0123456789") {
				t.Error("Reload did not reread the token file")
			}
			reg.Decide(context.Background(), "acme/review", hooks.Request{})
			if seen.Load() != "Bearer hook-two" {
				t.Errorf("Reload did not reread the hook credential: %v", seen.Load())
			}
		}
		stop()
	}
}
