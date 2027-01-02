package gitx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// AC-kb-tree-clone-4: a redirect is not followed, whatever the person's own
// configuration says for that host, and the other host receives no request.
func TestFetchTreeRedirectOff(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		http.NotFound(w, r)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer srv.Close()
	global := filepath.Join(t.TempDir(), "gitconfig")
	cfg := "[http \"" + srv.URL + "\"]\n\tfollowRedirects = true\n\textraHeader = X-Test: secret\n"
	if err := os.WriteFile(global, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_PARAMETERS", "")

	remote := srv.URL + "/team/moved"
	_, _, err := FetchTree(context.Background(), remote, "", t.TempDir(), TreeLimits{}, NoRedirectEnv(remote)...)
	if err == nil || ClassifyReadFailure(err) != ReadMoved {
		t.Errorf("a redirect gives %v", err)
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the other host received %d requests", n)
	}
}

func TestClassifyReadFailure(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]ReadFailure{
		"fatal: unable to access 'https://example.com/team/kb-a/': The requested URL returned error: 401":     ReadRefused,
		"fatal: unable to access 'https://example.com/team/kb-a/': The requested URL returned error: 403":     ReadRefused,
		"fatal: repository 'https://example.com/team/kb-a/' not found":                                        ReadRefused,
		"git@example.com: Permission denied (publickey).\nfatal: Could not read from remote repository.":      ReadRefused,
		"fatal: unable to access 'https://example.com/team/kb-a/': Could not resolve host: example.com":       ReadUnreachable,
		"fatal: unable to access 'https://example.com/team/kb-a/': The requested URL returned error: 302":     ReadMoved,
		"fatal: couldn't find remote ref HEAD":                                                                ReadEmpty,
		"Host key verification failed.\nfatal: Could not read from remote repository.":                        ReadNotChecked,
		"fatal: unable to access 'https://example.com/team/redirect/': The requested URL returned error: 500": ReadNotChecked,
	} {
		if got := ClassifyReadFailure(errors.New(text)); got != want {
			t.Errorf("ClassifyReadFailure(%q) = %v, want %v", text, got, want)
		}
	}
}
