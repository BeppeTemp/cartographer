package gitx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// longestLeft is the longest run of secret that text still holds.
func longestLeft(text, secret string) string {
	for n := len(secret); n > 0; n-- {
		for i := 0; i+n <= len(secret); i++ {
			if strings.Contains(text, secret[i:i+n]) {
				return secret[i : i+n]
			}
		}
	}
	return ""
}

// severalRemotesToken is the credential of the remote a failing command names;
// each row of severalRemotesRows is another remote of the clone whose own
// credential overlaps it.
const severalRemotesToken = "tok3n-Abc123xyz"

var severalRemotesRows = map[string]string{
	"not shown, its short form begins the token": "https://t?p@ss@one.example/kb.git",
	"password is the end of the token":           "https://bot:yz@one.example/kb.git",
	"password is a middle of the token":          "https://bot:Abc1@one.example/kb.git",
	"password is a tail after a slash":           "https://bot:pass/z@one.example/kb.git",
	"unrelated":                                  "https://bot:other-secret@one.example/kb.git",
}

// Every remote of a clone is redacted in one pass over the text git wrote,
// whatever the order the remotes are listed in.
func TestScrubRepoOutputSeveralRemotes(t *testing.T) {
	for name, other := range severalRemotesRows {
		for _, order := range []string{"first", "second"} {
			t.Run(name+"/"+order, func(t *testing.T) {
				dir := t.TempDir()
				mustGit(t, dir, "init", "-q", "-b", "main")
				names := [2]string{"a", "b"}
				if order == "second" {
					names = [2]string{"b", "a"}
				}
				mustGit(t, dir, "remote", "add", names[0], other)
				mustGit(t, dir, "remote", "add", names[1], "https://"+severalRemotesToken+"@two.example/kb.git")
				got := scrubRepoOutput(dir, "fatal: could not read Password for 'https://"+severalRemotesToken+"@two.example': terminal prompts disabled")
				if left := longestLeft(got, severalRemotesToken); len(left) > 3 {
					t.Errorf("%q of the token is left: %s", left, got)
				}
			})
		}
	}
}

// The fetch URL and the push URL of one remote, with tokens one of which begins
// the other, are redacted together.
func TestScrubRepoOutputFetchAndPushURL(t *testing.T) {
	dir := t.TempDir()
	mustGit(t, dir, "init", "-q", "-b", "main")
	mustGit(t, dir, "remote", "add", "origin", "https://tok3n-Abc@one.example/kb.git")
	mustGit(t, dir, "remote", "set-url", "--push", "origin", "https://tok3n-Abc123xyz@one.example/kb.git")
	for _, echoed := range []string{"https://tok3n-Abc123xyz@one.example", "https://tok3n-Abc@one.example"} {
		got := scrubRepoOutput(dir, "fatal: unable to access '"+echoed+"/kb.git/': nope")
		if left := longestLeft(got, "tok3n-Abc123xyz"); len(left) > 3 {
			t.Errorf("%s: %q of a token is left: %s", echoed, left, got)
		}
	}
}

func TestRedactRemotesTextOnePass(t *testing.T) {
	text := "could not read Password for 'https://tok3n-Abc123xyz@two.example'"
	got := RedactRemotesText(text, "https://bot:yz@one.example/kb.git", "https://tok3n-Abc123xyz@two.example/kb.git")
	if left := longestLeft(got, "tok3n-Abc123xyz"); len(left) > 3 {
		t.Errorf("%q left: %s", left, got)
	}
	if got := RedactRemotesText(text); got != text {
		t.Errorf("no remote changed the text: %s", got)
	}
}

// The error of a real push, to a remote that asks for a password, while another
// remote of the clone holds an overlapping credential.
func TestPushErrorSeveralRemotes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	for name, other := range severalRemotesRows {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			mustGit(t, dir, "init", "-q", "-b", "main")
			mustGit(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init")
			mustGit(t, dir, "remote", "add", "backup", strings.Replace(other, "https://", "http://", 1))
			mustGit(t, dir, "remote", "add", "origin", "http://"+severalRemotesToken+"@"+host+"/kb.git")
			err := Push(dir, "origin", "main")
			if err == nil {
				t.Fatal("push succeeded")
			}
			if left := longestLeft(err.Error(), severalRemotesToken); len(left) > 3 {
				t.Errorf("%q of the token is left: %v", left, err)
			}
		})
	}
}

// What a command that hit its deadline had written is redacted like any other
// output of git.
func TestRunGitNetTimeoutOutputIsRedacted(t *testing.T) {
	dir := t.TempDir()
	mustGit(t, dir, "init", "-q", "-b", "main")
	mustGit(t, dir, "remote", "add", "backup", "https://bot:yz@one.example/kb.git")
	mustGit(t, dir, "remote", "add", "origin", "https://"+severalRemotesToken+"@two.example/kb.git")
	out, err := runGitNet(dir, "origin", 700*time.Millisecond, nil,
		"-c", "alias.hang=!echo 'fatal: could not read Password for https://"+severalRemotesToken+"@two.example'; sleep 30", "hang")
	if _, ok := err.(*RemoteTimeoutError); !ok {
		t.Fatalf("err = %v, want a RemoteTimeoutError", err)
	}
	if !strings.Contains(out, "could not read Password") {
		t.Fatalf("the output was not kept: %q", out)
	}
	if left := longestLeft(out, severalRemotesToken); len(left) > 3 {
		t.Errorf("%q of the token is left: %s", left, out)
	}
}
