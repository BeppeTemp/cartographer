package kb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The push error kept in the sync status holds no part of a token, when another
// remote of the clone has a credential that overlaps it.
func TestSyncStatusLastErrorSeveralRemotes(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	k, _ := cleanRemoteKB(t)
	gitHere(t, k.Root, "remote", "add", "backup", "https://bot:yz@one.example/kb.git")
	gitHere(t, k.Root, "remote", "set-url", "origin", "http://tok3n-Abc123xyz@"+strings.TrimPrefix(srv.URL, "http://")+"/kb.git")
	writeAndCommit(t, k, "data/local.md")
	_ = k.SyncOut()
	last := k.GitStatusSnapshot().LastError
	if last == "" {
		t.Fatal("no last_error: the push did not fail")
	}
	for _, part := range []string{"tok3n", "Abc123x", "123xyz"} {
		if strings.Contains(last, part) {
			t.Errorf("%q of the token is in last_error: %s", part, last)
		}
	}
}
