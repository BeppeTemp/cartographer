package mcpserver

import (
	"os/exec"
	"strings"
	"testing"
)

// The fetch URL and the push URL of origin are hidden in one pass: the token of
// one is not left in pieces by hiding the other.
func TestHideRemote_FetchAndPushURLWithOverlappingTokens(t *testing.T) {
	k, _ := setupGitKB(t)
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", k.Root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	_ = exec.Command("git", "-C", k.Root, "remote", "remove", "origin").Run()
	git("remote", "add", "origin", "https://tok3n-Abc@one.example/kb.git")
	git("remote", "set-url", "--push", "origin", "https://bot:tok3n-Abc123xyz@one.example/kb.git")
	for _, echoed := range []string{"https://tok3n-Abc123xyz@one.example", "https://tok3n-Abc@one.example"} {
		got := hideRemote(k, "fatal: unable to access '"+echoed+"/kb.git/': nope")
		for _, secret := range []string{"Abc123xyz", "tok3n-Abc"} {
			if strings.Contains(got, secret) {
				t.Errorf("%s: %q is in %s", echoed, secret, got)
			}
		}
	}
}
